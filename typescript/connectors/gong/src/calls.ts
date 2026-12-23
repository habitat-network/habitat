// The passes over calls and their transcripts. Gong lists calls only by when they started, so each
// pass lists windows of time, one page a step. A call may be listed by several passes: whichever
// comes first places it, and the others find it done.
//
// A call whose people or privacy changed leaves its old space, with its transcript and scorecards,
// before anything is written and before Gong is asked for more. One missing from a window that was
// listed to its end is asked for by id, and removed only if Gong then says it has no such call.

import { Rules } from "./access.ts";
import type { PassRun, Step } from "./people.ts";
import type { PassName } from "./schedule.ts";
import { CursorExpired, GongError, TooLarge, type GongCall, type Range } from "./source.ts";
import {
  batches,
  heldSpaces,
  NS,
  placeAll,
  removeAll,
  spaceKey,
  type CallsSpec,
} from "./spaces.ts";
import type { KnownCall } from "./store.ts";

const CALL = `${NS}.call`;
const TRANSCRIPT = `${NS}.transcript`;
const SCORECARD = `${NS}.answeredScorecard`;

const HOUR = 3_600_000;
const DAY = 24 * HOUR;

/** Content read by id is read again once older; as long, a listing is not tried with content. */
const REFRESH_MS = 4 * HOUR;
/** The wait before a transcript is asked for a second time; it doubles with each try. */
const RETRY_MS = HOUR / 4;
const MAX_RETRY_MS = DAY;
/** Then it is not asked for again: many calls never get one, and each asking costs a request. */
const MAX_TRIES = 20;
/** A window started again this often without a page gained is not going to end. */
const MAX_RESTARTS = 3;
/** Unseen calls asked for in one step: one request, unless some are missing. */
const UNSEEN = 100;
/** Calls whose content is read, placed and marked before the next are read. */
const CONTENTS = 25;
/** Transcripts held at once: a request's. A Worker has 128 MB, and each may be megabytes. */
const TRANSCRIPTS = 50;

/** A window being listed, as saved between steps. Without `begun`, it is listed from its start. */
interface Window {
  range: Range;
  /** A page with content was too large: list without, and read content by id. */
  withoutContent?: boolean;
  /** From beginWindow. */
  begun?: number;
  /** Gong's cursor for the next page. */
  page?: string;
  /** Pages listed since it began. */
  pages?: number;
  /**
   * Every page was listed: the calls not seen are to be asked for. A window that starts so is never
   * listed: only the calls already known in it are asked for.
   */
  listed?: boolean;
}

interface Pass {
  name: PassName;
  /** Lists calls with their content. */
  content: boolean;
  /**
   * Lists the same calls again and again. So where listings come without content, it is read again
   * once old; and that a page was too large is remembered, not found out by each run.
   */
  refresh?: boolean;
  /** The window after `last`, or the first; none when the pass is done. */
  next(run: PassRun, last?: Range): Promise<Window | undefined>;
  /** The window was listed, and its unseen calls were settled. */
  finished?(run: PassRun, range: Range): Promise<void>;
}

/** The calls of the last 2 days, with content and transcripts. */
export const recentPass = (run: PassRun): Promise<Step> => step(RECENT, run);
/** The calls of the last 30 days, checked for privacy, people and deletion. */
export const monthPass = (run: PassRun): Promise<Step> => step(MONTH, run);
/** Every call mirrored so far, checked the same way, newest month first, the oldest by id. */
export const allPass = (run: PassRun): Promise<Step> => step(ALL, run);
/** The calls not read yet, back to the chosen date, newest month first. */
export const backfillPass = (run: PassRun): Promise<Step> => step(BACKFILL, run);

const RECENT: Pass = {
  name: "recent",
  content: true,
  refresh: true,
  next: async (run, last) => (last ? undefined : windowOf(await lastDays(run, 2))),
};

const MONTH: Pass = {
  name: "month",
  content: false,
  next: async (run, last) => (last ? undefined : windowOf(await lastDays(run, 30))),
};

const ALL: Pass = {
  name: "all",
  content: false,
  next: async ({ store, now }, last) => {
    const to = await store.backfilledTo();
    if (!to) return undefined;
    const floor = Date.parse(to);
    const end = last ? Date.parse(last.from) : now;
    if (end > floor) return windowOf(monthBefore(end, floor));
    // Known calls from before that are of another Gong company, connected until lately, or changed
    // their date. Listed, that time would bring in calls from before the date the admin chose.
    const oldest = (await store.firstSyncOpen()) ? undefined : await store.oldestCall();
    const known = windowOf(oldest ? rangeOf(Date.parse(oldest), end) : undefined);
    return known && { ...known, listed: true };
  },
};

