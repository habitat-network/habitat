import type { OAuthClient, OAuthSession } from "@atproto/oauth-client";
import { Effect, Schema } from "effect";
import { DrizzleSessionStore } from "internal/oauthClient";
import { getDb } from "@/db";
import type { ConnectorId } from "@/server/connectors/catalog";
import { objectRuntime, type ObjectRuntime } from "@/server/effect/layers";
import { messageOf } from "@/server/xrpc/errors";

// PdsSession is one DID's OAuth session, held by the Durable Object named
// for that DID (UserHost for a member, GroupHost for a group). Every call
// made as the DID goes through it, so the session's refresh tokens, which
// pear rotates, are only ever used from one place, and the OAuth client
// dedupes concurrent restores into one refresh. Signing in (authorize,
// callback) and out (revoke) stay with the request's own client, which
// writes the same D1 rows this one reads.
//
// A connector's session for a group is one too, held by the connector's own
// group object (see connectors/host.ts): it is of the connector's OAuth
// client, and stored apart from the group's.

// HostRequest is one call the Worker side asks a host to make: a path on
// the DID's PDS, never an absolute URL, so the session's token only ever
// goes to its own server. It crosses the Durable Object RPC boundary as
// plain data and is decoded on the host's side.
export const HostRequest = Schema.Struct({
  path: Schema.String.check(Schema.isStartingWith("/xrpc/")),
  method: Schema.String,
  headers: Schema.Record(Schema.String, Schema.String),
  body: Schema.optional(Schema.Uint8Array),
});
export type HostRequest = typeof HostRequest.Type;

// SessionStatus says whether the session can be restored: with the
// authorization server it signed in at, or why not. It crosses the RPC
// boundary as plain data.
export const SessionStatus = Schema.Union([
  Schema.TaggedStruct("Usable", { issuer: Schema.optional(Schema.String) }),
  Schema.TaggedStruct("Unavailable", { reason: Schema.String }),
]);
export type SessionStatus = typeof SessionStatus.Type;

// RestoreFailed: the session couldn't be restored (never signed in,
// revoked, or its refresh refused).
class RestoreFailed extends Schema.TaggedError<RestoreFailed>()(
  "RestoreFailed",
  { did: Schema.String, message: Schema.String, cause: Schema.Defect() },
) {}

// ForgetFailed: deleting a dead session's credential failed.
class ForgetFailed extends Schema.TaggedError<ForgetFailed>()("ForgetFailed", {
  did: Schema.String,
  message: Schema.String,
  cause: Schema.Defect(),
}) {}

// PdsUnreachable: the call as the session never got an answer. The host
// rejects with it: a transport failure, not an XRPC error.
class PdsUnreachable extends Schema.TaggedError<PdsUnreachable>()(
  "PdsUnreachable",
  { did: Schema.String, message: Schema.String, cause: Schema.Defect() },
) {}

// The answer to a call the session can't make, as an XRPC error, so the
// caller has one error path (see PdsFetch in xrpc/transport.ts).
const unavailable = (message: string) =>
  Response.json({ error: "SessionUnavailable", message }, { status: 401 });

interface State {
  readonly env: Env;
  readonly did: string;
  // Set for a connector's session.
  readonly connector: ConnectorId | undefined;
  readonly onForget: () => Promise<void>;
  client: Promise<OAuthClient>;
}

// oauthModule is imported here rather than at the top so the Worker entry
// (which exports the hosts) doesn't evaluate it until a session is used.
const oauthModule = () => import("../oauth");

// newClient builds the session's OAuth client.
async function newClient(
  env: Env,
  connector: ConnectorId | undefined,
): Promise<OAuthClient> {
  const oauth = await oauthModule();
  return connector
    ? oauth.createConnectorOAuthClient(env, connector)
    : oauth.createOAuthClient(env);
}

// deleteCredential deletes the session's stored credential.
async function deleteCredential({ env, did, connector }: State) {
  if (connector) {
    const { connectorSessions } = await oauthModule();
    await connectorSessions(env, connector).del(did);
    return;
  }
  await new DrizzleSessionStore(getDb(env), env.APP_CREDENTIALS_KEY).del(did);
}

// forget deletes the session's credential, then whatever else the host
// keeps for it (onForget).
const forget = Effect.fn("PdsSession.forget")(function* (s: State) {
  yield* Effect.tryPromise({
    try: async () => {
      await deleteCredential(s);
      await s.onForget();
    },
    catch: (cause) =>
      new ForgetFailed({ did: s.did, message: messageOf(cause), cause }),
  });
});

