// GongStore: the connector's own tables, beside GroupState's in the group's database. They hold who
// should read each space, which space each record is in, and the calls known. Tables are prefixed
// gong_.
//
// A Durable Object binds at most 100 parameters a statement and holds at most 2 MB in a row, so
// lists go in as one JSON parameter or a row at a time, and the people are split over rows.

import type { Did, GroupState, Sql } from "@habitat-network/connector-sdk";

import type { People } from "./access.ts";
import type { GongStatus, PassName } from "./schedule.ts";
import type { Range } from "./source.ts";
import { NS, type Spec } from "./spaces.ts";

const SCHEMA = [
  // The last People read, as JSON split over rows.
  `CREATE TABLE IF NOT EXISTS gong_people (
    part INTEGER PRIMARY KEY,
    json TEXT NOT NULL
  )`,
  // The workspaces of the last answer that had some: by them it is known to be the same company.
  `CREATE TABLE IF NOT EXISTS gong_workspaces (
    id TEXT PRIMARY KEY
  )`,
  `CREATE TABLE IF NOT EXISTS gong_counters (
    name TEXT PRIMARY KEY,
    value INTEGER NOT NULL
  )`,
  // users (Gong ids) and through (coverage space keys) are who should read the space; version is
  // when that last changed, and applied the version pear is known to have. given: pear may have
  // some readers for it, whatever applied says. missing: pear said it has no such space, which it
  // also says while the group's session is denied; it is not asked for before ask_at. queued is the
  // version last queued to be applied, and queued_at when, in ms. empty: no record is or may be in
  // it, so it can be deleted. A coverage space never holds any and is never empty. changed: the
  // version that last changed the readers, as making a space again does not. stale_at: since when
  // the space is missing or applied is behind that, in ms. applying: the generation of the last
  // apply begun, until it is known to have ended, those before it being done or refused by then.
  // The space is not deleted before: made again, it could get older readers from that apply.
  // applied_at: when pear last took its readers, in ms.
  `CREATE TABLE IF NOT EXISTS gong_spaces (
    key TEXT PRIMARY KEY,
    kind TEXT NOT NULL,
    spec TEXT NOT NULL,
    users TEXT NOT NULL,
    through TEXT NOT NULL,
    version INTEGER NOT NULL,
    applied INTEGER NOT NULL DEFAULT 0,
    given INTEGER NOT NULL DEFAULT 0,
    missing INTEGER NOT NULL DEFAULT 0,
    ask_at INTEGER NOT NULL DEFAULT 0,
    queued INTEGER NOT NULL DEFAULT 0,
    queued_at INTEGER NOT NULL DEFAULT 0,
    changed INTEGER NOT NULL DEFAULT 0,
    stale_at INTEGER NOT NULL DEFAULT 0,
    applying INTEGER NOT NULL DEFAULT 0,
    applied_at INTEGER NOT NULL DEFAULT 0,
    empty INTEGER NOT NULL
  )`,
  `CREATE INDEX IF NOT EXISTS gong_spaces_kind ON gong_spaces (kind, key)`,
  `CREATE INDEX IF NOT EXISTS gong_spaces_to_apply ON gong_spaces (version)
     WHERE version > applied`,
  `CREATE INDEX IF NOT EXISTS gong_spaces_missing ON gong_spaces (key) WHERE missing = 1`,
  `CREATE INDEX IF NOT EXISTS gong_spaces_empty ON gong_spaces (key) WHERE empty = 1`,
  // Every space a record may be in. hash is of the value there; null while that is not known,
  // because a write or a deletion began and is not known to have ended.
  `CREATE TABLE IF NOT EXISTS gong_locations (
    collection TEXT NOT NULL,
    id TEXT NOT NULL,
    key TEXT NOT NULL,
    rkey TEXT NOT NULL,
    hash TEXT,
    parent TEXT,
    PRIMARY KEY (collection, id, key)
  )`,
  `CREATE INDEX IF NOT EXISTS gong_locations_key ON gong_locations (key, collection)`,
  `CREATE INDEX IF NOT EXISTS gong_locations_parent ON gong_locations (collection, parent)
     WHERE parent IS NOT NULL`,
  // The calls Gong was seen to have. started is in ms; known is how many windows had begun when the
  // call was first seen. transcript: it was read, though perhaps too large to keep. Until then,
  // tries is how often Gong was asked for it, and asked_at when last, in ms. content_at: when its
  // content was read, in ms; 0 for never.
  `CREATE TABLE IF NOT EXISTS gong_calls (
    id TEXT PRIMARY KEY,
    started INTEGER NOT NULL,
    workspace TEXT NOT NULL,
    known INTEGER NOT NULL,
    transcript INTEGER NOT NULL DEFAULT 0,
    tries INTEGER NOT NULL DEFAULT 0,
    asked_at INTEGER NOT NULL DEFAULT 0,
    content_at INTEGER NOT NULL DEFAULT 0
  )`,
  `CREATE INDEX IF NOT EXISTS gong_calls_started ON gong_calls (started)`,
  // What was listed so far in each pass's window: calls, or for some passes records.
  `CREATE TABLE IF NOT EXISTS gong_seen (
    pass TEXT NOT NULL,
    id TEXT NOT NULL,
    PRIMARY KEY (pass, id)
  )`,
  // How often a pass's window was started again since a listing of it got further than `pages`.
  `CREATE TABLE IF NOT EXISTS gong_restarts (
    pass TEXT PRIMARY KEY,
    pages INTEGER NOT NULL,
    restarts INTEGER NOT NULL
  )`,
  // The months whose records a pass read for good, YYYY-MM.
  `CREATE TABLE IF NOT EXISTS gong_fixed (
    pass TEXT NOT NULL,
    month TEXT NOT NULL,
    PRIMARY KEY (pass, month)
  )`,
  // Passes to run before their time; seq grows with each time one is made due.
  `CREATE TABLE IF NOT EXISTS gong_due (
    pass TEXT PRIMARY KEY,
    seq INTEGER NOT NULL
  )`,
  // Where each pass stands: a PassRow as JSON.
  `CREATE TABLE IF NOT EXISTS gong_passes (
    pass TEXT PRIMARY KEY,
    json TEXT NOT NULL
  )`,
  // The requests each pass made on the UTC day in the counter spentDay, and whether it was denied
  // more.
  `CREATE TABLE IF NOT EXISTS gong_spent (
    pass TEXT PRIMARY KEY,
    requests INTEGER NOT NULL,
    pool TEXT NOT NULL,
    denied INTEGER NOT NULL
  )`,
  // The UTC days, YYYY-MM-DD, whose calls' scorecards are to be listed again, not before ask_at,
  // in ms. seq grows with each time a day is owed.
  `CREATE TABLE IF NOT EXISTS gong_owed_days (
    day TEXT PRIMARY KEY,
    seq INTEGER NOT NULL,
    ask_at INTEGER NOT NULL
  )`,
  // On how many days Gong refused part of a pass's month, and the last of them, counted from 1970.
  `CREATE TABLE IF NOT EXISTS gong_refusals (
    pass TEXT NOT NULL,
    month TEXT NOT NULL,
    days INTEGER NOT NULL,
    last_day INTEGER NOT NULL,
    PRIMARY KEY (pass, month)
  )`,
  // A user's tasks in a workspace: when they were last asked for, and when that last came to an
  // end, in ms. That is earlier when pear held some back, and 0 when it never did. error: how the
  // last request failed.
  `CREATE TABLE IF NOT EXISTS gong_task_lists (
    user TEXT NOT NULL,
    workspace TEXT NOT NULL,
    asked_at INTEGER NOT NULL,
    read_at INTEGER NOT NULL,
    error TEXT,
    PRIMARY KEY (user, workspace)
  )`,
  // Whether a user has Gong Engage, by Gong's last answer about them, which was at `at`, in ms;
  // null when none ever told. told_at: the last answer that did tell. refused_since: when Gong
  // first said they lack it, if it has said nothing else since.
  `CREATE TABLE IF NOT EXISTS gong_engage (
    user TEXT PRIMARY KEY,
    has INTEGER,
    at INTEGER NOT NULL,
    told_at INTEGER,
    refused_since INTEGER
  )`,
];

