// SalesforceStore: the connector's own tables, beside GroupState's in the group's database: the
// connections, the field views, every known record with who reads it, and the spaces. Prefix sf_.
//
// A record has two sets of connections. `listed` are those that Salesforce last said can read the
// version we know (`stamp`); `target` are those who should read it in Habitat. A loss leaves both
// at once; a gain reaches `target` when the round is done with the object (gains), or when the
// connection was asked about that record (answered). When a record turns out to be edited, nobody
// has listed the new version yet, so it waits, its old copies as they are, until every connection
// has answered for the new one.
//
// Sets are kept with the bits of connections that are gone, as clearing them would rewrite every
// record when a member leaves. So a set from sf_records is only read together with viewers(). Sets
// in sf_spaces are exact: whoever leaves a view is taken out of its spaces at once.
//
// An object may have a million records, so its rows are worked on by SQL and never read whole. Each
// public method is one change to the database: nothing in it awaits, and what can throw comes first.
// A Durable Object binds at most 100 parameters a statement and holds at most 2 MB in a value, so
// lists go in as one JSON parameter, and describes are split over rows.

import type { Did, GroupState, Sql } from "@habitat-network/connector-sdk";

import { bits, type Bits } from "./bits.ts";
import { DEFAULT_OBJECTS, type Describe, type View } from "./objects.ts";
import type { Lot, Space } from "./plan.ts";
import type { Listed } from "./source.ts";

/** flags of a record: its copies are not as they should be. */
const CHANGED = 1;
/** Also a flag: it waits until every connection has answered for its version. */
const CHECK = 2;

const SCHEMA = [
  `CREATE TABLE IF NOT EXISTS sf_counters (
    name TEXT PRIMARY KEY,
    value INTEGER NOT NULL
  )`,
  // The live connections.
  `CREATE TABLE IF NOT EXISTS sf_connections (
    slot INTEGER PRIMARY KEY,
    id TEXT NOT NULL,
    member TEXT NOT NULL,
    org TEXT,
    user TEXT,
    email TEXT,
    name TEXT,
    error TEXT
  )`,
  // Which view a connection has of an object. hash null: none now, but its bits may still be in the
  // records, from when it had one.
  `CREATE TABLE IF NOT EXISTS sf_slot_views (
    object TEXT NOT NULL,
    slot INTEGER NOT NULL,
    hash TEXT,
    dropped TEXT NOT NULL DEFAULT '[]',
    PRIMARY KEY (object, slot)
  )`,
  // describer: the connection whose describe is kept. Others' may differ in labels, by language.
  `CREATE TABLE IF NOT EXISTS sf_views (
    object TEXT NOT NULL,
    hash TEXT NOT NULL,
    fields TEXT NOT NULL,
    describer INTEGER,
    PRIMARY KEY (object, hash)
  )`,
  `CREATE TABLE IF NOT EXISTS sf_describes (
    object TEXT NOT NULL,
    hash TEXT NOT NULL,
    part INTEGER NOT NULL,
    json TEXT NOT NULL,
    PRIMARY KEY (object, hash, part)
  )`,
  // spaces: every space it may be in, as ids in order, joined by commas. written: the stamp its
  // copies in all of them hold, or '' when that is not known. asked: while it waits, who answered.
  `CREATE TABLE IF NOT EXISTS sf_records (
    object TEXT NOT NULL,
    id TEXT NOT NULL,
    stamp TEXT NOT NULL,
    listed TEXT NOT NULL,
    target TEXT NOT NULL,
    asked TEXT NOT NULL,
    spaces TEXT NOT NULL,
    written TEXT NOT NULL,
    flags INTEGER NOT NULL,
    PRIMARY KEY (object, id)
  ) WITHOUT ROWID`,
  // The lots: they are counted without sorting the object, and one's records found at once.
  `CREATE INDEX IF NOT EXISTS sf_records_lots ON sf_records (object, spaces, target, flags)`,
  `CREATE INDEX IF NOT EXISTS sf_records_todo ON sf_records (object, flags, spaces, target)
     WHERE flags <> 0`,
  // version: when its readers last changed; applied: the version pear is known to have; given: the
  // last one pear may have, null if it was never about to be given any. missing: pear said it has
  // no such space, which it also says when it refuses us.
  `CREATE TABLE IF NOT EXISTS sf_spaces (
    id INTEGER PRIMARY KEY,
    key TEXT NOT NULL UNIQUE,
    object TEXT NOT NULL,
    view TEXT NOT NULL,
    readers TEXT NOT NULL DEFAULT '',
    records INTEGER NOT NULL DEFAULT 0,
    version INTEGER NOT NULL DEFAULT 0,
    applied INTEGER NOT NULL DEFAULT 0,
    given INTEGER,
    missing INTEGER NOT NULL DEFAULT 0
  )`,
  `CREATE INDEX IF NOT EXISTS sf_spaces_object ON sf_spaces (object)`,
];

const ORG = "salesforceOrg";
const OBJECTS = "salesforceObjects";

/** Characters of a describe's JSON in one row: under 2 MB, as the JSON is made ASCII first. */
const DESCRIBE_PART = 1_000_000;

/** A live connection a member shared. */
export interface ConnectionRow {
  slot: number;
  id: string;
  member: Did;
  /** Undefined until learned. */
  org?: string;
  user?: string;
  email?: string;
  name?: string;
  error?: string;
  /** It is read: it belongs to the chosen org, and is its member's oldest that does. */
  counts: boolean;
}

