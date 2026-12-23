// GroupState: a connector's per-group state in SQLite. The schema is the
// group Durable Object's (`ctx.storage.sql`); tests run it on node:sqlite.
//
// Only plain statements are used: no BEGIN/COMMIT (a Durable Object refuses
// them) and at most a few bound parameters per statement (a Durable Object
// allows 100), so lists of keys go in as one JSON parameter read with
// json_each.

import type { Did } from "./pear.ts";

/** A synchronous SQL executor, like a Durable Object's `sql.exec(...).toArray()`. */
export interface Sql {
  exec<T = Record<string, unknown>>(query: string, ...params: unknown[]): T[];
}

/**
 * The GroupState methods batch runs. A handler that makes many small calls
 * per item runs into the limit on subrequests per invocation (each call to
 * the group's Durable Object is one), so it sends them several at a time.
 */
const BATCHABLE = [
  "getSetting",
  "setSetting",
  "remember",
  "rememberAll",
  "forget",
  "forgetScope",
  "isKnown",
  "keys",
  "beginCrawl",
  "markSeen",
  "forgetGone",
  "endCrawl",
  "acquireLease",
  "releaseLease",
  "dropStaged",
] as const;
type Batchable = (typeof BATCHABLE)[number];

/** One call for batch: the method's name, then its arguments. */
export type StateCall = {
  [M in Batchable]: [method: M, ...args: Parameters<GroupState[M]>];
}[Batchable];

/** What GroupState holds beside a known item, and drops with it (forgetGone, endCrawl). */
export type Bookkeeping =
  | [method: "forget", scope: string, key: string]
  | [method: "setSetting", key: string, value: undefined]
  | [method: "forgetScope", scope: string]
  | [method: "dropStaged", space: string];

/** The source ids whose changed mapping has yet to reach the spaces staged for them. */
export interface OwedRestage {
  ids: string[];
  /** Says which changes this covers, so clearing it keeps any later one. */
  seq: number;
}

/** GroupState's methods as seen across Durable Object RPC. */
export interface AsyncGroupState {
  /** GroupState.batch: several calls as one round trip, results in order. */
  batch(calls: StateCall[]): Promise<unknown[]>;
  getSetting<T>(key: string): Promise<T | undefined>;
  setSetting(key: string, value: unknown): Promise<void>;
  remember(scope: string, key: string): Promise<void>;
  rememberAll(scope: string, keys: string[]): Promise<void>;
  forget(scope: string, key: string): Promise<void>;
  forgetScope(scope: string): Promise<void>;
  isKnown(scope: string, key: string): Promise<boolean>;
  keys(scope: string): Promise<string[]>;
  beginCrawl(scope: string): Promise<string>;
  markSeen(crawlId: string, keys: string[]): Promise<void>;
  finishCrawl(crawlId: string): Promise<string[]>;
  stillGone(crawlId: string, keys: string[]): Promise<string[]>;
  forgetGone(
    crawlId: string,
    deleted: string[],
    also?: Record<string, Bookkeeping[]>,
  ): Promise<string[]>;
  endCrawl(crawlId: string, also?: Bookkeeping[]): Promise<void>;
  nextGeneration(key: string): Promise<number>;
  claimGeneration(key: string, gen: number): Promise<boolean>;
  acquireLease(key: string, holder: string, ttlMs: number): Promise<boolean>;
  releaseLease(key: string, holder: string): Promise<void>;
  setIdentities(map: Record<string, Did>, at?: number): Promise<OwedRestage>;
  addIdentities(links: Record<string, Did>): Promise<OwedRestage>;
  owedRestage(): Promise<OwedRestage>;
  clearRestage(owed: OwedRestage): Promise<void>;
  identities(): Promise<Record<string, Did>>;
  stageReaders(space: string, sourceIds: string[] | "all"): Promise<void>;
  stagedReaders(space: string): Promise<Did[] | undefined>;
  stagedSpaces(sourceIds: string[]): Promise<string[]>;
  dropStaged(space: string): Promise<void>;
}

