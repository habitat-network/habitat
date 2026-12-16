// The Durable Objects a connector runs on.
//
// ConnectorGroup: one per group, named by the group's DID. It keeps the
// group's GroupState in its SQLite database and the group's OAuth session,
// and makes every pear call for the group, so the session's refresh tokens
// (which pear rotates) are only used from one place: the same shape as
// typescript/apps/app's GroupHost. Guarded access writes run here too, as one
// RPC, because guardedAccessPear's per-key lock is in memory.
//
// ConnectorRegistry: a singleton holding pending OAuth authorizations and the
// list of connected groups (for the cron trigger).

import { DurableObject } from "cloudflare:workers";
import type { OAuthClient, OAuthSession, Session } from "@atproto/oauth-client";
import { guardedAccessPear, type AccessPear, type Guard } from "./context.ts";
import {
  connectorOAuthClient,
  errorText,
  loadJson,
  RegistryStateStore,
  storeJson,
  type ConnectorApp,
} from "./oauth.ts";
import {
  createPearApi,
  PearError,
  type Did,
  type PearApi,
  type RecordKey,
  type RecordPut,
  type SpaceUri,
} from "./pear.ts";
import { GroupState, type Sql } from "./state.ts";
import { verifyHmacSha256 } from "./webhook.ts";

/** The bindings and vars the SDK's Worker pieces need. */
export interface ConnectorEnv {
  GROUP: DurableObjectNamespace<ConnectorGroup>;
  REGISTRY: DurableObjectNamespace<ConnectorRegistry>;
  /** pear's origin, e.g. https://pear.habitat.network. */
  PEAR_URL: string;
  /** The connector's own origin; http://127.0.0.1:PORT means a loopback client. */
  CONNECTOR_BASE_URL: string;
}

/** A Durable Object's SQLite storage as GroupState's Sql. */
export function durableSql(sql: SqlStorage): Sql {
  return {
    exec: <T>(query: string, ...params: unknown[]) =>
      sql.exec(query, ...(params as SqlStorageValue[])).toArray() as T[],
  };
}

/**
 * Durable Object RPC rethrows an error as a plain Error with its message:
 * PearError's class and fields (status, XRPC error name) are lost, and
 * handlers branch on them (say, SpaceNotFound). So the object sends a
 * PearError as a tagged message and the Worker side (worker.ts stubPear)
 * rebuilds it with fromRpcError.
 */
const PEAR_ERROR_TAG = "PearError:rpc:";

async function rpcErrors<T>(f: () => Promise<T>): Promise<T> {
  try {
    return await f();
  } catch (err) {
    if (err instanceof PearError) {
      const detail = err.message.startsWith(`${err.error}: `)
        ? err.message.slice(err.error.length + 2)
        : undefined;
      throw new Error(
        PEAR_ERROR_TAG + JSON.stringify({ status: err.status, error: err.error, detail }),
      );
    }
    throw err;
  }
}

/** The PearError a Durable Object sent over RPC, or err itself. */
export function fromRpcError(err: unknown): unknown {
  if (!(err instanceof Error)) return err;
  const at = err.message.indexOf(PEAR_ERROR_TAG);
  if (at < 0) return err;
  try {
    const { status, error, detail } = JSON.parse(err.message.slice(at + PEAR_ERROR_TAG.length)) as {
      status: number;
      error: string;
      detail?: string;
    };
    return new PearError(status, error, detail);
  } catch {
    return err;
  }
}

const SESSION_SCHEMA = `CREATE TABLE IF NOT EXISTS connector_oauth_session (
  did TEXT PRIMARY KEY,
  value TEXT NOT NULL
)`;

/**
 * One group's state, session and pear calls. A connector subclasses it to
 * name itself (`app`, the same name and scope its Worker authorizes with: a
 * refresh must use the client_id the session was issued to) and exports the
 * subclass from its Worker.
 */
export abstract class ConnectorGroup<
  E extends ConnectorEnv = ConnectorEnv,
