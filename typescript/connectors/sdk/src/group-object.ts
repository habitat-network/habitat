// The Durable Objects a connector runs on.
//
// ConnectorGroup: one per group, named by the group's DID. It keeps the
// group's GroupState in its SQLite database and makes every pear call for
// the group, through whatever holds the group's session (pearFetch). Guarded
// access writes run here too, as one RPC, because guardedAccessPear's
// per-key lock is in memory. Calls to the source go through pear's
// credential store with the connection the group's admin granted.
//
// ConnectorRegistry: a singleton holding the list of connected groups (for
// the cron trigger) and, for a connector with its own OAuth client, pending
// authorizations.

import { DurableObject } from "cloudflare:workers";
import { guardedAccessPear, type AccessPear, type Guard } from "./context.ts";
import {
  ConnectionUnavailable,
  listUsableConnections,
  proxySource,
  sharedWebhookAccount,
  verifySourceWebhook,
  type SourceRequest,
  type SourceResponse,
} from "./credentials.ts";
import {
  createPearApi,
  PearError,
  type Did,
  type FetchHandler,
  type PearApi,
  type RecordKey,
  type RecordPut,
  type ReadRelations,
  type SpaceUri,
} from "./pear.ts";
import { GroupState, type Sql } from "./state.ts";

/** The bindings the SDK's Worker pieces need. */
export interface ConnectorEnv {
  GROUP: DurableObjectNamespace<ConnectorGroup>;
  REGISTRY: DurableObjectNamespace<ConnectorRegistry>;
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
    if (err instanceof ConnectionUnavailable) {
      throw new Error(UNAVAILABLE_TAG + err.message);
    }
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

const UNAVAILABLE_TAG = "ConnectionUnavailable:rpc:";

/** The PearError or ConnectionUnavailable a Durable Object sent over RPC, or err itself. */
export function fromRpcError(err: unknown): unknown {
  if (!(err instanceof Error)) return err;
  const u = err.message.indexOf(UNAVAILABLE_TAG);
  if (u >= 0) return new ConnectionUnavailable(err.message.slice(u + UNAVAILABLE_TAG.length));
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

/**
 * One group's state and pear calls. pearFetch says how to reach pear as the
 * group: a connector with its own OAuth session uses OAuthConnectorGroup
 * (oauth-group.ts); one hosted in an app that already holds the group's
 * session (typescript/apps/app's GroupHost) sends through that.
 */
export abstract class ConnectorGroup<E = unknown> extends DurableObject<E> {
  protected readonly did: Did;
  protected readonly state: GroupState;
  private readonly guarded: AccessPear;

  constructor(ctx: DurableObjectState, env: E) {
    super(ctx, env);
    const did = ctx.id.name;
    if (!did?.startsWith("did:")) {
      throw new Error("a ConnectorGroup is named by its group's DID (idFromName(did))");
    }
    this.did = did as Did;
    this.state = new GroupState(durableSql(this.ctx.storage.sql));
    // Built once, so its per-key lock spans every call this object serves.
    this.guarded = guardedAccessPear(this.lazyPear(), this.asyncState());
  }

  /**
   * Sends one request to pear as the group. A session that can't be used
   * answers 401 SessionUnavailable, as any XRPC error.
   */
  protected abstract pearFetch(): FetchHandler;

  /** pear as the group. */
  protected async pear(): Promise<PearApi> {
    return createPearApi(this.pearFetch(), this.did);
  }

  /** A PearApi whose every call builds the session first. */
  private lazyPear(): PearApi {
    const p = () => this.pear();
    return {
      createClosedSpace: async (t, k) => (await p()).createClosedSpace(t, k),
      createRelationSpace: async (t, k) => (await p()).createRelationSpace(t, k),
      setReadRelations: async (s, r) => (await p()).setReadRelations(s, r),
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
  async createRelationSpace(spaceType: string, skey: string): Promise<SpaceUri> {
    return rpcErrors(async () => (await this.pear()).createRelationSpace(spaceType, skey));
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

  /** setReadRelations on a relationspace, guarded as setMembersGuarded. */
  async setReadRelationsGuarded(
    space: SpaceUri,
    readers: ReadRelations,
    guard?: Guard,
  ): Promise<boolean> {
    return rpcErrors(() => this.guarded.setReadRelations(space, readers, guard));
  }

  /** The group's spaces of one type, as pear lists them (for read-back). */
  async listSpaces(spaceType: string): Promise<SpaceUri[]> {
    return rpcErrors(() => this.listSpacesNow(spaceType));
  }

  private async listSpacesNow(spaceType: string): Promise<SpaceUri[]> {
    const fetchHandler = this.pearFetch();
    const out: SpaceUri[] = [];
    let cursor: string | undefined;
    do {
      const q = new URLSearchParams({ spaceDid: this.did, spaceType, limit: "100" });
      if (cursor) q.set("cursor", cursor);
      const res = await fetchHandler(`/xrpc/com.atproto.space.listSpaces?${q}`, {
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

  // ---- The source, through pear's credential store -------------------------

  /** The connection the group's admin granted this connector (setting `source`). */
  protected sourceConnection(): string {
    const id = this.state.getSetting<{ connection?: string }>("source")?.connection;
    if (!id) throw new ConnectionUnavailable(`group ${this.did} has no source connection set up`);
    return id;
  }

  /** One request to the source, with the connection's credential (added by pear). */
  async sourceRequest(req: SourceRequest): Promise<SourceResponse> {
    return rpcErrors(() => proxySource(this.pearFetch(), this.sourceConnection(), req));
  }

  /**
   * The account by which webhooks of Habitat's shared app reach this group
   * (sharedWebhookAccount), or null: the group's connection signed in
   * through the org's own app, or the source's webhooks name no account.
   */
  async sharedWebhookAccount(): Promise<string | null> {
    return rpcErrors(async () =>
      sharedWebhookAccount(await listUsableConnections(this.pearFetch()), this.sourceConnection()),
    );
  }

  /** Whether pear finds the webhook signed by the group's source. */
  async verifyWebhook(rawBody: string, headers: Record<string, string>): Promise<boolean> {
    return rpcErrors(() =>
      verifySourceWebhook(this.pearFetch(), this.sourceConnection(), rawBody, headers),
    );
  }
}

// ---- Registry ------------------------------------------------------------------

/** Pending authorizations older than this are dropped (as internal/oauthClient's). */
export const STATE_TTL_MS = 60 * 60 * 1000;

export class ConnectorRegistry<E = unknown> extends DurableObject<E> {
  constructor(ctx: DurableObjectState, env: E) {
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
    // The source account each group's connection holds, for the groups that
    // connected through Habitat's shared app, whose webhooks name it.
    sql.exec(`CREATE TABLE IF NOT EXISTS connector_webhook_accounts (
      did TEXT PRIMARY KEY,
      account TEXT NOT NULL
    )`);
    sql.exec(
      "CREATE INDEX IF NOT EXISTS connector_webhook_accounts_account ON connector_webhook_accounts (account)",
    );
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
    this.ctx.storage.sql.exec("DELETE FROM connector_webhook_accounts WHERE did = ?", did);
  }

  /**
   * Records the account by which webhooks of Habitat's shared app reach the
   * group (ConnectorGroup.sharedWebhookAccount); null forgets it.
   */
  setWebhookAccount(did: string, account: string | null): void {
    const sql = this.ctx.storage.sql;
    if (account === null) {
      sql.exec("DELETE FROM connector_webhook_accounts WHERE did = ?", did);
      return;
    }
    sql.exec(
      `INSERT INTO connector_webhook_accounts (did, account) VALUES (?, ?)
       ON CONFLICT (did) DO UPDATE SET account = excluded.account`,
      did,
      account,
    );
  }

  /** The connected groups whose shared-app webhooks name account. */
  groupsForWebhookAccount(account: string): Did[] {
    return this.ctx.storage.sql
      .exec<{ did: string }>(
        `SELECT w.did FROM connector_webhook_accounts w
         JOIN connector_groups g ON g.did = w.did
         WHERE w.account = ? ORDER BY w.did`,
        account,
      )
      .toArray()
      .map((r) => r.did as Did);
  }

  listGroups(): Did[] {
    return this.ctx.storage.sql
      .exec<{ did: string }>("SELECT did FROM connector_groups ORDER BY did")
      .toArray()
      .map((r) => r.did as Did);
  }
}

/** The bindings of a Worker that runs one connector under the SDK's names. */
export function groupStub(env: ConnectorEnv, group: Did) {
  return groupStubIn(env.GROUP, group);
}

export function registryStub(env: ConnectorEnv) {
  return registryStubIn(env.REGISTRY);
}

/** A group's object in a namespace of any binding name (a host app's). */
export function groupStubIn<G extends ConnectorGroup>(groups: DurableObjectNamespace<G>, group: Did) {
  return groups.get(groups.idFromName(group));
}

export function registryStubIn<R extends ConnectorRegistry>(registries: DurableObjectNamespace<R>) {
  return registries.get(registries.idFromName("registry"));
}
