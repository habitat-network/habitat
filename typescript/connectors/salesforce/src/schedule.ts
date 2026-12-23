// The schedule: what a tick does and in which order, how many calls to Salesforce it may make, and
// when the next one comes. And what goes by the same numbers: how long rounds would take with other
// objects, and the status.
//
// One tick runs at a time in a group, under a lease. It takes from people what they are known to have
// lost, then polls, checks what that found, and goes on with the round. Every step is stored, so a tick
// may stop or die after any. One that stops with work left queues the next one; the cron only starts
// things, and starts them again where a tick died: once its lease has run out, after 10 minutes.
//
// Whatever stops the calls (the allowance, the org's limit, no connection that may be used) stops no
// loss: that needs none.
//
// A tick must not outlive its lease: with what it read long ago it could show what another tick took
// away. So it renews the lease as it goes, and once that is lost it touches nothing: held().

import {
  PearError,
  RetryAfter,
  type Did,
  type GroupContext,
  type SharedSources,
} from "@habitat-network/connector-sdk";

import type { CallKind } from "./allowance.ts";
import { bits } from "./bits.ts";
import { askEach, hasEnded, refreshConnections } from "./connections.ts";
import type { SalesforceBody, SalesforceOptions } from "./handlers.ts";
import { allUsedUp, Meter, orgIsBusy, POLLS, roundsUsedUp, type Most } from "./meter.ts";
import { DEFAULT_OBJECTS, offered, SHOWS_TOO_LITTLE, type ObjectSummary } from "./objects.ts";
import { placeObject } from "./place.ts";
import { checkStep, pollStep } from "./poll.ts";
import { place, roundStep } from "./rounds.ts";
import {
  batches,
  halts,
  isOver,
  pauseFor,
  queueApply,
  reasonOf,
  TickLost,
  type Run,
} from "./run.ts";
import { removeObject } from "./schemas.ts";
import { LIMIT_REACHED, noAccess, SalesforceClient, type PartResult } from "./source.ts";
import type { Choice } from "./store.ts";
import type { AsyncSalesforceStore } from "./store-rpc.ts";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

/** A tick begins nothing more after so many calls, or so long. */
const TICK_CALLS = 150;
/**
 * Nor after so many characters of fetched records. A Worker may compute for 30 seconds, and what
 * comes with 150 calls of 4 MB took nearly as long: the tick would be killed, its lease keep all
 * others out, and the next one run into the same. By characters, as those are what takes the time.
 */
const TICK_READ = 200_000_000;
const TICK_MS = 4 * MINUTE;
/**
 * A tick that was killed keeps others out for as long. Far longer than one call takes, as the lease
 * is renewed between calls, once this old.
 */
const LEASE = "tick";
const LEASE_MS = 10 * MINUTE;
const RENEW_MS = MINUTE;
/** From the start of one round to that of the next, at least. */
const ROUND_MS = HOUR;
/** From one poll to the next; and at most, when polls cost so much that a round would lack calls. */
const POLL_MS = 15 * MINUTE;
const MAX_POLL_MS = HOUR;
/** So long before it is due a poll may begin: ticks come a little early or late. */
const EARLY_MS = 2 * MINUTE;
/** Connections asked at once. */
const PARALLEL = 4;
/** Connections that are asked for the org's objects, or how many records there are. */
const ASKED = 5;
const MAX = Number.MAX_SAFE_INTEGER;

// ---- A tick --------------------------------------------------------------------

/**
 * What an answer to a question that is not of a round or a poll says of its connection. False when it
 * is no answer.
 */
async function hasAnswered(run: Run, slot: number, got: unknown): Promise<boolean> {
  const failed = typeof got === "object" && got !== null && "err" in got ? got : undefined;
  // Salesforce answered, be it an error: it does not tell this one to wait any more.
  if (!(failed?.err instanceof PearError)) await run.store.unlimited(slot);
  if (failed) await hasEnded(run, slot, failed.err);
  return !failed;
}

