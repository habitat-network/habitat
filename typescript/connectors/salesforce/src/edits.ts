// Edits between rounds: how far each object was polled for changed records, and who is still to be
// asked whether they can read them. Beside progress.ts, in the same database, and like it called by
// SalesforceStore in the same change where the two must not part ways.
//
// A poll goes through one connection, the one that listed the most of the object. So it does not see
// a record that only others can read: that edit waits for the next round. That is the design's
// limit; to poll through everyone would cost as much as a round.
//
// What a poll finds is only what to ask about. It says nothing of who may read the new version: an
// edit often changes that. Every connection that counts is asked, and until each has answered, or
// is given up on, nobody is given the record (store.ts).
//
// Questions are numbered, as answers may come late: from a tick that lost its lease, say. An answer
// is taken only if nothing was learned of the same object through the same connection since it was
// asked for, by a page of a listing, another check, or a change of what it sees. So what a poll took
// from someone is never given back by a page fetched before it, nor the other way round. Whatever is
// not taken is asked again.
//
// SystemModstamp has whole seconds. A record may be edited again in the same second, and then looks
// the same: so an answer about a version says something only once its second is over.

import type { Sql } from "@habitat-network/connector-sdk";

import { bits, type Bits } from "./bits.ts";
import { hasMore, type Describe, type View } from "./objects.ts";
import type { Listed } from "./source.ts";
import type { SalesforceStore } from "./store.ts";

const SCHEMA = [
  // stamp, id: where the next question starts. seen: the latest stamp there was. began: when the first
  // question of this poll was asked, null before it. open: 1 until it was polled to the end, or
  // failed for this time; tries: how often it did; failed: through whom, since it last did not. first:
  // when it was first to be listed. asked: the last question about it, by the count that questions
  // have.
  `CREATE TABLE IF NOT EXISTS sf_polls (
    object TEXT PRIMARY KEY,
    stamp TEXT NOT NULL,
    id TEXT NOT NULL,
    seen TEXT NOT NULL,
    first TEXT NOT NULL,
    began INTEGER,
    open INTEGER NOT NULL DEFAULT 0,
    tries INTEGER NOT NULL DEFAULT 0,
    failed TEXT NOT NULL DEFAULT '',
    asked INTEGER NOT NULL DEFAULT 0,
    error TEXT
  )`,
  // answered: when a connection last answered a poll, of the last one or one before.
  `CREATE TABLE IF NOT EXISTS sf_last_poll (
    id INTEGER PRIMARY KEY,
    started INTEGER NOT NULL,
    answered INTEGER
  )`,
  // All but until are numbers of the count that questions have. heard: when something was last learned
  // of the object through the connection. answered: the last question about edits that it answered;
  // told: when such a question last failed, and until: when the next one may be asked. asked: the last
  // such question.
  `CREATE TABLE IF NOT EXISTS sf_heard (
    object TEXT NOT NULL,
    slot INTEGER NOT NULL,
    heard INTEGER NOT NULL DEFAULT 0,
    answered INTEGER NOT NULL DEFAULT 0,
    told INTEGER NOT NULL DEFAULT 0,
    until INTEGER NOT NULL DEFAULT 0,
    asked INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (object, slot)
  ) WITHOUT ROWID`,
];

const MINUTE = 60_000;
/**
 * A record can be found this long after its stamp, as Salesforce shows it only once the transaction
 * that changed it is over. So a poll starts so long before the last one.
 */
const OVERLAP_MS = 5 * MINUTE;
/**
 * But not longer than this ago, whatever the last stamp was: thousands of records with one stamp
 * would be read again each time until something else changes. Much longer than any difference between
 * our clock and Salesforce's.
 */
const LOOK_BACK_MS = 60 * MINUTE;
/**
 * How old a version must be when it is asked about. One second would do if our clock and
 * Salesforce's were the same.
 */
