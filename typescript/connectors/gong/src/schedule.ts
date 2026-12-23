// The schedule: which pass over Gong runs when, and how many requests each may make a day. One tick
// runs at a time in a group, a step after another, always of the first pass in PASSES that is due.
// Each step's progress is saved, so a tick may stop, or die, after any of them, and a call made
// private never waits behind a first sync.
//
// A tick must not outlive its lease: with what it read long ago it could open again what another
// tick closed. So it renews the lease as it goes, and once it lost it, it neither writes to pear
// nor saves where a pass stands.

import { RetryAfter, type GroupContext, type RateLimited } from "@habitat-network/connector-sdk";

import { Rules } from "./access.ts";
import { allPass, backfillPass, monthPass, recentPass } from "./calls.ts";
import { catalogPass, firstTasksPass, tasksPass } from "./catalog.ts";
import type { GongBody, GongOptions } from "./handlers.ts";
import { peoplePass, recompute, WentOn, type PassRun, type Step } from "./people.ts";
import { scorecardsPass } from "./scorecards.ts";
import { GongClient, isUnauthorized } from "./source.ts";
import { batches, createMissing, isRateLimit, isRefusal, SpacesMissing } from "./spaces.ts";
import { coachingPass, statsPass } from "./stats.ts";
import type { AsyncGongStore, PassRow } from "./store.ts";

export type PassName =
  | "people"
  | "recent"
  | "month"
  | "scorecards"
  | "catalog"
  | "stats"
  | "coaching"
  | "tasks"
  | "all"
  | "firstTasks"
  | "backfill";

export interface ScheduledPass {
  name: PassName;
  /** From one start to the next. Infinity: until it is done once, then only when made due. */
  everyMs: number;
  /** Requests a UTC day. */
  share: number;
  /** Those of the same pool have one share together; the first in PASSES takes from it first. */
  pool?: string;
  /**
   * Runs less often when a run costs so much that its share would be gone early in the day, and
   * nothing would be seen until midnight.
   */
  spread?: boolean;
  /**
   * Part of the first sync: it takes turns with the others that are, a step each. One that repeats
   * does so until the first sync is over, as their share is not for every day.
   */
  firstSync?: boolean;
  run(r: PassRun): Promise<Step>;
}

export interface GongStatus {
  /** How far back calls are wanted. */
  since: string;
  backfilledTo?: string;
  firstSyncDone: boolean;
  /** It is, and calls from before are being read, for a date that was then set further back. */
  olderCalls?: true;
  /**
   * When the list of tasks that waits the longest was last asked for, in ms, if any is due again:
   * how far behind tasks can be. A run of the pass ends whenever nothing is due, and tells nothing.
   */
  oldestTasksAt?: number;
  requestsToday: number;
  /**
   * How many spaces get nothing new, as Habitat has not yet changed who reads them, and since when,
   * in ms. Only once that takes too long.
   */
  held?: { spaces: number; since: number };
  /** Whoever limits the connector's requests, and until when. */
  pause?: { by: "gong" | "pear"; until: number };
  /** Those that ran, in the order they first did. */
  passes: {
    name: PassName;
    finishedAt?: number;
    tookMs?: number;
    error?: string;
    /** Pear refused the connection, or the group. */
    refused?: true;
    /** It made all its requests of this UTC day, and would make more. */
    noRequestsLeft?: true;
  }[];
}

const SECOND = 1000;
const MINUTE = 60 * SECOND;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

/** Room to read two months of 2,000 users' statistics and coaching in a day. */
const REPORTS = { pool: "reports", share: 350 };

/** For what is read for the first time. */
const FIRST_SYNC = { pool: "firstSync", share: 2000, firstSync: true };

/**
 * In priority order. Without the first sync, which ends, the shares are at most 3,000 a day, 30% of
 * what Gong allows the whole company. A pool's counts once.
 */