const BACKFILL: Pass = {
  name: "backfill",
  content: true,
  // From the store, not from the last window: the chosen date may have changed since.
  next: async ({ store, now }) => {
    const to = await store.backfilledTo();
    const since = Date.parse(await store.since());
    return windowOf(monthBefore(to ? Date.parse(to) : now, since));
  },
  finished: ({ store }, range) => store.setBackfilledTo(range.from),
};

const windowOf = (range?: Range): Window | undefined => range && { range };

/** The time from `from` to `to`; none if it is empty. */
function rangeOf(from: number, to: number): Range | undefined {
  if (from >= to) return undefined;
  return { from: new Date(from).toISOString(), to: new Date(to).toISOString() };
}

/** The part of a UTC calendar month that ends at `to`, back to `floor` at most. */
function monthBefore(to: number, floor: number): Range | undefined {
  // `to` is exclusive: the first instant of a month ends the one before.
  const end = new Date(to - 1);
  return rangeOf(Math.max(floor, Date.UTC(end.getUTCFullYear(), end.getUTCMonth())), to);
}

/**
 * The last days, but nothing from before the chosen date, unless the first sync read further back:
 * those calls are kept, so they are still checked.
 */
async function lastDays({ store, now }: PassRun, days: number): Promise<Range | undefined> {
  const since = Date.parse(await store.since());
  const read = await store.backfilledTo();
  const floor = read ? Math.min(since, Date.parse(read)) : since;
  return rangeOf(Math.max(now - days * DAY, floor), now);
}

/** One page of a listing, or one request's worth of calls it lacked. Safe to repeat. */
async function step(pass: Pass, run: PassRun): Promise<Step> {
  let at = run.cursor as Window | undefined;
  if (!at) {
    const first = await pass.next(run);
    if (!first) return { done: true };
    at = { ...first, withoutContent: await startsWithoutContent(pass, run) };
  }
  return at.listed ? settleUnseen(pass, run, at) : listPage(pass, run, at);
}

async function startsWithoutContent(pass: Pass, { store, now }: PassRun): Promise<boolean> {
  if (!pass.refresh) return false;
  const last = await store.pageTooLargeAt();
  return last !== undefined && now - last < REFRESH_MS;
}

async function listPage(pass: Pass, run: PassRun, at: Window): Promise<Step> {
  const { range, page, pages = 0 } = at;
  const content = pass.content && !at.withoutContent;
  const begun = at.begun ?? (await run.store.beginWindow(pass.name));
  let listed: { items: GongCall[]; cursor?: string };
  try {
    listed = await run.client.calls(range, content, page);
  } catch (err) {
    // From the window's start either way: a cursor belongs to the listing that gave it.
    if (content && err instanceof TooLarge) {
      if (pass.refresh) await run.store.pageTooLarge();
      return { cursor: { range, withoutContent: true } satisfies Window };
    }
    if (!page || !isBadRequest(err)) throw err;
    if (!(await mayRestart(run.store, pass.name, pages))) throw err;
    return { cursor: { range, withoutContent: at.withoutContent } satisfies Window };
  }
  await mirror(pass, run, range, listed.items, content);
  await run.store.saw(pass.name, idsOf(listed.items));
  const next: Window = {
    ...at,
    begun,
    page: listed.cursor,
    pages: pages + 1,
    listed: !listed.cursor,
  };
  return { cursor: next };
}

/**
 * Whether to list again from its start a listing whose cursor Gong refused after so many pages:
 * not if that happened too often.
 */
export async function mayRestart(
  store: PassRun["store"],
  listing: string,
  pages: number,
): Promise<boolean> {
  if ((await store.restarted(listing, pages)) <= MAX_RESTARTS) return true;
  // The saved cursor may still be the refused one: later, it must be able to start again.
  await store.clearRestarts(listing);
  return false;
}

/**
 * That Gong refused the cursor, if on a later page. Whatever it says, the cursor is all that the
 * first page's request did not have.
 */
export const isBadRequest = (err: unknown) =>
  err instanceof CursorExpired || (err instanceof GongError && err.status === 400);

/**
 * Asks by id for calls the window should have had. Those Gong does not return are gone, or being
 * processed again; the others only changed their date, say. Then the next window.
 */
async function settleUnseen(pass: Pass, run: PassRun, at: Window): Promise<Step> {
  const { store, client } = run;
  const { range } = at;
  const begun = at.begun ?? (await store.beginWindow(pass.name));
  const unseen = (await store.unseenCalls(pass.name, range, begun)).slice(0, UNSEEN);
  if (unseen.length > 0) {
    const found = await client.callsById(unseen, false);
    const has = new Set(idsOf(found));
    const gone = unseen.filter((id) => !has.has(id));
    await takeOut(run, gone);
    await store.forgetCalls(gone);
    await mirror(pass, run, range, found, false);
    await store.saw(pass.name, idsOf(found));
    // Perhaps there are more.
    return { cursor: { ...at, begun } satisfies Window };
  }
  await store.clearRestarts(pass.name);
  await pass.finished?.(run, range);
  const next = await pass.next(run, range);
  return next ? { cursor: next } : { done: true };
}