/**
 * How long a superseded crawl is kept after its last use, for its messages
 * still queued or retried: longer than a queue goes on retrying one.
 */
const SUPERSEDED_KEEP_MS = 24 * 60 * 60 * 1000;

/** The staged source id that stands for every source account. */
const ALL = "*";

const SCHEMA = [
  `CREATE TABLE IF NOT EXISTS connector_settings (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL
  )`,
  // seq orders every remember against crawl starts; updated_at is the
  // wall-clock time, for people.
  `CREATE TABLE IF NOT EXISTS connector_known (
    scope TEXT NOT NULL,
    key TEXT NOT NULL,
    updated_at INTEGER NOT NULL,
    seq INTEGER NOT NULL,
    PRIMARY KEY (scope, key)
  )`,
  `CREATE TABLE IF NOT EXISTS connector_crawls (
    id TEXT PRIMARY KEY,
    scope TEXT NOT NULL,
    -- When the crawl was last used, not when it began: the name is from
    -- before, and databases that exist have it.
    started_at INTEGER NOT NULL,
    start_seq INTEGER NOT NULL,
    superseded INTEGER NOT NULL DEFAULT 0
  )`,
  `CREATE INDEX IF NOT EXISTS connector_crawls_scope ON connector_crawls (scope)`,
  `CREATE TABLE IF NOT EXISTS connector_crawl_seen (
    crawl_id TEXT NOT NULL,
    key TEXT NOT NULL,
    PRIMARY KEY (crawl_id, key)
  )`,
  `CREATE TABLE IF NOT EXISTS connector_generations (
    key TEXT PRIMARY KEY,
    issued INTEGER NOT NULL DEFAULT 0,
    claimed INTEGER NOT NULL DEFAULT 0
  )`,
  // Who holds each lease, and until when (wall-clock ms).
  `CREATE TABLE IF NOT EXISTS connector_leases (
    key TEXT PRIMARY KEY,
    holder TEXT NOT NULL,
    expires_at INTEGER NOT NULL
  )`,
  // Source account id → member DID, as last received.
  `CREATE TABLE IF NOT EXISTS connector_identities (
    source_id TEXT PRIMARY KEY,
    did TEXT NOT NULL
  )`,
  // Source ids whose mapping changed and whose staged spaces may still have
  // the readers from before; seq is of the latest change.
  `CREATE TABLE IF NOT EXISTS connector_owed_restages (
    source_id TEXT PRIMARY KEY,
    seq INTEGER NOT NULL
  )`,
  // Who the source last said may read each space, by source account id,
  // mapped or not; source_id '*' is every source account.
  `CREATE TABLE IF NOT EXISTS connector_staged_spaces (
    space TEXT PRIMARY KEY
  )`,
  `CREATE TABLE IF NOT EXISTS connector_staged_readers (
    space TEXT NOT NULL,
    source_id TEXT NOT NULL,
    PRIMARY KEY (space, source_id)
  )`,
  `CREATE INDEX IF NOT EXISTS connector_staged_by_source
     ON connector_staged_readers (source_id)`,
  `CREATE TABLE IF NOT EXISTS connector_counters (
    name TEXT PRIMARY KEY,
    value INTEGER NOT NULL
  )`,
];

interface CrawlRow {
  id: string;
  scope: string;
  start_seq: number;
  superseded: number;
}

export class GroupState {
  private readonly sql: Sql;
  private readonly now: () => number;

  constructor(sql: Sql, now: () => number = Date.now) {
    this.sql = sql;
    this.now = now;
    for (const stmt of SCHEMA) this.sql.exec(stmt);
  }

