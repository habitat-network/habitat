// What the schedule keeps between ticks: the calls made to Salesforce, what it said of the org's
// limit, whose turn it is, and what the page is told. Beside progress.ts and edits.ts, in the same
// database.
//
// A call is counted before it is sent: were it counted when it is answered, those of a tick that
// died would be forgotten, and the org would lose more of its calls than it was promised.

import type { Sql } from "@habitat-network/connector-sdk";

import { offered, type ObjectSummary } from "./objects.ts";
import type { Usage } from "./source.ts";
import type { SalesforceStore } from "./store.ts";

const SCHEMA = [
  // The calls of PART_MS each. part: when it began, in ms. org: whose they are, '' if not known yet.
  `CREATE TABLE IF NOT EXISTS sf_calls (
    part INTEGER NOT NULL,
    org TEXT NOT NULL,
    kind TEXT NOT NULL,
    calls INTEGER NOT NULL,
    PRIMARY KEY (part, org, kind)
  ) WITHOUT ROWID`,
  // An org's calls by everyone, and its limit, as Salesforce last said.
  `CREATE TABLE IF NOT EXISTS sf_usage (
    org TEXT PRIMARY KEY,
    used INTEGER NOT NULL,
    most INTEGER NOT NULL,
    at INTEGER NOT NULL
  )`,
  // Single values, of which each is explained where it is used.
  `CREATE TABLE IF NOT EXISTS sf_schedule (name TEXT PRIMARY KEY, value TEXT NOT NULL)`,
  // The org's objects, as some of the connections see them. offered: 1 if an admin may choose it.
  `CREATE TABLE IF NOT EXISTS sf_offered (
    name TEXT PRIMARY KEY,
    label TEXT NOT NULL,
    custom INTEGER NOT NULL,
    offered INTEGER NOT NULL
  ) WITHOUT ROWID`,
];

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;
/** Some spaces are given their readers again this often at most. */
const AGAIN_MS = 15 * MINUTE;
/** The part of the org's calls that is ours. The rest is for whatever else the company runs. */
const SHARE = 0.2;
/** How finely calls are counted. By whole hours, an hour of each day would be lost. */
const PART_MS = 10 * MINUTE;
/**
 * The calls of a day are spread over it: at most a twelfth of them in two hours. Made all at once,
 * there would be none for the rest of the day: listings would lose their place, and people what they
 * read, for want of a new listing.
 */
export const PACE_MS = 2 * HOUR;
/**
 * How many calls may be made in an hour before an answer named the limit. Those say whose a
 * connection is, and what its org's name is. By the hour, as the limit is only learned by a call:
 * were none let through for a day, nothing would go on for as long. Even all day long it is less
 * than our share of the smallest limit there is, 15,000.
 */
const UNTIL_KNOWN = 100;
/** Nothing is asked while the whole org has used so much of its calls. */
const ORG_USED = 0.9;

/** Whether the org has used so much of its calls that we stop. */
export const isBusy = ({ used, limit }: Usage): boolean => used >= ORG_USED * limit;

/**
 * What a call is for: polls and checks of what they found; the listings of rounds; fetching the
 * records to place; an admin's choice of objects; or anything else, such as whose a connection is.
 */
export type CallKind = "poll" | "round" | "fetch" | "choice" | "other";

export type Counts = Record<CallKind, number>;

/** The calls made to the chosen org, and what is known of all of its. */
export interface Calls {
  /** In the last 24 hours; in the last one, until the limit is known. */
  day: Counts;
  /** In the last PACE_MS. */
  recent: Counts;
  /** How many we may make in 24 hours. */
  allowed: number;
  /** As Salesforce last said, and when. Undefined before it did. */
  usage?: Usage & { at: number };
}

/** When the last poll was due, and how many calls there were for polls before it. */
interface PollTime {
  due: number;
  calls: number;
}

/** What only the store calls, or tests: not reached by RPC. */
export type AllowanceHooks = "restart" | "learnedOrg" | "saveCounts";