const CALL = `${NS}.call`;
const TRANSCRIPT = `${NS}.transcript`;
const SCORECARD = `${NS}.answeredScorecard`;

/** Characters of the people's JSON in one row: under 2 MB, as the JSON is made ASCII first. */
const PEOPLE_PART = 1_000_000;

const MINUTE = 60_000;
const DAY = 24 * 60 * MINUTE;

/** The counter with the day Gong first said that the company has no Gong Engage. */
const COMPANY_REFUSED = "companyRefusedOn";

/** The counter set once the first sync is over. */
const FIRST_SYNC_OVER = "firstSyncOver";

/** The other counters of what is true of one Gong company only. */
const BACKFILLED_TO = "backfilledTo";
const PAGE_TOO_LARGE = "pageTooLarge";
const SCORECARDS_TO_TODAY = "scorecardsToTodayAt";

/** The group's lease a tick runs under, and how long it lasts unless renewed. */
const TICK_LEASE = "tick";
const TICK_LEASE_MS = 10 * MINUTE;
/** An apply queued this long ago and not run is taken for lost. */
const REQUEUE_MS = 10 * MINUTE;
/**
 * How many spaces one tick gives their readers again: all of them take 200 of the day's 288 ticks
 * at most, but a small company's at least so many.
 */
const REFRESH_PART = 200;
const REFRESH_LEAST = 25;
/**
 * The time of day at which a space is given its readers again, in ms: SQL. Times the day's golden
 * section, in seconds, any run of rowids is spread evenly.
 */
const REFRESH_AT = "((rowid * 53399 % 86400) * 1000)";
/** Keys in one JSON parameter: under 2 MB. */
const KEYS_PART = 10_000;
/** So long after Gong refused scorecards up to a day to come, they are asked for so again. */
const TO_TODAY_MS = 30 * DAY;
/** A change of readers takes pear a few minutes; longer, something is wrong. */
const STALE_LONG_MS = 15 * MINUTE;

/**
 * Whether someone who should no longer read the space p may still: pear has older readers than the
 * store, or says it has no such space, which it also says of one it only refuses. A space counts
 * from when pear is first asked to give it readers, as an apply that failed, or is not known to
 * have ended, may have given some. Before that nobody reads it.
 */
const STALE = "(p.missing = 1 OR (p.changed > p.applied AND p.given = 1))";
/** stale_at when the space becomes stale, or already is. */
const STALE_SINCE = "CASE WHEN missing = 1 OR changed > applied THEN stale_at ELSE ? END";

/** Where a pass stands. Times in ms; marks are the numbers due() gives. */
export interface PassRow {
  /** When its last run began, also one still going. */
  startedAt?: number;
  /** A run not finished: where it stopped, and the pass's mark when it began. */
  run?: { mark: number; cursor: unknown; requests: number; made: number };
  /** Of its last run that ended, with how long that took. */
  finishedAt?: number;
  tookMs?: number;
  /** Where its next run begins. */
  next?: unknown;
  /** How many of its requests the next run makes again; `run` counts its own likewise. */
  requests?: number;
  /**
   * The runs that ended on a UTC day, counted from 1970: how many, all requests they made, and
   * those of the largest.
   */
  today?: { day: number; runs: number; made: number; most: number };
  /** When its last step began, for a pass that takes turns. */
  steppedAt?: number;
  /** What its last run that ended could not read, though it did end. */
  unread?: string;
  /** That run stopped with more to read, for want of requests that day. */
  noRequestsLeft?: boolean;
  /** Of its last step, if that failed: not to be run again before retryAt, unless marked since. */
  error?: string;
  retryAt?: number;
  failedMark?: number;
  /** Who refused the connection, or the group, if that was the failure. */
  refused?: "gong" | "pear";
  /** The spaces that last failed it by going missing, and when. */
  lost?: { keys: string[]; at: number };
  /** That is all that failed it: it is due again once pear has them. */
  untilMade?: boolean;
}

/** Who should read a space: Gong user ids, and coverage spaces whose readers do too. */
export interface ReadersRow {
  key: string;
  users: string[];
  through: string[];
}

/** Readers to give to pear, as of a generation for the SDK's guard. */
export interface Apply {
  gen: number;
  version: number;
  users: Did[];
  through: string[];
}

/** A space a record is in, or may be in. */
export interface Location {
  id: string;
  key: string;
  rkey: string;
  /** Null when what is there is not known: write it again. */
  hash: string | null;
  parent: string | null;
}

/** One record in one space. */
export interface Copy {
  collection: string;
  id: string;
  key: string;
}

/** A user's tasks in a workspace. */
export interface TaskList {
  user: string;
  workspace: string;
  askedAt: number;
  /** The same, but for one of which pear held some back. */
  readAt: number;
  error: string | null;
}

/** What Gong told of whether a user has Gong Engage; see gong_engage. */
export interface Engage {
  user: string;
  has: boolean | null;
  at: number;
  /** When an answer last told; earlier than `at` when the last one did not. */
  toldAt: number | null;
  refusedSince: number | null;
}

/** A call Gong was seen to have. */
export interface KnownCall {
  id: string;
  /** The space it may be in; none when it is in no space, or may be in two. */
  key?: string;
  /** Its transcript is in the space, or is too large to keep: do not ask for it. */
  transcript: boolean;
  /** How often Gong was asked for the transcript and did not have it, and when last, in ms. */
  tries: number;
  askedAt: number;
  /**
   * When its content was read, in ms. 0 when it never was, and when it is not known what record of
   * the call the space holds: read it again. Set though there is no key, the call is too large to keep.
   */
  contentAt: number;
}

/** A date-time in ms; one that is none would be stored as null. */
function msOf(iso: string): number {
  const ms = Date.parse(iso);
  if (Number.isNaN(ms)) throw new RangeError("not a date-time");
  return ms;
}

const utcDay = (ms: number) => new Date(ms).toISOString().slice(0, 10);
/** The UTC day the call c started on: SQL. */
const CALL_DAY = "date(c.started / 1000, 'unixepoch')";

/** The same ids give the same text, whatever their order. */
const idList = (ids: string[]) => JSON.stringify([...new Set(ids)].sort());

export class GongStore {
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

  // ---- People -------------------------------------------------------------

  people(): People | undefined {
    const parts = this.sql.exec<{ json: string }>("SELECT json FROM gong_people ORDER BY part");
    if (parts.length === 0) return undefined;
    return JSON.parse(parts.map((p) => p.json).join("")) as People;
  }

  /**
   * Also owes the readers of every space: they were worked out from the people before. If they are
   * another Gong company's, the passes begin anew.
   */
  setPeople(p: People): void {
    this.noteCompany(p);
    this.sql.exec(
      `INSERT INTO gong_counters (name, value) VALUES ('recompute', 1)
       ON CONFLICT (name) DO UPDATE SET value = 1`,
    );
    const json = JSON.stringify(p).replace(
      /[^\x00-\x7f]/g,
      (c) => `\\u${c.charCodeAt(0).toString(16).padStart(4, "0")}`,
    );
    this.sql.exec("DELETE FROM gong_people");
    for (let at = 0; at < json.length; at += PEOPLE_PART) {
      this.sql.exec(
        "INSERT INTO gong_people (part, json) VALUES (?, ?)",
        at,
        json.slice(at, at + PEOPLE_PART),
      );
    }
  }

  /**
   * It is another company if it has no workspace of the last one: Gong gives each its own ids. An
   * answer without users or workspaces is none, and tells nothing.
   */
  private noteCompany({ persons, workspaces }: People): void {
    if (persons.length === 0 || workspaces.length === 0) return;
    const last = this.sql.exec<{ id: string }>("SELECT id FROM gong_workspaces").map((r) => r.id);
    if (last.length > 0 && !last.some((id) => workspaces.includes(id))) this.forgetCompany();
    this.sql.exec("DELETE FROM gong_workspaces");
    this.sql.exec(
      "INSERT INTO gong_workspaces (id) SELECT DISTINCT value FROM json_each(?)",
      JSON.stringify(workspaces),
    );
  }