  /**
   * Runs the calls in order and returns each one's result: as one call on
   * the group's Durable Object nothing else runs between them. A call that
   * throws stops the batch there; the ones before it stay done.
   */
  batch(calls: StateCall[]): unknown[] {
    return calls.map(([method, ...args]) => {
      if (!BATCHABLE.includes(method)) {
        throw new TypeError(`GroupState.batch can't run ${String(method)}`);
      }
      return (this[method] as (...a: unknown[]) => unknown)(...args);
    });
  }

  getSetting<T>(key: string): T | undefined {
    const rows = this.sql.exec<{ value: string }>(
      "SELECT value FROM connector_settings WHERE key = ?",
      key,
    );
    return rows.length ? (JSON.parse(rows[0]!.value) as T) : undefined;
  }

  setSetting(key: string, value: unknown): void {
    if (value === undefined) {
      this.sql.exec("DELETE FROM connector_settings WHERE key = ?", key);
      return;
    }
    this.sql.exec(
      `INSERT INTO connector_settings (key, value) VALUES (?, ?)
       ON CONFLICT (key) DO UPDATE SET value = excluded.value`,
      key,
      JSON.stringify(value),
    );
  }

  /** Records a known item, as of now. */
  remember(scope: string, key: string): void {
    this.rememberAll(scope, [key]);
  }

  /** Records known items, as of now, in one statement. */
  rememberAll(scope: string, keys: string[]): void {
    if (keys.length === 0) return;
    this.sql.exec(
      `INSERT INTO connector_known (scope, key, updated_at, seq)
       SELECT ?, value, ?, ? FROM json_each(?) WHERE true
       ON CONFLICT (scope, key) DO UPDATE
         SET updated_at = excluded.updated_at, seq = excluded.seq`,
      scope,
      this.now(),
      this.bumpSeq(),
      JSON.stringify(keys),
    );
  }

  forget(scope: string, key: string): void {
    this.sql.exec(
      "DELETE FROM connector_known WHERE scope = ? AND key = ?",
      scope,
      key,
    );
  }

  /**
   * Forgets every item of scope and of its sub-scopes (`scope/...`, say a
   * channel's threads), and drops their crawls, for a container that is
   * gone (a deleted channel's messages). A crawl of them still running then
   * fails its next markSeen and finds the container gone on retry.
   */
  forgetScope(scope: string): void {
    // substr, not LIKE: a scope may hold % or _.
    const inScope = "(scope = ? OR substr(scope, 1, length(?) + 1) = ? || '/')";
    const p = [scope, scope, scope];
    this.sql.exec(`DELETE FROM connector_known WHERE ${inScope}`, ...p);
    this.sql.exec(
      `DELETE FROM connector_crawl_seen
       WHERE crawl_id IN (SELECT id FROM connector_crawls WHERE ${inScope})`,
      ...p,
    );
    this.sql.exec(`DELETE FROM connector_crawls WHERE ${inScope}`, ...p);
  }

  isKnown(scope: string, key: string): boolean {
    return (
      this.sql.exec(
        "SELECT 1 FROM connector_known WHERE scope = ? AND key = ?",
        scope,
        key,
      ).length > 0
    );
  }

  /** The items of scope (not of its sub-scopes), sorted. */
  keys(scope: string): string[] {
    return this.sql
      .exec<{ key: string }>(
        "SELECT key FROM connector_known WHERE scope = ? ORDER BY key",
        scope,
      )
      .map((r) => r.key);
  }

  /** Starts a crawl of scope, superseding any crawl of scope in progress. */
  beginCrawl(scope: string): string {
    this.sql.exec(
      "DELETE FROM connector_crawls WHERE scope = ? AND superseded = 1 AND started_at < ?",
      scope,
      this.now() - SUPERSEDED_KEEP_MS,
    );
    const older = this.sql.exec<{ id: string }>(
      "SELECT id FROM connector_crawls WHERE scope = ? AND superseded = 0",
      scope,
    );
    for (const { id } of older) {
      this.sql.exec(
        "UPDATE connector_crawls SET superseded = 1 WHERE id = ?",
        id,
      );
      this.sql.exec("DELETE FROM connector_crawl_seen WHERE crawl_id = ?", id);
    }
    const id = crypto.randomUUID();
    this.sql.exec(
      `INSERT INTO connector_crawls (id, scope, started_at, start_seq) VALUES (?, ?, ?, ?)`,
      id,
      scope,
      this.now(),
      this.bumpSeq(),
    );
    return id;
  }