export class SalesforceAllowance {
  private readonly sql: Sql;
  private readonly store: SalesforceStore;

  constructor(sql: Sql, store: SalesforceStore) {
    this.sql = sql;
    this.store = store;
    for (const stmt of SCHEMA) this.sql.exec(stmt);
  }

  private get<T>(name: string): T | undefined {
    const [row] = this.sql.exec<{ value: string }>(
      "SELECT value FROM sf_schedule WHERE name = ?",
      name,
    );
    return row && (JSON.parse(row.value) as T);
  }

  private set(name: string, value: unknown): void {
    if (value === undefined) this.sql.exec("DELETE FROM sf_schedule WHERE name = ?", name);
    else {
      this.sql.exec(
        "INSERT OR REPLACE INTO sf_schedule (name, value) VALUES (?, ?)",
        name,
        JSON.stringify(value),
      );
    }
  }

  // ---- Calls ----------------------------------------------------------------

  /** Also those of which it is not known whose they are; all, while no org is chosen. */
  private since(ms: number): Counts {
    const org = this.store.org() ?? null;
    const rows = this.sql.exec<{ kind: CallKind; n: number }>(
      `SELECT kind, SUM(calls) AS n FROM sf_calls
       WHERE part > ? AND (org IN (?, '') OR ? IS NULL) GROUP BY kind`,
      this.store.now() - ms,
      org,
      org,
    );
    const counts = Object.fromEntries(rows.map((r) => [r.kind, r.n]));
    return { poll: 0, round: 0, fetch: 0, choice: 0, other: 0, ...counts };
  }

  /** Of the org that the connection is to. */
  private orgOf(connection: string): string {
    return this.store.connections().find((c) => c.id === connection)?.org ?? "";
  }

  calls(): Calls {
    const [u] = this.sql.exec<{ used: number; most: number; at: number }>(
      "SELECT used, most, at FROM sf_usage WHERE org = ?",
      this.store.org() ?? "",
    );
    return {
      // A part counts until its end is a day old, so that no 24 hours have more than are allowed.
      day: this.since((u ? DAY : HOUR) + PART_MS),
      recent: this.since(PACE_MS),
      allowed: u ? Math.floor(u.most * SHARE) : UNTIL_KNOWN,
      ...(u ? { usage: { used: u.used, limit: u.most, at: u.at } } : {}),
    };
  }

  /** A call is about to be sent through the connection. */
  callSent(kind: CallKind, connection: string): Calls {
    const now = this.store.now();
    this.sql.exec("DELETE FROM sf_calls WHERE part <= ?", now - DAY - PART_MS);
    this.sql.exec(
      `INSERT INTO sf_calls (part, org, kind, calls) VALUES (?, ?, ?, 1)
       ON CONFLICT (part, org, kind) DO UPDATE SET calls = calls + 1`,
      now - (now % PART_MS),
      this.orgOf(connection),
      kind,
    );
    if (kind === "poll") this.set("pollCalls", this.pollCalls() + 1);
    const calls = this.calls();
    // Not when that was heard: this is a second call, after the one that looked whether it is over.
    if (calls.usage && !isBusy(calls.usage)) this.store.progress.resume("busy");
    return calls;
  }

  /** It was not sent after all: pear refused it. */
  callRefused(kind: CallKind, connection: string): void {
    this.takeBack(kind, this.orgOf(connection));
  }

  private takeBack(kind: CallKind, org: string): void {
    this.sql.exec(
      `UPDATE sf_calls SET calls = calls - 1 WHERE org = ? AND kind = ? AND calls > 0
         AND part = (SELECT MAX(part) FROM sf_calls WHERE org = ? AND kind = ? AND calls > 0)`,
      org,
      kind,
      org,
      kind,
    );
  }

