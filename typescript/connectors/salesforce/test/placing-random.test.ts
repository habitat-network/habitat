// Random histories of an org and of the connector: edits, sharing, field access, members who come
// and go, crashes after any call that changes something, failed fetches, and pear refusing calls or
// losing a space. Access messages run beside each placement, and may outlast it: before every call
// to the store and to pear, chance says which of them goes on.
//
// After each of those calls, nobody can read, in pear, a version and fields that Salesforce never
// showed them, but for what `late` says, and no space that the store says is settled has a reader the store does not name.
// Once a placement is done and its messages too, nobody reads a record that the store says they
// should not. Whether or not it was done, nobody lost a copy they may keep: some connections fetch
// nothing for a long time, some spaces take nothing, and some records fail wherever they come.
// While that lasts, those it is not about get all they should. And once nothing changes any more,
// everybody reads exactly what Salesforce shows them.

import { createHash } from "node:crypto";

import { afterEach, beforeEach, expect, it, vi } from "vitest";

import { ConnectionUnavailable, PearError, type Did } from "@habitat-network/connector-sdk";

import { bits, type Bits } from "../src/bits.ts";
import { placeObject, placeSchemas } from "../src/index.ts";
import { Bed, Crash, did } from "./bed.ts";

const OPP = "Opportunity";
const NAMES = ["anna", "ben", "cat", "dan"];
/** LastViewedDate is dropped, so it shows only in object records. */
const HIDEABLE = ["Amount", "Description", "LastViewedDate"];
const NOT_MIRRORED = ["LastViewedDate", "LastReferencedDate"];
// More of them, to look for something rare: BLOCKS=60 SEEDS=10 npx vitest run test/placing-random
const BLOCKS = Number(process.env.BLOCKS ?? 5);
const SEEDS = Number(process.env.SEEDS ?? 8);
const FIRST = Number(process.env.FIRST ?? 0);
/**
 * Seeds that found something. The first three: a space got readers while a record that had failed
 * was in it. The next two: what `late` excuses, which the second still needs. The last: a record
 * that waits though only its space is to blame (isExcused).
 */
const FOUND = [50042, 70285, 200160, 100161, 600005, 800046];
const STEPS = 25;

beforeEach(() => void vi.spyOn(console, "warn").mockImplementation(() => {}));
beforeEach(() => void vi.spyOn(console, "error").mockImplementation(() => {}));
// Node hashes on another thread, so how long that takes would decide what runs in between.
beforeEach(() => {
  const digest = async (_: unknown, data: Uint8Array) =>
    Uint8Array.from(createHash("sha256").update(data).digest()).buffer;
  vi.spyOn(crypto.subtle, "digest").mockImplementation(digest as typeof crypto.subtle.digest);
});
afterEach(() => void vi.restoreAllMocks());

/** mulberry32 */
function random(seed: number) {
  let a = seed * 7919 + 1;
  const next = () => {
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 2 ** 32;
  };
  const below = (n: number) => Math.floor(next() * n);
  return { below, chance: (p: number) => next() < p, pick: <T>(all: T[]): T => all[below(all.length)]! };
}

const ACCESS = "access" as const;

/** The fields of a copy. */
const namesOf = ({ $type: _, attributes: __, ...fields }: Record<string, unknown>) =>
  Object.keys(fields);
const lateKey = (reader: Did, rkey: string, value: Record<string, unknown>) =>
  [reader, rkey, value.SystemModstamp, ...namesOf(value).sort()].join(" ");

/** A copy that some members read before a placement. */
interface Held {
  uri: string;
  space: { id: number; view: string; readers: Bits };
  rkey: string;
  stamp: string;
  readers: Did[];
  /** All that the store says is, or may be, in the space. */
  beside: string[];
}

class World {
  readonly bed: Bed;
  readonly r: ReturnType<typeof random>;
  private connected: string[];
  private readonly hidden = new Set<string>();
  private readonly noObject = new Set<string>();
  private edits = 0;
  /** Calls that wait to be let through. */
  private readonly waiting: (() => void)[] = [];
  /** Access messages that have begun and not ended. */
  private readonly running = new Set<Promise<void>>();
  /** By member, record and version: the sets of fields they were shown of it. */
  private readonly shown = new Map<string, Set<string>[]>();
  /** By record and version: what it was. */
  private readonly versions = new Map<string, Record<string, unknown>>();
  /** By slot: the records last listed for it, and whether its view changed since. */
  private readonly listings = new Map<number, { ids: Set<string>; changed: boolean }>();
  /** Copies that were excused, for as long as they are read, or are about to be. */
  private late = new Set<string>();
  /** By member: the sets of fields the object had for them. */
  private readonly described = new Map<string, Set<string>[]>();