  /** Records keys the crawl saw, and remembers them. */
  markSeen(crawlId: string, keys: string[]): void {
    const crawl = this.crawl(crawlId);
    if (!crawl) throw new Error(`unknown crawl ${crawlId}`);
    if (keys.length === 0) return;
    // A superseded crawl still saw that the items exist; it just no longer
    // decides what is gone.
    this.rememberAll(crawl.scope, keys);
    if (crawl.superseded) return;
    this.sql.exec(
      `INSERT INTO connector_crawl_seen (crawl_id, key)
       SELECT ?, value FROM json_each(?) WHERE true
       ON CONFLICT (crawl_id, key) DO NOTHING`,
      crawlId,
      JSON.stringify(keys),
    );
  }

  /**
   * The items of the crawl's scope that it did not see and that were last
   * remembered before it began: gone from the source. Nothing is forgotten
   * yet, so a caller whose deletions fail finds them again on its retry, or
   * a later crawl does: removeGone (crawls.ts) deletes and forgets them. A
   * superseded or unknown crawl returns [].
   */
  finishCrawl(crawlId: string): string[] {
    return this.gone(crawlId);
  }

  /** Which of keys finishCrawl would still return. */
  stillGone(crawlId: string, keys: string[]): string[] {
    return this.gone(crawlId, keys);
  }

  private gone(crawlId: string, among?: string[]): string[] {
    const crawl = this.crawl(crawlId);
    if (!crawl || crawl.superseded) return [];
    return this.sql
      .exec<{ key: string }>(
        `SELECT k.key FROM connector_known k
         WHERE k.scope = ? AND k.seq < ?
           ${among ? "AND k.key IN (SELECT value FROM json_each(?))" : ""}
           AND NOT EXISTS (
             SELECT 1 FROM connector_crawl_seen s WHERE s.crawl_id = ? AND s.key = k.key
           )
         ORDER BY k.key`,
        crawl.scope,
        crawl.start_seq,
        ...(among ? [JSON.stringify(among)] : []),
        crawlId,
      )
      .map((r) => r.key);
  }

  /**
   * Forgets items the crawl found gone, now deleted, and returns them; one
   * remembered again since stays known. `also` is what goes with each item,
   * dropped in the same call and only if the item is, so an item that came
   * back keeps what it has. The crawl goes on. Works for a superseded crawl.
   */
  forgetGone(
    crawlId: string,
    deleted: string[],
    also: Record<string, Bookkeeping[]> = {},
  ): string[] {
    const crawl = this.crawl(crawlId);
    if (!crawl) return [];
    const forgotten = this.sql
      .exec<{ key: string }>(
        `SELECT key FROM connector_known
         WHERE scope = ? AND seq < ? AND key IN (SELECT value FROM json_each(?))
         ORDER BY key`,
        crawl.scope,
        crawl.start_seq,
        JSON.stringify(deleted),
      )
      .map((r) => r.key);
    this.sql.exec(
      `DELETE FROM connector_known
       WHERE scope = ? AND key IN (SELECT value FROM json_each(?))`,
      crawl.scope,
      JSON.stringify(forgotten),
    );
    for (const key of forgotten) this.batch(also[key] ?? []);
    return forgotten;
  }

