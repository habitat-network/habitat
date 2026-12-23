// SalesforceStore: the connector's own tables, beside GroupState's in the group's database: the
// connections, the field views, every known record with who reads it, and the spaces. Prefix sf_.
// What is still to be asked of Salesforce, and how far that is, is in progress.ts, and for edits
// between rounds in edits.ts.
//
// A record has two sets of connections. `listed` are those that Salesforce last said can read the
// version we know (`stamp`); `target` are those who should read it in Habitat. A loss leaves both
// at once; a gain reaches `target` when the round is done with the object (gains), or when the
// connection was asked about that record (answered). When a record turns out to be edited, nobody
// has listed the new version yet, so it waits until every connection has answered for the new one.
// Meanwhile `target` gains nobody, as its copies are of the old version; losses still count at once.
//
// CHANGED stays on a record until, for each view its readers have, it has one current copy in a space
// of exactly those readers, or is left out in that view; so what a crash left undone is found among
// the changed ones. Records that must move only because a connection's view changed, or a
// connection went, are not flagged, as that would rewrite them all: only the full lots show those,
// so then the object is owed a full placement.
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

import { SalesforceAllowance } from "./allowance.ts";
import { bits, type Bits } from "./bits.ts";
import { hasSlot, withoutSlot } from "./bits-sql.ts";
import { isUnsettled, SalesforceEdits } from "./edits.ts";
import { usedOf, type Describe, type View } from "./objects.ts";
import type { Change, Lot, Space } from "./plan.ts";
import { SalesforceProgress } from "./progress.ts";
import type { Listed } from "./source.ts";

/** flags of a record: its copies are not as they should be. */
const CHANGED = 1;
/** Also a flag: it waits until every connection has answered for its version. */
const CHECK = 2;

/** Whether a column is another after an update, for a trigger. */
const isOther = (...columns: string[]) =>
  columns.map((c) => `OLD.${c} IS NOT NEW.${c}`).join(" OR ");
/** After such a change the object is to be gone through again. */
const passAgain = (name: string, on: string, row: "OLD" | "NEW" = "NEW") =>
  `CREATE TRIGGER IF NOT EXISTS sf_again_${name} AFTER ${on}
   BEGIN DELETE FROM sf_passes WHERE object = ${row}.object; END`;

/** By copies: spaces come first in it, and the mark of a view sorts before any space's id. */
const IN_A_SPACE = "copies > '0'";
const IN_NO_SPACE = "copies < '0'";

const SCHEMA = [
  `CREATE TABLE IF NOT EXISTS sf_counters (
    name TEXT PRIMARY KEY,
    value INTEGER NOT NULL
  )`,
  // The live connections. failed: when a fetch through it failed last, on a counter. refused: when
  // Salesforce first refused its session, by the clock, if it has not answered it since.
  `CREATE TABLE IF NOT EXISTS sf_connections (
    slot INTEGER PRIMARY KEY,
    id TEXT NOT NULL,
    member TEXT NOT NULL,
    org TEXT,
    user TEXT,
    email TEXT,
    name TEXT,
    error TEXT,
    failed INTEGER,
    refused INTEGER
  )`,
  // Which view a connection has of an object. hash null: none now, but its bits may still be in the
  // records, from when it had one. silent: since when each fetch of the object through it fails, by
  // the clock; null once one does not. silent_last: when the last one failed.
  `CREATE TABLE IF NOT EXISTS sf_slot_views (
    object TEXT NOT NULL,
    slot INTEGER NOT NULL,
    hash TEXT,
    dropped TEXT NOT NULL DEFAULT '[]',
    silent INTEGER,
    silent_last INTEGER,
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
  // asked: while it waits, who answered. copies: how the record is in each space and view, joined by
  // commas. Every space belongs to one view; a view that is not named has no copy. The states:
  //   12    space 12 holds the version `stamp`.
  //   12*   Space 12 may hold an older version, or nothing: a write or a deletion may have begun. It
  //         is to be written again, or deleted. Until then those still allowed may read what is there,
  //         but the space gets no more readers.
  //   !v    View v gets no new copy of this version for now: that failed, and sf_left_out says when
  //         to try again; or it is too large, and not in sf_left_out. An old copy may stay beside it.
  // An edit makes every "12" a "12*", and takes the marks away. One text, as records with the same
  // one are placed alike: it is what the lots are counted by.
  `CREATE TABLE IF NOT EXISTS sf_records (
    object TEXT NOT NULL,
    id TEXT NOT NULL,
    stamp TEXT NOT NULL,
    listed TEXT NOT NULL,
    target TEXT NOT NULL,
    asked TEXT NOT NULL,
    copies TEXT NOT NULL,
    flags INTEGER NOT NULL,
    PRIMARY KEY (object, id)
  ) WITHOUT ROWID`,
  // The lots: they are counted without sorting the object, and one's records found at once.
  `CREATE INDEX IF NOT EXISTS sf_records_lots ON sf_records (object, copies, target, flags)`,
  `CREATE INDEX IF NOT EXISTS sf_records_todo ON sf_records (object, flags, copies, target)
     WHERE flags <> 0`,
  // version: when its readers last changed; applied: the version pear is known to have; given: the
  // last one pear may have, null if it was never about to be given any. missing: 1 when pear said it
  // has no such space, 2 when we are deleting it with all that is in it. schema: it holds its view's
  // object record; holds: a hash of that record, '' when it is not known what is in it. again: when
  // pear was last given the readers it has.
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
    missing INTEGER NOT NULL DEFAULT 0,
    schema INTEGER NOT NULL DEFAULT 0,
    holds TEXT NOT NULL DEFAULT '',
    again INTEGER NOT NULL DEFAULT 0
  )`,
  `CREATE INDEX IF NOT EXISTS sf_spaces_object ON sf_spaces (object)`,
  // Few are in these. Each tick asks for them, more than once.
  `CREATE INDEX IF NOT EXISTS sf_spaces_apply ON sf_spaces (version) WHERE version > applied`,
  `CREATE INDEX IF NOT EXISTS sf_spaces_missing ON sf_spaces (missing, id)`,
  `CREATE INDEX IF NOT EXISTS sf_spaces_empty ON sf_spaces (id) WHERE records = 0 AND schema = 0`,
  `CREATE INDEX IF NOT EXISTS sf_spaces_schema ON sf_spaces (object) WHERE schema = 1`,
  // Objects of which a full placement began and did not finish.
  `CREATE TABLE IF NOT EXISTS sf_owed_placings (object TEXT PRIMARY KEY)`,
  // Copies that failed by themselves: how often they did, and when to try again. A row stays until
  // the view has a current copy, so that one that fails after an edit too is tried less often.
  `CREATE TABLE IF NOT EXISTS sf_left_out (
    object TEXT NOT NULL,
    id TEXT NOT NULL,
    view TEXT NOT NULL,
    tries INTEGER NOT NULL,
    until INTEGER NOT NULL,
    PRIMARY KEY (object, id, view)
  ) WITHOUT ROWID`,
  // Objects that a placement went through, of which nothing changed since: another would find the
  // same, and has to read all of an object's lots for that. left: 'nothing', or 'calls' when it did
  // all that needs no call to Salesforce; null while it goes on.
  `CREATE TABLE IF NOT EXISTS sf_passes (object TEXT PRIMARY KEY, left TEXT) WITHOUT ROWID`,
  // Triggers, as no change may be missed: what someone lost would wait until the next. A record
  // that is only listed concerns no placement yet.
  passAgain("record", `INSERT ON sf_records WHEN NEW.flags <> 0 OR NEW.target <> ''`),
  passAgain(
    "change",
    `UPDATE OF stamp, target, copies, flags ON sf_records
       WHEN ${isOther("stamp", "target", "copies", "flags")}`,
  ),
  passAgain("space", "INSERT ON sf_spaces"),
  passAgain(
    "readers",
    `UPDATE OF view, readers, records, version, applied, given, missing ON sf_spaces
       WHEN ${isOther("view", "readers", "records", "version", "applied", "given", "missing")}`,
  ),
  passAgain("viewer", "INSERT ON sf_slot_views"),
  passAgain("gone", "DELETE ON sf_slot_views", "OLD"),
  passAgain("view", `UPDATE OF hash ON sf_slot_views WHEN ${isOther("hash")}`),
];

