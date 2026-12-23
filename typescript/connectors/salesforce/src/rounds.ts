// Rounds: every connection describes and lists every chosen object, page by page, and what that
// finds is placed. What a page shows someone lost is taken from them at once; what they gained waits
// until every connection is done with the object, so that a record is placed once and not once a
// member. progress.ts says what is next, and keeps how far each listing is: a step can be the last
// of a tick, or die, after any call.
//
// A failure takes nobody's access: it ends that listing for this round, and what it did not reach
// stays as last known. Only Salesforce's word that a member cannot use the object does, given by a
// describe, or the end of their connection.
//
// The limit of this: what a describe said holds until the next, in the next round at the latest. A
// field hidden from a member in between is still copied for them, also in records that they list
// after it; not in those that change, as then they are described anew (poll.ts). A page and a
// describe are two calls, so asking more often makes this shorter, but never nothing.

import { PearError, RetryAfter } from "@habitat-network/connector-sdk";

import { applyOwed, askEach, hasEnded, matchUsers } from "./connections.ts";
import type { Question } from "./edits.ts";
import { viewOf, type Describe } from "./objects.ts";
import { placeObject } from "./place.ts";
import type { Turn } from "./progress.ts";
import {
  batches,
  halts,
  isOver,
  orgWaits,
  pauseFor,
  reasonOf,
  runAll,
  toldToWait,
  type Run,
} from "./run.ts";
import { placeSchemas } from "./schemas.ts";
import { noAccess, SalesforceRefused, type PartResult } from "./source.ts";

/** Users in one fetch, of which one call holds five. */
const FETCH = 200;
const FETCHES = 5;

/**
 * One call's worth for each of up to `parallel` connections, then what that lost, then one object
 * that is ready to be placed. `placing` is the run for that, as fetching records may have calls of
 * its own: a round must not wait for all of them, or its listings would grow too old.
 *
 * True when there is nothing more to do now: the round is over, or no calls are left, or what is left
 * waits, for a connection to be asked again, say; store.round() tells which. Throws when every
 * connection is told to wait, or none may be used. Until one may be asked again it still takes away
 * what people lost, and does nothing else.
 *
 * It asks run.more() before each call and looks at the time in between, but a call that began runs
 * to its end, as does a batch of placeObject's.
 */
export async function roundStep(run: Run, parallel: number, placing = run): Promise<boolean> {
  try {
    return await step(run, parallel, placing);
  } catch (err) {
    await pauseFor(run, err);
    throw err;
  }
}

async function step(all: Run, parallel: number, placing: Run): Promise<boolean> {
  const { ctx, store } = all;
  const rests = await store.resting();
  const quiet = (some: Run) => ({ ...some, more: () => false });
  const run = rests ? quiet(all) : all;
  const fetches = rests ? quiet(placing) : placing;
  if (await store.expire()) await applyOwed(run);
  let asked = false;
  let limited: RetryAfter | undefined;
  try {
    asked = await ask(run, parallel);
  } catch (err) {
    // Losses need no calls. But when no connection may be used, nothing is to be changed.
    if (!(err instanceof RetryAfter)) throw err;
    limited = err;
  }
  await placeLosses(limited ? quiet(fetches) : fetches);
  if (limited) throw limited;
  if (isOver(run)) return false;

  // Also when no record can be fetched now: the round ends only after that, and the next is to come.
  const next = await store.nextPlacing(fetches.more() ? undefined : "gains");
  if (next) {
    if (next.gains) await store.finishObject(next.object);
    await store.trying(next.object);
    const { done, error } = await place(fetches, next.object);
    await store.tried(next.object, error, done);
    return false;
  }
  if (asked) return false;
  if (!run.more()) return true;
  const round = await store.round();
  if (!round || round.finishedAt !== undefined) return true;
  if (await readUsers(run)) return false;
  // Also for members who joined since, or whose email changed.
  if (await store.endRound()) await matchUsers(ctx);
  return true;
}

// ---- Asking --------------------------------------------------------------------

type Answer = { described: Record<string, Describe | Error> } | { pages: PartResult[] };

/** Whether anything was asked. */
async function ask(run: Run, parallel: number): Promise<boolean> {
  const { store } = run;
  if (isOver(run) || !run.more()) return false;
  const turns = await store.nextTurns(parallel);
  if (turns.length === 0) return false;
  const asked = await store.question();
  await askEach<Turn, Answer>(
    run,
    turns,
    (turn) => call(run, turn),
    (turn, got) => take(run, turn, got, asked),
  );
  return true;
}