  /**
   * Ends the crawl: a retry can no longer go on with it. `also` is dropped in
   * the same call, unless a newer crawl of the scope took over: it decides.
   */
  endCrawl(crawlId: string, also: Bookkeeping[] = []): void {
    const crawl = this.crawl(crawlId);
    if (crawl && !crawl.superseded) this.batch(also);
    this.sql.exec("DELETE FROM connector_crawl_seen WHERE crawl_id = ?", crawlId);
    this.sql.exec("DELETE FROM connector_crawls WHERE id = ?", crawlId);
  }

  /** Issues the next generation number for key, starting at 1. */
  nextGeneration(key: string): number {
    this.sql.exec(
      `INSERT INTO connector_generations (key, issued) VALUES (?, 1)
       ON CONFLICT (key) DO UPDATE SET issued = issued + 1`,
      key,
    );
    return this.sql.exec<{ issued: number }>(
      "SELECT issued FROM connector_generations WHERE key = ?",
      key,
    )[0]!.issued;
  }

  /**
   * Claims gen for key: true if no generation as new or newer was claimed,
   * so each generation's result is applied at most once and never after a
   * newer one's.
   */
  claimGeneration(key: string, gen: number): boolean {
    const rows = this.sql.exec<{ issued: number; claimed: number }>(
      "SELECT issued, claimed FROM connector_generations WHERE key = ?",
      key,
    );
    const row = rows[0];
    if (!row || gen > row.issued) {
      throw new RangeError(`generation ${gen} of ${key} was never issued`);
    }
    if (gen <= row.claimed) return false;
    this.sql.exec(
      "UPDATE connector_generations SET claimed = ? WHERE key = ?",
      gen,
      key,
    );
    return true;
  }

  /**
   * Takes the lease on key for holder, for ttlMs: true if nobody else holds
   * it, or their lease expired. Work that must not overlap itself in a group
   * runs under one: a single call, so two callers never both get true. The
   * holder releases it when done; the expiry only frees a lease whose holder
   * died, so ttlMs is longer than the work can run. The holder taking it
   * again extends it.
   */
  acquireLease(key: string, holder: string, ttlMs: number): boolean {
    const now = this.now();
    const held = this.sql.exec<{ holder: string; expires_at: number }>(
      "SELECT holder, expires_at FROM connector_leases WHERE key = ?",
      key,
    )[0];
    if (held && held.holder !== holder && held.expires_at > now) return false;
    this.sql.exec(
      `INSERT INTO connector_leases (key, holder, expires_at) VALUES (?, ?, ?)
       ON CONFLICT (key) DO UPDATE
         SET holder = excluded.holder, expires_at = excluded.expires_at`,
      key,
      holder,
      now + ttlMs,
    );
    return true;
  }

  /** Gives up holder's lease on key; another holder's lease stays. */
  releaseLease(key: string, holder: string): void {
    this.sql.exec("DELETE FROM connector_leases WHERE key = ? AND holder = ?", key, holder);
  }

  /**
   * Replaces the source account → member DID mapping, and returns the source
   * ids owed a restage: those whose DID was added, removed or changed, by
   * this call or by an earlier one not cleared yet (clearRestage). They are
   * stored with the mapping, because a caller that dies before restaging
   * finds nothing changed when it runs again.
   *
   * `at` is when the map was made (ms). A map older than the newest applied
   * changes nothing: a retried message must not bring back a link removed
   * since. Of two made at the same time the later call wins. A map with no
   * time (addIdentities', or a message queued by an older version) is always
   * applied, and the newest time stays as it was.
   */
  setIdentities(map: Record<string, Did>, at?: number): OwedRestage {
    if (at !== undefined) {
      const newest = this.sql.exec<{ value: number }>(
        "SELECT value FROM connector_counters WHERE name = 'identities_at'",
      )[0]?.value;
      if (newest !== undefined && at < newest) return this.owedRestage();
      this.sql.exec(
        `INSERT INTO connector_counters (name, value) VALUES ('identities_at', ?)
         ON CONFLICT (name) DO UPDATE SET value = excluded.value`,
        at,
      );
    }
    const json = JSON.stringify(map);
    const changed = this.sql
      .exec<{ id: string }>(
        `SELECT i.source_id AS id FROM connector_identities i
           WHERE NOT EXISTS (
             SELECT 1 FROM json_each(?) j WHERE j.key = i.source_id AND j.value = i.did
           )
         UNION
         SELECT j.key AS id FROM json_each(?) j
           WHERE NOT EXISTS (
             SELECT 1 FROM connector_identities i
             WHERE i.source_id = j.key AND i.did = j.value
           )
         ORDER BY id`,
        json,
        json,
      )
      .map((r) => r.id);
    if (changed.length === 0) return this.owedRestage();
    this.sql.exec(
      `INSERT INTO connector_owed_restages (source_id, seq)
       SELECT value, ? FROM json_each(?) WHERE true
       ON CONFLICT (source_id) DO UPDATE SET seq = excluded.seq`,
      this.bumpSeq(),
      JSON.stringify(changed),
    );
    this.sql.exec("DELETE FROM connector_identities");
    this.sql.exec(
      `INSERT INTO connector_identities (source_id, did)
       SELECT key, value FROM json_each(?) WHERE true`,
      json,
    );
    return this.owedRestage();
  }