  /**
   * Forgets what was learned of the last company: its months would count as read for the new one,
   * and its first sync as done. A pass without a row is due, so all are; but the users pass, which
   * found out, keeps its own.
   *
   * What stays: gong_spaces, gong_locations and gong_calls say what is in pear, and by them its
   * readers and calls go. gong_spent, the pauses and the lease are about requests and ticks, and
   * gong_due is what was asked for. since is the admin's choice. The other counters only grow, as
   * numbers given before must never come again.
   */
  private forgetCompany(): void {
    this.sql.exec("DELETE FROM gong_passes WHERE pass <> ?", "people" satisfies PassName);
    for (const table of [
      "gong_seen",
      "gong_restarts",
      "gong_fixed",
      "gong_owed_days",
      "gong_refusals",
      "gong_task_lists",
      "gong_engage",
    ]) {
      this.sql.exec(`DELETE FROM ${table}`);
    }
    for (const counter of [
      BACKFILLED_TO,
      FIRST_SYNC_OVER,
      COMPANY_REFUSED,
      PAGE_TOO_LARGE,
      SCORECARDS_TO_TODAY,
    ]) {
      this.sql.exec("DELETE FROM gong_counters WHERE name = ?", counter);
    }
  }

  /** Whether the people changed and not every space has had its readers worked out since. */
  recomputeOwed(): boolean {
    return this.sql.exec("SELECT 1 FROM gong_counters WHERE name = 'recompute'").length > 0;
  }

  /** Every space's readers are those the people give it. */
  recomputed(): void {
    this.sql.exec("DELETE FROM gong_counters WHERE name = 'recompute'");
  }

  /**
   * Which of these spaces are to have nothing new put in them, as someone who should not may read
   * it; by default, of all. One read through such a space counts too: ask about that one as well.
   */
  staleSpaces(keys?: string[]): string[] {
    this.markRelinked();
    const among = keys ? "AND p.key IN (SELECT value FROM json_each(?))" : "";
    return this.sql
      .exec<{ key: string }>(
        `SELECT p.key FROM gong_spaces p WHERE ${STALE} ${among} ORDER BY p.key`,
        ...(keys ? [JSON.stringify(keys)] : []),
      )
      .map((r) => r.key);
  }

  // ---- Spaces and their readers -------------------------------------------

  /**
   * Records spaces that are in pear, and marks them to apply. One already here is marked again, and
   * is no longer missing; if it was, pear may have had it all along, with readers.
   */
  addSpaces(rows: (ReadersRow & { spec: Spec })[]): void {
    for (const { key, spec, users, through } of rows) {
      const [version, now] = [this.nextVersion(), this.now()];
      this.sql.exec(
        `INSERT INTO gong_spaces
           (key, kind, spec, users, through, version, changed, stale_at, empty)
         VALUES (?, ?, ?, ?, ?, ?, ?, ?,
           ? <> 'coverage' AND NOT EXISTS (SELECT 1 FROM gong_locations l WHERE l.key = ?))
         ON CONFLICT (key) DO UPDATE SET
           users = excluded.users, through = excluded.through, version = excluded.version,
           changed = CASE WHEN missing = 0 AND users = excluded.users AND through = excluded.through
             THEN changed ELSE excluded.version END,
           stale_at = ${STALE_SINCE}, given = max(given, missing), missing = 0, ask_at = 0`,
        key,
        spec.kind,
        JSON.stringify(spec),
        idList(users),
        idList(through),
        version,
        version,
        now,
        spec.kind,
        key,
        now,
      );
      this.state.stageReaders(key, users);
    }
  }

  /** Sets who should read each space; only those that differ are marked to apply. */
  setReaders(rows: ReadersRow[]): void {
    for (const { key, users, through } of rows) {
      const [had] = this.sql.exec<{ users: string; through: string }>(
        "SELECT users, through FROM gong_spaces WHERE key = ?",
        key,
      );
      const [u, t] = [idList(users), idList(through)];
      if (!had || (had.users === u && had.through === t)) continue;
      this.sql.exec("UPDATE gong_spaces SET users = ?, through = ? WHERE key = ?", u, t, key);
      this.touch([key]);
      this.state.stageReaders(key, users);
    }
  }

  /** Spaces of one kind in key order, after the key `after`. */
  spaces(kind: Spec["kind"], after = "", limit = 500): { key: string; spec: Spec }[] {
    return this.sql
      .exec<{ key: string; spec: string }>(
        "SELECT key, spec FROM gong_spaces WHERE kind = ? AND key > ? ORDER BY key LIMIT ?",
        kind,
        after,
        limit,
      )
      .map((r) => ({ key: r.key, spec: JSON.parse(r.spec) as Spec }));
  }

  /** What those of the spaces that are known are for. */
  specsOf(keys: string[]): { key: string; spec: Spec }[] {
    return this.sql
      .exec<{ key: string; spec: string }>(
        `SELECT key, spec FROM gong_spaces
         WHERE key IN (SELECT value FROM json_each(?)) ORDER BY key`,
        JSON.stringify(keys),
      )
      .map((r) => ({ key: r.key, spec: JSON.parse(r.spec) as Spec }));
  }

  /**
   * Which of these exist in pear for certain. One marked missing is left out, and so is an empty
   * one: a crash may have come between deleting it in pear and dropping it here.
   */
  knownSpaces(keys: string[]): string[] {
    return this.sql
      .exec<{ key: string }>(
        `SELECT key FROM gong_spaces
         WHERE empty = 0 AND missing = 0 AND key IN (SELECT value FROM json_each(?)) ORDER BY key`,
        JSON.stringify(keys),
      )
      .map((r) => r.key);
  }

  /** The members who should read the space, and the coverage spaces it reads through. */
  readers(key: string): { version: number; users: Did[]; through: string[] } | undefined {
    const [row] = this.sql.exec<{ version: number; through: string }>(
      "SELECT version, through FROM gong_spaces WHERE key = ?",
      key,
    );
    if (!row) return undefined;
    return {
      version: row.version,
      users: this.state.stagedReaders(key) ?? [],
      through: JSON.parse(row.through) as string[],
    };
  }

  /**
   * Before asking pear to give the space its readers: from now on it may have some. Undefined when
   * there is no such space any more, or pear has them; but one waiting to be deleted is given them
   * again if an apply is not known to have ended. gen is for the guard. One call for all of it: a
   * generation taken before the readers are read could bring older ones than a lower one.
   */
  beginApply(key: string): Apply | undefined {
    const [due] = this.sql.exec(
      `SELECT 1 FROM gong_spaces
       WHERE key = ? AND (version > applied OR missing = 1 OR (empty = 1 AND applying > 0))`,
      key,
    );
    if (!due) return undefined;
    const gen = this.state.nextGeneration(key);
    this.sql.exec("UPDATE gong_spaces SET given = 1, applying = ? WHERE key = ?", gen, key);
    return { gen, ...this.readers(key)! };
  }

  /** Pear has the readers of this version, so also the space. A change since stays to apply. */
  applied(key: string, { gen, version }: Pick<Apply, "gen" | "version">): void {
    this.applyEnded(key, gen);
    this.sql.exec("UPDATE gong_spaces SET missing = 0, ask_at = 0 WHERE key = ?", key);
    this.sql.exec(
      `UPDATE gong_spaces SET applied = ?, stale_at = ?, applied_at = ?
       WHERE key = ? AND applied < ?`,
      version,
      this.now(),
      this.now(),
      key,
      version,
    );
  }