  constructor(seed: number) {
    this.r = random(seed);
    this.bed = new Bed({ shuffle: true, seed });
    this.bed.pause = () => new Promise((go) => this.waiting.push(go));
    this.noteListings();
    this.bed.users(...NAMES);
    this.bed.store.setObjects([OPP]);
    this.connected = NAMES.slice(0, 3);
    this.bed.connect(...this.connected);
    for (let i = 0; i < 5; i++) this.addRecord();
    this.remember();
  }

  private noteListings(): void {
    const { store } = this.bed;
    const { page, answered, setView } = store;
    const viewOf = (slot: number) => store.views(OPP).find((v) => bits.has(v.slots, slot))?.hash;
    store.page = (slot, object, range, rows) => {
      this.listings.set(slot, { ids: new Set(rows.map((x) => x.id)), changed: false });
      return page.call(store, slot, object, range, rows);
    };
    store.answered = (slot, object, asked, rows) => {
      for (const x of rows) this.listings.get(slot)?.ids.add(x.id);
      answered.call(store, slot, object, asked, rows);
    };
    store.setView = (slot, ...rest) => {
      const had = viewOf(slot);
      setView.call(store, slot, ...rest);
      const listing = this.listings.get(slot);
      const has = viewOf(slot);
      if (listing && had && has && had !== has) listing.changed = true;
    };
  }

  private fieldsOf(name: string): Set<string> {
    const all = this.bed.sf.objects.get(OPP)!.fields.map((f) => f.name);
    return new Set(all.filter((f) => !this.hidden.has(`${name} ${f}`)));
  }

  private records() {
    return [...this.bed.sf.records.values()].filter((x) => x.object === OPP);
  }

  private sees(name: string) {
    if (this.noObject.has(name)) return [];
    return this.records().filter((x) => x.readers.has(this.bed.user(name)));
  }

  /** Notes what Salesforce shows everyone now. */
  private remember(): void {
    const note = (map: Map<string, Set<string>[]>, key: string, fields: Set<string>) => {
      const known = map.get(key) ?? [];
      if (!known.some((k) => k.size === fields.size && [...k].every((f) => fields.has(f)))) {
        map.set(key, [...known, fields]);
      }
    };
    for (const x of this.records()) {
      this.versions.set(`${x.id} ${x.fields.SystemModstamp}`, { ...x.fields });
    }
    for (const name of NAMES) {
      const fields = this.fieldsOf(name);
      if (!this.noObject.has(name)) note(this.described, did(name), fields);
      for (const x of this.sees(name)) {
        note(this.shown, `${did(name)} ${x.id} ${x.fields.SystemModstamp}`, fields);
      }
    }
  }

  private addRecord(): void {
    const n = ++this.edits;
    // Mostly alike, so that spaces hold several records, of which some then part ways.
    const readers = this.r.chance(0.7) ? NAMES.slice(0, 2) : NAMES.filter(() => this.r.chance(0.5));
    const fields = { Name: "Deal", Amount: n, Description: `text ${n}` };
    this.bed.record(OPP, fields, ...readers);
  }

  /** Something changes in Salesforce. */
  change(): void {
    const { r, bed } = this;
    const toggle = (set: Set<string>, key: string) => {
      const on = !set.delete(key);
      if (on) set.add(key);
      return on;
    };
    const records = this.records();
    const name = r.pick(NAMES);
    const kind = r.below(20);
    if (kind < 7 && records.length) {
      const n = ++this.edits;
      const x = r.pick(records);
      // An edit often changes who sees the record, as a new owner does.
      if (r.chance(0.6)) bed.share(x.id, name, !x.readers.has(bed.user(name)));
      if (r.chance(0.3)) this.remember();
      bed.sf.edit(x.id, { Amount: n, Description: `text ${n}` });
    } else if (kind < 10 && records.length) {
      const x = r.pick(records);
      bed.share(x.id, name, !x.readers.has(bed.user(name)));
    } else if (kind < 13) {
      const on = r.chance(0.6);
      for (const x of records) if (r.chance(0.7)) bed.share(x.id, name, on);
    } else if (kind < 16) {
      const field = r.pick(HIDEABLE);
      bed.sf.hideField(OPP, field, bed.user(name), toggle(this.hidden, `${name} ${field}`));
    } else if (kind < 17) {
      bed.sf.hideObject(OPP, bed.user(name), toggle(this.noObject, name));
    } else if (kind < 18 && records.length > 3) {
      bed.sf.remove(r.pick(records).id);
    } else if (records.length < 9) {
      this.addRecord();
    }
    this.remember();
  }