/** The object, whose every method asks hold() first, which throws when the lease is lost. */
function held<T extends object>(of: T, hold: () => Promise<void>): T {
  return Object.fromEntries(
    Object.entries(of).map(([name, call]) => {
      const run = async (...args: unknown[]) => {
        await hold();
        return (call as (...args: unknown[]) => Promise<unknown>)(...args);
      };
      return [name, run];
    }),
  ) as T;
}

/** Does what is due, if no other tick is at it. */
export async function tick(
  o: SalesforceOptions,
  ctx: GroupContext<"content">,
  body: Extract<SalesforceBody, { t: "tick" }>,
): Promise<void> {
  const store = o.store(ctx);
  // Before the lease: whoever has it does this, or the next.
  if (body.due) await store.want();
  // Also what a tick left that died, however long its lease lasts still.
  await queueApply(ctx, await store.toApply(MAX));

  const now = o.now ?? Date.now;
  const holder = crypto.randomUUID();
  let renewed = now();
  if (!(await ctx.state.acquireLease(LEASE, holder, LEASE_MS))) return;
  let isLost = false;
  const hold = async () => {
    const at = now();
    if (!isLost && at - renewed < RENEW_MS) return;
    // Once it ran out another may have run, and be done: that nobody has it now says nothing.
    if (at - renewed >= LEASE_MS) isLost = true;
    if (isLost || !(await ctx.state.acquireLease(LEASE, holder, LEASE_MS))) {
      isLost = true;
      throw new TickLost("another tick began");
    }
    renewed = at;
  };

  let next: number | undefined;
  try {
    if (body.no !== undefined && !(await store.takeTick(body.no))) return;
    const own = { ...ctx, pear: held(ctx.pear, hold) };
    const isLeft = await new Tick(o, own, held(store, hold), now).run();
    await hold();
    const no = await store.numberNext(isLeft);
    if (isLeft) next = no;
  } catch (err) {
    if (!(err instanceof TickLost)) throw err;
  } finally {
    try {
      // Also when something failed: readers from before may still wait.
      await queueApply(ctx, await store.toApply(MAX));
    } finally {
      await ctx.state.releaseLease(LEASE, holder);
    }
  }
  // After the lease is free, or it could find it taken, and end.
  if (next !== undefined) {
    await ctx.enqueue("content", { t: "tick", no: next } satisfies SalesforceBody);
  }
}

class Tick {
  private readonly ctx: GroupContext<"content">;
  private readonly store: AsyncSalesforceStore;
  private readonly sources: SharedSources;
  private readonly now: () => number;
  private readonly began: number;
  private readonly ms: number;
  private readonly most: Most;
  private readonly batch?: number;
  private meter!: Meter;
  /** The connections' ids, by slot. */
  private readonly ids = new Map<number, string>();
  /** The group may use no connection, or no space: nothing but known losses is to be changed. */
  private isRefused = false;
  /** What failed first that is not for one object or connection. */
  private failure?: { err: unknown };

  constructor(
    o: SalesforceOptions,
    ctx: GroupContext<"content">,
    store: AsyncSalesforceStore,
    now: () => number,
  ) {
    this.ctx = ctx;
    this.store = store;
    this.sources = o.sources(ctx);
    this.now = now;
    this.began = now();
    this.ms = o.limits?.ms ?? TICK_MS;
    this.most = { calls: o.limits?.calls ?? TICK_CALLS, read: o.limits?.read ?? TICK_READ };
    this.batch = o.limits?.batch;
  }

