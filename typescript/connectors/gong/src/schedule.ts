// The schedule: which pass over Gong runs when, and how many requests each may make a day. One tick
// runs at a time in a group, a step after another, always of the first pass in PASSES that is due.
// Each step's progress is saved, so a tick may stop, or die, after any of them, and a call made
// private never waits behind a first sync.
//
// A tick must not outlive its lease: with what it read long ago it could open again what another
// tick closed. So it renews the lease as it goes, and once it lost it, it neither writes to pear
// nor saves where a pass stands.

import {
  ConnectionUnavailable,
  PearError,
  RetryAfter,
  type GroupContext,
} from "@habitat-network/connector-sdk";

import { Rules } from "./access.ts";
import { allPass, backfillPass, monthPass, recentPass } from "./calls.ts";
import type { GongBody, GongOptions } from "./handlers.ts";
import { peoplePass, recompute, type PassRun, type Step } from "./people.ts";
import { GongClient } from "./source.ts";
import { batches, createMissing, isRateLimit } from "./spaces.ts";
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
  | "backfill";

export interface ScheduledPass {
  name: PassName;
  /** From one start to the next. Infinity: until it is done once, then only when made due. */
  everyMs: number;
  /** Requests a UTC day. */
  share: number;
  run(r: PassRun): Promise<Step>;
}

export interface GongStatus {
  /** How far back calls are wanted. */
  since: string;
  backfilledTo?: string;
  firstSyncDone: boolean;
  requestsToday: number;
  /** Those that ran, in the order they first did. */
  passes: {
    name: PassName;
    finishedAt?: number;
    tookMs?: number;
    error?: string;
  }[];
}

const SECOND = 1000;
const MINUTE = 60 * SECOND;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

/**
 * In priority order. Without backfill, which ends, the shares are at most 3,000 a day, 30% of what
 * Gong allows the whole company.
 */
export const PASSES: readonly ScheduledPass[] = [
  { name: "people", everyMs: HOUR, share: 400, run: peoplePass },
  { name: "recent", everyMs: 15 * MINUTE, share: 800, run: recentPass },
  { name: "month", everyMs: 4 * HOUR, share: 500, run: monthPass },
  { name: "all", everyMs: DAY, share: 700, run: allPass },
  { name: "backfill", everyMs: Infinity, share: 2000, run: backfillPass },
];

/** The least time between two requests. */
const PACE_MS = SECOND;
/** A tick begins no step after so many requests, or so long; the cron's next one goes on. */
const MAX_REQUESTS = 40;
const MAX_TICK_MS = 5 * MINUTE;
/**
 * How long before its time a pass may run. The cron comes every 5 minutes, and a pass starts a
 * little into a tick: to the second, one due every 15 minutes would run every 20.
 */
const EARLY_MS = 4 * MINUTE;
/** How long a pass that failed is left. */
const RETRY_MS = HOUR;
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

/** Runs what is due. now: passes that are due whatever the time. */
export async function tick(
  o: GongOptions,
  ctx: GroupContext<"content">,
  now: PassName[] = [],
): Promise<void> {
  const store = o.store(ctx);
  // Before the lease: if another tick has it, that one runs them, or the next does.
  for (const name of now) await store.makeDue(name);
  const id = await store.beginTick();
  if (id === undefined) return;
  try {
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

  // Without Gong, so whatever Gong says. First what a crash left, as no content may come before it.
  if (await store.recomputeOwed()) await recompute(store);
  if (!(await askForMissing(ctx, store))) return;
  if (((await store.pausedUntil()) ?? 0) > clock()) return;

  let requests = 0;
  // As if one was just sent: the last tick may have ended only now.
  let lastRequest = began;
  const clientFor = ({ name, share }: ScheduledPass) => {
    let first = true;
    return new GongClient(ctx.source, async () => {
      await hold();
      // A users pass starts over when cut off: stopped by its share, it might never end.
      const limit = name === "people" && !first ? Infinity : share;
      if (!(await store.spend(name, limit))) throw new OutOfShare();
      first = false;
      const wait = Math.min(lastRequest + PACE_MS - clock(), PACE_MS);
      if (wait > 0) await sleep(wait);
      lastRequest = clock();
      requests++;
    });
  };

  const rows = new Map<PassName, PassRow>();
  for (const { name } of passes) rows.set(name, await store.pass(name));
  const save = async (name: PassName, row: PassRow, settled?: number) => {
    if (!(await store.savePass(id, name, row, settled))) throw new TickLost();
    rows.set(name, row);
  };

  const spent = new Set<PassName>();
  let mayWrite = false;
  while (requests < MAX_REQUESTS && clock() - began < MAX_TICK_MS) {
    const marks = await store.due();
    const hasPeople = rows.get("people")?.finishedAt !== undefined;
    const pass = passes.find(
      (p) =>
        (hasPeople || p.name === "people") &&
        !spent.has(p.name) &&
        isDue(p, rows.get(p.name)!, marks[p.name], clock()),
    );
    if (!pass) return;
    const { name } = pass;
    if (name !== "people") {
      const waiting = await store.waiting();
      // Those it waits for are queued as the tick ends, or were before.
      if (waiting || !mayWrite) await store.contentWaits(waiting);
      if (waiting) return;
      mayWrite = true;
    }

    const row = rows.get(name)!;
    const mark = marks[name] ?? 0;
    const now = clock();
    const { startedAt = now, run = { mark } } = row.run ? row : {};
    let step: Step;
    try {
      const client = clientFor(pass);
      step = await pass.run({ ctx, store, client, now, cursor: row.run?.cursor });
    } catch (err) {
      if (err instanceof TickLost) throw err;
      if (err instanceof OutOfShare) {
        spent.add(name);
        continue;
      }
      if (err instanceof RetryAfter) {
        await store.pauseUntil(clock() + Math.min(err.retryAfterSeconds * SECOND, DAY));
        return;
      }
      if (isRateLimit(err)) return;
      const error = (err instanceof Error ? err.message : String(err)).slice(0, 300);
      await save(name, { ...row, error, retryAt: clock() + RETRY_MS, failedMark: mark });
      // The others would only be refused too.
      if (isRefusal(err)) return;
      continue;
    }
    if ("done" in step) {
      const finishedAt = clock();
      await save(name, { startedAt, finishedAt, tookMs: finishedAt - startedAt }, run.mark);
    } else {
      const { finishedAt, tookMs } = row;
      const going = { mark: run.mark, cursor: step.cursor };
      await save(name, { startedAt, finishedAt, tookMs, run: going });
    }
  }
}

/** mark: when it was last made due, if it was; a number that only grows. */
function isDue(pass: ScheduledPass, row: PassRow, mark: number | undefined, now: number): boolean {
  if (row.retryAt !== undefined && now < row.retryAt) {
    return mark !== undefined && mark > (row.failedMark ?? 0);
  }
  if (mark !== undefined || row.run || row.startedAt === undefined) return true;
  return now >= row.startedAt + pass.everyMs - EARLY_MS;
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
 * Asks pear for the spaces it said it does not have. Their readers stay owed until then, and with
 * them all content; but the users and profiles need not be read again for that. False: pear is to
 * be asked for nothing more.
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

/** Pear does not let the group use the connection, or itself. */
const isRefusal = (err: unknown) =>
  err instanceof ConnectionUnavailable ||
  (err instanceof PearError && (err.status === 401 || err.error === "NotAuthorized"));
