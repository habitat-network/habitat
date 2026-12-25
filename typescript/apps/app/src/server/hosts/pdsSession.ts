import { AsyncLocalStorage } from "node:async_hooks";
import type {
  OAuthClient,
  OAuthSession,
  Session,
  SessionStore,
} from "@atproto/oauth-client";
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
  readonly store: Promise<DrizzleSessionStore>;
  client: Promise<OAuthClient>;
}

// Use is one use of the session, a restore or a call. It is of one session
// from start to end, while another may be stored meanwhile by whoever signed
// in again: that one it neither replaces, nor deletes, nor sends with. A
// token only works with the key of its own session (DPoP), which each sign-in
// makes anew and a refresh keeps, so the key tells sessions apart.
interface Use {
  // The session's key, once known.
  key?: string;
  // The session as this use last read or stored it, sealed.
  stored?: Uint8Array;
  // Set when the session turned out not to be the stored one any more. The use
  // then fails, and is to be done again with what is stored now.
  replaced?: boolean;
}
const uses = new AsyncLocalStorage<Use>();

const keyOf = (session: Pick<Session, "dpopKey">) =>
  JSON.stringify(session.dpopKey.bareJwk);

function replaced(use: Use): Error {
  use.replaced = true;
  return new Error("the session was replaced while in use");
}

// currentUse is the use the OAuth client reads or writes the store for.
function currentUse(): Use {
  const use = uses.getStore();
  if (!use) throw new Error("the session's store is only for a use of it");
  return use;
}

// storeForUses is store as the OAuth client sees it, which itself tells
// sessions apart by DID alone.
const storeForUses = (store: DrizzleSessionStore): SessionStore => ({
  get: async (did) => {
    const use = currentUse();
    const sealed = await store.sealed(did);
    if (!sealed) return undefined;
    // Before it is opened: one that can't be is to be forgotten.
    use.stored ??= sealed;
    const session = await store.open(sealed);
    use.key ??= keyOf(session);
    if (use.key !== keyOf(session)) throw replaced(use);
    use.stored = sealed;
    return session;
  },
  // Only a refresh stores a session here, in the use that read the one it
  // refreshed. Failing makes the client drop the refreshed one.
  set: async (did, session) => {
    const use = currentUse();
    const next =
      use.stored && (await store.replaceSealed(did, use.stored, session));
    if (!next) throw replaced(use);
    use.stored = next;
  },
  del: async (did) => {
    const { stored } = currentUse();
    if (stored) await store.delSealed(did, stored);
  },
});

// oauthModule is imported here rather than at the top so the Worker entry
// (which exports the hosts) doesn't evaluate it until a session is used.
const oauthModule = () => import("../oauth");

// sessionsOf is where the session is stored.
async function sessionsOf(
  env: Env,
  connector: ConnectorId | undefined,
): Promise<DrizzleSessionStore> {
  if (!connector) {
    return new DrizzleSessionStore(getDb(env), env.APP_CREDENTIALS_KEY);
  }
  return (await oauthModule()).connectorSessions(env, connector);
}

// newClient builds the session's OAuth client.
async function newClient({
  env,
  connector,
  store,
}: Pick<State, "env" | "connector" | "store">): Promise<OAuthClient> {
  const oauth = await oauthModule();
  const sessions = storeForUses(await store);
  return connector
    ? oauth.createConnectorOAuthClient(env, connector, sessions)
    : oauth.createOAuthClient(env, sessions);
}

// forget deletes the session of a failed use, then, if that leaves the DID with
// none, whatever else the host keeps for it (onForget).
const forget = Effect.fn("PdsSession.forget")(function* (s: State, use: Use) {
  yield* Effect.tryPromise({
    try: async () => {
      const store = await s.store;
      if (use.stored) await store.delSealed(s.did, use.stored);
      if (!(await store.sealed(s.did))) await s.onForget();
    },
    catch: (cause) =>
      new ForgetFailed({ did: s.did, message: messageOf(cause), cause }),
  });
});

// restore restores the session, refreshing it if it's about to expire. A
// restore that fails starts the client over: it dedupes restores through a
// map of pending promises, and a fresh one is the surest way to be rid of
// one that was left behind. It also forgets the session: one that can't be
// restored is no credential, and signing in again is the way back. A session
// replaced meanwhile isn't a failure: the one stored now is restored instead.
const restore = Effect.fn("PdsSession.restore")(function* (s: State) {
  let use: Use = {};
  return yield* Effect.tryPromise({
    try: async (): Promise<OAuthSession> => {
      const client = await s.client;
      for (;;) {
        try {
          return await uses.run(use, () => client.restore(s.did));
        } catch (err) {
          if (!use.replaced) throw err;
          use = {};
        }
      }
    },
    catch: (cause) =>
      new RestoreFailed({ did: s.did, message: messageOf(cause), cause }),
  }).pipe(
    Effect.tapError((error) =>
      Effect.gen(function* () {
        s.client = newClient(s);
        yield* Effect.logWarning(
          "forgetting a session that failed to restore",
        ).pipe(Effect.annotateLogs({ did: s.did, reason: error.message }));
        yield* forget(s, use).pipe(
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

// send makes one call with session. Undefined when another session replaced it
// before pear accepted the call.
async function send(
  session: OAuthSession,
  target: string,
  init: RequestInit,
): Promise<Response | undefined> {
  const use: Use = { key: keyOf(session.server) };
  try {
    const res = await uses.run(use, () => session.fetchHandler(target, init));
    return use.replaced ? undefined : res;
  } catch (err) {
    if (use.replaced) return undefined;
    throw err;
  }
}

// call makes one call as the session: to a path on its server, or to an
// absolute URL (the stream's). A session that can't be restored is
// answered with 401 SessionUnavailable.
const call = Effect.fn("PdsSession.call")(
  function* (s: State, target: string, init: RequestInit) {
    yield* Effect.annotateCurrentSpan({ did: s.did });
    for (;;) {
      const session = yield* restore(s);
      const res = yield* Effect.tryPromise({
        try: () => send(session, target, init),
        catch: (cause) =>
          new PdsUnreachable({ did: s.did, message: messageOf(cause), cause }),
      });
      if (res) return res;
    }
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
    const store = sessionsOf(env, connector);
    const client = newClient({ env, connector, store });
    this.state = { env, did, connector, onForget, store, client };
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