  /** Marks spaces to apply again, say because a Gong user was linked to a member. */
  touch(keys: string[]): void {
    const version = this.nextVersion();
    for (let at = 0; at < keys.length; at += KEYS_PART) {
      this.sql.exec(
        `UPDATE gong_spaces SET stale_at = ${STALE_SINCE}, version = ?, changed = ?
         WHERE key IN (SELECT value FROM json_each(?))`,
        this.now(),
        version,
        version,
        JSON.stringify(keys.slice(at, at + KEYS_PART)),
      );
    }
  }

  /**
   * Marks some spaces to apply again though nothing changed, so that each is once a day, at a time
   * of its own. A request to pear that seemed to fail may have landed after a newer one, and left
   * readers from before with nothing owed. They are no reason to hold records back: `changed` stays.
   */
  refreshReaders(): void {
    if (this.pausedUntil("pear") !== undefined) return;
    const [now, version] = [this.now(), this.nextVersion()];
    this.sql.exec(
      `UPDATE gong_spaces SET version = ? WHERE key IN (
         SELECT key FROM gong_spaces
         WHERE version = applied AND missing = 0 AND empty = 0
           AND applied_at < ? - (? - ${REFRESH_AT}) % ${DAY}
         ORDER BY applied_at, key
         LIMIT (SELECT max(${REFRESH_LEAST}, count(*) / ${REFRESH_PART}) FROM gong_spaces)
       )`,
      version,
      now,
      now,
    );
  }

  private applyEnded(key: string, gen: number): void {
    this.sql.exec("UPDATE gong_spaces SET applying = 0 WHERE key = ? AND applying <= ?", key, gen);
  }

  /**
   * Marks the spaces of users whose link to a member changed, once for each change. The SDK's
   * restage comes only in a later call, and could be lost; until then the member may still read.
   */
  private markRelinked(): void {
    const { ids, seq } = this.state.owedRestage();
    if (ids.length === 0 || seq <= (this.counter("relinked") ?? 0)) return;
    this.touch(this.state.stagedSpaces(ids));
    this.setCounter("relinked", seq);
  }

  /** Spaces whose readers pear may not have, longest waiting first. */
  toApply(limit: number): string[] {
    return this.sql
      .exec<{ key: string }>(
        "SELECT key FROM gong_spaces WHERE version > applied ORDER BY version, key LIMIT ?",
        limit,
      )
      .map((r) => r.key);
  }

  /**
   * Those of toApply to queue: not queued since their readers last changed, or so long ago that the
   * message must be lost. Also those that can't be deleted before another apply.
   */
  toQueue(): { key: string; version: number }[] {
    this.markRelinked();
    const now = this.now();
    return this.sql.exec<{ key: string; version: number }>(
      `SELECT key, version FROM gong_spaces
       WHERE (version > applied AND queued < version)
         OR ((version > applied OR (empty = 1 AND applying > 0)) AND queued_at NOT BETWEEN ? AND ?)
       ORDER BY version, key`,
      now - REQUEUE_MS + 1,
      now,
    );
  }

  /** What toQueue gave was queued. */
  queued(rows: { key: string; version: number }[]): void {
    for (const { key, version } of rows) {
      this.sql.exec(
        "UPDATE gong_spaces SET queued = ?, queued_at = ? WHERE key = ?",
        version,
        this.now(),
        key,
      );
    }
  }

  /**
   * Spaces with no record in them; never a coverage space, which others read through, nor one
   * marked missing: pear would not say whether it deleted it. Nor one during an apply: see applying.
   */
  emptySpaces(limit: number): string[] {
    return this.sql
      .exec<{ key: string }>(
        `SELECT key FROM gong_spaces WHERE empty = 1 AND missing = 0 AND applying = 0
         ORDER BY key LIMIT ?`,
        limit,
      )
      .map((r) => r.key);
  }

  /** Forgets spaces deleted in pear. One that is not empty stays, or that an apply began for. */
  dropSpaces(keys: string[]): void {
    for (const key of keys) {
      const dropped = this.sql.exec(
        "DELETE FROM gong_spaces WHERE key = ? AND empty = 1 AND applying = 0 RETURNING key",
        key,
      );
      if (dropped.length > 0) this.state.dropStaged(key);
    }
  }

  /**
   * Pear said it has no such space. Someone may have deleted it, with its records, so those are to
   * be written again. Or the group's session was denied, and the space is there with its old
   * readers: so it stays here, and a change of readers stays owed, until it is asked for again.
   * gen: that was the answer to the apply of this generation.
   */
  markMissing(key: string, gen?: number): void {
    if (gen !== undefined) this.applyEnded(key, gen);
    this.sql.exec(
      `UPDATE gong_spaces SET stale_at = ${STALE_SINCE}, missing = 1 WHERE key = ?`,
      this.now(),
      key,
    );
    this.sql.exec("UPDATE gong_locations SET hash = NULL WHERE key = ?", key);
  }

  /** The spaces marked missing, of every kind. */
  missingSpaces(): { key: string; spec: Spec }[] {
    return this.sql
      .exec<{ key: string; spec: string }>(
        "SELECT key, spec FROM gong_spaces WHERE missing = 1 ORDER BY key",
      )
      .map((r) => ({ key: r.key, spec: JSON.parse(r.spec) as Spec }));
  }

  /** Of those, the ones to ask pear for now. */
  missingToAsk(limit: number): { key: string; spec: Spec }[] {
    return this.sql
      .exec<{ key: string; spec: string }>(
        "SELECT key, spec FROM gong_spaces WHERE missing = 1 AND ask_at <= ? ORDER BY key LIMIT ?",
        this.now(),
        limit,
      )
      .map((r) => ({ key: r.key, spec: JSON.parse(r.spec) as Spec }));
  }

  /** Pear refused to make the missing space: it is not asked again for so long. */
  putOffMissing(key: string, ms: number): void {
    this.sql.exec("UPDATE gong_spaces SET ask_at = ? WHERE key = ?", this.now() + ms, key);
  }

  // ---- Where records are --------------------------------------------------

  /** Every space each record may be in. */
  locations(collection: string, ids: string[]): Location[] {
    return this.sql.exec<Location>(
      `SELECT id, key, rkey, hash, parent FROM gong_locations
       WHERE collection = ? AND id IN (SELECT value FROM json_each(?)) ORDER BY id, key`,
      collection,
      JSON.stringify(ids),
    );
  }

  /**
   * Before writing: the record may be in the space from now on, its value there not known. False,
   * and nothing is to be written, if one of the spaces, or one it is read through, is stale.
   */
  willWrite(rows: (Copy & { rkey: string; parent?: string })[]): boolean {
    this.markRelinked();
    const keys = JSON.stringify([...new Set(rows.map((r) => r.key))]);
    const stale = this.sql.exec(
      `WITH own AS (SELECT value AS key FROM json_each(?))
       SELECT 1 FROM gong_spaces p WHERE ${STALE} AND p.key IN (
         SELECT key FROM own UNION
         SELECT t.value FROM own JOIN gong_spaces s ON s.key = own.key, json_each(s.through) t
       ) LIMIT 1`,
      keys,
    );
    if (stale.length > 0) return false;
    for (const { collection, id, rkey, key, parent } of rows) {
      this.sql.exec(
        `INSERT INTO gong_locations (collection, id, key, rkey, parent) VALUES (?, ?, ?, ?, ?)
         ON CONFLICT (collection, id, key) DO UPDATE SET
           rkey = excluded.rkey, parent = excluded.parent, hash = NULL`,
        collection,
        id,
        key,
        rkey,
        parent ?? null,
      );
    }
    this.sql.exec(
      "UPDATE gong_spaces SET empty = 0 WHERE key IN (SELECT value FROM json_each(?))",
      keys,
    );
    return true;
  }

  wrote(rows: (Copy & { hash: string })[]): void {
    for (const { collection, id, key, hash } of rows) {
      this.sql.exec(
        "UPDATE gong_locations SET hash = ? WHERE collection = ? AND id = ? AND key = ?",
        hash,
        collection,
        id,
        key,
      );
    }
  }

