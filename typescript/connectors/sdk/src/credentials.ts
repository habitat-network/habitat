// The connector's way to its source: through pear's credential store
// (network.habitat.credential.*), as the group. The connector names a
// connection the group's session may use: its credential scope grants the
// provider, and the roles of the admin who authorized it still allow it.
// Pear adds the credential, so the connector never holds a source token or
// signing secret. See docs/superpowers/specs/2026-12-15-external-connectors-design.md,
// "Source credentials".

import { PearError, type Did, type FetchHandler } from "./pear.ts";

/**
 * A request to the source, by path on the connection's host. Responses are
 * ordinary Responses (status, headers, body), so source clients treat a 429
 * and its Retry-After as they would talking to the source directly.
 */
export type SourceFetch = (path: string, init?: SourceRequestInit) => Promise<Response>;

export interface SourceRequestInit {
  method?: string;
  headers?: Record<string, string>;
  body?: string;
  /** Return the response body as bytes (pear sends it as base64), not text. */
  binary?: boolean;
}

/** The same request as plain data, for Durable Object RPC. */
export interface SourceRequest {
  path: string;
  method: string;
  headers: Record<string, string>;
  body?: string;
  binary?: boolean;
}

/** The source's answer as plain data, for Durable Object RPC. */
export interface SourceResponse {
  status: number;
  headers: [string, string][];
  body: string;
  /** "base64" when body is a binary response, base64-encoded; absent for text. */
  encoding?: "base64";
}

/**
 * Pear refused the use: the connection is missing, not active (it needs the
 * admin to reconnect it), no longer shared, or not one the group's session
 * may use though it may use others. Retrying later is right: an admin can fix
 * any of these. A session that may use none of the provider's connections is
 * a PearError "NotAuthorized" instead, which says nothing about this one.
 */
export class ConnectionUnavailable extends Error {
  constructor(message: string) {
    super(message);
    this.name = "ConnectionUnavailable";
  }
}

async function call<T>(pear: FetchHandler, nsid: string, input: unknown): Promise<T> {
  const res = await pear(`/xrpc/${nsid}`, {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify(input),
  });
  const text = await res.text();
  let body: { error?: string; message?: string } & Record<string, unknown> = {};
  try {
    body = text ? (JSON.parse(text) as typeof body) : {};
  } catch {
    // A non-JSON answer is reported by status below.
  }
  if (!res.ok) {
    if (body.error === "ConnectionUnavailable") {
      throw new ConnectionUnavailable(body.message ?? "connection unavailable");
    }
    throw new PearError(res.status, body.error ?? `HTTP${res.status}`, body.message);
  }
  return body as T;
}

const headerList = (headers: Record<string, string>) =>
  Object.entries(headers).map(([name, value]) => ({ name, value }));

/** Sends req to the source through pear's proxy, with the connection's credential. */
export async function proxySource(
  pear: FetchHandler,
  connection: string,
  req: SourceRequest,
): Promise<SourceResponse> {
  const out = await call<{
    status: number;
    headers: { name: string; value: string }[];
    body: string;
    encoding?: "text" | "base64";
  }>(
    pear,
    "network.habitat.credential.proxy",
    {
      connection,
      method: req.method,
      path: req.path,
      headers: headerList(req.headers),
      ...(req.body !== undefined ? { body: req.body } : {}),
      ...(req.binary ? { responseEncoding: "base64" } : {}),
    },
  );
  return {
    status: out.status,
    headers: out.headers.map((h) => [h.name, h.value]),
    body: out.body,
    ...(out.encoding === "base64" ? { encoding: "base64" as const } : {}),
  };
}

/** Whether pear finds the webhook signed by the connection's source. */
export async function verifySourceWebhook(
  pear: FetchHandler,
  connection: string,
  rawBody: string,
  headers: Record<string, string>,
): Promise<boolean> {
  const out = await call<{ valid: boolean }>(pear, "network.habitat.credential.verifyWebhook", {
    connection,
    body: rawBody,
    headers: headerList(headers),
  });
  return out.valid === true;
}

