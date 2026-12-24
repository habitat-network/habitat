// How far the connector is in reading Salesforce: which connection is to describe or list which
// object next, up to where it listed, which objects are ready to be placed, and since when the
// connections' answers are out of date. The store's other tables say what was found; these, what is
// to be asked. They share its database, and SalesforceStore calls the hooks at the end of this file
// in the same change, so a crash cannot leave the two apart.
//
// There is a row for every connection that counts and every chosen object. A round asks for all of
// them again; but a row can be opened at any time, for a new connection, or one whose view changed,
// and is then worked on whether or not there is a round. A listing goes by id, and its cursor is the
// last id it saw.
//
// The 24 hours that readers last are counted on a clock of our own: `completed` and `fresh` are times
// on it. It counts only while the connector runs and pear answers, and stands still in a pause, so
// that an outage of ours, or of the whole org, takes nothing from anyone. One connection that fails
// is no reason for that: its member could keep what they read by it. While we ask nothing as the org
// has used 90% of its calls, it stands still too, but only for a day, which it gets back as it runs:
// some orgs are always so, or nearly, and what someone lost there would stay readable for good. This
// way that ends after 72 hours of ticks at most. Everything else is on the real clock.

import type { Did, Sql } from "@habitat-network/connector-sdk";

import { bits } from "./bits.ts";
import type { Question } from "./edits.ts";
import { hasMore, SHOWS_TOO_LITTLE, type Describe, type View } from "./objects.ts";
import type { Listed } from "./source.ts";
import type { SalesforceStore } from "./store.ts";

/** urgent, of a row: first in line. AT_ONCE also holds the object's placing back, till it is done. */
const FIRST = 1;
const AT_ONCE = 2;

const SCHEMA = [
  // Our clock: it says `time`, and did at `seen`. stood: how much is used of the time that it may
  // stand still while the org has used most of its calls.
  `CREATE TABLE IF NOT EXISTS sf_clock (
    id INTEGER PRIMARY KEY,
    time INTEGER NOT NULL,
    seen INTEGER NOT NULL,
    stood INTEGER NOT NULL DEFAULT 0
  )`,
  `CREATE TABLE IF NOT EXISTS sf_pauses (reason TEXT PRIMARY KEY)`,
  // The last round. number: goes up with each. loads: 1 when records were loaded beside it, for some
  // of its time. took: how long the last one took that finished, unless records were.
  `CREATE TABLE IF NOT EXISTS sf_round (
    id INTEGER PRIMARY KEY,
    number INTEGER NOT NULL,
    started INTEGER NOT NULL,
    finished INTEGER,
    loads INTEGER NOT NULL DEFAULT 0,
    took INTEGER
  )`,
  // Objects of which many records are to be loaded: it was chosen, or a view of it has fields that no
  // copy has, or a round found many records to place. Rounds beside that are slow (meter.ts), which
  // says nothing of the choice of objects. listed: 1 once everyone listed it, so that when all is
  // placed, all is loaded.
  `CREATE TABLE IF NOT EXISTS sf_loads (
    object TEXT PRIMARY KEY,
    listed INTEGER NOT NULL DEFAULT 0
  ) WITHOUT ROWID`,
  // account: the one it signed in as, by pear. known: whether Salesforce was asked since whose it is;
  // until then nothing else is asked through it. until: when it may be asked again, after it ended or
  // its session was refused, or it was told to wait; tries: how often it ended since it last worked.
  // limited: 1 from when Salesforce told it to wait until it answers it something else; told: when it
  // last did, or refused its session, by the count of questions (edits.ts). turn: when it was last
  // its turn, on a counter.
  `CREATE TABLE IF NOT EXISTS sf_links (
    slot INTEGER PRIMARY KEY,
    account TEXT,
    known INTEGER NOT NULL DEFAULT 0,
    until INTEGER,
    tries INTEGER NOT NULL DEFAULT 0,
    limited INTEGER NOT NULL DEFAULT 0,
    told INTEGER NOT NULL DEFAULT 0,
    turn INTEGER NOT NULL DEFAULT 0
  )`,
  // ask: 1 when it is to be described. state: 'list', 'done' or 'failed', which is of this round.
  // after: the last id listed, at `moved`. completed: when it was last listed to its end; for one
  // that never was, when the object was first seen. failed: 1 when the last page asked for did not
  // come. changed: when its view last did.
  // soon: 1 when it is to be described as a fetch failed; idle: 1 when the last one such had nothing
  // new; again: when the next one such may be, if one is wanted.
  // gained: the view it has now, as JSON, while it still reads the one it had, which has fewer
  // fields; alone: 1 when that is not to be waited for again.
  // counted: the records that the listing had so far; reach: those of the last complete one.
  `CREATE TABLE IF NOT EXISTS sf_listings (
    object TEXT NOT NULL,
    slot INTEGER NOT NULL,
    ask INTEGER NOT NULL DEFAULT 1,
    state TEXT NOT NULL DEFAULT 'list',
    after TEXT,
    moved INTEGER,
    restarted INTEGER NOT NULL DEFAULT 0,
    failed INTEGER NOT NULL DEFAULT 0,
    urgent INTEGER NOT NULL DEFAULT 0,
    changed INTEGER,
    completed INTEGER,
    described INTEGER,
    soon INTEGER NOT NULL DEFAULT 0,
    idle INTEGER NOT NULL DEFAULT 0,
    again INTEGER,
    gained TEXT,
    alone INTEGER NOT NULL DEFAULT 0,
    counted INTEGER NOT NULL DEFAULT 0,
    reach INTEGER,
    error TEXT,
    PRIMARY KEY (object, slot)
  ) WITHOUT ROWID`,
  `CREATE INDEX IF NOT EXISTS sf_listings_open ON sf_listings (slot)
     WHERE ask = 1 OR state = 'list' OR again IS NOT NULL`,
  // fresh: since when a complete listing waits for the object's end. lost: 1 when a page took records
  // from someone, and they are not placed yet. edited: 1 when everyone was asked about records that
  // were edited, and those are not placed yet. tried, lost_tried: when that was last begun.
  `CREATE TABLE IF NOT EXISTS sf_placings (
    object TEXT PRIMARY KEY,
    fresh INTEGER,
    tried INTEGER,
    lost INTEGER NOT NULL DEFAULT 0,
    lost_tried INTEGER,
    edited INTEGER NOT NULL DEFAULT 0,
    error TEXT
  )`,
  `CREATE TABLE IF NOT EXISTS sf_orgs (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    sandbox INTEGER NOT NULL
  )`,
  // The emails of the org's users, of whom sf_records has only ids: as read of the version `stamp`,
  // in the round `round`.
  `CREATE TABLE IF NOT EXISTS sf_people (
    id TEXT PRIMARY KEY,
    stamp TEXT NOT NULL,
    email TEXT,
    active INTEGER NOT NULL,
    round INTEGER NOT NULL
  )`,
];

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;

