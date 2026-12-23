// The passes over calls and their transcripts. Gong lists calls only by when they started, so each
// pass lists windows of time, one page a step. A call may be listed by several passes: whichever
// comes first places it, and the others find it done.
//
// A call whose people or privacy changed leaves its old space, with its transcript and scorecards,
// before anything is written and before Gong is asked for more. One missing from a window that was
// listed to its end is asked for by id, and removed only if Gong then says it has no such call.

import { Rules } from "./access.ts";
import type { PassName } from "./handlers.ts";
import type { PassRun, Step } from "./people.ts";
import { CursorExpired, GongError, TooLarge, type GongCall, type Range } from "./source.ts";
import { batches, NS, placeAll, removeAll, spaceKey, type CallsSpec } from "./spaces.ts";

const CALL = `${NS}.call`;
const TRANSCRIPT = `${NS}.transcript`;
const SCORECARD = `${NS}.answeredScorecard`;

const HOUR = 3_600_000;
const DAY = 24 * HOUR;

/** Content read by id is read again once older. */
const REFRESH_MS = 4 * HOUR;
/** Calls that started since are asked for a missing transcript by every pass that lists them. */
const YOUNG_MS = 30 * DAY;
/** Unseen calls asked for in one step: one request, unless some are missing. */
const UNSEEN = 100;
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
  /** Every page was listed: the calls not seen are to be asked for. */
  listed?: boolean;
}

interface Pass {
  name: PassName;
  /** Lists calls with their content. */
  content: boolean;
  /** Reads content again once it is old, where a listing came without. */
  refresh?: boolean;
  /** Asks for a missing transcript however old the call is. */
  everyTranscript?: boolean;
  /** The window after `last`, or the first; none when the pass is done. */
  next(run: PassRun, last?: Range): Promise<Range | undefined>;
  /** The window was listed, and its unseen calls were settled. */
  finished?(run: PassRun, range: Range): Promise<void>;
}

/** The calls of the last 2 days, with content and transcripts. */
export const recentPass = (run: PassRun): Promise<Step> => step(RECENT, run);
/** The calls of the last 30 days, checked for privacy, people and deletion. */
export const monthPass = (run: PassRun): Promise<Step> => step(MONTH, run);
/** Every call mirrored so far, checked the same way, newest month first. */
export const allPass = (run: PassRun): Promise<Step> => step(ALL, run);
/** The calls not read yet, back to the chosen date, newest month first. */
export const backfillPass = (run: PassRun): Promise<Step> => step(BACKFILL, run);

const RECENT: Pass = {
  name: "recent",
  content: true,
  refresh: true,
  everyTranscript: true,
  next: async (run, last) => (last ? undefined : lastDays(run, 2)),
};

const MONTH: Pass = {
  name: "month",
  content: false,
  next: async (run, last) => (last ? undefined : lastDays(run, 30)),
};

const ALL: Pass = {
  name: "all",
  content: false,
  next: async ({ store, now }, last) => {
    const to = await store.backfilledTo();
    return to ? monthBefore(last ? Date.parse(last.from) : now, Date.parse(to)) : undefined;
  },
};

const BACKFILL: Pass = {
  name: "backfill",
  content: true,
  everyTranscript: true,
  // From the store, not from the last window: the chosen date may have changed since.
  next: async ({ store, now }) => {
    const to = await store.backfilledTo();
    return monthBefore(to ? Date.parse(to) : now, Date.parse(await store.since()));
  },
  finished: ({ store }, range) => store.setBackfilledTo(range.from),
};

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
    const range = await pass.next(run);
    if (!range) return { done: true };
    at = { range };
  }
  return at.listed ? settleUnseen(pass, run, at) : listPage(pass, run, at);
}

async function listPage(pass: Pass, run: PassRun, at: Window): Promise<Step> {
  const { range, page } = at;
  const content = pass.content && !at.withoutContent;
  const begun = at.begun ?? (await run.store.beginWindow(pass.name));
  let listed: { items: GongCall[]; cursor?: string };
  try {
    listed = await run.client.calls(range, content, page);
  } catch (err) {
    // From the window's start either way: a cursor belongs to the listing that gave it.
    if (content && err instanceof TooLarge) return { cursor: { range, withoutContent: true } };
    if (page && isBadRequest(err)) {
      return { cursor: { range, withoutContent: at.withoutContent } satisfies Window };
    }
    throw err;
  }
  await mirror(pass, run, range, listed.items, content);
  await run.store.sawCalls(pass.name, idsOf(listed.items));
  const next: Window = { ...at, begun, page: listed.cursor, listed: !listed.cursor };
  return { cursor: next };
}

/** Whatever it says, the cursor is all that the first page's request did not have. */
const isBadRequest = (err: unknown) =>
  err instanceof CursorExpired || (err instanceof GongError && err.status === 400);

/**
 * Asks by id for calls the window should have had. Those Gong does not return are gone, or being
 * processed again; the others only changed their date, say. Then the next window.
 */
