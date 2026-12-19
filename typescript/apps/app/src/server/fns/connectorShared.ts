import type { DidString } from "@atproto/syntax";
import { Effect } from "effect";
import type { Hosted, Work } from "@/server/connectors/host";
import { BadRequest } from "@/server/effect/errors";
import { AppEnv } from "@/server/effect/services";
import type { SourceUserView } from "@/server/fns/connectors";

// The bodies the Slack, GitHub and Drive server functions share
// (./slackConnector.ts and its siblings keep their own createServerFn calls,
// which TanStack Start extracts at module top level).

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
    const connected = yield* reach("reading the connector", () =>
      hosted.registryOf(env).hasGroup(org),
    );
    const source = connected
      ? ((yield* reach("reading the connector", () =>
          group.getSetting("source"),
        )) as { connection?: string } | undefined)
      : undefined;
    const view: SourceConnectorView = {
      available: opts.available,
      connected,
      connection: source?.connection ?? null,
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
    if (
      !(yield* reach("reading the connector", () =>
        hosted.registryOf(env).hasGroup(org),
      ))
    ) {
      return yield* new BadRequest({
        message: `Start the ${name} connector before linking its users.`,
      });
    }
    yield* reach("linking identities", () =>
      hosted.enqueue(env, org, identitiesSet(map)),
    );
    return { linked: Object.keys(map).length };
  });
