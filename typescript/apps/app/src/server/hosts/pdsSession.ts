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

// SessionStatus says whether there is a session to use: with the
// authorization server it signed in at, or why not. It crosses the RPC
// boundary as plain data.
export const SessionStatus = Schema.Union([
  Schema.TaggedStruct("Usable", { issuer: Schema.optional(Schema.String) }),
  Schema.TaggedStruct("Unavailable", { reason: Schema.String }),
]);
export type SessionStatus = typeof SessionStatus.Type;

// SessionOver: there is no session to use (never signed in, revoked, its
// refresh refused, or stored so that it can't be opened).
class SessionOver extends Schema.TaggedError<SessionOver>()("SessionOver", {
  did: Schema.String,
  message: Schema.String,
  cause: Schema.Defect(),
}) {}

// ForgetFailed: deleting a dead session's credential failed.
class ForgetFailed extends Schema.TaggedError<ForgetFailed>()("ForgetFailed", {
  did: Schema.String,
  message: Schema.String,
  cause: Schema.Defect(),
}) {}

// PdsUnreachable: the call as the session never got an answer, or the session
// can't be restored for now, which says nothing about whether it still holds.
// The host rejects with it: a transport failure, not an XRPC error.
class PdsUnreachable extends Schema.TaggedError<PdsUnreachable>()(
  "PdsUnreachable",
  { did: Schema.String, message: Schema.String, cause: Schema.Defect() },
) {}

