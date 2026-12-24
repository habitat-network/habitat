import { createServerFn } from "@tanstack/react-start";
import type { DidString } from "@atproto/syntax";
import { Effect, Schema } from "effect";
import { Did, orgFn, orgInput } from "@/server/effect/orgFn";
import { AppEnv } from "@/server/effect/services";
import { requireCan } from "@/server/group/access";
import { orgCanConnect } from "@/server/fns/orgClient";
import { connectorView, linkIdentities } from "@/server/fns/connectorShared";

// The GitHub connector's setup (src/server/connectors/github.ts): an admin
// authorizes the group with the connectors' scopes (./connectors.ts), and at
// pear's consent page installs a GitHub App on the organization: the org's
// own or Habitat's, whichever pear keeps. Once the group's session grants
// github.com the app starts the connector and its first crawl. The App's
// webhooks come to this Worker's webhook URL.

const PROVIDER = "github.com";

const githubModule = () =>
  Effect.gen(function* () {
    const env = yield* AppEnv;
    const mod = yield* Effect.promise(
      () => import("@/server/connectors/github"),
    );
    return { env, mod };
  });

export const getGitHubConnector = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("connectors.github.get", function* ({ did, org }) {
      yield* requireCan(did, org, "configureConnectors");
      const { env, mod } = yield* githubModule();
      const available = yield* orgCanConnect(did, org, PROVIDER);
      return yield* connectorView(mod.github, org, {
        available,
        webhook: true,
        usersWhat: "the organization's users",
        listUsers: async () =>
          (await mod.listGitHubUsers(env, org)).map((u) => ({
            id: String(u.id),
            name: u.login,
            email: u.email ?? "",
          })),
      });
    }),
  );

export const linkGitHubIdentities = createServerFn({ method: "POST" })
  .validator(orgInput({ identities: Schema.Record(Schema.String, Did) }))
  .handler(
    orgFn("connectors.github.link", function* ({ did, org }, data) {
      yield* requireCan(did, org, "configureConnectors");
      const { mod } = yield* githubModule();
      const map: Record<string, DidString> = { ...data.identities };
      return yield* linkIdentities(
        mod.github,
        org,
        map,
        mod.githubIdentitiesSet,
        "GitHub",
      );
    }),
  );