const SETTLES_MS = 10_000;
/** Connections tried for one object in one poll. */
const MAX_TRIES = 3;
/** Objects in one poll, and lists of ids in one check: Salesforce's limit for queries in a call. */
const PER_CALL = 5;
/** Ids in one query (source.ts). */
export const IDS = 400;
/** Records of an object that are checked at a time. All connections are done with them together. */
const WINDOW = PER_CALL * IDS;
/**
 * A connection for which a check failed is not asked about the object for so long. Longer than a
 * tick: the records that are checked meanwhile are taken from it, rather than wait.
 */
const FAILED_MS = 5 * MINUTE;

const FIRST_ID = "0".repeat(18);
/** A time as Salesforce writes it, so that stamps can be compared as text. */
const stampAt = (ms: number) => new Date(ms).toISOString().replace("Z", "+0000");
const timeOf = (stamp: string) => Date.parse(stamp.replace("+0000", "Z"));

/** Whether a version may yet be changed without its stamp, for one who asked at this time. */
export const isUnsettled = (stamp: string, askedAt: number) =>
  timeOf(stamp) + SETTLES_MS > askedAt;

/** When something was asked: its number, and the time. */
export interface Question {
  no: number;
  at: number;
}

export interface Poll {
  slot: number;
  /** When it is asked. */
  at: number;
  objects: { object: string; since: Listed }[];
}

export interface Check extends Question {
  slot: number;
  /** At most PER_CALL lists of IDS. */
  about: { object: string; ids: string[] }[];
}

/** What only the store and its other parts call, or tests: not reached by RPC. */
export type EditsHooks =
  | "lastPoll"
  | "polledTo"
  | "bestSlot"
  | "isLate"
  | "heard"
  | "unpolledFrom"
  | "fill"
  | "forgetConnection"
  | "forgetObjects"
  | "restart";

interface PollRow {
  object: string;
  stamp: string;
  id: string;
  seen: string;
  began: number | null;
  tries: number;
  failed: Bits;
  asked: number;
}

interface HeardRow {
  slot: number;
  answered: number;
  told: number;
  until: number;
  asked: number;
}

/** What is to be asked of an object through one connection. */
interface Wanted {
  object: string;
  ids: string[];
  /** The last question before this. */
  last: number;
}

export class SalesforceEdits {
  private readonly sql: Sql;
  private readonly store: SalesforceStore;

  constructor(sql: Sql, store: SalesforceStore) {
    this.sql = sql;
    this.store = store;
    for (const stmt of SCHEMA) this.sql.exec(stmt);
  }

  // ---- Questions ------------------------------------------------------------

  /** Call it before asking; the answer is stored with it. */
  question(): Question {
    return { no: this.store.nextNumber("question"), at: this.store.now() };
  }

  /** Whether something was learned since this was asked. Without a question nothing is late. */
  isLate(object: string, slot: number, asked?: Question): boolean {
    if (!asked) return false;
    const [row] = this.sql.exec<{ heard: number }>(
      "SELECT heard FROM sf_heard WHERE object = ? AND slot = ?",
      object,
      slot,
    );
    return !!row && row.heard > asked.no;
  }

  /** Something was learned of the object through the connection: what is on its way is late. */
  heard(object: string, slot: number): void {
    this.set(object, slot, "heard", this.store.nextNumber("question"));
  }

  private set(object: string, slot: number, column: keyof HeardRow | "heard", value: number): void {
    this.sql.exec(
      `INSERT INTO sf_heard (object, slot, ${column}) VALUES (?, ?, ?)
       ON CONFLICT (object, slot) DO UPDATE SET ${column} = excluded.${column}`,
      object,
      slot,
      value,
    );
  }

  // ---- Polls ----------------------------------------------------------------

  /** Every object is to be polled. One that was not polled to its end goes on where it was. */
  beginPoll(): void {
    this.sql.exec("UPDATE sf_polls SET open = 1, tries = 0");
    this.sql.exec(
      `INSERT INTO sf_last_poll (id, started) VALUES (1, ?)
       ON CONFLICT (id) DO UPDATE SET started = excluded.started`,
      this.store.now(),
    );
  }

  /** When the last poll began. */
  lastPoll(): number | undefined {
    return this.sql.exec<{ started: number }>("SELECT started FROM sf_last_poll")[0]?.started;
  }

