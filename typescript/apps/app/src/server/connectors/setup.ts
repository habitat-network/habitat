import type { Session } from "@atproto/oauth-client";
import type { DidString } from "@atproto/syntax";
import { Effect } from "effect";
import { DrizzleStateStore } from "internal/oauthClient";
import { getDb } from "@/db";
import { BadRequest, Forbidden } from "@/server/effect/errors";
import { AppEnv, CurrentSession, messageOf } from "@/server/effect/services";
import { requireCan } from "@/server/group/access";
import {
  connectorSessions,
  createConnectorOAuthClient,
  withLoginHint,
  type OAuthAppState,
} from "@/server/oauth";
import {
  connectorClientScope,
  connectorSpec,
  coversAll,
  enabledConnectors,
  lacksConnection,
  type ConnectorId,
  type ConnectorSpec,
} from "./catalog";
import { HOSTED, type Hosted } from "./host";

// How an admin sets up a connector for a group, one at a time, and where each
// connector stands.
//
// Each connector is an OAuth client of its own, with a session of its own for
// the group (connectorSessions). Setting one up is an OAuth flow for the group
// as that client: at pear's consent page the admin grants the connector what
// it asks for, and picks or connects its source. Pear narrows the session to
// what that admin may grant. One that can't run the connector is never stored,
// so it replaces none that can.

const connectorsOf = (env: Env) =>
  enabledConnectors(String(env.APP_CONNECTORS));

// reach makes a call to a connector's objects, or through them to pear or the
// source. What says what it was for, in the error the page shows.
export const reach = <A>(what: string, call: () => Promise<A>) =>
  Effect.tryPromise({
    try: call,
    catch: (cause) =>
      new BadRequest({ message: `${what}: ${messageOf(cause)}` }),
  });

// hostedOf loads the connector the app hosts for id.
const hostedOf = (id: ConnectorId) => Effect.promise(() => HOSTED[id]());

// enabledSpec is the connector id names, if the deployment runs it.
const enabledSpec = Effect.fn("enabledSpec")(function* (id: string) {
  const spec = connectorsOf(yield* AppEnv).find((c) => c.id === id);
  if (!spec) {
    return yield* new BadRequest({
      message: `Habitat has no ${id} connector here.`,
    });
  }
  return spec;
});

// ConnectorStatus is where one connector stands in a group:
//   - "running": it has a connection and syncs (one that reads with
//     members' connections runs once set up, with however many shared);
//   - "noConnection": it has a session, but no connection to read with;
//   - "notStarted": it has all it needs, but starting it failed;
//   - "notSetUp": it has no session that holds everything it asks for.
export type ConnectorStatus =
  "running" | "noConnection" | "notStarted" | "notSetUp";

export interface ConnectorState {
  id: ConnectorId;
  name: string;
  status: ConnectorStatus;
}

// ConnectorsNotice is what the connectors page tells an admin back from
// setting up a connector, if anything went wrong:
//   - "kept": the new session can't run it, and it keeps its previous one;
//   - "notGranted": the new session can't run it, and it has none that can;
//   - "noConnection": it got no connection to read with, which the admin
//     skipped at consent or their roles don't allow;
//   - "notStarted": it has its session, but starting it failed.
export interface ConnectorsNotice {
  connector?: ConnectorId;
  problem?: "kept" | "notGranted" | "noConnection" | "notStarted";
}

// startSetup begins the setup of a connector by did, and answers the URL the
// browser goes to next. It comes back to /oauth/callback (completeSetup).
export const startSetup = Effect.fn("startSetup")(function* (
  did: DidString,
  org: DidString,
  connector: string,
) {
  const env = yield* AppEnv;
  yield* requireCan(did, org, "configureConnectors");
  const spec = yield* enabledSpec(connector);
  const state: OAuthAppState = {
    kind: "connector",
    connector: spec.id,
    orgDid: org,
    memberDid: did,
  };
  const url = yield* reach(`Couldn't start setting up ${spec.name}`, () =>
    createConnectorOAuthClient(env, spec.id).authorize(org, {
      scope: connectorClientScope(spec),
      state: JSON.stringify(state),
    }),
  );
  return { redirectUrl: withLoginHint(url.toString(), did) };
});

// pendingFlow is the flow that began the request a callback answers.
const pendingFlow = Effect.fn("pendingFlow")(function* (
  state: string | undefined,
) {
  const env = yield* AppEnv;
  if (!state) return undefined;
  const pending = yield* reach("reading the pending sign-in", () =>
    new DrizzleStateStore(getDb(env), env.APP_CREDENTIALS_KEY).get(state),
  );
  return pending?.appState
    ? (JSON.parse(pending.appState) as OAuthAppState)
    : undefined;
});

// newSession completes the callback as the connector's client. The session is
// only handed back, not stored: the caller has yet to check it.
const newSession = Effect.fn("newSession")(function* (
  spec: ConnectorSpec,
  params: Record<string, string>,
) {
  const env = yield* AppEnv;
  let session: Session | undefined;
  const client = createConnectorOAuthClient(env, spec.id, {
    get: () => session,
    set: (_did, next) => void (session = next),
    del: () => void (session = undefined),
  });
  yield* reach(`Setting up ${spec.name} failed`, () =>
    client.callback(new URLSearchParams(params)),
  );
  // The callback stores the session before it succeeds.
  return session!;
});