/**
 * More records to place at the end of an object's listings than this part of what it has, and than
 * one call fetches, are a load. Fewer are what changes from one round to the next.
 */
const LOAD_PART = 0.1;
const LOAD_LEAST = 500;

/** Objects in one call: Salesforce's limit for queries. */
const PER_CALL = 5;
/** How long a connection's readers of an object last after it was listed to its end. */
const READERS_LAST_MS = 24 * HOUR;
/** From this age on a listing is to be made anew before anything else. */
const LATE_MS = 18 * HOUR;
/** How long our clock may stand still, until it ran again, while the org has used 90%. */
const STANDS_MS = 24 * HOUR;
/** A listing that needs this part of all calls that its connection's listings need is not to wait. */
const LONG = 0.9;
/** A listing nobody went on with for so long says too little of now: it begins anew. */
const CURSOR_LASTS_MS = 6 * HOUR;
/** A listing holds what others gained back for so long at most. */
const GAINS_WAIT_MS = 12 * HOUR;
/**
 * The placing of an object waits for the listing of a changed view for as long at most, and for less
 * while its connection cannot be asked: the others' access is not to hang on it.
 */
const HOLD_MS = 12 * HOUR;
const HOLD_ASIDE_MS = HOUR;
/**
 * What our clock counts at most of the time between two answers of pear: a longer one is an outage,
 * of it or of the connector. Not nothing, or ticks an hour and a minute apart would stop it.
 */
const GAP_MS = HOUR;
/** What a connection that is told to wait waits at least, and at most, whatever it is told. */
const WAIT_LEAST_MS = MINUTE;
const WAIT_MOST_MS = HOUR;
/** Before an object whose placing did not finish is tried again. Readers may be applied by then. */
const PLACE_AGAIN_MS = MINUTE;
/** A connection that ended is asked again at once, then after this, and twice as long each time. */
const ENDED_WAIT_MS = 15 * MINUTE;
const ENDED_MOST_MS = HOUR;
/** Between describes that a fetch asked for, once one had nothing new. */
const DESCRIBE_AGAIN_MS = 15 * MINUTE;
/**
 * A session refused again after this long is taken for ended. Longer than a tick places, so it is
 * in a later one: pear may hand on a refusal while it waits to renew the token.
 */
export const REFUSED_MS = 5 * MINUTE;

/**
 * Why readers do not grow old for now: pear lets us use no connection, or does not answer, or every
 * connection is told to wait, or we wait ourselves, as the org has used most of its calls.
 */
export type Pause = "notAuthorized" | "pear" | "limit" | "busy";

export type Turn =
  | { slot: number; ask: string[] }
  | { slot: number; list: { object: string; after?: string }[] };

/** What only the store and its other parts call, or tests: not reached by RPC. */
export type ProgressHooks =
  | "beginRound"
  | "ended"
  | "viewLost"
  | "viewChanged"
  | "forgetConnection"
  | "forgetObjects"
  | "restart"
  | "fill"
  | "toLoad"
  | "loaded"
  | "ready"
  | "reach"
  | "worked"
  | "lose"
  | "toPlace"
  | "toldAt"
  | "gainedBy"
  | "byTurn"
  | "tookTurn";

interface Row {
  object: string;
  slot: number;
  ask: number;
  state: "list" | "done" | "failed";
  after: string | null;
  moved: number | null;
  restarted: number;
  failed: number;
  urgent: number;
  described: number | null;
  soon: number;
  idle: number;
  again: number | null;
  gained: string | null;
  alone: number;
  completed: number | null;
  counted: number;
  reach: number | null;
  error: string | null;
}

type Placing = {
  object: string;
  fresh: number | null;
  tried: number | null;
  edited: number;
  error: string | null;
};

const ROW = `object, slot, ask, state, after, moved, restarted, failed, urgent, described, soon,
  idle, again, gained, alone, completed, counted, reach, error`;

/** Whether someone reads by a listing from before `from`. */
const isLate = (r: Row, from: number) =>
  r.reach !== null && r.completed !== null && r.completed <= from;

/** Those of a connection's listings that need nearly as many calls still as all of them do. */
function longOf(rows: Row[], counts: Record<string, number>): Set<Row> {
  const left = new Map(
    rows.map((r) => {
      const all = r.reach ?? counts[r.object] ?? 0;
      return [r, Math.max(all - (r.after === null ? 0 : r.counted), 0)];
    }),
  );
  const sum = [...left.values()].reduce((a, b) => a + b, 0);
  const calls = Math.max(sum / PER_CALL, ...left.values());
  return new Set(rows.filter((r) => left.get(r)! > 0 && left.get(r)! >= LONG * calls));
}

export class SalesforceProgress {
  private readonly sql: Sql;
  private readonly store: SalesforceStore;

  constructor(sql: Sql, store: SalesforceStore) {
    this.sql = sql;
    this.store = store;
    for (const stmt of SCHEMA) this.sql.exec(stmt);
  }

  // ---- Time -----------------------------------------------------------------

  /** Readers do not grow old until every reason to pause is over. */
  pause(reason: Pause): void {
    this.count();
    this.sql.exec("INSERT OR IGNORE INTO sf_pauses (reason) VALUES (?)", reason);
  }

  resume(reason: Pause): void {
    if (!this.paused().includes(reason)) return;
    this.count();
    this.sql.exec("DELETE FROM sf_pauses WHERE reason = ?", reason);
  }

  paused(): Pause[] {
    return this.sql
      .exec<{ reason: Pause }>("SELECT reason FROM sf_pauses ORDER BY reason")
      .map((r) => r.reason);
  }

  /** Our clock. It goes on only in count(). */
  private active(): number {
    return this.sql.exec<{ time: number }>("SELECT time FROM sf_clock")[0]?.time ?? 0;
  }

