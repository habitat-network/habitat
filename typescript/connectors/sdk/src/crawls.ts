// The end of a crawl, and the deletion of what it found gone. The deletion is
// a queue message of its own (closeCrawl sends it, removeGone does it): only
// it is retried when pear refuses, not the crawl's last page, whose work and
// whose next crawls would be repeated each time. A failure part way loses
// neither what was done nor what is still owed.

import { RetryAfter, type GroupContext } from "./context.ts";
import { PUT_BATCH, PearError } from "./pear.ts";
import { isSpaceNotFound } from "./records.ts";
import type { Bookkeeping } from "./state.ts";

/** Gone records to delete at a time: what one request to pear takes. */
export const GONE_CHUNK = PUT_BATCH;

const isRateLimit = (err: unknown) =>
  err instanceof RetryAfter || (err instanceof PearError && err.status === 429);

/** Refusals in a row after which pear is taken to refuse the whole session. */
const MAX_REFUSALS = 3;

const isRefusal = (err: unknown) =>
  err instanceof PearError && err.status === 403 && err.error === "NotAuthorized";

/**
 * Runs f on every item, whether or not it failed on the one before, and
 * returns the first failure. Thrown at once: a rate limit, which going on
 * would only make longer, and the first failure once pear refuses
 * MAX_REFUSALS items in a row, as it would the rest.
 */
export async function tryEach<T>(
  items: Iterable<T>,
  f: (item: T) => Promise<void>,
): Promise<{ error: unknown } | undefined> {
  let failed: { error: unknown } | undefined;
  let refusals = 0;
  for (const item of items) {
    try {
      await f(item);
      refusals = 0;
    } catch (error) {
      if (isRateLimit(error)) throw error;
      failed ??= { error };
      refusals = isRefusal(error) ? refusals + 1 : 0;
      if (refusals === MAX_REFUSALS) throw failed.error;
    }
  }
  return failed;
}

export interface Close {
  /**
   * What GroupState holds of a gone item that the next stage must not find,
   * dropped before it: the item's removal may take long, or keep failing.
   */
  atOnce?(key: string): Bookkeeping[];
  /** Enqueues the work that waits for the crawl's last page. */
  next?(): Promise<void>;
  /** Removal's done, for when nothing is gone and `work` is not sent. */
  done?: Bookkeeping[];
}

/**
 * Ends a crawl's last page: sends the next stage, then `work`, the content
 * message that deletes what the crawl found gone (by removeGone). With
 * nothing gone it ends the crawl and sends no message. The next stage goes
 * first: once `work` is sent the crawl may end at any time, and a retry of
 * the page would no longer find it.
 */
export async function closeCrawl(
  ctx: GroupContext,
  crawl: string,
  work: unknown,
  { atOnce, next, done }: Close = {},
): Promise<void> {
  const gone = await ctx.state.finishCrawl(crawl);
  if (atOnce && gone.length) await ctx.state.batch(gone.flatMap(atOnce));
  await next?.();
  if (gone.length) await ctx.enqueue("content", work);
  else await ctx.state.endCrawl(crawl, done);
}

export interface Removal {
  /** How many items remove takes at a time: GONE_CHUNK records, or one space. */
  size: number;
  /**
   * Deletes these items from pear, and enqueues what follows from that. Runs
   * again for the same items when it failed. If it finds the space gone, so
   * is all that was in it.
   */
  remove(keys: string[]): Promise<void>;
  /** What else GroupState holds of an item, dropped as it is forgotten. */
  forget?(key: string): Bookkeeping[];
  /** What GroupState holds of the whole scope, dropped once all of it is gone. */
  done?: Bookkeeping[];
}

/**
 * Deletes what the crawl found gone, and ends the crawl. Each chunk is
 * forgotten once it is deleted, so a retry goes on with the rest. One that
 * keeps failing does not hold up the others: its error is thrown last, and it
 * stays owed to the retry or the next crawl. An item remembered since the
 * crawl began has come back, and is left alone. Does nothing once a newer
 * crawl of the scope began: that one finds the same items.
 */
export async function removeGone(ctx: GroupContext, crawl: string, removal: Removal): Promise<void> {
  const { size, remove, forget, done } = removal;
  const gone = await ctx.state.finishCrawl(crawl);
  const chunks: string[][] = [];
  for (let i = 0; i < gone.length; i += size) chunks.push(gone.slice(i, i + size));
  const failed = await tryEach(chunks, async (chunk) => {
    // Asked again just before deleting: the ones before may have taken long.
    const keys = await ctx.state.stillGone(crawl, chunk);
    if (keys.length === 0) return;
    try {
      await remove(keys);
    } catch (err) {
      if (!isSpaceNotFound(err)) throw err;
    }
    await ctx.state.forgetGone(
      crawl,
      keys,
      forget && Object.fromEntries(keys.map((key) => [key, forget(key)])),
    );
  });
  if (failed) throw failed.error;
  await ctx.state.endCrawl(crawl, done);
}