  /** Whether work is left that the next tick can do at once. */
  async run(): Promise<boolean> {
    const { store } = this;
    const calls = await store.calls();
    this.meter = new Meter(store, this.now, calls, this.most);
    // The call that heard so was an earlier tick's, and may have been its last.
    if (!orgIsBusy(calls)) await store.resume("busy");
    await this.attempt(() => this.refresh());
    if (await store.resting()) this.meter.isStopped = true;
    const org = await store.org();
    await this.look();

    let isCut = !(await this.attempt(() => this.losses()));
    if (!this.isRefused && !this.failure) {
      await queueApply(this.ctx, await store.applyAgain());
      if (org !== undefined) await this.attempt(() => this.learnObjects());
      // What the last tick had no time for comes first, but leaves time for the rest.
      const { isLeft } = await store.inTurn("rest");
      if (isLeft) await this.attempt(() => this.rest(this.began + this.ms / 2));
      if (org !== undefined && !(await this.steps()) && !this.meter.isStopped) isCut = true;
    }
    if (!this.isRefused && !this.failure) {
      if (!(await this.attempt(() => this.rest(this.began + this.ms)))) isCut = true;
    }
    if (this.failure) throw this.failure.err;
    return !this.isRefused && (isCut || (this.meter.isCut && !this.meter.isStopped));
  }

  /** The work's answer; true when it failed, as there is no use in going on with it. */
  private async attempt(work: () => Promise<boolean>): Promise<boolean> {
    try {
      return await work();
    } catch (err) {
      if (err instanceof TickLost) throw err;
      this.meter.isStopped = true;
      if (err instanceof RetryAfter) return true;
      await pauseFor(this.of("other"), err);
      if (err instanceof PearError && err.error === "NotAuthorized") this.isRefused = true;
      else this.failure ??= { err };
      return true;
    }
  }

  /**
   * What calls are needed for now. A round that is under way or due needs some, though it may have
   * nothing to list at this moment.
   */
  private async look(): Promise<void> {
    const { store, meter } = this;
    const { lists, late, fetches } = await store.needs();
    const { isDone, isDue } = await this.roundTime();
    meter.needsLists = lists || !isDone || isDue;
    meter.needsFetches = fetches;
    meter.isLate = late;
    meter.needsRound = !isDone || isDue || fetches;
  }

  private async roundTime(): Promise<{ isDone: boolean; isDue: boolean }> {
    const last = await this.store.round();
    const isDone = !last || last.finishedAt !== undefined;
    // It would be over at once, and the first one after some are chosen an hour later.
    if ((await this.store.objects()).length === 0) return { isDone, isDue: false };
    const { round } = await this.store.wanted();
    const isDue = !last || (isDone && (round || this.now() - last.startedAt >= ROUND_MS));
    return { isDone, isDue };
  }

  /** The run for calls of this kind. */
  private of(kind: CallKind): Run {
    const { ctx, store, meter } = this;
    const sources = meter.counted(this.sources, kind);
    return {
      ctx,
      store,
      now: this.now,
      until: this.began + this.ms,
      client: (slot) => {
        const fetch = sources.fetch(this.ids.get(slot)!);
        return new SalesforceClient(fetch, undefined, (n) => meter.hasRead(kind, n));
      },
      more: () => meter.more(kind),
      batch: this.batch,
    };
  }

  private quiet(): Run {
    return { ...this.of("fetch"), more: () => false };
  }

  private async refresh(): Promise<boolean> {
    try {
      await refreshConnections(this.of("other"), this.meter.counted(this.sources, "other"));
    } finally {
      for (const c of await this.store.connections()) this.ids.set(c.slot, c.id);
    }
    return true;
  }

  /**
   * Takes from people what they are known to have lost, in all objects, before anything is shown to
   * anyone. False when the time was over; the next tick begins where this one stopped.
   */
  private async losses(): Promise<boolean> {
    const { store } = this;
    const run = this.quiet();
    const { objects } = await store.inTurn("losses");
    for (const object of objects) {
      if (isOver(run)) {
        await store.setTurn("losses", object, true);
        return false;
      }
      try {
        await placeObject(run, object, "changed");
      } catch (err) {
        if (halts(err)) throw err;
        // rest() comes to it too, and keeps its error for the page.
        console.warn("salesforce connector: could not take away", { object, code: reasonOf(err) });
      }
    }
    return true;
  }