  private comeOrGo(): void {
    const name = this.r.pick(NAMES);
    const there = this.connected.includes(name);
    this.connected = there
      ? this.connected.filter((n) => n !== name)
      : [...this.connected, name];
    this.bed.connect(...this.connected);
  }

  /** Something goes wrong during the next step. */
  private fault(): void {
    const { r, bed } = this;
    let left = 1 + r.below(8);
    const kind = r.below(6);
    if (kind === 0) {
      bed.crashAfter = () => --left === 0;
    } else if (kind === 1) {
      const error = r.pick([
        new PearError(400, "InvalidRequest"),
        new PearError(500, "InternalServerError"),
        new PearError(403, "NotAuthorized"),
      ]);
      this.arm((what) => {
        if (what.startsWith("pear.") && --left === 0) throw error;
      });
    } else if (kind === 2) {
      // Refused, or so it says: it was done.
      bed.crashAfter = (what) => {
        if (what.startsWith("pear.") && --left === 0) throw new PearError(502, "BadGateway");
        return false;
      };
    } else if (kind === 3) {
      const [status, errorCode] = r.pick<[number, string]>([
        [500, "UNKNOWN_EXCEPTION"],
        [400, "INVALID_TYPE"],
        [503, "SERVER_UNAVAILABLE"],
      ]);
      const body = [{ errorCode, message: "by the test" }];
      // INVALID_TYPE only for one: it takes everything of the object from them.
      const whom = errorCode === "INVALID_TYPE" || r.chance(0.4) ? [r.pick(NAMES)] : NAMES;
      for (const n of whom) bed.sf.failNext(bed.user(n), "/composite/sobjects/", status, body);
    } else if (kind === 4) {
      const gone = r.pick(NAMES);
      this.unusable = gone;
    } else if (bed.h.pear.spaces.size > 0) {
      const uri = r.pick([...bed.h.pear.spaces.keys()]);
      bed.h.pear.spaces.delete(uri);
      this.gone.add(uri);
    }
  }

  /** Whose connection cannot be used during the next step. */
  private unusable?: string;
  /** Spaces that pear lost during the next step. */
  private readonly gone = new Set<string>();
  /** Whose connection fetches nothing, for many steps, and whether it answers a describe. */
  private sick?: { name: string; silent: boolean; forGood: boolean };
  /** The space that takes nothing, for as long, and how pear says so. */
  private refusing?: { uri: string; status: number; forGood: boolean };

  /** The record that fails by itself, for as long: it cannot be fetched, or pear does not take it. */
  private readonly everBad = new Set<string>();
  private bad?: { id: string; how: "fetch" | "put"; forGood: boolean };

  /** What lasts longer than a step begins, or ends. */
  private ail(): void {
    const { r, bed } = this;
    const forGood = r.chance(0.5);
    if (!this.sick && r.chance(0.1)) {
      this.sick = { name: r.pick(NAMES), silent: r.chance(0.5), forGood };
    } else if (this.sick && !this.sick.forGood && r.chance(0.2)) {
      this.sick = undefined;
    }
    const spaces = bed.store.spaces();
    if (!this.refusing && spaces.length && r.chance(0.1)) {
      this.refusing = { uri: bed.uri(r.pick(spaces).key), status: r.pick([400, 500]), forGood };
    } else if (this.refusing && !this.refusing.forGood && r.chance(0.2)) {
      this.refusing = undefined;
    }
    const records = this.records();
    if (!this.bad && records.length && r.chance(0.15)) {
      this.bad = { id: r.pick(records).id, how: r.pick(["fetch", "put"]), forGood };
      this.everBad.add(this.bad.id);
      this.stir();
    } else if (this.bad && !this.bad.forGood && r.chance(0.2)) {
      this.bad = undefined;
    }
    this.arm();
  }

  /** Edits what cannot be written now, as nothing fails that has not changed. */
  private stir(): void {
    const { bed, r, refusing, bad } = this;
    if (bad && r.chance(0.5)) {
      // Someone comes to see all of them, but of this one only the version that fails.
      const name = r.pick(NAMES);
      for (const x of this.records()) bed.share(x.id, name);
    }
    const space = bed.store.spaces().find((s) => bed.uri(s.key) === refusing?.uri);
    const there = space && bed.h.pear.spaces.get(bed.uri(space.key));
    const ids = [bad?.id, ...[...(there?.records.values() ?? [])].map((x) => x.rkey)];
    for (const id of new Set(ids)) {
      if (id === undefined || !bed.sf.records.has(id)) continue;
      const n = ++this.edits;
      bed.sf.edit(id, { Amount: n, Description: `text ${n}` });
    }
    this.remember();
  }