export const PASSES: readonly ScheduledPass[] = [
  { name: "people", everyMs: HOUR, share: 400, spread: true, run: peoplePass },
  { name: "recent", everyMs: 15 * MINUTE, share: 800, spread: true, run: recentPass },
  { name: "month", everyMs: 4 * HOUR, share: 500, spread: true, run: monthPass },
  { name: "catalog", everyMs: DAY, share: 50, run: catalogPass },
  { name: "stats", everyMs: DAY, ...REPORTS, run: statsPass },
  { name: "coaching", everyMs: DAY, ...REPORTS, run: coachingPass },
  // Often, for calls that moved. Its sweep takes what is left.
  { name: "scorecards", everyMs: 15 * MINUTE, ...REPORTS, run: scorecardsPass },
  // A request for each linked user and workspace, once a day at most, whenever it is due. With more
  // of them, a round takes several days.
  { name: "tasks", everyMs: HOUR, share: 300, run: tasksPass },
  { name: "all", everyMs: DAY, share: 600, run: allPass },
  // Again for whoever is linked while backfill goes on.
  { name: "firstTasks", everyMs: HOUR, ...FIRST_SYNC, run: firstTasksPass },
  { name: "backfill", everyMs: Infinity, ...FIRST_SYNC, run: backfillPass },
];

/** The least time between two requests. */
const PACE_MS = SECOND;
/** A tick begins no step after so many requests, or so long; the cron's next one goes on. */
const MAX_REQUESTS = 40;
const MAX_TICK_MS = 5 * MINUTE;
/**
 * The users pass is one step, so a request that Gong limits would throw away all of them, and use
 * up the share without ever ending. So it waits out a Retry-After up to this, and sends the
 * request again, so many times.
 */
const MAX_WAIT_MS = MINUTE;
const MAX_REPEATS = 3;
/**
 * But no such wait ends later than this after the tick began. Cloudflare stops a queue's consumer
 * after 15 minutes: the rest is for what is left of the pass, and for giving out the readers.
 */
const WAIT_UNTIL_MS = 10 * MINUTE;
/**
 * How long before its time a pass may run. The cron comes every 5 minutes, and a pass starts a
 * little into a tick: to the second, one due every 15 minutes would run every 20.
 */
const EARLY_MS = 4 * MINUTE;
/** How long a pass that failed is left. */
const RETRY_MS = HOUR;
/** Characters of an error kept for status. */
const MAX_ERROR = 300;
/** The pause when pear limits requests, as it names none: over by the cron's next tick. */
const PEAR_PAUSE_MS = 4 * MINUTE;
/** The lease is renewed once this old; it lasts 10 minutes. */
const RENEW_MS = MINUTE;
/** Missing spaces asked for in one tick. */
const MISSING = 100;
/** Spaces in one apply message. */
const APPLY_BATCH = 25;

/** The pass has no requests left today. */
class OutOfShare extends Error {}
/** Another tick began: this one is to touch nothing more. */
class TickLost extends Error {}

/** Queues the spaces whose readers pear may not have, less those queued already. */
export async function queueApply(ctx: GroupContext, store: AsyncGongStore): Promise<void> {
  const rows = await store.toQueue();
  if (rows.length === 0) return;
  const keys = rows.map((row) => row.key);
  const bodies = batches(keys, APPLY_BATCH).map((part): GongBody => ({ t: "apply", keys: part }));
  await ctx.enqueueAll("access", bodies);
  for (const part of batches(rows)) await store.queued(part);
}

/** Runs what is due. now: passes that are due whatever the time; see syncNow. */
export async function tick(
  o: GongOptions,
  ctx: GroupContext<"content">,
  now: PassName[] = [],
): Promise<void> {
  const store = o.store(ctx);
  // Before the lease: if another tick has it, that one runs them, or the next does.
  for (const name of now) {
    // Asked for again and again, it would have no requests left by which to see, before midnight,
    // that someone lost their access.
    if (name === "people") {
      const pass = (o.passes ?? PASSES).find((p) => p.name === name);
      if (pass && ((await store.spent())[name] ?? 0) >= pass.share / 2) continue;
    }
    await store.makeDue(name);
  }
  if (now.length > 0) await store.retryRefused();
  const id = await store.beginTick();
  if (id === undefined) return;
  try {
    await store.refreshReaders();
    await queueApply(ctx, store);
    await runDue(o, ctx, store, id);
  } catch (err) {
    if (!(err instanceof TickLost)) throw err;
  } finally {
    try {
      // Also after a failure: readers from before it may wait.
      await queueApply(ctx, store);
    } finally {
      await store.endTick(id);
    }
  }
}

