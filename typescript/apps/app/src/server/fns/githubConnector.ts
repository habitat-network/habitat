import { createServerFn } from "@tanstack/react-start";
import type { DidString } from "@atproto/syntax";
import { network } from "api";
import { Effect, Schema } from "effect";
import { BadRequest } from "@/server/effect/errors";
import { Did, orgFn, orgInput } from "@/server/effect/orgFn";
import { AppEnv } from "@/server/effect/services";
import { requireCan } from "@/server/group/access";
import { Xrpc } from "@/server/xrpc/client";
import type { SourceUserView } from "@/server/fns/connectors";

// The GitHub connector's setup (src/server/connectors/github.ts), made by an
// admin in two steps:
// 1. the group's own GitHub App, which the admin registers on the
//    organization with this page's webhook URL and pear's callback as its
//    Setup URL, saved as a credential integration
//    (network.habitat.credential.putIntegration, which needs the manage
//    action on github.com): its private key, webhook secret and slug go to
//    pear. Each group brings its own App, as with Slack (findings doc);
// 2. authorizing the group with the connectors' scopes (./connectors.ts):
//    at pear's consent page the admin installs that App on the
//    organization, GitHub sends them back to pear, and once the group's
//    session grants github.com the app starts the connector and its first
//    crawl.

const PROVIDER = "github.com";
const INTEGRATION_NAME = "GitHub App";

export interface GitHubConnectorView {
  // The group's GitHub App, once saved.
  app: { integration: string; clientId: string } | null;
  connected: boolean;
  connection: string | null;
  // What the admin enters in the GitHub App's settings.
  webhookUrl: string;
  setupUrl: string;
  users: SourceUserView[];
  usersError: string | null;
  identities: Record<string, string>;
}

const githubModule = () =>
  Effect.gen(function* () {
    const env = yield* AppEnv;
    const mod = yield* Effect.promise(
      () => import("@/server/connectors/github"),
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

// redirectUrl is where GitHub sends the admin back after installing the App
// (its Setup URL):
// pear, which finishes the connection during consent.
const redirectUrl = (habitat: string) =>
  `${habitat.replace(/\/+$/, "")}/oauth/credential-callback`;

export const getGitHubConnector = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("connectors.github.get", function* ({ did, org }) {
      yield* requireCan(did, org, "configureConnectors");
      const { env, mod } = yield* githubModule();
      const pear = (yield* Xrpc).asUser(did).atHost;
      const { integrations } = yield* pear.call(
        network.habitat.credential.listIntegrations.main,
        { params: { org } },
      );
      const app = integrations.find(
        (i) => i.provider === PROVIDER && i.name === INTEGRATION_NAME,
      );
      const group = mod.githubGroup(env, org);
      const connected = yield* reach("reading the connector", () =>
        mod.githubRegistry(env).hasGroup(org),
      );
      const source = connected
        ? ((yield* reach("reading the connector", () =>
            group.getSetting("source"),
          )) as { connection?: string } | undefined)
        : undefined;
      const view: GitHubConnectorView = {
        app: app ? { integration: app.id, clientId: app.clientId } : null,
        connected,
        connection: source?.connection ?? null,
        webhookUrl: `${env.APP_BASE_URL}/connectors/github/webhook/${org}`,
        setupUrl: redirectUrl(env.APP_HABITAT_URL),
        users: [],
        usersError: null,
        identities: connected
          ? yield* reach("reading the connector", () => group.identities())
          : {},
      };
      if (connected) {
        yield* reach("listing the organization's users", () =>
          mod.listGitHubUsers(env, org),
        ).pipe(
          Effect.map((users) => {
            view.users = users.map((u) => ({
              id: String(u.id),
              name: u.login,
              email: u.email ?? "",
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

export const saveGitHubApp = createServerFn({ method: "POST" })
  .validator(
    orgInput({
      clientId: Schema.String,
      slug: Schema.String,
      privateKey: Schema.String,
      webhookSecret: Schema.String,
    }),
  )
  .handler(
    orgFn("connectors.github.saveApp", function* ({ did, org }, data) {
      yield* requireCan(did, org, "configureConnectors");
      const clientId = data.clientId.trim();
      const slug = data.slug.trim();
      const privateKey = data.privateKey.trim();
      if (!clientId || !slug || !privateKey || !data.webhookSecret) {
        return yield* new BadRequest({
          message:
            "The GitHub App's client ID, slug, private key and webhook secret are all needed.",
        });
      }
      const pear = (yield* Xrpc).asUser(did).atHost;
      // The slug is not secret, but an integration has no other field for
      // it (findings doc).
      const { integration } = yield* pear.call(
        network.habitat.credential.putIntegration.main,
        {
          body: {
            org,
            provider: PROVIDER,
            name: INTEGRATION_NAME,
            clientId,
            secrets: [
              { name: "private_key", value: privateKey },
              { name: "webhook_secret", value: data.webhookSecret },
              { name: "slug", value: slug },
            ],
          },
        },
      );
      return { integration: integration.id };
    }),
  );

export const linkGitHubIdentities = createServerFn({ method: "POST" })
  .validator(orgInput({ identities: Schema.Record(Schema.String, Did) }))
  .handler(
    orgFn("connectors.github.link", function* ({ did, org }, data) {
      yield* requireCan(did, org, "configureConnectors");
      const { env, mod } = yield* githubModule();
      if (
        !(yield* reach("reading the connector", () =>
          mod.githubRegistry(env).hasGroup(org),
        ))
      ) {
        return yield* new BadRequest({
          message: "Start the GitHub connector before linking its users.",
        });
      }
      const map: Record<string, DidString> = { ...data.identities };
      yield* reach("linking identities", () =>
        mod.enqueueGitHub(env, org, mod.githubIdentitiesSet(map)),
      );
      return { linked: Object.keys(map).length };
    }),
  );