  /** Sets what pear refuses: `also` is for one step. */
  private arm(also: (what: string) => void = () => {}): void {
    const { refusing, bad } = this;
    this.bed.before = (what, [space, records]) => {
      if (refusing && what === "pear.putRecords" && space === refusing.uri) {
        throw new PearError(refusing.status, "InvalidRequest");
      }
      const some = what === "pear.putRecords" ? (records as { rkey: string }[]) : [];
      if (bad?.how === "put" && some.some((x) => x.rkey === bad.id)) {
        throw new PearError(400, "InvalidRequest");
      }
      also(what);
    };
  }

  /** The connector reads something. */
  private async read(): Promise<void> {
    const { r, bed } = this;
    const kind = r.below(4);
    if (kind === 0) return bed.list(r.pick(bed.slots()), OPP);
    if (kind === 1) return bed.ask(OPP);
    await bed.listAll(OPP);
    if (kind === 2) await bed.ask(OPP);
  }

  /** Whether it had all the time it needed. */
  private async place(): Promise<boolean> {
    const { r, bed } = this;
    // Salesforce does not stand still while records are placed, nor do calls last for ever.
    let until = r.chance(0.3) ? 1 + r.below(3) : 0;
    let calls = r.chance(0.2) ? r.below(3) : Infinity;
    let time = r.chance(0.1) ? r.below(12) : Infinity;
    const client = (slot: number) => {
      calls--;
      if (--until === 0) this.change();
      return this.client(slot);
    };
    const run = bed.run({
      client,
      more: () => calls > 0,
      now: () => (time-- > 0 ? 0 : 1),
      until: 1,
      batch: 1 + r.below(3),
    });
    await placeObject(run, OPP, r.chance(0.5) ? "changed" : undefined);
    return time > 0;
  }

  /** As it is while something is wrong with someone, or with a record. */
  private client(slot: number) {
    const { bed, bad } = this;
    const c = bed.client(slot);
    if (this.unusable !== undefined && slot === this.slotOf(this.unusable)) {
      c.run = async () => Promise.reject(new ConnectionUnavailable("by the test"));
    } else if (this.sick && slot === this.slotOf(this.sick.name)) {
      c.run = async () => Promise.reject(new Error("salesforce: HTTP 500"));
      if (this.sick.silent) c.describe = c.run as unknown as typeof c.describe;
    } else if (bad?.how === "fetch") {
      const run = c.run.bind(c);
      c.run = async (parts) => {
        const answers = await run(parts);
        return answers.map((answer, i) => {
          const part = parts[i]!;
          const has = "ids" in part && part.ids.includes(bad.id);
          return has ? { error: new Error("salesforce: HTTP 500") } : answer;
        });
      };
    }
    return c;
  }

  private slotOf(name: string): number | undefined {
    return this.bed.store.connections().find((c) => c.member === did(name))?.slot;
  }

  // ---- What runs at the same time ----

  /** Takes one access message, any of those that wait. It is retried when it fails. */
  private startAccess(): void {
    const { bed, r } = this;
    const queue = bed.h.queues.access;
    const [message] = queue.splice(r.below(queue.length), 1);
    // Queues may deliver a message twice, so two may give the same readers at once.
    if (r.chance(0.2)) queue.push(structuredClone(message!));
    const ctx = bed.hooked(bed.h.context(ACCESS));
    const run = bed.connector
      .handleAccess(ctx, message!.body as { t: "apply"; keys: string[] })
      .catch(() => void queue.push(message!))
      .then(() => void this.running.delete(run));
    this.running.add(run);
  }

  /** Does the work, and access messages beside it, one call at a time, in any order. */
  private async beside(work: () => Promise<unknown>, at: string): Promise<void> {
    const { bed, r } = this;
    let done = false;
    let failure: { error: unknown } | undefined;
    const own = work()
      .catch((error: unknown) => void (failure = { error }))
      .then(() => void (done = true));
    for (let idle = 0; !done; ) {
      // A message may come twice, or late: any space's readers may be given again at any time.
      if (r.chance(0.1)) {
        const spaces = [...bed.store.spaces(), ...bed.store.schemaSpaces()];
        if (spaces.length) bed.h.enqueue(ACCESS, { t: "apply", keys: [r.pick(spaces).key] });
      }
      if (bed.h.queues.access.length && this.running.size < 4 && r.chance(0.3)) this.startAccess();
      idle = (await this.letOne(at)) ? 0 : idle + 1;
      if (idle > 1000) throw new Error(`${at}: hangs`);
    }
    await own;
    if (failure) throw (failure as { error: unknown }).error;
  }