const ORG = "salesforceOrg";
const OBJECTS = "salesforceObjects";

/** A copy that fails waits this long, and twice as long each time, up to MOST_WAIT_MS. */
const WAIT_MS = 15 * 60_000;
const MOST_WAIT_MS = 24 * 60 * 60_000;

/** sf_spaces.missing. */
const GONE = 1;
const DYING = 2;

/** Characters of a describe's JSON in one row: under 2 MB, as the JSON is made ASCII first. */
const DESCRIBE_PART = 1_000_000;

/** The org that is mirrored, and its objects that are, in any order. */
export interface Choice {
  org?: string;
  objects: string[];
}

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
  /** When a fetch through it failed last, as failed() counts. */
  failed?: number;
  /** When Salesforce first refused its session, if it has not answered it since. */
  refused?: number;
  /** It is read: it belongs to the chosen org, and is its member's oldest that does. */
  counts: boolean;
}

/** A field view of an object that some connection has. `dropped`: only what all of them drop. */
export interface ViewRow extends View {
  slots: Bits;
}

interface RecordRow {
  id: string;
  stamp: string;
  listed: Bits;
  target: Bits;
  asked: Bits;
  copies: string;
  flags: number;
}

/** sf_records.copies, read: `old` are those of the spaces with a "*", `without` the views left out. */
type Copies = Required<Pick<Lot, "spaces" | "old" | "without">>;

interface SpaceRow {
  id: number;
  key: string;
  object: string;
  view: string;
  readers: Bits;
  records: number;
  settled: number;
  schema: number;
  holds: string;
}

const SPACE = `id, key, object, view, readers, records, schema, holds,
  missing = 0 AND (given IS NULL OR applied = version) AS settled`;
const spaceIn = ({ schema, holds, settled, ...r }: SpaceRow): Space => ({
  ...r,
  settled: settled === 1,
  ...(schema ? { schema: true as const, holds } : {}),
});

function copiesIn(text: string): Copies {
  const parts = text === "" ? [] : text.split(",");
  const ids = parts.filter((p) => !p.startsWith("!"));
  return {
    spaces: ids.map((p) => parseInt(p, 10)),
    old: ids.filter((p) => p.endsWith("*")).map((p) => parseInt(p, 10)),
    without: parts.filter((p) => p.startsWith("!")).map((p) => p.slice(1)),
  };
}

/** One text for the same copies, however they are given. */
function textOf({ spaces, old = [], without = [] }: Pick<Lot, "spaces" | "old" | "without">) {
  return [
    ...[...new Set(spaces)].sort((a, b) => a - b).map((s) => (old.includes(s) ? `${s}*` : `${s}`)),
    ...[...new Set(without)].sort().map((v) => `!${v}`),
  ].join();
}

/** The copies once the record is another version. */
function aged(text: string): string {
  const { spaces } = copiesIn(text);
  return textOf({ spaces, old: spaces });
}

const less = <T>(all: T[], some: T[]) => all.filter((x) => !some.includes(x));

export class SalesforceStore {
  private readonly sql: Sql;
  private readonly state: GroupState;
  /** The clock, for what is timed. */
  readonly now: () => number;
  /** What is still to be asked of Salesforce. By RPC its methods are called like these. */
  readonly progress: SalesforceProgress;
  /** What is still to be asked about edited records. The same. */
  readonly edits: SalesforceEdits;
  /** The calls made, and what else the schedule keeps. The same. */
  readonly schedule: SalesforceAllowance;

  constructor(sql: Sql, state: GroupState, now: () => number = Date.now) {
    this.sql = sql;
    this.state = state;
    this.now = now;
    for (const stmt of SCHEMA) this.sql.exec(stmt);
    this.progress = new SalesforceProgress(sql, this);
    this.edits = new SalesforceEdits(sql, this);
    this.schedule = new SalesforceAllowance(sql, this);
  }

  // ---- Settings -------------------------------------------------------------

  org(): string | undefined {
    return this.state.getSetting<string>(ORG);
  }

  /** Chooses the org, if `had` is still the one that is chosen now. False: it is not. */
  pickOrg(id: string, had: string | null): boolean {
    if ((this.org() ?? null) !== had) return false;
    this.setOrg(id);
    return true;
  }

  /**
   * Another org's records may have the same ids, so nothing known of the last one's is kept. Its
   * objects are not chosen for this one: they may be others, or far larger.
   */
  setOrg(id: string | null): void {
    if ((id ?? undefined) === this.org()) return;
    this.state.setSetting(ORG, id ?? undefined);
    this.state.setSetting(OBJECTS, []);
    this.sql.exec(`DELETE FROM sf_records WHERE ${IN_NO_SPACE}`);
    this.sql.exec("DELETE FROM sf_left_out");
    this.sql.exec(
      `UPDATE sf_records SET stamp = '', listed = '', target = '', asked = '', flags = ${CHANGED}`,
    );
    for (const { object } of this.sql.exec<{ object: string }>(
      "SELECT DISTINCT object FROM sf_spaces",
    )) {
      this.changeCopies(object, (c) => ({ spaces: c.spaces, old: c.spaces, without: [] }));
    }
    for (const s of this.allSpaces()) this.setSpaceReaders(s, "");
    // In no view, no space takes records of the new org.
    this.sql.exec("UPDATE sf_spaces SET view = ''");
    for (const t of ["sf_slot_views", "sf_views", "sf_describes"]) this.sql.exec(`DELETE FROM ${t}`);
    this.progress.restart();
    this.schedule.restart();
  }

  /** The objects chosen to be mirrored: none until some are. */
  objects(): string[] {
    return this.state.getSetting<string[]>(OBJECTS) ?? [];
  }

  /**
   * Chooses these objects, if `had` is still what is chosen now: to count records takes a while, and
   * another may have chosen since, or picked another org. False: it is not, and nothing changed.
   * `counts`: as they were counted for this choice.
   */
  choose(names: string[], had: Choice, counts?: Record<string, number>): boolean {
    const now = this.objects();
    const isSame = had.objects.length === now.length && less(now, had.objects).length === 0;
    if (had.org !== this.org() || !isSame) return false;
    // First: by these the first round knows which object takes the longest.
    if (counts) this.schedule.saveCounts(counts);
    this.setObjects(names);
    return true;
  }

