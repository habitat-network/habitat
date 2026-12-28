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
// forwarded on to another service (via). Clients are immutable.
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
  // via is this client with its calls forwarded by the PDS to service
  // (Atproto-Proxy): a group's own host, which atHost (./atgrpHosts.ts)
  // finds.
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
        return Xrpc.of({
          asUser: (did) => makeClient(did, "user", pds.user(did)),
          asGroup: (org) => makeClient(org, "group", pds.group(org)),
        });
      }),
    );

  static readonly layer = Xrpc.layerWith(sessionHosts);
}

// A method a group's host serves, not the PDS: a member's session
// reaches it only through Atproto-Proxy.
const isHostMethod = (nsid: string) =>
  nsid.startsWith("network.habitat.") || nsid.startsWith("org.atgrp.");

function makeClient(
  did: DidString,
  as: "user" | "group",
  host: PdsHost,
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
    if (as === "user" && !service && isHostMethod(nsid)) {
      return yield* Effect.die(
        new Error(
          `${nsid} is served by a group's host: call it as a user with atHost`,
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

  return {
    did,
    call: call as XrpcClient["call"],
    uploadBlob,
    via: (to) => makeClient(did, as, host, to),
    status: host.status,
  };
}

// methodNsid reads a lexicon method's NSID off its schema (or the module
// holding it as `main`).
function methodNsid(method: unknown): string {
  const main = Predicate.hasProperty(method, "main") ? method.main : method;
  return Predicate.hasProperty(main, "nsid") && Predicate.isString(main.nsid)
    ? main.nsid
    : "unknown";
}
