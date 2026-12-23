// Deleting what a crawl found gone from the source, so that a failure part
// way loses neither what was done nor what is still owed.

import { RetryAfter, type GroupContext } from "./context.ts";
import { PUT_BATCH, PearError } from "./pear.ts";
import type { Bookkeeping } from "./state.ts";

/** Gone records to delete at a time: what one request to pear takes. */
export const GONE_CHUNK = PUT_BATCH;

const isRateLimit = (err: unknown) =>
  err instanceof RetryAfter || (err instanceof PearError && err.status === 429);

/**
 * Runs f on every item, whether or not it failed on the one before, and
 * returns the first failure. Rethrown at once: a rate limit, which going on
 * would only make longer.
 */
export async function tryEach<T>(
  items: Iterable<T>,
  f: (item: T) => Promise<void>,
): Promise<{ error: unknown } | undefined> {
  let failed: { error: unknown } | undefined;
  for (const item of items) {
    try {
      await f(item);
    } catch (error) {
      if (isRateLimit(error)) throw error;
      failed ??= { error };
    }
  }
  return failed;
}

export interface Removal {
  /** How many items remove takes at a time: GONE_CHUNK records, or one space. */
  size: number;
  /**
   * Deletes these items from pear, and enqueues what follows from that. Runs
   * again for the same items when it failed.
   */
  remove(keys: string[]): Promise<void>;
  /** What else GroupState holds of an item, dropped as it is forgotten. */
  forget?(key: string): Bookkeeping[];
  /**
   * Enqueues the work that waits for the crawl to end. Runs even when a
   * deletion failed, so again on the retry.
   */
  next?(): Promise<void>;
}

/**
 * Deletes what the crawl found gone, and ends the crawl. Each chunk is
 * forgotten once it is deleted, so a retry goes on with the rest. One that
 * keeps failing holds up neither the others nor the next stage: its error is
 * thrown last, and it stays owed to the retry or the next crawl. An item
 * remembered since the crawl began has come back, and is left alone.
 */
export async function removeGone(ctx: GroupContext, crawl: string, removal: Removal): Promise<void> {
  const { size, remove, forget, next } = removal;
  const gone = await ctx.state.finishCrawl(crawl);
  const chunks: string[][] = [];
  for (let i = 0; i < gone.length; i += size) chunks.push(gone.slice(i, i + size));
  const failed = await tryEach(chunks, async (chunk) => {
    // Asked again just before deleting: the ones before may have taken long.
    const keys = await ctx.state.stillGone(crawl, chunk);
    if (keys.length === 0) return;
    await remove(keys);
    await ctx.state.forgetGone(
      crawl,
      keys,
      forget && Object.fromEntries(keys.map((key) => [key, forget(key)])),
    );
  });
  await next?.();
  if (failed) throw failed.error;
  await ctx.state.endCrawl(crawl);
}
