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
//
// A batch that fails is tried by halves, down to the record that fails by itself. That one is left
// out, and tried again later and later; otherwise one bad record would hold up all others for good.
// But when Salesforce or pear answers nothing at all, no record is to blame.

import {
  ConnectionUnavailable,
  isSpaceNotFound,
  PearError,
  PUT_BATCH,
  type RecordPut,
} from "@habitat-network/connector-sdk";

import { bits, type Bits } from "./bits.ts";
import { collectionOf, recordValue, type Describe } from "./objects.ts";
import { planObject, type Change, type Home, type Lot, type Plan, type Space } from "./plan.ts";
import {
  batches,
  bytesOf,
  deleteSpaces,
  halts,
  isOver,
  MAX_RECORD_BYTES,
  put,
  queueApply,
  RECORDS_SPACE_TYPE,
  resolveMissing,
  spaceOf,
  type Run,
} from "./run.ts";
import { noAccess, SalesforceRefused, type Listed, type SalesforceClient } from "./source.ts";
import type { ViewRow } from "./store.ts";

/** Records of one step. */
const BATCH = 500;
/** Ids in one fetch (source.ts), of which one call holds five. */
const FETCH = 200;
/** Connections asked for the same records before they are left for later, or tried by halves. */
const MAX_TRIES = 3;
/** Records that fail alone, one after the other, before the placement stops. */
const MAX_ALONE = 8;
/** How often one call plans an object again, as something changed that the plan counted on. */
const MAX_PASSES = 5;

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

/**
 * How it went for some records. "later": they stay as they are, for a later placement. "failed":
 * they could not be fetched, which may be one record's fault.
 */
type Outcome = "done" | "later" | "failed";

const isRefusal = (err: unknown) =>
  err instanceof PearError && err.status >= 400 && err.status < 500;

/** What may be logged of an error: its message can hold values. */
function codeOf(err: unknown): string {
  const { code, error, name } = err as { code?: unknown; error?: unknown; name?: string };
  return String(code ?? error ?? name);
}

/** One placement of one object, by one plan. */
class Placement {
  private readonly run: Run;
  private readonly object: string;
  private readonly batch: number;
  private readonly errors: unknown[];
  /** Nothing more is asked of Salesforce, or moved. */
  private stopped = false;
  private unfinished = false;
  /** The plan counted on something that is no more: the rest is for a new one, at once. */
  private outdated = false;
  private views = new Map<string, ViewRow>();
  private readonly describes = new Map<string, Describe>();
  private spaces = new Map<number, Space>();
  /** By the name the plan gives them. */
  private readonly made = new Map<string, Space>();
  /** Spaces that hold a record that should have left, or may not be current: nobody is added. */
  private readonly blocked = new Set<number>();
  /** Records sent to be checked: what was read of them before is of no use. */
  private readonly checking = new Set<string>();
  /** By connection: when a fetch through it failed last. */
  private failures = new Map<number, number>();
  /** Lots in a row for which nobody answered. */
  private silent = 0;
  /** Records in a row that failed by themselves: could not be fetched, or put. */
  private alone = 0;
  private refused = 0;
  /** The error of the last fetch that failed. */
  private failure: unknown;

  constructor(run: Run, object: string, errors: unknown[]) {
    this.run = run;
    this.object = object;
    this.batch = run.batch ?? BATCH;
    this.errors = errors;
  }