  /**
   * Places what of any object is known to need it, and its object records, and removes the objects
   * that are no longer chosen. False when the time was over.
   */
  private async rest(until: number): Promise<boolean> {
    const { store } = this;
    const run = { ...this.of("fetch"), until };
    const quiet = { ...run, more: () => false };
    const { objects } = await store.inTurn("rest");
    const failing = new Set((await store.placingErrors()).map((p) => p.object));
    /** The first that got no calls has them first in the next tick. */
    let short: string | undefined;
    for (const object of objects) {
      if (isOver(run)) {
        await store.setTurn("rest", object, true);
        return false;
      }
      if (short === undefined && !run.more()) short = object;
      // Losses alone where someone's new view is to be listed first.
      const isHeld = (await store.held()).includes(object);
      const { done, error } = await place(isHeld ? quiet : run, object);
      if (error !== null) await store.trying(object);
      if (error !== null || failing.has(object)) await store.tried(object, error, done);
    }
    await store.setTurn("rest", short ?? objects[1] ?? "", false);

    const gone = (await store.placedObjects()).filter((name) => !objects.includes(name));
    for (const object of gone) {
      try {
        if (isOver(run) || !(await removeObject(run, object))) return false;
      } catch (err) {
        if (halts(err)) throw err;
        // Nobody reads it any more; the next tick tries again.
        console.warn("salesforce connector: could not remove", { object, code: reasonOf(err) });
      }
    }
    return true;
  }

  /** The org's objects, for the page: once a day, as some of the connections see them. */
  private async learnObjects(): Promise<boolean> {
    const { store } = this;
    const run = this.of("other");
    if (!run.more() || isOver(run) || !(await store.listIsOld())) return true;
    const org = await store.org();
    const slots = await store.widest(ASKED);
    if (slots.length === 0) return true;
    const found = new Map<string, ObjectSummary>();
    try {
      for (const some of batches(slots, PARALLEL)) {
        if (!run.more()) break;
        await askEach(
          run,
          some.map((slot) => ({ slot })),
          ({ slot }) => run.client(slot).objects(),
          async ({ slot }, got) => {
            if (!(await hasAnswered(run, slot, got)) || "err" in got) return;
            for (const one of got) if (!found.has(one.name)) found.set(one.name, one);
          },
        );
      }
    } finally {
      const list = [...found.values()].map(({ name, label, custom, queryable, ...o }) => {
        const { customSetting, deprecatedAndHidden } = o;
        return { name, label, custom, queryable, customSetting, deprecatedAndHidden };
      });
      await store.saveList(list, org);
    }
    return true;
  }

  // ---- Polls, checks and the round ----------------------------------------------

  /** Begins the round and the poll that are due. Whether a round began. */
  private async begin(): Promise<boolean> {
    const { store, meter } = this;
    const now = this.now();
    const wanted = await store.wanted();
    const { isDue } = await this.roundTime();
    if (isDue) await store.startRound();
    await this.look();
    // Nor a poll: there is nothing to look for changes of.
    if ((await store.objects()).length === 0) return false;

    const poll = await store.pollTime();
    if (!poll) {
      await store.startPoll(now);
      return isDue;
    }
    // As often as the calls of the last one can be made in a day. When its checks still lack calls,
    // another poll would take those that come free, and what it finds would never be checked.
    const often = poll.isShort ? MAX_POLL_MS : (poll.took * DAY) / (POLLS * meter.allowed);
    const every = meter.needsRound ? Math.min(Math.max(often, POLL_MS), MAX_POLL_MS) : POLL_MS;
    const due = poll.due + every;
    // By when it was due, not by when it began: else each would come a little later than the last,
    // and a cron as frequent as the poll would skip every second one.
    if (wanted.poll || now - due >= every) await store.startPoll(now);
    else if (now >= due - EARLY_MS) await store.startPoll(due);
    return isDue;
  }