  /** Nobody reads an object left out from now on; its spaces and records are still to be removed. */
  setObjects(names: string[]): void {
    const chosen = [...new Set(names)];
    const had = this.objects();
    const dropped = less(had, chosen);
    this.state.setSetting(OBJECTS, chosen);
    for (const object of dropped) {
      for (const slot of bits.slots(this.viewers(object))) this.leaveView(object, slot);
      this.sql.exec(`DELETE FROM sf_records WHERE object = ? AND ${IN_NO_SPACE}`, object);
    }
    this.progress.forgetObjects(dropped);
    this.progress.toLoad(less(chosen, had));
    this.progress.fill();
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

  /** A fetch through it failed. Whoever failed last is asked last. Returns connections().failed. */
  failed(slot: number): number {
    const at = this.nextNumber("failure");
    this.sql.exec("UPDATE sf_connections SET failed = ? WHERE slot = ?", at, slot);
    return at;
  }

  /**
   * Salesforce refused its session, which may pass: pear hands on such an answer also while it waits
   * to renew the token. Returns for how long that has been so,
   * in ms: since the first refusal after Salesforce answered it last.
   */
  refused(slot: number): number {
    this.sql.exec(
      "UPDATE sf_connections SET refused = ? WHERE slot = ? AND refused IS NULL",
      this.now(),
      slot,
    );
    const [c] = this.sql.exec<{ refused: number }>(
      "SELECT refused FROM sf_connections WHERE slot = ?",
      slot,
    );
    return c ? this.now() - c.refused : 0;
  }

  /** Salesforce answered it, whatever it was asked: its session is good. */
  worked(slot: number): void {
    this.sql.exec(
      "UPDATE sf_connections SET refused = NULL WHERE slot = ? AND refused IS NOT NULL",
      slot,
    );
  }

  /** Nothing of the object can be fetched through it now; it keeps what it reads. */
  fetchedNothing(slot: number, object: string): void {
    this.sql.exec(
      `UPDATE sf_slot_views SET silent = IFNULL(silent, ?), silent_last = ?
       WHERE object = ? AND slot = ?`,
      this.now(),
      this.now(),
      object,
      slot,
    );
  }

  /** Something of the object was fetched through it. */
  fetched(slot: number, object: string): void {
    this.sql.exec(
      "UPDATE sf_slot_views SET silent = NULL WHERE object = ? AND slot = ?",
      object,
      slot,
    );
  }

  /**
   * The connections through which nothing of the object was fetched when it was last tried: for how
   * long that has been so, and how long ago that was, in ms.
   */
  silent(object: string): { slot: number; ms: number; last: number }[] {
    return this.sql.exec(
      `SELECT slot, ? - silent AS ms, ? - silent_last AS last FROM sf_slot_views
       WHERE object = ? AND hash IS NOT NULL AND silent IS NOT NULL ORDER BY slot`,
      this.now(),
      this.now(),
      object,
    );
  }

  /**
   * It cannot be used: signed out, say, or shared no more. It reads nothing from now on, and moves no
   * record. Its row is left to syncConnections; if it is shared still, setView lets it list anew.
   */
  loseConnection(slot: number): void {
    for (const object of this.viewedBy(slot)) this.leaveView(object, slot);
    this.progress.ended(slot);
  }

  /**
   * Every live connection, by slot. One of each member counts, the oldest; but of those that ended
   * and did not work since, only when there is no better, and then the one that did so least often.
   */
  connections(): ConnectionRow[] {
    const org = this.org();
    const best = new Map<unknown, unknown>(
      this.sql
        .exec<{ member: Did; slot: number }>(
          `SELECT c.member, c.slot FROM sf_connections c LEFT JOIN sf_links l ON l.slot = c.slot
           WHERE c.org = ? ORDER BY IFNULL(l.tries, 0) DESC, c.slot DESC`,
          org ?? null,
        )
        .map((c) => [c.member, c.slot]),
    );
    return this.sql
      .exec<Record<string, unknown>>(
        `SELECT slot, id, member, org, user, email, name, error, failed, refused
         FROM sf_connections ORDER BY slot`,
      )
      .map((row) => {
        const c = Object.fromEntries(Object.entries(row).filter(([, v]) => v !== null));
        const counts = best.get(c.member) === c.slot;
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
    // It was described just now.
    if (d) this.worked(slot);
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
    if (had?.hash !== view.hash) this.progress.viewChanged(object, slot, !had?.hash);
    this.saveView(slot, object, view, d);
    if (had?.hash && had.hash !== view.hash) {
      this.dropUnusedViews(object);
      this.settleRecords(object);
      this.beginPlacing(object, true);
    }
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
        return {
          hash,
          fields: JSON.parse(fields) as string[],
          dropped,
          slots: bits.of(own.map((s) => s.slot)),
        };
      });
  }

  /** The describe of one of the view's connections: what usedOf keeps of it. */
  describe(object: string, hash: string): Describe | undefined {
    const json = this.describeJson(object, hash);
    return json ? (JSON.parse(json) as Describe) : undefined;
  }

  // ---- Listing --------------------------------------------------------------

  /**
   * What a connection listed: all it can read with ids after `after` and up to `to`; without `to`,
   * to the end. A known record that is missing is one it no longer reads. Returns how many it lost.
   * One that changed right before it was asked for, `at`, is to be checked, and counts for nobody
   * yet: it may have changed again since, and look the same. A new one that no poll has come to yet
   * is to be checked too: the poll would take it for known, and the others wait for a round.
   */
  page(
    slot: number,
    object: string,
    range: { after?: string; to?: string },
    rows: Listed[],
    at = Infinity,
  ): number {
    if (!bits.has(this.viewers(object), slot)) return 0;
    this.worked(slot);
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
           flags = CASE WHEN ${hasSlot("target", slot)} AND ${IN_A_SPACE}
             THEN flags | ${CHANGED} ELSE flags END
         WHERE ${missing}`,
        ...params,
      );
    }

    const known = this.records(object, rows.map((r) => r.id));
    const unpolled = this.edits.unpolledFrom(object);
    for (const { id, stamp } of rows) {
      const r = known.get(id);
      if (isUnsettled(stamp, at)) {
        if (r && (r.stamp > stamp || (r.stamp === stamp && r.flags & CHECK))) continue;
        this.save(object, toBeChecked(r ?? blank(id), stamp));
      } else if (!r) {
        const flags = stamp >= unpolled ? CHANGED | CHECK : 0;
        this.save(object, { ...blank(id), stamp, listed: bits.of([slot]), flags });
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
        const flags = r.stamp === "" ? r.flags : CHANGED | CHECK;
        this.save(object, { ...toBeChecked(r, stamp), listed: bits.of([slot]), flags });
      }
    }
    return lost;
  }

  /** Records that a poll found: of versions we do not know, everyone is to be asked. */
  edited(object: string, rows: Listed[]): void {
    const known = this.records(object, rows.map((r) => r.id));
    for (const { id, stamp } of rows) {
      const r = known.get(id) ?? blank(id);
      if (r.stamp < stamp) this.save(object, toBeChecked(r, stamp));
    }
  }

  /**
   * What a connection answered when asked about these records: `rows` are those it can read. It
   * counts at once, unlike a page; but while a record waits, nobody is added to who should read it,
   * only taken away. For a connection that cannot be asked, rows is []. `at`: when it was asked. A
   * version that was made right before says nothing yet, as in page(). Returns how many it lost.
   */
  answered(
    slot: number,
    object: string,
    asked: string[],
    rows: Listed[],
    at = Infinity,
  ): number {
    const viewers = this.viewers(object);
    if (!bits.has(viewers, slot)) return 0;
    if (rows.length > 0) this.worked(slot);
    const answers = new Map(rows.map((r) => [r.id, r.stamp]));
    const ids = [...new Set([...asked, ...answers.keys()])];
    const known = this.records(object, ids);
    const only = bits.of([slot]);
    const complete = this.completing(object, viewers);
    let lost = 0;
    for (const id of ids) {
      const had = known.get(id);
      const stamp = answers.get(id);
      if (!had && stamp === undefined) continue;
      let r = { ...(had ?? blank(id)) };
      if (stamp !== undefined && stamp >= r.stamp && isUnsettled(stamp, at)) {
        if (stamp > r.stamp) this.save(object, toBeChecked(r, stamp));
        continue;
      }
      if (stamp === undefined) {
        r.listed = bits.drop(r.listed, slot);
        r.target = bits.drop(r.target, slot);
      } else if (stamp > r.stamp) {
        // Those who answered before did so for an older version.
        r = { ...toBeChecked(r, stamp), listed: only };
      } else if (stamp === r.stamp) {
        r.listed = bits.add(r.listed, slot);
        if (!(r.flags & CHECK)) r.target = bits.add(r.target, slot);
      } else {
        continue; // Read before what is known was: it says nothing of this version.
      }
      if (had && bits.has(had.target, slot) && !bits.has(r.target, slot)) lost++;
      if (had && r.target !== had.target) r.flags |= CHANGED;
      if (r.flags & CHECK) r.asked = bits.add(r.asked, slot);
      complete(r, had);
    }
    if (lost > 0) this.edits.heard(object, slot);
    return lost;
  }

  /**
   * These connections are not waited for: records that wait for their answers are taken from them,
   * and are for the others, if all of them have answered. Returns how many somebody lost.
   */
  giveUpOn(object: string, slots: number[], ids: string[]): number {
    const viewers = this.viewers(object);
    for (const slot of slots) this.edits.heard(object, slot);
    const complete = this.completing(object, viewers);
    const all = bits.of(slots);
    let lost = 0;
    for (const had of this.records(object, ids).values()) {
      if (!(had.flags & CHECK)) continue;
      const out = bits.slots(all).filter((slot) => !bits.has(had.asked, slot));
      const without = (set: Bits) => out.reduce((rest, slot) => bits.drop(rest, slot), set);
      const r = {
        ...had,
        listed: without(had.listed),
        target: without(had.target),
        asked: bits.or(had.asked, all),
      };
      if (r.target !== had.target) {
        r.flags |= CHANGED;
        lost++;
      }
      complete(r, had);
    }
    return lost;
  }

  /**
   * Saves a record that somebody answered for. Once all have, who listed it should read it, and it
   * waits no more: it is to be placed, if anything is to be done for it.
   */
  private completing(object: string, viewers: Bits): (r: RecordRow, had?: RecordRow) => void {
    let settled: ReturnType<typeof this.settledBy> | undefined;
    return (r, had) => {
      const isDone = (r.flags & CHECK) !== 0 && bits.and(viewers, r.asked) === viewers;
      if (isDone) {
        if (r.target !== r.listed) r.flags |= CHANGED;
        Object.assign(r, { target: r.listed, asked: "", flags: r.flags & ~CHECK });
      }
      // It had not changed after all, or what changed is about views it is left out in.
      if (r.flags === CHANGED && r.copies) {
        settled ??= this.settledBy(object);
        if (settled(copiesIn(r.copies), r.target)) r.flags = 0;
      }
      const changed =
        !had || (Object.keys(had) as (keyof RecordRow)[]).some((k) => had[k] !== r[k]);
      if (!changed) return;
      const waits = (r.flags & CHECK) !== 0;
      const isRead = bits.and(viewers, bits.or(r.listed, r.target)) !== "";
      if (waits || r.copies > "0" || isRead) this.save(object, r);
      else this.drop(object, [r.id]);
      if (isDone && r.flags !== 0) this.progress.toPlace(object);
    };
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
    this.settleRecords(object);
    // Records nobody reads, in no space.
    const viewers = this.viewers(object);
    const dead = this.sql
      .exec<{ target: Bits }>(
        `SELECT DISTINCT copies, target FROM sf_records WHERE object = ? AND ${IN_NO_SPACE}`,
        object,
      )
      .filter(({ target }) => bits.and(target, viewers) === "");
    if (dead.length === 0) return;
    this.sql.exec(
      `DELETE FROM sf_records WHERE object = ? AND ${IN_NO_SPACE}
         AND target IN (SELECT value FROM json_each(?)) ${viewers ? `AND flags < ${CHECK}` : ""}`,
      object,
      JSON.stringify(dead.map((d) => d.target)),
    );
  }

  /** Whether more than so many records of the object are to be placed, but for those to be checked. */
  hasToPlace(object: string, more: number): boolean {
    const [{ n } = { n: 0 }] = this.sql.exec<{ n: number }>(
      `SELECT COUNT(*) AS n FROM (SELECT 1 FROM sf_records INDEXED BY sf_records_todo
         WHERE object = ? AND flags <> 0 AND flags = ${CHANGED} LIMIT ?)`,
      object,
      more + 1,
    );
    return n > more;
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

  /**
   * At most `limit` of those of toCheck whose version is no newer than `until`: together those that
   * the same connections answered for.
   */
  waiting(object: string, limit: number, until: string): { asked: Bits; ids: string[] }[] {
    const groups = new Map<Bits, string[]>();
    const rows = this.sql.exec<{ id: string; asked: Bits }>(
      `SELECT id, asked FROM sf_records INDEXED BY sf_records_todo
       WHERE object = ? AND flags <> 0 AND flags >= ${CHECK} AND stamp <= ? LIMIT ?`,
      object,
      until,
      limit,
    );
    for (const { id, asked } of rows) {
      const ids = groups.get(asked);
      if (ids) ids.push(id);
      else groups.set(asked, [id]);
    }
    return [...groups].map(([asked, ids]) => ({ asked, ids }));
  }

  /** The connection's answers for records that wait are for a view it has no more. */
  unasked(object: string, slot: number): void {
    this.sql.exec(
      `UPDATE sf_records INDEXED BY sf_records_todo SET asked = ${withoutSlot("asked", slot)}
       WHERE object = ? AND flags <> 0 AND flags >= ${CHECK} AND ${hasSlot("asked", slot)}`,
      object,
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
   * Before a placement: whether it must be a full one, as asked, or because an earlier full one did
   * not finish, or a view changed since. What moves for that alone is not flagged, so were it
   * forgotten, only the next round would find it. A full one is owed until endPlacing. Records
   * with copies that failed, whose time has come, are changed again.
   */
  beginPlacing(object: string, full: boolean): boolean {
    this.retryLeftOut(object);
    if (full) {
      this.sql.exec("INSERT OR IGNORE INTO sf_owed_placings (object) VALUES (?)", object);
      this.sql.exec("DELETE FROM sf_passes WHERE object = ?", object);
    }
    return full || this.owedPlacings().includes(object);
  }

  /** A full placement did all there was to do. */
  endPlacing(object: string): void {
    this.sql.exec("DELETE FROM sf_owed_placings WHERE object = ?", object);
    this.progress.loaded(object);
  }

  /**
   * What an earlier placement left that went through all, if nothing changed since: "nothing", or
   * only what needs "calls" to Salesforce. Another would find the same.
   */
  passed(object: string): "nothing" | "calls" | undefined {
    const [pass] = this.sql.exec<{ left: "nothing" | "calls" | null }>(
      "SELECT left FROM sf_passes WHERE object = ?",
      object,
    );
    if (pass?.left !== "nothing") return pass?.left ?? undefined;
    // The time of a copy that was left out may have come.
    const due = this.sql.exec(
      "SELECT 1 FROM sf_left_out WHERE object = ? AND until <= ? LIMIT 1",
      object,
      this.now(),
    );
    return due.length > 0 ? undefined : "nothing";
  }

  /** Before a placement reads anything of the object: a change from now on is one it may not see. */
  beginPass(object: string): void {
    this.sql.exec("INSERT OR REPLACE INTO sf_passes (object, left) VALUES (?, NULL)", object);
  }

  /** It went through all; unless something changed meanwhile, another need not. */
  endPass(object: string, left: "nothing" | "calls"): void {
    this.sql.exec("UPDATE sf_passes SET left = ? WHERE object = ?", left, object);
  }

  /** The objects that are owed a full placement. */
  owedPlacings(): string[] {
    return this.sql
      .exec<{ object: string }>("SELECT object FROM sf_owed_placings ORDER BY object")
      .map((r) => r.object);
  }

  /**
   * The object's records by where they are and who should read them. With "changed", only those
   * known to need placing, without those that wait to be checked. That does not find what changed
   * for all because a connection or its view did, so after such a change, and at the end of a
   * round, use the full lots. They read the whole object: call them once a placement, not once a
   * batch. Records in no space that nobody reads yet are not in it. Those with a copy that is left
   * out are in it always, if they are in a space: were they not named, a space would keep its
   * readers for them, and all others would have to move out of it.
   */
  lots(object: string, only?: "changed"): Lot[] {
    const viewers = this.viewers(object);
    const changed = only === "changed";
    type Counted = { copies: string; target: Bits; flags: number; n: number };
    const rows = this.sql.exec<Counted>(
      changed
        ? `SELECT copies, target, flags, COUNT(*) AS n FROM sf_records INDEXED BY sf_records_todo
           WHERE object = ? AND flags <> 0 AND flags = ${CHANGED} GROUP BY copies, target`
        : `SELECT copies, target, flags, COUNT(*) AS n FROM sf_records INDEXED BY sf_records_lots
           WHERE object = ? GROUP BY copies, target, flags`,
      object,
    );
    const some = changed ? this.copyLists(object).filter((c) => /^\d.*!/.test(c)) : [];
    for (const copies of some) {
      rows.push(
        ...this.sql.exec<Counted>(
          `SELECT copies, target, flags, COUNT(*) AS n FROM sf_records INDEXED BY sf_records_lots
           WHERE object = ? AND copies = ? AND flags = 0 GROUP BY target`,
          object,
          copies,
        ),
      );
    }
    const lots = new Map<string, Lot>();
    for (const r of rows) {
      const readers = bits.and(r.target, viewers);
      const { spaces, old, without } = copiesIn(r.copies);
      if (spaces.length === 0 && readers === "") continue;
      const name = `${r.copies}/${readers}`;
      const lot: Lot = lots.get(name) ?? {
        spaces,
        ...(old.length ? { old } : {}),
        ...(without.length ? { without } : {}),
        readers,
        records: 0,
        targets: [],
        ...(changed ? { changed } : {}),
      };
      lot.records += r.n;
      if (!lot.targets!.includes(r.target)) lot.targets!.push(r.target);
      if (r.flags >= CHECK) lot.waiting = (lot.waiting ?? 0) + r.n;
      if (r.flags === 0) delete lot.changed;
      lots.set(name, lot);
    }
    return [...lots.values()];
  }

  /**
   * Some of a lot's records, without those that wait to be checked, unless nobody reads the lot:
   * those can be deleted without asking anyone. Records leave the lot as their copies change, so
   * call it until it is empty.
   */
  inLot(object: string, lot: Lot, limit: number): Listed[] {
    const flags = lot.changed
      ? `flags <> 0 AND flags = ${CHANGED}`
      : lot.readers === ""
        ? "flags >= 0"
        : `flags < ${CHECK}`;
    return this.sql.exec<Listed>(
      `SELECT id, stamp FROM sf_records
         INDEXED BY ${lot.changed ? "sf_records_todo" : "sf_records_lots"}
       WHERE object = ? AND copies = ? AND target IN (SELECT value FROM json_each(?))
         AND ${flags} LIMIT ?`,
      object,
      textOf(lot),
      JSON.stringify(lot.targets ?? [lot.readers]),
      limit,
    );
  }

  /**
   * At most `limit` records that the connection should read, other than these, each from another
   * lot: to find out whether a fetch through it works at all.
   */
  others(object: string, slot: number, but: string[], limit: number): string[] {
    const found: string[] = [];
    let [copies, target] = ["", ""];
    for (let at = ">="; found.length < limit; at = ">") {
      const [next] = this.sql.exec<{ copies: string; target: Bits }>(
        `SELECT copies, target FROM sf_records INDEXED BY sf_records_lots
         WHERE object = ? AND (copies, target) ${at} (?, ?) ORDER BY copies, target LIMIT 1`,
        object,
        copies,
        target,
      );
      if (!next) break;
      ({ copies, target } = next);
      if (!bits.has(target, slot)) continue;
      const [other] = this.sql.exec<{ id: string }>(
        `SELECT id FROM sf_records INDEXED BY sf_records_lots
         WHERE object = ? AND copies = ? AND target = ?
           AND id NOT IN (SELECT value FROM json_each(?)) LIMIT 1`,
        object,
        copies,
        target,
        JSON.stringify(but),
      );
      if (other) found.push(other.id);
    }
    return found;
  }

  /**
   * At most `limit` records, but for these, whose copy in the space is current, and those who should
   * read them there: to find out whether pear takes what it took before. None that is left out in a
   * view, as it may fail again.
   */
  current(
    object: string,
    space: number,
    but: string[],
    limit: number,
  ): { rows: Listed[]; readers: Bits } | undefined {
    const [s] = this.named([space]);
    if (!s) return undefined;
    const viewers = this.viewers(object, s.view);
    for (const copies of this.copyLists(object)) {
      if (!copies.split(",").includes(`${space}`) || copies.includes("!")) continue;
      for (const target of this.targetsOf(object, copies)) {
        const readers = bits.and(target, viewers);
        if (readers === "") continue;
        const rows = this.sql.exec<Listed>(
          `SELECT id, stamp FROM sf_records INDEXED BY sf_records_lots
           WHERE object = ? AND copies = ? AND target = ? AND flags < ${CHECK}
             AND id NOT IN (SELECT value FROM json_each(?)) LIMIT ?`,
          object,
          copies,
          target,
          JSON.stringify(but),
          limit,
        );
        if (rows.length > 0) return { rows, readers };
      }
    }
    return undefined;
  }

  /**
   * Those of these changes that let nobody in who may not read all that is in the space: each record
   * in it is for them too, waits for no answers, and is there in its version. In spaces `made` in
   * this placement there never was another version. Asks the index a few times for each different
   * `copies` of the object, however many records there are: so once a placement, not once a space.
   */
  ready(object: string, rows: Change[], made: number[] = []): Change[] {
    const lists = this.copyLists(object).map((text) => ({ text, ...copiesIn(text) }));
    const spaces = new Map(this.named(rows.map((r) => r.space)).map((s) => [s.id, s]));
    return rows.filter(({ space, readers }) => {
      const s = spaces.get(space);
      if (!s) return false;
      const all = bits.slots(bits.and(readers, this.viewers(object, s.view)));
      const come = bits.of(all.filter((slot) => !bits.has(s.readers, slot)));
      if (come === "") return true;
      return lists
        .filter((c) => c.spaces.includes(space))
        .every(
          ({ text, old }) =>
            (made.includes(space) || !old.includes(space)) &&
            !this.waits(object, text) &&
            this.targetsOf(object, text).every((target) => bits.and(come, target) === come),
        );
    });
  }

  /**
   * Records that wait to be checked, in spaces where someone reads them who no longer should. They
   * cannot be written again yet, but the loss is not to wait for the others' answers: willWrite
   * for these spaces, delete them `from` these spaces in pear, then `left`. Call it after storing
   * narrow, which may take the reader away without that. At most `limit` records.
   */
  mustLeave(object: string, limit: number): { ids: string[]; from: number[] }[] {
    const lots = this.sql.exec<{ copies: string; target: Bits }>(
      `SELECT DISTINCT copies, target FROM sf_records INDEXED BY sf_records_todo
       WHERE object = ? AND flags <> 0 AND flags IN (${CHECK}, ${CHANGED | CHECK})
         AND ${IN_A_SPACE}`,
      object,
    );
    if (lots.length === 0) return [];
    const readers = new Map(this.spaces(object).map((s) => [s.id, s.readers]));
    const out: { ids: string[]; from: number[] }[] = [];
    for (const { copies, target } of lots) {
      const from = copiesIn(copies).spaces.filter((id) => {
        const now = readers.get(id) ?? "";
        return bits.and(now, target) !== now;
      });
      if (from.length === 0 || limit <= 0) continue;
      const ids = this.sql
        .exec<{ id: string }>(
          `SELECT id FROM sf_records INDEXED BY sf_records_lots
           WHERE object = ? AND copies = ? AND target = ? AND flags >= ${CHECK} LIMIT ?`,
          object,
          copies,
          target,
          limit,
        )
        .map((r) => r.id);
      limit -= ids.length;
      out.push({ ids, from });
    }
    return out;
  }

  /**
   * Before anything is written to these spaces, or deleted from them: the records may be in them
   * from now on, and what their copies there hold is not known. For a write, each space must be
   * settled at that time, also one the records are in already: read `settled` again after storing
   * narrow, as that unsettles spaces.
   */
  willWrite(object: string, ids: string[], spaces: number[]): void {
    const known = this.named(spaces);
    const unknown = spaces.filter((s) => !known.some((k) => k.id === s));
    if (unknown.length) throw new Error(`salesforce: no space ${unknown.join(", ")}`);
    const rows = this.records(object, ids);
    for (const id of new Set(ids)) {
      const r = rows.get(id) ?? blank(id);
      const had = copiesIn(r.copies);
      const copies = {
        ...had,
        spaces: [...had.spaces, ...spaces],
        old: [...had.old, ...spaces],
      };
      this.move(object, r, copies, r.flags | CHANGED);
    }
  }

  /**
   * The space holds these versions of the records, whose copies in the spaces they are `leaving` are
   * about to be deleted. A copy of what is no longer the record's version is still an old one.
   */
  placed(
    object: string,
    ids: string[],
    space: number,
    stamps: Record<string, string>,
    leaving: number[] = [],
  ): void {
    const [there] = this.named([space]);
    if (!there) return;
    const settled = this.settledBy(object);
    for (const r of this.records(object, ids).values()) {
      const had = copiesIn(r.copies);
      const current = stamps[r.id] === r.stamp;
      const old = less(had.old, [space]).concat(leaving, current ? [] : [space]);
      const copies = {
        spaces: [...had.spaces, space],
        old,
        without: current ? less(had.without, [there.view]) : had.without,
      };
      this.settle(object, r, copies, settled);
    }
    this.sql.exec(
      `DELETE FROM sf_left_out WHERE object = ? AND view = ?
         AND id IN (SELECT value FROM json_each(?))`,
      object,
      there.view,
      JSON.stringify(ids),
    );
  }

  /** The records are deleted from these spaces. */
  left(object: string, ids: string[], from: number[]): void {
    const settled = this.settledBy(object);
    for (const r of this.records(object, ids).values()) {
      const had = copiesIn(r.copies);
      this.settle(object, r, { ...had, spaces: less(had.spaces, from) }, settled);
    }
  }

  /**
   * The view gets no copy of these versions, and keeps those it has, until the record changes. With
   * "retry", as they failed by themselves, also until beginPlacing tries them again, after a time
   * that grows.
   */
  leaveOut(
    object: string,
    ids: string[],
    view: string,
    stamps: Record<string, string>,
    how?: "retry",
  ): void {
    const settled = this.settledBy(object);
    for (const r of this.records(object, ids).values()) {
      if (stamps[r.id] !== r.stamp) continue;
      const had = copiesIn(r.copies);
      this.settle(object, r, { ...had, without: [...had.without, view] }, settled);
      if (how !== "retry") continue;
      const [last] = this.sql.exec<{ tries: number }>(
        "SELECT tries FROM sf_left_out WHERE object = ? AND id = ? AND view = ?",
        object,
        r.id,
        view,
      );
      const tries = (last?.tries ?? 0) + 1;
      const wait = Math.min(WAIT_MS * 2 ** (tries - 1), MOST_WAIT_MS);
      this.sql.exec(
        `INSERT INTO sf_left_out (object, id, view, tries, until) VALUES (?, ?, ?, ?, ?)
         ON CONFLICT (object, id, view) DO UPDATE SET tries = excluded.tries, until = excluded.until`,
        object,
        r.id,
        view,
        tries,
        this.now() + wait,
      );
    }
  }

  /** The copies that failed, how often they did, and when they are tried again. */
  leftOut(object: string): { id: string; view: string; tries: number; until: number }[] {
    return this.sql.exec("SELECT id, view, tries, until FROM sf_left_out WHERE object = ?", object);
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
      if (r.copies || keep) this.move(object, r, { spaces: [] }, r.flags | CHANGED);
      if (!keep) gone.push(r.id);
    }
    this.drop(object, gone);
  }

  // ---- Spaces ---------------------------------------------------------------

  /** The spaces of records, without those of object records, and those we are deleting. */
  spaces(object?: string): Space[] {
    return this.allSpaces(object).filter((s) => !s.schema);
  }

  /** The spaces of object records: made with "schema", at most one a view. */
  schemaSpaces(object?: string): Space[] {
    return this.sql
      .exec<SpaceRow>(
        `SELECT ${SPACE} FROM sf_spaces WHERE schema = 1 AND missing <> ${DYING}
           ${object === undefined ? "" : "AND object = ?"} ORDER BY id`,
        ...(object === undefined ? [] : [object]),
      )
      .map(spaceIn);
  }

  /** The objects that have spaces, of any kind, also those we are deleting. Each is sought. */
  placedObjects(): string[] {
    const objects: string[] = [];
    for (let last = ""; ; ) {
      const [next] = this.sql.exec<{ object: string }>(
        "SELECT object FROM sf_spaces WHERE object > ? ORDER BY object LIMIT 1",
        last,
      );
      if (!next) return objects;
      objects.push((last = next.object));
    }
  }

  /** Those whose view no connection has any more: to be deleted, then dropSpaces. */
  unusedSchemaSpaces(limit: number): Space[] {
    return this.sql
      .exec<SpaceRow>(
        `SELECT ${SPACE} FROM sf_spaces s INDEXED BY sf_spaces_schema
         WHERE schema = 1 AND NOT EXISTS
           (SELECT 1 FROM sf_slot_views v WHERE v.object = s.object AND v.hash = s.view)
         ORDER BY id LIMIT ?`,
        limit,
      )
      .map(spaceIn);
  }

  /**
   * A space to make in pear. It is empty, and emptySpaces lists it, until willWrite names it. With
   * "schema" it is for its view's object record, and none of the methods about records know it.
   */
  addSpace(object: string, view: string, holds?: "schema"): Space {
    const [row] = this.sql.exec<SpaceRow>(
      `INSERT INTO sf_spaces (id, key, object, view, schema) VALUES (?, ?, ?, ?, ?)
       RETURNING ${SPACE}`,
      this.nextNumber("space"),
      crypto.randomUUID(),
      object,
      view,
      holds === "schema" ? 1 : 0,
    );
    return spaceIn(row!);
  }

  /**
   * Who should read each space. A connection without the space's view is left out. A space that
   * pear may have given readers is not settled after this, until the new ones are applied: read
   * `settled` again before writing to it, also for records that stay in it. Records that are
   * current and now have the right readers are changed no more.
   */
  setReaders(rows: Change[]): void {
    const spaces = new Map(this.named(rows.map((r) => r.space)).map((s) => [s.id, s]));
    for (const { space, readers } of rows) {
      const s = spaces.get(space);
      if (s) this.setSpaceReaders(s, bits.and(readers, this.viewers(s.object, s.view)));
    }
    for (const object of new Set([...spaces.values()].map((s) => s.object))) {
      this.settleRecords(object, new Set(spaces.keys()));
    }
  }

  /**
   * Every connection of `from` now has the view `to`, which has more fields: its spaces are kept,
   * and their records written again. Called before setView for each of them, which then costs
   * nobody their access. Never for fields lost: the old copies stay readable until rewritten.
   */
  renameView(object: string, from: string, to: string): void {
    if (from === to) return;
    const schemas = this.schemaSpaces(object);
    if (schemas.some((s) => s.view === to)) {
      // One is enough: the other is left behind, to be deleted.
      for (const s of schemas.filter((o) => o.view === from)) {
        this.setSpaceReaders(s, "");
        this.sql.exec("UPDATE sf_spaces SET view = '' WHERE id = ?", s.id);
      }
    }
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
    this.sql.exec("DELETE FROM sf_left_out WHERE object = ? AND view = ?", object, from);
    this.rewriteView(object, from);
    this.rewriteView(object, to);
  }

  /**
   * The members who should read the space, to be given to pear: from now on it may have them, even
   * if the write fails or `applied` is never called. `gen` is for pear's guard. All of it is one
   * call: were the generation taken in another, one that reads older readers could have the newer
   * generation, so land last, and those readers would stay.
   */
  beginApply(key: string): { gen: number; version: number; users: Did[] } | undefined {
    const [row] = this.sql.exec<{ version: number; readers: Bits }>(
      "SELECT version, readers FROM sf_spaces WHERE key = ?",
      key,
    );
    if (!row) return undefined;
    const gen = this.state.nextGeneration(key);
    this.give(key, row.version);
    const users = this.connections().filter((c) => bits.has(row.readers, c.slot));
    return { gen, version: row.version, users: users.map((c) => c.member).sort() };
  }

  /** Pear has the readers of this version. A change since stays to apply. */
  applied(key: string, version: number): void {
    this.give(key, version);
    this.sql.exec(
      "UPDATE sf_spaces SET applied = ?, again = ? WHERE key = ? AND applied < ?",
      version,
      this.now(),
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
   * Pear says it has no such space. Nothing is forgotten for that: the space takes no contents, and
   * is owed its readers, until pear has it again (found). One we are deleting stays as it is.
   */
  missing(key: string): void {
    const [s] = this.sql.exec("SELECT 1 FROM sf_spaces WHERE key = ? AND missing = 0", key);
    if (!s) return;
    this.sql.exec(`UPDATE sf_spaces SET missing = ${GONE} WHERE key = ?`, key);
    this.oweReaders(key);
  }

  missingSpaces(limit: number): Space[] {
    return this.sql
      .exec<SpaceRow>(
        `SELECT ${SPACE} FROM sf_spaces WHERE missing = ${GONE} ORDER BY id LIMIT ?`,
        limit,
      )
      .map(spaceIn);
  }

  /**
   * Pear has the space now, whether it was there all along or was made again: it does not say
   * which. So its contents are to be written again, as it may be empty, but only once its readers are
   * applied, as it may still have some we do not know of.
   */
  found(key: string): void {
    const [s] = this.sql.exec<{ id: number; object: string }>(
      `SELECT id, object FROM sf_spaces WHERE key = ? AND missing <> ${DYING}`,
      key,
    );
    if (!s) return;
    this.sql.exec("UPDATE sf_spaces SET missing = 0, holds = '' WHERE id = ?", s.id);
    this.oweReaders(key);
    this.give(key, 0);
    this.rewrite(s.object, [s.id]);
  }

  /** What the object record in a schema space is, as a hash; '' before it is written. */
  setHolds(space: number, hash: string): void {
    this.sql.exec("UPDATE sf_spaces SET holds = ? WHERE id = ?", hash, space);
  }

  /** Spaces no record is or may be in, new ones too, but for those of object records. */
  emptySpaces(limit: number): Space[] {
    return this.sql
      .exec<SpaceRow>(
        `SELECT ${SPACE} FROM sf_spaces WHERE records = 0 AND schema = 0
         ORDER BY id LIMIT ?`,
        limit,
      )
      .map(spaceIn);
  }

  /** Forgets spaces deleted in pear. One that is not empty stays. */
  dropSpaces(ids: number[]): void {
    this.sql.exec(
      "DELETE FROM sf_spaces WHERE records = 0 AND id IN (SELECT value FROM json_each(?))",
      JSON.stringify(ids),
    );
  }

  /**
   * Before pear is asked to delete these spaces of records, with all that is in them. From now on
   * they are no spaces for any other method, and have no readers, so that also the access lane takes
   * them away should pear refuse the deletion. dyingSpaces lists them until dropSpace is done.
   */
  removeSpaces(ids: number[]): void {
    for (const s of this.named(ids)) {
      this.setSpaceReaders(s, "");
      this.sql.exec(`UPDATE sf_spaces SET missing = ${DYING} WHERE id = ?`, s.id);
    }
  }

  dyingSpaces(object?: string): Space[] {
    return this.allSpaces(object, true);
  }

  /**
   * Pear deleted the space: takes at most `limit` records out of it. True once none is left, and the
   * space is forgotten; until then, call again. Records with another copy need not be written again
   * for this, but may be owed one for those who read this one.
   */
  dropSpace(id: number, limit: number): boolean {
    const s = this.dyingSpaces().find((d) => d.id === id);
    if (!s) return true;
    for (const list of this.copyLists(s.object)) {
      const there = copiesIn(list);
      if (!there.spaces.includes(id)) continue;
      const rest = { ...there, spaces: less(there.spaces, [id]) };
      const ids = this.sql
        .exec<{ id: string }>(
          `SELECT id FROM sf_records INDEXED BY sf_records_lots
           WHERE object = ? AND copies = ? LIMIT ?`,
          s.object,
          list,
          limit,
        )
        .map((r) => r.id);
      limit -= ids.length;
      if (rest.spaces.length === 0) {
        this.forget(s.object, ids);
      } else {
        for (const r of this.records(s.object, ids).values()) {
          this.move(s.object, r, rest, r.flags | CHANGED);
        }
      }
      // There may be more of this list.
      if (limit <= 0) return false;
    }
    this.sql.exec("DELETE FROM sf_spaces WHERE id = ?", id);
    this.settleRecords(s.object);
    return true;
  }

  /**
   * Every space of the object, those of object records too, was deleted in pear. Nothing is known of
   * its records any more, nor of what was listed.
   */
  forgetObject(object: string): void {
    const tables = ["sf_records", "sf_spaces", "sf_owed_placings", "sf_left_out", "sf_passes"];
    for (const table of tables) {
      this.sql.exec(`DELETE FROM ${table} WHERE object = ?`, object);
    }
  }

  // ---- Inside ---------------------------------------------------------------

  /** Goes up for each name and never back: a slot, a space's id or a version is used once. */
  nextNumber(name: "slot" | "space" | "version" | "failure" | "question"): number {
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
    this.progress.forgetConnection(slot);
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
      "UPDATE sf_slot_views SET hash = NULL, silent = NULL WHERE object = ? AND slot = ?",
      object,
      slot,
    );
    this.progress.viewLost(object, slot);
    this.leaveSpaces(object, slot);
    this.dropUnusedViews(object);
    // What was owed only for this connection's sake is owed no more.
    this.settleRecords(object);
    this.beginPlacing(object, true);
  }

  /** Takes the connection out of the object's spaces, but for those of one view. */
  private leaveSpaces(object: string, slot: number, but?: string): void {
    for (const s of this.allSpaces(object)) {
      if (s.view !== but) this.setSpaceReaders(s, bits.drop(s.readers, slot));
    }
  }

  /** Pear may have the readers of this version from now on. */
  private give(key: string, version: number): void {
    this.sql.exec(
      "UPDATE sf_spaces SET given = ? WHERE key = ? AND (given IS NULL OR given < ?)",
      version,
      key,
      version,
    );
  }

  private retryLeftOut(object: string): void {
    const now = this.now();
    this.sql.exec(
      `DELETE FROM sf_left_out WHERE object = ? AND until <= ? AND NOT EXISTS
         (SELECT 1 FROM sf_records r WHERE r.object = sf_left_out.object AND r.id = sf_left_out.id)`,
      object,
      now,
    );
    // One view at a time: a record may be left out in more than one. Not record by record, as very
    // many may be due at once. No space gets or loses any by this.
    const due = this.sql.exec<{ view: string }>(
      "SELECT DISTINCT view FROM sf_left_out WHERE object = ? AND until <= ?",
      object,
      now,
    );
    for (const { view } of due) {
      this.sql.exec(
        `UPDATE sf_records SET flags = flags | ${CHANGED},
           copies = trim(replace(',' || copies || ',', ?, ','), ',')
         WHERE object = ? AND instr(',' || copies || ',', ?) > 0
           AND id IN (SELECT id FROM sf_left_out WHERE object = ? AND view = ? AND until <= ?)`,
        `,!${view},`,
        object,
        `,!${view},`,
        object,
        view,
        now,
      );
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
      // No copy has these fields yet.
      this.progress.toLoad([object]);
      this.sql.exec(
        `INSERT INTO sf_views (object, hash, fields) VALUES (?, ?, ?)
         ON CONFLICT (object, hash) DO UPDATE SET fields = excluded.fields`,
        object,
        view.hash,
        fields,
      );
      // The view was renamed, and something may have been placed with the old fields since.
      if (had) this.rewriteView(object, view.hash);
    }
    if (!d) return;
    // After renameView what is kept is of the old fields, whoever described it.
    const describer = had?.fields === fields ? (had.describer ?? undefined) : undefined;
    const taken =
      describer !== undefined &&
      describer !== slot &&
      bits.has(this.viewers(object, view.hash), describer);
    if (taken) return;
    const json = JSON.stringify(usedOf(d)).replace(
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

  /** The view's fields are others: all its copies are to be written again, those left out too. */
  private rewriteView(object: string, view: string): void {
    const own = this.spaces(object).filter((s) => s.view === view);
    this.rewrite(object, own.map((s) => s.id), view);
  }

  /** The copies in these spaces are to be written again. */
  private rewrite(object: string, spaces: number[], view?: string): void {
    this.changeCopies(object, (c) => ({
      ...c,
      old: [...c.old, ...c.spaces.filter((id) => spaces.includes(id))],
      without: c.without.filter((v) => v !== view),
    }));
  }

  /** Changes the copies of all of the object's records alike; a record whose copies do is flagged. */
  private changeCopies(object: string, change: (copies: Copies) => Copies): void {
    // Read first, as the new ones are among them.
    const lists = this.copyLists(object).map((had) => ({ had, now: textOf(change(copiesIn(had))) }));
    const rows = JSON.stringify(lists.filter(({ had, now }) => had !== now));
    if (rows === "[]") return;
    // One statement: one after another, a row changed by the first could be changed by the next.
    this.sql.exec(
      `UPDATE sf_records SET flags = flags | ${CHANGED}, copies =
         (SELECT value ->> 'now' FROM json_each(?) WHERE value ->> 'had' = sf_records.copies)
       WHERE object = ? AND copies IN (SELECT value ->> 'had' FROM json_each(?))`,
      rows,
      object,
      rows,
    );
  }

  /** Every text of copies that records of the object have. Each is sought: no row is scanned. */
  private copyLists(object: string): string[] {
    const lists: string[] = [];
    for (let last = ""; ; ) {
      const [next] = this.sql.exec<{ copies: string }>(
        `SELECT copies FROM sf_records INDEXED BY sf_records_lots
         WHERE object = ? AND copies > ? ORDER BY copies LIMIT 1`,
        object,
        last,
      );
      if (!next) return lists;
      lists.push((last = next.copies));
    }
  }

  /** Every target that records with these copies have; each is sought too. */
  private targetsOf(object: string, copies: string): Bits[] {
    const targets: Bits[] = [];
    for (let at = ">="; ; at = ">") {
      const [next] = this.sql.exec<{ target: Bits }>(
        `SELECT target FROM sf_records INDEXED BY sf_records_lots
         WHERE object = ? AND copies = ? AND target ${at} ? ORDER BY target LIMIT 1`,
        object,
        copies,
        targets.at(-1) ?? "",
      );
      if (!next) return targets;
      targets.push(next.target);
    }
  }

  /** Whether a record with these copies waits to be checked. */
  private waits(object: string, copies: string): boolean {
    const some = this.sql.exec(
      `SELECT 1 FROM sf_records INDEXED BY sf_records_todo
       WHERE object = ? AND flags <> 0 AND flags IN (${CHECK}, ${CHANGED | CHECK}) AND copies = ?
       LIMIT 1`,
      object,
      copies,
    );
    return some.length > 0;
  }

  private allSpaces(object?: string, dying = false): Space[] {
    return this.sql
      .exec<SpaceRow>(
        `SELECT ${SPACE} FROM sf_spaces WHERE missing ${dying ? "=" : "<>"} ${DYING}
           ${object === undefined ? "" : "AND object = ?"}
         ORDER BY id`,
        ...(object === undefined ? [] : [object]),
      )
      .map(spaceIn);
  }

  /** Those of these spaces that there are, without those we are deleting. */
  private named(ids: number[]): Space[] {
    if (ids.length === 0) return [];
    return this.sql
      .exec<SpaceRow>(
        `SELECT ${SPACE} FROM sf_spaces
         WHERE missing <> ${DYING} AND id IN (SELECT value FROM json_each(?)) ORDER BY id`,
        JSON.stringify(ids),
      )
      .map(spaceIn);
  }

  /**
   * Whether nothing is to be done for records with these copies and readers: each view the readers
   * have is either left out, and nobody else reads what is there of it, or has one copy, current,
   * in a space of exactly those readers. As things are now: ask again once anything else changed.
   */
  private settledBy(object: string): (copies: Copies, readers: Bits) => boolean {
    const views = new Map<string, Bits>();
    for (const v of this.sql.exec<{ slot: number; hash: string }>(
      "SELECT slot, hash FROM sf_slot_views WHERE object = ? AND hash IS NOT NULL",
      object,
    )) {
      views.set(v.hash, bits.add(views.get(v.hash) ?? "", v.slot));
    }
    const spaces = new Map(this.spaces(object).map((s) => [s.id, s]));
    return (copies, readers) => {
      const wanted = new Map(
        [...views].flatMap(([view, slots]) => {
          const group = bits.and(readers, slots);
          return group ? [[view, group] as const] : [];
        }),
      );
      const found = new Set<string>();
      for (const id of copies.spaces) {
        const s = spaces.get(id);
        const group = s && wanted.get(s.view);
        if (!group) return false;
        if (copies.without.includes(s.view)) {
          if (bits.and(s.readers, group) !== s.readers) return false;
        } else {
          if (s.readers !== group || copies.old.includes(id) || found.has(s.view)) return false;
          found.add(s.view);
        }
      }
      return [...wanted.keys()].every((v) => found.has(v) || copies.without.includes(v));
    };
  }

  /**
   * Records for which nothing is to be done are changed no more. By lots: a space of many thousands
   * may just have gained a reader. `among`: only those in these spaces.
   */
  private settleRecords(object: string, among?: Set<number>): void {
    const lots = this.sql
      .exec<{ copies: string; target: Bits }>(
        `SELECT DISTINCT copies, target FROM sf_records INDEXED BY sf_records_todo
         WHERE object = ? AND flags <> 0 AND flags = ${CHANGED} AND copies > ''`,
        object,
      )
      .filter((l) => !among || copiesIn(l.copies).spaces.some((id) => among.has(id)));
    if (lots.length === 0) return;
    const settled = this.settledBy(object);
    for (const { copies, target } of lots) {
      if (!settled(copiesIn(copies), target)) continue;
      this.sql.exec(
        `UPDATE sf_records INDEXED BY sf_records_todo SET flags = 0
         WHERE object = ? AND flags <> 0 AND flags = ${CHANGED} AND copies = ? AND target = ?`,
        object,
        copies,
        target,
      );
    }
  }

  private records(object: string, ids: string[]): Map<string, RecordRow> {
    const rows = this.sql.exec<RecordRow>(
      `SELECT id, stamp, listed, target, asked, copies, flags FROM sf_records
       WHERE object = ? AND id IN (SELECT value FROM json_each(?))`,
      object,
      JSON.stringify(ids),
    );
    return new Map(rows.map((r) => [r.id, r]));
  }

  private save(object: string, r: RecordRow): void {
    this.sql.exec(
      `INSERT INTO sf_records (object, id, stamp, listed, target, asked, copies, flags)
       VALUES (?, ?, ?, ?, ?, ?, ?, ?)
       ON CONFLICT (object, id) DO UPDATE SET stamp = excluded.stamp, listed = excluded.listed,
         target = excluded.target, asked = excluded.asked, copies = excluded.copies,
         flags = excluded.flags`,
      object,
      r.id,
      r.stamp,
      r.listed,
      r.target,
      r.asked,
      r.copies,
      r.flags,
    );
  }

  /** Saves a record with these copies, as changed unless nothing is to be done for it. */
  private settle(
    object: string,
    r: RecordRow,
    copies: Copies,
    settled: (copies: Copies, readers: Bits) => boolean,
  ): void {
    // As it will be read: a space is named once.
    const done = !(r.flags & CHECK) && settled(copiesIn(textOf(copies)), r.target);
    this.move(object, r, copies, done ? 0 : r.flags | CHANGED);
  }

  /** Saves a record with these copies, and keeps the spaces' counts. */
  private move(
    object: string,
    r: RecordRow,
    copies: Pick<Lot, "spaces" | "old" | "without">,
    flags: number,
  ): void {
    const [before, after] = [copiesIn(r.copies).spaces, [...new Set(copies.spaces)]];
    const count = "UPDATE sf_spaces SET records = records + ? WHERE id = ?";
    for (const id of less(before, after)) this.sql.exec(count, -1, id);
    for (const id of less(after, before)) this.sql.exec(count, 1, id);
    this.save(object, { ...r, copies: textOf(copies), flags });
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

/** The record is another version now, which nobody listed yet: everyone is to be asked. */
const toBeChecked = (r: RecordRow, stamp: string): RecordRow => ({
  ...r,
  stamp,
  listed: "",
  asked: "",
  copies: r.stamp === stamp ? r.copies : aged(r.copies),
  flags: CHANGED | CHECK,
});

/** A record nothing is known of. */
const blank = (id: string): RecordRow => ({
  id,
  stamp: "",
  listed: "",
  target: "",
  asked: "",
  copies: "",
  flags: 0,
});