  /** Lets one waiting call go on until the next; false when none waits. */
  private async letOne(at: string): Promise<boolean> {
    const before = this.bed.log.length;
    const one = this.waiting.splice(this.r.below(this.waiting.length || 1), 1);
    for (const go of one) go();
    await new Promise((next) => setImmediate(next));
    // Only what is logged changes anything.
    if (this.bed.log.length !== before) this.check(at);
    return one.length > 0;
  }

  /** Every access message ends, those too that a tick would send for what is owed. */
  private async rest(at: string): Promise<void> {
    const { bed } = this;
    const keys = bed.store.toApply(1000);
    if (keys.length) bed.h.enqueue(ACCESS, { t: "apply", keys });
    for (let n = 0; this.running.size > 0 || bed.h.queues.access.length > 0; n++) {
      if (n > 5000) throw new Error(`${at}: access messages without end`);
      if (bed.h.queues.access.length > 0 && this.running.size < 3) this.startAccess();
      await this.letOne(at);
    }
  }

  /** Runs it, perhaps with something going wrong. Whether it threw nothing. */
  private async risk(work: () => Promise<unknown>, at: string): Promise<boolean> {
    if (this.r.chance(0.4)) this.fault();
    let threw = false;
    try {
      await this.beside(work, at);
    } catch (err) {
      threw = true;
      const expected = err instanceof Crash || err instanceof PearError;
      // A listing that fails is one that was not made.
      if (!expected && !/RateLimited|SalesforceRefused/.test((err as Error).name)) throw err;
    }
    this.bed.revive();
    this.arm();
    this.unusable = undefined;
    return !threw;
  }

  async step(at: string): Promise<void> {
    const { r, bed } = this;
    const kind = r.below(10);
    if (kind < 1) this.comeOrGo();
    for (let n = r.below(3); n > 0; n--) this.change();
    if (bed.slots().length === 0) return;
    if (kind < 7) await this.read();
    bed.clock += r.below(20) * 60_000;
    this.ail();
    if (kind > 3) {
      let whole = false;
      const held = this.held();
      const ok = await this.risk(async () => (whole = await this.place()), at);
      if (r.chance(0.5)) {
        await this.rest(at);
        if (ok && whole) this.checkTargets(at);
        this.checkKept(held, at);
      }
      this.gone.clear();
    }
    if (kind > 7) await this.risk(() => placeSchemas(bed.run(), OPP), at);
    if (kind > 7) await this.rest(at);
    this.check(at);
  }

  /** Nobody reads what they were never shown, and what is settled is. */
  check(at: string): void {
    const { store, h } = this.bed;
    const members = store.connections();
    for (const s of [...store.spaces(), ...store.schemaSpaces()]) {
      const uri = this.bed.uri(s.key);
      if (!s.settled || !h.pear.spaces.has(uri)) continue;
      const named = members.filter((c) => bits.has(s.readers, c.slot)).map((c) => c.member);
      const more = h.pear.effectiveReaders(uri).filter((reader) => !named.includes(reader));
      if (more.length) throw new Error(`${at}: ${more} still read a space that is settled`);
    }
    this.noteLate();
    for (const { readers, rkey, value } of this.bed.copies()) {
      for (const reader of readers) this.checkCopy(reader, rkey, value, at);
    }
    if (h.violations.length) throw new Error(`${at}: ${h.violations}`);
  }

  /** Whether Salesforce showed the member this version with these fields. */
  private wasShown(reader: Did, rkey: string, value: Record<string, unknown>): boolean {
    const names = namesOf(value);
    const shown = this.shown.get(`${reader} ${rkey} ${value.SystemModstamp}`);
    return !!shown?.some((all) => names.every((f) => all.has(f)));
  }

  /**
   * A member whose view changed keeps the records last listed for them, and until they list again
   * may read there, in the new view, one that they lost since, or an older version of one that they
   * may read. Noted once the store gives them the copy, as pear may only do so after they listed.
   */
  private noteLate(): void {
    const { store, sf, h } = this.bed;
    if (this.late.size === 0 && ![...this.listings.values()].some((l) => l.changed)) return;
    const still = new Set<string>();
    const views = store.views(OPP);
    for (const s of store.spaces()) {
      const uri = this.bed.uri(s.key);
      const there = h.pear.spaces.get(uri);
      if (!there) continue;
      for (const { slot, member } of store.connections()) {
        if (!bits.has(s.readers, slot) && !h.pear.effectiveReaders(uri).includes(member)) continue;
        const listing = this.listings.get(slot);
        const fields = views.find((v) => bits.has(v.slots, slot))?.fields ?? [];
        for (const { rkey, value } of there.records.values()) {
          if (this.wasShown(member, rkey, value)) continue;
          const key = lateKey(member, rkey, value);
          if (this.late.has(key)) still.add(key);
          if (!listing?.changed || !namesOf(value).every((f) => fields.includes(f))) continue;
          const x = sf.records.get(rkey);
          const name = member.replace("did:plc:", "");
          const reads = !!x && !this.noObject.has(name) && x.readers.has(this.bed.user(name));
          const isOld = reads && String(value.SystemModstamp) < String(x.fields.SystemModstamp);
          if ((isOld || !reads) && listing.ids.has(rkey)) still.add(key);
        }
      }
    }
    this.late = still;
  }