  /**
   * Counts the time since the last call, but not in a pause, and little of an outage. By the time
   * alone: whether something was listed says nothing, as a minute in which the org is not busy is
   * enough for that, and with one a day our clock would hardly go on.
   */
  private count(): void {
    const now = this.store.now();
    const [c] = this.sql.exec<{ seen: number; stood: number }>(
      "SELECT seen, stood FROM sf_clock",
    );
    const paused = this.paused();
    const passed = Math.min(Math.max(now - (c?.seen ?? now), 0), GAP_MS);
    let { ms, stood } = { ms: 0, stood: c?.stood ?? 0 };
    if (paused.length === 0) {
      ms = passed;
      stood = Math.max(stood - passed, 0);
    } else if (paused.every((reason) => reason === "busy")) {
      const stands = Math.min(passed, STANDS_MS - stood);
      ms = passed - stands;
      stood += stands;
    }
    this.sql.exec(
      `INSERT INTO sf_clock (id, time, seen) VALUES (1, 0, ?)
       ON CONFLICT (id) DO UPDATE SET time = time + ?, seen = excluded.seen,
         stood = ?`,
      now,
      ms,
      stood,
    );
  }

  /**
   * Who has listed an object to its end too long ago reads none of it from now on, until they do.
   * Whether there was anyone.
   */
  expire(): boolean {
    const old = this.sql.exec<{ object: string; slot: number }>(
      `SELECT l.object, l.slot FROM sf_listings l
         JOIN sf_slot_views v ON v.object = l.object AND v.slot = l.slot
       WHERE v.hash IS NOT NULL AND l.completed <= ?`,
      this.active() - READERS_LAST_MS,
    );
    for (const { object, slot } of old) this.store.setView(slot, object, null);
    return old.length > 0;
  }

  // ---- Connections ----------------------------------------------------------

  /**
   * The connections there are now, oldest first. Returns those to be asked whose they are: new ones,
   * those that ended, once their wait is over, and those that signed in as another account, which
   * read nothing from now on. That pear said which there are is what our clock goes by.
   */
  syncLinks(live: { id: string; member: Did; account?: string }[]): { slot: number; id: string }[] {
    this.count();
    const rows = this.store.syncConnections(live.map(({ id, member }) => ({ id, member })));
    const accounts = new Map(live.map((c) => [`${c.id} ${c.member}`, c.account ?? null]));
    for (const { slot, id, member } of rows) {
      const account = accounts.get(`${id} ${member}`) ?? null;
      const [had] = this.sql.exec<{ account: string | null }>(
        "SELECT account FROM sf_links WHERE slot = ?",
        slot,
      );
      if (had && had.account !== account) {
        this.store.loseConnection(slot);
        // To be asked at once. It ended, and tries says so: its member's other one, if any, counts
        // rather than this, of which we do not know whose it is.
        this.sql.exec(
          "UPDATE sf_links SET account = ?, until = NULL, turn = 0 WHERE slot = ?",
          account,
          slot,
        );
      }
      this.sql.exec("INSERT OR IGNORE INTO sf_links (slot, account) VALUES (?, ?)", slot, account);
    }
    // One may count now that did not, as its member's older one is gone.
    this.fill();
    this.checkLimit();
    const due = this.sql.exec<{ slot: number }>(
      "SELECT slot FROM sf_links WHERE known = 0 AND (until IS NULL OR until <= ?) ORDER BY slot",
      this.store.now(),
    );
    const ids = new Map(rows.map((c) => [c.slot, c.id]));
    return due.flatMap(({ slot }) => (ids.has(slot) ? [{ slot, id: ids.get(slot)! }] : []));
  }

  /** Salesforce said whose the connection is. Returns its slot: another, if it was someone else's. */
  learned(
    slot: number,
    about: { org: string; user: string; email?: string; name?: string },
  ): number {
    const had = this.store.connections().find((c) => c.slot === slot);
    if (!had) return slot;
    const [link] = this.sql.exec<{ account: string | null; tries: number }>(
      "SELECT account, tries FROM sf_links WHERE slot = ?",
      slot,
    );
    this.store.learn(slot, about);
    this.store.schedule.learnedOrg(about.org);
    const now = this.store.connections().find((c) => c.id === had.id && c.member === had.member)!;
    // tries stay: that userinfo answers does not say that the API does.
    this.sql.exec(
      "INSERT OR REPLACE INTO sf_links (slot, account, known, tries) VALUES (?, ?, 1, ?)",
      now.slot,
      link?.account ?? null,
      link?.tries ?? 0,
    );
    this.store.setError(now.slot, null);
    this.fill();
    this.checkLimit();
    return now.slot;
  }

  /** Nothing is asked through the connection for a while: its session was refused, which may pass. */
  putAside(slot: number): void {
    this.sql.exec(
      "UPDATE sf_links SET until = ?, told = ? WHERE slot = ?",
      this.store.now() + REFUSED_MS,
      this.store.nextNumber("question"),
      slot,
    );
  }

  /**
   * Salesforce told it to wait, as the limit is reached or it is busy: it is asked nothing meanwhile,
   * and its readers grow old. Only once every connection that could be asked was told so is it the
   * org's trouble, and a pause.
   */
  limited(slot: number, seconds: number): void {
    // A retry time can say anything, also nothing (NaN).
    const wait = Math.min(Math.max(seconds * 1000 || 0, WAIT_LEAST_MS), WAIT_MOST_MS);
    this.sql.exec(
      "UPDATE sf_links SET limited = 1, until = ?, told = ? WHERE slot = ?",
      this.store.now() + wait,
      this.store.nextNumber("question"),
      slot,
    );
    this.checkLimit();
  }

  /** Salesforce answered it something else, be it an error. */
  unlimited(slot: number): void {
    const was = this.sql.exec("SELECT 1 FROM sf_links WHERE slot = ? AND limited = 1", slot);
    if (was.length === 0) return;
    this.sql.exec("UPDATE sf_links SET limited = 0, until = NULL WHERE slot = ?", slot);
    this.store.setError(slot, null);
    this.checkLimit();
  }

  /** The connections that are not to be asked anything now. */
  aside(): number[] {
    return this.sql
      .exec<{ slot: number }>(
        "SELECT slot FROM sf_links WHERE until > ? ORDER BY slot",
        this.store.now(),
      )
      .map((l) => l.slot);
  }

