// The object records, which say what fields an object has, and the removal of an object that is no
// longer chosen. Runs under the tick's lease, as placing records does.

import { NS, objectRecord } from "./objects.ts";
import type { Change, Space } from "./plan.ts";
import {
  bytesOf,
  deleteSpaces,
  halts,
  isOver,
  MAX_RECORD_BYTES,
  put,
  queueApply,
  RECORDS_SPACE_TYPE,
  resolveMissing,
  runAll,
  spaceOf,
  type Run,
} from "./run.ts";

export const OBJECT_COLLECTION = `${NS}.object`;

async function sha256(text: string): Promise<string> {
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(text));
  return [...new Uint8Array(digest, 0, 16)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

/**
 * The object records, one space per view. As with records, someone new reads the space only once
 * what is in it is for them too: it names the fields that all of the view's readers see. One whose
 * space waits for its readers is written by a later call.
 */
export async function placeSchemas(run: Run, object: string): Promise<void> {
  const { ctx, store } = run;
  const errors: unknown[] = [];
  const attempt = (work: () => Promise<void>) =>
    work().catch((err: unknown) => {
      if (halts(err)) throw err;
      errors.push(err);
    });
  await attempt(() => resolveMissing(run));

  const spaces = new Map((await store.schemaSpaces(object)).map((s) => [s.view, s]));
  const open: Change[] = [];
  const keys: string[] = [];
  for (const view of await store.views(object)) {
    if (isOver(run)) break;
    await attempt(async () => {
      const describe = await store.describe(object, view.hash);
      if (!describe) return;
      const value = { ...objectRecord(describe, view), $type: OBJECT_COLLECTION };
      const hash = await sha256(JSON.stringify(value));
      let space = spaces.get(view.hash);
      if (!space) {
        space = await store.addSpace(object, view.hash, "schema");
        // Only a new one. Were another gone from pear, this would make it without its readers, and
        // nothing would tell: writing to it does, also when a crash came before this.
        await ctx.pear.createClosedSpace(RECORDS_SPACE_TYPE, space.key);
      }
      if (space.holds !== hash) {
        if (!space.settled) return;
        await store.setHolds(space.id, "");
        const bytes = bytesOf(value);
        if (bytes > MAX_RECORD_BYTES) {
          console.warn("salesforce connector: object record too large for pear", { object, bytes });
          const old = [{ collection: OBJECT_COLLECTION, rkey: object }];
          await ctx.pear.deleteRecords(spaceOf(ctx.group, space.key), old);
        } else {
          await put(run, space, [{ collection: OBJECT_COLLECTION, rkey: object, value }]);
        }
        await store.setHolds(space.id, hash);
      }
      if (space.readers !== view.slots) {
        open.push({ space: space.id, readers: view.slots });
        keys.push(space.key);
      }
    });
  }
  if (open.length > 0) {
    await store.setReaders(open);
    await queueApply(ctx, keys);
  }
  await attempt(async () => {
    await deleteSpaces(run, await store.unusedSchemaSpaces(Number.MAX_SAFE_INTEGER));
  });
  if (errors.length > 0) throw errors[0];
}

/**
 * Every space and record of an object that is no longer chosen. Nobody reads them since setObjects,
 * so this stops when the run's time is over: false, call again.
 */
export async function removeObject(run: Run, object: string): Promise<boolean> {
  const { ctx, store } = run;
  const lists = [store.spaces(object), store.dyingSpaces(object), store.schemaSpaces(object)];
  const spaces = (await Promise.all(lists)).flat();
  const remove = (s: Space) => ctx.pear.deleteSpace(spaceOf(ctx.group, s.key));
  const done = await runAll(spaces, remove, run);
  if (!done) return false;
  // At once, and last: until then the store names every space there may be.
  await store.forgetObject(object);
  return true;
}