  /** When a poll was last answered: one may begin and have no calls left to ask with. */
  polledAt(): number | undefined {
    const [row] = this.sql.exec<{ answered: number | null }>("SELECT answered FROM sf_last_poll");
    return row?.answered ?? undefined;
  }

  /** Where the object's next poll starts, or goes on. Undefined before its first listing. */
  polledTo(object: string): Listed | undefined {
    const [row] = this.sql.exec<Listed>("SELECT id, stamp FROM sf_polls WHERE object = ?", object);
    return row;
  }

  /**
   * A new record with this stamp or a later one may be known to nobody but who lists it, as all
   * others listed before it was made. Not one from before the first listing: everyone comes to it.
   */
  unpolledFrom(object: string): string {
    const [row] = this.sql.exec<{ stamp: string }>(
      "SELECT MAX(stamp, first) AS stamp FROM sf_polls WHERE object = ?",
      object,
    );
    return row?.stamp ?? "9";
  }

  /** What failed last, for the page. */
  pollErrors(): { object: string; error: string }[] {
    return this.sql.exec(
      "SELECT object, error FROM sf_polls WHERE error IS NOT NULL ORDER BY object",
    );
  }

  /** Of the connections that see the object and may be asked now, but these: who listed most of it. */
  bestSlot(object: string, but: Bits = ""): number | undefined {
    const ready = this.store.progress.ready();
    const reach = this.store.progress.reach(object);
    return this.viewers(object)
      .filter((slot) => ready.has(slot) && !bits.has(but, slot))
      .sort((a, b) => (reach.get(b) ?? 0) - (reach.get(a) ?? 0) || a - b)[0];
  }

  /**
   * One call's worth for each of up to `most` connections, those objects first that were asked about
   * the longest ago: some may have changes for hundreds of calls. An object whose best connection
   * fails goes to the next best one, from the same place. When a few did, it waits for the next poll, which
   * begins with those that were not tried.
   */
  nextPolls(most: number): Poll[] {
    const open = new Map(
      this.sql
        .exec<PollRow>(
          `SELECT object, stamp, id, seen, began, tries, failed, asked FROM sf_polls
           WHERE open = 1`,
        )
        .map((p) => [p.object, p]),
    );
    const last = (object: string) => open.get(object)?.asked ?? 0;
    const inTurn = [...this.store.objects()].sort((a, b) => last(a) - last(b));
    const calls = new Map<number, Poll["objects"]>();
    for (const object of inTurn) {
      const p = open.get(object);
      if (!p) continue;
      let slot = p.tries < MAX_TRIES ? this.bestSlot(object, p.failed) : undefined;
      if (slot === undefined && p.failed !== "") {
        const anyone = this.bestSlot(object);
        if (anyone === undefined) continue;
        if (p.tries > 0) {
          this.sql.exec("UPDATE sf_polls SET open = 0 WHERE object = ?", object);
          continue;
        }
        this.sql.exec("UPDATE sf_polls SET failed = '' WHERE object = ?", object);
        slot = anyone;
      }
      if (slot === undefined) continue;
      const since = { id: p.id, stamp: p.stamp };
      const own = calls.get(slot) ?? [];
      if (own.length < PER_CALL) calls.set(slot, [...own, { object, since }]);
    }
    const { no, at } = this.question();
    return [...calls].slice(0, most).map(([slot, objects]) => {
      for (const { object } of objects) {
        this.sql.exec("UPDATE sf_polls SET asked = ? WHERE object = ?", no, object);
      }
      return { slot, at, objects };
    });
  }