  /** The copies that are read, by those who the store too says read them. */
  private held(): Held[] {
    const { store, h } = this.bed;
    const members = store.connections();
    const rows = this.bed.sql.exec<{ id: string; copies: string }>(
      "SELECT id, copies FROM sf_records WHERE object = ?",
      OPP,
    );
    return store.spaces().flatMap((space) => {
      const uri = this.bed.uri(space.key);
      const there = h.pear.spaces.get(uri);
      if (!there) return [];
      const readers = h.pear.effectiveReaders(uri).filter((reader) => {
        const slot = members.find((c) => c.member === reader)?.slot;
        return slot !== undefined && bits.has(space.readers, slot);
      });
      const isThere = (copies: string) => copies.split(",").some((c) => parseInt(c, 10) === space.id);
      const beside = rows.filter((row) => isThere(row.copies)).map((row) => row.id);
      return [...there.records.values()].map(({ rkey, value }) => {
        return { uri, space, rkey, stamp: String(value.SystemModstamp), readers, beside };
      });
    });
  }

  /**
   * After a placement, however it went: who had a copy and may still read it has that one or a newer
   * one. The exceptions are the losses of others, which wait for nothing: someone lost the record,
   * so that it left the space, or this reader lost another one there, so that they left it. And one
   * that is left out is no reason to keep new readers from its space: it comes back in the end.
   */
  private checkKept(held: Held[], at: string): void {
    const { bed } = this;
    const rows = bed.sql.exec<{ id: string; target: string }>(
      "SELECT id, target FROM sf_records WHERE object = ?",
      OPP,
    );
    const targets = new Map(rows.map((row) => [row.id, row.target]));
    const views = new Map(bed.store.views(OPP).map((v) => [v.hash, v.slots]));
    const spaces = new Map(bed.store.spaces().map((s) => [s.id, s]));
    const leftOut = new Set(bed.store.leftOut(OPP).map((x) => `${x.id} ${x.view}`));
    const copies = bed.copies();
    const lost = (rkey: string, readers: Bits) => {
      const target = targets.get(rkey) ?? "";
      return bits.and(readers, target) !== readers;
    };
    for (const { uri, space, rkey, stamp, readers, beside } of held) {
      if (this.gone.has(uri) || lost(rkey, space.readers)) continue;
      const now = spaces.get(space.id)?.readers ?? "";
      // The placement may have ended before those who were to come did.
      const all = views.get(space.view) ?? "";
      const wanted = beside.map((id) => bits.and(targets.get(id) ?? "", all));
      const grew = [now, ...wanted].some((some) => bits.and(some, space.readers) !== some);
      if (grew && leftOut.has(`${rkey} ${space.view}`)) continue;
      for (const reader of readers) {
        const only = bits.of([this.slotOf(reader.replace("did:plc:", ""))!]);
        if (!bits.and(views.get(space.view) ?? "", only)) continue;
        if (!bits.and(now, only) && beside.some((other) => lost(other, only))) continue;
        const own = copies.filter((c) => c.rkey === rkey && c.readers.includes(reader));
        const has = own.some((c) => String(c.value.SystemModstamp) >= stamp);
        if (!has) throw new Error(`${at}: ${reader} lost ${rkey} at ${stamp}, which they may read`);
      }
    }
  }

  /** Nobody reads a record that the store says they should not. */
  private checkTargets(at: string): void {
    const rows = this.bed.sql.exec<{ id: string; target: string }>(
      "SELECT id, target FROM sf_records WHERE object = ?",
      OPP,
    );
    const targets = new Map(rows.map((row) => [row.id, row.target]));
    const slots = new Map(this.bed.store.connections().map((c) => [c.member, c.slot]));
    for (const { readers, rkey } of this.bed.copies()) {
      if (rkey === OPP) continue;
      for (const reader of readers) {
        const slot = slots.get(reader);
        if (slot !== undefined && bits.has(targets.get(rkey) ?? "", slot)) continue;
        throw new Error(`${at}: ${reader} reads ${rkey}, and is no target`);
      }
    }
  }

