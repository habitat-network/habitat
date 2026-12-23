// What placing records and placing object records have in common: the run, and calls to pear whose
// failures the store must know of.

import {
  isSpaceNotFound,
  PearError,
  RetryAfter,
  spaceUri,
  type Did,
  type GroupContext,
  type RecordPut,
  type SpaceUri,
} from "@habitat-network/connector-sdk";

import { NS } from "./objects.ts";
import type { Space } from "./plan.ts";
import type { SalesforceClient } from "./source.ts";
import type { AsyncSalesforceStore } from "./store-rpc.ts";

export const RECORDS_SPACE_TYPE = `${NS}.records`;

export interface Run {
  ctx: GroupContext<"content">;
  store: AsyncSalesforceStore;
  now(): number;
  client(slot: number): SalesforceClient;
  /** Whether the tick may still make calls to Salesforce. */
  more(): boolean;
  /**
   * When to stop, on now()'s clock. Apart from more(), as what people lose is taken from them also
   * when no calls are left, and that can be a million records.
   */
  until: number;
  /** Records of one step, 500 if not given. Tests make it small. */
  batch?: number;
}

/** Whether the run's time is over. Asked between batches; the rest is for the next tick. */
export const isOver = (run: Run): boolean => run.now() >= run.until;

/** Spaces in one apply message. */
const APPLY_BATCH = 25;
/** One RPC takes 32 MiB; a character is at most 3 bytes, so this leaves plenty of room. */
const MAX_BYTES = 4_000_000;
/**
 * Pear refuses a record over 1 MiB of CBOR (internal/spaces/util.go). Its size as JSON, in UTF-8,
 * is close to that and seldom less.
 */
export const MAX_RECORD_BYTES = 1_000_000;

export const spaceOf = (group: Did, key: string): SpaceUri =>
  spaceUri(group, RECORDS_SPACE_TYPE, key);

/** Splits items into lists of at most `count`, and MAX_BYTES unless one alone has more. */
export function batches<T>(
  items: readonly T[],
  count: number,
  bytes: (item: T) => number = () => 0,
): T[][] {
  const out: T[][] = [];
  let size = 0;
  for (const item of items) {
    const last = out.at(-1);
    size += bytes(item);
    if (last && last.length < count && size <= MAX_BYTES) {
      last.push(item);
    } else {
      out.push([item]);
      size = bytes(item);
    }
  }
  return out;
}

export const bytesOf = (value: unknown) => new TextEncoder().encode(JSON.stringify(value)).length;

/** Asks the access lane to give pear the stored readers of these spaces. */
export async function queueApply(ctx: GroupContext, keys: string[]): Promise<void> {
  if (keys.length === 0) return;
  const bodies = batches(keys, APPLY_BATCH).map((part) => ({ t: "apply", keys: part }));
  await ctx.enqueueAll("access", bodies);
}

/**
 * Whether nothing more should be asked: a limit is reached, or the group's session may use none of
 * the connections.
 */
export const halts = (err: unknown) =>
  err instanceof RetryAfter ||
  (err instanceof PearError && (err.status === 429 || err.error === "NotAuthorized"));

/**
 * Runs each, though others fail, then throws the first failure: one space pear refuses must not
 * keep the rest as they are. After an error that halts, no more are run.
 */
export async function runAll<T>(items: readonly T[], run: (item: T) => Promise<void>) {
  const errors: unknown[] = [];
  for (const item of items) {
    try {
      await run(item);
    } catch (err) {
      if (halts(err)) throw err;
      errors.push(err);
    }
  }
  if (errors.length > 0) throw errors[0];
}

/** Asks pear again for every space it said it does not have, of any object. */
export async function resolveMissing({ ctx, store }: Run): Promise<void> {
  // One call takes them all: those that fail stay, and would be listed again and again.
  await runAll(await store.missingSpaces(Number.MAX_SAFE_INTEGER), async ({ key }) => {
    await ctx.pear.createClosedSpace(RECORDS_SPACE_TYPE, key);
    await store.found(key);
  });
}

export async function put(run: Run, space: Space, records: RecordPut[]): Promise<void> {
  try {
    await run.ctx.pear.putRecords(spaceOf(run.ctx.group, space.key), records);
  } catch (err) {
    // Deleted by someone else: the next placement asks for it again.
    if (isSpaceNotFound(err)) await run.store.missing(space.key);
    throw err;
  }
}

export async function deleteSpaces(run: Run, spaces: Space[]): Promise<void> {
  await runAll(spaces, async (s) => {
    await run.ctx.pear.deleteSpace(spaceOf(run.ctx.group, s.key));
    await run.store.dropSpaces([s.id]);
  });
}