  /**
   * Before deleting: the record may be gone from the space from now on. Without this, a crash after
   * the deletion would leave its hash, and a record placed there again would not be written.
   */
  willDelete(rows: Copy[]): void {
    for (const { collection, id, key } of rows) {
      this.sql.exec(
        "UPDATE gong_locations SET hash = NULL WHERE collection = ? AND id = ? AND key = ?",
        collection,
        id,
        key,
      );
    }
  }

  deleted(rows: Copy[]): void {
    for (const { collection, id, key } of rows) {
      this.sql.exec(
        "DELETE FROM gong_locations WHERE collection = ? AND id = ? AND key = ?",
        collection,
        id,
        key,
      );
    }
    this.sql.exec(
      `UPDATE gong_spaces SET empty = 1
       WHERE key IN (SELECT value FROM json_each(?)) AND kind <> 'coverage'
         AND NOT EXISTS (SELECT 1 FROM gong_locations l WHERE l.key = gong_spaces.key)`,
      JSON.stringify([...new Set(rows.map((r) => r.key))]),
    );
  }

  /** The parents that records of a collection are placed with. */
  parentsOf(collection: string): string[] {
    return this.sql
      .exec<{ parent: string }>(
        `SELECT DISTINCT parent FROM gong_locations
         WHERE collection = ? AND parent IS NOT NULL ORDER BY parent`,
        collection,
      )
      .map((r) => r.parent);
  }

  /** The records of a collection placed with one of these parents. */
  childrenOf(collection: string, parents: string[]): string[] {
    return this.sql
      .exec<{ id: string }>(
        `SELECT DISTINCT id FROM gong_locations
         WHERE collection = ? AND parent IN (SELECT value FROM json_each(?)) ORDER BY id`,
        collection,
        JSON.stringify(parents),
      )
      .map((r) => r.id);
  }

  /** Records of a collection placed with none of these parents. */
  strays(collection: string, parents: string[], limit: number): string[] {
    return this.sql
      .exec<{ id: string }>(
        `SELECT DISTINCT id FROM gong_locations
         WHERE collection = ?
           AND (parent IS NULL OR parent NOT IN (SELECT value FROM json_each(?)))
         ORDER BY id LIMIT ?`,
        collection,
        JSON.stringify(parents),
        limit,
      )
      .map((r) => r.id);
  }

  /** Scorecards of the calls that started in the range, less those the pass saw. */
  unseenScorecards(pass: string, range: Range, limit: number): string[] {
    return this.sql
      .exec<{ id: string }>(
        `SELECT DISTINCT id FROM gong_locations l
         WHERE collection = ?
           AND parent IN (SELECT id FROM gong_calls WHERE started >= ? AND started < ?)
           AND NOT EXISTS (SELECT 1 FROM gong_seen s WHERE s.pass = ? AND s.id = l.id)
         ORDER BY id LIMIT ?`,
        SCORECARD,
        msOf(range.from),
        msOf(range.to),
        pass,
        limit,
      )
      .map((r) => r.id);
  }

  /** Whether Gong lately refused to list scorecards up to a day to come. */
  scorecardsToToday(): boolean {
    const refusedAt = this.counter(SCORECARDS_TO_TODAY);
    return refusedAt !== undefined && this.now() < refusedAt + TO_TODAY_MS;
  }

  setScorecardsToToday(): void {
    this.setCounter(SCORECARDS_TO_TODAY, this.now());
  }

  idsIn(key: string, collection: string): string[] {
    return this.sql
      .exec<{ id: string }>(
        "SELECT id FROM gong_locations WHERE key = ? AND collection = ? ORDER BY id",
        key,
        collection,
      )
      .map((r) => r.id);
  }

  // ---- Calls --------------------------------------------------------------

  /**
   * Before a call is placed: whatever is in a space must be found again once Gong lacks it. If it
   * starts on another day now, its scorecards may be lost, not listed where it was: they are owed.
   */
  noteCalls(rows: { id: string; started: string; workspace: string }[]): void {
    const days = rows.map(({ id, started }) => [id, utcDay(msOf(started))]);
    this.sql.exec(
      `INSERT INTO gong_owed_days (day, seq, ask_at)
       SELECT DISTINCT j.value ->> 1, ${this.count("marks")}, 0
       FROM json_each(?) j JOIN gong_calls c ON c.id = j.value ->> 0
       WHERE ${CALL_DAY} <> j.value ->> 1
       ON CONFLICT (day) DO UPDATE SET seq = excluded.seq, ask_at = excluded.ask_at`,
      JSON.stringify(days),
    );
    const windows = this.counter("windows") ?? 0;
    for (const { id, started, workspace } of rows) {
      this.sql.exec(
        `INSERT INTO gong_calls (id, started, workspace, known) VALUES (?, ?, ?, ?)
         ON CONFLICT (id) DO UPDATE SET
           started = excluded.started, workspace = excluded.workspace`,
        id,
        msOf(started),
        workspace,
        windows,
      );
    }
  }

  /** Those of the calls that are known, by id. */
  call(ids: string[]): KnownCall[] {
    return this.sql
      .exec<{
        id: string;
        key: string | null;
        transcript: number;
        tries: number;
        askedAt: number;
        contentAt: number;
      }>(
        `WITH at AS (
           SELECT id, collection, key, hash FROM gong_locations
           WHERE collection IN (?, ?) AND id IN (SELECT value FROM json_each(?))
         )
         SELECT c.id,
           (SELECT CASE WHEN count(*) = 1 THEN max(key) END FROM at
             WHERE id = c.id AND collection = ?) AS key,
           c.transcript AND NOT EXISTS (
             SELECT 1 FROM at WHERE id = c.id AND collection = ? AND hash IS NULL
           ) AS transcript,
           c.tries, c.asked_at AS askedAt,
           CASE WHEN EXISTS (
             SELECT 1 FROM at WHERE id = c.id AND collection = ? AND hash IS NULL
           ) THEN 0 ELSE c.content_at END AS contentAt
         FROM gong_calls c WHERE c.id IN (SELECT value FROM json_each(?)) ORDER BY c.id`,
        CALL,
        TRANSCRIPT,
        JSON.stringify(ids),
        CALL,
        TRANSCRIPT,
        CALL,
        JSON.stringify(ids),
      )
      .map(({ key, transcript, ...row }) => ({
        ...row,
        ...(key !== null && { key }),
        transcript: transcript === 1,
      }));
  }

  /** The transcripts were read, and placed or found too large. */
  gotTranscript(ids: string[]): void {
    this.sql.exec(
      `UPDATE gong_calls SET transcript = 1, tries = 0, asked_at = 0
       WHERE id IN (SELECT value FROM json_each(?))`,
      JSON.stringify(ids),
    );
  }

  /** Gong answered without these transcripts: one more try each. */
  noTranscript(ids: string[]): void {
    this.sql.exec(
      `UPDATE gong_calls SET transcript = 0, tries = tries + 1, asked_at = ?
       WHERE id IN (SELECT value FROM json_each(?))`,
      this.now(),
      JSON.stringify(ids),
    );
  }

  /** When the oldest of the calls started. */
  oldestCall(): string | undefined {
    const [row] = this.sql.exec<{ started: number | null }>(
      "SELECT min(started) AS started FROM gong_calls",
    );
    return typeof row?.started === "number" ? new Date(row.started).toISOString() : undefined;
  }

  /** The calls' content was read, and placed or found too large. */
  gotContent(ids: string[]): void {
    this.sql.exec(
      "UPDATE gong_calls SET content_at = ? WHERE id IN (SELECT value FROM json_each(?))",
      this.now(),
      JSON.stringify(ids),
    );
  }

  /** What Gong has of the calls was not written: the next pass that lists them reads it by id. */
  owesContent(ids: string[]): void {
    this.sql.exec(
      "UPDATE gong_calls SET content_at = 0 WHERE id IN (SELECT value FROM json_each(?))",
      JSON.stringify(ids),
    );
  }