/**
 * Brings the calls' records to what Gong has. `content`: they were asked for with their content;
 * otherwise it is read by id for those that need it.
 */
async function mirror(
  pass: Pass,
  run: PassRun,
  range: Range,
  listed: GongCall[],
  content: boolean,
): Promise<void> {
  if (listed.length === 0) return;
  const { store, client, now } = run;
  const people = await store.people();
  if (!people) throw new Error("gong connector: users and profiles come before calls");
  const rules = new Rules(people);

  await store.noteCalls(
    listed.map(({ metaData: { id, started, workspaceId = "" } }) => ({
      id,
      // Without a date it could never be missed: it started where it was listed.
      started: Number.isNaN(Date.parse(started)) ? range.from : started,
      workspace: workspaceId,
    })),
  );
  await leaveOldSpaces(run, listed);

  const known = new Map((await store.call(idsOf(listed))).map((call) => [call.id, call]));
  const held = await heldCalls(store, listed);
  const isNew = (id: string) => !known.get(id)?.contentAt;
  const toPlace = listed.filter(({ metaData: { id } }) => {
    if (isNew(id)) return true;
    const { key, contentAt } = known.get(id)!;
    if (pass.refresh && now - contentAt > REFRESH_MS) return true;
    // It came with its content, so it costs nothing; but one too large to keep still is.
    return content && key !== undefined;
  });
  // Not even read: that would cost requests on every run while it lasts. The first run after it
  // does, also one that lists without content: this one may be the last that sees it.
  const wanted = toPlace.filter((call) => !held.has(call.metaData.id));
  await store.owesContent(idsOf(toPlace.filter((call) => held.has(call.metaData.id))));

  // The calls that are mirrored, by where. A new one Gong does not return is not, nor one held
  // back: nor is its transcript to be.
  const specs = new Map<string, CallsSpec>();
  for (const call of listed) {
    const { id } = call.metaData;
    if (!isNew(id) && !held.has(id)) specs.set(id, specOf(call));
  }
  const place = async (calls: GongCall[]) => {
    const back = await placeCalls(run, rules, calls);
    const placed = calls.filter((call) => !back.has(call.metaData.id));
    for (const id of back) specs.delete(id);
    for (const call of placed) specs.set(call.metaData.id, specOf(call));
    await store.gotContent(idsOf(placed));
    await store.owesContent([...back]);
  };
  if (content) await place(wanted);
  else {
    for (const part of batches(idsOf(wanted), CONTENTS)) {
      const read = await client.callsById(part, true);
      // The answer is newer than the listing.
      await leaveOldSpaces(run, read);
      await place(read);
    }
  }
  await mirrorTranscripts(run, rules, specs);
}

/** The ids of the calls whose space is to have nothing new put in it for now. */
async function heldCalls(store: PassRun["store"], calls: GongCall[]): Promise<Set<string>> {
  const specs = new Map<string, CallsSpec>();
  const keys = new Map<string, string>();
  for (const call of calls) {
    const spec = specOf(call);
    const key = await spaceKey(spec);
    specs.set(key, spec);
    keys.set(call.metaData.id, key);
  }
  const held = await heldSpaces(store, specs);
  return new Set([...keys].filter(([, key]) => held.has(key)).map(([id]) => id));
}

/**
 * Places the calls, except that one that came without its content, as too large, does not replace a
 * record that may have it. It can only where the hash is null, say after a crash or while pear
 * refused the space: what is there is then not known. It may be nothing, so the call is written,
 * and a fuller record that was there after all is lost. Gives the ids of those held back.
 */
async function placeCalls(
  { ctx, store }: PassRun,
  rules: Rules,
  calls: GongCall[],
): Promise<Set<string>> {
  const bare = idsOf(calls.filter((call) => !hasContent(call)));
  const copies = bare.length > 0 ? await store.locations(CALL, bare) : [];
  const kept = new Set(copies.filter((at) => at.hash !== null).map((at) => at.id));
  const items = calls
    .filter((call) => !kept.has(call.metaData.id))
    .map((call) => ({
      collection: CALL,
      id: call.metaData.id,
      spec: specOf(call),
      value: withoutCrm(call),
    }));
  const { held } = await placeAll(ctx, store, rules, items);
  return new Set(held.map((r) => r.id));
}