/** A field view of an object that some connection has. `dropped`: only what all of them drop. */
export interface ViewRow extends View {
  slots: Bits;
  describe?: Describe;
}

interface RecordRow {
  id: string;
  stamp: string;
  listed: Bits;
  target: Bits;
  asked: Bits;
  spaces: string;
  written: string;
  flags: number;
}

interface SpaceRow {
  id: number;
  key: string;
  object: string;
  view: string;
  readers: Bits;
  records: number;
  settled: number;
}

const SPACE = `id, key, object, view, readers, records,
  missing = 0 AND (given IS NULL OR applied = version) AS settled`;
const spaceIn = (r: SpaceRow): Space => ({ ...r, settled: r.settled === 1 });

const idsIn = (spaces: string) => (spaces === "" ? [] : spaces.split(",").map(Number));
const spacesOf = (ids: Iterable<number>) => [...new Set(ids)].sort((a, b) => a - b).join(",");

// Bits in SQL, on the hex digit that holds a slot's. Past the front of the text, substr gives ''.
const HEX = "0123456789abcdef";
const digitOf = (column: string, slot: number) => `substr(${column}, -${(slot >> 2) + 1}, 1)`;
/** Whether the set in the column has the slot. */
function hasSlot(column: string, slot: number): string {
  const digits = [...HEX].filter((_, n) => n & (1 << (slot & 3))).map((d) => `'${d}'`);
  return `${digitOf(column, slot)} IN (${digits.join(",")})`;
}
/** The set in the column, without the slot. */
function withoutSlot(column: string, slot: number): string {
  const places = (slot >> 2) + 1;
  const digit = `substr('${HEX}', instr('${HEX}', ${digitOf(column, slot)}) - ${1 << (slot & 3)}, 1)`;
  const front = `substr(${column}, 1, length(${column}) - ${places})`;
  const back = `substr(${column}, length(${column}) - ${places - 2})`;
  return `CASE WHEN ${hasSlot(column, slot)}
    THEN ltrim(${front} || ${digit} || ${back}, '0') ELSE ${column} END`;
}

export class SalesforceStore {
  private readonly sql: Sql;
  private readonly state: GroupState;
  /** The clock, for what is timed. */
  readonly now: () => number;

  constructor(sql: Sql, state: GroupState, now: () => number = Date.now) {
    this.sql = sql;
    this.state = state;
    this.now = now;
    for (const stmt of SCHEMA) this.sql.exec(stmt);
  }

  // ---- Settings -------------------------------------------------------------

  org(): string | undefined {
    return this.state.getSetting<string>(ORG);
  }

  /** Another org's records may have the same ids, so nothing known of the last one's is kept. */
  setOrg(id: string | null): void {
    if ((id ?? undefined) === this.org()) return;
    this.state.setSetting(ORG, id ?? undefined);
    this.sql.exec("DELETE FROM sf_records WHERE spaces = ''");
    this.sql.exec(
      `UPDATE sf_records SET stamp = '', listed = '', target = '', asked = '', written = '',
         flags = ${CHANGED}`,
    );
    for (const s of this.spaces()) this.setSpaceReaders(s, "");
    // In no view, no space takes records of the new org.
    this.sql.exec("UPDATE sf_spaces SET view = ''");
    for (const t of ["sf_slot_views", "sf_views", "sf_describes"]) this.sql.exec(`DELETE FROM ${t}`);
  }

  /** The objects chosen to be mirrored. */
  objects(): string[] {
    return this.state.getSetting<string[]>(OBJECTS) ?? [...DEFAULT_OBJECTS];
  }

  /** Nobody reads an object left out from now on; its spaces and records are still to be removed. */
  setObjects(names: string[]): void {
    const chosen = [...new Set(names)];
    const dropped = this.objects().filter((o) => !chosen.includes(o));
    this.state.setSetting(OBJECTS, chosen);
    for (const object of dropped) {
      for (const slot of bits.slots(this.viewers(object))) this.leaveView(object, slot);
      this.sql.exec("DELETE FROM sf_records WHERE object = ? AND spaces = ''", object);
    }
  }

  // ---- Connections and their views ------------------------------------------

  /**
   * The connections there are now, oldest first. A new one gets a slot nobody had; one that is gone
   * reads nothing from now on. Returns every live one: connections() says which of them count.
   */
  syncConnections(live: { id: string; member: Did }[]): { slot: number; id: string; member: Did }[] {
    const key = (c: { id: string; member: Did }) => JSON.stringify([c.id, c.member]);
    const known = this.sql.exec<{ slot: number; id: string; member: Did }>(
      "SELECT slot, id, member FROM sf_connections",
    );
    const wanted = new Map(live.map((c) => [key(c), c]));
    for (const c of known) {
      if (!wanted.delete(key(c))) this.dropConnection(c.slot);
    }
    for (const c of wanted.values()) this.addConnection(c.id, c.member);
    this.leaveIfNotCounting();
    return this.connections().map(({ slot, id, member }) => ({ slot, id, member }));
  }

