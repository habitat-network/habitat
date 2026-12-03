import { env as workerEnv } from "cloudflare:workers";
import {
  LexValidationError,
  xrpc as lexXrpc,
  XrpcError,
  type Agent,
  type LexValue,
  type Main,
  type Procedure,
  type Query,
  type XrpcOptions,
  type XrpcResponse,
} from "@atproto/lex";
import type { OAuthClient } from "@atproto/oauth-client";
import { Context, Effect, Layer, Predicate } from "effect";
import { getDb, isConnected, type Db } from "@/db";
import { createOAuthClient } from "@/server/oauth";
import {
  sessionAgent,
  SessionUnavailable,
  type SessionAgent,
} from "@/server/sessions";
import { HabitatError, messageOf, SessionExpired } from "./errors";

export { messageOf };

// The services every server-side Effect in the app can ask for. AppEnv and
// Database are built once per isolate from the Worker's bindings; OAuth and
// Habitat once per request, as is anything else request-scoped (the session
// cookie, the signed-in member). ./layers.ts composes them.

// AppEnv is the Worker's bindings and vars.
export class AppEnv extends Context.Service<AppEnv, Env>()("app/AppEnv") {
  static readonly layer = Layer.succeed(AppEnv, workerEnv);
}

// Database is the app's D1 database through drizzle.
export class Database extends Context.Service<Database, Db>()("app/Database") {
  static readonly layer = Layer.effect(
    Database,
    Effect.gen(function* () {
      return getDb(yield* AppEnv);
    }),
  );
}

// OAuth is the app's atproto OAuth client of the Habitat instance, for
// signing in and out and for resolving identities the way sign-in does.
// Calls made as a signed-in session go through its SessionHost instead (see
// Habitat). It is request-scoped (see RequestLayer in ./layers.ts), and its
// client is only built when something uses it.
export interface OAuthService {
  readonly authorize: OAuthClient["authorize"];
  readonly callback: OAuthClient["callback"];
  readonly revoke: OAuthClient["revoke"];
  // identityResolver resolves a handle or DID the way sign-in does, so the
  // test bed's direct resolution (APP_HANDLE_RESOLVER) applies everywhere.
  readonly identityResolver: OAuthClient["identityResolver"];
  // forMember is the client whose sessions are the group sessions member
  // approved (see createOAuthClient), for finishing or revoking one.
  readonly forMember: (
    member: string,
  ) => Pick<OAuthClient, "callback" | "revoke">;
}

export class OAuth extends Context.Service<OAuth, OAuthService>()("app/OAuth") {
  static readonly layer = Layer.effect(
    OAuth,
    Effect.gen(function* () {
      const env = yield* AppEnv;
      let client: OAuthClient | undefined;
      const get = () => (client ??= createOAuthClient(env));
      return OAuth.of({
        authorize: (...args) => get().authorize(...args),
        callback: (...args) => get().callback(...args),
        revoke: (...args) => get().revoke(...args),
        get identityResolver() {
          return get().identityResolver;
        },
        forMember: (member) => createOAuthClient(env, member),
      });
    }),
  );
}

// CallOptions tune one call to the Habitat instance.
export interface CallOptions {
  // proxy names the DID whose `#atgrp` service should handle the call
  // (sent as Atproto-Proxy). org.atgrp.* and other
  // management-plane methods are served by the group's own Habitat
  // instance, which a member's session doesn't necessarily talk to directly.
  readonly proxy?: string;
}

// ActingMember is the member the app acts for: the signed-in member in a
// request, or whoever a Durable Object's background work runs as. It decides
// which session a call as a group goes through (see makeHabitat). did is
// read at each call, so a sign-in mid-request takes effect at once.
export class ActingMember extends Context.Service<
  ActingMember,
  { readonly did: () => string | undefined }
>()("app/ActingMember") {
  // as acts for member.
  static readonly as = (member: string) =>
    Layer.succeed(ActingMember, ActingMember.of({ did: () => member }));
}

// Habitat makes calls to the Habitat instance as a specific DID: the acting
// member themselves, or a group, which is always called through the session
// the acting member approved when they connected it. It is the app's one XRPC client: every failure is typed at the
// source, SessionExpired when pear no longer accepts the session,
// HabitatError (with the HTTP status and XRPC error name) for anything else.
export interface HabitatService {
  // session is the agent that calls as the DID.
  readonly session: (did: string) => SessionAgent;
  // status checks the app holds a usable session for the DID, answering with
  // the authorization server it signed in at, or failing with SessionExpired.
  readonly status: (
    did: string,
  ) => Effect.Effect<{ issuer?: string }, SessionExpired>;
  // xrpc is @atproto/lex's typed xrpc() as the DID. It answers with the
  // response body, already decoded against the method's output schema.
  readonly xrpc: <const M extends Query | Procedure>(
    did: string,
    method: Main<M>,
    options?: XrpcOptions<M>,
    call?: CallOptions,
  ) => Effect.Effect<XrpcResponse<M>["body"], HabitatError | SessionExpired>;
  // call is an untyped call by NSID, for methods whose lexicon the api
  // package doesn't generate a schema for, or whose body the app reads
  // loosely on purpose. GET payloads become query parameters.
  readonly call: <T>(
    did: string,
    nsid: string,
    method: "GET" | "POST",
    payload: Record<string, unknown>,
    call?: CallOptions,
  ) => Effect.Effect<T, HabitatError | SessionExpired>;
  // uploadBlob uploads raw bytes to the DID's own repo.
  readonly uploadBlob: (
    did: string,
    bytes: Uint8Array,
    mimeType: string,
  ) => Effect.Effect<
    { blob: LexValue; cid: string },
    HabitatError | SessionExpired
  >;
  // getBlob reads a blob from a space repo, as the DID.
  readonly getBlob: (
    did: string,
    space: string,
    repo: string,
    cid: string,
  ) => Effect.Effect<Uint8Array, HabitatError | SessionExpired>;
}