async function runDue(
  o: GongOptions,
  outer: GroupContext<"content">,
  store: AsyncGongStore,
  id: number,
): Promise<void> {
  const clock = o.now ?? Date.now;
  const sleep = o.sleep ?? ((ms) => new Promise<void>((resolve) => setTimeout(resolve, ms)));
  const passes = o.passes ?? PASSES;
  const began = clock();

  let renewed = began;
  const hold = async () => {
    if (Math.abs(clock() - renewed) < RENEW_MS) return;
    if (!(await store.holdTick(id))) throw new TickLost();
    renewed = clock();
  };
  const ctx = heldContext(outer, hold);

  // What a crash left: no content may come before it.
  if (await store.recomputeOwed()) await recompute(store, hold);
  if (await store.pausedUntil("pear")) return;
  // Without Gong, so whatever Gong says.
  if (!(await askForMissing(ctx, store))) {
    return store.pauseUntil(clock() + PEAR_PAUSE_MS, "pear");
  }
  if (await store.pausedUntil("gong")) return;

  const spent = await store.spent();
  let requests = 0;
  // Without those for the content and transcripts of calls: the next run asks for others.
  let repeated = 0;
  // As if one was just sent: the last tick may have ended only now.
  let lastRequest = began;
  const clientFor = ({ name, share, pool }: ScheduledPass) => {
    let first = true;
    const waitOut = async ({ retryAfterSeconds }: RateLimited, tries: number) => {
      const wait = retryAfterSeconds * SECOND;
      if (name !== "people" || tries > MAX_REPEATS || wait > MAX_WAIT_MS) return false;
      if (clock() + wait - began > WAIT_UNTIL_MS) return false;
      if (wait > 0) await sleep(wait);
      // The next run will not need this one: it must not come later for it.
      repeated--;
      return true;
    };
    const before = async (byCalls: boolean) => {
      await hold();
      // A users pass starts over when cut off: stopped by its share, it might never end.
      const begun = name === "people" && !first;
      if (!(await store.spend(name, share, begun, pool))) throw new OutOfShare();
      spent[name] = (spent[name] ?? 0) + 1;
      first = false;
      const wait = Math.min(lastRequest + PACE_MS - clock(), PACE_MS);
      if (wait > 0) await sleep(wait);
      lastRequest = clock();
      requests++;
      if (!byCalls) repeated++;
    };
    return new GongClient(ctx.source, before, waitOut);
  };

  const rows = new Map<PassName, PassRow>();
  const readRows = async () => {
    for (const { name } of passes) {
      const row = await store.pass(name);
      if (row.untilMade) {
        const missing = (await store.missingSpaces()).map((space) => space.key);
        if (!missing.some((key) => row.lost?.keys.includes(key))) row.retryAt = undefined;
      }
      rows.set(name, row);
    }
  };
  await readRows();
  const save = async (name: PassName, row: PassRow, settled?: number) => {
    if (!(await store.savePass(id, name, row, settled))) throw new TickLost();
    rows.set(name, row);
  };

  const leftOf = ({ name, share, pool }: ScheduledPass, now: number) => {
    let left = share - (spent[name] ?? 0);
    for (const other of passes) {
      if (other.name === name || !pool || other.pool !== pool) continue;
      left -= (spent[other.name] ?? 0) + stillToCost(other, rows.get(other.name)!, now);
    }
    return Math.max(0, left);
  };

  const outOfShare = new Set<PassName>();
  while (requests < MAX_REQUESTS && clock() - began < MAX_TICK_MS) {
    const marks = await store.due();
    const hasPeople = rows.get("people")?.finishedAt !== undefined;
    const firstSync = passes.filter((p) => p.firstSync);
    const isOpen = await store.firstSyncOpen();
    const canRun = (p: ScheduledPass) => {
      const row = rows.get(p.name)!;
      if (!hasPeople && p.name !== "people") return false;
      if (outOfShare.has(p.name)) return false;
      if (repeats(p) && !isOpen) return false;
      return isDue(p, row, marks[p.name], clock(), spent[p.name] ?? 0);
    };
    const first = passes.find(canRun);
    if (!first) return;
    const steppedAt = (p: ScheduledPass) => rows.get(p.name)!.steppedAt ?? 0;
    // The one whose last step is the longest ago; also across ticks, as some have room for one.
    const pass = first.firstSync
      ? firstSync.filter(canRun).reduce((a, b) => (steppedAt(b) < steppedAt(a) ? b : a))
      : first;
    const { name } = pass;
    // The users pass failed in the middle of it: the next tick finishes that first.
    if (name !== "people" && (await store.recomputeOwed())) return;

    const row = rows.get(name)!;
    const mark = marks[name] ?? 0;
    const now = clock();
    const { startedAt = now, run = { mark, requests: 0, made: 0 } } = row.run ? row : {};
    const before = { requests, repeated };
    let step: Step;
    try {
      const client = clientFor(pass);
      const cursor = row.run ? row.run.cursor : row.next;
      step = await pass.run({ ctx, store, client, now, hold, cursor, left: leftOf(pass, now) });
    } catch (err) {
      if (err instanceof TickLost) throw err;
      if (err instanceof OutOfShare) {
        outOfShare.add(name);
        continue;
      }
      if (err instanceof RetryAfter) {
        await store.pauseUntil(clock() + Math.min(err.retryAfterSeconds * SECOND, DAY));
        return;
      }
      if (isRateLimit(err)) return store.pauseUntil(clock() + PEAR_PAUSE_MS, "pear");
      const error = (err instanceof Error ? err.message : String(err)).slice(0, MAX_ERROR);
      const refused = isRefusal(err) ? "pear" : isUnauthorized(err) ? "gong" : undefined;
      const at = clock();
      const made = requests - before.requests;
      const wait = Math.max(RETRY_MS, pass.spread ? evenly(made, pass.share) : 0);
      const failed: PassRow = { ...row, error, retryAt: at + wait, failedMark: mark, refused };
      failed.untilMade = false;
      if (err instanceof WentOn) {
        const used = { requests: run.requests + repeated - before.repeated, made: run.made + made };
        Object.assign(failed, { startedAt, run: { mark: run.mark, cursor: err.cursor, ...used } });
      }
      if (err instanceof SpacesMissing) {
        const { keys } = err;
        const recent = row.lost && at - row.lost.at < RETRY_MS ? row.lost.keys : [];
        // Missing again so soon, making it does not help.
        failed.untilMade = !keys.some((key) => recent.includes(key));
        failed.lost = { keys, at };
      }
      await save(name, failed);
      // The others would only be refused too.
      if (refused === "pear") return;
      continue;
    }
    const { lost } = row;
    const turn = pass.firstSync && { steppedAt: now };
    const used = run.requests + repeated - before.repeated;
    const made = run.made + requests - before.requests;
    if ("done" in step) {
      const finishedAt = clock();
      const tookMs = finishedAt - startedAt;
      const today = withRun(row.today, Math.floor(finishedAt / DAY), made);
      const { next, noRequestsLeft } = step;
      const unread = step.error?.slice(0, MAX_ERROR);
      const ended = { startedAt, finishedAt, tookMs, requests: used, today, lost, next, unread };
      await save(name, { ...ended, ...turn, noRequestsLeft }, run.mark);
      // Now, not in an hour: the first sync is over once they found nothing left.
      if (pass.firstSync && !repeats(pass)) {
        for (const other of firstSync.filter(repeats)) await store.makeDue(other.name);
      }
    } else {
      const { finishedAt, tookMs, today, unread } = row;
      const kept = { finishedAt, tookMs, requests: row.requests, today, unread, lost };
      const going = { mark: run.mark, cursor: step.cursor, requests: used, made };
      await save(name, { ...kept, ...turn, startedAt, run: going });
    }
    if (name !== "people") continue;
    // The connection may be another Gong company's now: then the store forgot the other rows.
    await readRows();
    // Now, not as the tick ends: until pear has them, some records are held back.
    await queueApply(outer, store);
  }
}

