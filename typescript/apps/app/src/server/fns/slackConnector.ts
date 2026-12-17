import { createServerFn } from "@tanstack/react-start";
import type { DidString } from "@atproto/syntax";
import { network } from "api";
import { Effect, Schema } from "effect";
import { BadRequest } from "@/server/effect/errors";
import { Did, orgFn, orgInput } from "@/server/effect/orgFn";
import { AppEnv } from "@/server/effect/services";
import { requireCan } from "@/server/group/access";
import { clientMetadata } from "@/server/oauth";
import { Xrpc } from "@/server/xrpc/client";
import type { SourceUserView } from "@/server/fns/connectors";

// The Slack connector's setup (src/server/connectors/slack.ts), made by an
// admin in four steps:
// 1. the group's own Slack app, an internal app the admin creates at
//    api.slack.com with this page's Request URL and redirect URL, saved as
//    a credential integration (network.habitat.credential.putIntegration):
//    its client secret and signing secret go to pear. Each group brings its
//    own app because Slack limits distributed apps' history reads to one a
//    minute (findings doc, 53);
// 2. installing that app into the workspace: pear builds Slack's install
//    page (startConnection), Slack redirects back to this app's callback
//    route, and the same admin finishes it (completeConnection);
// 3. a grant of the connection to this app, for the proxy and the Events
//    API signature checks;
// 4. the connector's setup and first crawl.

const PROVIDER = "slack";
const INTEGRATION_NAME = "Slack app";
const CONNECTION_NAME = "Slack";

export interface SlackConnectorView {
  // The group's Slack app, once saved.
  app: { integration: string; clientId: string } | null;
  connected: boolean;
  connection: string | null;
  // What the admin enters in the Slack app's settings.
  requestUrl: string;
  redirectUrl: string;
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

const redirectUrl = (base: string, org: string): `${string}:${string}` =>
  `${base}/g/${encodeURIComponent(org)}/connectors/slack/callback` as `${string}:${string}`;

export const getSlackConnector = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("connectors.slack.get", function* ({ did, org }) {
      yield* requireCan(did, org, "configureConnectors");
      const { env, mod } = yield* slackModule();
      const pear = (yield* Xrpc).asUser(did).atHost;
      const { integrations } = yield* pear.call(
        network.habitat.credential.listIntegrations.main,
        { params: { org } },
      );
      const app = integrations.find(
        (i) => i.provider === PROVIDER && i.name === INTEGRATION_NAME,
      );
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
        app: app ? { integration: app.id, clientId: app.clientId } : null,
        connected,
        connection: source?.connection ?? null,
        requestUrl: `${env.APP_BASE_URL}/connectors/slack/webhook/${org}`,
        redirectUrl: redirectUrl(env.APP_BASE_URL, org),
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

export const saveSlackApp = createServerFn({ method: "POST" })
  .validator(
    orgInput({
      clientId: Schema.String,
      clientSecret: Schema.String,
      signingSecret: Schema.String,
    }),
  )
  .handler(
    orgFn("connectors.slack.saveApp", function* ({ did, org }, data) {
      yield* requireCan(did, org, "configureConnectors");
      const clientId = data.clientId.trim();
      if (!clientId || !data.clientSecret || !data.signingSecret) {
        return yield* new BadRequest({
          message:
            "The Slack app's client ID, client secret and signing secret are all needed.",
        });
      }
      const pear = (yield* Xrpc).asUser(did).atHost;
      const { integration } = yield* pear.call(
        network.habitat.credential.putIntegration.main,
        {
          body: {
            org,
            provider: PROVIDER,
            name: INTEGRATION_NAME,
            clientId,
            secrets: [
              { name: "client_secret", value: data.clientSecret },
              { name: "signing_secret", value: data.signingSecret },
            ],
          },
        },
      );
      return { integration: integration.id };
    }),
  );

// startSlackConnection returns Slack's install page for the group's app.
export const startSlackConnection = createServerFn({ method: "POST" })
  .validator(orgInput())
  .handler(
    orgFn("connectors.slack.start", function* ({ did, org }) {
      yield* requireCan(did, org, "configureConnectors");
      const env = yield* AppEnv;
      const pear = (yield* Xrpc).asUser(did).atHost;
      const { integrations } = yield* pear.call(
        network.habitat.credential.listIntegrations.main,
        { params: { org } },
      );
      const app = integrations.find(
        (i) => i.provider === PROVIDER && i.name === INTEGRATION_NAME,
      );
      if (!app) {
        return yield* new BadRequest({ message: "Save the Slack app first." });
      }
      const { authorizationUrl } = yield* pear.call(
        network.habitat.credential.startConnection.main,
        {
          body: {
            org,
            provider: PROVIDER,
            name: CONNECTION_NAME,
            integration: app.id,
            redirectUri: redirectUrl(env.APP_BASE_URL, org),
          },
        },
      );
      return { authorizationUrl };
    }),
  );

// completeSlackConnection finishes the install with Slack's redirect, grants
// the connection to this app and starts the first crawl.
export const completeSlackConnection = createServerFn({ method: "POST" })
  .validator(orgInput({ callback: Schema.String }))
  .handler(
    orgFn("connectors.slack.complete", function* ({ did, org }, data) {
      yield* requireCan(did, org, "configureConnectors");
      const env = yield* AppEnv;
      const consumer = clientMetadata(env.APP_BASE_URL).client_id;
      if (!consumer) {
        return yield* new BadRequest({ message: "The app has no client_id." });
      }
      const pear = (yield* Xrpc).asUser(did).atHost;
      const { connection } = yield* pear.call(
        network.habitat.credential.completeConnection.main,
        { body: { org, callback: data.callback.replace(/^\?/, "") } },
      );
      yield* pear.call(network.habitat.credential.grant.main, {
        body: {
          org,
          connection: connection.id,
          consumer,
          actions: ["proxy", "verify"],
        },
      });
      const { mod } = yield* slackModule();
      yield* reach("setting up the connector", async () => {
        await mod
          .slackGroup(env, org)
          .setSetting("source", { connection: connection.id });
        await mod.slackRegistry(env).addGroup(org);
        await mod.enqueueSlack(env, org, mod.slackCrawlStart());
      });
      yield* Effect.logInfo("connected Slack", {
        org,
        connection: connection.id,
      });
      return { connection: connection.id };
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
          message: "Connect Slack before linking its users.",
        });
      }
      const map: Record<string, DidString> = { ...data.identities };
      yield* reach("linking identities", () =>
        mod.enqueueSlack(env, org, mod.slackIdentitiesSet(map)),
      );
      return { linked: Object.keys(map).length };
    }),
  );
