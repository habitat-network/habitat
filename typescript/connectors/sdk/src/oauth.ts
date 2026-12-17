// Connecting a group: the connector is a plain atproto OAuth client of pear.
// An admin of the group approves it on pear's consent page; the session pear
// issues is the group's, and lives in the group's Durable Object, which alone
// uses (and so refreshes) it. Pending authorizations live in the registry.
//
// Values with a DPoP key (sessions, pending states) cross Durable Object RPC
// and rest in storage as JSON with the key's private JWK in its place, the
// same way internal/oauthClient's Drizzle stores keep them.

import { JoseKey } from "@atproto/jwk-jose";
import {
  buildAtprotoLoopbackClientMetadata,
  type InternalStateData,
  type Key,
  type OAuthClient,
  type OAuthClientMetadataInput,
  type Session,
  type SessionStore,
  type StateStore,
} from "@atproto/oauth-client";
import {
  CALLBACK_PATH,
  CLIENT_METADATA_PATH,
  clientMetadata,
  createOAuthClient,
  trimTrailingSlashes,
} from "internal/oauthClient";
import type { Did } from "./pear.ts";
import { groupStub, registryStub, type ConnectorEnv } from "./group-object.ts";
import type { OAuthConnectorGroup } from "./oauth-group.ts";

/** What a connector that is its own OAuth client of pear needs besides OAuthConnectorEnv. */
export interface OAuthConnectorEnv extends ConnectorEnv {
  GROUP: DurableObjectNamespace<OAuthConnectorGroup>;
  /** pear's origin, e.g. https://pear.habitat.network. */
  PEAR_URL: string;
  /** The connector's own origin; http://127.0.0.1:PORT means a loopback client. */
  CONNECTOR_BASE_URL: string;
}

export { CALLBACK_PATH, CLIENT_METADATA_PATH };

/** What a connector says about itself to pear. */
export interface ConnectorApp {
  /** Shown on pear's consent page (fetched metadata only). */
  name: string;
  /** The full OAuth scope string, `atproto` first. */
  scope: string;
}

/**
 * True when baseUrl is http on a loopback IP: the connector then uses an
 * atproto loopback client_id (`http://localhost?redirect_uri=...&scope=...`),
 * whose metadata pear derives from the id itself instead of fetching it
 * (internal/clientmetadata/localhost.go). Its redirect URI must be on
 * 127.0.0.1 or [::1], any port.
 */
export function isLoopbackBase(baseUrl: string): boolean {
  const u = new URL(baseUrl);
  return u.protocol === "http:" && (u.hostname === "127.0.0.1" || u.hostname === "[::1]");
}

/** The connector's client metadata: loopback in local development, else fetched. */
export function connectorClientMetadata(
  baseUrl: string,
  app: ConnectorApp,
): OAuthClientMetadataInput {
  const origin = trimTrailingSlashes(baseUrl);
  if (isLoopbackBase(origin)) {
    return buildAtprotoLoopbackClientMetadata({
      scope: app.scope,
      redirect_uris: [`${origin}${CALLBACK_PATH}`],
    }) as OAuthClientMetadataInput;
  }
  return clientMetadata({ baseUrl: origin, name: app.name, scope: app.scope });
}

export function connectorOAuthClient(
  env: OAuthConnectorEnv,
  app: ConnectorApp,
  stores: { stateStore: StateStore; sessionStore: SessionStore },
): OAuthClient {
  return createOAuthClient({
    clientMetadata: connectorClientMetadata(env.CONNECTOR_BASE_URL, app),
    // Identities resolve through pear (HabitatIdentityResolver), which knows
    // group did:webs the public network does not.
    habitatUrl: env.PEAR_URL,
    ...stores,
  });
}

// ---- JSON forms of values holding a DPoP key -------------------------------

type WithJwk<T extends { dpopKey: Key }> = Omit<T, "dpopKey"> & {
  dpopJwk: NonNullable<Key["privateJwk"]>;
};

export function storeJson<T extends { dpopKey: Key }>(value: T): string {
  const { dpopKey, ...rest } = value;
  const dpopJwk = dpopKey.privateJwk;
  if (!dpopJwk) throw new Error("DPoP key is not a private key");
  return JSON.stringify({ ...rest, dpopJwk });
}

export async function loadJson<T extends { dpopKey: Key }>(json: string): Promise<T> {
  const { dpopJwk, ...rest } = JSON.parse(json) as WithJwk<T>;
  return { ...rest, dpopKey: await JoseKey.fromJWK(dpopJwk) } as unknown as T;
}

// ---- Stores over Durable Object RPC (used on the Worker side) ---------------