  /** The connections told to wait, and those that listed something, or were found to see nothing. */
  states(): { slot: number; waits: boolean; listed: boolean }[] {
    return this.sql
      .exec<{ slot: number; limited: number; listed: number }>(
        `SELECT slot, limited, EXISTS (SELECT 1 FROM sf_listings l
           WHERE l.slot = sf_links.slot AND (l.reach IS NOT NULL OR l.state = 'done')) AS listed
         FROM sf_links ORDER BY slot`,
      )
      .map((l) => ({ slot: l.slot, waits: l.limited === 1, listed: l.listed === 1 }));
  }

  /** Of the connections that may be asked now, those that listed the most records, most first. */
  widest(most: number): number[] {
    const rows = this.sql.exec<{ slot: number; n: number }>(
      "SELECT slot, SUM(IFNULL(reach, counted)) AS n FROM sf_listings GROUP BY slot",
    );
    const listed = new Map(rows.map((r) => [r.slot, r.n]));
    return [...this.ready()]
      .sort((a, b) => (listed.get(b) ?? 0) - (listed.get(a) ?? 0) || a - b)
      .slice(0, most);
  }

  /**
   * The most records of each object that any connection listed. Without those that one has yet to
   * list to its end for the first time: it may see far more than the others.
   */
  sizes(): Record<string, number> {
    const rows = this.sql.exec<{ object: string; n: number }>(
      `SELECT object, MAX(reach) AS n FROM sf_listings GROUP BY object
       HAVING n IS NOT NULL AND SUM(reach IS NULL AND (ask = 1 OR state = 'list')) = 0`,
    );
    return Object.fromEntries(rows.map((r) => [r.object, r.n]));
  }

  /** Whether the whole org waits, so that there is nobody to ask now. */
  resting(): boolean {
    return this.paused().includes("limit") && this.ready().size === 0;
  }

  /** The org's name, for the page. */
  setOrgName(id: string, about: { name: string; sandbox: boolean }): void {
    this.sql.exec(
      "INSERT OR REPLACE INTO sf_orgs (id, name, sandbox) VALUES (?, ?, ?)",
      id,
      about.name,
      about.sandbox ? 1 : 0,
    );
  }

  orgNames(): { id: string; name: string; sandbox: boolean }[] {
    return this.sql
      .exec<{ id: string; name: string; sandbox: number }>("SELECT * FROM sf_orgs ORDER BY id")
      .map((o) => ({ ...o, sandbox: o.sandbox === 1 }));
  }

  // ---- Rounds ---------------------------------------------------------------

  /**
   * Everything is described and listed again. A listing that is under way goes on, as its connection
   * may be one that is told to wait again and again: it would never come to the end. What failed is
   * still said to fail until it works: a round takes hours.
   */
  beginRound(): void {
    this.sql.exec(
      `INSERT INTO sf_round (id, number, started) VALUES (1, 1, ?)
       ON CONFLICT (id) DO UPDATE SET
         number = number + 1, started = excluded.started, finished = NULL`,
      this.store.now(),
    );
    this.sql.exec("UPDATE sf_round SET loads = ?", this.isLoading() ? 1 : 0);
    this.sql.exec(
      `UPDATE sf_listings SET ask = 1, state = 'list', restarted = 0, failed = 0, again = NULL`,
    );
    this.fill();
  }

  /** The last round. loads: records were loaded beside it, for some of its time. */
  round(): { startedAt: number; finishedAt?: number; loads: boolean } | undefined {
    const [r] = this.sql.exec<{ started: number; finished: number | null; loads: number }>(
      "SELECT started, finished, loads FROM sf_round",
    );
    if (!r) return undefined;
    const { started: startedAt, finished, loads } = r;
    return {
      startedAt,
      ...(finished === null ? {} : { finishedAt: finished }),
      loads: loads === 1,
    };
  }

  /**
   * Whether the round is over, just now: nothing is left to ask, and what was gained in each object
   * was handed on to be placed. A placing that is owed still does not count, as one that fails each
   * time would keep the next round, and so what people lose, from ever being found.
   */
  endRound(): boolean {
    const round = this.round();
    if (!round || round.finishedAt !== undefined || this.open().length > 0) return false;
    if (this.placings().some((p) => p.fresh !== null)) return false;
    const now = this.store.now();
    this.sql.exec(
      "UPDATE sf_round SET finished = ?, took = CASE loads WHEN 0 THEN ? - started END",
      now,
      now,
    );
    // Those that everyone was asked for, and nobody could list. Not where someone is to be asked yet,
    // as they were told to wait, say.
    this.sql.exec(
      `DELETE FROM sf_loads WHERE listed = 0 AND NOT EXISTS (SELECT 1 FROM sf_listings l
         WHERE l.object = sf_loads.object AND (l.ask = 1 OR l.state = 'list'))`,
    );
    return true;
  }

  /**
   * How long the last round took that came to its end, in ms. Undefined when records were loaded
   * beside it: then that says nothing of how long the next one takes.
   */
  roundTook(): number | undefined {
    const [r] = this.sql.exec<{ took: number | null }>("SELECT took FROM sf_round");
    return r?.took ?? undefined;
  }

  /** Whether many records are still to be loaded, of some object. */
  isLoading(): boolean {
    return this.sql.exec("SELECT 1 FROM sf_loads LIMIT 1").length > 0;
  }

  /**
   * What the round's calls are needed for. lists: something is to be listed now. late: a listing by
   * which someone reads is about to grow too old, and can be made anew. fetches: records are to be
   * placed.
   */
  needs(): { lists: boolean; late: boolean; fetches: boolean } {
    const open = this.open();
    const from = this.active() - LATE_MS;
    const placing = "SELECT 1 FROM sf_placings WHERE lost = 1 OR edited = 1 OR error IS NOT NULL";
    return {
      lists: open.length > 0,
      late: open.some((r) => isLate(r, from)),
      fetches: this.store.owedPlacings().length > 0 || this.sql.exec(placing).length > 0,
    };
  }

