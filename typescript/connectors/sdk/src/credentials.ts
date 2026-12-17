// The connector's way to its source: through pear's credential store
// (network.habitat.credential.*), as the group. The connector names a
// connection the group's session may use: its credential scope grants the
// provider, and the roles of the admin who authorized it still allow it.
// Pear adds the credential, so the connector never holds a source token or
// signing secret. See docs/superpowers/specs/2026-12-15-external-connectors-design.md,
// "Source credentials".

import { PearError, type FetchHandler } from "./pear.ts";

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
}

/** The same request as plain data, for Durable Object RPC. */
export interface SourceRequest {
  path: string;
  method: string;
  headers: Record<string, string>;
  body?: string;
}

/** The source's answer as plain data, for Durable Object RPC. */
export interface SourceResponse {
  status: number;
  headers: [string, string][];
  body: string;
}

/**
 * Pear refused the use: the connection is missing, not active (it needs the
 * admin to reconnect it), or outside what the group's session or its
 * authorizer's roles allow. Retrying later is right:
 * an admin can fix any of these.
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
  const out = await call<{ status: number; headers: { name: string; value: string }[]; body: string }>(
    pear,
    "network.habitat.credential.proxy",
    {
      connection,
      method: req.method,
      path: req.path,
      headers: headerList(req.headers),
      ...(req.body !== undefined ? { body: req.body } : {}),
    },
  );
  return {
    status: out.status,
    headers: out.headers.map((h) => [h.name, h.value]),
    body: out.body,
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
    });
    // A Response may not carry a body with these statuses.
    const empty = res.status === 204 || res.status === 304;
    return new Response(empty ? null : res.body, { status: res.status, headers: res.headers });
  };
}