  /**
   * Before the calls are taken out of a space: their content and transcripts are to be read again,
   * and their scorecards, if they have any, listed again.
   */
  leavingSpace(ids: string[]): void {
    this.oweDays(this.withScorecards(ids), 0);
    this.sql.exec(
      `UPDATE gong_calls SET transcript = 0, tries = 0, asked_at = 0, content_at = 0
       WHERE id IN (SELECT value FROM json_each(?))`,
      JSON.stringify(ids),
    );
  }

  private withScorecards(ids: string[]): string[] {
    return this.sql
      .exec<{ id: string }>(
        `SELECT DISTINCT parent AS id FROM gong_locations
         WHERE collection = ? AND parent IN (SELECT value FROM json_each(?))`,
        SCORECARD,
        JSON.stringify(ids),
      )
      .map((r) => r.id);
  }

  /** The scorecards of the days these calls started on are to be listed, not before `askAt`. */
  oweDays(calls: string[], askAt: number): void {
    if (calls.length === 0) return;
    this.sql.exec(
      `INSERT INTO gong_owed_days (day, seq, ask_at)
       SELECT DISTINCT ${CALL_DAY}, ${this.count("marks")}, ? FROM gong_calls c
       WHERE id IN (SELECT value FROM json_each(?))
       ON CONFLICT (day) DO UPDATE SET seq = excluded.seq, ask_at = excluded.ask_at`,
      askAt,
      JSON.stringify(calls),
    );
  }

  /** The days to list now, newest first; seq is for settleDays. */
  owedDays(): { day: string; seq: number }[] {
    return this.sql.exec<{ day: string; seq: number }>(
      "SELECT day, seq FROM gong_owed_days WHERE ask_at <= ? ORDER BY day DESC",
      this.now(),
    );
  }

  /** The days of the range were listed, and all was written. One owed since, after seq, stays. */
  settleDays({ from, to }: Range, seq: number): void {
    const range = "day >= ? AND day < ? AND seq <= ?";
    this.sql.exec(`DELETE FROM gong_owed_days WHERE ${range}`, from, to, seq);
  }

  /** The days of the range could not be listed. */
  putOffDays({ from, to }: Range, seq: number, askAt: number): void {
    this.sql.exec(
      "UPDATE gong_owed_days SET ask_at = ? WHERE day >= ? AND day < ? AND seq <= ?",
      askAt,
      from,
      to,
      seq,
    );
  }

  /** Once nothing of the calls is in any space. */
  forgetCalls(ids: string[]): void {
    this.sql.exec(
      "DELETE FROM gong_calls WHERE id IN (SELECT value FROM json_each(?))",
      JSON.stringify(ids),
    );
  }

  /** Begins listing a window; what the pass saw before does not count. For unseenCalls. */
  beginWindow(pass: string): number {
    this.sql.exec("DELETE FROM gong_seen WHERE pass = ?", pass);
    return this.count("windows");
  }

  /** The pass's listing has these, of calls or of records. */
  saw(pass: string, ids: string[]): void {
    this.sql.exec(
      `INSERT INTO gong_seen (pass, id) SELECT ?, value FROM json_each(?) WHERE true
       ON CONFLICT DO NOTHING`,
      pass,
      JSON.stringify(ids),
    );
  }

  /**
   * The calls that started in the range, were known before the window began, and were not seen in
   * it. Known only since, a call may have been added where the listing had already passed.
   */
  unseenCalls(pass: string, range: Range, begun: number): string[] {
    return this.sql
      .exec<{ id: string }>(
        `SELECT id FROM gong_calls c WHERE started >= ? AND started < ? AND known < ?
           AND NOT EXISTS (SELECT 1 FROM gong_seen s WHERE s.pass = ? AND s.id = c.id)
         ORDER BY started, id`,
        msOf(range.from),
        msOf(range.to),
        begun,
        pass,
      )
      .map((r) => r.id);
  }

  /**
   * Counts a restart of the pass's window, whose listing got through this many pages. Gives how many
   * there were since one got further than any before it.
   */
  restarted(pass: string, pages: number): number {
    return this.sql.exec<{ restarts: number }>(
      `INSERT INTO gong_restarts (pass, pages, restarts) VALUES (?, ?, 1)
       ON CONFLICT (pass) DO UPDATE SET
         restarts = CASE WHEN excluded.pages > pages THEN 1 ELSE restarts + 1 END,
         pages = max(excluded.pages, pages)
       RETURNING restarts`,
      pass,
      pages,
    )[0]!.restarts;
  }

  clearRestarts(pass: string): void {
    this.sql.exec("DELETE FROM gong_restarts WHERE pass = ?", pass);
  }

  /** A page of recent calls with their content was too large. */
  pageTooLarge(): void {
    this.setCounter(PAGE_TOO_LARGE, this.now());
  }

  /** When one last was, in ms. */
  pageTooLargeAt(): number | undefined {
    return this.counter(PAGE_TOO_LARGE);
  }

  /** How far back calls are wanted: a year before this was first asked, unless set. */
  since(): string {
    let since = this.counter("since");
    if (since === undefined) {
      const date = new Date(this.now());
      date.setUTCFullYear(date.getUTCFullYear() - 1);
      since = date.getTime();
      this.setCounter("since", since);
    }
    return new Date(since).toISOString();
  }

  /** Backfill goes on, should it have ended, to read what is now wanted: for a later date, not. */
  setSince(iso: string): void {
    this.setCounter("since", msOf(iso));
    const read = this.counter(BACKFILLED_TO);
    if (read === undefined || msOf(iso) < read) this.makeDue("backfill" satisfies PassName);
  }

  /** Every call since then was read once, up to when the first sync began. */
  backfilledTo(): string | undefined {
    const to = this.counter(BACKFILLED_TO);
    return to === undefined ? undefined : new Date(to).toISOString();
  }

  setBackfilledTo(iso: string): void {
    this.setCounter(BACKFILLED_TO, msOf(iso));
  }

  /** The pass wrote every record of the month, and it will not change. */
  fixMonth(pass: string, month: string): void {
    this.sql.exec(
      "INSERT INTO gong_fixed (pass, month) VALUES (?, ?) ON CONFLICT DO NOTHING",
      pass,
      month,
    );
  }

  /**
   * The months that are fixed, less those with a record, whose parent the month is, that may have
   * been lost since: its space went missing, say.
   */
  fixedMonths(pass: string, collections: string[]): string[] {
    return this.sql
      .exec<{ month: string }>(
        `SELECT month FROM gong_fixed f WHERE pass = ? AND NOT EXISTS (
           SELECT 1 FROM gong_locations l
           WHERE l.collection IN (SELECT value FROM json_each(?)) AND l.parent = f.month
             AND l.hash IS NULL
         ) ORDER BY month`,
        pass,
        JSON.stringify(collections),
      )
      .map((r) => r.month);
  }

  /** Gong refused part of the month on this day, counted from 1970. Gives on how many it did. */
  refusedMonth(pass: string, month: string, day: number): number {
    return this.sql.exec<{ days: number }>(
      `INSERT INTO gong_refusals (pass, month, days, last_day) VALUES (?, ?, 1, ?)
       ON CONFLICT (pass, month) DO UPDATE SET
         days = days + (last_day <> excluded.last_day), last_day = excluded.last_day
       RETURNING days`,
      pass,
      month,
      day,
    )[0]!.days;
  }

  // ---- Gong Engage --------------------------------------------------------

  /** Whose tasks were asked for, where, and when last. */
  taskLists(): TaskList[] {
    return this.sql.exec<TaskList>(
      `SELECT user, workspace, asked_at AS askedAt, read_at AS readAt, error FROM gong_task_lists`,
    );
  }

  /** held: some of them could not be written or taken out yet; the list keeps its place. */
  askedTasks(user: string, workspace: string, how: { held?: boolean; error?: string } = {}): void {
    const now = this.now();
    this.sql.exec(
      `INSERT INTO gong_task_lists (user, workspace, asked_at, read_at, error)
       VALUES (?, ?, ?, ?, ?)
       ON CONFLICT (user, workspace) DO UPDATE SET
         asked_at = excluded.asked_at, read_at = max(read_at, excluded.read_at),
         error = excluded.error`,
      user,
      workspace,
      now,
      how.held ? 0 : now,
      how.error ?? null,
    );
  }

