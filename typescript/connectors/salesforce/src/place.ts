// Carrying a plan out: records are fetched as each view's readers see them, deleted from the spaces
// they leave, and only then put in others. Runs under the tick's lease: two at once would undo each
// other.
//
// What people lose goes first, and never waits for Salesforce: narrower readers are stored, and
// records are deleted where someone may no longer read them, before anything is fetched. What they
// gain comes last: a space gets more readers only when each record that leaves it has left, and
// every copy in it is current.
//
// The store is told of each step before pear is, so whatever a crash or a refusal leaves undone is
// found again. That is why one failure does not stop the rest: the others go on, their spaces are
// opened, and the first error is thrown at the end.

import {
  ConnectionUnavailable,
  isSpaceNotFound,
  PearError,
  PUT_BATCH,
  RetryAfter,
  spaceUri,
  type Did,
  type GroupContext,
  type RecordPut,
  type SpaceUri,
} from "@habitat-network/connector-sdk";

import { bits, type Bits } from "./bits.ts";
import { collectionOf, NS, objectRecord, recordValue, type Describe } from "./objects.ts";
import { planObject, type Change, type Home, type Lot, type Plan, type Space } from "./plan.ts";
import { noAccess, SalesforceRefused, type Listed, type SalesforceClient } from "./source.ts";
import type { AsyncSalesforceStore } from "./store-rpc.ts";
import type { ViewRow } from "./store.ts";

export const RECORDS_SPACE_TYPE = `${NS}.records`;
export const OBJECT_COLLECTION = `${NS}.object`;

export interface Run {
  ctx: GroupContext<"content">;
  store: AsyncSalesforceStore;
  now: number;
  client(slot: number): SalesforceClient;
  /** Whether the tick may still make calls to Salesforce. */
  more(): boolean;
}

/** Records of one step, and spaces in one store call. */
const BATCH = 500;
/** Ids in one fetch (source.ts), of which one call holds five. */
const FETCH = 200;
/** Connections asked for the same records before they are left for later. */
const MAX_TRIES = 3;
/** Spaces in one apply message. */
const APPLY_BATCH = 25;
/** One RPC takes 32 MiB; a character is at most 3 bytes, so this leaves plenty of room. */
const MAX_BYTES = 4_000_000;
/**
 * Pear refuses a record over 1 MiB of CBOR (internal/spaces/util.go). Its size as JSON, in UTF-8,
 * is close to that and seldom less.
 */
const MAX_RECORD_BYTES = 1_000_000;

export const spaceOf = (group: Did, key: string): SpaceUri =>
  spaceUri(group, RECORDS_SPACE_TYPE, key);