  /** Polls first, then checks, then the round. False when the time was over before they were done. */
  private async steps(): Promise<boolean> {
    const { meter } = this;
    let isIdle = false;
    /** However many edits there are, the round has half of the tick. */
    const havePolls = () => {
      if (isIdle || !meter.needsRound) return true;
      const { calls, read } = meter.polls;
      const isHalf = calls >= this.most.calls / 2 || read >= this.most.read / 2;
      return !isHalf && this.now() < this.began + this.ms / 2;
    };
    const all = this.of("poll");
    // Asked before each call, as one step can fetch the edited records of a whole object.
    const polls = { ...all, more: () => havePolls() && all.more() };
    const rounds = this.of("round");
    const fetches = this.of("fetch");
    const step = (work: () => Promise<boolean>) => this.attempt(work);

    await this.begin();
    while (!isOver(rounds)) {
      if (havePolls()) {
        meter.isShort = false;
        const isDone = (await step(() => pollStep(polls))) && (await step(() => checkStep(polls)));
        if (isDone && !meter.isStopped && havePolls()) await this.store.setPollsShort(meter.isShort);
        if (this.failure || this.isRefused) return true;
        if (!isDone) {
          isIdle = false;
          continue;
        }
      }
      if (isIdle) return true;
      isIdle = await step(() => roundStep(rounds, PARALLEL, fetches));
      if (this.failure || this.isRefused) return true;
      await this.look();
      // It may have been over an hour old, and the next one is due.
      if (isIdle && (await this.begin())) isIdle = false;
    }
    return false;
  }
}

/** A run outside of ticks, for chooseObjects. Its calls are counted with those of the ticks. */
export async function runFor(o: SalesforceOptions, ctx: GroupContext<"content">): Promise<Run> {
  const store = o.store(ctx);
  const now = o.now ?? Date.now;
  const meter = new Meter(store, now, await store.calls());
  meter.isStopped = await store.resting();
  const sources = meter.counted(o.sources(ctx), "choice");
  const ids = new Map((await store.connections()).map((c) => [c.slot, c.id]));
  return {
    ctx,
    store,
    now,
    until: Infinity,
    client: (slot) => new SalesforceClient(sources.fetch(ids.get(slot)!)),
    more: () => meter.more("choice"),
  };
}

// ---- The choice of objects -------------------------------------------------------

export interface Estimate {
  /**
   * How long a round takes, when nothing but the allowance slows it down. Undefined while the org's
   * limit is not known, or how many records one of the objects has.
   */
  hours?: number;
  /** The records of each object, of those that were counted, or listed to their end. */
  counts: Record<string, number>;
}

/** With more, what someone lost could be seen for longer than half a day. */
const MAX_HOURS = 12;
/** Records in a page, and pages or describes in a call: Salesforce's limits. */
const PAGE = 2000;
const PER_CALL = 5;

/** The choice was refused, and the last one stands. */
export class ChoiceRefused extends Error {
  readonly reason: "notOffered" | "tooLarge" | "tooLong" | "changed";
  /** Because of these alone. */
  readonly objects: string[];
  /** How long rounds would take, when that is why. */
  readonly estimate?: Estimate;
  constructor(reason: ChoiceRefused["reason"], objects: string[], estimate?: Estimate) {
    const why = {
      notOffered: `not objects that can be chosen: ${objects.join(", ")}`,
      tooLarge: `Salesforce could not count ${objects.join(", ")}`,
      changed: "another choice was made meanwhile",
      tooLong: `rounds would take ${Math.round(estimate?.hours ?? 0)} hours`,
    };
    super(why[reason]);
    this.name = "ChoiceRefused";
    this.reason = reason;
    this.objects = objects;
    this.estimate = estimate;
  }
}

/**
 * Chooses the objects to mirror, if rounds of them do not take too long, and says how long. The next
 * ticks list what is new, and remove what is not chosen any more; nobody reads that from now on.
 * Throws, changing nothing, when it refuses them, or cannot count them. Only to remove some nothing
 * is counted, or an admin could not do that when it is needed most: while calls are short. The
 * estimate then goes by what was counted or listed before.
 *
 * `seen`: what was chosen when whoever chooses looked, by default now. It is refused once that is not
 * so any more, also when it changes while this counts: they did not agree to undo that.
 */