export class Habitat extends Context.Service<Habitat, HabitatService>()(
  "app/Habitat",
) {
  static readonly layer = Layer.effect(
    Habitat,
    Effect.gen(function* () {
      return makeHabitat(
        yield* AppEnv,
        yield* Database,
        (yield* ActingMember).did,
      );
    }),
  );
}

// makeHabitat builds the service from the Worker's bindings. Its calls are
// made by the SessionHosts of the sessions they're made as (see sessions.ts).
// A call as a group the acting member has connected goes through the session
// of the group they approved: that is the app's one way of calling as a
// group, so pear checks every such call against the roles of the member it's
// made for. Any other call is made with did's own session (the acting member
// themselves, mostly). A group the member hasn't connected has no session
// of its own, so a call as it fails SessionExpired.
export function makeHabitat(
  env: Env,
  db: Db,
  actingMember: () => string | undefined,
): HabitatService {
  // Whether the member has connected a group, read once per DID: the
  // service lives for one request or one background run.
  const connections = new Map<string, Promise<boolean>>();
  const connectedAs = (did: string, member: string) => {
    const key = `${member}|${did}`;
    let found = connections.get(key);
    if (!found) {
      found = isConnected(db, did, member);
      connections.set(key, found);
    }
    return found;
  };
  const session = (did: string) => {
    const member = actingMember();
    if (!member || member === did) return sessionAgent(env, did);
    return sessionAgent(
      env,
      did,
      connectedAs(did, member).then((c) => (c ? member : undefined)),
    );
  };

  const status = Effect.fn("Habitat.status")(function* (did: string) {
    const res = yield* Effect.promise(() => session(did).status());
    if ("unavailable" in res) {
      return yield* new SessionExpired({
        did,
        message: `restoring the OAuth session for ${did} failed: ${res.unavailable}`,
      });
    }
    return res;
  });

  const xrpc = <const M extends Query | Procedure>(
    did: string,
    method: Main<M>,
    options?: XrpcOptions<M>,
    call?: CallOptions,
  ) =>
    Effect.gen(function* () {
      const agent: Agent = session(did);
      const nsid = methodNsid(method);
      const opts = withProxy(
        options ?? {},
        call?.proxy ? `${call.proxy}#atgrp` : undefined,
      ) as XrpcOptions<M>;
      const res = yield* Effect.tryPromise({
        try: () => lexXrpc(agent, method, opts),
        catch: (cause) => toHabitatError(did, nsid, cause, !!call?.proxy),
      });
      return res.body;
    }).pipe(
      Effect.withSpan("Habitat.xrpc", {
        attributes: { did, nsid: methodNsid(method) },
      }),
    );

  // fetchXrpc sends one raw request through the DID's session and fails with
  // the typed error for any non-2xx response.
  const fetchXrpc = (
    did: string,
    nsid: string,
    init: { method: "GET" | "POST"; query?: URLSearchParams; body?: BodyInit },
    headers: Record<string, string>,
    call?: CallOptions,
  ) =>
    Effect.gen(function* () {
      const agent = session(did);
      if (call?.proxy) headers["atproto-proxy"] = `${call.proxy}#atgrp`;
      const path = `/xrpc/${nsid}${init.query ? `?${init.query}` : ""}`;
      const res = yield* Effect.tryPromise({
        try: () =>
          agent.fetchHandler(path, {
            method: init.method,
            body: init.body,
            headers,
          }),
        catch: (cause) => toHabitatError(did, nsid, cause, !!call?.proxy),
      });
      if (!res.ok) {
        const text = yield* Effect.promise(() => res.text());
        return yield* failure(did, nsid, res.status, text, !!call?.proxy);
      }
      return res;
    });

  const callNsid = <T>(
    did: string,
    nsid: string,
    method: "GET" | "POST",
    payload: Record<string, unknown>,
    call?: CallOptions,
  ) =>
    Effect.gen(function* () {
      let query: URLSearchParams | undefined;
      let body: string | undefined;
      const headers: Record<string, string> = {};
      if (method === "GET") {
        query = new URLSearchParams();
        for (const [k, v] of Object.entries(payload)) {
          if (v !== undefined && v !== null) query.set(k, String(v));
        }
      } else {
        body = JSON.stringify(payload);
        headers["content-type"] = "application/json";
      }
      const res = yield* fetchXrpc(
        did,
        nsid,
        { method, query, body },
        headers,
        call,
      );
      // A procedure with no output schema (e.g.
      // network.habitat.relationship.deleteRelation) returns an empty 200
      // body, which res.json() would throw on.
      const text = yield* Effect.promise(() => res.text());
      return (text ? JSON.parse(text) : undefined) as T;
    }).pipe(Effect.withSpan("Habitat.call", { attributes: { did, nsid } }));

  const uploadBlob = (did: string, bytes: Uint8Array, mimeType: string) =>
    Effect.gen(function* () {
      const res = yield* fetchXrpc(
        did,
        "com.atproto.repo.uploadBlob",
        { method: "POST", body: bytes as BodyInit },
        { "content-type": mimeType },
      );
      return (yield* Effect.promise(() => res.json())) as {
        blob: LexValue;
        cid: string;
      };
    }).pipe(Effect.withSpan("Habitat.uploadBlob", { attributes: { did } }));

  const getBlob = (did: string, space: string, repo: string, cid: string) =>
    Effect.gen(function* () {
      const res = yield* fetchXrpc(
        did,
        "com.atproto.space.getBlob",
        { method: "GET", query: new URLSearchParams({ space, repo, cid }) },
        {},
      );
      return new Uint8Array(yield* Effect.promise(() => res.arrayBuffer()));
    }).pipe(Effect.withSpan("Habitat.getBlob", { attributes: { did } }));

  const service: HabitatService = {
    session,
    status,
    xrpc,
    call: callNsid,
    uploadBlob,
    getBlob,
  };
  return service;
}

