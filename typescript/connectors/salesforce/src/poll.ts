// Edits between rounds, in two kinds of steps. A poll asks one connection for each object's changed
// records. A check then asks every connection which of those it can read, and only when all have
// answered are they placed: an edit may have taken a record from someone who read it so far.
// edits.ts says whom to ask what, what an answer is good for, and who is not waited for.
//
// Like roundStep, a step can be the last of a tick, or die after any call, and may be taken in turns
// with the steps of a round: whatever it learned is stored at once, and the rest is asked again.
//
// With its answer each connection says anew which fields it sees, in the same call. So nobody is
// shown an edited record's new values in a field that was hidden from them before the edit.
//
// A record that Salesforce deleted is in no answer to a poll. It goes with the next round.

import { PearError, RetryAfter } from "@habitat-network/connector-sdk";

import { askEach, hasEnded } from "./connections.ts";
import { IDS, type Check, type Poll } from "./edits.ts";
import { viewOf } from "./objects.ts";
import { place, placeLosses } from "./rounds.ts";
import { batches, isOver, pauseFor, reasonOf, type Run } from "./run.ts";
import { noAccess, type Part, type PartResult } from "./source.ts";

/** Connections asked at once. */
const PARALLEL = 4;

type Got = PartResult[] | { err: unknown };

/** The run, but asking nothing, while the whole org waits. */
const unlessResting = async (run: Run): Promise<Run> =>
  (await run.store.resting()) ? { ...run, more: () => false } : run;

/**
 * Runs a step. When the group may use no connection, the time that readers last stands still. That
 * every connection was told to wait when it was asked last ends the step, but stops nothing else
 * while some may be asked again: one of those may be answered by now, and then nobody rests.
 */
async function guarded(run: Run, step: () => Promise<boolean>): Promise<boolean> {
  try {
    return await step();
  } catch (err) {
    if (err instanceof RetryAfter && !(await run.store.resting())) return true;
    await pauseFor(run, err);
    throw err;
  }
}

// ---- Polling -------------------------------------------------------------------

/**
 * One call for each of a few connections, about the objects that are still to be polled since
 * store.beginPoll. True when there is nothing more to ask now. Throws when there is nobody to ask, as
 * all are told to wait or none may be used. One object that fails holds up no other.
 */
export const pollStep = (run: Run): Promise<boolean> => guarded(run, () => poll(run));

async function poll(all: Run): Promise<boolean> {
  const run = await unlessResting(all);
  if (isOver(run)) return false;
  if (!run.more()) return true;
  const polls = await run.store.nextPolls(PARALLEL);
  if (polls.length === 0) return true;
  await askEach<Poll, PartResult[]>(
    run,
    polls,
    ({ slot, objects }) =>
      run.client(slot).run(objects.map((o) => ({ kind: "changed" as const, ...o }))),
    (turn, got) => takePoll(run, turn, got),
  );
  return false;
}

async function takePoll(run: Run, { slot, at, objects }: Poll, got: Got): Promise<void> {
  const { store } = run;
  if ("err" in got) {
    if (!(got.err instanceof PearError)) await store.unlimited(slot);
    // Another connection goes on where this one could not.
    if (await hasEnded(run, slot, got.err)) return;
    for (const { object } of objects) await store.pollFailed(slot, object, reasonOf(got.err));
    return;
  }
  // Also when it refuses each object.
  await store.unlimited(slot);
  for (const [i, { object, since }] of objects.entries()) {
    const page = got[i]!;
    if ("rows" in page && (page.done || page.rows.length > 0)) {
      await store.polled(slot, object, since, page.rows, page.done, at);
      continue;
    }
    const err = "error" in page ? page.error : new Error("salesforce: not a poll's answer");
    await store.pollFailed(slot, object, reasonOf(err));
    if (noAccess(err)) await store.describeSoon(slot, object);
  }
}

// ---- Checking ------------------------------------------------------------------

/**
 * One call for each of a few connections, about records that wait to be checked; then what somebody
 * lost by the answers, and one object of which all have answered for some. True when there is
 * nothing more to do now. It throws as pollStep does. What was lost is taken away also when no calls
 * are left.
 */
export const checkStep = (run: Run): Promise<boolean> => guarded(run, () => check(run));

async function check(all: Run): Promise<boolean> {
  const run = await unlessResting(all);
  const { store } = run;
  let asked = false;
  let limited: RetryAfter | undefined;
  try {
    asked = await ask(run);
  } catch (err) {
    if (!(err instanceof RetryAfter)) throw err;
    limited = err;
  }
  await placeLosses(limited ? { ...run, more: () => false } : run);
  if (limited) throw limited;
  if (isOver(run)) return false;
  if (!run.more()) return true;
  const object = await store.nextEdited();
  if (object === undefined) return !asked;
  await store.trying(object);
  const { done, error } = await place(run, object);
  await store.tried(object, error, done);
  return false;
}

/** Whether anything was asked. */
async function ask(run: Run): Promise<boolean> {
  if (isOver(run) || !run.more()) return false;
  const checks = await run.store.nextChecks(PARALLEL);
  if (checks.length === 0) return false;
  await askEach<Check, PartResult[]>(
    run,
    checks,
    ({ slot, about }) => run.client(slot).run(about.flatMap(partsFor)),
    (turn, got) => takeCheck(run, turn, got),
  );
  return true;
}

/** The describe comes first: what is hidden before a record is read is known of then. */
const partsFor = ({ object, ids }: Check["about"][number]): Part[] => [
  { kind: "describe", object },
  ...batches(ids, IDS).map((some) => ({ kind: "among" as const, object, ids: some })),
];

async function takeCheck(run: Run, turn: Check, got: Got): Promise<void> {
  const { store } = run;
  const { slot, about } = turn;
  const asked = { no: turn.no, at: turn.at };
  if ("err" in got) {
    if (!(got.err instanceof PearError)) await store.unlimited(slot);
    if (await hasEnded(run, slot, got.err)) return;
    for (const { object } of about) await failed(run, slot, object, got.err);
    return;
  }
  await store.unlimited(slot);
  let from = 0;
  for (const one of about) {
    const { object, ids } = one;
    const [first, ...lists] = got.slice(from, (from += partsFor(one).length));
    if (first && "error" in first && noAccess(first.error)) {
      await store.checked(slot, object, asked, ids, [], null);
      continue;
    }
    const bad = [first, ...lists].find((answer) => answer && "error" in answer);
    if (!first || !("describe" in first) || bad) {
      const err = bad && "error" in bad ? bad.error : new Error("salesforce: not a describe");
      await failed(run, slot, object, err);
      continue;
    }
    const rows = lists.flatMap((answer) => ("rows" in answer ? answer.rows : []));
    const view = await viewOf(first.describe);
    await store.checked(slot, object, asked, ids, rows, view ?? null, view && first.describe);
  }
}

/** The object's edited records are taken from the connection, once others have answered. */
async function failed({ store }: Run, slot: number, object: string, err: unknown): Promise<void> {
  console.warn("salesforce connector: could not check", { object, code: reasonOf(err) });
  await store.checkFailed(slot, object);
}