// completeSetup finishes the setup of a connector that just came back to
// /oauth/callback, and says where to send the browser next. Undefined for any
// other flow, which it leaves untouched.
//
// Nothing changes for the group unless the member who began it is still the
// one signed in, still may configure connectors, and came back with a session
// of that group.
export const completeSetup = Effect.fn("completeSetup")(function* (
  params: Record<string, string>,
) {
  const flow = yield* pendingFlow(params.state);
  if (flow?.kind !== "connector") return undefined;
  const { data } = yield* CurrentSession;
  if (data.did !== flow.memberDid) return { to: "/login" } as const;
  const org = flow.orgDid as DidString;
  yield* requireCan(flow.memberDid, org, "configureConnectors");
  const spec = yield* enabledSpec(flow.connector);
  const session = yield* newSession(spec, params);
  if (session.tokenSet.sub !== org) {
    return yield* new Forbidden({
      message:
        "You signed in as a different identity than the group the connector is for",
    });
  }
  const problem = yield* adoptSession(org, spec, session);
  yield* Effect.logInfo("set up a connector", {
    org,
    connector: spec.id,
    by: flow.memberDid,
    problem,
  });
  const search: ConnectorsNotice = problem
    ? { connector: spec.id, problem }
    : {};
  return { to: "/g/$org/connectors", params: { org }, search } as const;
});

// adoptSession gives the connector its new session and starts it, or leaves
// everything as it was if the session doesn't hold all that the connector asks
// for. It returns what the admin should know, if anything.
const adoptSession = Effect.fn("adoptSession")(function* (
  org: DidString,
  spec: ConnectorSpec,
  session: Session,
) {
  const sessions = connectorSessions(yield* AppEnv, spec.id);
  if (!coversAll(session.tokenSet.scope, spec)) {
    const previous = yield* reach("reading the connector's session", () =>
      sessions.get(org),
    );
    if (coversAll(previous?.tokenSet.scope, spec)) return "kept";
    return lacksConnection(session.tokenSet.scope, spec)
      ? "noConnection"
      : "notGranted";
  }
  yield* reach("storing the connector's session", () =>
    sessions.set(org, session),
  );
  // The session is stored either way: a connector that didn't start says so,
  // and can be set up again.
  return yield* startConnector(org, spec).pipe(
    Effect.catch((e) =>
      Effect.logError("starting a connector failed", {
        org,
        connector: spec.id,
        error: e.message,
      }).pipe(Effect.as("notStarted" as const)),
    ),
  );
});

// startConnector starts a connector that has its session, with a connection
// the session may use for everything the connector does. It keeps the one the
// connector already uses if that is one of them. With none, the connector is
// left without a connection, and the answer is "noConnection".
const startConnector = Effect.fn("startConnector")(function* (
  org: DidString,
  spec: ConnectorSpec,
) {
  const env = yield* AppEnv;
  const hosted = yield* hostedOf(spec.id);
  let connection: string | undefined;
  // Members share their connections whenever they like, before or after: a
  // connector that reads with those lists them at each sync.
  if (!spec.memberConnections) {
    const listed = yield* reach("listing the connections", () =>
      hosted.usable(env, org),
    );
    const choices = listed
      .filter(
        (c) =>
          c.provider === spec.provider &&
          !c.member &&
          // One whose source has to be connected again stays listed.
          (c.status ?? "active") === "active" &&
          spec.actions.every((a) => c.actions?.includes(a)),
      )
      .map((c) => c.id);
    const current = yield* reach("reading the connector", () =>
      hosted.connection(env, org),
    );
    connection = choices.find((id) => id === current) ?? choices[0];
    if (!connection) {
      yield* reach("clearing the connection", () =>
        hosted.clearConnection(env, org),
      );
      return "noConnection" as const;
    }
  }
  yield* reach(`starting ${spec.name}`, () =>
    hosted.start(env, org, connection),
  );
});

// connectorStatus is where one connector stands, without changing anything.
export const connectorStatus = Effect.fn("connectorStatus")(function* <B>(
  org: DidString,
  hosted: Hosted<B>,
) {
  const env = yield* AppEnv;
  const spec = connectorSpec(hosted.id);
  const session = yield* reach("reading the connector's session", () =>
    connectorSessions(env, spec.id).get(org),
  );
  if (!coversAll(session?.tokenSet.scope, spec)) return "notSetUp" as const;
  if (!spec.memberConnections) {
    const connection = yield* reach("reading the connector", () =>
      hosted.connection(env, org),
    );
    if (!connection) return "noConnection" as const;
  }
  const running = yield* reach("reading the connector", () =>
    hosted.running(env, org),
  );
  return running ? ("running" as const) : ("notStarted" as const);
});

// connectorStates is where each connector of the deployment stands.
export const connectorStates = Effect.fn("connectorStates")(function* (
  org: DidString,
) {
  const specs = connectorsOf(yield* AppEnv);
  return yield* Effect.forEach(
    specs,
    Effect.fnUntraced(function* ({ id, name }) {
      const status = yield* connectorStatus(org, yield* hostedOf(id));
      return { id, name, status } satisfies ConnectorState;
    }),
    { concurrency: "unbounded" },
  );
});