  /**
   * Whose connection it is, as Salesforce says. If it was someone else's before (signed in again
   * under the same id), what it listed says nothing, so it gets a new slot.
   */
  learn(slot: number, about: { org: string; user: string; email?: string; name?: string }): void {
    const [c] = this.sql.exec<{ id: string; member: Did; org: string | null; user: string | null }>(
      "SELECT id, member, org, user FROM sf_connections WHERE slot = ?",
      slot,
    );
    if (!c) return;
    let now = slot;
    if (c.org !== null && (c.org !== about.org || c.user !== about.user)) {
      this.dropConnection(slot);
      now = this.addConnection(c.id, c.member);
    }
    this.sql.exec(
      "UPDATE sf_connections SET org = ?, user = ?, email = ?, name = ? WHERE slot = ?",
      about.org,
      about.user,
      about.email ?? null,
      about.name ?? null,
      now,
    );
    this.leaveIfNotCounting();
  }

  /** Why the connection cannot be read, for the page; null when it can. */
  setError(slot: number, error: string | null): void {
    this.sql.exec(
      "UPDATE sf_connections SET error = ? WHERE slot = ? AND error IS NOT ?",
      error,
      slot,
      error,
    );
  }

  /** Every live connection, by slot. */
  connections(): ConnectionRow[] {
    const org = this.org();
    const counted = new Set<Did>();
    return this.sql
      .exec<Record<string, unknown>>(
        "SELECT slot, id, member, org, user, email, name, error FROM sf_connections ORDER BY slot",
      )
      .map((row) => {
        const c = Object.fromEntries(Object.entries(row).filter(([, v]) => v !== null));
        const { member } = c as unknown as ConnectionRow;
        const counts = org !== undefined && c.org === org && !counted.has(member);
        if (counts) counted.add(member);
        return { ...(c as unknown as ConnectionRow), counts };
      });
  }

  /**
   * What the connection sees of the object; null when it cannot list it. It leaves the spaces of
   * the view it had at once. One that had no view must list the object again before it reads any.
   * Ignored for a connection that does not count, and for an object not chosen.
   */
  setView(slot: number, object: string, view: View | null, d?: Describe): void {
    const [had] = this.sql.exec<{ hash: string | null; dropped: string }>(
      "SELECT hash, dropped FROM sf_slot_views WHERE object = ? AND slot = ?",
      object,
      slot,
    );
    const counts = this.connections().some((c) => c.slot === slot && c.counts);
    if (view === null || !counts || !this.objects().includes(object)) {
      if (had?.hash) this.leaveView(object, slot);
      return;
    }
    const dropped = JSON.stringify(view.dropped);
    if (had?.hash !== view.hash || had.dropped !== dropped) {
      if (had?.hash === null) this.clearSlot(object, slot);
      if (had?.hash) this.leaveSpaces(object, slot, view.hash);
      this.sql.exec(
        `INSERT INTO sf_slot_views (object, slot, hash, dropped) VALUES (?, ?, ?, ?)
         ON CONFLICT (object, slot) DO UPDATE SET hash = excluded.hash, dropped = excluded.dropped`,
        object,
        slot,
        view.hash,
        dropped,
      );
    }
    this.saveView(slot, object, view, d);
    if (had?.hash && had.hash !== view.hash) this.dropUnusedViews(object);
  }

  /** The views of the object that some connection has now. */
  views(object: string): ViewRow[] {
    const slots = this.sql.exec<{ hash: string; slot: number; dropped: string }>(
      "SELECT hash, slot, dropped FROM sf_slot_views WHERE object = ? AND hash IS NOT NULL",
      object,
    );
    return this.sql
      .exec<{ hash: string; fields: string }>(
        "SELECT hash, fields FROM sf_views WHERE object = ? ORDER BY hash",
        object,
      )
      .flatMap(({ hash, fields }) => {
        const own = slots.filter((s) => s.hash === hash);
        if (own.length === 0) return [];
        const dropped = own
          .map((s) => JSON.parse(s.dropped) as string[])
          .reduce((all, some) => all.filter((f) => some.includes(f)));
        const json = this.describeJson(object, hash);
        return {
          hash,
          fields: JSON.parse(fields) as string[],
          dropped,
          slots: bits.of(own.map((s) => s.slot)),
          ...(json ? { describe: JSON.parse(json) as Describe } : {}),
        };
      });
  }

  // ---- Listing --------------------------------------------------------------

  /**
   * What a connection listed: all it can read with ids after `after` and up to `to`; without `to`,
   * to the end. A known record that is missing is one it no longer reads. Returns how many it lost.
   */
  page(
    slot: number,
    object: string,
    range: { after?: string; to?: string },
    rows: Listed[],
  ): number {
    if (!bits.has(this.viewers(object), slot)) return 0;
    const ids = JSON.stringify(rows.map((r) => r.id));
    const missing = `object = ? AND id > ? AND id <= ?
      AND (${hasSlot("target", slot)} OR ${hasSlot("listed", slot)})
      AND id NOT IN (SELECT value FROM json_each(?))`;
    // An id is of letters and digits: '~' comes after every one.
    const params = [object, range.after ?? "", range.to ?? "~", ids];
    const [{ n, lost } = { n: 0, lost: 0 }] = this.sql.exec<{ n: number; lost: number }>(
      `SELECT COUNT(*) AS n, IFNULL(SUM(${hasSlot("target", slot)}), 0) AS lost
       FROM sf_records WHERE ${missing}`,
      ...params,
    );
    if (n > 0) {
      this.sql.exec(
        `UPDATE sf_records SET listed = ${withoutSlot("listed", slot)},
           target = ${withoutSlot("target", slot)},
           flags = CASE WHEN ${hasSlot("target", slot)} THEN flags | ${CHANGED} ELSE flags END
         WHERE ${missing}`,
        ...params,
      );
    }

    const known = this.records(object, rows.map((r) => r.id));
    for (const { id, stamp } of rows) {
      const r = known.get(id);
      if (!r) {
        this.save(object, { ...blank(id), stamp, listed: bits.of([slot]) });
      } else if (r.stamp === stamp) {
        if (bits.has(r.listed, slot)) continue;
        // Alone, not by save: a new member's first round does this to every record they see.
        this.sql.exec(
          "UPDATE sf_records SET listed = ? WHERE object = ? AND id = ?",
          bits.add(r.listed, slot),
          object,
          id,
        );
      } else if (r.stamp < stamp) {
        // '' is a record of an org chosen before: nobody listed an older version.
        const wait = r.stamp === "" ? 0 : CHANGED | CHECK;
        const listed = bits.of([slot]);
        this.save(object, { ...r, stamp, listed, asked: "", flags: r.flags | wait });
      }
    }
    return lost;
  }

