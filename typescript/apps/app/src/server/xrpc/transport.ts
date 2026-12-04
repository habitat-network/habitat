import type { DidString } from "@atproto/syntax";
import { Context, type Effect } from "effect";
import type { SessionExpired } from "./errors";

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
export class PdsTransport extends Context.Service<
  PdsTransport,
  {
    readonly user: (did: DidString) => PdsHost;
    readonly group: (org: DidString) => PdsHost;
  }
>()("app/PdsTransport") {}