/** A SourceFetch over a function that sends one SourceRequest. */
export function sourceFetch(send: (req: SourceRequest) => Promise<SourceResponse>): SourceFetch {
  return async (path, init = {}) => {
    const res = await send({
      path,
      method: init.method ?? "GET",
      headers: init.headers ?? {},
      ...(init.body !== undefined ? { body: init.body } : {}),
      ...(init.binary ? { binary: true } : {}),
    });
    // A Response may not carry a body with these statuses.
    const empty = res.status === 204 || res.status === 304;
    const body = res.encoding === "base64" ? Uint8Array.from(atob(res.body), (c) => c.charCodeAt(0)) : res.body;
    return new Response(empty ? null : body, { status: res.status, headers: res.headers });
  };
}

/**
 * A connection the group's session may use, as listUsable answers it.
 * `member` and `account` are on a member's connection its member shared
 * with the org's connectors.
 */
export interface UsableConnection {
  id: string;
  provider: string;
  name?: string;
  status?: string;
  /** What the group's session may do with it: proxy, token, verify. */
  actions?: string[];
  /** The member whose connection it is, when a member shared it. */
  member?: Did;
  /** The vendor account it signed in as, when the provider reports one. */
  account?: string;
  /** The source's ID for its account, as the source's webhooks name it. */
  webhookAccount?: string;
  /** It signed in through Habitat's own app, which every org shares. */
  habitatApp?: boolean;
}

/** The connections in a listUsable answer, read defensively. */
export function parseUsableConnections(body: unknown): UsableConnection[] {
  const list = (body as { connections?: unknown } | undefined)?.connections;
  if (!Array.isArray(list)) return [];
  const out: UsableConnection[] = [];
  for (const c of list as Record<string, unknown>[]) {
    if (typeof c?.id !== "string" || typeof c.provider !== "string") continue;
    out.push({
      id: c.id,
      provider: c.provider,
      ...(typeof c.name === "string" ? { name: c.name } : {}),
      ...(typeof c.status === "string" ? { status: c.status } : {}),
      ...(Array.isArray(c.actions)
        ? { actions: c.actions.filter((a): a is string => typeof a === "string") }
        : {}),
      ...(typeof c.member === "string" && c.member.startsWith("did:")
        ? { member: c.member as Did }
        : {}),
      ...(typeof c.account === "string" ? { account: c.account } : {}),
      ...(typeof c.webhookAccount === "string" ? { webhookAccount: c.webhookAccount } : {}),
      ...(c.habitatApp === true ? { habitatApp: true } : {}),
    });
  }
  return out;
}

/**
 * The group's connections its session may use (network.habitat.credential.listUsable).
 * Name the provider to read an empty answer as "there are none": a session
 * that may use none of the provider's, as when its authorizer lost the role,
 * is then a PearError "NotAuthorized". Without one it answers empty too.
 */
export async function listUsableConnections(
  pear: FetchHandler,
  provider?: string,
): Promise<UsableConnection[]> {
  const query = provider ? `?provider=${encodeURIComponent(provider)}` : "";
  const res = await pear(`/xrpc/network.habitat.credential.listUsable${query}`, { method: "GET" });
  const text = await res.text();
  let body: { error?: string; message?: string } & Record<string, unknown> = {};
  try {
    body = text ? (JSON.parse(text) as typeof body) : {};
  } catch {
    // A non-JSON answer is reported by status below.
  }
  if (!res.ok) throw new PearError(res.status, body.error ?? `HTTP${res.status}`, body.message);
  return parseUsableConnections(body);
}

/**
 * The account by which webhooks of Habitat's shared app reach a group that
 * uses `connection`: the connection's webhook account, when it signed in
 * through Habitat's app. Null otherwise: an org's own app sends its
 * webhooks to the group's own URL.
 */
export function sharedWebhookAccount(
  connections: UsableConnection[],
  connection: string,
): string | null {
  const c = connections.find((c) => c.id === connection);
  return c?.habitatApp && c.webhookAccount ? c.webhookAccount : null;
}