  /**
   * What a connection answered when asked about these records: `rows` are those it can read. It
   * counts at once, unlike a page. For a connection that cannot be asked, rows is [].
   */
  answered(slot: number, object: string, asked: string[], rows: Listed[]): void {
    const viewers = this.viewers(object);
    if (!bits.has(viewers, slot)) return;
    const answers = new Map(rows.map((r) => [r.id, r.stamp]));
    const ids = [...new Set([...asked, ...answers.keys()])];
    const known = this.records(object, ids);
    const only = bits.of([slot]);
    for (const id of ids) {
      const had = known.get(id);
      const stamp = answers.get(id);
      if (!had && stamp === undefined) continue;
      const r = { ...(had ?? blank(id)) };
      if (stamp === undefined) {
        r.listed = bits.drop(r.listed, slot);
        r.target = bits.drop(r.target, slot);
      } else if (stamp > r.stamp) {
        // Those who answered before did so for an older version.
        Object.assign(r, { stamp, listed: only, target: bits.add(r.target, slot), asked: "" });
        r.flags = CHANGED | CHECK;
      } else if (stamp === r.stamp) {
        r.listed = bits.add(r.listed, slot);
        r.target = bits.add(r.target, slot);
      } else {
        continue; // Read before what is known was: it says nothing of this version.
      }
      if (had && r.target !== had.target) r.flags |= CHANGED;
      if (r.flags & CHECK) {
        r.asked = bits.add(r.asked, slot);
        if (bits.and(viewers, r.asked) === viewers) {
          if (r.target !== r.listed) r.flags |= CHANGED;
          Object.assign(r, { target: r.listed, asked: "", flags: r.flags & ~CHECK });
        }
      }
      const changed =
        !had || (Object.keys(had) as (keyof RecordRow)[]).some((k) => had[k] !== r[k]);
      if (!changed) continue;
      const waits = (r.flags & CHECK) !== 0;
      if (waits || r.spaces || bits.and(viewers, bits.or(r.listed, r.target))) this.save(object, r);
      else this.drop(object, [id]);
    }
  }

  /**
   * Every connection is done listing the object: whoever listed a record should now read it.
   * Records that wait to be checked are left to answered.
   */
  gains(object: string): void {
    this.sql.exec(
      `UPDATE sf_records SET target = listed, flags = flags | ${CHANGED}
       WHERE object = ? AND target <> listed AND flags < ${CHECK}`,
      object,
    );
    // Records nobody reads, in no space.
    const viewers = this.viewers(object);
    const dead = this.sql
      .exec<{ target: Bits }>(
        "SELECT DISTINCT target FROM sf_records WHERE object = ? AND spaces = ''",
        object,
      )
      .filter(({ target }) => bits.and(target, viewers) === "");
    if (dead.length === 0) return;
    this.sql.exec(
      `DELETE FROM sf_records WHERE object = ? AND spaces = ''
         AND target IN (SELECT value FROM json_each(?)) ${viewers ? `AND flags < ${CHECK}` : ""}`,
      object,
      JSON.stringify(dead.map((d) => d.target)),
    );
  }

  /** Records that every connection with a view must be asked about; none when there is none. */
  toCheck(object: string, limit: number): Listed[] {
    if (this.viewers(object) === "") return [];
    return this.sql.exec<Listed>(
      `SELECT id, stamp FROM sf_records INDEXED BY sf_records_todo
       WHERE object = ? AND flags <> 0 AND flags >= ${CHECK} LIMIT ?`,
      object,
      limit,
    );
  }

  /** These may have changed: they are not placed until every connection was asked about them. */
  check(object: string, ids: string[]): void {
    this.sql.exec(
      `UPDATE sf_records SET flags = ${CHANGED | CHECK}, asked = ''
       WHERE object = ? AND id IN (SELECT value FROM json_each(?))`,
      object,
      JSON.stringify(ids),
    );
  }

  // ---- Placing --------------------------------------------------------------