  /**
   * When the list of tasks that waits the longest was last asked for, or its user refused; none
   * while no list is due.
   */
  private oldestTasksAt(): number | undefined {
    const now = this.now();
    const [oldest] = this.sql.exec<{ at: number | null }>(
      `SELECT min(at) AS at FROM (
         SELECT max(l.asked_at, CASE e.has WHEN 0 THEN e.at ELSE 0 END) AS at,
           CASE e.has WHEN 0 THEN ? ELSE ? END AS every
         FROM gong_task_lists l LEFT JOIN gong_engage e ON e.user = l.user
       ) WHERE at + every <= ?`,
      7 * DAY,
      DAY,
      now,
    );
    return oldest?.at ?? undefined;
  }

  /** They are as good as never read. */
  forgetTaskLists(lists: Pick<TaskList, "user" | "workspace">[]): void {
    for (const { user, workspace } of lists) {
      this.sql.exec(
        "DELETE FROM gong_task_lists WHERE user = ? AND workspace = ?",
        user,
        workspace,
      );
    }
  }

  /** What Gong's answers last told of who has Gong Engage. */
  engage(): Engage[] {
    return this.sql
      .exec<Omit<Engage, "has"> & { has: number | null }>(
        `SELECT user, has, at, told_at AS toldAt, refused_since AS refusedSince
         FROM gong_engage`,
      )
      .map((row) => ({ ...row, has: row.has === null ? null : row.has === 1 }));
  }

  /** has: null when Gong's answer did not tell: what it told before still holds. */
  setEngage(user: string, has: boolean | null): void {
    const now = this.now();
    this.sql.exec(
      `INSERT INTO gong_engage (user, has, at, told_at, refused_since) VALUES (?, ?, ?, ?, ?)
       ON CONFLICT (user) DO UPDATE SET
         has = coalesce(excluded.has, has), at = excluded.at,
         told_at = coalesce(excluded.told_at, told_at),
         refused_since = CASE excluded.has
           WHEN 1 THEN NULL
           ELSE coalesce(refused_since, excluded.refused_since)
         END`,
      user,
      has === null ? null : Number(has),
      now,
      has === null ? null : now,
      has === false ? now : null,
    );
    if (has) this.companyHasEngage();
  }

  /** The day, counted from 1970, Gong first said that the company lacks it, if it still does. */
  companyRefusedOn(): number | undefined {
    return this.counter(COMPANY_REFUSED);
  }

  /** Gong said on this day that the company lacks it. True if it did on an earlier day too. */
  companyRefused(day: number): boolean {
    const first = this.companyRefusedOn();
    if (first === undefined) this.setCounter(COMPANY_REFUSED, day);
    return first !== undefined && first < day;
  }

  /** Gong gave an answer that only a company with it gets. */
  companyHasEngage(): void {
    this.sql.exec("DELETE FROM gong_counters WHERE name = ?", COMPANY_REFUSED);
  }

  // ---- Passes -------------------------------------------------------------

  /** The pass is to run before its time. */
  makeDue(pass: string): void {
    this.sql.exec(
      `INSERT INTO gong_due (pass, seq) VALUES (?, ?)
       ON CONFLICT (pass) DO UPDATE SET seq = excluded.seq`,
      pass,
      this.count("marks"),
    );
  }

  /** The passes made due, each with its mark: greater than any given before it. */
  due(): Record<string, number> {
    const rows = this.sql.exec<{ pass: string; seq: number }>(
      "SELECT pass, seq FROM gong_due ORDER BY pass",
    );
    return Object.fromEntries(rows.map((r) => [r.pass, r.seq]));
  }

  /** Makes the passes due that failed because the connection was refused. */
  retryRefused(): void {
    for (const pass of this.passNames()) if (this.pass(pass).refused) this.makeDue(pass);
  }

  /** In the order the passes first ran. */
  private passNames(): PassName[] {
    return this.sql
      .exec<{ pass: PassName }>("SELECT pass FROM gong_passes ORDER BY rowid")
      .map((r) => r.pass);
  }

  /**
   * Takes the lease for a new tick, and gives the tick's number; none while another holds it. The
   * number tells a tick whose lease ran out that another came after it, even one that has ended.
   */
  beginTick(): number | undefined {
    const tick = (this.counter("tick") ?? 0) + 1;
    if (!this.state.acquireLease(TICK_LEASE, String(tick), TICK_LEASE_MS)) return undefined;
    this.setCounter("tick", tick);
    return tick;
  }

  /** Renews the tick's lease; false if another tick began since. */
  holdTick(tick: number): boolean {
    if (this.counter("tick") !== tick) return false;
    return this.state.acquireLease(TICK_LEASE, String(tick), TICK_LEASE_MS);
  }

  endTick(tick: number): void {
    this.state.releaseLease(TICK_LEASE, String(tick));
  }

  /** Where the pass stands; empty if it never ran. */
  pass(name: string): PassRow {
    const [row] = this.sql.exec<{ json: string }>(
      "SELECT json FROM gong_passes WHERE pass = ?",
      name,
    );
    return row ? (JSON.parse(row.json) as PassRow) : {};
  }

  /**
   * Saves where the pass stands, unless another tick began since this one: then false. settled: the
   * pass ran to its end after being made due with this mark; made due again since, it stays due.
   */
  savePass(tick: number, name: string, row: PassRow, settled?: number): boolean {
    if (this.counter("tick") !== tick) return false;
    this.sql.exec(
      `INSERT INTO gong_passes (pass, json) VALUES (?, ?)
       ON CONFLICT (pass) DO UPDATE SET json = excluded.json`,
      name,
      JSON.stringify(row),
    );
    const calls = this.endOf("backfill");
    const tasks = this.endOf("firstTasks");
    if (calls && tasks && tasks >= calls) this.setCounter(FIRST_SYNC_OVER, 1);
    if (settled !== undefined) {
      this.sql.exec("DELETE FROM gong_due WHERE pass = ? AND seq <= ?", name, settled);
    }
    return true;
  }

  /** When the pass last ended, unless it is under way again, or failed since. */
  private endOf(name: PassName): number | undefined {
    const { finishedAt, run, error } = this.pass(name);
    return run || error !== undefined ? undefined : finishedAt;
  }

  /**
   * Counts one request of the pass, or gives false if it, or its pool, made `share` of them this
   * UTC day. begun: the pass is not to be stopped by that.
   */
  spend(name: string, share: number, begun = false, pool = name): boolean {
    const day = this.spendingDay();
    if (day !== this.counter("spentDay")) {
      this.sql.exec("DELETE FROM gong_spent");
      this.setCounter("spentDay", day);
    }
    const [made] = this.sql.exec<{ requests: number | null }>(
      "SELECT sum(requests) AS requests FROM gong_spent WHERE pool = ?",
      pool,
    );
    const may = begun || (made?.requests ?? 0) < share;
    // Also one that made none, for status.
    this.sql.exec(
      `INSERT INTO gong_spent (pass, requests, pool, denied) VALUES (?, ?, ?, ?)
       ON CONFLICT (pass) DO UPDATE SET
         requests = requests + excluded.requests, denied = excluded.denied`,
      name,
      may ? 1 : 0,
      pool,
      may ? 0 : 1,
    );
    return may;
  }

  /** The requests each pass made this UTC day. */
  spent(): Record<string, number> {
    return Object.fromEntries(this.spending().map((r) => [r.pass, r.requests]));
  }

  private spending(): { pass: PassName; requests: number; denied: number }[] {
    if (this.spendingDay() !== this.counter("spentDay")) return [];
    return this.sql.exec("SELECT pass, requests, denied FROM gong_spent ORDER BY rowid");
  }