/** Pending authorizations, in the registry. */
export class RegistryStateStore implements StateStore {
  constructor(private readonly env: OAuthConnectorEnv) {}
  private get stub() {
    return registryStub(this.env);
  }
  async get(key: string): Promise<InternalStateData | undefined> {
    const json = await this.stub.stateGet(key);
    return json === null ? undefined : loadJson<InternalStateData>(json);
  }
  async set(key: string, value: InternalStateData): Promise<void> {
    await this.stub.stateSet(key, storeJson(value));
  }
  async del(key: string): Promise<void> {
    await this.stub.stateDel(key);
  }
}

/** Each group's session, in that group's Durable Object. */
export class GroupSessionStore implements SessionStore {
  constructor(private readonly env: OAuthConnectorEnv) {}
  async get(did: string): Promise<Session | undefined> {
    const json = await (this.env.GROUP.get(this.env.GROUP.idFromName(did)) as DurableObjectStub<OAuthConnectorGroup>).sessionGet(did);
    return json === null ? undefined : loadJson<Session>(json);
  }
  async set(did: string, value: Session): Promise<void> {
    await (this.env.GROUP.get(this.env.GROUP.idFromName(did)) as DurableObjectStub<OAuthConnectorGroup>).sessionSet(did, storeJson(value));
  }
  async del(did: string): Promise<void> {
    await (this.env.GROUP.get(this.env.GROUP.idFromName(did)) as DurableObjectStub<OAuthConnectorGroup>).sessionDel(did);
  }
}

function workerClient(env: OAuthConnectorEnv, app: ConnectorApp): OAuthClient {
  return connectorOAuthClient(env, app, {
    stateStore: new RegistryStateStore(env),
    sessionStore: new GroupSessionStore(env),
  });
}

/**
 * pear's group sign-in and create-group pages read login_hint to know which
 * member is signing in. The OAuth client sets it only from the account it
 * resolved (the group, or nothing for a create), so it is added to the URL,
 * as typescript/apps/app's withLoginHint does.
 */
function withLoginHint(url: URL, admin: string | null): URL {
  if (admin) url.searchParams.set("login_hint", admin);
  return url;
}

const text = (status: number, body: string) =>
  new Response(body, { status, headers: { "content-type": "text/plain; charset=utf-8" } });

/** GET /oauth/client-metadata.json (absent for a loopback client). */
export function handleClientMetadata(env: OAuthConnectorEnv, app: ConnectorApp): Response {
  if (isLoopbackBase(env.CONNECTOR_BASE_URL)) {
    return text(404, "loopback client: pear derives the metadata from the client_id");
  }
  return Response.json(connectorClientMetadata(env.CONNECTOR_BASE_URL, app));
}

/**
 * GET /connect?group=<did>&admin=<handle-or-did>: connects a group; the admin
 * approves on pear. GET /connect?create=1&admin=<handle>: creates a group on
 * pear with the admin as its admin and connects it (a test convenience).
 * Answers a redirect to pear's authorize page.
 */
export async function handleConnect(
  request: Request,
  env: OAuthConnectorEnv,
  app: ConnectorApp,
): Promise<Response> {
  const params = new URL(request.url).searchParams;
  const admin = params.get("admin");
  const group = params.get("group");
  const client = workerClient(env, app);
  try {
    let url: URL;
    if (params.get("create")) {
      url = await client.authorize(env.PEAR_URL, { scope: app.scope, prompt: "create" });
    } else if (group) {
      url = await client.authorize(group, { scope: app.scope });
    } else {
      return text(400, "connect needs ?group=<did> or ?create=1");
    }
    return Response.redirect(withLoginHint(url, admin).toString(), 302);
  } catch (err) {
    console.error("connect failed", errorText(err));
    return text(502, `couldn't start authorization at pear: ${errorText(err)}`);
  }
}

/** GET /oauth/callback: finishes authorization and registers the group. */
export async function handleCallback(
  request: Request,
  env: OAuthConnectorEnv,
  app: ConnectorApp,
): Promise<Response> {
  const params = new URL(request.url).searchParams;
  try {
    const { session } = await workerClient(env, app).callback(params);
    const group = session.did as Did;
    await registryStub(env).addGroup(group);
    return Response.json({ group });
  } catch (err) {
    console.error("oauth callback failed", errorText(err));
    return text(400, `authorization failed: ${errorText(err)}`);
  }
}

export function errorText(err: unknown): string {
  if (err instanceof Error) {
    const cause = (err as { cause?: unknown }).cause;
    return cause ? `${err.message} (${errorText(cause)})` : err.message;
  }
  return String(err);
}
