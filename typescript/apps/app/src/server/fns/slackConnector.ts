import { createServerFn } from "@tanstack/react-start";
import type { DidString } from "@atproto/syntax";
import { Effect, Schema } from "effect";
import { BadRequest } from "@/server/effect/errors";
import { Did, orgFn, orgInput } from "@/server/effect/orgFn";
import { AppEnv } from "@/server/effect/services";
import { requireCan } from "@/server/group/access";
import { orgCanConnect } from "@/server/fns/orgClient";
import type { SourceUserView } from "@/server/fns/connectors";

// The Slack connector's setup (src/server/connectors/slack.ts): an admin
// authorizes the group with the connectors' scopes (./connectors.ts), and at
// pear's consent page installs a Slack app into the workspace: the org's own
// or Habitat's, whichever pear keeps (an org's own app avoids Slack's limit
// of one history read a minute for distributed apps, findings doc 53). Once
// the group's session grants slack.com the app starts the connector and its
// first crawl. The app's events come to this Worker's Request URL.

const PROVIDER = "slack.com";

export interface SlackConnectorView {
  // Whether pear has a Slack app to install for the org.
  available: boolean;
  connected: boolean;
  connection: string | null;
  // Where the Slack app sends the org's events (its Request URL).
  requestUrl: string;
  // The group connected through Habitat's Slack app, whose events arrive at
  // the one URL Habitat set it up with and are routed to the group by the
  // workspace: the org has no URL to set.
  sharedApp: boolean;
  users: SourceUserView[];
  usersError: string | null;
  identities: Record<string, string>;
}

const slackModule = () =>
  Effect.gen(function* () {
    const env = yield* AppEnv;
    const mod = yield* Effect.promise(
      () => import("@/server/connectors/slack"),
    );
    return { env, mod };
  });

const reach = <A>(what: string, call: () => Promise<A>) =>
  Effect.tryPromise({
    try: call,
    catch: (cause) =>
      new BadRequest({
        message: `${what}: ${cause instanceof Error ? cause.message : String(cause)}`,
      }),
  });

export const getSlackConnector = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("connectors.slack.get", function* ({ did, org }) {
      yield* requireCan(did, org, "configureConnectors");
      const { env, mod } = yield* slackModule();
      const available = yield* orgCanConnect(did, org, PROVIDER);
      const group = mod.slackGroup(env, org);
      const connected = yield* reach("reading the connector", () =>
        mod.slackRegistry(env).hasGroup(org),
      );
      const source = connected
        ? ((yield* reach("reading the connector", () =>
            group.getSetting("source"),
          )) as { connection?: string } | undefined)
        : undefined;
      const view: SlackConnectorView = {
        available,
        connected,
        connection: source?.connection ?? null,
        requestUrl: `${env.APP_BASE_URL}/connectors/slack/webhook/${org}`,
        sharedApp: connected
          ? yield* reach("reading the connector", () =>
              group.sharedWebhookAccount(),
            ).pipe(
              Effect.map((account) => account !== null),
              Effect.orElseSucceed(() => false),
            )
          : false,
        users: [],
        usersError: null,
        identities: connected
          ? yield* reach("reading the connector", () => group.identities())
          : {},
      };
      if (connected) {
        yield* reach("listing the workspace's users", () =>
          mod.listSlackUsers(env, org),
        ).pipe(
          Effect.map((users) => {
            view.users = users
              .filter((u) => !u.is_bot && !u.deleted && u.id !== "USLACKBOT")
              .map((u) => ({
                id: u.id,
                name: u.real_name || u.name,
                email: u.profile?.email ?? "",
              }));
          }),
          Effect.catchTag("BadRequest", (e) =>
            Effect.sync(() => {
              view.usersError = e.message;
            }),
          ),
        );
      }
      return view;
    }),
  );

export const linkSlackIdentities = createServerFn({ method: "POST" })
  .validator(orgInput({ identities: Schema.Record(Schema.String, Did) }))
  .handler(
    orgFn("connectors.slack.link", function* ({ did, org }, data) {
      yield* requireCan(did, org, "configureConnectors");
      const { env, mod } = yield* slackModule();
      if (
        !(yield* reach("reading the connector", () =>
          mod.slackRegistry(env).hasGroup(org),
        ))
      ) {
        return yield* new BadRequest({
          message: "Start the Slack connector before linking its users.",
        });
      }
      const map: Record<string, DidString> = { ...data.identities };
      yield* reach("linking identities", () =>
        mod.enqueueSlack(env, org, mod.slackIdentitiesSet(map)),
      );
      return { linked: Object.keys(map).length };
    }),
  );