  /**
   * Links the source ids that have no link now, and changes no other; returns
   * what setIdentities does. For a caller whose links come from slow reads: a
   * mapping it read before them may have changed since.
   */
  addIdentities(links: Record<string, Did>): OwedRestage {
    return this.setIdentities({ ...links, ...this.identities() });
  }

  /** The source ids still owed a restage, sorted. */
  owedRestage(): OwedRestage {
    const rows = this.sql.exec<{ source_id: string; seq: number }>(
      "SELECT source_id, seq FROM connector_owed_restages ORDER BY source_id",
    );
    return {
      ids: rows.map((r) => r.source_id),
      seq: rows.reduce((max, r) => Math.max(max, r.seq), 0),
    };
  }

  /** Records that owed was restaged. An id that changed again since stays owed. */
  clearRestage(owed: OwedRestage): void {
    this.sql.exec(
      `DELETE FROM connector_owed_restages
       WHERE seq <= ? AND source_id IN (SELECT value FROM json_each(?))`,
      owed.seq,
      JSON.stringify(owed.ids),
    );
  }

  identities(): Record<string, Did> {
    const rows = this.sql.exec<{ source_id: string; did: Did }>(
      "SELECT source_id, did FROM connector_identities ORDER BY source_id",
    );
    return Object.fromEntries(rows.map((r) => [r.source_id, r.did]));
  }

  /**
   * Records who the source says may read a space, by source account id,
   * whether or not each account is mapped yet; "all" is every source
   * account. Replaces what was staged for the space.
   */
  stageReaders(space: string, sourceIds: string[] | "all"): void {
    this.sql.exec(
      "INSERT INTO connector_staged_spaces (space) VALUES (?) ON CONFLICT DO NOTHING",
      space,
    );
    this.sql.exec(
      "DELETE FROM connector_staged_readers WHERE space = ?",
      space,
    );
    this.sql.exec(
      `INSERT INTO connector_staged_readers (space, source_id)
       SELECT ?, value FROM json_each(?) WHERE true
       ON CONFLICT (space, source_id) DO NOTHING`,
      space,
      JSON.stringify(sourceIds === "all" ? [ALL] : sourceIds),
    );
  }

  /**
   * The member DIDs of the accounts staged for a space, sorted; an account
   * with no mapping gives none. Undefined when nothing was ever staged.
   */
  stagedReaders(space: string): Did[] | undefined {
    const staged = this.sql.exec(
      "SELECT 1 FROM connector_staged_spaces WHERE space = ?",
      space,
    );
    if (staged.length === 0) return undefined;
    return this.sql
      .exec<{ did: Did }>(
        `SELECT DISTINCT i.did FROM connector_identities i
         WHERE EXISTS (
           SELECT 1 FROM connector_staged_readers s
           WHERE s.space = ? AND (s.source_id = i.source_id OR s.source_id = '${ALL}')
         )
         ORDER BY i.did`,
        space,
      )
      .map((r) => r.did);
  }