async function settleUnseen(pass: Pass, run: PassRun, at: Window): Promise<Step> {
  const { store, client } = run;
  const { range } = at;
  const unseen = (await store.unseenCalls(pass.name, range, at.begun!)).slice(0, UNSEEN);
  if (unseen.length > 0) {
    const found = await client.callsById(unseen, pass.content);
    const has = new Set(idsOf(found));
    const gone = unseen.filter((id) => !has.has(id));
    await takeOut(run, gone);
    await store.forgetCalls(gone);
    await mirror(pass, run, range, found, pass.content);
    await store.sawCalls(pass.name, idsOf(found));
    // Perhaps there are more.
    return { cursor: at };
  }
  await pass.finished?.(run, range);
  const next = await pass.next(run, range);
  return next ? { cursor: { range: next } satisfies Window } : { done: true };
}

/**
 * Brings the calls' records to what Gong has. `content`: they were asked for with their content;
 * otherwise it is read by id for those that need it. gotContent comes last, so that a call whose
 * step did not end is taken as new again, and asked for its transcript whatever its age.
 */
async function mirror(
  pass: Pass,
  run: PassRun,
  range: Range,
  listed: GongCall[],
  content: boolean,
): Promise<void> {
  if (listed.length === 0) return;
  const { ctx, store, client, now } = run;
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
  const isNew = (id: string) => !known.get(id)?.contentAt;
  const wanted = listed.filter(({ metaData: { id } }) => {
    if (isNew(id)) return true;
    const { key, contentAt } = known.get(id)!;
    if (pass.refresh && now - contentAt > REFRESH_MS) return true;
    // It came with its content, so it costs nothing; but one too large to keep still is.
    return content && key !== undefined;
  });
  const read = content ? wanted : await client.callsById(idsOf(wanted), true);
  // The answer is newer than the listing.
  const moved = content ? new Set<string>() : await leaveOldSpaces(run, read);

  // One that came without its content, as too large, must not replace a record that may have it.
  // With no hash, what is there is not known, and may be nothing.
  const bare = idsOf(read.filter((call) => !hasContent(call)));
  const copies = bare.length > 0 ? await store.locations(CALL, bare) : [];
  const kept = new Set(copies.filter((at) => at.hash !== null).map((at) => at.id));
  const records = read.filter((call) => !kept.has(call.metaData.id));
  await placeAll(
    ctx,
    store,
    rules,
    records.map((call) => ({
      collection: CALL,
      id: call.metaData.id,
      spec: specOf(call),
      value: withoutCrm(call),
    })),
  );

  // One that is new and was not returned is not there yet: neither is its transcript.
  const there = new Map(
    [...listed.filter((call) => !isNew(call.metaData.id)), ...read].map((c) => [c.metaData.id, c]),
  );
  const missing = [...there].filter(([id, { metaData }]) => {
    if (isNew(id) || moved.has(id)) return true;
    if (known.get(id)!.transcript) return false;
    return pass.everyTranscript || now - Date.parse(metaData.started) < YOUNG_MS;
  });
  for (const part of batches(missing.map(([id]) => id), TRANSCRIPTS)) {
    const { transcripts, tooLarge } = await client.transcripts(part);
    for (const id of tooLarge) {
      console.warn("gong connector: transcript too large for pear's proxy", {
        collection: TRANSCRIPT,
        id,
        bytes: "over 5 MB",
      });
    }
    await placeAll(
      ctx,
      store,
      rules,
      transcripts.map((value) => ({
        collection: TRANSCRIPT,
        id: value.callId,
        spec: specOf(there.get(value.callId)!),
        value,
      })),
    );
    await store.gotTranscript([...transcripts.map((t) => t.callId), ...tooLarge]);
  }
  await store.gotContent(idsOf(read));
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

/** Takes out the calls that are in another space than they belong in, and says which. */
async function leaveOldSpaces(run: PassRun, calls: GongCall[]): Promise<Set<string>> {
  const { store } = run;
  const target = new Map<string, string>();
  for (const call of calls) target.set(call.metaData.id, await spaceKey(specOf(call)));
  const ids = [...target.keys()];
  // Transcripts too: that of a call too large to keep has no call beside it.
  const copies = [...(await store.locations(CALL, ids)), ...(await store.locations(TRANSCRIPT, ids))];
  const moved = new Set(copies.filter((at) => at.key !== target.get(at.id)).map((at) => at.id));
  if (moved.size > 0) {
    // First, as after a crash nothing would say that their scorecards went.
    await store.makeDue("scorecards" satisfies PassName);
    await store.leavingSpace([...moved]);
    await takeOut(run, [...moved]);
  }
  return moved;
}

/** Removes calls with all that hangs on them. The calls go last: by them a retry finds the rest. */
async function takeOut({ ctx, store }: PassRun, ids: string[]): Promise<void> {
  if (ids.length === 0) return;
  await removeAll(ctx, store, SCORECARD, await store.childrenOf(SCORECARD, ids));
  await removeAll(ctx, store, TRANSCRIPT, ids);
  await removeAll(ctx, store, CALL, ids);
}
