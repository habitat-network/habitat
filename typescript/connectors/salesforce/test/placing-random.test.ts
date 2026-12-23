// Random histories of an org and of the connector: edits, sharing, field access, members who come
// and go, crashes after any call that changes something, failed fetches, and pear refusing calls or
// losing a space. After each step nobody can read, in pear, a version and fields that Salesforce
// never showed them. Once nothing changes any more, everybody reads exactly what it shows them.

import { afterEach, beforeEach, expect, it, vi } from "vitest";

import { PearError, type Did } from "@habitat-network/connector-sdk";

import { placeObject, placeSchemas } from "../src/place.ts";
import { Bed, Crash, did } from "./bed.ts";

const OPP = "Opportunity";
const NAMES = ["anna", "ben", "cat", "dan"];
/** LastViewedDate is dropped, so it shows only in object records. */
const HIDEABLE = ["Amount", "Description", "LastViewedDate"];
const NOT_MIRRORED = ["LastViewedDate", "LastReferencedDate"];
const BLOCKS = 6;
const SEEDS = 10;
const STEPS = 25;

beforeEach(() => void vi.spyOn(console, "warn").mockImplementation(() => {}));
beforeEach(() => void vi.spyOn(console, "error").mockImplementation(() => {}));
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

class World {
  readonly bed: Bed;
  readonly r: ReturnType<typeof random>;
  private connected: string[];
  private readonly hidden = new Set<string>();
  private readonly noObject = new Set<string>();
  private edits = 0;
  /** By member, record and version: the sets of fields they were shown of it. */
  private readonly shown = new Map<string, Set<string>[]>();
  /** By record and version: what it was. */
  private readonly versions = new Map<string, Record<string, unknown>>();
  /** By member: the sets of fields the object had for them. */
  private readonly described = new Map<string, Set<string>[]>();

  constructor(seed: number) {
    this.r = random(seed);
    this.bed = new Bed({ shuffle: true, seed });
    this.bed.users(...NAMES);
    this.bed.store.setObjects([OPP]);
    this.connected = NAMES.slice(0, 3);
    this.bed.connect(...this.connected);
    for (let i = 0; i < 5; i++) this.addRecord();
    this.remember();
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
    const kind = r.below(5);
    if (kind === 0) {
      bed.crashAfter = () => --left === 0;
    } else if (kind === 1) {
      const error = r.pick(["InternalServerError", "SpaceNotFound"]);
      bed.before = (what) => {
        if (what.startsWith("pear.") && --left === 0) throw new PearError(400, error);
      };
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
    } else if (bed.h.pear.spaces.size > 0) {
      bed.h.pear.spaces.delete(r.pick([...bed.h.pear.spaces.keys()]));
    }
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

  private async place(): Promise<void> {
    const { r, bed } = this;
    // Salesforce does not stand still while records are placed, nor do calls last for ever.
    let until = r.chance(0.3) ? 1 + r.below(3) : 0;
    let calls = r.chance(0.2) ? r.below(3) : Infinity;
    const run = bed.run({
      client: (slot) => {
        calls--;
        if (--until === 0) this.change();
        return bed.client(slot);
      },
      more: () => calls > 0,
    });
    await placeObject(run, OPP, r.chance(0.5) ? "changed" : undefined);
  }

  /** Runs it, perhaps with something going wrong. */
  private async risk(work: () => Promise<unknown>): Promise<void> {
    if (this.r.chance(0.4)) this.fault();
    try {
      await work();
    } catch (err) {
      const expected = err instanceof Crash || err instanceof PearError;
      // A listing that fails is one that was not made.
      if (!expected && !/RateLimited|SalesforceRefused/.test((err as Error).name)) throw err;
    }
    this.bed.revive();
  }

  async step(at: string): Promise<void> {
    const { r, bed } = this;
    const kind = r.below(10);
    if (kind < 1) this.comeOrGo();
    for (let n = r.below(3); n > 0; n--) this.change();
    if (bed.slots().length === 0) return;
    if (kind < 7) await this.read();
    if (kind > 3) await this.risk(() => this.place());
    this.check(at);
    if (kind > 7) await this.risk(() => placeSchemas(bed.run(), OPP));
    if (kind > 2) await this.risk(() => bed.drain());
    this.check(at);
  }

  /** Nobody reads what they were never shown. */
  check(at: string): void {
    for (const { readers, rkey, value } of this.bed.copies()) {
      for (const reader of readers) this.checkCopy(reader, rkey, value, at);
    }
    if (this.bed.h.violations.length) throw new Error(`${at}: ${this.bed.h.violations}`);
  }

  private checkCopy(reader: Did, rkey: string, value: Record<string, unknown>, at: string): void {
    if (rkey === OPP) {
      const names = (value.fields as { name: string }[]).map((f) => f.name);
      const ok = this.described.get(reader)?.some((all) => names.every((f) => all.has(f)));
      if (!ok) throw new Error(`${at}: ${reader} reads of fields never shown: ${names}`);
      return;
    }
    const { $type: _, attributes: __, ...fields } = value;
    const version = `${rkey} ${value.SystemModstamp}`;
    const names = Object.keys(fields);
    const ok = this.shown.get(`${reader} ${version}`)?.some((all) => names.every((f) => all.has(f)));
    if (!ok) throw new Error(`${at}: ${reader} reads ${version} with ${names}, never shown`);
    const was = this.versions.get(version)!;
    const wrong = names.find((name) => String(fields[name]) !== String(was[name]));
    if (wrong) throw new Error(`${at}: ${version} has another ${wrong}`);
  }

  /** Nothing changes or fails any more. No full placement is asked for: what needs one is owed. */
  async quiet(at: string): Promise<void> {
    const { bed } = this;
    (bed.sf as unknown as { faults: unknown[] }).faults.length = 0;
    let settled = false;
    for (let i = 0; i < 12 && !settled; i++) {
      if (i === 0) await bed.listAll(OPP);
      await bed.ask(OPP);
      bed.log.length = 0;
      try {
        await placeSchemas(bed.run(), OPP);
        const done = await placeObject(bed.run(), OPP, "changed");
        const pending = bed.store.toApply(100).length + bed.store.toCheck(OPP, 1).length;
        const quiet = !bed.log.some((what) => what.startsWith("pear."));
        // Not before each space was applied once more, below.
        settled = i > 1 && done && pending === 0 && quiet;
      } catch (err) {
        // A space that is gone is only found when something is put in it.
        if (!(err instanceof PearError) || err.error !== "SpaceNotFound") throw err;
      }
      // Every space's readers, so that one that is gone is found.
      for (const { key } of [...bed.store.spaces(), ...bed.store.schemaSpaces()]) {
        if (i < 2) bed.h.enqueue("access", { t: "apply", keys: [key] });
      }
      await bed.drain();
      this.check(`${at}, quiet ${i}`);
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
  async (block) => {
    for (let seed = block * SEEDS; seed < (block + 1) * SEEDS; seed++) {
      const world = new World(seed);
      for (let i = 0; i < STEPS; i++) {
        await world.step(`seed ${seed}, step ${i}`);
      }
      await world.quiet(`seed ${seed}`);
      world.checkAll(`seed ${seed}`);
    }
  },
);