  /**
   * The object's records by where they are and who should read them; with "changed", only those
   * known to need placing, which does not find what changed for all because a connection or its
   * view did. Records in no space that nobody reads yet are left out.
   */
  lots(object: string, only?: "changed"): Lot[] {
    const viewers = this.viewers(object);
    const changed = only === "changed";
    const rows = this.sql.exec<{ spaces: string; target: Bits; n: number; waiting: number }>(
      changed
        ? `SELECT spaces, target, COUNT(*) AS n, 0 AS waiting
           FROM sf_records INDEXED BY sf_records_todo
           WHERE object = ? AND flags <> 0 AND flags = ${CHANGED} GROUP BY spaces, target`
        : `SELECT spaces, target, COUNT(*) AS n, SUM(flags >= ${CHECK}) AS waiting
           FROM sf_records INDEXED BY sf_records_lots
           WHERE object = ? GROUP BY spaces, target`,
      object,
    );
    const lots = new Map<string, Lot>();
    for (const { spaces, target, n, waiting } of rows) {
      const readers = bits.and(target, viewers);
      if (spaces === "" && readers === "") continue;
      const name = `${spaces}/${readers}`;
      const lot = lots.get(name) ?? {
        spaces: idsIn(spaces),
        readers,
        records: 0,
        targets: [],
        ...(changed ? { changed } : {}),
      };
      lot.records += n;
      lot.targets!.push(target);
      // What nobody reads can be deleted without asking anyone.
      if (waiting && readers) lot.waiting = (lot.waiting ?? 0) + waiting;
      lots.set(name, lot);
    }
    return [...lots.values()];
  }

  /**
   * Some of a lot's records, without those that wait to be checked. `written`: every copy holds
   * this version already.
   */
  inLot(object: string, lot: Lot, limit: number): (Listed & { written: boolean })[] {
    const flags = lot.changed
      ? `flags = ${CHANGED}`
      : lot.readers === ""
        ? "flags >= 0"
        : `flags < ${CHECK}`;
    return this.sql
      .exec<Listed & { written: string }>(
        `SELECT id, stamp, written
         FROM sf_records INDEXED BY ${lot.changed ? "sf_records_todo" : "sf_records_lots"}
         WHERE object = ? AND spaces = ? AND target IN (SELECT value FROM json_each(?))
           AND ${flags} ${lot.changed ? "AND flags <> 0" : ""} LIMIT ?`,
        object,
        spacesOf(lot.spaces),
        JSON.stringify(lot.targets ?? [lot.readers]),
        limit,
      )
      .map((r) => ({ ...r, written: r.written !== "" && r.written === r.stamp }));
  }

  /**
   * Before anything is written to these spaces or deleted from others: the records may be in them
   * from now on, and what their copies hold is not known. With no spaces, before only deleting.
   */
  willWrite(object: string, ids: string[], spaces: number[]): void {
    const known = this.knownSpaces();
    const unknown = spaces.filter((s) => !known.has(s));
    if (unknown.length) throw new Error(`salesforce: no space ${unknown.join(", ")}`);
    const rows = this.records(object, ids);
    for (const id of new Set(ids)) {
      const r = rows.get(id) ?? blank(id);
      this.move(object, r, [...idsIn(r.spaces), ...spaces], {
        written: "",
        flags: r.flags | CHANGED,
      });
    }
  }

  /**
   * The records are in exactly these spaces, which hold the versions `stamps`. One that should by
   * now have other readers than those it was placed for, or is a newer version, stays changed.
   */
  placed(
    object: string,
    ids: string[],
    spaces: number[],
    readers: Bits,
    stamps: Record<string, string>,
  ): void {
    const viewers = this.viewers(object);
    const known = this.knownSpaces();
    const there = spaces.filter((s) => known.has(s));
    for (const r of this.records(object, ids).values()) {
      const written = stamps[r.id] ?? (spacesOf(there) === r.spaces ? r.written : "");
      const target = bits.and(r.target, viewers);
      const done =
        there.length === spaces.length &&
        target === bits.and(readers, viewers) &&
        (written === r.stamp || (target === "" && there.length === 0));
      this.move(object, r, there, { written, flags: done ? r.flags & ~CHANGED : r.flags });
    }
  }

  /**
   * No space has these records any more. One that someone listed since is kept, to be placed for
   * them when gains come.
   */
  forget(object: string, ids: string[]): void {
    const viewers = this.viewers(object);
    const gone: string[] = [];
    for (const r of this.records(object, ids).values()) {
      const waits = viewers !== "" && (r.flags & CHECK) !== 0;
      const keep = waits || bits.and(viewers, bits.or(r.listed, r.target)) !== "";
      if (r.spaces || keep) this.move(object, r, [], { written: "", flags: r.flags | CHANGED });
      if (!keep) gone.push(r.id);
    }
    this.drop(object, gone);
  }

  // ---- Spaces ---------------------------------------------------------------

  spaces(object?: string): Space[] {
    return this.sql
      .exec<SpaceRow>(
        `SELECT ${SPACE} FROM sf_spaces ${object === undefined ? "" : "WHERE object = ?"}
         ORDER BY id`,
        ...(object === undefined ? [] : [object]),
      )
      .map(spaceIn);
  }

  /** A space to make in pear. It is empty, and emptySpaces lists it, until willWrite names it. */
  addSpace(object: string, view: string): Space {
    const [row] = this.sql.exec<SpaceRow>(
      `INSERT INTO sf_spaces (id, key, object, view) VALUES (?, ?, ?, ?) RETURNING ${SPACE}`,
      this.nextNumber("space"),
      crypto.randomUUID(),
      object,
      view,
    );
    return spaceIn(row!);
  }

  /** Who should read each space. A connection without the space's view is left out. */
  setReaders(rows: { space: number; readers: Bits }[]): void {
    const spaces = new Map(this.spaces().map((s) => [s.id, s]));
    for (const { space, readers } of rows) {
      const s = spaces.get(space);
      if (s) this.setSpaceReaders(s, bits.and(readers, this.viewers(s.object, s.view)));
    }
  }