  /**
   * The records changed `since`, as the connection sees them, asked for at `at`: those of a version
   * we do not know are to be checked. Ignored unless the poll is still where it was asked from.
   */
  polled(
    slot: number,
    object: string,
    since: Listed,
    rows: Listed[],
    done: boolean,
    at: number,
  ): void {
    const [p] = this.sql.exec<PollRow>("SELECT * FROM sf_polls WHERE object = ? AND open = 1", object);
    if (!p || p.id !== since.id || p.stamp !== since.stamp) return;
    this.store.progress.worked(slot);
    this.store.worked(slot);
    this.store.edited(object, rows);
    this.sql.exec("UPDATE sf_last_poll SET answered = ?", this.store.now());
    const last = rows.at(-1);
    const seen = last && last.stamp > p.seen ? last.stamp : p.seen;
    const began = p.began ?? at;
    const next = done ? { id: FIRST_ID, stamp: this.nextStart(seen, began) } : (last ?? since);
    this.sql.exec(
      `UPDATE sf_polls SET stamp = ?, id = ?, seen = ?, began = ?, open = ?, tries = 0,
         failed = CASE WHEN ? THEN '' ELSE failed END, error = NULL WHERE object = ?`,
      next.stamp,
      next.id,
      seen,
      done ? null : began,
      done ? 0 : 1,
      done ? 1 : 0,
      object,
    );
  }

  /** All that the poll found, and all that was about to be shown when it began, is in the next. */
  private nextStart(seen: string, began: number): string {
    const from = Math.min(timeOf(seen), began) - OVERLAP_MS;
    return stampAt(Math.max(from, began - LOOK_BACK_MS));
  }

  /** The object could not be polled through this connection. */
  pollFailed(slot: number, object: string, error: string): void {
    const [p] = this.sql.exec<PollRow>("SELECT * FROM sf_polls WHERE object = ?", object);
    if (!p) return;
    this.sql.exec(
      "UPDATE sf_polls SET failed = ?, tries = tries + 1, error = ? WHERE object = ?",
      bits.add(p.failed, slot),
      error,
      object,
    );
  }

  // ---- Checks ---------------------------------------------------------------

  /**
   * One call's worth of questions about edited records for each of up to `most` connections, those
   * first whose last turn is the longest ago. Records that changed just now are left for later.
   *
   * A connection that cannot be asked, or failed, is not waited for: the records are taken from it,
   * and it reads them again after its next listing. But only once all others have answered, and one
   * of them after it failed: until then it may be that Salesforce answers nobody, which is no reason
   * to take anything from anyone. If need be one is asked again to find out.
   */
  nextChecks(most: number): Check[] {
    const { store } = this;
    const { progress } = store;
    const ready = progress.ready();
    const now = store.now();
    const wanted = new Map<number, Wanted[]>();
    for (const object of store.objects()) {
      const viewers = this.viewers(object);
      if (viewers.length === 0) continue;
      const rows = this.sql.exec<HeardRow>(
        "SELECT slot, answered, told, until, asked FROM sf_heard WHERE object = ?",
        object,
      );
      const heard = new Map(rows.map((h) => [h.slot, h]));
      const able = viewers.filter((s) => ready.has(s) && (heard.get(s)?.until ?? 0) <= now);
      if (able.length === 0) continue;
      const others = viewers.filter((s) => !able.includes(s));
      const since = Math.max(0, ...others.map((s) => heard.get(s)?.told ?? 0));
      const told = Math.max(since, ...others.map((s) => progress.toldAt(s)));
      const isSure = others.length === 0 || able.some((s) => (heard.get(s)?.answered ?? 0) > told);

      const want = (slot: number, ids: string[]) =>
        this.want(wanted, slot, { object, ids, last: heard.get(slot)?.asked ?? 0 });

      for (let again = true; again; ) {
        again = false;
        const waiting = store.waiting(object, WINDOW, stampAt(now - SETTLES_MS));
        const done: string[] = [];
        for (const { asked, ids } of waiting) {
          const left = able.filter((slot) => !bits.has(asked, slot));
          if (left.length === 0) done.push(...ids);
          for (const slot of left) want(slot, ids);
        }
        if (done.length === 0) continue;
        if (isSure) {
          if (store.giveUpOn(object, others, done) > 0) progress.lose(object);
          again = true;
        } else {
          const slot = progress.byTurn(able)[0]!;
          want(slot, done.slice(0, IDS));
        }
      }
    }
    const slots = progress.byTurn([...wanted.keys()]).slice(0, most);
    return slots.map((slot) => {
      progress.tookTurn(slot);
      const question = this.question();
      const about = this.oneCall(wanted.get(slot)!);
      for (const { object } of about) this.set(object, slot, "asked", question.no);
      return { slot, ...question, about };
    });
  }