  /** The spaces any of these source ids is staged in, sorted; includes spaces staged for all. */
  stagedSpaces(sourceIds: string[]): string[] {
    if (sourceIds.length === 0) return [];
    return this.sql
      .exec<{ space: string }>(
        `SELECT DISTINCT space FROM connector_staged_readers
         WHERE source_id = '${ALL}' OR source_id IN (SELECT value FROM json_each(?))
         ORDER BY space`,
        JSON.stringify(sourceIds),
      )
      .map((r) => r.space);
  }

  dropStaged(space: string): void {
    this.sql.exec(
      "DELETE FROM connector_staged_readers WHERE space = ?",
      space,
    );
    this.sql.exec("DELETE FROM connector_staged_spaces WHERE space = ?", space);
  }

  /** The crawl, noting that it is in use (see SUPERSEDED_KEEP_MS). */
  private crawl(id: string): CrawlRow | undefined {
    return this.sql.exec<CrawlRow>(
      `UPDATE connector_crawls SET started_at = ? WHERE id = ?
       RETURNING id, scope, start_seq, superseded`,
      this.now(),
      id,
    )[0];
  }

  /** A logical clock: strictly increasing, unlike wall time in a Worker. */
  private bumpSeq(): number {
    this.sql.exec(
      `INSERT INTO connector_counters (name, value) VALUES ('seq', 1)
       ON CONFLICT (name) DO UPDATE SET value = value + 1`,
    );
    return this.sql.exec<{ value: number }>(
      "SELECT value FROM connector_counters WHERE name = 'seq'",
    )[0]!.value;
  }
}

/** Wraps a GroupState as an AsyncGroupState (tests, and in-process use). */
export function asyncGroupState(state: GroupState): AsyncGroupState {
  return {
    batch: async (calls) => state.batch(calls),
    getSetting: async <T>(key: string) => state.getSetting<T>(key),
    setSetting: async (key, value) => state.setSetting(key, value),
    remember: async (scope, key) => state.remember(scope, key),
    rememberAll: async (scope, keys) => state.rememberAll(scope, keys),
    forget: async (scope, key) => state.forget(scope, key),
    forgetScope: async (scope) => state.forgetScope(scope),
    isKnown: async (scope, key) => state.isKnown(scope, key),
    keys: async (scope) => state.keys(scope),
    beginCrawl: async (scope) => state.beginCrawl(scope),
    markSeen: async (crawlId, keys) => state.markSeen(crawlId, keys),
    finishCrawl: async (crawlId) => state.finishCrawl(crawlId),
    stillGone: async (crawlId, keys) => state.stillGone(crawlId, keys),
    forgetGone: async (crawlId, deleted, also) => state.forgetGone(crawlId, deleted, also),
    endCrawl: async (crawlId, also) => state.endCrawl(crawlId, also),
    nextGeneration: async (key) => state.nextGeneration(key),
    claimGeneration: async (key, gen) => state.claimGeneration(key, gen),
    acquireLease: async (key, holder, ttlMs) => state.acquireLease(key, holder, ttlMs),
    releaseLease: async (key, holder) => state.releaseLease(key, holder),
    setIdentities: async (map, at) => state.setIdentities(map, at),
    addIdentities: async (links) => state.addIdentities(links),
    owedRestage: async () => state.owedRestage(),
    clearRestage: async (owed) => state.clearRestage(owed),
    identities: async () => state.identities(),
    stageReaders: async (space, ids) => state.stageReaders(space, ids),
    stagedReaders: async (space) => state.stagedReaders(space),
    stagedSpaces: async (ids) => state.stagedSpaces(ids),
    dropStaged: async (space) => state.dropStaged(space),
  };
}
