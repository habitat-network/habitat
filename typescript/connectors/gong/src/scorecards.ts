// The pass over answered scorecards. Gong lists them by when their call started or by when they
// were reviewed, and tells nothing of one hidden or deleted since. So there are three listings, a
// page a step, and the first that has something to do goes first:
//
// 1. The days of calls that moved: their scorecards went with them, and come back here.
// 2. Once a day, those reviewed in the last 7 days, which finds new ones on old calls.
// 3. With the rest of the day's requests, the sweep: week by week from the newest call to the
//    oldest, and round again the next day. Only this one takes out what Gong lists no more.
//
// Who reads a scorecard depends on its call. One whose call is not mirrored is left out, and comes
// once it is.
//
// Days are UTC. Gong's are the company's, in a time zone its API does not tell, so each listing
// asks for a day more on both sides.

import { Rules } from "./access.ts";
import { isBadRequest, mayRestart } from "./calls.ts";
import { WentOn, type PassRun, type Step } from "./people.ts";
import type { PassName } from "./schedule.ts";
import { TooLarge, type AnsweredScorecard, type Page, type Range } from "./source.ts";
import {
  NS,
  placeAll,
  removeAll,
  spaceKey,
  type CallsSpec,
  type Placed,
  type Spec,
} from "./spaces.ts";
import { addDays, warnTooLarge } from "./stats.ts";

const SCORECARD = `${NS}.answeredScorecard`;
const NAME = "scorecards" satisfies PassName;

const HOUR = 3_600_000;
const DAY = 24 * HOUR;
/** Days in a window of the sweep, and those the listing by review goes back. */
const WEEK = 7;
/** Requests the sweep leaves each day: a call that moves then has its scorecards back that day. */
const RESERVE = 30;
/** How long a day is left whose scorecards could not all be written. Calls are read as often. */
const UNSETTLED_MS = 4 * HOUR;
/** Scorecards taken out in one step. */
const UNSEEN = 500;

/** Days being listed, as saved between steps; `to` is exclusive. */
interface Listing extends Range {
  /** The day up to which Gong was asked, exclusive: a cursor belongs to what gave it. */
  until?: string;
  /** Gong's cursor for the next page, and how many were read. */
  page?: string;
  pages?: number;
}

interface Sweep {
  /** The day this round began. */
  begun: string;
  /** Where the next window ends, and how many days it has. */
  to: string;
  days: number;
  window?: Listing & {
    /** Every page was read: what was not seen is to go. */
    listed?: boolean;
  };
}

/** Where the pass stands. Its next run goes on from there too. */
interface At {
  /** Days of calls that moved; seq is that of the last to move. */
  moved?: Listing & { seq: number };
  /** The day the listing by review last began, and that listing until it is done. */
  review?: { day: string; listing?: Listing };
  sweep?: Sweep;
}

/** Every scorecard of the calls mirrored, as often as the day's requests allow. */
export async function scorecardsPass(run: PassRun): Promise<Step> {
  const at = (run.cursor as At | undefined) ?? {};
  const moved = at.moved ?? (await nextMoved(run));
  if (moved) return listMoved(run, { ...at, moved }, moved);
  const today = dayOf(run.now);
  // One not done yesterday is not gone on with: today's has all of it.
  const { day, listing } = at.review ?? {};
  if (day !== today) {
    const last = { from: addDays(today, 1 - WEEK), to: addDays(today, 1) };
    return listReviewed(run, at, today, last);
  }
  return listing ? listReviewed(run, at, today, listing) : sweep(run, at, today);
}

const dayOf = (ms: number) => new Date(ms).toISOString().slice(0, 10);

/** The newest day to list again, with those of the week before it. */
async function nextMoved({ store }: PassRun): Promise<At["moved"]> {
  const owed = await store.owedDays();
  if (owed.length === 0) return undefined;
  const to = addDays(owed[0]!.day, 1);
  const week = owed.filter(({ day }) => day >= addDays(to, -WEEK));
  return { from: week.at(-1)!.day, to, seq: Math.max(...week.map((row) => row.seq)) };
}

async function listMoved(run: PassRun, at: At, moved: At["moved"] & {}): Promise<Step> {
  const { store, now } = run;
  const { from, to, seq } = moved;
  const { next, failed, done = to } = await listPage(run, at, moved, `${NAME} moved`, "call");
  if (next) return { cursor: { ...at, moved: { ...next, seq } } satisfies At };
  // Owed again while this ran, a day has a higher seq, and stays.
  if (failed) await store.putOffDays({ from, to }, seq, now + DAY);
  else {
    await store.settleDays({ from, to: done }, seq);
    // Gong has not all of the others yet.
    if (done < to) {
      const rest = { from: done > from ? done : from, to };
      await store.putOffDays(rest, seq, now + UNSETTLED_MS);
    }
  }
  return goOn({ ...at, moved: undefined }, failed);
}

