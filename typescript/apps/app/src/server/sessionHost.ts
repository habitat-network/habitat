import { DurableObject } from "cloudflare:workers";
import { OAuthResponseError, type OAuthClient } from "@atproto/oauth-client";
import { DrizzleSessionStore } from "internal/oauthClient";
import { deleteConnectedOrg, getDb } from "@/db";
import { instanceProxy } from "./habitatClient";
import { messageOf } from "./effect/errors";
import {
  HOST_ORIGIN,
  HOST_UNAVAILABLE,
  managerNamespace,
  parseHostName,
  type SessionStatus,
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
  // The session this host is for, read off the name it was addressed by.
  private readonly did: string;
  private readonly manager: string | undefined;
  private client: Promise<OAuthClient>;

  constructor(ctx: DurableObjectState, env: Env) {
    super(ctx, env);
    if (!ctx.id.name) throw new Error("a SessionHost needs a name");
    ({ did: this.did, manager: this.manager } = parseHostName(ctx.id.name));
    this.client = this.newClient();
  }

  // newClient builds the host's one OAuth client. The module is imported
  // here rather than at the top so the Worker entry (which exports this
  // class) doesn't evaluate it until a session is used.
  private async newClient(): Promise<OAuthClient> {
    const { createOAuthClient } = await import("./oauth");
    return createOAuthClient(this.env, this.manager);
  }

  // restore restores the session, refreshing it if it's about to expire. A
  // restore that fails starts the client over: it dedupes restores through a
  // map of pending promises, and a fresh one is the surest way to be rid of
  // one that was left behind.
  private async restore() {
    try {
      return await (await this.client).restore(this.did);
    } catch (err) {
      this.client = this.newClient();
      if (refusedForGood(err)) await this.forget();
      throw err;
    }
  }

  // forget drops the session, which can't be used again. A group's own
  // session is what makes it connected, so the group is disconnected too:
  // there is no credential left for it, and connecting it again is the way
  // back.
  private async forget() {
    const db = getDb(this.env);
    const store = new DrizzleSessionStore(
      db,
      this.env.APP_CREDENTIALS_KEY,
      this.manager ? managerNamespace(this.manager) : undefined,
    );
    await store.del(this.did);
    if (!this.manager) await deleteConnectedOrg(db, this.did);
  }

  // status says whether the session can be restored: its issuer if so, or
  // why not. (A failure is an answer rather than a throw, so it crosses to
  // the caller as plain data.)
  async status(): Promise<SessionStatus> {
    try {
      const session = await this.restore();
      return { issuer: session.serverMetadata?.issuer };
    } catch (err) {
      return { unavailable: messageOf(err) };
    }
  }

  // fetch makes the call the request describes as the session. Its target
  // is a path on the session's server (a request for HOST_ORIGIN) or an
  // absolute URL (a stream's upgrade request), as the OAuth session's own
  // fetchHandler takes.
  async fetch(request: Request): Promise<Response> {
    const url = new URL(request.url);
    const target =
      url.origin === HOST_ORIGIN ? `${url.pathname}${url.search}` : request.url;
    let session;
    try {
      session = await this.restore();
    } catch (err) {
      return new Response(messageOf(err), {
        status: 401,
        headers: { [HOST_UNAVAILABLE]: "1" },
      });
    }
    const headers = new Headers(request.headers);
    headers.delete("content-length");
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
      body: hasBody
        ? (new Uint8Array(await request.arrayBuffer()) as BodyInit)
        : undefined,
    });
  }
}

// refusedForGood reports whether the authorization server refused the
// session's refresh in a way that retrying won't change: a 4xx answer, such
// as invalid_grant (revoked), invalid_client (the app's client_id is gone) or
// invalid_scope (the scopes it was granted are no longer the app's). A 5xx
// or a failure to reach it may pass, so the session is kept.
function refusedForGood(err: unknown): boolean {
  // The client wraps some refusals (invalid_grant) in a TokenRefreshError.
  const refusal =
    err instanceof Error && err.cause instanceof OAuthResponseError
      ? err.cause
      : err;
  return refusal instanceof OAuthResponseError && refusal.status < 500;
}