async function call(run: Run, turn: Turn): Promise<Answer> {
  const client = run.client(turn.slot);
  if ("ask" in turn) return { described: await client.describe(turn.ask) };
  return { pages: await client.run(turn.list.map((l) => ({ kind: "list" as const, ...l }))) };
}

/** Stores what a connection answered. */
async function take(
  run: Run,
  turn: Turn,
  got: Answer | { err: unknown },
  asked: Question,
): Promise<void> {
  const { store } = run;
  const { slot } = turn;
  if ("err" in got) {
    // Salesforce failed for another reason than that it is busy.
    if (!(got.err instanceof PearError)) await store.unlimited(slot);
    if (await hasEnded(run, slot, got.err)) return;
    const why = reasonOf(got.err);
    if ("ask" in turn) for (const object of turn.ask) await store.failListing(slot, object, why);
    else for (const { object } of turn.list) await store.failPage(slot, object, why);
    return;
  }
  await store.unlimited(slot);
  if ("described" in got) {
    for (const [object, d] of Object.entries(got.described)) {
      await takeDescribe(run, slot, object, d, asked);
    }
    return;
  }
  if ("ask" in turn) return;
  for (const [i, { object, after }] of turn.list.entries()) {
    const page = got.pages[i]!;
    if ("rows" in page) {
      await store.savePage(slot, object, after, page.rows, page.done, asked);
      continue;
    }
    const err = "error" in page ? page.error : new Error("salesforce: not a listing's answer");
    if (err instanceof SalesforceRefused && err.code === "INVALID_QUERY_LOCATOR") {
      await store.restartListing(slot, object, err.code);
      continue;
    }
    if (!noAccess(err)) {
      await store.failPage(slot, object, reasonOf(err));
      continue;
    }
    // That they cannot use the object is believed once a describe says so too.
    await store.failListing(slot, object, reasonOf(err));
    await store.describeSoon(slot, object);
  }
}

async function takeDescribe(
  { store }: Run,
  slot: number,
  object: string,
  d: Describe | Error,
  asked: Question,
): Promise<void> {
  if (d instanceof Error) {
    if (noAccess(d)) await store.described(slot, object, null, undefined, asked);
    else await store.failListing(slot, object, reasonOf(d));
    return;
  }
  const view = await viewOf(d);
  await store.described(slot, object, view ?? null, view && d, asked);
}

// ---- Placing -------------------------------------------------------------------

/** Takes from people what pages and answers showed they lost. One object that fails stops no other. */
export async function placeLosses(run: Run): Promise<void> {
  const { store } = run;
  for (const { object, held } of await store.lossesToPlace()) {
    if (isOver(run)) return;
    const { done } = await place(held ? { ...run, more: () => false } : run, object);
    await store.placedLosses(object, done);
  }
}

/**
 * Places what of the object is known to need it, all of it if that is owed, and its object records.
 * What fails, or is not finished, stays owed, and comes again after the other objects.
 */
export async function place(
  run: Run,
  object: string,
): Promise<{ done: boolean; error: string | null }> {
  let done = false;
  const works = [
    async () => void (done = await placeObject(run, object, "changed")),
    () => placeSchemas(run, object),
  ];
  try {
    await runAll(works, (work) => work());
    return { done, error: null };
  } catch (err) {
    if (halts(err)) throw err;
    const code = reasonOf(err);
    console.warn("salesforce connector: could not place", { object, code });
    return { done: false, error: code };
  }
}

// ---- Users ---------------------------------------------------------------------

/**
 * Reads the emails of some of the org's users, to link them to members. Only once the round has
 * nothing else to ask. Whether there were any.
 */
async function readUsers(run: Run): Promise<boolean> {
  const { store } = run;
  const some = await store.usersToRead(FETCH * FETCHES);
  if (!some) return false;
  const { slot, ids } = some;
  const fields = ["Id", "Email", "IsActive", "SystemModstamp"];
  const parts = batches(ids, FETCH).map((list) => {
    return { kind: "fetch" as const, object: "User", fields, ids: list };
  });
  let read: Record<string, unknown>[] = [];
  try {
    const answers = await run.client(slot).run(parts);
    read = answers.flatMap((a) => ("records" in a ? a.records : []));
  } catch (err) {
    if (await toldToWait(run, slot, err)) {
      if (await orgWaits(run)) throw err;
      return true;
    }
    if (halts(err)) throw err;
    // The next round tries again.
    await hasEnded(run, slot, err);
  }
  await store.saveUsers(
    ids,
    read.map((r) => ({
      id: String(r.Id),
      stamp: String(r.SystemModstamp),
      ...(typeof r.Email === "string" ? { email: r.Email } : {}),
      active: r.IsActive === true,
    })),
  );
  return true;
}