// restore restores the session, refreshing it if it's about to expire. A
// restore that fails starts the client over: it dedupes restores through a
// map of pending promises, and a fresh one is the surest way to be rid of
// one that was left behind. It also forgets the session: one that can't be
// restored is no credential, and signing in again is the way back.
const restore = Effect.fn("PdsSession.restore")(function* (s: State) {
  return yield* Effect.tryPromise({
    try: async (): Promise<OAuthSession> => (await s.client).restore(s.did),
    catch: (cause) =>
      new RestoreFailed({ did: s.did, message: messageOf(cause), cause }),
  }).pipe(
    Effect.tapError((error) =>
      Effect.gen(function* () {
        s.client = newClient(s.env, s.connector);
        yield* Effect.logWarning(
          "forgetting a session that failed to restore",
        ).pipe(Effect.annotateLogs({ did: s.did, reason: error.message }));
        yield* forget(s).pipe(
          Effect.catchTag("ForgetFailed", (e) =>
            Effect.logError("forgetting a session failed").pipe(
              Effect.annotateLogs({ did: s.did, reason: e.message }),
            ),
          ),
        );
      }),
    ),
  );
});

// call makes one call as the session: to a path on its server, or to an
// absolute URL (the stream's). A session that can't be restored is
// answered with 401 SessionUnavailable.
const call = Effect.fn("PdsSession.call")(
  function* (s: State, target: string, init: RequestInit) {
    yield* Effect.annotateCurrentSpan({ did: s.did });
    const session = yield* restore(s);
    return yield* Effect.tryPromise({
      try: () => session.fetchHandler(target, init),
      catch: (cause) =>
        new PdsUnreachable({ did: s.did, message: messageOf(cause), cause }),
    });
  },
  Effect.catchTag("RestoreFailed", (e) =>
    Effect.succeed(unavailable(e.message)),
  ),
);

const status = Effect.fn("PdsSession.status")(
  function* (s: State) {
    const session = yield* restore(s);
    const usable: SessionStatus = {
      _tag: "Usable",
      issuer: session.serverMetadata?.issuer,
    };
    return usable;
  },
  Effect.catchTag("RestoreFailed", (e) =>
    Effect.succeed<SessionStatus>({ _tag: "Unavailable", reason: e.message }),
  ),
);

export class PdsSession {
  private readonly state: State;
  // The host's runtime for this session's Effects.
  private readonly run: ObjectRuntime;

  constructor(
    env: Env,
    did: string,
    onForget: () => Promise<void>,
    connector?: ConnectorId,
  ) {
    const client = newClient(env, connector);
    this.state = { env, did, connector, onForget, client };
    this.run = objectRuntime(env);
  }

  // send makes the call req describes, as the session. Nothing is added to
  // it but the session's own credentials: no Atproto-Proxy (a caller that
  // wants one names it). Answers 401 {"error":"SessionUnavailable"} when the
  // session can't be restored; rejects only when the call got no answer.
  send(req: HostRequest): Promise<Response> {
    return this.run(
      "PdsSession.send",
      Effect.gen({ self: this }, function* () {
        const { path, method, headers, body } =
          yield* Schema.decodeUnknownEffect(HostRequest)(req).pipe(
            Effect.orDie,
          );
        return yield* call(this.state, path, {
          method,
          // A plain object: the session's fetch takes it as is.
          headers,
          body: body as BodyInit | undefined,
        });
      }),
    );
  }

  // fetch is the session's own fetch handler, for the group's stream: a path
  // on the session's server, or an absolute URL. The session's token and
  // DPoP proof go to whatever host an absolute URL names, so only
  // APP_HABITAT_URL's origin is allowed.
  fetch(input: string, init?: RequestInit): Promise<Response> {
    const { env } = this.state;
    if (URL.canParse(input)) {
      const origin = new URL(env.APP_HABITAT_URL).origin;
      if (new URL(input).origin !== origin) {
        return Promise.reject(
          new Error(`a session's fetch only reaches ${origin}, not ${input}`),
        );
      }
    }
    return this.run("PdsSession.fetch", call(this.state, input, init ?? {}));
  }

  // status says whether the session can be restored.
  status(): Promise<SessionStatus> {
    return this.run("PdsSession.status", status(this.state));
  }
}
