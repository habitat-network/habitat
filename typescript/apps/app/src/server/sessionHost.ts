import { DurableObject } from "cloudflare:workers";
import type { OAuthClient, Session, SessionStore } from "@atproto/oauth-client";
import { DrizzleSessionStore } from "internal/oauthClient";
import { deleteConnectedOrg, getDb } from "@/db";
import { instanceProxy } from "./habitatClient";
import { messageOf } from "./effect/errors";
import {
  HOST_ORIGIN,
  HOST_UNAVAILABLE,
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
  private readonly store: CallSessionStore;
  private client: Promise<OAuthClient>;

  constructor(ctx: DurableObjectState, env: Env) {
    super(ctx, env);
    if (!ctx.id.name) throw new Error("a SessionHost needs a name");
    this.did = parseHostName(ctx.id.name);
    this.store = new CallSessionStore(
      new DrizzleSessionStore(getDb(env), env.APP_CREDENTIALS_KEY),
    );
    this.client = this.newClient();
  }

  // newClient builds the host's one OAuth client. The module is imported
  // here rather than at the top so the Worker entry (which exports this
  // class) doesn't evaluate it until a session is used.
  private async newClient(): Promise<OAuthClient> {
    const { createOAuthClient } = await import("./oauth");
    return createOAuthClient(this.env, this.store);
  }

  // restore restores the session, refreshing it if it's about to expire. A
  // restore that fails starts the client over: it dedupes restores through a
  // map of pending promises, and a fresh one is the surest way to be rid of
  // one that was left behind. It also forgets the session: one that can't
  // be restored is no credential, and signing in again is the way back.
  private async restore() {
    try {
      return await (await this.client).restore(this.did);
    } catch (err) {
      this.client = this.newClient();
      console.warn("forgetting a session that failed to restore", {
        did: this.did,
        reason: messageOf(err),
      });
      await this.forget();
      throw err;
    }
  }

  // forget deletes the session's credential. A group's own session is what
  // makes it connected, so the group is disconnected too, as if it had
  // never been connected.
  private async forget() {
    await this.store.del(this.did);
    await deleteConnectedOrg(getDb(this.env), this.did);
  }

  // status says whether the session can be restored: its issuer if so, or
  // why not. (A failure is an answer rather than a throw, so it crosses to
  // the caller as plain data.)
  async status(): Promise<SessionStatus> {
    return this.store.during(async () => {
      try {
        const session = await this.restore();
        return { issuer: session.serverMetadata?.issuer };
      } catch (err) {
        return { unavailable: messageOf(err) };
      }
    });
  }

  // fetch makes the call the request describes as the session. Its target
  // is a path on the session's server (a request for HOST_ORIGIN) or an
  // absolute URL (a stream's upgrade request), as the OAuth session's own
  // fetchHandler takes.
  async fetch(request: Request): Promise<Response> {
    return this.store.during(() => this.call(request));
  }

  private async call(request: Request): Promise<Response> {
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

// CallSessionStore is a host's store of its session. It reads the session
// from D1 once per call rather than each time the OAuth client asks for it:
// restoring the session reads it, and so does every request the session
// makes (to see whether its tokens need refreshing), which made two
// identical D1 reads per call.
//
// The read is kept only while a call is in flight (between during()'s start
// and end, with overlapping calls sharing it), never between calls. Signing
// in again and signing out write D1 from the request's own client, not
// through the host, so a value kept any longer could be a replaced session:
// refreshing its rotated-out refresh token would fail, and the host would
// then delete the new session. Writes go through to D1 and replace the kept
// value; a delete drops it.
export class CallSessionStore implements SessionStore {
  private calls = 0;
  private readonly kept = new Map<string, Promise<Session | undefined>>();

  constructor(private readonly inner: SessionStore) {}

  // during runs one call, keeping what it reads until the last call in
  // flight ends.
  async during<T>(call: () => Promise<T>): Promise<T> {
    this.calls++;
    try {
      return await call();
    } finally {
      if (--this.calls === 0) this.kept.clear();
    }
  }

  get(did: string): Promise<Session | undefined> {
    if (this.calls === 0) return Promise.resolve(this.inner.get(did));
    let read = this.kept.get(did);
    if (!read) {
      read = Promise.resolve(this.inner.get(did));
      this.kept.set(did, read);
      // A failed read isn't kept: the next one tries D1 again.
      read.catch(() => {
        if (this.kept.get(did) === read) this.kept.delete(did);
      });
    }
    return read;
  }

  async set(did: string, session: Session): Promise<void> {
    this.kept.delete(did);
    await this.inner.set(did, session);
    if (this.calls > 0) this.kept.set(did, Promise.resolve(session));
  }

  async del(did: string): Promise<void> {
    this.kept.delete(did);
    try {
      await this.inner.del(did);
    } finally {
      // Drop anything read while the delete was in flight, too.
      this.kept.delete(did);
    }
  }
}
