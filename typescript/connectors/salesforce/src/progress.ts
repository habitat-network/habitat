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
// The 24 hours that readers last are counted on a clock of our own, which stands still in a pause:
// `completed` and `fresh` are times on it. Everything else is on the real one.

import type { Did, Sql } from "@habitat-network/connector-sdk";

import { bits } from "./bits.ts";
import type { Describe, View } from "./objects.ts";
import type { Listed } from "./source.ts";
import type { SalesforceStore } from "./store.ts";

/** urgent, of a row: first in line. AT_ONCE also holds the object's placing back, till it is done. */
const FIRST = 1;
const AT_ONCE = 2;

const SCHEMA = [
  `CREATE TABLE IF NOT EXISTS sf_clock (
    id INTEGER PRIMARY KEY,
    stood INTEGER NOT NULL,
    since INTEGER
  )`,
  `CREATE TABLE IF NOT EXISTS sf_pauses (reason TEXT PRIMARY KEY)`,
  // The last round. number: goes up with each.
  `CREATE TABLE IF NOT EXISTS sf_round (
    id INTEGER PRIMARY KEY,
    number INTEGER NOT NULL,
    started INTEGER NOT NULL,
    finished INTEGER
  )`,
  // account: the one it signed in as, by pear. known: whether Salesforce was asked since whose it is;
  // until then nothing else is asked through it. until: when it may be asked again, after it ended or
  // its session was refused; tries: how often it ended since it last worked. turn: when it was last
  // its turn, on a counter.
  `CREATE TABLE IF NOT EXISTS sf_links (
    slot INTEGER PRIMARY KEY,
    account TEXT,
    known INTEGER NOT NULL DEFAULT 0,
    until INTEGER,
    tries INTEGER NOT NULL DEFAULT 0,
    turn INTEGER NOT NULL DEFAULT 0
  )`,
  // ask: 1 when it is to be described. state: 'list', 'done' or 'failed', which is of this round.
  // after: the last id listed, at `moved`. completed: when it was last listed to its end; for one
  // that never was, when the object was first seen.
  // soon: 1 when it is to be described as a fetch failed; idle: 1 when the last one such had nothing
  // new; again: when the next one such may be, if one is wanted.
  // gained: the view it has now, as JSON, while it still reads the one it had, which has fewer
  // fields; alone: 1 when that is not to be waited for again.
  `CREATE TABLE IF NOT EXISTS sf_listings (
    object TEXT NOT NULL,
    slot INTEGER NOT NULL,
    ask INTEGER NOT NULL DEFAULT 1,
    state TEXT NOT NULL DEFAULT 'list',
    after TEXT,
    moved INTEGER,
    restarted INTEGER NOT NULL DEFAULT 0,
    urgent INTEGER NOT NULL DEFAULT 0,
    completed INTEGER,
    described INTEGER,
    soon INTEGER NOT NULL DEFAULT 0,
    idle INTEGER NOT NULL DEFAULT 0,
    again INTEGER,
    gained TEXT,
    alone INTEGER NOT NULL DEFAULT 0,
    error TEXT,
    PRIMARY KEY (object, slot)
  ) WITHOUT ROWID`,
  `CREATE INDEX IF NOT EXISTS sf_listings_open ON sf_listings (slot)
     WHERE ask = 1 OR state = 'list' OR again IS NOT NULL`,
  // fresh: since when a complete listing waits for the object's end. lost: 1 when a page took records
  // from someone, and they are not placed yet. tried, lost_tried: when that was last begun.
  `CREATE TABLE IF NOT EXISTS sf_placings (
    object TEXT PRIMARY KEY,
    fresh INTEGER,
    tried INTEGER,
    lost INTEGER NOT NULL DEFAULT 0,
    lost_tried INTEGER,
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

/** Objects in one call: Salesforce's limit for queries. */
const PER_CALL = 5;
/** How long a connection's readers of an object last after it was listed to its end. */
const READERS_LAST_MS = 24 * HOUR;
/** A listing nobody went on with for so long says too little of now: it begins anew. */
const CURSOR_LASTS_MS = 6 * HOUR;
/** A listing holds what others gained back for so long at most. */
const GAINS_WAIT_MS = 12 * HOUR;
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

/** Why readers do not grow old for now. */
export type Pause = "notAuthorized" | "limit";

export type Turn =
  | { slot: number; ask: string[] }
  | { slot: number; list: { object: string; after?: string }[] };

/** What the store calls, and nobody else: not reached by RPC. */
export type ProgressHooks =
  | "ended"
  | "viewLost"
  | "viewChanged"
  | "forgetConnection"
  | "forgetObjects"
  | "restart"
  | "fill";

interface Row {
  object: string;
  slot: number;
  ask: number;
  state: "list" | "done" | "failed";
  after: string | null;
  moved: number | null;
  restarted: number;
  urgent: number;
  described: number | null;
  soon: number;
  idle: number;
  again: number | null;
  gained: string | null;
  alone: number;
}

type Placing = {
  object: string;
  fresh: number | null;
  tried: number | null;
  error: string | null;
};

const ROW = `object, slot, ask, state, after, moved, restarted, urgent, described, soon, idle, again,
  gained, alone`;

/** Whether it has all of these fields, and more. */
const hasMore = (now: View, had: View) =>
  now.hash !== had.hash && had.fields.every((f) => now.fields.includes(f));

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
    this.sql.exec("INSERT OR IGNORE INTO sf_pauses (reason) VALUES (?)", reason);
    this.sql.exec(
      `INSERT INTO sf_clock (id, stood, since) VALUES (1, 0, ?)
       ON CONFLICT (id) DO UPDATE SET since = IFNULL(since, excluded.since)`,
      this.store.now(),
    );
  }

  resume(reason: Pause): void {
    if (!this.paused().includes(reason)) return;
    this.sql.exec("DELETE FROM sf_pauses WHERE reason = ?", reason);
    if (this.paused().length > 0) return;
    this.sql.exec("UPDATE sf_clock SET stood = stood + ? - since, since = NULL", this.store.now());
  }

  paused(): Pause[] {
    return this.sql
      .exec<{ reason: Pause }>("SELECT reason FROM sf_pauses ORDER BY reason")
      .map((r) => r.reason);
  }

  /** The time without the pauses. */
  private active(): number {
    const [c] = this.sql.exec<{ stood: number; since: number | null }>(
      "SELECT stood, since FROM sf_clock",
    );
    return (c?.since ?? this.store.now()) - (c?.stood ?? 0);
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
   * read nothing from now on.
   */
  syncLinks(live: { id: string; member: Did; account?: string }[]): { slot: number; id: string }[] {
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
        this.sql.exec("DELETE FROM sf_links WHERE slot = ?", slot);
      }
      this.sql.exec("INSERT OR IGNORE INTO sf_links (slot, account) VALUES (?, ?)", slot, account);
    }
    // One may count now that did not, as its member's older one is gone.
    this.fill();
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
    return now.slot;
  }

  /** Nothing is asked through the connection for a while: its session was refused, which may pass. */
  putAside(slot: number): void {
    this.sql.exec(
      "UPDATE sf_links SET until = ? WHERE slot = ?",
      this.store.now() + REFUSED_MS,
      slot,
    );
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

  /** Everything is described and listed again, from the start. */
  beginRound(): void {
    this.sql.exec(
      `INSERT INTO sf_round (id, number, started) VALUES (1, 1, ?)
       ON CONFLICT (id) DO UPDATE SET
         number = number + 1, started = excluded.started, finished = NULL`,
      this.store.now(),
    );
    this.sql.exec(
      `UPDATE sf_listings SET ask = 1, state = 'list', after = NULL, moved = NULL, restarted = 0,
         again = NULL, error = NULL`,
    );
    this.fill();
  }

  round(): { startedAt: number; finishedAt?: number } | undefined {
    const [r] = this.sql.exec<{ started: number; finished: number | null }>(
      "SELECT started, finished FROM sf_round",
    );
    if (!r) return undefined;
    return { startedAt: r.started, ...(r.finished === null ? {} : { finishedAt: r.finished }) };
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
    this.sql.exec("UPDATE sf_round SET finished = ?", this.store.now());
    return true;
  }

  /**
   * One call's worth for each of up to `most` connections, those first that have something urgent,
   * then those whose last turn is the longest ago.
   */
  nextTurns(most: number): Turn[] {
    this.settleGained();
    const chosen = this.store.objects();
    const bySlot = new Map<number, Row[]>();
    for (const row of this.open()) {
      bySlot.set(row.slot, [...(bySlot.get(row.slot) ?? []), row]);
    }
    const turns = new Map(
      this.sql
        .exec<{ slot: number; turn: number }>("SELECT slot, turn FROM sf_links")
        .map((l) => [l.slot, l.turn]),
    );
    const isUrgent = (rows: Row[]) => (rows.some((r) => r.urgent > 0) ? 0 : 1);
    const slots = [...bySlot]
      .sort(
        ([a, some], [b, others]) =>
          isUrgent(some) - isUrgent(others) || turns.get(a)! - turns.get(b)! || a - b,
      )
      .slice(0, most);
    return slots.map(([slot, rows]): Turn => {
      this.sql.exec(
        "UPDATE sf_links SET turn = (SELECT MAX(turn) + 1 FROM sf_links) WHERE slot = ?",
        slot,
      );
      // By object in one order for all, so that one after the other is done with by everyone.
      rows.sort(
        (a, b) =>
          b.urgent - a.urgent ||
          b.ask - a.ask ||
          chosen.indexOf(a.object) - chosen.indexOf(b.object),
      );
      const some = rows.filter((r) => r.ask === rows[0]!.ask).slice(0, PER_CALL);
      if (rows[0]!.ask) return { slot, ask: some.map((r) => r.object) };
      return { slot, list: some.map((r) => this.placeIn(r)) };
    });
  }

  /** Where the listing goes on. */
  private placeIn({ object, slot, after, moved }: Row): { object: string; after?: string } {
    if (after === null) return { object };
    if (this.store.now() - moved! < CURSOR_LASTS_MS) return { object, after };
    this.update(object, slot, "after = NULL, moved = NULL");
    return { object };
  }

  /**
   * What a describe said that the connection sees of the object; null when it is sure that it cannot
   * use it. One that only gained fields goes on reading what it did until all others who read the
   * same view were asked: if they gained the same, the view's copies are written again in place.
   */
  described(slot: number, object: string, view: View | null, d?: Describe): void {
    const row = this.row(object, slot);
    if (!row) return;
    this.worked(slot);
    this.update(object, slot, "ask = 0, soon = 0, again = NULL, described = ?", this.store.now());
    if (view === null) {
      this.store.setView(slot, object, null);
      // As viewLost wants it asked again.
      const nothing = "ask = 0, state = 'done', urgent = 0, gained = NULL, alone = 0, error = NULL";
      return this.update(object, slot, nothing);
    }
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
      }
    } else if (!all.some((g) => g.asked)) {
      this.update(object, slot, "gained = NULL");
      this.store.setView(slot, object, view, d);
    }
  }

  /** The view each of these gained, if any, and whether it is still to be asked. */
  private gainers(object: string, slots: number[]) {
    const ready = this.ready();
    return slots.map((slot) => {
      const row = this.row(object, slot);
      const view = row?.gained ? (JSON.parse(row.gained) as View) : undefined;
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
   * lost. A page of a listing that began anew since is ignored.
   */
  savePage(
    slot: number,
    object: string,
    after: string | undefined,
    rows: Listed[],
    done: boolean,
  ): number {
    this.worked(slot);
    const row = this.row(object, slot);
    if (!row || row.ask || row.state !== "list" || row.after !== (after ?? null)) return 0;
    if (!this.store.views(object).some((v) => bits.has(v.slots, slot))) return 0;
    const last = rows.at(-1)?.id;
    if (!done && last === undefined) {
      // It would be asked for again and again.
      this.failListing(slot, object, "an empty page that is not the last");
      return 0;
    }
    const lost = this.store.page(slot, object, { after, ...(done ? {} : { to: last }) }, rows);
    if (lost > 0) this.lose(object);
    if (done) {
      const now = this.active();
      this.update(
        object,
        slot,
        "state = 'done', after = NULL, moved = NULL, urgent = 0, error = NULL, completed = ?",
        now,
      );
      this.sql.exec(
        `INSERT INTO sf_placings (object, fresh) VALUES (?, ?)
         ON CONFLICT (object) DO UPDATE SET fresh = IFNULL(fresh, excluded.fresh)`,
        object,
        now,
      );
    } else {
      this.update(object, slot, "after = ?, moved = ?", last, this.store.now());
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
    if (row.state === "list") {
      this.update(object, slot, "state = 'failed', after = NULL, moved = NULL");
    }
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

  /** What failed last in the round, for the page. */
  listingErrors(): { slot: number; object: string; error: string }[] {
    return this.sql.exec(
      "SELECT slot, object, error FROM sf_listings WHERE error IS NOT NULL ORDER BY object, slot",
    );
  }

  // ---- What is to be placed -------------------------------------------------

  /**
   * The object to place next, if any: first what was tried the longest ago. gains: every connection
   * is done with it, or failed it; call finishObject. The others' placing did not finish. None while
   * a connection whose view of the object changed has yet to list it: until then we do not know what
   * they lost, and would show it to them in their new view.
   */
  nextPlacing(): { object: string; gains: boolean } | undefined {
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
        const { fresh = null, tried = null, error = null } = known.get(object) ?? {};
        const gains = fresh !== null && (!listed.has(object) || fresh <= tooLong);
        // What failed may be its object records, which are not owed: all else is in place then.
        const unfinished = owed.has(object) || error !== null;
        const again = unfinished && (tried === null || now - tried >= PLACE_AGAIN_MS);
        return gains || again ? [{ object, gains, tried: tried ?? -1 }] : [];
      })
      .sort((a, b) => a.tried - b.tried)
      .map(({ object, gains }) => ({ object, gains }))[0];
  }

  /** Whoever listed the object's records should read them; placing it is owed from now on. */
  finishObject(object: string): void {
    this.store.gains(object);
    this.store.beginPlacing(object, true);
    this.sql.exec("UPDATE sf_placings SET fresh = NULL WHERE object = ?", object);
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

  /** How that ended. */
  tried(object: string, error: string | null): void {
    this.sql.exec("UPDATE sf_placings SET error = ? WHERE object = ?", error, object);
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
   * is put aside, as that is over in minutes: it works again then, or ends.
   */
  held(): string[] {
    const counting = this.counting();
    return this.sql
      .exec<{ object: string; slot: number }>(
        "SELECT object, slot FROM sf_listings WHERE (ask = 1 OR state = 'list') AND urgent = ?",
        AT_ONCE,
      )
      .flatMap((r) => (counting.includes(r.slot) ? [r.object] : []));
  }

  placedLosses(object: string, all: boolean): void {
    this.sql.exec(
      "UPDATE sf_placings SET lost = ?, lost_tried = ? WHERE object = ?",
      all ? 0 : 1,
      this.store.now(),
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
      `UPDATE sf_links SET known = 0, tries = tries + 1, until = CASE tries WHEN 0 THEN ?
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
  }

  /** It reads nothing of the object now, so it is to describe and list all of it, as if new. */
  viewLost(object: string, slot: number): void {
    this.update(
      object,
      slot,
      `ask = 1, state = 'list', after = NULL, moved = NULL, urgent = ?, completed = NULL,
       gained = NULL, alone = 0`,
      FIRST,
    );
  }

  /** It has another view, or one where it had none: what it listed before says too little. */
  viewChanged(object: string, slot: number, isNew: boolean): void {
    this.update(object, slot, "state = 'list', after = NULL, moved = NULL, restarted = 0");
    if (isNew) this.update(object, slot, "completed = ?", this.active());
    else this.update(object, slot, "urgent = ?", AT_ONCE);
  }

  forgetConnection(slot: number): void {
    this.sql.exec("DELETE FROM sf_listings WHERE slot = ?", slot);
    this.sql.exec("DELETE FROM sf_links WHERE slot = ?", slot);
  }

  /** These are no longer chosen. */
  forgetObjects(names: string[]): void {
    for (const table of ["sf_listings", "sf_placings"]) {
      this.sql.exec(
        `DELETE FROM ${table} WHERE object IN (SELECT value FROM json_each(?))`,
        JSON.stringify(names),
      );
    }
  }

  /** Another org was chosen: nothing that was asked is of any use, and all that is there must go. */
  restart(): void {
    for (const table of ["sf_listings", "sf_placings", "sf_round", "sf_people"]) {
      this.sql.exec(`DELETE FROM ${table}`);
    }
    const spaces = [...this.store.spaces(), ...this.store.schemaSpaces()];
    for (const object of new Set(spaces.map((s) => s.object))) {
      this.lose(object);
      this.store.beginPlacing(object, true);
    }
    this.fill();
  }

  /** A row for every connection that counts and every chosen object. */
  fill(): void {
    this.sql.exec(
      `INSERT OR IGNORE INTO sf_listings (object, slot)
       SELECT o.value, s.value FROM json_each(?) o, json_each(?) s WHERE 1`,
      JSON.stringify(this.store.objects()),
      JSON.stringify(this.counting()),
    );
  }

  // ---- Inside ---------------------------------------------------------------

  private counting(): number[] {
    return this.store.connections().flatMap((c) => (c.counts ? [c.slot] : []));
  }

  /** The connections that count and may be asked now. */
  private ready(): Set<number> {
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

  /** Salesforce answered it: whatever ended it is over. */
  private worked(slot: number): void {
    this.sql.exec(
      "UPDATE sf_links SET until = NULL, tries = 0 WHERE slot = ? AND known = 1",
      slot,
    );
    this.store.setError(slot, null);
  }

  private placings(): Placing[] {
    return this.sql.exec<Placing>("SELECT object, fresh, tried, error FROM sf_placings");
  }

  private lose(object: string): void {
    this.sql.exec(
      `INSERT INTO sf_placings (object, lost) VALUES (?, 1)
       ON CONFLICT (object) DO UPDATE SET lost = 1, lost_tried = NULL`,
      object,
    );
  }
}