  private checkCopy(reader: Did, rkey: string, value: Record<string, unknown>, at: string): void {
    if (rkey === OPP) {
      const names = (value.fields as { name: string }[]).map((f) => f.name);
      const ok = this.described.get(reader)?.some((all) => names.every((f) => all.has(f)));
      if (!ok) throw new Error(`${at}: ${reader} reads of fields never shown: ${names}`);
      return;
    }
    const version = `${rkey} ${value.SystemModstamp}`;
    const names = namesOf(value);
    const ok = this.wasShown(reader, rkey, value) || this.late.has(lateKey(reader, rkey, value));
    if (!ok) throw new Error(`${at}: ${reader} reads ${version} with ${names}, never shown`);
    const was = this.versions.get(version)!;
    const wrong = names.find((name) => String(value[name]) !== String(was[name]));
    if (wrong) throw new Error(`${at}: ${version} has another ${wrong}`);
  }

  /** Pear lost these spaces: found only when something is put in one, or its readers are given. */
  private findLost(): void {
    const { bed } = this;
    for (const s of [...bed.store.spaces(), ...bed.store.schemaSpaces()]) {
      if (!bed.h.pear.spaces.has(bed.uri(s.key))) bed.store.missing(s.key);
    }
  }

  /**
   * After a while nothing changes any more, but what is wrong with one connection, space or record
   * stays wrong. The others get all they should all the same.
   */
  async siege(at: string): Promise<void> {
    const { bed } = this;
    if (!this.sick && !this.refusing && !this.bad) return;
    (bed.sf as unknown as { faults: unknown[] }).faults.length = 0;
    await this.rest(at);
    this.findLost();
    for (let i = 0; i < 12; i++) {
      // At first there is much to do, but then no more.
      if (i < 4) {
        this.stir();
        for (let n = 0; n < 2; n++) this.change();
      }
      // It is left out by now, and someone loses it.
      if (i === 5 && this.bad && bed.sf.records.has(this.bad.id)) {
        bed.share(this.bad.id, this.r.pick(NAMES), false);
      }
      if (i < 7) await bed.listAll(OPP);
      await bed.ask(OPP);
      const held = this.held();
      const run = bed.run({ client: (slot) => this.client(slot) });
      await this.beside(() => placeObject(run, OPP, "changed").catch(this.expected), at);
      await this.rest(at);
      this.check(`${at}, siege ${i}`);
      this.checkTargets(`${at}, siege ${i}`);
      this.checkKept(held, `${at}, siege ${i}`);
      const blamed = bed.store
        .leftOut(OPP)
        .filter((x) => !this.everBad.has(x.id) && !this.isExcused(x));
      if (blamed.length) throw new Error(`${at}, siege ${i}: ${blamed[0]!.id} is blamed`);
      bed.clock += 20 * 60_000;
    }
    this.checkOthers(at);
  }

  /**
   * One that was left out before is left out again without proof when its space refuses everything.
   * That is accepted: it waits a day at most, and nobody loses a copy. The store may keep saying so
   * once the space, or the record, is gone.
   */
  private isExcused({ id, view, tries }: { id: string; view: string; tries: number }): boolean {
    const refusing = this.bed.store
      .spaces()
      .find((s) => this.bed.uri(s.key) === this.refusing?.uri);
    const key = `${id} ${view} ${tries}`;
    if (tries > 1 && refusing?.view === view) this.excused.add(key);
    return this.excused.has(key);
  }
  private readonly excused = new Set<string>();

  private readonly expected = (err: unknown) => {
    if (!(err instanceof PearError)) throw err;
  };