  async carryOut(full: boolean): Promise<boolean | "again"> {
    const { store } = this.run;
    await this.attempt(() => resolveMissing(this.run));

    const lots = await store.lots(this.object, full ? undefined : "changed");
    const views = await store.views(this.object);
    this.views = new Map(views.map((v) => [v.hash, v]));
    this.failures = new Map((await store.connections()).map((c) => [c.slot, c.failed ?? 0]));
    const slots = Object.fromEntries(views.map((v) => [v.hash, v.slots]));
    await this.readSpaces();
    const plan = planObject(lots, [...this.spaces.values()], slots);
    await this.setReaders(plan.narrow);
    await this.readSpaces();

    const deleted = await this.deleteWhole(plan, full);
    await this.leaveWaiting();
    // What someone still reads goes before what nobody does: there may be much of that.
    const homes: Home[] = [];
    const first = plan.homes.filter((home) => this.isRead(home));
    const others = plan.homes.filter((home) => !first.includes(home));
    for (const home of first) {
      const rest = await this.leaveLost(home);
      if (rest) homes.push(rest);
    }
    if (deleted.length > 0) {
      const done = await this.dropDeleted(deleted);
      return done && !this.stopped ? "again" : false;
    }
    for (const home of others) {
      const rest = await this.leaveLost(home);
      if (rest) homes.push(rest);
    }

    // Narrowing unsettled some, and nothing may be written to those until pear has the readers.
    await this.readSpaces();
    for (const home of homes) {
      if (home.held) this.unfinished = true;
      else await this.place(home);
    }
    if (this.outdated) return this.stopped ? false : "again";

    await this.widen(plan);
    if (this.ended()) this.unfinished = true;
    else await this.attempt(() => this.deleteEmpty());
    if (this.errors.length > 0 || this.unfinished) return false;
    if (full) await store.endPlacing(this.object);
    return true;
  }

  /** Whether the work was done; if not, it is still owed, and its error is thrown at the end. */
  private async attempt(work: () => Promise<void>): Promise<boolean> {
    try {
      await work();
      return true;
    } catch (err) {
      this.fail(err);
      return false;
    }
  }

  private fail(err: unknown): void {
    this.errors.push(err);
    if (halts(err)) this.stopped = true;
  }

  /** Whether the next batch is for another call, or another plan. */
  private ended(): boolean {
    return this.stopped || this.outdated || isOver(this.run);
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
    const made = new Map([...this.made.values()].map((s) => [s.id, s]));
    for (const id of spaces) {
      // One the store does not know has no records, or is being deleted with all of them.
      const space = this.spaces.get(id) ?? made.get(id);
      if (!space) continue;
      const keys = ids.map((rkey) => ({ collection, rkey }));
      await ctx.pear.deleteRecords(spaceOf(ctx.group, space.key), keys);
    }
  }

  // ---- What people lose ----

  /**
   * Deletes the spaces in which nothing stays, one call each however much is in them: those whose
   * records nobody should read, and those nobody reads that no record belongs in. Also those that
   * an earlier placement did not get done with. Returns the ones that pear deleted.
   */
  private async deleteWhole(plan: Plan, full: boolean): Promise<Space[]> {
    const { ctx, store } = this.run;
    const homes = new Set(plan.homes.flatMap((home) => home.to));
    const leaving = new Map<number, number>();
    for (const { lot, to } of plan.homes) {
      if (to.length > 0) continue;
      for (const id of lot.spaces) leaving.set(id, (leaving.get(id) ?? 0) + lot.records);
    }
    const whole = [...this.spaces.values()].filter((s) => {
      if (s.records === 0 || homes.has(s.id)) return false;
      // Only the full lots name every record that belongs in it.
      return (full && s.readers === "") || (leaving.get(s.id) ?? 0) >= s.records;
    });
    if (whole.length > 0) {
      await store.removeSpaces(whole.map((s) => s.id));
      await this.readSpaces();
    }
    const deleted: Space[] = [];
    for (const s of await store.dyingSpaces(this.object)) {
      if (this.stopped) break;
      const done = await this.attempt(() => ctx.pear.deleteSpace(spaceOf(ctx.group, s.key)));
      if (done) deleted.push(s);
    }
    return deleted;
  }

  /** Takes their records out of spaces that pear deleted; false if the time is over before. */
  private async dropDeleted(deleted: Space[]): Promise<boolean> {
    for (const { id } of deleted) {
      do {
        if (isOver(this.run)) return false;
      } while (!(await this.run.store.dropSpace(id, this.batch)));
    }
    return true;
  }

  /** The spaces that a lot's records are to be deleted from, though they are written nowhere. */
  private leaves({ lot, to, lost }: Home): number[] {
    return to.length === 0 ? lot.spaces : (lost ?? []);
  }

  /** Whether someone reads the lot who should not, as far as the store says. */
  private isRead(home: Home): boolean {
    return this.leaves(home).some((id) => !!this.spaces.get(id)?.readers);
  }