export async function chooseObjects(run: Run, names: string[], seen?: Choice): Promise<Estimate> {
  const { store } = run;
  const chosen = [...new Set(names)];
  const current = { org: await store.org(), objects: await store.objects() };
  const had = seen ?? current;
  const isSame =
    had.org === current.org && [...had.objects].sort().join() === [...current.objects].sort().join();
  if (!isSame) throw new ChoiceRefused("changed", []);
  if (chosen.every((name) => had.objects.includes(name))) {
    const known = { ...(await store.sizes()), ...(await store.counts()) };
    const counts = Object.fromEntries(
      chosen.flatMap((name) => (known[name] === undefined ? [] : [[name, known[name]]])),
    );
    const isKnown = chosen.every((name) => known[name] !== undefined);
    const hours = isKnown ? await hoursOf(run, counts) : undefined;
    if (!(await store.choose(chosen, had))) throw new ChoiceRefused("changed", []);
    return { ...(hours === undefined ? {} : { hours }), counts };
  }
  const known = new Map((await store.list()).map((o) => [o.name, o.offered]));
  const isOffered = (name: string) =>
    /^[A-Za-z][A-Za-z0-9_]*$/.test(name) &&
    (known.get(name) ?? offered({ name, label: name, custom: false, queryable: true }));
  const others = chosen.filter((name) => !isOffered(name));
  if (others.length > 0) throw new ChoiceRefused("notOffered", others);

  const counts = await countRecords(run, chosen);
  const hours = await hoursOf(run, counts);
  if (hours === undefined && (await store.org()) === had.org) {
    throw new Error("salesforce: the org's limit of calls is not known");
  }
  const estimate = { hours, counts };
  if (hours !== undefined && hours > MAX_HOURS) throw new ChoiceRefused("tooLong", [], estimate);
  if (!(await store.choose(chosen, had, counts))) throw new ChoiceRefused("changed", []);
  return estimate;
}

/** How long rounds of so many records take, once the limit is known. */
async function hoursOf(
  { store }: Run,
  counts: Record<string, number>,
): Promise<number | undefined> {
  const limit = (await store.calls()).usage?.limit;
  if (limit === undefined) return undefined;
  const connections = (await store.connections()).filter((c) => c.counts).length;
  const pages = Object.values(counts).map((n) => Math.ceil(n / PAGE));
  const all = pages.reduce((sum, n) => sum + n, 0);
  const lists = Math.max(Math.ceil(all / PER_CALL), ...pages);
  const calls = connections * (lists + Math.ceil(pages.length / PER_CALL));
  return calls / ((0.15 * limit) / 24);
}

/**
 * How many records each object has, by the most that any of a few connections sees: those that listed
 * the most so far, as someone who sees little would make a round look short.
 */
async function countRecords(run: Run, objects: string[]): Promise<Record<string, number>> {
  const { store } = run;
  const slots = await store.widest(ASKED);
  const counts = new Map<string, number>();
  const refused = new Set<string>();
  const turns = batches(objects, PER_CALL).flatMap((some) => slots.map((slot) => ({ slot, some })));
  const take = async (
    { slot, some }: { slot: number; some: string[] },
    got: PartResult[] | { err: unknown },
  ) => {
    if (!(await hasAnswered(run, slot, got)) || "err" in got) return;
    for (const [i, name] of some.entries()) {
      const answer = got[i]!;
      if ("count" in answer) counts.set(name, Math.max(counts.get(name) ?? 0, answer.count));
      // Nobody who cannot use the object lists it either.
      else if ("error" in answer && noAccess(answer.error)) counts.set(name, counts.get(name) ?? 0);
      else refused.add(name);
    }
  };
  for (const some of batches(turns, PARALLEL)) {
    // One may have ended, or be told to wait, since.
    const ready = await store.widest(MAX);
    const able = some.filter((turn) => ready.includes(turn.slot));
    if (able.length === 0) continue;
    if (!run.more()) break;
    const ask = (turn: { slot: number; some: string[] }) =>
      run.client(turn.slot).run(turn.some.map((object) => ({ kind: "count" as const, object })));
    await askEach(run, able, ask, take);
  }
  if (refused.size > 0) throw new ChoiceRefused("tooLarge", [...refused]);
  if (objects.some((name) => !counts.has(name))) {
    throw new Error("salesforce: the records could not be counted now");
  }
  return Object.fromEntries(objects.map((name) => [name, counts.get(name)!]));
}