  /** What an answer said of its org. Only the chosen one's limit is ours: undefined for another. */
  sawUsage(connection: string, { used, limit }: Usage): Calls | undefined {
    const org = this.orgOf(connection);
    if (org === "" || limit <= 0) return undefined;
    this.sql.exec(
      "INSERT OR REPLACE INTO sf_usage (org, used, most, at) VALUES (?, ?, ?, ?)",
      org,
      used,
      limit,
      this.store.now(),
    );
    if (org !== this.store.org()) return undefined;
    if (isBusy({ used, limit })) this.store.progress.pause("busy");
    return this.calls();
  }

  // ---- Polls ----------------------------------------------------------------

  /** All calls of polls ever made. */
  private pollCalls(): number {
    return this.get<number>("pollCalls") ?? 0;
  }

  /** Polls or checks had no calls left before they were done, or were done since. */
  setPollsShort(isShort: boolean): void {
    this.set("pollsShort", isShort);
  }

  /**
   * When the last poll was due, and how many calls it and its checks took so far. isShort: they are
   * not done, for want of calls.
   */
  pollTime(): { due: number; took: number; isShort: boolean } | undefined {
    const began = this.store.edits.lastPoll();
    // None since the org was chosen.
    if (began === undefined) return undefined;
    const last = this.get<PollTime>("poll") ?? { due: began, calls: this.pollCalls() };
    return {
      due: last.due,
      took: this.pollCalls() - last.calls,
      isShort: this.get("pollsShort") ?? false,
    };
  }

  /** A poll begins that was due at this time. */
  startPoll(due: number): void {
    this.store.edits.beginPoll();
    this.set("poll", { due, calls: this.pollCalls() } satisfies PollTime);
    this.set("pollWanted", undefined);
  }

  // ---- Wishes, turns and the next tick ----------------------------------------

  /** Someone wants to see what is new: a poll is due, and a round once the last is over. */
  want(): void {
    this.set("pollWanted", true);
    this.set("roundWanted", true);
  }

  wanted(): { poll: boolean; round: boolean } {
    return { poll: this.get("pollWanted") ?? false, round: this.get("roundWanted") ?? false };
  }

  startRound(): void {
    this.store.progress.beginRound();
    this.set("roundWanted", undefined);
  }

  /**
   * A tick with work left queues the next, under a number of its own. The last number alone is
   * good, and once: so of all that wait, one goes on, however many ticks the cron adds. With
   * `queue` false none is good any more.
   */
  numberNext(queue: boolean): number {
    const no = (this.get<number>("lastTick") ?? 0) + 1;
    this.set("lastTick", no);
    this.set("nextTick", queue ? no : undefined);
    return no;
  }

  /** Whether this number is good; from now on it is not. */
  takeTick(no: number): boolean {
    if (this.get<number>("nextTick") !== no) return false;
    this.set("nextTick", undefined);
    return true;
  }

  /**
   * The chosen objects, in the order in which this work is to be done. It begins with the one that
   * the last tick had no time for. isLeft: there was one.
   */
  inTurn(work: string): { objects: string[]; isLeft: boolean } {
    const { from, isLeft } = this.get<{ from: string; isLeft: boolean }>(`turn.${work}`) ?? {
      from: "",
      isLeft: false,
    };
    const objects = this.store.objects();
    const at = Math.max(objects.indexOf(from), 0);
    return { objects: [...objects.slice(at), ...objects.slice(0, at)], isLeft };
  }

  /** The work is to begin with this object the next time. */
  setTurn(work: string, from: string, isLeft: boolean): void {
    this.set(`turn.${work}`, { from, isLeft });
  }

  // ---- Readers --------------------------------------------------------------

