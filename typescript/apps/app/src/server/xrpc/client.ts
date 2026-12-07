import {
  Client,
  type BlobRef,
  type Main,
  type Procedure,
  type Query,
  type Service,
  XrpcError,
  type XrpcFailure,
  type XrpcOptions,
  type XrpcResponseBody,
} from "@atproto/lex";
import type { DidString } from "@atproto/syntax";
import { Context, Effect, Layer, Predicate } from "effect";
import { AppEnv } from "@/server/effect/services";
import { classify, type CallError, type SessionExpired } from "./errors";
import { type PdsHost, type PdsHosts, sessionHosts } from "./transport";

// XrpcClient makes calls as one DID, to the destination its constructor
// named: the DID's own PDS (asUser) or the group's (asGroup), optionally
// forwarded on to the group host (atHost). Clients are immutable.
export interface XrpcClient {
  readonly did: DidString;
  // call answers with the response body, already decoded against the
  // method's output schema (a */* output as a Uint8Array).
  readonly call: <const M extends Query | Procedure>(
    method: Main<M>,
    options?: XrpcOptions<M>,
  ) => Effect.Effect<XrpcResponseBody<M>, CallError>;
  // uploadBlob always goes to the session's own PDS, never proxied.
  readonly uploadBlob: (
    bytes: Uint8Array,
    mimeType: string,
  ) => Effect.Effect<BlobRef, CallError>;
  // atHost is this client with its calls forwarded by the PDS to the group
  // host (Atproto-Proxy), which serves network.habitat.* and org.atgrp.*.
  // The host is the instance's own DID, never a group's: a call names its
  // group in its params or body.
  readonly atHost: XrpcClient;
  // via is this client with its calls forwarded by the PDS to service, such
  // as a group's own host (see AtgrpHosts), which may not be the instance.
  readonly via: (service: Service) => XrpcClient;
  readonly status: Effect.Effect<{ issuer?: string }, SessionExpired>;
}

export class Xrpc extends Context.Service<
  Xrpc,
  {
    readonly asUser: (did: DidString) => XrpcClient;
    readonly asGroup: (org: DidString) => XrpcClient;
  }
>()("app/Xrpc") {
  // layerWith reaches each session's PDS through hosts: the session
  // Durable Objects live (layer), a fake in tests.
  static readonly layerWith = (hosts: (env: Env) => PdsHosts) =>
    Layer.effect(
      Xrpc,
      Effect.gen(function* () {
        const env = yield* AppEnv;
        const pds = hosts(env);
        // The one proxy target: the instance's own #atgrp service.
        const host =
          `did:web:${new URL(env.APP_HABITAT_URL).host}#atgrp` as Service;
        return Xrpc.of({
          asUser: (did) => makeClient(did, "user", pds.user(did), host),
          asGroup: (org) => makeClient(org, "group", pds.group(org), host),
        });
      }),
    );

  static readonly layer = Xrpc.layerWith(sessionHosts);
}

// A method the Habitat instance serves, not the PDS: a member's session
// reaches it only through Atproto-Proxy.
const isInstanceMethod = (nsid: string) =>
  nsid.startsWith("network.habitat.") || nsid.startsWith("org.atgrp.");

function makeClient(
  did: DidString,
  as: "user" | "group",
  host: PdsHost,
  groupHost: Service,
  service?: Service,
): XrpcClient {
  const client = new Client(
    { did, fetchHandler: host.fetch },
    { service, validateRequest: true },
  );

  const call = Effect.fn("Xrpc.call")(function* <
    const M extends Query | Procedure,
  >(method: Main<M>, options?: XrpcOptions<M>) {
    const nsid = methodNsid(method);
    yield* Effect.annotateCurrentSpan({
      did,
      nsid,
      as,
      proxy: service ?? "none",
    });
    if (as === "user" && !service && isInstanceMethod(nsid)) {
      return yield* Effect.die(
        new Error(
          `${nsid} is served by the Habitat instance: call it as a user with .atHost`,
        ),
      );
    }
    const res = yield* Effect.promise(() =>
      client.xrpcSafe(method, options as XrpcOptions<M>),
    );
    return res.success
      ? res.body
      : yield* Effect.fail(classify(did, !!service, res));
  });

  const uploadBlob = Effect.fn("Xrpc.uploadBlob")(function* (
    bytes: Uint8Array,
    mimeType: string,
  ) {
    yield* Effect.annotateCurrentSpan({ did, as });
    const res = yield* Effect.promise(() =>
      client
        .uploadBlob(bytes, { encoding: mimeType as `${string}/${string}` })
        .then(
          (ok) => ({ success: true as const, body: ok.body }),
          (cause: unknown) => ({ success: false as const, cause }),
        ),
    );
    if (res.success) return res.body.blob;
    // lex's uploadBlob throws the failure it would have returned.
    return yield* res.cause instanceof XrpcError
      ? Effect.fail(classify(did, false, res.cause as XrpcFailure))
      : Effect.die(res.cause);
  });

  const self: XrpcClient = {
    did,
    call: call as XrpcClient["call"],
    uploadBlob,
    get atHost() {
      return service ? this : makeClient(did, as, host, groupHost, groupHost);
    },
    via: (to) =>
      to === service ? self : makeClient(did, as, host, groupHost, to),
    status: host.status,
  };
  return self;
}

// methodNsid reads a lexicon method's NSID off its schema (or the module
// holding it as `main`).
function methodNsid(method: unknown): string {
  const main = Predicate.hasProperty(method, "main") ? method.main : method;
  return Predicate.hasProperty(main, "nsid") && Predicate.isString(main.nsid)
    ? main.nsid
    : "unknown";
}