  /**
   * One call's worth for each of up to `most` connections, those first that have something urgent,
   * then those with a listing that is about to grow too old, then those whose last turn is the
   * longest ago.
   */
  nextTurns(most: number): Turn[] {
    this.settleGained();
    const chosen = this.store.objects();
    const bySlot = new Map<number, Row[]>();
    for (const row of this.open()) {
      bySlot.set(row.slot, [...(bySlot.get(row.slot) ?? []), row]);
    }
    const inTurn = this.byTurn([...bySlot.keys()]);
    const old = this.active() - LATE_MS;
    const rank = (rows: Row[]) =>
      rows.some((r) => r.urgent > 0) ? 0 : rows.some((r) => isLate(r, old)) ? 1 : 2;
    const counts = this.store.schedule.counts();
    const slots = [...bySlot]
      .sort(
        ([a, some], [b, others]) =>
          rank(some) - rank(others) || inTurn.indexOf(a) - inTurn.indexOf(b),
      )
      .slice(0, most);
    return slots.flatMap(([slot, rows]): Turn[] => {
      this.tookTurn(slot);
      // By object in one order for all, so that one after the other is done with by everyone. But
      // first what was listed too long ago; and one that takes as many calls as all the rest: a call
      // has one page of it, so were it begun later, it would be listed alone in the end.
      const long = longOf(rows, counts);
      const age = (r: Row) => (isLate(r, old) ? r.completed! : Infinity);
      rows.sort(
        (a, b) =>
          b.urgent - a.urgent ||
          b.ask - a.ask ||
          (age(a) === age(b) ? 0 : age(a) - age(b)) ||
          Number(long.has(b)) - Number(long.has(a)) ||
          Number(b.after !== null) - Number(a.after !== null) ||
          chosen.indexOf(a.object) - chosen.indexOf(b.object),
      );
      const some = rows.filter((r) => r.ask === rows[0]!.ask).slice(0, PER_CALL);
      if (rows[0]!.ask) return [{ slot, ask: some.map((r) => r.object) }];
      const list = some.flatMap((r) => this.placeIn(r) ?? []);
      return list.length > 0 ? [{ slot, list }] : [];
    });
  }

  /** Where the listing goes on; undefined when its place was too old twice, and it failed. */
  private placeIn(row: Row): { object: string; after?: string } | undefined {
    const { object, slot, after, moved } = row;
    if (after === null) return { object };
    if (this.store.now() - moved! < CURSOR_LASTS_MS) return { object, after };
    this.restartListing(slot, object, "nobody went on with the listing");
    return row.restarted ? undefined : { object };
  }

  /**
   * What a describe said that the connection sees of the object; null when it is sure that it cannot
   * use it. With null and the describe Salesforce shows too little of it, which the page tells. One
   * that only gained fields goes on reading what it did until all others who read the same view were
   * asked: if they gained the same, the view's copies are written again in place. An answer that is
   * late is ignored (edits.ts): it is asked for again.
   */
  described(
    slot: number,
    object: string,
    view: View | null,
    d?: Describe,
    asked?: Question,
  ): void {
    const row = this.row(object, slot);
    if (!row || this.store.edits.isLate(object, slot, asked)) return;
    this.store.edits.heard(object, slot);
    this.worked(slot);
    this.update(object, slot, "ask = 0, soon = 0, again = NULL, described = ?", this.store.now());
    if (view === null) {
      this.store.setView(slot, object, null);
      // As viewLost wants it asked again.
      const nothing = "ask = 0, state = 'done', urgent = 0, gained = NULL, alone = 0, error = ?";
      return this.update(object, slot, nothing, d ? SHOWS_TOO_LITTLE : null);
    }
    if (row.error === SHOWS_TOO_LITTLE) this.update(object, slot, "error = NULL");
    const had = this.store.views(object).find((v) => bits.has(v.slots, slot));
    this.update(object, slot, "idle = ?", row.soon && had?.hash === view.hash ? 1 : 0);
    if (row.state !== "list" && had?.hash === view.hash) this.update(object, slot, "urgent = 0");
    if (!had || row.alone || !hasMore(view, had)) {
      this.update(object, slot, "gained = NULL, alone = 0");
      return this.store.setView(slot, object, view, d);
    }
    this.update(object, slot, "gained = ?", JSON.stringify(view));
    const all = this.gainers(object, bits.slots(had.slots));
    if (all.every((g) => g.view?.hash === view.hash)) {
      this.store.renameView(object, had.hash, view.hash);
      this.store.setView(slot, object, view, d);
      for (const g of all) {
        if (g.slot !== slot) this.store.setView(g.slot, object, g.view!);
        this.update(object, g.slot, "gained = NULL");
        // Their view has another name now, and yet no setView saw it change.
        this.viewChanged(object, g.slot, false);
      }
    } else if (!all.some((g) => g.asked)) {
      this.update(object, slot, "gained = NULL");
      this.store.setView(slot, object, view, d);
    }
  }

  /** The view that it was last told it has, which has more fields, while it waits for the others. */
  gainedBy(object: string, slot: number): View | undefined {
    const gained = this.row(object, slot)?.gained;
    return gained ? (JSON.parse(gained) as View) : undefined;
  }

  /**
   * The view each of these gained, if any, and whether it is still to be asked. Of one that is to be
   * described anew none: what it was told before does not count any more.
   */
  private gainers(object: string, slots: number[]) {
    const ready = this.ready();
    return slots.map((slot) => {
      const row = this.row(object, slot);
      const view = row?.ask === 0 ? this.gainedBy(object, slot) : undefined;
      return { slot, view, ready: ready.has(slot), asked: row?.ask === 1 && ready.has(slot) };
    });
  }

  /** Who waits for others that will not be asked any more, as they failed, say, is asked again. */
  private settleGained(): void {
    const waiting = this.sql.exec<{ object: string }>(
      "SELECT DISTINCT object FROM sf_listings WHERE gained IS NOT NULL",
    );
    for (const { object } of waiting) {
      for (const { slots } of this.store.views(object)) {
        const all = this.gainers(object, bits.slots(slots));
        const gained = all.filter((g) => g.view && g.ready);
        if (gained.length === 0 || all.some((g) => g.asked)) continue;
        const alike = all.every((g) => g.view?.hash === all[0]!.view?.hash);
        // The describe of one is enough when all are alike: it finds that they are.
        for (const { slot } of alike ? gained.slice(0, 1) : gained) {
          if (!alike) this.update(object, slot, "gained = NULL");
          this.update(object, slot, "ask = 1, alone = ?", alike ? 0 : 1);
        }
      }
    }
  }