/** Splits items into lists of at most `count`, and MAX_BYTES unless one alone has more. */
function batches<T>(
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

const bytesOf = (value: unknown) => new TextEncoder().encode(JSON.stringify(value)).length;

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
const halts = (err: unknown) =>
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
async function resolveMissing({ ctx, store }: Run): Promise<void> {
  // One call takes them all: those that fail stay, and would be listed again and again.
  await runAll(await store.missingSpaces(Number.MAX_SAFE_INTEGER), async ({ key }) => {
    await ctx.pear.createClosedSpace(RECORDS_SPACE_TYPE, key);
    await store.found(key);
  });
}

async function put(run: Run, space: Space, records: RecordPut[]): Promise<void> {
  try {
    await run.ctx.pear.putRecords(spaceOf(run.ctx.group, space.key), records);
  } catch (err) {
    // Deleted by someone else, or refused: the next placement asks for it again.
    if (isSpaceNotFound(err)) await run.store.missing(space.key);
    throw err;
  }
}

async function deleteSpaces(run: Run, spaces: Space[]): Promise<void> {
  await runAll(spaces, async (s) => {
    await run.ctx.pear.deleteSpace(spaceOf(run.ctx.group, s.key));
    await run.store.dropSpaces([s.id]);
  });
}

// ---- Records -----------------------------------------------------------------

/** What was fetched of some records, for one view. */
interface Fetched {
  records: Map<string, Record<string, unknown>>;
  /** Too large to be passed on by pear's proxy. */
  tooLarge: Set<string>;
  /** The connection asked reads these no more. */
  unread: string[];
}

/** A record as it goes to pear. */
interface Copy {
  put: RecordPut;
  bytes: number;
}

type Row = Listed & { written: boolean };

/** One placement of one object. */
class Placement {
  private readonly run: Run;
  private readonly object: string;
  private readonly errors: unknown[] = [];
  /** Nothing more is asked of Salesforce, or moved. */
  private stopped = false;
  private unfinished = false;
  private views = new Map<string, ViewRow>();
  private readonly describes = new Map<string, Describe>();
  private spaces = new Map<number, Space>();
  /** By the name the plan gives them. */
  private readonly made = new Map<string, Space>();
  /** Spaces that hold a record that should have left, or may not be current: nobody is added. */
  private readonly blocked = new Set<number>();
  /** Connections that cannot be used at all now. */
  private readonly unavailable = new Set<number>();

  constructor(run: Run, object: string) {
    this.run = run;
    this.object = object;
  }

  async carryOut(full: boolean): Promise<boolean> {
    const { ctx, store } = this.run;
    await this.attempt(() => resolveMissing(this.run));

    const lots = await store.lots(this.object, full ? undefined : "changed");
    const views = await store.views(this.object);
    this.views = new Map(views.map((v) => [v.hash, v]));
    const slots = Object.fromEntries(views.map((v) => [v.hash, v.slots]));
    await this.readSpaces();
    const plan = planObject(lots, [...this.spaces.values()], slots);
    await this.setReaders(plan.narrow);

    await this.leaveWaiting();
    const homes: Home[] = [];
    for (const home of plan.homes) {
      const rest = await this.leaveLost(home);
      if (rest) homes.push(rest);
    }

    // Narrowing unsettled some, and nothing may be written to those until pear has the readers.
    await this.readSpaces();
    for (const home of homes) {
      if (home.held) this.unfinished = true;
      else await this.place(home);
    }

    await this.widen(plan);
    if (!this.stopped) await this.attempt(() => this.deleteEmpty());
    if (this.errors.length > 0) throw this.errors[0];
    if (full && !this.unfinished) await store.endPlacing(this.object);
    return !this.unfinished;
  }

  /** Whether the work was done; if not, it is still owed, and its error is thrown at the end. */
  private async attempt(work: () => Promise<void>): Promise<boolean> {
    try {
      await work();
      return true;
    } catch (err) {
      this.errors.push(err);
      if (halts(err)) this.stopped = true;
      return false;
    }
  }

  private async readSpaces(): Promise<void> {
    this.spaces = new Map((await this.run.store.spaces(this.object)).map((s) => [s.id, s]));
  }

  private async setReaders(rows: Change[]): Promise<void> {
    if (rows.length === 0) return;
    await this.run.store.setReaders(rows);
    const all = [...this.spaces.values(), ...this.made.values()];
    const keys = new Map(all.map((s) => [s.id, s.key]));
    await queueApply(this.run.ctx, [...new Set(rows.map((r) => keys.get(r.space)!))]);
  }

  /** The lot's records stay where they are for now. */
  private leaveForLater(lot: Lot): void {
    this.unfinished = true;
    for (const id of lot.spaces) this.blocked.add(id);
  }

  private async deleteFrom(ids: string[], spaces: number[]): Promise<void> {
    const { ctx } = this.run;
    const collection = collectionOf(this.object);
    for (const id of spaces) {
      // One the store does not know has no records.
      const space = this.spaces.get(id);
      if (!space) continue;
      const keys = ids.map((rkey) => ({ collection, rkey }));
      await ctx.pear.deleteRecords(spaceOf(ctx.group, space.key), keys);
    }
  }

  // ---- What people lose ----

  /** Records that wait to be checked leave the spaces where someone reads them who should not. */
  private async leaveWaiting(): Promise<void> {
    const { store } = this.run;
    while (!this.stopped) {
      const some = await store.mustLeave(this.object, BATCH);
      if (some.length === 0) return;
      let done = true;
      for (const { ids, from } of some) {
        const left = await this.attempt(async () => {
          await store.willWrite(this.object, ids, []);
          await this.deleteFrom(ids, from);
          await store.left(this.object, ids, from);
        });
        done &&= left;
      }
      // They would be listed again.
      if (!done) return;
    }
  }

  /**
   * Deletes a lot's records where someone still reads them who should not, or everywhere if nobody
   * should. Returns what is left to do for the lot; undefined when that is nothing, or must wait.
   */
  private async leaveLost(home: Home): Promise<(Home & { left?: true }) | undefined> {
    const { store } = this.run;
    const { lot, to } = home;
    const nobody = to.length === 0;
    const from = nobody ? lot.spaces : (home.lost ?? []);
    if (from.length === 0) return home;
    for (;;) {
      if (this.stopped) return void this.leaveForLater(lot);
      const ids = (await store.inLot(this.object, lot, BATCH)).map((r) => r.id);
      if (ids.length === 0) break;
      const done = await this.attempt(async () => {
        await store.willWrite(this.object, ids, []);
        await this.deleteFrom(ids, from);
        if (nobody) await store.forget(this.object, ids);
        else await store.left(this.object, ids, from);
      });
      if (!done) return void this.leaveForLater(lot);
    }
    if (nobody) return undefined;
    // The store knows the lot by the spaces it is in.
    const spaces = lot.spaces.filter((id) => !from.includes(id));
    return { ...home, lot: { ...lot, spaces }, left: true };
  }

  // ---- What people gain ----

  /** Puts a lot's records in the spaces they belong in, and only there. */
  private async place(home: Home & { left?: true }): Promise<void> {
    const { run, object } = this;
    const { lot, to } = home;
    const stays = to.length === lot.spaces.length && to.every((h) => lot.spaces.includes(+h));
    if (stays && !lot.stale && !home.left) return;
    // In no space, one that is not flagged is too large. Those that stay do not leave the lot.
    const only = stays || lot.spaces.length === 0 ? "unwritten" : undefined;
    for (;;) {
      if (this.stopped) return this.leaveForLater(lot);
      const rows = await run.store.inLot(object, lot, BATCH, only);
      if (rows.length === 0) return;
      for (const current of [true, false]) {
        const some = rows.filter((r) => r.written === current);
        if (some.length === 0) continue;
        if (!(await this.placeSome(home, some, current))) return this.leaveForLater(lot);
      }
    }
  }

  /** `current`: their copies are, so only what is new needs one. False: they wait for later. */
  private async placeSome({ lot, to }: Home, rows: Row[], current: boolean): Promise<boolean> {
    const { store } = this.run;
    const into = to.filter((h) => !(current && lot.spaces.includes(+h)));
    // Someone who is about to lose the space could still read what is put in it.
    if (into.some((h) => typeof h === "number" && !this.spaces.get(h)?.settled)) return false;

    const copies = new Map<string | number, Map<string, Copy>>();
    const left = new Map(rows.map((r) => [r.id, r.stamp]));
    const tooLarge = new Set<string>();
    for (const home of into) {
      const view = this.viewOf(home);
      if (left.size === 0) break;
      const got = await this.fetch(view, bits.and(lot.readers, view.slots), [...left.keys()]);
      if (!got) return false;
      // One reader fewer: such a record belongs elsewhere now, where the others read it.
      if (got.unread.length > 0) this.leaveForLater(lot);
      const { own, changed } = await this.copiesOf(view, got, left);
      copies.set(home, own);
      // Its copies, if any, may be of an older version than is known.
      if (changed.length > 0) {
        await store.check(this.object, changed);
        for (const id of lot.spaces) this.blocked.add(id);
      }
      for (const id of [...left.keys()]) {
        if (got.tooLarge.has(id)) tooLarge.add(id);
        if (!own.has(id)) left.delete(id);
      }
    }

    const stamps = Object.fromEntries(rows.map((r) => [r.id, r.stamp]));
    if (tooLarge.size > 0) {
      const ids = [...tooLarge];
      const done = await this.attempt(async () => {
        await store.willWrite(this.object, ids, []);
        await this.deleteFrom(ids, lot.spaces);
        await store.placed(this.object, ids, [], lot.readers, stamps);
      });
      if (!done) return false;
    }

    const ids = [...left.keys()];
    if (ids.length === 0) return !this.stopped;
    return this.attempt(async () => {
      const spaces = new Map<string | number, Space>();
      for (const h of to) spaces.set(h, await this.spaceFor(h));
      await store.willWrite(this.object, ids, into.map((h) => spaces.get(h)!.id));
      await this.deleteFrom(ids, lot.spaces.filter((id) => !to.includes(id)));
      for (const [h, own] of copies) {
        for (const part of batches(ids.map((id) => own.get(id)!), PUT_BATCH, (c) => c.bytes)) {
          await put(this.run, spaces.get(h)!, part.map((c) => c.put));
        }
      }
      const there = [...spaces.values()].map((s) => s.id);
      await store.placed(this.object, ids, there, lot.readers, stamps);
    });
  }

  /** The view of a home, by its space's id or its name in the plan. */
  private viewOf(home: number | string): ViewRow {
    const hash = typeof home === "number" ? this.spaces.get(home)!.view : home.split(":")[1]!;
    return this.views.get(hash)!;
  }

  /** The space of a home; a new one is made once, with no readers until widen. */
  private async spaceFor(home: number | string): Promise<Space> {
    if (typeof home === "number") return this.spaces.get(home)!;
    const known = this.made.get(home);
    if (known) return known;
    const space = await this.run.store.addSpace(this.object, this.viewOf(home).hash);
    await this.run.ctx.pear.createClosedSpace(RECORDS_SPACE_TYPE, space.key);
    this.made.set(home, space);
    return space;
  }

  /**
   * The records as the view's readers see them, through one of them. Undefined when none answered:
   * they are left as they are, for later.
   */
  private async fetch(view: ViewRow, readers: Bits, ids: string[]): Promise<Fetched | undefined> {
    const { store, client, more } = this.run;
    let failure: unknown;
    let tries = 0;
    for (const slot of bits.slots(readers)) {
      if (this.unavailable.has(slot)) continue;
      if (tries++ === MAX_TRIES || !more()) break;
      try {
        const got = await this.fetchAs(client(slot), view, ids);
        if (got.unread.length > 0) await store.answered(slot, this.object, got.unread, []);
        return got;
      } catch (err) {
        failure = err;
        if (halts(err)) {
          this.errors.push(err);
          this.stopped = true;
          return undefined;
        }
        if (noAccess(err)) {
          await this.loseObject(slot);
          return undefined;
        }
        if (err instanceof ConnectionUnavailable) this.unavailable.add(slot);
        // They see fewer fields than the view has. Until that is known (describe), they still read
        // its spaces, so nothing that others fetch may go in there.
        if (err instanceof SalesforceRefused && err.code === "INVALID_FIELD") break;
      }
    }
    if (failure !== undefined) {
      const { name, code } = failure as Error & { code?: string };
      console.warn("salesforce connector: could not fetch", { object: this.object, name, code });
    }
    return undefined;
  }

  private async fetchAs(client: SalesforceClient, view: ViewRow, ids: string[]): Promise<Fetched> {
    const { object } = this;
    const { fields } = view;
    const parts = batches(ids, FETCH).map((some) => ({
      kind: "fetch" as const,
      object,
      fields,
      ids: some,
    }));
    const got: Fetched = { records: new Map(), tooLarge: new Set(), unread: [] };
    for (const answer of await client.run(parts)) {
      if ("error" in answer) throw answer.error;
      if (!("records" in answer)) throw new Error("salesforce: not the answer to a fetch");
      for (const r of answer.records) got.records.set(String(r.Id), r);
      for (const id of answer.tooLarge) got.tooLarge.add(id);
    }
    got.unread = ids.filter((id) => !got.records.has(id) && !got.tooLarge.has(id));
    return got;
  }

  /** The member sees the object no more. The plan counted on them, so the rest is for later. */
  private async loseObject(slot: number): Promise<void> {
    const { ctx, store } = this.run;
    this.stopped = true;
    this.unfinished = true;
    await store.setView(slot, this.object, null);
    await queueApply(ctx, await store.toApply(Number.MAX_SAFE_INTEGER));
  }

  /**
   * The copies to write of what was fetched; `stamps` are the versions listed. Any other version
   * may have other readers, so its record is `changed`, to be checked. What is too large for pear
   * is added to the fetched's tooLarge.
   */
  private async copiesOf(
    view: ViewRow,
    got: Fetched,
    stamps: Map<string, string>,
  ): Promise<{ own: Map<string, Copy>; changed: string[] }> {
    const describe = await this.describe(view.hash);
    const collection = collectionOf(this.object);
    const own = new Map<string, Copy>();
    const changed: string[] = [];
    for (const [rkey, record] of got.records) {
      if (record.SystemModstamp !== stamps.get(rkey)) {
        changed.push(rkey);
        continue;
      }
      const value = { ...recordValue(describe, record), $type: collection };
      const bytes = bytesOf(value);
      if (bytes > MAX_RECORD_BYTES) {
        const what = { object: this.object, id: rkey, bytes };
        console.warn("salesforce connector: record too large for pear; left out", what);
        got.tooLarge.add(rkey);
      } else {
        own.set(rkey, { put: { collection, rkey, value }, bytes });
      }
    }
    return { own, changed };
  }

  private async describe(hash: string): Promise<Describe> {
    const known = this.describes.get(hash) ?? (await this.run.store.describe(this.object, hash));
    if (!known) throw new Error(`salesforce connector: no describe of a view of ${this.object}`);
    this.describes.set(hash, known);
    return known;
  }

  /** Opens the new spaces, and those that nothing holds back. */
  private async widen(plan: Plan): Promise<void> {
    const rows = plan.widen.filter((c) => !this.blocked.has(c.space));
    if (rows.length < plan.widen.length || plan.held.length > 0) this.unfinished = true;
    for (const [name, space] of this.made) {
      rows.push({ space: space.id, readers: name.split(":")[2]! });
    }
    await this.setReaders(rows);
  }

  /** Those of other objects too, as an earlier crash may have left some. */
  private async deleteEmpty(): Promise<void> {
    await deleteSpaces(this.run, await this.run.store.emptySpaces(Number.MAX_SAFE_INTEGER));
  }
}

/**
 * Places an object's records: with "changed", those known to need it, unless an earlier full
 * placement did not finish; that is then done instead. True: nothing is left. False: call again in
 * a later step, not at once: it may wait for readers to be applied. Throws, once everything else is
 * done, when pear refused something, a limit was reached, or no connection may be used.
 *
 * What people lose is taken from them whatever more() says, as that needs no call to Salesforce.
 */
export async function placeObject(run: Run, object: string, only?: "changed"): Promise<boolean> {
  const full = await run.store.beginPlacing(object, only !== "changed");
  return new Placement(run, object).carryOut(full);
}

// ---- Object records ------------------------------------------------------------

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
  await attempt(async () =>
    deleteSpaces(run, await store.unusedSchemaSpaces(Number.MAX_SAFE_INTEGER)),
  );
  if (errors.length > 0) throw errors[0];
}

/**
 * Every space and record of an object that is no longer chosen. Nobody reads them since setObjects,
 * so this may stop early: false, call again.
 */
export async function removeObject(run: Run, object: string): Promise<boolean> {
  const { ctx, store } = run;
  const spaces = [...(await store.spaces(object)), ...(await store.schemaSpaces(object))];
  let done = true;
  await runAll(spaces, async (s) => {
    done &&= run.more();
    if (done) await ctx.pear.deleteSpace(spaceOf(ctx.group, s.key));
  });
  if (!done) return false;
  // At once, and last: until then the store names every space there may be.
  await store.forgetObject(object);
  return true;
}
