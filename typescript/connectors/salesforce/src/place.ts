// Carrying a plan out: records are fetched as each view's readers see them, deleted from the spaces
// they leave, and only then put in others. Runs under the tick's lease: two at once would undo each
// other.
//
// What people lose goes first, and never waits for Salesforce: narrower readers are stored, and
// records are deleted where someone may no longer read them, before anything is fetched. What they
// gain comes last: a space gets more readers only when each record that leaves it has left, and
// every copy in it is current. The store is asked for that right before.
//
// The store is told of each step before pear is, so whatever a crash or a refusal leaves undone is
// found again. That is why one failure does not stop the rest: the others go on, their spaces are
// opened, and the first error is thrown at the end.
//
// Each view of a record is placed by itself: fetched, put, and only then deleted from the space it
// moves out of, so that a failure takes nobody's copy away. For that moment who reads both spaces
// has two. When a connection fetches nothing, or a space takes nothing, it is asked no more in this
// placement, and only what needs it stays owed. One that fetched nothing for an hour holds no
// space back any more.
//
// A batch that fails is tried by halves, down to the record that fails by itself. If another one
// gets through the same way right after, it is that record's fault: its copy in that view is left
// out, and tried again later and later; otherwise one bad record would hold up others for good.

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
import { REFUSED_MS } from "./progress.ts";
import {
  batches,
  bytesOf,
  deleteSpaces,
  halts,
  isOver,
  MAX_RECORD_BYTES,
  orgWaits,
  put,
  queueApply,
  RECORDS_SPACE_TYPE,
  resolveMissing,
  spaceOf,
  toldToWait,
  type Run,
} from "./run.ts";
import { noAccess, SalesforceRefused, SessionRefused, type Listed } from "./source.ts";
import type { ViewRow } from "./store.ts";

/** Records of one step. */
const BATCH = 500;
/** Ids in one fetch (source.ts), of which one call holds five. */
const FETCH = 200;
/**
 * Connections asked for the same records before they are left for later, or tried by halves; and
 * records tried, one by one, to see whether a connection or a space works at all.
 */
const MAX_TRIES = 3;
/**
 * After this long nobody new waits for what only a connection that fetches nothing could fetch. The
 * last failure is to be as recent: one alone, long ago, says nothing of now.
 */
const SILENT_MS = 60 * 60_000;
/** How often one call plans an object again, as something changed that the plan counted on. */
const MAX_PASSES = 5;

/** What was fetched of some records, for one view. */
interface Fetched {
  records: Map<string, Record<string, unknown>>;
  /** Too large to be passed on by pear's proxy. */
  tooLarge: Set<string>;
  /** The connection asked reads these no more. */
  unread: string[];
  /** These fail by themselves: others were fetched through the same connection. */
  bad: Map<string, unknown>;
  /** Whether nothing is left to ask for. */
  all: boolean;
}

/** One view of a lot's records: they go `into` its home, if not there yet, and then leave `from`. */
interface Step {
  view?: ViewRow;
  readers: Bits;
  into?: number | string;
  from: number[];
}

/** A put that failed when nothing else had been put in the space, so whose fault it is, is open. */
interface Doubt {
  space: Space;
  row: Listed;
  /** It was not in the space before. */
  isNew: boolean;
  why: unknown;
}

/** A record as it goes to pear. */
interface Copy {
  put: RecordPut;
  bytes: number;
}

/** A few of them, from all over. */
function sample<T>(all: T[], n = MAX_TRIES): T[] {
  if (all.length <= n) return [...all];
  return Array.from({ length: n }, (_, i) => all[Math.floor((i * all.length) / n)]!);
}