/** Those reviewed lately. It takes nothing out: they may be of any call. */
async function listReviewed(run: PassRun, at: At, day: string, listing: Listing): Promise<Step> {
  const { next, failed } = await listPage(run, at, listing, `${NAME} reviewed`, "review");
  return goOn({ ...at, review: { day, listing: next } }, failed);
}

/** A page of a listing that is not the sweep's. done: it was the last; for that, see doneTo. */
async function listPage(
  run: PassRun,
  at: At,
  listing: Listing,
  name: string,
  by: "call" | "review",
): Promise<{ next?: Listing; failed?: unknown; done?: string }> {
  const { from, to, pages = 0 } = listing;
  const { listed, refused, until } = await ask(run, listing, by);
  if (refused) {
    const again = !(refused instanceof TooLarge) && (await mayRestart(run.store, name, pages));
    return again ? { next: { from, to } } : { failed: refused };
  }
  await mirror(run, listed!.items);
  // The sweep's window may be past where these are now.
  if (at.sweep?.window) await run.store.saw(NAME, listed!.items.map(idOf));
  if (listed!.cursor) {
    return { next: { from, to, until, page: listed!.cursor, pages: pages + 1 } };
  }
  await run.store.clearRestarts(name);
  return { done: doneTo(listing, until) };
}

/** Up to where every call's day was listed, wherever the company is; exclusive. */
function doneTo({ to }: Range, until: string): string {
  const done = addDays(until, -1);
  return done < to ? done : to;
}

/**
 * Asks for the listing's next page. refused: it can't be had, if not by another listing.
 *
 * Gong refuses statistics up to a day to come, and does not say whether it does scorecards. Should
 * it, the store remembers that for a month, and they are asked for up to the earliest today of any
 * time zone.
 */
async function ask(
  { client, store, now }: PassRun,
  { from, to, page, until: asked }: Listing,
  by: "call" | "review",
): Promise<{ listed?: Page<AnsweredScorecard>; refused?: unknown; until: string }> {
  const today = dayOf(now - 12 * HOUR);
  let until = asked ?? addDays(to, 1);
  if (!asked && until > today && (await store.scorecardsToToday())) until = today;
  const list = () => {
    // All of it may be to come: a range must have a day.
    const [first, last] = [addDays(from, -1), addDays(until, -1)];
    return client.answeredScorecards({ from: first < last ? first : last, to: until }, page, by);
  };
  try {
    let listed: Page<AnsweredScorecard>;
    try {
      listed = await list();
    } catch (err) {
      if (page || !isBadRequest(err) || until <= today) throw err;
      until = today;
      listed = await list();
      await store.setScorecardsToToday();
    }
    const items = listed.items.filter((item) => !!item.answeredScorecardId);
    return { listed: { items, cursor: listed.cursor }, until };
  } catch (err) {
    if (err instanceof TooLarge) warnTooLarge(SCORECARD, `${by}s of ${from} to ${to}`);
    else if (!page || !isBadRequest(err)) throw err;
    return { refused: err, until };
  }
}

/** Goes on from there; what failed on the way is reported, unless it was warned about. */
function goOn(at: At, failed?: unknown): Step {
  if (!failed || failed instanceof TooLarge) return { cursor: at };
  throw new WentOn(failed instanceof Error ? failed.message : String(failed), at);
}

/** A page of the sweep's window, or some of what was not in it. */
async function sweep(run: PassRun, at: At, today: string): Promise<Step> {
  const { ctx, store } = run;
  const state = at.sweep?.window ? at.sweep : await nextWindow(run, at.sweep, today);
  const window = state?.window;
  if (!state || !window) return { done: true, next: at };
  const { from, to, page, pages = 0 } = window;
  const save = (next: Sweep, failed?: unknown) => goOn({ ...at, sweep: next }, failed);
  /** Where the round goes on after this window. */
  const after = (): Sweep => {
    return { begun: state.begun, to: from, days: Math.min(2 * state.days, WEEK) };
  };

  /** Some of what the window, read to its end, did not have. False: there was none left. */
  const removeUnseen = async (until: string): Promise<boolean> => {
    const range = { from, to: doneTo(window, until) };
    const gone = await store.unseenScorecards(NAME, range, UNSEEN);
    // While the listing gave its pages, one may have moved from a page not read yet to one that was.
    // It is still in Gong, and comes back in the next round.
    await removeAll(ctx, store, SCORECARD, gone);
    return gone.length > 0;
  };

  if (window.listed) return save((await removeUnseen(window.until!)) ? state : after());
  if (run.left <= RESERVE) return { done: true, next: at, noRequestsLeft: true };

  // What was seen before this listing began does not count.
  if (!page) await store.beginWindow(NAME);
  const { listed, refused, until } = await ask(run, window, "call");
  if (refused instanceof TooLarge) return save(after());
  if (refused) {
    const days = (Date.parse(to) - Date.parse(from)) / DAY;
    // Fewer days have fewer pages, that may be read before the cursor is refused. The others come
    // after them.
    if (days > 1) {
      const half = Math.ceil(days / 2);
      return save({ ...state, days: half, window: { from: addDays(to, -half), to } });
    }
    if (await mayRestart(store, NAME, pages)) {
      return save({ ...state, window: { from, to } });
    }
    return save(after(), refused);
  }

  // Also those not written: they are not gone.
  await store.saw(NAME, listed!.items.map(idOf));
  // Before the last page is placed: one that pear always refuses would keep them readable.
  if (!listed!.cursor) await removeUnseen(until);
  await mirror(run, listed!.items);
  const next = { from, to, until, page: listed!.cursor, pages: pages + 1 };
  if (next.page) return save({ ...state, window: next });
  await store.clearRestarts(NAME);
  return save({ ...state, window: { ...next, listed: true } });
}

