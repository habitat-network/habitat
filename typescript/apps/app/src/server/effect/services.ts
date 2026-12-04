import { env as workerEnv } from "cloudflare:workers";
import {
  LexValidationError,
  XrpcError,
  type BlobRef,
  type Main,
  type Procedure,
  type Query,
  type Service,
  type XrpcOptions,
  type XrpcResponseBody,
} from "@atproto/lex";
import type { OAuthClient } from "@atproto/oauth-client";
import type { DidString } from "@atproto/syntax";
import { Context, Effect, Layer, Predicate } from "effect";
import { getDb, isConnectedOrg, type Db } from "@/db";
import { createOAuthClient } from "@/server/oauth";
import { Xrpc } from "@/server/xrpc/client";
import { groupHostService } from "@/server/xrpc/routes";
import { PdsTransport } from "@/server/xrpc/transport";
import type { AppSessionData } from "@/server/session";
import { HabitatError, messageOf, NotSignedIn, SessionExpired } from "./errors";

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
// Calls made as a signed-in session go through its UserHost or GroupHost
// instead (see Xrpc). It is request-scoped (see RequestLayer in
// ./layers.ts), and its client is only built when something uses it.
export interface OAuthService {
  readonly authorize: OAuthClient["authorize"];
  readonly callback: OAuthClient["callback"];
  readonly revoke: OAuthClient["revoke"];
  // identityResolver resolves a handle or DID the way sign-in does, so the
  // test bed's direct resolution (APP_HANDLE_RESOLVER) applies everywhere.
  readonly identityResolver: OAuthClient["identityResolver"];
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

// Habitat makes calls as a specific DID (a member, or a group a member has
// connected), using the OAuth session the app holds for it. Every failure is
// typed at the source, SessionExpired when the session can't be used,
// HabitatError (with the HTTP status and XRPC error name) for anything else.
export interface HabitatService {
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
  ) => Effect.Effect<XrpcResponseBody<M>, HabitatError | SessionExpired>;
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
  ) => Effect.Effect<{ blob: BlobRef }, HabitatError | SessionExpired>;
  // getBlob reads a blob from a space repo, as the DID.
  readonly getBlob: (
    did: string,
    space: string,
    repo: string,
    cid: string,
  ) => Effect.Effect<Uint8Array, HabitatError | SessionExpired>;
}

/**
 * Habitat is a temporary shim over Xrpc, for the callers not yet ported to
 * it: a call as a DID with a connected_orgs row goes through the group's
 * host (asGroup), any other through the member's (asUser). A legacy
 * `call.proxy` is forwarded through proxyTo as `<proxy>#atgrp`; a
 * network.habitat.* call with none is proxied to groupHostService, as
 * SessionHost used to do on its own.
 *
 * @deprecated Use Xrpc (asUser/asGroup, proxyTo(groupHostService)).
 */
export class Habitat extends Context.Service<Habitat, HabitatService>()(
  "app/Habitat",
) {
  static readonly layer = Layer.effect(
    Habitat,
    Effect.gen(function* () {
      return makeHabitat(
        yield* AppEnv,
        yield* Database,
        yield* Xrpc,
        yield* PdsTransport,
      );
    }),
  );
}

function makeHabitat(
  env: Env,
  db: Db,
  xrpc: Xrpc["Service"],
  transport: PdsTransport["Service"],
): HabitatService {
  // asGroup when the DID is a connected group, else asUser.
  const isGroup = (did: string, nsid: string) =>
    Effect.tryPromise({
      try: () => isConnectedOrg(db, did),
      catch: (cause) => toHabitatError(did, nsid, cause),
    });

  const clientFor = (did: string, nsid: string, call?: CallOptions) =>
    Effect.gen(function* () {
      const as = did as DidString;
      const client = (yield* isGroup(did, nsid))
        ? xrpc.asGroup(as)
        : xrpc.asUser(as);
      if (call?.proxy) return client.proxyTo(`${call.proxy}#atgrp` as Service);
      if (nsid.startsWith("network.habitat.")) {
        return client.proxyTo(
          yield* groupHostService.pipe(Effect.provideService(AppEnv, env)),
        );
      }
      return client;
    });

  const status = Effect.fn("Habitat.status")(function* (did: string) {
    const as = did as DidString;
    const group = yield* isGroup(did, "status").pipe(
      Effect.orElseSucceed(() => false),
    );
    return yield* (group ? xrpc.asGroup(as) : xrpc.asUser(as)).status;
  });

  const xrpcCall = <const M extends Query | Procedure>(
    did: string,
    method: Main<M>,
    options?: XrpcOptions<M>,
    call?: CallOptions,
  ) =>
    Effect.gen(function* () {
      const client = yield* clientFor(did, methodNsid(method), call);
      return yield* client.call(method, options);
    }).pipe(
      Effect.withSpan("Habitat.xrpc", {
        attributes: { did, nsid: methodNsid(method) },
      }),
    );

  // fetchXrpc sends one raw request as the DID and fails with the typed
  // error for any non-2xx response.
  const fetchXrpc = (
    did: string,
    nsid: string,
    init: { method: "GET" | "POST"; query?: URLSearchParams; body?: BodyInit },
    headers: Record<string, string>,
    call?: CallOptions,
  ) =>
    Effect.gen(function* () {
      const as = did as DidString;
      const host = (yield* isGroup(did, nsid))
        ? transport.group(as)
        : transport.user(as);
      if (call?.proxy) headers["atproto-proxy"] = `${call.proxy}#atgrp`;
      else if (nsid.startsWith("network.habitat.")) {
        headers["atproto-proxy"] = yield* groupHostService.pipe(
          Effect.provideService(AppEnv, env),
        );
      }
      const path =
        `/xrpc/${nsid}${init.query ? `?${init.query}` : ""}` as const;
      const res = yield* Effect.tryPromise({
        try: () =>
          host.fetch(path, { method: init.method, body: init.body, headers }),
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

  const uploadBlob = Effect.fn("Habitat.uploadBlob")(function* (
    did: string,
    bytes: Uint8Array,
    mimeType: string,
  ) {
    const client = yield* clientFor(did, "com.atproto.repo.uploadBlob");
    return { blob: yield* client.uploadBlob(bytes, mimeType) };
  });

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

  return {
    status,
    xrpc: xrpcCall,
    call: callNsid,
    uploadBlob,
    getBlob,
  };
}

// methodNsid reads a lexicon method's NSID off its schema, for logs and
// error messages.
function methodNsid(method: unknown): string {
  const main = Predicate.hasProperty(method, "main") ? method.main : method;
  return Predicate.hasProperty(main, "nsid") && Predicate.isString(main.nsid)
    ? main.nsid
    : "unknown";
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

// CurrentSession is the request's session cookie: what runEffect (./run.ts)
// reads off the request before running a server function's Effect.
export class CurrentSession extends Context.Service<
  CurrentSession,
  {
    readonly data: AppSessionData;
    readonly update: (patch: Partial<AppSessionData>) => Effect.Effect<void>;
    readonly clear: Effect.Effect<void>;
  }
>()("app/CurrentSession") {}

// currentMember is the signed-in member's DID, failing with NotSignedIn when
// the request has no session.
export const currentMember = Effect.gen(function* () {
  const session = yield* CurrentSession;
  if (!session.data.did) return yield* new NotSignedIn();
  return session.data.did as DidString;
});
