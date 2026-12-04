import type { DidString } from "@atproto/syntax";
import { Context, Effect, Layer, Schema } from "effect";
import { AppEnv } from "@/server/effect/services";
import { SessionStatus, type HostRequest } from "@/server/hosts/pdsSession";
import { SessionExpired } from "./errors";

// PdsFetch sends one request to a PDS as a session: a path on the session's
// server, like @atproto/lex's FetchHandler.
//
// A host whose session can't be used (never signed in, revoked, refused its
// refresh) answers 401 {"error":"SessionUnavailable","message":...} like any
// other XRPC error, and never throws for that reason, so `classify` has one
// error path. A thrown error is a transport failure (status 0).
export type PdsFetch = (
  path: `/${string}`,
  init: RequestInit,
) => Promise<Response>;

// PdsHost is one session's way to its server.
export interface PdsHost {
  readonly fetch: PdsFetch;
  // status says whether the session is usable: with the authorization
  // server it signed in at, or failing with SessionExpired.
  readonly status: Effect.Effect<{ issuer?: string }, SessionExpired>;
}

// PdsTransport reaches the PDS of a member's own session, or of a group's
// one session, which an admin connected.
//
// The live layer sends each call to the Durable Object that holds the
// session: a member's UserHost or a group's GroupHost, each named by the DID
// (see src/server/hosts/).
export class PdsTransport extends Context.Service<
  PdsTransport,
  {
    readonly user: (did: DidString) => PdsHost;
    readonly group: (org: DidString) => PdsHost;
  }
>()("app/PdsTransport") {
  static readonly layer = Layer.effect(
    PdsTransport,
    Effect.gen(function* () {
      const env = yield* AppEnv;
      return PdsTransport.of({
        user: (did) =>
          objectHost(did, () =>
            env.USER_HOST.get(env.USER_HOST.idFromName(did)),
          ),
        group: (org) =>
          objectHost(org, () =>
            env.GROUP_HOST.get(env.GROUP_HOST.idFromName(org)),
          ),
      });
    }),
  );
}

// A session host's RPC surface, as UserHost and GroupHost both have it.
interface SessionObject {
  send(req: HostRequest): Promise<Response>;
  status(): Promise<unknown>;
}

function objectHost(did: DidString, stub: () => SessionObject): PdsHost {
  return {
    fetch: async (path, init) => stub().send(await hostRequest(path, init)),
    status: hostStatus(did, stub),
  };
}

// hostRequest is a call as the plain data a host takes over RPC.
async function hostRequest(
  path: `/${string}`,
  init: RequestInit,
): Promise<HostRequest> {
  const headers = new Headers(init.headers);
  // The host's own fetch sets it for the body it sends.
  headers.delete("content-length");
  return {
    path,
    method: init.method ?? "GET",
    headers: Object.fromEntries(headers),
    body:
      init.body == null
        ? undefined
        : new Uint8Array(await new Response(init.body).arrayBuffer()),
  };
}

// hostStatus asks the host whether its session is usable. The answer
// crosses RPC as plain data and is decoded here. A host that can't be
// reached is a defect: it says nothing about the session.
const hostStatus = Effect.fn("PdsTransport.status")(function* (
  did: DidString,
  stub: () => SessionObject,
) {
  yield* Effect.annotateCurrentSpan({ did });
  const answer = yield* Effect.promise(() => stub().status());
  const status = yield* Schema.decodeUnknownEffect(SessionStatus)(answer).pipe(
    Effect.orDie,
  );
  if (status._tag === "Unavailable") {
    return yield* new SessionExpired({
      did,
      message: `restoring the OAuth session for ${did} failed: ${status.reason}`,
    });
  }
  return { issuer: status.issuer };
});