/** Asks for the transcripts that are missing and due, and puts each beside its call. */
async function mirrorTranscripts(
  run: PassRun,
  rules: Rules,
  specs: Map<string, CallsSpec>,
): Promise<void> {
  const { ctx, store, client, now } = run;
  // Read only now: a call that moved meanwhile starts again.
  const due = (await store.call([...specs.keys()])).filter((call) => isTranscriptDue(call, now));
  for (const part of batches(due, TRANSCRIPTS)) {
    const { transcripts, tooLarge } = await client.transcripts(part.map((call) => call.id));
    for (const id of tooLarge) {
      console.warn("gong connector: transcript too large for pear's proxy", {
        collection: TRANSCRIPT,
        id,
        bytes: "over 5 MB",
      });
    }
    const items = transcripts.map((value) => ({
      collection: TRANSCRIPT,
      id: value.callId,
      spec: specs.get(value.callId)!,
      value,
    }));
    const { held } = await placeAll(ctx, store, rules, items);
    const got = new Set([...transcripts.map((t) => t.callId), ...tooLarge]);
    const without = part.filter((call) => !got.has(call.id));
    // Gong has it, so that is no try; and it is still to be read.
    for (const { id } of held) got.delete(id);
    const last = without.filter((call) => call.tries + 1 >= MAX_TRIES).map((call) => call.id);
    // Before it is noted that they will not be asked for again.
    await removeUnsettled(run, [...tooLarge, ...last]);
    await store.gotTranscript([...got]);
    await store.noTranscript(without.map((call) => call.id));
  }
}

function isTranscriptDue({ transcript, tries, askedAt }: KnownCall, now: number): boolean {
  if (transcript || tries >= MAX_TRIES) return false;
  return tries === 0 || now - askedAt >= Math.min(RETRY_MS * 2 ** (tries - 1), MAX_RETRY_MS);
}

/** Removes those of the transcripts that may not be what was last written, and never will be. */
async function removeUnsettled({ ctx, store }: PassRun, ids: string[]): Promise<void> {
  if (ids.length === 0) return;
  const unsettled = (await store.locations(TRANSCRIPT, ids)).filter((at) => at.hash === null);
  if (unsettled.length === 0) return;
  await removeAll(ctx, store, TRANSCRIPT, unsettled.map((at) => at.id));
}

const idsOf = (calls: GongCall[]) => [...new Set(calls.map((call) => call.metaData.id))];

/** The call's space: its owner and those who attended, not those only invited. */
function specOf({ metaData, parties }: GongCall): CallsSpec {
  const attended = (parties ?? []).filter((party) => party.methods?.includes("Attendee"));
  const people = [metaData.primaryUserId, ...attended.map((party) => party.userId)];
  return {
    kind: "calls",
    workspace: metaData.workspaceId ?? "",
    // Not said to be open, it is private.
    private: metaData.isPrivate !== false,
    people: [...new Set(people.filter((id) => !!id) as string[])].sort(),
  };
}

const hasContent = ({ content, interaction, collaboration }: GongCall) =>
  !!(content ?? interaction ?? collaboration);

/** Not asked for, and never to be stored: nothing says who may see CRM data, and media expires. */
function withoutCrm(call: GongCall): Record<string, unknown> {
  const without = ({ context: _, media: __, ...rest }: Record<string, unknown>) => rest;
  return { ...without({ ...call }), parties: call.parties?.map((party) => without({ ...party })) };
}

/** Takes out the calls that are in another space than they belong in. */
async function leaveOldSpaces(run: PassRun, calls: GongCall[]): Promise<void> {
  const { store } = run;
  const target = new Map<string, string>();
  for (const call of calls) target.set(call.metaData.id, await spaceKey(specOf(call)));
  const ids = [...target.keys()];
  // Transcripts too: that of a call too large to keep has no call beside it.
  const copies = [...(await store.locations(CALL, ids)), ...(await store.locations(TRANSCRIPT, ids))];
  const away = copies.filter((at) => at.key !== target.get(at.id));
  if (away.length === 0) return;
  const moved = [...new Set(away.map((at) => at.id))];
  // That also owes their scorecards, as after a crash nothing would say that they went.
  await store.leavingSpace(moved);
  await takeOut(run, moved);
}

/** Removes calls with all that hangs on them. The calls go last: by them a retry finds the rest. */
async function takeOut({ ctx, store }: PassRun, ids: string[]): Promise<void> {
  if (ids.length === 0) return;
  await removeAll(ctx, store, SCORECARD, await store.childrenOf(SCORECARD, ids));
  await removeAll(ctx, store, TRANSCRIPT, ids);
  await removeAll(ctx, store, CALL, ids);
}
