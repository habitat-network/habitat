import { createServerFn } from "@tanstack/react-start";
import type { DidString } from "@atproto/syntax";
import { Effect, Schema } from "effect";
import { BadRequest } from "@/server/effect/errors";
import { Did, orgFn, orgInput } from "@/server/effect/orgFn";
import { AppEnv } from "@/server/effect/services";
import { requireCan } from "@/server/group/access";
import { orgCanConnect } from "@/server/fns/orgClient";
import type { SourceUserView } from "@/server/fns/connectors";

// The GitHub connector's setup (src/server/connectors/github.ts): an admin
// authorizes the group with the connectors' scopes (./connectors.ts), and at
// pear's consent page installs a GitHub App on the organization: the org's
// own or Habitat's, whichever pear keeps. Once the group's session grants
// github.com the app starts the connector and its first crawl. The App's
// webhooks come to this Worker's webhook URL.

const PROVIDER = "github.com";

export interface GitHubConnectorView {
  // Whether pear has a GitHub App to install on the organization.
  available: boolean;
  connected: boolean;
  connection: string | null;
  // Where the GitHub App sends the organization's webhooks.
  webhookUrl: string;
  // The group connected through Habitat's GitHub App, whose events arrive at
  // the one URL Habitat set it up with and are routed to the group by the
  // installation: the org has no URL to set.
  sharedApp: boolean;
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

export const getGitHubConnector = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("connectors.github.get", function* ({ did, org }) {
      yield* requireCan(did, org, "configureConnectors");
      const { env, mod } = yield* githubModule();
      const available = yield* orgCanConnect(did, org, PROVIDER);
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
        available,
        connected,
        connection: source?.connection ?? null,
        webhookUrl: `${env.APP_BASE_URL}/connectors/github/webhook/${org}`,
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