> extends DurableObject<E> {
  protected abstract readonly app: ConnectorApp;
  protected readonly did: Did;
  protected readonly state: GroupState;
  private client: OAuthClient | undefined;
  private readonly guarded: AccessPear;

  constructor(ctx: DurableObjectState, env: E) {
    super(ctx, env);
    const did = ctx.id.name;
    if (!did?.startsWith("did:")) {
      throw new Error("a ConnectorGroup is named by its group's DID (idFromName(did))");
    }
    this.did = did as Did;
    this.ctx.storage.sql.exec(SESSION_SCHEMA);
    this.state = new GroupState(durableSql(this.ctx.storage.sql));
    // Built once, so its per-key lock spans every call this object serves.
    this.guarded = guardedAccessPear(this.lazyPear(), this.asyncState());
  }

  // ---- OAuth session --------------------------------------------------------

  /** The group's session as JSON (see oauth.ts storeJson), or null. */
  sessionGet(did: string): string | null {
    this.ownSession(did);
    const rows = this.ctx.storage.sql
      .exec<{ value: string }>("SELECT value FROM connector_oauth_session WHERE did = ?", did)
      .toArray();
    return rows[0]?.value ?? null;
  }

  sessionSet(did: string, json: string): void {
    this.ownSession(did);
    this.ctx.storage.sql.exec(
      `INSERT INTO connector_oauth_session (did, value) VALUES (?, ?)
       ON CONFLICT (did) DO UPDATE SET value = excluded.value`,
      did,
      json,
    );
  }

  sessionDel(did: string): void {
    this.ownSession(did);
    this.ctx.storage.sql.exec("DELETE FROM connector_oauth_session WHERE did = ?", did);
  }

  /** Whether the group has a session (it may still fail to refresh). */
  isConnected(): boolean {
    return this.sessionGet(this.did) !== null;
  }

  private ownSession(did: string): void {
    if (did !== this.did) throw new Error(`the ${this.did} object holds no session for ${did}`);
  }

  private oauthClient(): OAuthClient {
    this.client ??= connectorOAuthClient(this.env, this.app, {
      stateStore: new RegistryStateStore(this.env),
      // Local: the object reads and writes its own row, never over RPC.
      sessionStore: {
        get: async (did) => {
          const json = this.sessionGet(did);
          return json === null ? undefined : loadJson<Session>(json);
        },
        set: async (did, value) => this.sessionSet(did, storeJson(value)),
        del: async (did) => this.sessionDel(did),
      },
    });
    return this.client;
  }

  /** pear as the group, restoring (and if due, refreshing) the session. */
  protected async pear(): Promise<PearApi> {
    const session = await this.session();
    return createPearApi((path, init) => session.fetchHandler(path, init), this.did);
  }

  /** The group's OAuth session; SessionUnavailable when there is none or it can't refresh. */
  private async session(): Promise<OAuthSession> {
    try {
      return await this.oauthClient().restore(this.did);
    } catch (err) {
      // A fresh client next time: the old one may hold a stuck restore.
      this.client = undefined;
      throw new PearError(401, "SessionUnavailable", `group ${this.did}: ${errorText(err)}`);
    }
  }

  /** A PearApi whose every call restores the session first. */
  private lazyPear(): PearApi {
    const p = () => this.pear();
    return {
      createClosedSpace: async (t, k) => (await p()).createClosedSpace(t, k),
      deleteSpace: async (s) => (await p()).deleteSpace(s),
      putRecords: async (s, r) => (await p()).putRecords(s, r),
      deleteRecords: async (s, k) => (await p()).deleteRecords(s, k),
      listMembers: async (s) => (await p()).listMembers(s),
      setMembers: async (s, r) => (await p()).setMembers(s, r),
      listRecords: async (s, c) => (await p()).listRecords(s, c),
    };
  }

  // ---- pear, both lanes ----------------------------------------------------

  async createClosedSpace(spaceType: string, skey: string): Promise<SpaceUri> {
    return rpcErrors(async () => (await this.pear()).createClosedSpace(spaceType, skey));
  }
  async deleteSpace(space: SpaceUri): Promise<void> {
    return rpcErrors(async () => (await this.pear()).deleteSpace(space));
  }
  async putRecords(space: SpaceUri, records: RecordPut[]): Promise<void> {
    return rpcErrors(async () => (await this.pear()).putRecords(space, records));
  }
  async deleteRecords(space: SpaceUri, keys: RecordKey[]): Promise<void> {
    return rpcErrors(async () => (await this.pear()).deleteRecords(space, keys));
  }
  async listMembers(space: SpaceUri): Promise<Did[]> {
    return rpcErrors(async () => (await this.pear()).listMembers(space));
  }
  async listRecords(space: SpaceUri, collection: string): Promise<{ rkey: string; value: unknown }[]> {
    return rpcErrors(async () => (await this.pear()).listRecords(space, collection));
  }

  /**
   * Sets the space's readers; with a guard, only if guard.gen is the newest
   * generation claimed for guard.key (claimed and written as one critical
   * section). False when a newer result was applied first.
   */
  async setMembersGuarded(space: SpaceUri, readers: Did[], guard?: Guard): Promise<boolean> {
    return rpcErrors(() => this.guarded.setMembers(space, readers, guard));
  }

  /** The group's spaces of one type, as pear lists them (for read-back). */
  async listSpaces(spaceType: string): Promise<SpaceUri[]> {
    return rpcErrors(() => this.listSpacesNow(spaceType));
  }

  private async listSpacesNow(spaceType: string): Promise<SpaceUri[]> {
    const pear = await this.session();
    const out: SpaceUri[] = [];
    let cursor: string | undefined;
    do {
      const q = new URLSearchParams({ spaceDid: this.did, spaceType, limit: "100" });
      if (cursor) q.set("cursor", cursor);
      const res = await pear.fetchHandler(`/xrpc/com.atproto.space.listSpaces?${q}`, {
        method: "GET",
      });
      const body = (await res.json().catch(() => ({}))) as {
        spaces?: { space: string }[];
        cursor?: string;
        error?: string;
        message?: string;
      };
      if (!res.ok) throw new PearError(res.status, body.error ?? `HTTP${res.status}`, body.message);
      out.push(...(body.spaces ?? []).map((s) => s.space));
      cursor = body.cursor || undefined;
    } while (cursor);
    return out;
  }

  // ---- GroupState (AsyncGroupState over RPC) --------------------------------

  getSetting(key: string): unknown {
    return this.state.getSetting(key);
  }
  setSetting(key: string, value: unknown): void {
    this.state.setSetting(key, value);
  }
  remember(scope: string, key: string): void {
    this.state.remember(scope, key);
  }
  forget(scope: string, key: string): void {
    this.state.forget(scope, key);
  }
  forgetScope(scope: string): void {
    this.state.forgetScope(scope);
  }
  isKnown(scope: string, key: string): boolean {
    return this.state.isKnown(scope, key);
  }
  beginCrawl(scope: string): string {
    return this.state.beginCrawl(scope);
  }
  markSeen(crawlId: string, keys: string[]): void {
    this.state.markSeen(crawlId, keys);
  }
  finishCrawl(crawlId: string): string[] {
    return this.state.finishCrawl(crawlId);
  }
  nextGeneration(key: string): number {
    return this.state.nextGeneration(key);
  }
  claimGeneration(key: string, gen: number): boolean {
    return this.state.claimGeneration(key, gen);
  }
  setIdentities(map: Record<string, Did>): string[] {
    return this.state.setIdentities(map);
  }
  identities(): Record<string, Did> {
    return this.state.identities();
  }
  stageReaders(space: string, sourceIds: string[] | "all"): void {
    this.state.stageReaders(space, sourceIds);
  }
  /** Null, not undefined, when nothing was staged: RPC-friendly. */
  stagedReaders(space: string): Did[] | null {
    return this.state.stagedReaders(space) ?? null;
  }
  stagedSpaces(sourceIds: string[]): string[] {
    return this.state.stagedSpaces(sourceIds);
  }
  dropStaged(space: string): void {
    this.state.dropStaged(space);
  }

  private asyncState() {
    const s = this.state;
    return {
      getSetting: async <T>(key: string) => s.getSetting<T>(key),
      setSetting: async (key: string, value: unknown) => s.setSetting(key, value),
      remember: async (scope: string, key: string) => s.remember(scope, key),
      forget: async (scope: string, key: string) => s.forget(scope, key),
      forgetScope: async (scope: string) => s.forgetScope(scope),
      isKnown: async (scope: string, key: string) => s.isKnown(scope, key),
      beginCrawl: async (scope: string) => s.beginCrawl(scope),
      markSeen: async (crawlId: string, keys: string[]) => s.markSeen(crawlId, keys),
      finishCrawl: async (crawlId: string) => s.finishCrawl(crawlId),
      nextGeneration: async (key: string) => s.nextGeneration(key),
      claimGeneration: async (key: string, gen: number) => s.claimGeneration(key, gen),
      setIdentities: async (map: Record<string, Did>) => s.setIdentities(map),
      identities: async () => s.identities(),
      stageReaders: async (space: string, ids: string[] | "all") => s.stageReaders(space, ids),
      stagedReaders: async (space: string) => s.stagedReaders(space),
      stagedSpaces: async (ids: string[]) => s.stagedSpaces(ids),
      dropStaged: async (space: string) => s.dropStaged(space),
    };
  }

  // ---- Webhooks --------------------------------------------------------------

  /**
   * The group's webhook secret. By default the `webhookSecret` field of the
   * `source` setting; a connector that keeps it elsewhere overrides this.
   */
  protected webhookSecret(): string | undefined {
    return this.state.getSetting<{ webhookSecret?: string }>("source")?.webhookSecret;
  }

  /** Whether signature (`sha256=<hex>`) signs rawBody under the group's secret. */
  async verifyWebhook(rawBody: string, signature: string | null): Promise<boolean> {
    const secret = this.webhookSecret();
    if (!secret) return false;
    return verifyHmacSha256(secret, rawBody, signature);
  }
}