/**
 * The sweep with its next window; undefined when today's round is at its end. It goes no further
 * back than the oldest call mirrored, as there is no use for scorecards without their call.
 */
async function nextWindow(
  { store }: PassRun,
  state: Sweep | undefined,
  today: string,
): Promise<Sweep | undefined> {
  const oldest = (await store.oldestCall())?.slice(0, 10);
  if (!oldest) return undefined;
  if (state && state.to > oldest) return { ...state, window: windowOf(state, oldest) };
  // A small company's would otherwise go round many times just after midnight.
  if (state?.begun === today) return undefined;
  const round: Sweep = { begun: today, to: addDays(today, 1), days: WEEK };
  return { ...round, window: windowOf(round, oldest) };
}

function windowOf({ to, days }: Sweep, oldest: string): Range {
  const from = addDays(to, -days);
  return { from: from > oldest ? from : oldest, to };
}

/**
 * Places the scorecards. Some can't be written yet, as the space may still have older readers, or
 * the call is to be read again first: the days of their calls are owed.
 */
async function mirror(run: PassRun, items: AnsweredScorecard[]): Promise<void> {
  const { ctx, store, now } = run;
  if (items.length === 0) return;
  const people = await store.people();
  if (!people) throw new Error("gong connector: users and profiles come before scorecards");
  const callIds = [...new Set(items.map((item) => item.callId).filter((id) => !!id) as string[])];
  const calls = new Map((await store.call(callIds)).map((call) => [call.id, call]));
  const keys = [...calls.values()].flatMap((call) => call.key ?? []);
  const specs = new Map((await store.specsOf(keys)).map(({ key, spec }) => [key, spec]));

  const copies = new Map<string, string[]>();
  for (const { id, key } of await store.locations(SCORECARD, items.map(idOf))) {
    copies.set(id, [...(copies.get(id) ?? []), key]);
  }
  const placed: Placed[] = [];
  const away: string[] = [];
  const unsettled = new Set<string>();
  for (const item of items) {
    const id = idOf(item);
    const call = calls.get(item.callId ?? "");
    const callSpec = specs.get(call?.key ?? "") as CallsSpec | undefined;
    if (call?.contentAt === 0) unsettled.add(call.id);
    if (!call || !callSpec) {
      away.push(id);
      continue;
    }
    const spec = specOf(item, callSpec);
    if (call.contentAt > 0) {
      placed.push({ collection: SCORECARD, id, spec, value: item, parent: call.id });
      continue;
    }
    // The call may be about to leave that space, as one made private does: nothing more goes where
    // its readers are, and what is there stays only if it still belongs with them.
    const key = await spaceKey(spec);
    if (copies.get(id)?.some((at) => at !== key)) away.push(id);
  }
  await removeAll(ctx, store, SCORECARD, away.filter((id) => copies.has(id)));
  const { held } = await placeAll(ctx, store, new Rules(people), placed);
  const callOf = new Map(placed.map((item) => [item.id, item.parent!]));
  for (const { id } of held) unsettled.add(callOf.get(id)!);
  await store.oweDays([...unsettled], now + UNSETTLED_MS);
}

const idOf = (item: AnsweredScorecard) => item.answeredScorecardId;

/** Whom its visibility names. Any not named here is for the reviewer alone. */
function specOf(item: AnsweredScorecard, call: CallsSpec): Spec {
  const reviewed = item.reviewedUserId ?? undefined;
  switch (item.visibilityType) {
    case "PUBLIC":
      return { kind: "scorecards", call, readers: "call" };
    case "MANAGERS":
      return { kind: "scorecards", call, readers: "managers", user: reviewed };
    case "MANAGERS_AND_REVIEWEE":
      return { kind: "scorecards", call, readers: "managersAndUser", user: reviewed };
    // PRIVATE. And OPT_IN_USERS: Gong's API does not say whom it was shown to.
    default:
      return { kind: "scorecards", call, readers: "user", user: item.reviewerUserId ?? undefined };
  }
}