  /**
   * Everyone reads all they should, in its version, but for what must wait: in each view, what is
   * only for the one who fetches nothing, or is or belongs in the space that refuses, or the record
   * that fails; and what is in a space with one that belongs in the space that refuses, as that may
   * get no new readers.
   */
  private checkOthers(at: string): void {
    const { bed, sick, refusing, bad } = this;
    const spaces = bed.store.spaces();
    const only = sick && this.slotOf(sick.name);
    const rows = bed.sql.exec<{ id: string; target: string; copies: string }>(
      "SELECT id, target, copies FROM sf_records WHERE object = ?",
      OPP,
    );
    const copies = bed.copies();
    for (const { hash, slots } of bed.store.views(OPP)) {
      const own = spaces.filter((s) => s.view === hash);
      const refused = own.find((s) => bed.uri(s.key) === refusing?.uri);
      const inside = (copies: string) =>
        own.filter((s) => copies.split(",").some((c) => parseInt(c, 10) === s.id));
      const isRefused = (row: { target: string; copies: string }) => {
        const group = bits.and(row.target, slots);
        return refused && (group === refused.readers || inside(row.copies).includes(refused));
      };
      const waits = rows.filter((row) => {
        const alone = only !== undefined && bits.and(row.target, slots) === bits.of([only]);
        return alone || isRefused(row) || row.id === bad?.id;
      });
      const held = new Set(rows.filter(isRefused).flatMap((row) => inside(row.copies)));
      const free = rows.filter(
        (row) => !waits.includes(row) && !inside(row.copies).some((s) => held.has(s)),
      );
      for (const c of bed.store.connections().filter((x) => bits.has(slots, x.slot))) {
        const name = c.member.replace("did:plc:", "");
        for (const x of this.sees(name)) {
          const [one, ...more] = copies.filter(
            (o) => o.rkey === x.id && o.readers.includes(c.member),
          );
          const right = !more.length && one?.value.SystemModstamp === x.fields.SystemModstamp;
          if (!right && free.some((row) => row.id === x.id)) {
            throw new Error(`${at}: ${name} waits for ${x.id}, for another's trouble`);
          }
        }
      }
    }
  }

  /**
   * Nothing changes or fails any more. Nothing is asked for that the store does not say is owed:
   * neither a full placement, nor readers for a space.
   */
  async quiet(at: string): Promise<void> {
    const { bed } = this;
    this.sick = this.refusing = this.bad = undefined;
    this.arm();
    (bed.sf as unknown as { faults: unknown[] }).faults.length = 0;
    await this.rest(at);
    this.findLost();
    // Whatever failed by itself is tried again by now.
    bed.clock += 24 * 60 * 60_000;
    let settled = false;
    for (let i = 0; i < 12 && !settled; i++) {
      if (i === 0) await bed.listAll(OPP);
      await bed.ask(OPP);
      const from = bed.log.length;
      let done = false;
      await this.beside(async () => {
        await placeSchemas(bed.run(), OPP);
        done = await placeObject(bed.run(), OPP, "changed");
      }, at);
      const pending = bed.store.toApply(100).length + bed.store.toCheck(OPP, 1).length;
      const quiet = !bed.log.slice(from).some((what) => /^pear\.(?!setMembers)/.test(what));
      settled = done && pending === 0 && quiet;
      await this.rest(at);
      this.check(`${at}, quiet ${i}`);
      this.checkTargets(`${at}, quiet ${i}`);
    }
    expect(settled, `${at}: settles`).toBe(true);
    expect(bed.store.owedPlacings(), at).toEqual([]);
    expect(bed.store.lots(OPP, "changed"), at).toEqual([]);
  }

  checkAll(at: string): void {
    const copies = this.bed.copies();
    for (const name of NAMES) {
      const live = this.connected.includes(name);
      const fields = this.fieldsOf(name);
      const wanted = (live ? this.sees(name) : []).map((x) => {
        const own = Object.entries(x.fields).filter(
          ([f, v]) => fields.has(f) && v !== null && !NOT_MIRRORED.includes(f),
        );
        return [x.id, ...own.map(([f, v]) => `${f}=${v}`).sort()].join(" ");
      });
      const reads = copies
        .filter((c) => c.readers.includes(did(name)) && c.rkey !== OPP)
        .map(({ rkey, value: { $type: _, attributes: __, ...own } }) =>
          [rkey, ...Object.entries(own).map(([f, v]) => `${f}=${v}`).sort()].join(" "),
        );
      expect(reads.sort(), `${at}: ${name}`).toEqual(wanted.sort());
      const schemas = copies.filter((c) => c.readers.includes(did(name)) && c.rkey === OPP);
      expect(schemas.length, `${at}: ${name}`).toBe(live && !this.noObject.has(name) ? 1 : 0);
    }
  }
}

it.each(Array.from({ length: BLOCKS }, (_, i) => i))(
  "shows nobody what Salesforce never did, and in the end all it does (block %i)",
  { timeout: 20_000 },
  async (block) => {
    const seeds = Array.from({ length: SEEDS }, (_, i) => FIRST + block * SEEDS + i);
    for (const seed of block === 0 ? [...FOUND, ...seeds] : seeds) {
      const world = new World(seed);
      for (let i = 0; i < STEPS; i++) {
        await world.step(`seed ${seed}, step ${i}`);
      }
      await world.siege(`seed ${seed}`);
      await world.quiet(`seed ${seed}`);
      world.checkAll(`seed ${seed}`);
    }
  },
);
