// OAuthConnectorGroup: a ConnectorGroup for a connector that is its own
// OAuth client of pear (a third party's, run anywhere). It keeps the group's
// OAuth session in its own SQLite database, and every pear call for the
// group restores (and if due, refreshes) it here, so pear's rotating refresh
// tokens are only ever used from one place. A connector hosted in an app that
// already holds the group's session subclasses ConnectorGroup instead.

import type { OAuthClient, OAuthSession, Session } from "@atproto/oauth-client";
import { ConnectorGroup } from "./group-object.ts";
import {
  connectorOAuthClient,
  errorText,
  loadJson,
  RegistryStateStore,
  storeJson,
  type ConnectorApp,
  type OAuthConnectorEnv,
} from "./oauth.ts";
import type { FetchHandler } from "./pear.ts";

const SESSION_SCHEMA = `CREATE TABLE IF NOT EXISTS connector_oauth_session (
  did TEXT PRIMARY KEY,
  value TEXT NOT NULL
)`;

/**
 * A connector subclasses it to name itself (`app`, the same name and scope
 * its Worker authorizes with: a refresh must use the client_id the session
 * was issued to) and exports the subclass from its Worker.
 */
export abstract class OAuthConnectorGroup<
  E extends OAuthConnectorEnv = OAuthConnectorEnv,
> extends ConnectorGroup<E> {
  protected abstract readonly app: ConnectorApp;
  private client: OAuthClient | undefined;

  constructor(ctx: DurableObjectState, env: E) {
    super(ctx, env);
    this.ctx.storage.sql.exec(SESSION_SCHEMA);
  }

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

  /** Restores the session for each request; 401 SessionUnavailable when it can't. */
  protected pearFetch(): FetchHandler {
    return async (path, init) => {
      let session: OAuthSession;
      try {
        session = await this.oauthClient().restore(this.did);
      } catch (err) {
        // A fresh client next time: the old one may hold a stuck restore.
        this.client = undefined;
        const message = `group ${this.did}: ${errorText(err)}`;
        return Response.json({ error: "SessionUnavailable", message }, { status: 401 });
      }
      return session.fetchHandler(path, init);
    };
  }
}