// ---- Registry ------------------------------------------------------------------

/** Pending authorizations older than this are dropped (as internal/oauthClient's). */
export const STATE_TTL_MS = 60 * 60 * 1000;

export class ConnectorRegistry extends DurableObject<ConnectorEnv> {
  constructor(ctx: DurableObjectState, env: ConnectorEnv) {
    super(ctx, env);
    const sql = this.ctx.storage.sql;
    sql.exec(`CREATE TABLE IF NOT EXISTS connector_oauth_state (
      key TEXT PRIMARY KEY,
      value TEXT NOT NULL,
      expires_at INTEGER NOT NULL
    )`);
    sql.exec(`CREATE TABLE IF NOT EXISTS connector_groups (
      did TEXT PRIMARY KEY,
      connected_at INTEGER NOT NULL
    )`);
  }

  stateGet(key: string): string | null {
    const row = this.ctx.storage.sql
      .exec<{ value: string; expires_at: number }>(
        "SELECT value, expires_at FROM connector_oauth_state WHERE key = ?",
        key,
      )
      .toArray()[0];
    if (!row || row.expires_at < Date.now()) return null;
    return row.value;
  }

  stateSet(key: string, json: string): void {
    const now = Date.now();
    const sql = this.ctx.storage.sql;
    sql.exec("DELETE FROM connector_oauth_state WHERE expires_at < ?", now);
    sql.exec(
      `INSERT INTO connector_oauth_state (key, value, expires_at) VALUES (?, ?, ?)
       ON CONFLICT (key) DO UPDATE SET value = excluded.value, expires_at = excluded.expires_at`,
      key,
      json,
      now + STATE_TTL_MS,
    );
  }

  stateDel(key: string): void {
    this.ctx.storage.sql.exec("DELETE FROM connector_oauth_state WHERE key = ?", key);
  }

  addGroup(did: string): void {
    this.ctx.storage.sql.exec(
      `INSERT INTO connector_groups (did, connected_at) VALUES (?, ?)
       ON CONFLICT (did) DO NOTHING`,
      did,
      Date.now(),
    );
  }

  hasGroup(did: string): boolean {
    return (
      this.ctx.storage.sql
        .exec("SELECT 1 FROM connector_groups WHERE did = ?", did)
        .toArray().length > 0
    );
  }

  removeGroup(did: string): void {
    this.ctx.storage.sql.exec("DELETE FROM connector_groups WHERE did = ?", did);
  }

  listGroups(): Did[] {
    return this.ctx.storage.sql
      .exec<{ did: string }>("SELECT did FROM connector_groups ORDER BY did")
      .toArray()
      .map((r) => r.did as Did);
  }
}

