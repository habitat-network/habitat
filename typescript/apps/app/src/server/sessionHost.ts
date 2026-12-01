import { DurableObject } from "cloudflare:workers";
import type { OAuthClient } from "@atproto/oauth-client";
import { instanceProxy } from "./habitatClient";
import {
  HOST_DID,
  HOST_MANAGER,
  HOST_TARGET,
  HOST_UNAVAILABLE,
} from "./sessions";

// SessionHost owns one OAuth session: its client, and every call made as it.
// There is one per session (named by hostName), so the session's refresh
// tokens, which pear rotates, are only ever used from one place and a refresh
// never races another. The Worker side (sessions.ts) sends it each call as a
// request; it restores the session from D1, which refreshes the tokens when
// they're about to expire, and makes the call with it. Signing in
// (authorize/callback) and out (revoke) stay with the request's own client,
// which writes the same D1 rows the host reads.
export class SessionHost extends DurableObject<Env> {
  private client: OAuthClient | undefined;

  // oauth is this host's one client, built on first use.
  private async oauth(manager: string | null): Promise<OAuthClient> {
    if (!this.client) {
      const { createOAuthClient } = await import("./oauth");
      this.client = createOAuthClient(this.env, manager ?? undefined);
    }
    return this.client;
  }

  // restore restores the session, refreshing it if it's about to expire. A
  // restore that fails drops the client: it dedupes restores through a map
  // of pending promises, and a start over is the surest way to be rid of one
  // that was left behind.
  private async restore(did: string, manager: string | null) {
    try {
      return await (await this.oauth(manager)).restore(did);
    } catch (err) {
      this.client = undefined;
      throw err;
    }
  }

  // status says whether the session can be restored: its issuer if so, or
  // why not. (A failure is an answer rather than a throw, so it crosses to
  // the caller as plain data.)
  async status(
    did: string,
    manager: string | null,
  ): Promise<{ issuer?: string } | { unavailable: string }> {
    try {
      const session = await this.restore(did, manager);
      return { issuer: session.serverMetadata?.issuer };
    } catch (err) {
      return { unavailable: describe(err) };
    }
  }

  // fetch makes the call the request describes (its target, method, headers
  // and body) as the session. The target is a path on the session's server,
  // or an absolute URL (a stream's upgrade request), as the OAuth session's
  // own fetchHandler takes.
  async fetch(request: Request): Promise<Response> {
    const target = request.headers.get(HOST_TARGET);
    const did = request.headers.get(HOST_DID);
    if (!target || !did) return new Response("bad request", { status: 400 });
    let session;
    try {
      session = await this.restore(did, request.headers.get(HOST_MANAGER));
    } catch (err) {
      return new Response(describe(err), {
        status: 401,
        headers: { [HOST_UNAVAILABLE]: "1" },
      });
    }
    const headers = new Headers(request.headers);
    for (const name of [
      HOST_TARGET,
      HOST_DID,
      HOST_MANAGER,
      "content-length",
    ]) {
      headers.delete(name);
    }
    // Route network.habitat.* methods to the app's instance when the session
    // signed in somewhere else (see instanceProxy).
    const nsid = /^\/xrpc\/([^/?]+)/.exec(target)?.[1];
    if (nsid && !headers.has("atproto-proxy")) {
      const proxy = instanceProxy(session, this.env, nsid);
      if (proxy) headers.set("atproto-proxy", proxy);
    }

    const hasBody = request.method !== "GET" && request.method !== "HEAD";
    return session.fetchHandler(target, {
      method: request.method,
      // A plain object: the session's fetch takes it as is.
      headers: Object.fromEntries(headers),
      body: hasBody ? ((await bodyOf(request)) as BodyInit) : undefined,
    });
  }
}

// bodyOf reads the request's body as it was sent: text for a JSON or text
// content type, bytes otherwise.
async function bodyOf(request: Request): Promise<string | Uint8Array> {
  const type = request.headers.get("content-type") ?? "";
  return /json|^text\//.test(type)
    ? request.text()
    : new Uint8Array(await request.arrayBuffer());
}

function describe(err: unknown): string {
  const messages: string[] = [];
  for (let e = err, depth = 0; e instanceof Error && depth < 5; depth++) {
    messages.push(e.message);
    e = e.cause;
  }
  return messages.join(": ");
}