// ---- The status ------------------------------------------------------------------

export interface SalesforceStatus {
  /** Those of the connections. */
  orgs: { id: string; name: string; sandbox: boolean; members: number }[];
  /** The one that is mirrored. */
  org?: string;
  /** Those that may be chosen, and those that are. */
  objects: { name: string; label: string; custom: boolean; chosen: boolean; error?: string }[];
  /**
   * waiting: it reads nothing yet, or Salesforce told it to wait, or its member has an older one that
   * counts.
   */
  connections: {
    member: Did;
    user?: string;
    state: "reading" | "waiting" | "otherOrg" | "failed";
    error?: string;
    /**
     * The chosen objects that cannot be read with this one. Left out when there are none. known:
     * Salesforce showed it the object. Its member is not to be told of any other, not even the name:
     * Salesforce may hide it from them.
     */
    failing?: { label: string; error: string; known: boolean }[];
  }[];
  /** Many records are still to be loaded: of the org, of an object added since, or of a new member. */
  isLoading: boolean;
  /**
   * loads: records were loaded beside it, which makes it slow whatever is chosen. tookMs: of the last
   * round that ended, unless records were loaded beside that one.
   */
  round?: { startedAt: number; finishedAt?: number; loads: boolean; tookMs?: number };
  polledAt?: number;
  /** In the last 24 hours. allowed: 0 until it is known. */
  calls: { today: number; allowed: number };
  /**
   * salesforceLimit: the org has used its calls, or nearly. salesforceBusy: Salesforce told every
   * connection to wait, for another reason.
   */
  paused?: "notAuthorized" | "budget" | "salesforceLimit" | "salesforceBusy";
}

/**
 * An error as the page may show it: Salesforce's code, or an HTTP status. Anything else can hold what
 * is not for everyone, such as a token, a value, or the address of a connection.
 */
function shown(error: string): string {
  if (/^[A-Za-z_]{1,80}$/.test(error)) return error;
  return /^salesforce: (HTTP \d{3})\b/.exec(error)?.[1] ?? "Unknown";
}