  /**
   * The UTC day requests count for. Just after midnight a clock may go back to the day before,
   * which must not start that day's count again.
   */
  private spendingDay(): number {
    const today = Math.floor(this.now() / DAY);
    const last = this.counter("spentDay");
    return last === today + 1 ? last : today;
  }

  /** Whoever limits requests is to be asked for nothing before then, in ms. */
  pauseUntil(ms: number, by: "gong" | "pear" = "gong"): void {
    this.setCounter(`${by}PausedUntil`, Math.ceil(ms));
  }

  /** When the pause ends, if there is one. */
  pausedUntil(by: "gong" | "pear"): number | undefined {
    const until = this.counter(`${by}PausedUntil`) ?? 0;
    return until > this.now() ? until : undefined;
  }

  /**
   * Whether backfill has not ended, or firstTasks has not ended since then without an error: until
   * it did, lists of users linked meanwhile may be left. Once over it stays so, also when backfill
   * runs again for an earlier date.
   */
  firstSyncOpen(): boolean {
    return this.counter(FIRST_SYNC_OVER) === undefined;
  }

  /** For the connectors page. */
  status(): GongStatus {
    const backfilledTo = this.backfilledTo();
    const oldestTasksAt = this.oldestTasksAt();
    const spending = this.spending();
    const without = new Set(spending.filter((r) => r.denied).map((r) => r.pass));
    const names = new Set([...this.passNames(), ...without]);
    const passes = [...names].map((name): GongStatus["passes"][number] => {
      const { finishedAt, tookMs, unread, error = unread, refused, noRequestsLeft } =
        this.pass(name);
      const stopped =
        noRequestsLeft && Math.floor((finishedAt ?? 0) / DAY) === Math.floor(this.now() / DAY);
      return {
        name,
        ...(finishedAt !== undefined && { finishedAt, tookMs }),
        ...(error !== undefined && { error }),
        ...(refused === "pear" && { refused: true }),
        ...((stopped || without.has(name)) && { noRequestsLeft: true }),
      };
    });
    const held = this.longStale();
    // The one that ends last.
    const [pause] = (["gong", "pear"] as const)
      .map((by) => ({ by, until: this.pausedUntil(by) ?? 0 }))
      .filter(({ until }) => until > 0)
      .sort((a, b) => b.until - a.until);
    return {
      since: this.since(),
      ...(backfilledTo && { backfilledTo }),
      firstSyncDone: !this.firstSyncOpen(),
      ...(!this.firstSyncOpen() && this.due().backfill && { olderCalls: true }),
      ...(oldestTasksAt !== undefined && { oldestTasksAt }),
      requestsToday: spending.reduce((sum, r) => sum + r.requests, 0),
      ...(held && { held }),
      ...(pause && { pause }),
      passes,
    };
  }

  /** The spaces that nothing new was put in for too long, if there are any. */
  private longStale(): GongStatus["held"] {
    const long = this.now() - STALE_LONG_MS;
    const stale = `SELECT p.key, p.stale_at FROM gong_spaces p WHERE ${STALE} AND p.stale_at <= ?`;
    const [first] = this.sql.exec<{ since: number | null }>(
      `SELECT min(stale_at) AS since FROM (${stale})`,
      long,
    );
    if (typeof first?.since !== "number") return undefined;
    const [row] = this.sql.exec<{ spaces: number }>(
      `WITH stale AS (${stale})
       SELECT count(*) AS spaces FROM gong_spaces s
       WHERE s.key IN (SELECT key FROM stale)
         OR EXISTS (SELECT 1 FROM json_each(s.through) t WHERE t.value IN (SELECT key FROM stale))`,
      long,
    );
    return { spaces: row!.spaces, since: first.since };
  }

  // ---- Counters -----------------------------------------------------------

  /**
   * Counts over all spaces, never per space: a space deleted and made again must not get a version
   * that an apply still running for the old one would report as applied.
   */
  private nextVersion(): number {
    return this.count("version");
  }

  private count(name: string): number {
    return this.sql.exec<{ value: number }>(
      `INSERT INTO gong_counters (name, value) VALUES (?, 1)
       ON CONFLICT (name) DO UPDATE SET value = value + 1 RETURNING value`,
      name,
    )[0]!.value;
  }

  private counter(name: string): number | undefined {
    return this.sql.exec<{ value: number }>(
      "SELECT value FROM gong_counters WHERE name = ?",
      name,
    )[0]?.value;
  }

  private setCounter(name: string, value: number): void {
    this.sql.exec(
      `INSERT INTO gong_counters (name, value) VALUES (?, ?)
       ON CONFLICT (name) DO UPDATE SET value = excluded.value`,
      name,
      value,
    );
  }
}

type StoreMethods = Omit<GongStore, "now">;

/** GongStore as seen across Durable Object RPC. */
export type AsyncGongStore = {
  [M in keyof StoreMethods]: (
    ...args: Parameters<StoreMethods[M]>
  ) => Promise<ReturnType<StoreMethods[M]>>;
};

/** Every method a caller may name; a record, so that leaving one out does not compile. */
const METHODS: Record<keyof AsyncGongStore, true> = {
  people: true,
  setPeople: true,
  recomputeOwed: true,
  recomputed: true,
  staleSpaces: true,
  addSpaces: true,
  setReaders: true,
  spaces: true,
  specsOf: true,
  knownSpaces: true,
  readers: true,
  beginApply: true,
  applied: true,
  touch: true,
  refreshReaders: true,
  toApply: true,
  toQueue: true,
  queued: true,
  emptySpaces: true,
  dropSpaces: true,
  markMissing: true,
  missingSpaces: true,
  missingToAsk: true,
  putOffMissing: true,
  locations: true,
  willWrite: true,
  wrote: true,
  willDelete: true,
  deleted: true,
  parentsOf: true,
  childrenOf: true,
  strays: true,
  unseenScorecards: true,
  scorecardsToToday: true,
  setScorecardsToToday: true,
  idsIn: true,
  noteCalls: true,
  call: true,
  gotTranscript: true,
  noTranscript: true,
  oldestCall: true,
  gotContent: true,
  owesContent: true,
  leavingSpace: true,
  oweDays: true,
  owedDays: true,
  settleDays: true,
  putOffDays: true,
  forgetCalls: true,
  beginWindow: true,
  saw: true,
  unseenCalls: true,
  restarted: true,
  clearRestarts: true,
  pageTooLarge: true,
  pageTooLargeAt: true,
  since: true,
  setSince: true,
  backfilledTo: true,
  setBackfilledTo: true,
  fixMonth: true,
  fixedMonths: true,
  refusedMonth: true,
  taskLists: true,
  askedTasks: true,
  firstSyncOpen: true,
  forgetTaskLists: true,
  engage: true,
  setEngage: true,
  companyRefusedOn: true,
  companyRefused: true,
  companyHasEngage: true,
  makeDue: true,
  due: true,
  beginTick: true,
  holdTick: true,
  endTick: true,
  pass: true,
  savePass: true,
  spend: true,
  pauseUntil: true,
  pausedUntil: true,
  retryRefused: true,
  spent: true,
  status: true,
};

/** Runs one method by name; a name that is not a store method is refused. */
export function callStore(store: GongStore, method: string, args: unknown[]): unknown {
  if (!Object.hasOwn(METHODS, method)) throw new TypeError(`GongStore has no method ${method}`);
  return (store[method as keyof AsyncGongStore] as (...a: unknown[]) => unknown).apply(store, args);
}

/** An AsyncGongStore that sends each call, by name, through `call`. */
export function storeVia(
  call: (method: string, args: unknown[]) => Promise<unknown>,
): AsyncGongStore {
  return Object.fromEntries(
    Object.keys(METHODS).map((m) => [m, (...args: unknown[]) => call(m, args)]),
  ) as unknown as AsyncGongStore;
}

/** Wraps a GongStore as an AsyncGongStore (tests, and in-process use). */
export function asyncGongStore(store: GongStore): AsyncGongStore {
  return storeVia(async (method, args) => callStore(store, method, args));
}