  private want(wanted: Map<number, Wanted[]>, slot: number, more: Wanted): void {
    const own = wanted.get(slot) ?? [];
    wanted.set(slot, own);
    const same = own.find((w) => w.object === more.object);
    if (same) same.ids = [...new Set([...same.ids, ...more.ids])];
    else own.push(more);
  }

  /**
   * A list of ids of each of five objects, those first that were asked about the longest ago; and more
   * lists of them if there is room. So however many of some there are, all others have their turn.
   */
  private oneCall(all: Wanted[]): Check["about"] {
    const inTurn = [...all].sort((a, b) => a.last - b.last);
    const some = inTurn.slice(0, PER_CALL).map((w) => ({ ...w, lists: 1 }));
    let room = PER_CALL - some.length;
    for (const w of some) {
      const more = Math.min(Math.ceil(w.ids.length / IDS) - 1, room);
      w.lists += more;
      room -= more;
    }
    return some.map(({ object, ids, lists }) => ({ object, ids: ids.slice(0, lists * IDS) }));
  }

  /**
   * What a connection answered to a check: what it sees of the object, or null and perhaps the
   * describe (progress.described), and which of the records it can read. Both are of one call, so the
   * answer is for the view that it has after this. Fields that it gained are left to the next round,
   * which asks all: that it reads the view it had is right still. But when it gained some in this
   * one, and waits for the others with that, this is the newer describe and counts instead.
   */
  checked(
    slot: number,
    object: string,
    asked: Question,
    ids: string[],
    rows: Listed[],
    view: View | null,
    d?: Describe,
  ): void {
    if (this.isLate(object, slot, asked)) return;
    const { store } = this;
    const had = store.views(object).find((v) => bits.has(v.slots, slot));
    if (!had) return;
    store.progress.worked(slot);
    store.worked(slot);
    if (view === null) return store.progress.described(slot, object, null, d);
    const gained = store.progress.gainedBy(object, slot);
    const isNews = gained
      ? JSON.stringify(view) !== JSON.stringify(gained)
      : view.hash !== had.hash && !hasMore(view, had);
    if (isNews) store.progress.described(slot, object, view, d);
    // Only the names of the fields that are not mirrored can differ from what we know.
    else store.setView(slot, object, { ...view, hash: had.hash, fields: had.fields });
    if (store.answered(slot, object, ids, rows, asked.at) > 0) store.progress.lose(object);
    this.heard(object, slot);
    this.set(object, slot, "answered", asked.no);
    this.set(object, slot, "until", 0);
  }

  /** The connection did not answer a check of this object, and is not asked for a while. */
  checkFailed(slot: number, object: string): void {
    this.set(object, slot, "told", this.store.nextNumber("question"));
    this.set(object, slot, "until", this.store.now() + FAILED_MS);
  }

  private viewers(object: string): number[] {
    return this.store.views(object).flatMap((v) => bits.slots(v.slots));
  }

  // ---- Called by the store --------------------------------------------------

  /** Objects that were not listed yet are polled from now on: what changes before, a listing finds. */
  fill(): void {
    const now = this.store.now();
    const from = stampAt(now - OVERLAP_MS);
    this.sql.exec(
      `INSERT OR IGNORE INTO sf_polls (object, stamp, id, seen, first)
       SELECT value, ?, ?, ?, ? FROM json_each(?) WHERE 1`,
      from,
      FIRST_ID,
      from,
      stampAt(now),
      JSON.stringify(this.store.objects()),
    );
  }

  forgetConnection(slot: number): void {
    this.sql.exec("DELETE FROM sf_heard WHERE slot = ?", slot);
  }

  forgetObjects(names: string[]): void {
    const list = JSON.stringify(names);
    for (const table of ["sf_polls", "sf_heard"]) {
      this.sql.exec(
        `DELETE FROM ${table} WHERE object IN (SELECT value FROM json_each(?))`,
        list,
      );
    }
  }

  /** Another org was chosen. sf_heard stays: an answer of the last one may be on its way. */
  restart(): void {
    for (const table of ["sf_polls", "sf_last_poll"]) this.sql.exec(`DELETE FROM ${table}`);
  }
}