const halves = <T>(all: T[]) => {
  const middle = Math.ceil(all.length / 2);
  return [all.slice(0, middle), all.slice(middle)] as const;
};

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
  /** Those of them that were given their readers. */
  private readonly opened = new Set<number>();
  /** Spaces that hold a record that should have left, or may not be current: nobody is added. */
  private readonly blocked = new Set<number>();
  /** Records sent to be checked: what was read of them before is of no use. */
  private readonly checking = new Set<string>();
  /** By connection: when a fetch through it failed last. */
  private readonly failures = new Map<number, number>();
  /** Connections whose session was refused when it was used last. */
  private readonly refused = new Set<number>();
  /** Connections that fetch nothing now. */
  private readonly sick = new Set<number>();
  /** Those that fetched nothing of the object when they were asked last. */
  private readonly silent = new Set<number>();
  /** Those that see fewer fields than their view has. */
  private readonly blind = new Set<number>();
  /** By connection: a record that was fetched through it. */
  private readonly fetched = new Map<number, string>();
  /** Homes that take nothing now, by id, or by the plan's name for one that could not be made. */
  private readonly shut = new Set<number | string>();
  /** By space: what was put in it last, and is there still. */
  private readonly took = new Map<number, RecordPut>();
  /** By space: whether it took a record that pear is known to take, when nothing else went in. */
  private readonly proven = new Map<number, boolean>();
  /** In how many spaces the records of another one failed too. */
  private lentInVain = 0;
  private readonly doubts: Doubt[] = [];
  /** Copies that failed before by themselves, as "<record> <view>". */
  private failedBefore = new Set<string>();
  /** Records said to be too large. */
  private readonly large = new Set<string>();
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
    for (const { slot, failed, refused } of await store.connections()) {
      this.failures.set(slot, failed ?? 0);
      if (refused !== undefined) this.refused.add(slot);
    }
    const out = await store.leftOut(this.object);
    this.failedBefore = new Set(out.map(({ id, view }) => `${id} ${view}`));
    const slots = Object.fromEntries(views.map((v) => [v.hash, v.slots]));
    await this.readSpaces();
    // These are not to be asked now. Others go on without what only they could fetch, as when that
    // fails.
    for (const slot of await store.aside()) {
      this.sick.add(slot);
      await store.fetchedNothing(slot, this.object);
    }
    const silent = await store.silent(this.object);
    for (const { slot } of silent) this.silent.add(slot);
    const long = silent.filter(({ ms, last }) => ms >= SILENT_MS && last <= SILENT_MS);
    const plan = planObject(lots, [...this.spaces.values()], slots, bits.of(long.map((c) => c.slot)));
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
    for (const home of homes) await this.place(home);
    await this.judge();
    if (this.outdated) {
      await this.letIn(this.newReaders());
      return this.stopped ? false : "again";
    }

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

  /** Records that were to leave these spaces, or to be written again in them, stay as they are. */
  private leaveForLater(spaces: number[]): void {
    this.unfinished = true;
    for (const id of spaces) this.blocked.add(id);
  }

  private async deleteFrom(ids: string[], spaces: number[]): Promise<void> {
    const { ctx } = this.run;
    const collection = collectionOf(this.object);
    const made = new Map([...this.made.values()].map((s) => [s.id, s]));
    for (const id of spaces) {
      // One the store does not know has no records, or is being deleted with all of them.
      const space = this.spaces.get(id) ?? made.get(id);
      if (!space) continue;
      // Not to be put again, to see whether the space works.
      if (ids.includes(this.took.get(id)?.rkey ?? "")) this.took.delete(id);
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
    for (const { lot } of plan.homes) {
      if (lot.readers !== "") continue;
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
      if (this.stopped || isOver(this.run)) break;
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
  private leaves({ lot, lost }: Home): number[] {
    return lot.readers === "" ? lot.spaces : (lost ?? []);
  }

  /** Whether someone reads the lot who should not, as far as the store says. */
  private isRead(home: Home): boolean {
    return this.leaves(home).some((id) => !!this.spaces.get(id)?.readers);
  }

  /** Deletes the records from these spaces. */
  private async leave(ids: string[], from: number[]): Promise<void> {
    const { store } = this.run;
    const made = [...this.made.values()].map((s) => s.id);
    const there = from.filter((id) => this.spaces.has(id) || made.includes(id));
    await store.willWrite(this.object, ids, there);
    await this.deleteFrom(ids, from);
    await store.left(this.object, ids, from);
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
          await this.leave(ids, from);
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
  private async leaveLost(home: Home): Promise<Home | undefined> {
    const { store } = this.run;
    const { lot } = home;
    const nobody = lot.readers === "";
    const from = this.leaves(home);
    if (from.length === 0) return home;
    for (;;) {
      if (this.ended()) return void this.leaveForLater(lot.spaces);
      const ids = (await store.inLot(this.object, lot, this.batch)).map((r) => r.id);
      if (ids.length === 0) break;
      const done = await this.attempt(async () => {
        await this.leave(ids, from);
        if (nobody) await store.forget(this.object, ids);
      });
      if (!done) return void this.leaveForLater(lot.spaces);
    }
    if (nobody) return undefined;
    // The store knows the lot by the copies it has.
    const rest = (all: number[] = []) => all.filter((id) => !from.includes(id));
    return { ...home, lot: { ...lot, spaces: rest(lot.spaces), old: rest(lot.old) } };
  }

  // ---- What people gain ----

  /**
   * Writes a lot's records where they belong and are not, or are not current, and deletes them where
   * they do not belong: one view after the other, by the batch. A view that fails is left for later.
   */
  private async place(home: Home): Promise<void> {
    const { lot } = home;
    let steps = this.stepsOf(home);
    while (steps.length > 0) {
      if (this.ended()) return this.leaveForLater(steps.flatMap((s) => this.touched(s)));
      const rows = await this.run.store.inLot(this.object, lot, this.batch);
      if (rows.length === 0) return;
      const failed = new Set<Step>();
      for (const step of steps) {
        // Sent to be checked for another view, it is for a later plan.
        const some = rows.filter((r) => !this.checking.has(r.id));
        if (some.length === 0) break;
        let all = false;
        if (!this.ended()) {
          await this.attempt(async () => {
            all = await this.take(step, some, home);
          });
        }
        // Were it tried again, the same records would come: they are in the lot still.
        if (!all) failed.add(step);
      }
      if (failed.size > 0) this.leaveForLater([...failed].flatMap((s) => this.touched(s)));
      steps = steps.filter((s) => !failed.has(s));
    }
  }

  /** The spaces that are not as they should be until the step is done, but for one just made. */
  private touched({ into, from }: Step): number[] {
    return typeof into === "number" ? [...from, into] : from;
  }

  /** What is to be done for a lot, but for what must wait for a space to be settled. */
  private stepsOf({ lot, to, held = [] }: Home): Step[] {
    const steps: Step[] = [];
    const leaving = lot.spaces
      .filter((id) => !to.includes(id))
      .flatMap((id) => this.spaces.get(id) ?? []);
    const views = new Set<string>();
    for (const h of to) {
      const view = this.viewOf(h);
      views.add(view.hash);
      if (lot.without?.includes(view.hash)) continue;
      const from = leaving.filter((s) => s.view === view.hash).map((s) => s.id);
      const isThere = typeof h === "number" && lot.spaces.includes(h) && !lot.old?.includes(h);
      if (isThere && from.length === 0) continue;
      const readers = bits.and(lot.readers, view.slots);
      // It is in its home, but the home is not open to all who read it elsewhere: it stays there too.
      const waits = isThere ? !this.isOpen(h, from, readers) : held.includes(+h);
      if (waits) this.leaveForLater(from);
      else steps.push({ view, readers, from, ...(isThere ? {} : { into: h }) });
    }
    const from = leaving.filter((s) => !views.has(s.view)).map((s) => s.id);
    if (from.length > 0) steps.push({ readers: "", from });
    return steps;
  }

  /** Does one step for some of the lot's records. False: it stays owed for some of them. */
  private async take(step: Step, rows: Listed[], { lot, to }: Home): Promise<boolean> {
    const { object } = this;
    const { store } = this.run;
    const { view, readers, into, from } = step;
    if (view === undefined || into === undefined) {
      await this.leave(rows.map((r) => r.id), from);
      return true;
    }
    if (this.shut.has(into)) return false;
    // Someone who is about to lose the space could still read what is put in it.
    if (typeof into === "number" && !this.spaces.get(into)?.settled) return false;

    const got = await this.fetch(view, readers, rows.map((r) => r.id));
    // Something was lost on the way here: these readers are not whom the plan counted on. Or one of
    // them, who still reads the view's spaces, may not see what others fetch.
    if (this.stopped || this.outdated || this.anyBlind(readers)) return false;
    const stamps = new Map(rows.map((r) => [r.id, r.stamp]));
    const { own, changed } = await this.copiesOf(view, got, stamps);
    await this.check([...lot.spaces, ...to], [...changed, ...got.unread]);
    const mine = lot.spaces.filter((id) => this.spaces.get(id)?.view === view.hash);
    if (got.tooLarge.size > 0) {
      const ids = [...got.tooLarge];
      // Until it is edited it stays so: an old copy would never be made new.
      if (mine.length > 0) await this.leave(ids, mine);
      await store.leaveOut(object, ids, view.hash, Object.fromEntries(stamps));
    }
    for (const r of rows) if (got.bad.has(r.id)) await this.leaveOut(view.hash, r, got.bad.get(r.id));
    const some = rows.filter((r) => own.has(r.id));
    const done = some.length === 0 || (await this.write(step, into, some, own, mine));
    return done && got.all;
  }

  /** The record's copy in this view waits, and is tried again later. One that is there stays. */
  private async leaveOut(view: string, row: Listed, why: unknown): Promise<void> {
    const { object } = this;
    await this.run.store.leaveOut(object, [row.id], view, { [row.id]: row.stamp }, "retry");
    const what = { object, id: row.id, code: codeOf(why) };
    console.warn("salesforce connector: a record fails by itself; left out for now", what);
  }

  /**
   * Every connection is asked about these before they are placed: those whose version is not the one
   * that was listed, so that their copies, if any, may be old; and those which one that should read
   * them does not. That one stops reading them now. That others may have too is why all are asked at
   * once. They may be in these homes, where nobody new is let in until then.
   */
  private async check(homes: (number | string)[], ids: string[]): Promise<void> {
    if (ids.length === 0) return;
    await this.run.store.check(this.object, ids);
    for (const id of ids) this.checking.add(id);
    for (const h of homes) {
      const id = typeof h === "number" ? h : this.made.get(h)?.id;
      if (id !== undefined) this.blocked.add(id);
    }
    await this.leaveWaiting();
  }

  /** Puts the records in the step's home, and deletes them where they were. */
  private async write(
    { view, readers, from }: Step,
    into: number | string,
    rows: Listed[],
    copies: Map<string, Copy>,
    mine: number[],
  ): Promise<boolean> {
    const { object } = this;
    const { store } = this.run;
    let space: Space;
    try {
      space = await this.spaceFor(into);
    } catch (err) {
      this.shut.add(into);
      throw err;
    }
    await store.willWrite(object, rows.map((r) => r.id), [space.id]);
    const good: string[] = [];
    const bad = new Map<string, unknown>();
    const isNew = !mine.includes(space.id);
    let all = true;
    for (const part of batches(rows, PUT_BATCH, (r) => copies.get(r.id)!.bytes)) {
      all = all && (await this.putAll(space, from, part, copies, isNew, good, bad));
    }
    if (good.length > 0) {
      const stamps = Object.fromEntries(rows.map((r) => [r.id, r.stamp]));
      const leaves = await this.open(space.id, from, readers);
      await store.placed(object, good, space.id, stamps, leaves ? from : []);
      if (leaves && from.length > 0) {
        await this.deleteFrom(good, from);
        await store.left(object, good, from);
      }
      all &&= leaves;
    }
    for (const row of rows.filter((r) => bad.has(r.id))) {
      if (isOver(this.run)) return false;
      await this.refuse({ space, row, isNew, why: bad.get(row.id) }, view!.hash);
    }
    return all;
  }

  /** Whether those of these readers who read the spaces `from` read the home too. */
  private isOpen(home: number | string, from: number[], readers: Bits): boolean {
    const now = this.opened.has(+home) ? readers : (this.spaces.get(+home)?.readers ?? "");
    return from.every((id) => {
      const have = bits.and(this.spaces.get(id)?.readers ?? "", readers);
      return bits.and(have, now) === have;
    });
  }

  /**
   * Before records are deleted `from` spaces, as they are in their home now: lets the readers in, if
   * it is new. Were that left to widen, a crash in between would take the records from them. All
   * that is put in it is for them to read. False when they cannot be let in yet: nothing is to be
   * deleted then.
   */
  private async open(home: number, from: number[], readers: Bits): Promise<boolean> {
    if (this.isOpen(home, from, readers)) return true;
    const isNew = [...this.made.values()].some((s) => s.id === home);
    if (!isNew || this.blocked.has(home)) return false;
    await this.setReaders([{ space: home, readers }]);
    this.opened.add(home);
    return true;
  }

  /** Pear does not take the record: it is left out of the view, and stays where it was before. */
  private async refuse({ space, row, isNew, why }: Doubt, view: string): Promise<void> {
    // It may be there all the same, beside the copy it was to replace.
    if (isNew) {
      await this.deleteFrom([row.id], [space.id]);
      await this.run.store.left(this.object, [row.id], [space.id]);
    }
    await this.leaveOut(view, row, why);
  }

  /**
   * Puts these, by halves where that fails. What fails alone, and twice, is `bad` if the space takes
   * another after that. False when some are left, as the space takes nothing, or that is not known.
   */
  private async putAll(
    space: Space,
    from: number[],
    all: Listed[],
    copies: Map<string, Copy>,
    isNew: boolean,
    good: string[],
    bad: Map<string, unknown>,
  ): Promise<boolean> {
    const putOf = (r: Listed) => copies.get(r.id)!.put;
    const doubt = (rows: Listed[], why: unknown): boolean => {
      // When the time comes of one that failed before, there may be nothing else to put.
      const before = rows.filter((r) => this.failedBefore.has(`${r.id} ${space.view}`));
      for (const r of before) bad.set(r.id, why);
      if (before.length === rows.length) return true;
      const others = rows.filter((r) => !before.includes(r));
      this.doubts.push(...others.map((row) => ({ space, row, isNew, why })));
      if (this.doubts.filter((d) => d.space.id === space.id).length >= MAX_TRIES) {
        this.shut.add(space.id);
      }
      return false;
    };
    const go = async (rows: Listed[], again = false): Promise<boolean> => {
      if (this.shut.has(space.id) || this.stopped || isOver(this.run)) return false;
      try {
        await put(this.run, space, rows.map(putOf));
        this.took.set(space.id, putOf(rows[0]!));
        good.push(...rows.map((r) => r.id));
        return true;
      } catch (err) {
        if (halts(err) || isSpaceNotFound(err)) return this.close(space, err);
        if (rows.length > 1) {
          const some = sample(rows);
          const works =
            this.took.has(space.id) ||
            (await this.takes(space, some.map(putOf))) ||
            (await this.takesKnown(space, from, all));
          if (!works) {
            return some.length < MAX_TRIES ? doubt(some, err) : this.close(space, err);
          }
          const [first, second] = halves(rows);
          return (await go(first)) && (await go(second));
        }
        if (!again) return go(rows, true);
        const last = this.took.get(space.id);
        if (!last && !(await this.takesKnown(space, from, all))) return doubt(rows, err);
        if (last && !(await this.takes(space, [last]))) return this.close(space, err);
        bad.set(rows[0]!.id, err);
        return true;
      }
    };
    return go(all);
  }

  /** Nothing more is put in the space in this placement. */
  private close(space: Space, err: unknown): false {
    this.shut.add(space.id);
    // Pear's limit was told already, by the put that was to show whether the space works.
    if (!this.stopped) this.fail(err);
    return false;
  }

  /** Whether the space takes one of these, each by itself. */
  private async takes(space: Space, puts: RecordPut[]): Promise<boolean> {
    for (const one of puts) {
      if (this.stopped || isOver(this.run)) return false;
      try {
        await put(this.run, space, [one]);
        this.took.set(space.id, one);
        return true;
      } catch (err) {
        if (halts(err)) this.fail(err);
      }
    }
    return false;
  }

  /**
   * When all fails that is put in a space: whether it takes what pear took before. That is a record
   * whose copy there is current, put again as it is; or, if nobody reads the space, as it is new or
   * was never filled, one of another space, which is deleted again. Tried once in a placement,
   * and with those of another space no more once that failed in a few: pear takes nothing then.
   */
  private async takesKnown(space: Space, from: number[], but: Listed[]): Promise<boolean> {
    const known = this.proven.get(space.id);
    if (known !== undefined) return known;
    this.proven.set(space.id, false);
    const { object } = this;
    const { store } = this.run;
    const isRead = !!this.spaces.get(space.id)?.readers || this.opened.has(space.id);
    // Those it was to leave have one most likely; else a few of the same view.
    const others = [...this.spaces.values()].filter((s) => s.view === space.view && s.records > 0);
    const near = [...from, ...sample(others).map((s) => s.id)].filter((id) => id !== space.id);
    const skip = but.map((r) => r.id);
    const mayLend = !isRead && this.lentInVain < MAX_TRIES;
    for (const id of mayLend ? [space.id, ...near] : [space.id]) {
      const some = await store.current(object, id, skip, MAX_TRIES);
      if (!some) continue;
      const view = this.views.get(space.view)!;
      const got = await this.fetch(view, some.readers, some.rows.map((r) => r.id));
      if (this.ended() || this.anyBlind(some.readers)) return false;
      const stamps = new Map(some.rows.map((r) => [r.id, r.stamp]));
      const { own, changed } = await this.copiesOf(view, got, stamps);
      await this.check([id], [...changed, ...got.unread]);
      const ids = [...own.keys()].filter((x) => !this.checking.has(x));
      if (ids.length === 0) return false;
      const isLent = id !== space.id;
      if (isLent) await store.willWrite(object, ids, [space.id]);
      const works = await this.takes(space, ids.map((x) => own.get(x)!.put));
      if (isLent) {
        if (!works) this.lentInVain++;
        // Until they have left it, the space is for nobody.
        const was = this.blocked.has(space.id);
        this.blocked.add(space.id);
        await this.leave(ids, [space.id]);
        if (!was) this.blocked.delete(space.id);
      }
      this.proven.set(space.id, works);
      return works;
    }
    return false;
  }

  /** What failed before anything else was put in its space is that record's fault if others were. */
  private async judge(): Promise<void> {
    for (const doubt of this.doubts) {
      const { space, row, why } = doubt;
      if (this.took.has(space.id) && !this.checking.has(row.id) && !this.ended()) {
        await this.attempt(() => this.refuse(doubt, space.view));
      } else if (!this.stopped) {
        this.fail(why);
      }
    }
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
   * fetch failed yet, then those for whom that is longest ago. By halves where that fails.
   */
  private async fetch(view: ViewRow, readers: Bits, ids: string[]): Promise<Fetched> {
    const got: Fetched = {
      records: new Map(),
      tooLarge: new Set(),
      unread: [],
      bad: new Map(),
      all: false,
    };
    const slots = bits.slots(readers);
    const todo = [ids];
    let silent = 0;
    for (let some = todo.shift(); some; some = todo.shift()) {
      // One record is not left out for a single failure.
      let tries = some === ids ? MAX_TRIES : some.length === 1 ? 2 : 1;
      let left = some;
      const asked = new Set<number>();
      while (left.length > 0 && tries > 0) {
        // Not when a connection is lost: who else is, is better learned now than one a placement.
        if (this.stopped || isOver(this.run) || !this.run.more() || this.anyBlind(readers)) return got;
        const slot = this.nextOf(slots, asked, left.length === 1);
        if (slot === undefined) break;
        left = await this.fetchAs(slot, view, left, got);
        if (left.length === 0) break;
        if (await this.works(slot, view, left)) {
          asked.add(slot);
          tries--;
        } else if (++silent === MAX_TRIES) {
          return got;
        }
      }
      if (left.length === 0) continue;
      if (this.ended() || slots.every((s) => this.sick.has(s))) return got;
      if (left.length > 1) todo.unshift(...halves(left));
      else got.bad.set(left[0]!, this.failure);
    }
    got.all = true;
    return got;
  }

  /** Who is to be asked next; the same again only if there is nobody else, and `again`. */
  private nextOf(slots: number[], asked: Set<number>, again: boolean): number | undefined {
    const failed = (slot: number) => this.failures.get(slot) ?? 0;
    const well = slots
      .filter((s) => !this.sick.has(s))
      .sort((a, b) => failed(a) - failed(b) || a - b);
    return well.find((s) => !asked.has(s)) ?? (again ? well[0] : undefined);
  }

  private anyBlind(readers: Bits): boolean {
    return bits.slots(readers).some((s) => this.blind.has(s));
  }

  /** Fetches through this connection. Returns the ids for which that failed. */
  private async fetchAs(
    slot: number,
    view: ViewRow,
    ids: string[],
    got: Fetched,
  ): Promise<string[]> {
    const lists = batches(ids, FETCH);
    const answers = await this.ask(slot, view, lists);
    const failed: string[] = [];
    const unread: string[] = [];
    lists.forEach((list, i) => {
      const answer = answers[i];
      if (!answer) return void failed.push(...list);
      const found = new Set(answer.tooLarge);
      for (const id of answer.tooLarge) got.tooLarge.add(id);
      for (const r of answer.records) {
        found.add(String(r.Id));
        got.records.set(String(r.Id), r);
      }
      unread.push(...list.filter((id) => !found.has(id)));
    });
    if (unread.length > 0) {
      got.unread.push(...unread);
      await this.run.store.answered(slot, this.object, unread, []);
      // It may be the connection, if listings do show them: someone else is asked next time.
      await this.failed(slot);
    }
    return failed;
  }

  /** One fetch for each list of ids; undefined for those that failed. */
  private async ask(slot: number, view: ViewRow, lists: string[][]) {
    const { object } = this;
    const { fields } = view;
    let failure: { err: unknown; ofPart: boolean } | undefined;
    const got: ({ records: Record<string, unknown>[]; tooLarge: string[] } | undefined)[] = [];
    try {
      const parts = lists.map((ids) => ({ kind: "fetch" as const, object, fields, ids }));
      for (const answer of await this.run.client(slot).run(parts)) {
        const isFetch = "records" in answer;
        got.push(isFetch ? answer : undefined);
        if (isFetch) continue;
        const err = "error" in answer ? answer.error : new Error("salesforce: not a fetch's answer");
        failure ??= { err, ofPart: true };
      }
    } catch (err) {
      failure = { err, ofPart: false };
    }
    const first = got.findIndex((answer) => answer);
    if (first >= 0) {
      if (!this.fetched.has(slot)) await this.run.store.unlimited(slot);
      this.fetched.set(slot, lists[first]![0]!);
      if (this.silent.delete(slot)) await this.run.store.fetched(slot, object);
      await this.answered(slot);
    }
    if (failure) await this.fetchFailed(slot, failure);
    return got;
  }

  /** Salesforce answered: the refusal before, if any, passed. */
  private async answered(slot: number): Promise<void> {
    if (this.refused.delete(slot)) await this.run.store.worked(slot);
  }

  private async fetchFailed(
    slot: number,
    { err, ofPart }: { err: unknown; ofPart: boolean },
  ): Promise<void> {
    // That one part of a call was too busy says nothing of the connection.
    if (!ofPart && (await this.waits(slot, err))) return;
    if (!ofPart && halts(err)) return this.fail(err);
    if (!(err instanceof PearError)) await this.run.store.unlimited(slot);
    this.failure = err;
    if (err instanceof SessionRefused) {
      if ((await this.run.store.refused(slot)) >= REFUSED_MS) return this.loseConnection(slot);
      this.refused.add(slot);
      await this.giveUp(slot);
    } else if (err instanceof ConnectionUnavailable) {
      return this.loseConnection(slot);
    } else if (noAccess(err) && (await this.seesNothing(slot))) {
      return this.loseObject(slot);
    } else if (err instanceof SalesforceRefused && err.code === "INVALID_FIELD") {
      // They see fewer fields than the view has. Until that is known (describe), they still read
      // its spaces, so nothing that others fetch may go in there.
      this.blind.add(slot);
      await this.run.store.describeSoon(slot, this.object);
      this.warnOfFetch();
    }
    if (!this.stopped) await this.failed(slot);
  }

  /** Whether it was told to wait. That stops the placement only when all others were too. */
  private async waits(slot: number, err: unknown): Promise<boolean> {
    if (!(await toldToWait(this.run, slot, err))) return false;
    this.failure = err;
    if (await orgWaits(this.run)) this.fail(err);
    else await this.giveUp(slot);
    return true;
  }

  /** Whoever failed last is asked last. */
  private async failed(slot: number): Promise<void> {
    this.failures.set(slot, await this.run.store.failed(slot));
  }

  /** Nothing more is fetched through the connection in this placement. */
  private async giveUp(slot: number): Promise<void> {
    if (this.sick.has(slot)) return;
    this.sick.add(slot);
    this.warnOfFetch();
    this.silent.add(slot);
    await this.run.store.fetchedNothing(slot, this.object);
  }

  /**
   * After a fetch of these failed: whether the connection fetches anything else, one record at a
   * time. If not, or if there is nothing else, no record is to blame, and it is asked no more.
   */
  private async works(slot: number, view: ViewRow, ids: string[]): Promise<boolean> {
    if (this.sick.has(slot) || this.blind.has(slot)) return false;
    const last = this.fetched.get(slot);
    if (last !== undefined && ids.length > 1) return true;
    const others =
      last !== undefined && !ids.includes(last)
        ? [last]
        : [
            ...(await this.run.store.others(this.object, slot, ids, MAX_TRIES - 1)),
            ...(ids.length > 1 ? sample(ids) : []),
          ].slice(0, MAX_TRIES);
    const why = this.failure;
    for (const id of others) {
      if (!this.run.more() || this.ended()) return false;
      if ((await this.ask(slot, view, [[id]]))[0]) {
        this.failure = why;
        return true;
      }
      if (this.sick.has(slot) || this.blind.has(slot)) return false;
    }
    if (!this.ended()) await this.giveUp(slot);
    return false;
  }

  private warnOfFetch(): void {
    const what = { object: this.object, code: codeOf(this.failure) };
    console.warn("salesforce connector: could not fetch", what);
  }

  /** Whether a describe says too that the member cannot use the object. */
  private async seesNothing(slot: number): Promise<boolean> {
    if (!this.run.more()) return false;
    try {
      const answer = (await this.run.client(slot).describe([this.object]))[this.object];
      await this.answered(slot);
      return noAccess(answer);
    } catch (err) {
      if (!(await this.waits(slot, err)) && halts(err)) this.fail(err);
      return noAccess(err);
    }
  }

  /** The member sees the object no more. The plan counted on them, so the rest is planned anew. */
  private async loseObject(slot: number): Promise<void> {
    const { ctx, store } = this.run;
    this.outdated = true;
    this.sick.add(slot);
    await store.setView(slot, this.object, null);
    await queueApply(ctx, await store.toApply(Number.MAX_SAFE_INTEGER));
  }

  /** The connection reads nothing now, of any object. Those who are left are planned for anew. */
  private async loseConnection(slot: number): Promise<void> {
    const { ctx, store } = this.run;
    this.outdated = true;
    this.sick.add(slot);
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
        // Once, though it is too large in more than one view.
        if (!this.large.has(rkey)) {
          console.warn("salesforce connector: record too large for pear; left out", what);
        }
        this.large.add(rkey);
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
    await this.letIn([...rows, ...this.newReaders()]);
  }

  /**
   * Gives these spaces more readers, but for those that hold what the new ones may not read. The
   * plan counted on some records to leave, and one may still be there, as it failed by itself. So
   * the store is asked, whatever is known here; the next plan deals with what stayed.
   */
  private async letIn(rows: Change[]): Promise<void> {
    if (rows.length === 0) return;
    const made = [...this.made.values()].map((s) => s.id);
    const ready = await this.run.store.ready(this.object, rows, made);
    if (ready.length < rows.length) this.unfinished = true;
    await this.setReaders(ready);
  }

  /**
   * The readers of the new spaces that have none yet, but for those with a record to be checked, or
   * with nothing in them: while nobody reads one, it can be tried with a record of another space.
   */
  private newReaders(): Change[] {
    const rows: Change[] = [];
    for (const [name, { id }] of this.made) {
      if (this.opened.has(id)) continue;
      if (this.blocked.has(id)) this.unfinished = true;
      else if (this.took.has(id)) rows.push({ space: id, readers: name.split(":")[2]! });
    }
    return rows;
  }

  /** Those of other objects too, as an earlier crash may have left some. */
  private async deleteEmpty(): Promise<void> {
    const empty = await this.run.store.emptySpaces(Number.MAX_SAFE_INTEGER);
    if (!(await deleteSpaces(this.run, empty))) this.unfinished = true;
  }
}

/**
 * Places an object's records: with "changed", those known to need it, unless an earlier full
 * placement did not finish; that is then done instead. True: nothing is left. False: call again in
 * a later step, not at once: it may wait for readers to be applied. Throws, once everything else is
 * done, when pear refused something, a limit was reached, or no connection may be used.
 *
 * With "changed", an object that nothing changed of since it was gone through is left alone.
 *
 * What people lose is taken from them whatever more() says, as that needs no call to Salesforce;
 * only the run's time bounds it.
 */
export async function placeObject(run: Run, object: string, only?: "changed"): Promise<boolean> {
  const { store } = run;
  if (only === "changed") {
    const left = await store.passed(object);
    if (left === "nothing") return true;
    if (left === "calls" && !run.more()) return false;
  }
  const errors: unknown[] = [];
  let done: boolean | "again" = "again";
  for (let pass = 0; done === "again" && pass < MAX_PASSES; pass++) {
    const full = await store.beginPlacing(object, only !== "changed");
    await store.beginPass(object);
    done = await new Placement(run, object, errors).carryOut(full);
  }
  if (errors.length > 0) throw errors[0];
  if (done === true) await store.endPass(object, "nothing");
  else if (!done && !run.more() && !isOver(run)) await store.endPass(object, "calls");
  return done === true;
}