  /**
   * A page of the connection's listing, asked for with this `after`. Returns how many records it
   * lost. A page of a listing that began anew since is ignored, and one that is late (edits.ts).
   */
  savePage(
    slot: number,
    object: string,
    after: string | undefined,
    rows: Listed[],
    done: boolean,
    asked?: Question,
  ): number {
    this.worked(slot);
    if (this.store.edits.isLate(object, slot, asked)) return 0;
    const row = this.row(object, slot);
    if (!row || row.ask || row.state !== "list" || row.after !== (after ?? null)) return 0;
    if (!this.store.views(object).some((v) => bits.has(v.slots, slot))) return 0;
    const last = rows.at(-1)?.id;
    if (!done && last === undefined) {
      // It would be asked for again and again.
      this.failListing(slot, object, "an empty page that is not the last");
      return 0;
    }
    const range = { after, ...(done ? {} : { to: last }) };
    const lost = this.store.page(slot, object, range, rows, asked?.at);
    this.store.edits.heard(object, slot);
    if (lost > 0) this.lose(object);
    const before = after === undefined ? "0" : "counted";
    this.update(object, slot, `counted = ${before} + ?`, rows.length);
    if (done) {
      const now = this.active();
      this.update(
        object,
        slot,
        `state = 'done', after = NULL, moved = NULL, failed = 0, urgent = 0, error = NULL,
           completed = ?, reach = counted`,
        now,
      );
      this.sql.exec(
        `INSERT INTO sf_placings (object, fresh) VALUES (?, ?)
         ON CONFLICT (object) DO UPDATE SET fresh = IFNULL(fresh, excluded.fresh)`,
        object,
        now,
      );
    } else {
      this.update(object, slot, "after = ?, moved = ?, failed = 0", last, this.store.now());
    }
    return lost;
  }

  /**
   * The object could not be described or listed. The connection keeps what it reads of it, and lists
   * it anew in the next round.
   */
  failListing(slot: number, object: string, error: string): void {
    const row = this.row(object, slot);
    if (!row) return;
    this.update(object, slot, "ask = 0, soon = 0, again = NULL, urgent = 0, error = ?", error);
    // What it gained is for the next describe to say: who waits for it would ask for it on and on.
    if (row.ask) this.update(object, slot, "gained = NULL, alone = 0");
    if (row.state === "list") {
      this.update(object, slot, "state = 'failed', after = NULL, moved = NULL");
    }
  }

  /** A page did not come. It is asked for once more: a listing can be hundreds of them. */
  failPage(slot: number, object: string, error: string): void {
    if (this.row(object, slot)?.failed) return this.failListing(slot, object, error);
    this.update(object, slot, "failed = 1");
  }

  /** Salesforce does not know any more where the listing was. It begins anew, once in a round. */
  restartListing(slot: number, object: string, error: string): void {
    if (this.row(object, slot)?.restarted) return this.failListing(slot, object, error);
    this.update(object, slot, "after = NULL, moved = NULL, restarted = 1");
  }

  /**
   * The connection sees something else of the object than we knew, it seems: it is described before
   * anything else. Not at once again if that had nothing new the last time.
   */
  describeSoon(slot: number, object: string): void {
    const row = this.row(object, slot);
    if (!row) return;
    const from = row.idle && row.described !== null ? row.described + DESCRIBE_AGAIN_MS : 0;
    if (from > this.store.now()) return this.update(object, slot, "again = ?", from);
    this.update(object, slot, "ask = 1, soon = 1, urgent = MAX(urgent, ?)", FIRST);
  }

  /** What failed when it was last tried, for the page. */
  listingErrors(): { slot: number; object: string; error: string }[] {
    return this.sql.exec(
      "SELECT slot, object, error FROM sf_listings WHERE error IS NOT NULL ORDER BY object, slot",
    );
  }

  // ---- What is to be placed -------------------------------------------------

  /**
   * The object to place next, if any: first what was tried the longest ago. gains: every connection
   * is done with it, or failed it; call finishObject. The others' placing did not finish, or was
   * not begun, of records that were edited (nextEdited). None while
   * a connection whose view of the object changed has yet to list it: until then we do not know what
   * they lost, and would show it to them in their new view. With "gains", only such an object.
   */
  nextPlacing(only?: "gains"): { object: string; gains: boolean } | undefined {
    const held = new Set(this.held());
    const listed = new Set(this.open().map((r) => r.object));
    const owed = new Set(this.store.owedPlacings());
    const tooLong = this.active() - GAINS_WAIT_MS;
    const now = this.store.now();
    const known = new Map(this.placings().map((p) => [p.object, p]));
    return this.store
      .objects()
      .filter((object) => !held.has(object))
      .flatMap((object) => {
        const { fresh = null, tried = null, edited, error = null } = known.get(object) ?? {};
        const gains = fresh !== null && (!listed.has(object) || fresh <= tooLong);
        // What failed may be its object records, which are not owed: all else is in place then.
        const unfinished = owed.has(object) || !!edited || error !== null;
        const again = !only && unfinished && (tried === null || now - tried >= PLACE_AGAIN_MS);
        return gains || again ? [{ object, gains, tried: tried ?? -1 }] : [];
      })
      .sort((a, b) => a.tried - b.tried)
      .map(({ object, gains }) => ({ object, gains }))[0];
  }

  /** Everyone was asked about some edited records of the object: they can be placed, at once. */
  toPlace(object: string): void {
    this.sql.exec(
      `INSERT INTO sf_placings (object, edited) VALUES (?, 1)
       ON CONFLICT (object) DO UPDATE SET edited = 1, tried = NULL`,
      object,
    );
  }

  /** The object to place next for the sake of edited records, but none that is held(). */
  nextEdited(): string | undefined {
    const held = this.held();
    return this.sql
      .exec<{ object: string }>(
        `SELECT object FROM sf_placings WHERE edited = 1 AND (tried IS NULL OR tried <= ?)
         ORDER BY IFNULL(tried, 0), object`,
        this.store.now() - PLACE_AGAIN_MS,
      )
      .find((p) => !held.includes(p.object))?.object;
  }

  /** Whoever listed the object's records should read them; placing it is owed from now on. */
  finishObject(object: string): void {
    this.store.gains(object);
    this.store.beginPlacing(object, true);
    this.sql.exec("UPDATE sf_placings SET fresh = NULL WHERE object = ?", object);
    const size = Math.max(0, ...this.reach(object).values());
    if (this.store.hasToPlace(object, Math.max(LOAD_LEAST, Math.floor(LOAD_PART * size)))) {
      this.toLoad([object]);
    }
    // Who has yet to list it for the first time may bring many more.
    const isListed = !this.open().some((r) => r.object === object && r.reach === null);
    if (isListed) this.sql.exec("UPDATE sf_loads SET listed = 1 WHERE object = ?", object);
  }

  /** Before the object is placed, so that also one that takes the tick down goes to the end. */
  trying(object: string): void {
    this.sql.exec(
      `INSERT INTO sf_placings (object, tried) VALUES (?, ?)
       ON CONFLICT (object) DO UPDATE SET tried = excluded.tried`,
      object,
      this.store.now(),
    );
  }

