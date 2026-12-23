// The pass over answered scorecards. Gong lists them by when their call started, so it reads them a
// month at a time, a page a step, newest first. Who reads one depends on its call: a scorecard whose
// call is not mirrored is left out, and comes with a later run once it is.
//
// The passes over calls take a call's scorecards out when it moves, and make this pass due. They
// come back here, by a run that began after that.

import { Rules } from "./access.ts";
import { monthBefore, restartWindow } from "./calls.ts";
import type { PassRun, Step } from "./people.ts";
import type { PassName } from "./schedule.ts";
import type { AnsweredScorecard, Page, Range } from "./source.ts";
import {
  NS,
  placeAll,
  removeAll,
  spaceKey,
  type CallsSpec,
  type Placed,
  type Spec,
} from "./spaces.ts";

const SCORECARD = `${NS}.answeredScorecard`;
const NAME = "scorecards" satisfies PassName;
/** Scorecards taken out in one step. */
const UNSEEN = 500;

const DAY = 24 * 3_600_000;
/** A month that ended this long ago is an old one: a day does not begin with it. */
const RECENT_MS = 7 * DAY;

/** A month being listed, as saved between steps. */
interface Window {
  range: Range;
  /** Gong's cursor for the next page, and how many were read. */
  page?: string;
  pages?: number;
}
/** Where a run stands: in a month, or past the last. */
type At =
  | {
      window: Window;
      /** The UTC day it last began with the newest month: the day requests are counted by. */
      day: number;
      /** An older month left when that day began, to go on with after the newest. */
      later?: Window;
    }
  | { listed: true };

/**
 * Every scorecard of the calls mirrored; those Gong lists no more go at the end of a run. A run of
 * more requests than a day has takes days: each begins with the newest scorecards again.
 */
export async function scorecardsPass(run: PassRun): Promise<Step> {
  const { store, client, now } = run;
  const day = Math.floor(now / DAY);
  let at = run.cursor as At | undefined;
  if (at && "listed" in at) return takeOutUnseen(run, at);
  if (!at || (at.day < day && isOld(at.window.range, now))) {
    const range = await monthTo(run, now);
    if (!range) return { done: true };
    // What a run before this one saw does not count.
    if (!at) await store.beginWindow(NAME);
    at = { window: { range }, day, later: at?.window };
  }

  const { window, later } = at;
  const { range, page, pages = 0 } = window;
  let listed: Page<AnsweredScorecard>;
  try {
    listed = await client.answeredScorecards(range, page);
  } catch (err) {
    if (!page) throw err;
    await restartWindow(store, NAME, pages, err);
    return { cursor: { ...at, window: { range } } satisfies At };
  }
  const items = listed.items.filter((item) => !!item.answeredScorecardId);
  await mirror(run, items);
  await store.saw(NAME, items.map((item) => item.answeredScorecardId));
  if (listed.cursor) {
    const next: Window = { range, page: listed.cursor, pages: pages + 1 };
    return { cursor: { ...at, window: next } satisfies At };
  }
  await store.clearRestarts(NAME);
  const next = await monthTo(run, Date.parse(range.from));
  // The months between were read on the days before.
  if (later && (!next || isOld(next, now))) return { cursor: { window: later, day } satisfies At };
  return { cursor: (next ? { ...at, window: { range: next } } : { listed: true }) satisfies At };
}

const isOld = (range: Range, now: number) => now - Date.parse(range.to) > RECENT_MS;

/**
 * The month that ends at `to`; none before the chosen date, or the oldest call if that is earlier:
 * a scorecard on a call this has is only gone if Gong was asked for it.
 */
async function monthTo({ store }: PassRun, to: number): Promise<Range | undefined> {
  const oldest = await store.oldestCall();
  const since = Date.parse(await store.since());
  return monthBefore(to, oldest === undefined ? since : Math.min(since, Date.parse(oldest)));
}

async function mirror({ ctx, store }: PassRun, items: AnsweredScorecard[]): Promise<void> {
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
  for (const item of items) {
    const id = idOf(item);
    const call = calls.get(item.callId ?? "");
    const callSpec = specs.get(call?.key ?? "") as CallsSpec | undefined;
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
  // Those held back are written by the next run: nothing says that they were read.
  await placeAll(ctx, store, new Rules(people), placed);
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

/** Every month was listed to its end: takes out what was in none. */
async function takeOutUnseen({ ctx, store }: PassRun, at: At): Promise<Step> {
  const gone = await store.unseenRecords(NAME, SCORECARD, UNSEEN);
  if (gone.length === 0) return { done: true };
  await removeAll(ctx, store, SCORECARD, gone);
  return { cursor: at };
}