  /**
   * Every connection of `from` now has the view `to`, which has more fields: its spaces are kept,
   * and their records written again. Called before setView for each of them, which then costs
   * nobody their access. Never for fields lost: the old copies stay readable until rewritten.
   */
  renameView(object: string, from: string, to: string): void {
    if (from === to) return;
    this.sql.exec("UPDATE sf_spaces SET view = ? WHERE object = ? AND view = ?", to, object, from);
    this.sql.exec(
      "UPDATE sf_slot_views SET hash = ? WHERE object = ? AND hash = ?",
      to,
      object,
      from,
    );
    const known = this.sql.exec("SELECT 1 FROM sf_views WHERE object = ? AND hash = ?", object, to);
    if (known.length === 0) {
      // The old fields stand for the new until setView gives those.
      for (const table of ["sf_views", "sf_describes"]) {
        this.sql.exec(
          `UPDATE ${table} SET hash = ? WHERE object = ? AND hash = ?`,
          to,
          object,
          from,
        );
      }
    }
    this.dropUnusedViews(object);
    this.rewrite(object, this.spacesOfView(object, to));
  }

  /** The members who should read the space. */
  readers(key: string): { version: number; users: Did[] } | undefined {
    const [row] = this.sql.exec<{ version: number; readers: Bits }>(
      "SELECT version, readers FROM sf_spaces WHERE key = ?",
      key,
    );
    if (!row) return undefined;
    const users = this.connections().filter((c) => bits.has(row.readers, c.slot));
    return { version: row.version, users: users.map((c) => c.member).sort() };
  }

  /**
   * Before pear is given the readers of this version: from now on it may have them, even if the
   * write fails or `applied` is never called. False if they changed since they were read: read them
   * again, as records those older readers may not see could be in the space by now.
   */
  applying(key: string, version: number): boolean {
    this.sql.exec(
      "UPDATE sf_spaces SET given = ? WHERE key = ? AND (given IS NULL OR given < ?)",
      version,
      key,
      version,
    );
    const latest = this.sql.exec<{ version: number }>(
      "SELECT version FROM sf_spaces WHERE key = ?",
      key,
    );
    return latest[0]?.version === version;
  }

  /** Pear has the readers of this version. A change since stays to apply. */
  applied(key: string, version: number): void {
    this.applying(key, version);
    this.sql.exec(
      "UPDATE sf_spaces SET applied = ? WHERE key = ? AND applied < ?",
      version,
      key,
      version,
    );
  }

  /** Spaces whose readers pear may not have, longest waiting first. */
  toApply(limit: number): string[] {
    return this.sql
      .exec<{ key: string }>(
        "SELECT key FROM sf_spaces WHERE version > applied ORDER BY version LIMIT ?",
        limit,
      )
      .map((r) => r.key);
  }

  /**
   * Pear says it has no such space. It says so too when it refuses us, so nothing is forgotten: the
   * space takes no contents, and is owed its readers, until found says which it was.
   */
  missing(key: string): void {
    const [s] = this.sql.exec("SELECT 1 FROM sf_spaces WHERE key = ? AND missing = 0", key);
    if (!s) return;
    this.sql.exec("UPDATE sf_spaces SET missing = 1 WHERE key = ?", key);
    this.oweReaders(key);
  }

  missingSpaces(limit: number): Space[] {
    return this.sql
      .exec<SpaceRow>(`SELECT ${SPACE} FROM sf_spaces WHERE missing = 1 ORDER BY id LIMIT ?`, limit)
      .map(spaceIn);
  }

  /**
   * Pear has the space. Not `made`: it was there all along, with readers we may not know of. `made`:
   * it was gone and is there again, empty, so its records are to be written again.
   */
  found(key: string, made: boolean): void {
    const [s] = this.sql.exec<{ id: number; object: string }>(
      "SELECT id, object FROM sf_spaces WHERE key = ?",
      key,
    );
    if (!s) return;
    this.sql.exec("UPDATE sf_spaces SET missing = 0 WHERE key = ?", key);
    this.oweReaders(key);
    if (made) this.rewrite(s.object, [s.id]);
    else this.applying(key, 0);
  }

  /** Spaces no record is or may be in, new ones too. */
  emptySpaces(limit: number): Space[] {
    return this.sql
      .exec<SpaceRow>(`SELECT ${SPACE} FROM sf_spaces WHERE records = 0 ORDER BY id LIMIT ?`, limit)
      .map(spaceIn);
  }

  /** Forgets spaces deleted in pear. One that is not empty stays. */
  dropSpaces(ids: number[]): void {
    this.sql.exec(
      "DELETE FROM sf_spaces WHERE records = 0 AND id IN (SELECT value FROM json_each(?))",
      JSON.stringify(ids),
    );
  }

  // ---- Inside ---------------------------------------------------------------

  /** Goes up for each name and never back: a slot, a space's id or a version is used once. */
  private nextNumber(name: "slot" | "space" | "version"): number {
    return this.sql.exec<{ value: number }>(
      `INSERT INTO sf_counters (name, value) VALUES (?, 1)
       ON CONFLICT (name) DO UPDATE SET value = value + 1 RETURNING value`,
      name,
    )[0]!.value;
  }