  /** How that ended; all: nothing is left to place. */
  tried(object: string, error: string | null, all = false): void {
    this.sql.exec(
      "UPDATE sf_placings SET error = ?, edited = CASE WHEN ? THEN 0 ELSE edited END WHERE object = ?",
      error,
      all ? 1 : 0,
      object,
    );
  }

  placingErrors(): { object: string; error: string }[] {
    return this.sql.exec(
      "SELECT object, error FROM sf_placings WHERE error IS NOT NULL ORDER BY object",
    );
  }

  /**
   * Objects of which a page took records from someone. held: nothing is to be written of them, as
   * nextPlacing says.
   */
  lossesToPlace(): { object: string; held: boolean }[] {
    const lost = this.sql.exec<{ object: string }>(
      `SELECT object FROM sf_placings WHERE lost = 1 AND (lost_tried IS NULL OR lost_tried <= ?)
       ORDER BY IFNULL(lost_tried, 0), object`,
      this.store.now() - PLACE_AGAIN_MS,
    );
    if (lost.length === 0) return [];
    const held = this.held();
    return lost.map(({ object }) => ({ object, held: held.includes(object) }));
  }

  /**
   * The objects of which nothing is to be written yet, as nextPlacing says. Also while a connection
   * is put aside, but not for long.
   */
  held(): string[] {
    const counting = this.counting();
    const aside = this.aside();
    const now = this.store.now();
    return this.sql
      .exec<{ object: string; slot: number; changed: number }>(
        `SELECT object, slot, changed FROM sf_listings
         WHERE (ask = 1 OR state = 'list') AND urgent = ?`,
        AT_ONCE,
      )
      .filter((r) => counting.includes(r.slot))
      .filter((r) => now - r.changed < (aside.includes(r.slot) ? HOLD_ASIDE_MS : HOLD_MS))
      .map((r) => r.object);
  }

  placedLosses(object: string, all: boolean): void {
    this.sql.exec(
      `UPDATE sf_placings SET lost = ?, lost_tried = ?,
         edited = CASE WHEN ? THEN 0 ELSE edited END WHERE object = ?`,
      all ? 0 : 1,
      this.store.now(),
      all ? 1 : 0,
      object,
    );
  }

  // ---- The org's users ------------------------------------------------------

  /** Users whose email was not read yet, or before they were edited, and who may be asked for it. */
  usersToRead(limit: number): { slot: number; ids: string[] } | undefined {
    const ready = this.ready();
    const slot = this.store
      .views("User")
      .filter((v) => v.fields.includes("Email"))
      .flatMap((v) => bits.slots(v.slots))
      .find((s) => ready.has(s));
    if (slot === undefined) return undefined;
    // One that failed is not tried again in the same round.
    const ids = this.sql.exec<{ id: string }>(
      `SELECT r.id FROM sf_records r LEFT JOIN sf_people p ON p.id = r.id
       WHERE r.object = 'User' AND r.target <> ''
         AND (p.id IS NULL OR (p.stamp <> r.stamp AND p.round <> ?)) LIMIT ?`,
      this.roundNumber(),
      limit,
    );
    return ids.length > 0 ? { slot, ids: ids.map((r) => r.id) } : undefined;
  }

  /** What was read of these users. Those with no email given have none, or it could not be read. */
  saveUsers(
    ids: string[],
    read: { id: string; stamp: string; email?: string; active: boolean }[],
  ): void {
    const found = new Map(read.map((u) => [u.id, u]));
    const rows = ids.map((id) => found.get(id) ?? { id, stamp: "", active: false });
    this.sql.exec(
      `INSERT OR REPLACE INTO sf_people (id, stamp, email, active, round)
       SELECT value ->> 'id', value ->> 'stamp', value ->> 'email', value ->> 'active', ?
       FROM json_each(?)`,
      this.roundNumber(),
      JSON.stringify(rows),
    );
  }

  /** The org's active users, to be linked to members by email. */
  people(): { id: string; email: string }[] {
    return this.sql.exec(
      `SELECT p.id, p.email FROM sf_people p JOIN sf_records r ON r.object = 'User' AND r.id = p.id
       WHERE p.active = 1 AND p.email IS NOT NULL ORDER BY p.id`,
    );
  }

  private roundNumber(): number {
    return this.sql.exec<{ number: number }>("SELECT number FROM sf_round")[0]?.number ?? 0;
  }

  // ---- Called by the store --------------------------------------------------

  /** The connection cannot be used. It is asked again whose it is, at once the first time. */
  ended(slot: number): void {
    const now = this.store.now();
    this.sql.exec(
      `UPDATE sf_links SET known = 0, limited = 0, tries = tries + 1, until = CASE tries WHEN 0 THEN ?
         ELSE ? + MIN(? * (1 << MIN(tries - 1, 10)), ?) END
       WHERE slot = ?`,
      now,
      now,
      ENDED_WAIT_MS,
      ENDED_MOST_MS,
      slot,
    );
    // For those it had no view of too, which viewLost does not hear of.
    this.sql.exec(
      `UPDATE sf_listings SET ask = 1, state = 'list', after = NULL, moved = NULL, urgent = ?,
         gained = NULL WHERE slot = ?`,
      FIRST,
      slot,
    );
    // Its member's other connection may count now.
    this.fill();
    this.checkLimit();
  }

  /** It reads nothing of the object now, so it is to describe and list all of it, as if new. */
  viewLost(object: string, slot: number): void {
    this.update(
      object,
      slot,
      `ask = 1, state = 'list', after = NULL, moved = NULL, urgent = ?, completed = NULL,
       gained = NULL, alone = 0, reach = NULL`,
      FIRST,
    );
    this.store.edits.heard(object, slot);
  }

  /** It has another view, or one where it had none: what it listed before says too little. */
  viewChanged(object: string, slot: number, isNew: boolean): void {
    this.update(
      object,
      slot,
      "state = 'list', after = NULL, moved = NULL, restarted = 0, failed = 0, changed = ?",
      this.store.now(),
    );
    if (isNew) this.update(object, slot, "completed = ?", this.active());
    else this.update(object, slot, "urgent = ?", AT_ONCE);
    // What it answered was for the view it had.
    this.store.edits.heard(object, slot);
    this.store.unasked(object, slot);
  }

