import type { DidString } from "@atproto/syntax";
import { network } from "api";
import { Effect } from "effect";
import type { Hosted, Work } from "@/server/connectors/host";
import { connectorStatus } from "@/server/connectors/setup";
import { BadRequest } from "@/server/effect/errors";
import { AppEnv } from "@/server/effect/services";
import type { SourceUserView } from "@/server/fns/connectors";
import { Xrpc } from "@/server/xrpc/client";

// The bodies the connectors' server functions share (./slackConnector.ts
// and its siblings keep their own createServerFn calls, which TanStack
// Start extracts at module top level).

export const reach = <A>(what: string, call: () => Promise<A>) =>
  Effect.tryPromise({
    try: call,
    catch: (cause) =>
      new BadRequest({
        message: `${what}: ${cause instanceof Error ? cause.message : String(cause)}`,
      }),
  });

// SourceConnectorView is what a source connector's page reads.
export interface SourceConnectorView {
  // Whether pear has an app or OAuth client to connect the org with.
  available: boolean;
  // Whether the connector runs (connectorStatus).
  connected: boolean;
  connection: string | null;
  // Where the source's own app sends the org's events. Only for a source
  // with webhooks.
  webhookUrl?: string;
  // The group connected through Habitat's app, whose events arrive at the
  // one URL Habitat set it up with and are routed to the group by the
  // source's account: the org has no URL to set. Only for a source with
  // webhooks.
  sharedApp?: boolean;
  users: SourceUserView[];
  usersError: string | null;
  identities: Record<string, string>;
}

export interface ConnectorViewOptions {
  // Whether pear can connect the org now (orgCanConnect).
  available: boolean;
  // Whether the source sends webhooks to this Worker.
  webhook: boolean;
  // What listUsers lists, for its error message.
  usersWhat: string;
  listUsers(): Promise<SourceUserView[]>;
}

// connectorView reads a source connector's state in the group, for its page.
// A source's users that can't be listed leave usersError, not a failure.
export const connectorView = <B>(
  hosted: Hosted<B>,
  org: DidString,
  opts: ConnectorViewOptions,
) =>
  Effect.gen(function* () {
    const env = yield* AppEnv;
    const group = hosted.groupOf(env, org);
    const connected = (yield* connectorStatus(org, hosted)) === "running";
    const connection = connected
      ? yield* reach("reading the connector", () => hosted.connection(env, org))
      : undefined;
    const view: SourceConnectorView = {
      available: opts.available,
      connected,
      connection: connection ?? null,
      users: [],
      usersError: null,
      identities: connected
        ? yield* reach("reading the connector", () => group.identities())
        : {},
    };
    if (opts.webhook) {
      view.webhookUrl = `${env.APP_BASE_URL}/connectors/${hosted.id}/webhook/${org}`;
      view.sharedApp = connected
        ? yield* reach("reading the connector", () =>
            group.sharedWebhookAccount(),
          ).pipe(
            Effect.map((account) => account !== null),
            Effect.orElseSucceed(() => false),
          )
        : false;
    }
    if (connected) {
      yield* reach(`listing ${opts.usersWhat}`, opts.listUsers).pipe(
        Effect.map((users) => {
          view.users = users;
        }),
        Effect.catchTag("BadRequest", (e) =>
          Effect.sync(() => {
            view.usersError = e.message;
          }),
        ),
      );
    }
    return view;
  });

// requireRunning fails with message unless the connector runs in the group.
export const requireRunning = <B>(
  hosted: Hosted<B>,
  org: DidString,
  message: string,
) =>
  Effect.gen(function* () {
    const env = yield* AppEnv;
    const running = yield* reach("reading the connector", () =>
      hosted.registryOf(env).hasGroup(org),
    );
    if (!running) return yield* new BadRequest({ message });
  });

// linkIdentities queues the map of source users to members for the running
// connector. name is the connector's, for the error.
export const linkIdentities = <B>(
  hosted: Hosted<B>,
  org: DidString,
  map: Record<string, DidString>,
  identitiesSet: (map: Record<string, DidString>) => Work<B>[],
  name: string,
) =>
  Effect.gen(function* () {
    const env = yield* AppEnv;
    yield* requireRunning(
      hosted,
      org,
      `Start the ${name} connector before linking its users.`,
    );
    yield* reach("linking identities", () =>
      hosted.enqueue(env, org, identitiesSet(map)),
    );
    return { linked: Object.keys(map).length };
  });

// MemberConnectionView is one of the caller's own connections.
export interface MemberConnectionView {
  id: string;
  account: string | null;
  status: string;
  shared: boolean;
}

// myConnections is the caller's own connections to provider in org:
// listConnections lists the org's and the caller's member connections.
export const myConnections = (
  did: DidString,
  org: DidString,
  provider: string,
) =>
  Effect.gen(function* () {
    const pear = (yield* Xrpc).asUser(did).atHost;
    const { connections } = yield* pear.call(
      network.habitat.credential.listConnections.main,
      { params: { org } },
    );
    return connections
      .filter((c) => c.provider === provider && c.owner === "member")
      .map((c): MemberConnectionView => ({
        id: c.id,
        account: c.account ?? null,
        status: c.status,
        shared: c.shared,
      }));
  });

// setMemberShared lets the org's connectors read with the caller's own
// connection, or stops them (pear lets only the connection's member change
// it). A connector that reads with members' connections, running in the
// group, then syncs at once rather than at its next poll, so what the
// member shared, or stopped sharing, shows up or goes now.
export const setMemberShared = <B>(
  hosted: Hosted<B>,
  did: DidString,
  org: DidString,
  id: string,
  shared: boolean,
  syncStart: () => Work<B>[],
) =>
  Effect.gen(function* () {
    const env = yield* AppEnv;
    const pear = (yield* Xrpc).asUser(did).atHost;
    yield* pear.call(network.habitat.credential.setShared.main, {
      body: { org, id, shared },
    });
    yield* Effect.logInfo("set a member's connection shared", {
      org,
      connector: hosted.id,
      connection: id,
      shared,
    });
    // The change is made: a sync that can't be queued now waits for the
    // next poll rather than failing it.
    yield* Effect.gen(function* () {
      if (
        yield* reach("reading the connector", () =>
          hosted.registryOf(env).hasGroup(org),
        )
      ) {
        yield* reach("syncing", () => hosted.enqueue(env, org, syncStart()));
      }
    }).pipe(
      Effect.catchTag("BadRequest", (e) =>
        Effect.logWarning("couldn't sync after a share change", {
          org,
          connector: hosted.id,
          error: e.message,
        }),
      ),
    );
    return { shared };
  });