/** A pass of the first sync that runs again and again until that is over. */
const repeats = (pass: ScheduledPass) => pass.firstSync === true && pass.everyMs < Infinity;

/** mark: when it was last made due, if it was; a number that only grows. */
function isDue(
  pass: ScheduledPass,
  row: PassRow,
  mark: number | undefined,
  now: number,
  spent: number,
): boolean {
  if (row.retryAt !== undefined && now < row.retryAt) {
    return mark !== undefined && mark > (row.failedMark ?? 0);
  }
  if (mark !== undefined || row.run || row.startedAt === undefined) return true;
  return now >= row.startedAt + intervalOf(pass, row, now, spent) - EARLY_MS;
}

/** The requests the pass will need yet this UTC day, if its next run costs what its last did. */
function stillToCost(pass: ScheduledPass, row: PassRow, now: number): number {
  const { startedAt = now, requests = 0, run } = row;
  const midnight = (Math.floor(now / DAY) + 1) * DAY;
  if (!run && startedAt + pass.everyMs - EARLY_MS >= midnight) return 0;
  return Math.max(0, requests - (run?.made ?? 0));
}

/** The time between runs of so many requests, if they are to last the day. */
const evenly = (requests: number, share: number) => (DAY * requests) / share;

/** The day's runs with one more, that made so many requests. */
function withRun(today: PassRow["today"], day: number, made: number): PassRow["today"] {
  const { runs, made: before, most } =
    today?.day === day ? today : { runs: 0, made: 0, most: 0 };
  return { day, runs: runs + 1, made: before + made, most: Math.max(most, made) };
}