  private addConnection(id: string, member: Did): number {
    const slot = this.nextNumber("slot") - 1;
    this.sql.exec("INSERT INTO sf_connections (slot, id, member) VALUES (?, ?, ?)", slot, id, member);
    return slot;
  }

  private dropConnection(slot: number): void {
    for (const object of this.viewedBy(slot)) this.leaveView(object, slot);
    // Its slot is never used again, so nothing needs to know of the bits it left.
    this.sql.exec("DELETE FROM sf_slot_views WHERE slot = ?", slot);
    this.sql.exec("DELETE FROM sf_connections WHERE slot = ?", slot);
  }

  private viewedBy(slot: number): string[] {
    return this.sql
      .exec<{ object: string }>(
        "SELECT object FROM sf_slot_views WHERE slot = ? AND hash IS NOT NULL",
        slot,
      )
      .map((r) => r.object);
  }

  private leaveIfNotCounting(): void {
    for (const { slot, counts } of this.connections()) {
      if (!counts) for (const object of this.viewedBy(slot)) this.leaveView(object, slot);
    }
  }

  /** The connections with a view of the object, or with this view: all others read nothing. */
  private viewers(object: string, hash?: string): Bits {
    return bits.of(
      this.sql
        .exec<{ slot: number; hash: string }>(
          "SELECT slot, hash FROM sf_slot_views WHERE object = ? AND hash IS NOT NULL",
          object,
        )
        .filter((v) => hash === undefined || v.hash === hash)
        .map((v) => v.slot),
    );
  }

  private leaveView(object: string, slot: number): void {
    this.sql.exec(
      "UPDATE sf_slot_views SET hash = NULL WHERE object = ? AND slot = ?",
      object,
      slot,
    );
    this.leaveSpaces(object, slot);
    this.dropUnusedViews(object);
  }

  /** Takes the connection out of the object's spaces, but for those of one view. */
  private leaveSpaces(object: string, slot: number, but?: string): void {
    for (const s of this.spaces(object)) {
      if (s.view !== but) this.setSpaceReaders(s, bits.drop(s.readers, slot));
    }
  }

  private setSpaceReaders(s: Space, readers: Bits): void {
    if (s.readers === readers) return;
    this.sql.exec("UPDATE sf_spaces SET readers = ? WHERE id = ?", readers, s.id);
    this.oweReaders(s.key);
  }

  private oweReaders(key: string): void {
    this.sql.exec(
      "UPDATE sf_spaces SET version = ? WHERE key = ?",
      this.nextNumber("version"),
      key,
    );
  }

  /** Clears a connection's bits in all of the object's records: they are from before it had none. */
  private clearSlot(object: string, slot: number): void {
    this.sql.exec(
      `UPDATE sf_records SET listed = ${withoutSlot("listed", slot)},
         target = ${withoutSlot("target", slot)}, asked = ${withoutSlot("asked", slot)}
       WHERE object = ?
         AND (${["listed", "target", "asked"].map((c) => hasSlot(c, slot)).join(" OR ")})`,
      object,
    );
  }

  private saveView(slot: number, object: string, view: View, d?: Describe): void {
    const fields = JSON.stringify(view.fields);
    const [had] = this.sql.exec<{ fields: string; describer: number | null }>(
      "SELECT fields, describer FROM sf_views WHERE object = ? AND hash = ?",
      object,
      view.hash,
    );
    if (had?.fields !== fields) {
      this.sql.exec(
        `INSERT INTO sf_views (object, hash, fields) VALUES (?, ?, ?)
         ON CONFLICT (object, hash) DO UPDATE SET fields = excluded.fields`,
        object,
        view.hash,
        fields,
      );
      // The view was renamed, and something may have been placed with the old fields since.
      if (had) this.rewrite(object, this.spacesOfView(object, view.hash));
    }
    if (!d) return;
    const describer = had?.describer ?? undefined;
    const taken =
      describer !== undefined &&
      describer !== slot &&
      bits.has(this.viewers(object, view.hash), describer);
    if (taken) return;
    const json = JSON.stringify(d).replace(
      /[^\x00-\x7f]/g,
      (c) => `\\u${c.charCodeAt(0).toString(16).padStart(4, "0")}`,
    );
    if (describer !== slot) {
      this.sql.exec(
        "UPDATE sf_views SET describer = ? WHERE object = ? AND hash = ?",
        slot,
        object,
        view.hash,
      );
    }
    if (json === this.describeJson(object, view.hash)) return;
    this.sql.exec("DELETE FROM sf_describes WHERE object = ? AND hash = ?", object, view.hash);
    for (let at = 0; at < json.length; at += DESCRIBE_PART) {
      this.sql.exec(
        "INSERT INTO sf_describes (object, hash, part, json) VALUES (?, ?, ?, ?)",
        object,
        view.hash,
        at,
        json.slice(at, at + DESCRIBE_PART),
      );
    }
  }

  private describeJson(object: string, hash: string): string {
    return this.sql
      .exec<{ json: string }>(
        "SELECT json FROM sf_describes WHERE object = ? AND hash = ? ORDER BY part",
        object,
        hash,
      )
      .map((p) => p.json)
      .join("");
  }

  private dropUnusedViews(object: string): void {
    for (const table of ["sf_views", "sf_describes"]) {
      this.sql.exec(
        `DELETE FROM ${table} WHERE object = ? AND hash NOT IN
           (SELECT hash FROM sf_slot_views WHERE object = ? AND hash IS NOT NULL)`,
        object,
        object,
      );
    }
  }