// methodNsid reads a lexicon method's NSID off its schema, for logs and
// error messages.
function methodNsid(method: unknown): string {
  const main = Predicate.hasProperty(method, "main") ? method.main : method;
  return Predicate.hasProperty(main, "nsid") && Predicate.isString(main.nsid)
    ? main.nsid
    : "unknown";
}

function withProxy<O extends { headers?: HeadersInit }>(
  options: O,
  proxy: string | undefined,
): O {
  if (!proxy) return options;
  const headers = new Headers(options.headers);
  headers.set("atproto-proxy", proxy);
  return { ...options, headers };
}

// failure is the typed error for a non-2xx response: a 401 is SessionExpired
// (pear no longer accepts the session, after the OAuth client's own
// refresh-and-retry), anything else a HabitatError carrying the status and
// the XRPC error name when the body names one.
//
// proxied is true for a call made to a group through the member's pear
// (atproto-proxy). Pear answers a denied action there with a 401 whose body
// the proxy strips, so it can't be told from a lapsed session; the member's
// own session was restored fine to get that far, so it is reported as a
// refusal rather than signing the member out.
export function failure(
  did: string,
  nsid: string,
  status: number,
  body: string,
  proxied: boolean,
) {
  const message = `${nsid} failed (${status}): ${body}`;
  if (status === 401 && !proxied) {
    return Effect.fail(new SessionExpired({ did, message }));
  }
  let error: unknown;
  let detail: unknown;
  try {
    const parsed = JSON.parse(body) as { error?: unknown; message?: unknown };
    error = parsed.error;
    detail = parsed.message;
  } catch {
    // not JSON; there is no error name
  }
  return Effect.fail(
    new HabitatError({
      nsid,
      status: status === 401 ? 403 : status,
      error: Predicate.isString(error) ? error : undefined,
      message,
      detail: Predicate.isString(detail) && detail ? detail : undefined,
    }),
  );
}

// toHabitatError classifies whatever a call threw: the typed errors pass
// through, an XrpcError from the typed client is classified like a raw
// response, a request the typed client won't send (it doesn't match the
// method's schema) is the 400 pear would have answered, and anything else is
// a HabitatError with status 0.
export function toHabitatError(
  did: string,
  nsid: string,
  cause: unknown,
  proxied = false,
): HabitatError | SessionExpired {
  if (cause instanceof SessionExpired || cause instanceof HabitatError) {
    return cause;
  }
  // The typed client wraps what the session's fetchHandler threw.
  const unavailable =
    cause instanceof SessionUnavailable
      ? cause
      : Predicate.hasProperty(cause, "cause") &&
          cause.cause instanceof SessionUnavailable
        ? cause.cause
        : undefined;
  if (unavailable) {
    return new SessionExpired({ did, message: messageOf(unavailable) });
  }
  if (cause instanceof XrpcError) {
    const status = Predicate.hasProperty(cause, "status")
      ? Number(cause.status)
      : 0;
    if (status === 401 && !proxied) {
      return new SessionExpired({ did, message: messageOf(cause) });
    }
    return new HabitatError({
      nsid,
      status: status === 401 ? 403 : status,
      error: cause.error,
      message: messageOf(cause),
    });
  }
  if (cause instanceof LexValidationError) {
    return new HabitatError({
      nsid,
      status: 400,
      error: "InvalidRequest",
      message: messageOf(cause),
    });
  }
  return new HabitatError({ nsid, status: 0, message: messageOf(cause) });
}