  /** Records that wait to be checked leave the spaces where someone reads them who should not. */
  private async leaveWaiting(): Promise<void> {
    const { store } = this.run;
    for (;;) {
      const some = await store.mustLeave(this.object, this.batch);
      if (some.length === 0) return;
      if (this.stopped || isOver(this.run)) return void (this.unfinished = true);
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
    const from = this.leaves(home);
    if (from.length === 0) return home;
    for (;;) {
      if (this.ended()) return void this.leaveForLater(lot);
      const ids = (await store.inLot(this.object, lot, this.batch)).map((r) => r.id);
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
    // In no space, one that is not flagged is left out. Those that stay do not leave the lot.
    const only = stays || lot.spaces.length === 0 ? "unwritten" : undefined;
    for (;;) {
      if (this.ended()) return this.leaveForLater(lot);
      const rows = await run.store.inLot(object, lot, this.batch, only);
      if (rows.length === 0) return;
      for (const current of [true, false]) {
        const some = rows.filter((r) => r.written === current);
        if (some.length === 0) continue;
        if (!(await this.placeBatch(home, some, current))) return this.leaveForLater(lot);
      }
    }
  }

  /** By halves where it fails. Those that fail by themselves are left out. False: go on later. */
  private async placeBatch(home: Home, rows: Row[], current: boolean): Promise<boolean> {
    const bad = new Map<Row, unknown>();
    let answers = false;
    const go = async (some: Row[]): Promise<boolean> => {
      const how = await this.placeSome(home, some, current, some.length < rows.length);
      if (how === "later") return false;
      if (how === "done") {
        answers = true;
        this.silent = this.alone = 0;
        return true;
      }
      // Halving is of no use when nothing is answered, whatever is asked.
      answers ||= await this.answers(home.lot.readers);
      if (!answers) {
        if (++this.silent === MAX_TRIES) this.stopped = true;
        return false;
      }
      if (some.length > 1) {
        const middle = Math.ceil(some.length / 2);
        return (await go(some.slice(0, middle))) && (await go(some.slice(middle)));
      }
      bad.set(some[0]!, this.failure);
      // So many are hardly all bad. Those stay out, so the next call gets further.
      if (++this.alone < MAX_ALONE) return true;
      this.stopped = true;
      return false;
    };
    const done = await go(rows);
    let out = true;
    for (const [row, why] of bad) {
      out = (await this.leaveOut(home.lot, [row], home.lot.spaces, why)) && out;
    }
    return done && out;
  }

  /**
   * The records get no copy, and lose those they have, as these are old. With `why`, they are tried
   * again later; without, once they change.
   */
  private async leaveOut(lot: Lot, rows: Listed[], from: number[], why?: unknown) {
    const { object } = this;
    const { store } = this.run;
    const ids = rows.map((r) => r.id);
    const stamps = Object.fromEntries(rows.map((r) => [r.id, r.stamp]));
    return this.attempt(async () => {
      await store.willWrite(object, ids, []);
      await this.deleteFrom(ids, from);
      if (why === undefined) return store.placed(object, ids, [], lot.readers, stamps);
      await store.hold(object, ids, lot.readers, stamps);
      const what = { object, id: ids.join(), code: codeOf(why) };
      console.warn("salesforce connector: a record fails by itself; left out for now", what);
    });
  }

  /** `current`: their copies are, so only what is new needs one. */
  private async placeSome(
    { lot, to }: Home,
    all: Row[],
    current: boolean,
    half: boolean,
  ): Promise<Outcome> {
    const { store } = this.run;
    const into = to.filter((h) => !(current && lot.spaces.includes(+h)));
    // Someone who is about to lose the space could still read what is put in it.
    if (into.some((h) => typeof h === "number" && !this.spaces.get(h)?.settled)) return "later";

    // Between two halves, or two views, a record may have been sent to be checked.
    const rows = all.filter((r) => !this.checking.has(r.id));
    const copies = new Map<string | number, Map<string, Copy>>();
    const left = new Map(rows.map((r) => [r.id, r.stamp]));
    const tooLarge = new Set<string>();
    for (const home of into) {
      const view = this.viewOf(home);
      if (left.size === 0) break;
      const readers = bits.and(lot.readers, view.slots);
      const got = await this.fetch(view, readers, [...left.keys()], half && rows.length > 1);
      if (typeof got === "string") return got;
      const { own, changed } = await this.copiesOf(view, got, left);
      copies.set(home, own);
      await this.check(lot, changed, got.unread);
      for (const id of [...left.keys()]) {
        if (got.tooLarge.has(id)) tooLarge.add(id);
        if (!own.has(id)) left.delete(id);
      }
    }

    if (tooLarge.size > 0) {
      const some = rows.filter((r) => tooLarge.has(r.id));
      if (!(await this.leaveOut(lot, some, lot.spaces))) return "later";
    }
    const some = rows.filter((r) => left.has(r.id));
    if (some.length === 0) return this.stopped ? "later" : "done";
    return (await this.write({ lot, to }, some, copies)) ? "done" : "later";
  }

  /**
   * Every connection is asked about these before they are placed: `changed`, whose version is not
   * the one that was listed, so that their copies, if any, may be old; and `unread`, which one that
   * should read them does not. That one stops reading them now. That others may have too is why all
   * are asked at once.
   */
  private async check(lot: Lot, changed: string[], unread: string[]): Promise<void> {
    const ids = [...changed, ...unread];
    if (ids.length === 0) return;
    await this.run.store.check(this.object, ids);
    for (const id of ids) this.checking.add(id);
    for (const id of lot.spaces) this.blocked.add(id);
    if (unread.length > 0) await this.leaveWaiting();
  }

  /** Deletes the records where they do not belong, and puts them where they do. */
  private async write(
    { lot, to }: Home,
    rows: Row[],
    copies: Map<string | number, Map<string, Copy>>,
  ): Promise<boolean> {
    const { store } = this.run;
    const ids = rows.map((r) => r.id);
    const stamps = Object.fromEntries(rows.map((r) => [r.id, r.stamp]));
    const bad = new Map<string, unknown>();
    let there: number[] = [];
    const done = await this.attempt(async () => {
      const spaces = new Map<string | number, Space>();
      for (const h of to) spaces.set(h, await this.spaceFor(h));
      there = [...spaces.values()].map((s) => s.id);
      await store.willWrite(this.object, ids, [...copies.keys()].map((h) => spaces.get(h)!.id));
      await this.deleteFrom(ids, lot.spaces.filter((id) => !to.includes(id)));
      for (const [h, own] of copies) {
        const some = ids.filter((id) => !bad.has(id)).map((id) => own.get(id)!);
        for (const part of batches(some, PUT_BATCH, (c) => c.bytes)) {
          await this.putAll(spaces.get(h)!, part, bad);
        }
      }
      const good = ids.filter((id) => !bad.has(id));
      if (good.length > 0) await store.placed(this.object, good, there, lot.readers, stamps);
    });
    // Also when it stopped half way: what pear refuses alone would stop the next one there too.
    let out = true;
    for (const r of rows.filter((r) => bad.has(r.id))) {
      const from = [...new Set([...lot.spaces, ...there])];
      out = !this.stopped && (await this.leaveOut(lot, [r], from, bad.get(r.id))) && out;
    }
    if (this.refused >= MAX_ALONE) this.stopped = true;
    return done && out;
  }

  /**
   * Puts these, by halves where that fails. What fails alone, and twice, is added to `bad`. Throws
   * when pear seems to be the trouble: it does not answer, or it refuses one after the other.
   */
  private async putAll(space: Space, all: Copy[], bad: Map<string, unknown>): Promise<void> {
    let works = false;
    const go = async (some: Copy[], again = false): Promise<void> => {
      try {
        await put(this.run, space, some.map((c) => c.put));
        works = true;
        this.refused = 0;
      } catch (err) {
        if (halts(err) || isSpaceNotFound(err)) throw err;
        if (some.length > 1) {
          const middle = Math.ceil(some.length / 2);
          await go(some.slice(0, middle));
          return go(some.slice(middle));
        }
        if (!again) return go(some, true);
        // A refusal is about what was sent. Another failure may be about anything.
        if (!works && !isRefusal(err)) {
          const pear = this.run.ctx.pear;
          works = await pear.listMembers(spaceOf(this.run.ctx.group, space.key)).then(
            () => true,
            () => false,
          );
          if (!works) throw err;
        }
        bad.set(some[0]!.put.rkey, err);
        if (++this.refused >= MAX_ALONE) throw err;
      }
    };
    await go(all);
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

  // ---- Asking Salesforce ----

  /**
   * The records as the view's readers see them, through one of them: first those through whom no
   * fetch failed yet, then those for whom that is longest ago. `once`: only one is asked.
   */
  private async fetch(
    view: ViewRow,
    readers: Bits,
    ids: string[],
    once: boolean,
  ): Promise<Fetched | Exclude<Outcome, "done">> {
    const { store, client, more } = this.run;
    const failed = (slot: number) => this.failures.get(slot) ?? 0;
    const order = bits.slots(readers).sort((a, b) => failed(a) - failed(b) || a - b);
    // One record is not left out for a single failure.
    if (ids.length === 1 && order.length === 1) order.push(order[0]!);
    let tries = once ? 1 : MAX_TRIES;
    let how: "later" | "failed" = "later";
    for (const slot of order) {
      if (tries === 0) break;
      if (!more()) return "later";
      try {
        const got = await this.fetchAs(client(slot), view, ids);
        // Something was lost on the way here: these readers are not whom the plan counted on.
        if (this.outdated) return "later";
        if (got.unread.length > 0) await store.answered(slot, this.object, got.unread, []);
        return got;
      } catch (err) {
        if (halts(err)) {
          this.fail(err);
          return "later";
        }
        if (err instanceof ConnectionUnavailable) {
          await this.loseConnection(slot);
          continue;
        }
        if (noAccess(err) && (await this.seesNothing(slot))) {
          await this.loseObject(slot);
          return "later";
        }
        if (this.ended()) return "later";
        this.failure = err;
        // They see fewer fields than the view has. Until that is known (describe), they still read
        // its spaces, so nothing that others fetch may go in there.
        if (err instanceof SalesforceRefused && err.code === "INVALID_FIELD") {
          this.warnOfFetch();
          return "later";
        }
        this.failures.set(slot, await store.failed(slot));
        how = "failed";
        tries--;
      }
    }
    return this.outdated ? "later" : how;
  }

  private warnOfFetch(): void {
    const what = { object: this.object, code: codeOf(this.failure) };
    console.warn("salesforce connector: could not fetch", what);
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

  /** What the connection answers when asked to describe the object; undefined when it is not. */
  private async ask(slot: number): Promise<Describe | Error | undefined> {
    if (!this.run.more()) return undefined;
    try {
      return (await this.run.client(slot).describe([this.object]))[this.object];
    } catch (err) {
      if (halts(err)) this.fail(err);
      return err as Error;
    }
  }

  /** After a fetch failed: whether Salesforce answers one who was to fetch, so records may be bad. */
  private async answers(readers: Bits): Promise<boolean> {
    const failed = (slot: number) => this.failures.get(slot) ?? 0;
    const [last] = bits.slots(readers).sort((a, b) => failed(b) - failed(a));
    const answer = await this.ask(last!);
    if (answer && !(answer instanceof Error)) return true;
    this.warnOfFetch();
    return false;
  }

  /** Whether a describe says too that the member cannot use the object. */
  private async seesNothing(slot: number): Promise<boolean> {
    return noAccess(await this.ask(slot));
  }

  /** The member sees the object no more. The plan counted on them, so the rest is for later. */
  private async loseObject(slot: number): Promise<void> {
    const { ctx, store } = this.run;
    this.stopped = true;
    this.unfinished = true;
    await store.setView(slot, this.object, null);
    await queueApply(ctx, await store.toApply(Number.MAX_SAFE_INTEGER));
  }

  /** The connection reads nothing now, of any object. Those who are left are planned for anew. */
  private async loseConnection(slot: number): Promise<void> {
    const { ctx, store } = this.run;
    this.outdated = true;
    await store.loseConnection(slot);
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

  // ---- The end ----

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
 * What people lose is taken from them whatever more() says, as that needs no call to Salesforce;
 * only the run's time bounds it.
 */
export async function placeObject(run: Run, object: string, only?: "changed"): Promise<boolean> {
  const errors: unknown[] = [];
  let done: boolean | "again" = "again";
  for (let pass = 0; done === "again" && pass < MAX_PASSES; pass++) {
    const full = await run.store.beginPlacing(object, only !== "changed");
    done = await new Placement(run, object, errors).carryOut(full);
  }
  if (errors.length > 0) throw errors[0];
  return done === true;
}