/** For the page. It reads no records, so it may be asked for often. */
export async function status(store: AsyncSalesforceStore): Promise<SalesforceStatus> {
  const [org, names, connections, states, chosen, list] = await Promise.all([
    store.org(),
    store.orgNames(),
    store.connections(),
    store.states(),
    store.objects(),
    store.list(),
  ]);
  const [placing, polling, listingErrors, polledAt, calls, paused] = await Promise.all([
    store.placingErrors(),
    store.pollErrors(),
    store.listingErrors(),
    store.polledAt(),
    store.calls(),
    store.paused(),
  ]);
  const [isLoading, round, tookMs] = await Promise.all([
    store.isLoading(),
    store.round(),
    store.roundTook(),
  ]);

  const members = new Map<string, Set<Did>>();
  for (const c of connections) {
    if (c.org) members.set(c.org, (members.get(c.org) ?? new Set()).add(c.member));
  }
  const nameOf = new Map(names.map((o) => [o.id, o]));

  const stateOf = new Map(states.map((s) => [s.slot, s]));
  type State = SalesforceStatus["connections"][number]["state"];
  const stateFor = (c: (typeof connections)[number]): State => {
    const { waits = false, listed = false } = stateOf.get(c.slot) ?? {};
    if (org !== undefined && c.org !== undefined && c.org !== org) return "otherOrg";
    if (c.error !== undefined && !waits) return "failed";
    return c.counts && listed && !waits ? "reading" : "waiting";
  };
  // What failed for a connection that lists no more, as another took over, is old.
  const able = connections.filter((c) => c.counts && stateFor(c) !== "failed").map((c) => c.slot);
  const listing = listingErrors.filter((e) => able.includes(e.slot));

  const errors = new Map<string, string>();
  // The first of these counts: what is not placed is seen by nobody.
  // An object that shows one of them too little fails for that one alone.
  const failed = listing.filter((e) => e.error !== SHOWS_TOO_LITTLE);
  for (const { object, error } of [...placing, ...polling, ...failed]) {
    if (!errors.has(object)) errors.set(object, shown(error));
  }
  const objects = new Map(
    list.filter((o) => o.offered).map(({ name, label, custom }) => [name, { name, label, custom }]),
  );
  // Those most orgs want, while its own are not known.
  for (const name of list.length === 0 ? [...chosen, ...DEFAULT_OBJECTS] : chosen) {
    if (!objects.has(name)) objects.set(name, { name, label: name, custom: /__c$/.test(name) });
  }

  const seenBy = new Map<string, Set<number>>();
  await Promise.all(
    [...new Set(listing.map((e) => e.object))].map(async (object) => {
      const views = await store.views(object);
      seenBy.set(object, new Set(views.flatMap((v) => bits.slots(v.slots))));
    }),
  );
  type Failing = NonNullable<SalesforceStatus["connections"][number]["failing"]>;
  const failing = new Map<number, Failing>();
  for (const { slot, object, error } of listing) {
    const label = objects.get(object)?.label ?? object;
    const known = error === SHOWS_TOO_LITTLE || seenBy.get(object)!.has(slot);
    failing.set(slot, [...(failing.get(slot) ?? []), { label, error: shown(error), known }]);
  }

  const connection = (c: (typeof connections)[number]) => {
    const { waits = false } = stateOf.get(c.slot) ?? {};
    return {
      member: c.member,
      ...(c.name === undefined ? {} : { user: c.name }),
      state: stateFor(c),
      ...(c.error === undefined || waits ? {} : { error: shown(c.error) }),
      ...(failing.has(c.slot) ? { failing: failing.get(c.slot)! } : {}),
    };
  };

  let pause: SalesforceStatus["paused"];
  const isRound = org !== undefined && chosen.length > 0 && round?.finishedAt === undefined;
  if (paused.includes("notAuthorized")) pause = "notAuthorized";
  else if (orgIsBusy(calls)) pause = "salesforceLimit";
  else if (paused.includes("limit")) {
    const isLimit = connections.some((c) => c.counts && c.error === LIMIT_REACHED);
    pause = isLimit ? "salesforceLimit" : "salesforceBusy";
  }
  else if (allUsedUp(calls) || (isRound && roundsUsedUp(calls))) pause = "budget";

  return {
    orgs: [...members].map(([id, some]) => ({
      id,
      name: nameOf.get(id)?.name ?? id,
      sandbox: nameOf.get(id)?.sandbox ?? false,
      members: some.size,
    })),
    ...(org === undefined ? {} : { org }),
    objects: [...objects.values()]
      .sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0))
      .map((o) => ({
        ...o,
        chosen: chosen.includes(o.name),
        ...(chosen.includes(o.name) && errors.has(o.name) ? { error: errors.get(o.name)! } : {}),
      })),
    connections: connections.map(connection),
    isLoading,
    ...(round ? { round: { ...round, ...(tookMs === undefined ? {} : { tookMs }) } } : {}),
    ...(polledAt === undefined ? {} : { polledAt }),
    calls: {
      today: Object.values(calls.day).reduce((a, b) => a + b, 0),
      allowed: calls.usage ? calls.allowed : 0,
    },
    ...(pause === undefined ? {} : { paused: pause }),
  };
}