  private spacesOfView(object: string, view: string): number[] {
    return this.spaces(object)
      .filter((s) => s.view === view)
      .map((s) => s.id);
  }

  /** The records in these spaces are to be written again. */
  private rewrite(object: string, spaces: number[]): void {
    const among = this.sql
      .exec<{ spaces: string }>(
        "SELECT DISTINCT spaces FROM sf_records WHERE object = ? AND spaces <> ''",
        object,
      )
      .map((r) => r.spaces)
      .filter((list) => idsIn(list).some((id) => spaces.includes(id)));
    if (among.length === 0) return;
    this.sql.exec(
      `UPDATE sf_records SET written = '', flags = flags | ${CHANGED}
       WHERE object = ? AND spaces IN (SELECT value FROM json_each(?))`,
      object,
      JSON.stringify(among),
    );
  }

  private knownSpaces(): Set<number> {
    return new Set(this.sql.exec<{ id: number }>("SELECT id FROM sf_spaces").map((s) => s.id));
  }

  private records(object: string, ids: string[]): Map<string, RecordRow> {
    const rows = this.sql.exec<RecordRow>(
      `SELECT id, stamp, listed, target, asked, spaces, written, flags FROM sf_records
       WHERE object = ? AND id IN (SELECT value FROM json_each(?))`,
      object,
      JSON.stringify(ids),
    );
    return new Map(rows.map((r) => [r.id, r]));
  }

  private save(object: string, r: RecordRow): void {
    this.sql.exec(
      `INSERT INTO sf_records (object, id, stamp, listed, target, asked, spaces, written, flags)
       VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
       ON CONFLICT (object, id) DO UPDATE SET stamp = excluded.stamp, listed = excluded.listed,
         target = excluded.target, asked = excluded.asked, spaces = excluded.spaces,
         written = excluded.written, flags = excluded.flags`,
      object,
      r.id,
      r.stamp,
      r.listed,
      r.target,
      r.asked,
      r.spaces,
      r.written,
      r.flags,
    );
  }

  /** Saves a record as being in these spaces, and keeps the spaces' counts. */
  private move(
    object: string,
    r: RecordRow,
    to: number[],
    how: Pick<RecordRow, "written" | "flags">,
  ): void {
    const spaces = spacesOf(to);
    const [before, after] = [idsIn(r.spaces), idsIn(spaces)];
    const count = "UPDATE sf_spaces SET records = records + ? WHERE id = ?";
    for (const id of before) if (!after.includes(id)) this.sql.exec(count, -1, id);
    for (const id of after) if (!before.includes(id)) this.sql.exec(count, 1, id);
    this.save(object, { ...r, ...how, spaces });
  }

  /** Deletes the rows of records that are in no space. */
  private drop(object: string, ids: string[]): void {
    if (ids.length === 0) return;
    this.sql.exec(
      "DELETE FROM sf_records WHERE object = ? AND id IN (SELECT value FROM json_each(?))",
      object,
      JSON.stringify(ids),
    );
  }
}

/** A record nothing is known of. */
const blank = (id: string): RecordRow => ({
  id,
  stamp: "",
  listed: "",
  target: "",
  asked: "",
  spaces: "",
  written: "",
  flags: 0,
});

type StoreMethods = Omit<SalesforceStore, "now">;

/** SalesforceStore as seen across Durable Object RPC. */
export type AsyncSalesforceStore = {
  [M in keyof StoreMethods]: (
    ...args: Parameters<StoreMethods[M]>
  ) => Promise<ReturnType<StoreMethods[M]>>;
};

/** Every method a caller may name; a record, so that leaving one out does not compile. */
const METHODS: Record<keyof AsyncSalesforceStore, true> = {
  org: true,
  setOrg: true,
  objects: true,
  setObjects: true,
  syncConnections: true,
  learn: true,
  setError: true,
  connections: true,
  setView: true,
  views: true,
  page: true,
  answered: true,
  gains: true,
  toCheck: true,
  check: true,
  lots: true,
  inLot: true,
  willWrite: true,
  placed: true,
  forget: true,
  spaces: true,
  addSpace: true,
  setReaders: true,
  renameView: true,
  readers: true,
  applying: true,
  applied: true,
  toApply: true,
  missing: true,
  missingSpaces: true,
  found: true,
  emptySpaces: true,
  dropSpaces: true,
};

/** Runs one method by name; a name that is not a store method is refused. */
export function callStore(store: SalesforceStore, method: string, args: unknown[]): unknown {
  if (!Object.hasOwn(METHODS, method)) {
    throw new TypeError(`SalesforceStore has no method ${method}`);
  }
  const run = store[method as keyof AsyncSalesforceStore] as (...a: unknown[]) => unknown;
  return run.apply(store, args);
}

/** An AsyncSalesforceStore that sends each call, by name, through `call`. */
export function storeVia(
  call: (method: string, args: unknown[]) => Promise<unknown>,
): AsyncSalesforceStore {
  return Object.fromEntries(
    Object.keys(METHODS).map((m) => [m, (...args: unknown[]) => call(m, args)]),
  ) as unknown as AsyncSalesforceStore;
}

/** Wraps a SalesforceStore as an AsyncSalesforceStore (tests, and in-process use). */
export function asyncSalesforceStore(store: SalesforceStore): AsyncSalesforceStore {
  return storeVia(async (method, args) => callStore(store, method, args));
}
