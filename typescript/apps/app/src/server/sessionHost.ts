import { DurableObject } from "cloudflare:workers";
import type { OAuthClient } from "@atproto/oauth-client";
import { instanceProxy } from "./habitatClient";
import { HOST_TARGET, HOST_UNAVAILABLE, parseHostName } from "./sessions";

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
      throw err;
    }
  }

  // status says whether the session can be restored: its issuer if so, or
  // why not. (A failure is an answer rather than a throw, so it crosses to
  // the caller as plain data.)
  async status(): Promise<{ issuer?: string } | { unavailable: string }> {
    try {
      const session = await this.restore();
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
    if (!target) return new Response("bad request", { status: 400 });
    let session;
    try {
      session = await this.restore();
    } catch (err) {
      return new Response(describe(err), {
        status: 401,
        headers: { [HOST_UNAVAILABLE]: "1" },
      });
    }
    const headers = new Headers(request.headers);
    for (const name of [HOST_TARGET, "content-length"]) headers.delete(name);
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