  /**
   * Spaces whose readers pear is to be given again, though it should have them: a request that failed
   * here may have reached it later than the one that came after. As many as make it all of them in a
   * day, those first that waited the longest.
   */
  applyAgain(): string[] {
    const now = this.store.now();
    const since = this.get<number>("appliedAgain");
    // Each time it counts them all.
    if (since !== undefined && now >= since && now - since < AGAIN_MS) return [];
    const good = "missing = 0 AND given IS NOT NULL AND version = applied";
    const [{ n } = { n: 0 }] = this.sql.exec<{ n: number }>(
      `SELECT COUNT(*) AS n FROM sf_spaces WHERE ${good}`,
    );
    if (since === undefined || n === 0) {
      this.set("appliedAgain", now);
      return [];
    }
    // The clock may have gone back.
    const passed = Math.min(Math.max(now - since, 0), DAY);
    if (passed === 0) this.set("appliedAgain", now);
    const some = Math.floor((n * passed) / DAY);
    if (some === 0) return [];
    // What is left of the time counts for the next.
    this.set("appliedAgain", Math.round(now - passed + (some * DAY) / n));
    const keys = this.sql
      .exec<{ key: string }>(
        `SELECT key FROM sf_spaces WHERE ${good} ORDER BY again, id LIMIT ?`,
        some,
      )
      .map((s) => s.key);
    this.sql.exec(
      "UPDATE sf_spaces SET again = ? WHERE key IN (SELECT value FROM json_each(?))",
      now,
      JSON.stringify(keys),
    );
    return keys;
  }

  // ---- The org's objects ------------------------------------------------------

  /** Whether the list of objects is to be read: a day after it was, or an hour after that failed. */
  listIsOld(): boolean {
    return this.store.now() >= (this.get<number>("listAgain") ?? 0);
  }

  /**
   * What some connections see; none when nobody answered. `org`: whose objects these are. If another
   * was chosen meanwhile, its own are still to be read.
   */
  saveList(found: ObjectSummary[], org = this.store.org()): void {
    if (org !== this.store.org()) return;
    this.set("listAgain", this.store.now() + (found.length > 0 ? DAY : HOUR));
    if (found.length === 0) return;
    this.sql.exec("DELETE FROM sf_offered");
    this.sql.exec(
      `INSERT OR IGNORE INTO sf_offered (name, label, custom, offered)
       SELECT value ->> 'name', value ->> 'label', value ->> 'custom', value ->> 'offered'
       FROM json_each(?)`,
      JSON.stringify(
        found.map((o) => ({
          name: o.name,
          label: String(o.label ?? o.name),
          custom: o.custom ? 1 : 0,
          offered: offered(o) ? 1 : 0,
        })),
      ),
    );
  }

  /** The org's objects by name, as far as they are known, also those that nobody may choose. */
  list(): { name: string; label: string; custom: boolean; offered: boolean }[] {
    return this.sql
      .exec<{ name: string; label: string; custom: number; offered: number }>(
        "SELECT name, label, custom, offered FROM sf_offered ORDER BY name",
      )
      .map((o) => ({ ...o, custom: o.custom === 1, offered: o.offered === 1 }));
  }

  /** How many records the chosen objects have, as they were counted for that choice. */
  saveCounts(counts: Record<string, number>): void {
    this.set("counts", counts);
  }

  counts(): Record<string, number> {
    return this.get<Record<string, number>>("counts") ?? {};
  }

  // ---- Called by the store ----------------------------------------------------

  /** The call that asked whose a connection is was made to this org. */
  learnedOrg(org: string): void {
    const some = this.sql.exec<{ part: number }>(
      "SELECT part FROM sf_calls WHERE org = '' AND kind = 'other' AND calls > 0 ORDER BY part DESC",
    );
    if (some.length === 0) return;
    this.takeBack("other", "");
    this.sql.exec(
      `INSERT INTO sf_calls (part, org, kind, calls) VALUES (?, ?, 'other', 1)
       ON CONFLICT (part, org, kind) DO UPDATE SET calls = calls + 1`,
      some[0]!.part,
      org,
    );
  }

  /** Another org was chosen. The calls stay, and what each org said of its own: they were made. */
  restart(): void {
    this.sql.exec("DELETE FROM sf_offered");
    this.set("listAgain", undefined);
    this.set("counts", undefined);
  }
}