  forgetConnection(slot: number): void {
    this.sql.exec("DELETE FROM sf_listings WHERE slot = ?", slot);
    this.sql.exec("DELETE FROM sf_links WHERE slot = ?", slot);
    this.store.edits.forgetConnection(slot);
  }

  /** These are no longer chosen. */
  forgetObjects(names: string[]): void {
    for (const table of ["sf_listings", "sf_placings", "sf_loads"]) {
      this.sql.exec(
        `DELETE FROM ${table} WHERE object IN (SELECT value FROM json_each(?))`,
        JSON.stringify(names),
      );
    }
    this.store.edits.forgetObjects(names);
  }

  /** Another org was chosen: nothing that was asked is of any use, and all that is there must go. */
  restart(): void {
    for (const table of ["sf_listings", "sf_placings", "sf_loads", "sf_round", "sf_people"]) {
      this.sql.exec(`DELETE FROM ${table}`);
    }
    this.store.edits.restart();
    this.resume("busy");
    const spaces = [...this.store.spaces(), ...this.store.schemaSpaces()];
    for (const object of new Set(spaces.map((s) => s.object))) {
      this.lose(object);
      this.store.beginPlacing(object, true);
    }
    this.fill();
  }

  /** Many records of these are to be loaded, or may be: it is not known before they are listed. */
  toLoad(objects: string[]): void {
    if (objects.length === 0) return;
    this.sql.exec(
      "INSERT OR REPLACE INTO sf_loads (object) SELECT value FROM json_each(?)",
      JSON.stringify(objects),
    );
    this.sql.exec("UPDATE sf_round SET loads = 1 WHERE finished IS NULL");
  }

  /** All of the object's records are placed that can be. */
  loaded(object: string): void {
    this.sql.exec("DELETE FROM sf_loads WHERE object = ? AND listed = 1", object);
  }

  /** A row for every connection that counts and every chosen object. */
  fill(): void {
    this.sql.exec(
      `INSERT OR IGNORE INTO sf_listings (object, slot)
       SELECT o.value, s.value FROM json_each(?) o, json_each(?) s WHERE 1`,
      JSON.stringify(this.store.objects()),
      JSON.stringify(this.counting()),
    );
    // Before the first round nothing is listed.
    if (this.round()) this.store.edits.fill();
  }

  // ---- For edits.ts ---------------------------------------------------------

  /** When Salesforce last told it to wait or refused its session, by the count of questions. */
  toldAt(slot: number): number {
    const [l] = this.sql.exec<{ told: number }>("SELECT told FROM sf_links WHERE slot = ?", slot);
    return l?.told ?? 0;
  }

  /** How many records of the object each connection listed, the last time that it came to the end. */
  reach(object: string): Map<number, number> {
    const rows = this.sql.exec<{ slot: number; n: number }>(
      "SELECT slot, IFNULL(reach, counted) AS n FROM sf_listings WHERE object = ?",
      object,
    );
    return new Map(rows.map((r) => [r.slot, r.n]));
  }

  /** These slots, those first whose last turn is the longest ago. */
  byTurn(slots: number[]): number[] {
    const turns = new Map(
      this.sql
        .exec<{ slot: number; turn: number }>("SELECT slot, turn FROM sf_links")
        .map((l) => [l.slot, l.turn]),
    );
    return [...slots].sort((a, b) => (turns.get(a) ?? 0) - (turns.get(b) ?? 0) || a - b);
  }

  tookTurn(slot: number): void {
    this.sql.exec(
      "UPDATE sf_links SET turn = (SELECT MAX(turn) + 1 FROM sf_links) WHERE slot = ?",
      slot,
    );
  }

  // ---- Inside ---------------------------------------------------------------

  private counting(): number[] {
    return this.store.connections().flatMap((c) => (c.counts ? [c.slot] : []));
  }

  /** The connections that count and may be asked now. */
  ready(): Set<number> {
    const some = this.sql.exec<{ slot: number }>(
      "SELECT slot FROM sf_links WHERE known = 1 AND (until IS NULL OR until <= ?)",
      this.store.now(),
    );
    const counting = new Set(this.counting());
    return new Set(some.map((l) => l.slot).filter((slot) => counting.has(slot)));
  }

  /** What is still to be asked, of connections that may be asked now. */
  private open(): Row[] {
    this.sql.exec(
      `UPDATE sf_listings SET ask = 1, soon = 1, urgent = MAX(urgent, ?), again = NULL
       WHERE again IS NOT NULL AND again <= ?`,
      FIRST,
      this.store.now(),
    );
    const ready = this.ready();
    return this.sql
      .exec<Row>(`SELECT ${ROW} FROM sf_listings WHERE ask = 1 OR state = 'list'`)
      .filter((r) => ready.has(r.slot));
  }

  private row(object: string, slot: number): Row | undefined {
    return this.sql.exec<Row>(
      `SELECT ${ROW} FROM sf_listings WHERE object = ? AND slot = ?`,
      object,
      slot,
    )[0];
  }

  private update(object: string, slot: number, set: string, ...params: unknown[]): void {
    this.sql.exec(
      `UPDATE sf_listings SET ${set} WHERE object = ? AND slot = ?`,
      ...params,
      object,
      slot,
    );
  }

  /** Pauses while there are connections to ask, and each was told to wait when it last was asked. */
  private checkLimit(): void {
    const counting = this.counting();
    const known = this.sql
      .exec<{ slot: number; limited: number }>("SELECT slot, limited FROM sf_links WHERE known = 1")
      .filter((l) => counting.includes(l.slot));
    if (known.length > 0 && known.every((l) => l.limited === 1)) this.pause("limit");
    else this.resume("limit");
    // Nobody is left by whom it could be seen that this is over.
    if (known.length === 0) this.resume("busy");
  }

  /** Salesforce answered it: whatever ended it is over. */
  worked(slot: number): void {
    this.sql.exec(
      "UPDATE sf_links SET until = NULL, tries = 0, limited = 0 WHERE slot = ? AND known = 1",
      slot,
    );
    this.checkLimit();
    this.store.setError(slot, null);
  }

  private placings(): Placing[] {
    return this.sql.exec<Placing>("SELECT object, fresh, tried, edited, error FROM sf_placings");
  }

  lose(object: string): void {
    this.sql.exec(
      `INSERT INTO sf_placings (object, lost) VALUES (?, 1)
       ON CONFLICT (object) DO UPDATE SET lost = 1, lost_tried = NULL`,
      object,
    );
  }
}