// The answer to a call there is no session for, as an XRPC error, so the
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
  // Set when the stored session can't be opened.
  unreadable?: boolean;
  // Set when the OAuth client gives the session up (see storeForUses).
  givenUp?: boolean;
  // Why the session's tokens couldn't be read or refreshed during a call.
  failure?: { cause: unknown };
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
    const session = await store.open(sealed).catch((err: unknown) => {
      use.unreadable = true;
      throw err;
    });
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
  // The client gives a session up for failures that may pass too (any
  // TypeError, a refreshed one that couldn't be stored), and doesn't say here
  // for which: what became of the use decides (failed, sendWith).
  del: () => {
    currentUse().givenUp = true;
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

// The refusals of a refresh that end a session. Pear answers invalid_request
// when its oauth_server_secret has changed, as it then can't verify the refresh
// token. invalid_client isn't one: pear also answers it when it couldn't read
// the client's metadata from the app.
const FINAL_REFUSALS = ["invalid_grant", "invalid_scope", "invalid_request"];

// movedAway says whether cause is the OAuth client finding that the account's
// identity now names another authorization server than the session's. It looks
// that up afresh, and fails otherwise when it can't. Only the message tells this
// from other TypeErrors, such as a failed fetch's.
function movedAway(cause: unknown): boolean {
  for (let e = cause; e instanceof Error; e = e.cause) {
    if (e instanceof TypeError && e.message === "Issuer mismatch") return true;
  }
  return false;
}

// isOver says whether a session that failed with cause is over: there is none,
// it can't be opened, its refresh was refused for good, or its account moved to
// another server. Anything else may pass, such as no answer or a server error.
async function isOver(use: Use, cause: unknown): Promise<boolean> {
  const { OAuthResponseError, TokenRefreshError } =
    await import("@atproto/oauth-client");
  return (
    use.unreadable === true ||
    // No session, one that can't be refreshed, or an invalid_grant.
    cause instanceof TokenRefreshError ||
    // The client makes no other request for a token here than a refresh.
    (cause instanceof OAuthResponseError &&
      FINAL_REFUSALS.includes(cause.error ?? "")) ||
    movedAway(cause)
  );
}

// giveUp forgets the session of a use that showed it is over.
const giveUp = Effect.fn("PdsSession.giveUp")(function* (
  s: State,
  use: Use,
  reason: string,
) {
  yield* Effect.logWarning("forgetting a session that is over").pipe(
    Effect.annotateLogs({ did: s.did, reason }),
  );
  yield* forget(s, use).pipe(
    Effect.catchTag("ForgetFailed", (e) =>
      Effect.logError("forgetting a session failed").pipe(
        Effect.annotateLogs({ did: s.did, reason: e.message }),
      ),
    ),
  );
});

// failed is what a use fails with when the session couldn't be restored or
// refreshed: SessionOver, once the session is forgotten, if it is over, as
// signing in again is the way back. Otherwise the session is kept for the next
// use. Either way the client starts over: it dedupes restores through a map of
// pending promises, and a fresh one is the surest way to be rid of one that
// was left behind.
const failed = Effect.fn("PdsSession.failed")(function* (
  s: State,
  use: Use,
  cause: unknown,
): Effect.fn.Return<never, SessionOver | PdsUnreachable> {
  s.client = newClient(s);
  const error = { did: s.did, message: messageOf(cause), cause };
  if (!(yield* Effect.promise(() => isOver(use, cause)))) {
    yield* Effect.logWarning("a session can't be restored for now").pipe(
      Effect.annotateLogs({ did: s.did, reason: error.message }),
    );
    return yield* new PdsUnreachable(error);
  }
  yield* giveUp(s, use, error.message);
  return yield* new SessionOver(error);
});

// attempt is how what a use does turned out.
type Attempt<A> = { answer: A } | { cause: unknown };
const attempt = <A>(use: Use, run: () => Promise<A>) =>
  Effect.promise(() =>
    uses.run(use, run).then(
      (answer): Attempt<A> => ({ answer }),
      (cause: unknown): Attempt<A> => ({ cause }),
    ),
  );

// restore restores the session, refreshing it if it's about to expire. A
// session replaced meanwhile isn't a failure: the one stored now is restored
// instead.
const restore = Effect.fn("PdsSession.restore")(function* (s: State) {
  for (;;) {
    const use: Use = {};
    const restored = yield* attempt(use, async () => {
      const client = await s.client;
      return noteFailures(await client.restore(s.did));
    });
    if ("answer" in restored) return restored.answer;
    if (!use.replaced) return yield* failed(s, use, restored.cause);
  }
});

// noteFailures has session note in the current use why its tokens couldn't be
// read or refreshed. A call whose token pear refused is otherwise answered with
// that refusal when the refresh fails, whatever it failed with.
function noteFailures(session: OAuthSession): OAuthSession {
  const getTokenSet = session["getTokenSet"].bind(session);
  session["getTokenSet"] = async (refresh) => {
    try {
      return await getTokenSet(refresh);
    } catch (cause) {
      currentUse().failure = { cause };
      throw cause;
    }
  };
  return session;
}

// sendWith makes one call with session. Undefined when another session replaced
// it before pear accepted the call.
const sendWith = Effect.fn("PdsSession.sendWith")(function* (
  s: State,
  session: OAuthSession,
  target: string,
  init: RequestInit,
) {
  const use: Use = { key: keyOf(session.server) };
  const sent = yield* attempt(use, () => session.fetchHandler(target, init));
  if (use.replaced) return undefined;
  if (use.failure) return yield* failed(s, use, use.failure.cause);
  if ("cause" in sent) {
    const { cause } = sent;
    return yield* new PdsUnreachable({
      did: s.did,
      message: messageOf(cause),
      cause,
    });
  }
  // Pear refuses even the token it just refreshed.
  if (use.givenUp) yield* giveUp(s, use, "a refreshed token was refused");
  return sent.answer;
});

// call makes one call as the session: to a path on its server, or to an
// absolute URL (the stream's). With no session to use the answer is 401
// SessionUnavailable.
const call = Effect.fn("PdsSession.call")(
  function* (s: State, target: string, init: RequestInit) {
    yield* Effect.annotateCurrentSpan({ did: s.did });
    for (;;) {
      const session = yield* restore(s);
      const res = yield* sendWith(s, session, target, init);
      if (res) return res;
    }
  },
  Effect.catchTag("SessionOver", (e) => Effect.succeed(unavailable(e.message))),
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
  Effect.catchTag("SessionOver", (e) =>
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
  // wants one names it). Answers 401 {"error":"SessionUnavailable"} when there
  // is no session to use; rejects when the call got no answer, or the session
  // can't be restored for now.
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

  // status says whether there is a session to use; rejects when it can't be
  // told for now.
  status(): Promise<SessionStatus> {
    return this.run("PdsSession.status", status(this.state));
  }
}