/**
 * What a run costs today, those for the content of calls included, on average. Without the largest:
 * one that had much to read, say the first, would put the next ones off for hours.
 */
function averageOf({ requests = 0, today }: PassRow, now: number): number {
  if (today?.day !== Math.floor(now / DAY) || today.runs < 2) return requests;
  return Math.max(requests, (today.made - today.most) / (today.runs - 1));
}

/** From one start of the pass to the next. spent: its requests today. */
function intervalOf(pass: ScheduledPass, row: PassRow, now: number, spent: number): number {
  const { everyMs, share, spread } = pass;
  const { requests = 0 } = row;
  if (!spread || requests === 0) return everyMs;
  // What is left today is spread over the rest of it: runs asked for may have used much.
  const untilMidnight = DAY - (now % DAY);
  const run = averageOf(row, now);
  const rest = spent < share ? (untilMidnight * run) / (share - spent) : Infinity;
  return Math.max(everyMs, evenly(requests, share), rest);
}

/** The context of a tick, that holds its lease before it writes to pear or trusts an answer. */
function heldContext(
  ctx: GroupContext<"content">,
  hold: () => Promise<void>,
): GroupContext<"content"> {
  const pear = Object.fromEntries(
    Object.entries(ctx.pear).map(([method, call]) => [
      method,
      async (...args: unknown[]) => {
        await hold();
        return (call as (...args: unknown[]) => Promise<unknown>)(...args);
      },
    ]),
  ) as unknown as GroupContext<"content">["pear"];
  return {
    ...ctx,
    pear,
    source: async (path, init) => {
      const res = await ctx.source(path, init);
      await hold();
      return res;
    },
  };
}

/**
 * Asks pear for the spaces it said it does not have. Their readers stay owed until then, and
 * nothing goes into them; but the users and profiles need not be read again for that. False: pear
 * is to be asked for nothing more.
 */
async function askForMissing(
  ctx: GroupContext<"content">,
  store: AsyncGongStore,
): Promise<boolean> {
  const missing = await store.missingToAsk(MISSING);
  const people = missing.length > 0 ? await store.people() : undefined;
  if (!people) return true;
  const rules = new Rules(people);
  for (const { key, spec } of missing) {
    try {
      await createMissing(ctx, store, rules, [spec]);
    } catch (err) {
      if (err instanceof TickLost) throw err;
      if (isRateLimit(err)) return false;
      await store.putOffMissing(key, RETRY_MS);
    }
  }
  return true;
}
