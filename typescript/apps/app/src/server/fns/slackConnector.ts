import { createServerFn } from "@tanstack/react-start";
import type { DidString } from "@atproto/syntax";
import { Effect, Schema } from "effect";
import { Did, orgFn, orgInput } from "@/server/effect/orgFn";
import { AppEnv } from "@/server/effect/services";
import { requireCan } from "@/server/group/access";
import { orgCanConnect } from "@/server/fns/orgClient";
import { connectorView, linkIdentities } from "@/server/fns/connectorShared";

// The Slack connector's setup (src/server/connectors/slack.ts): an admin
// authorizes the group with the connectors' scopes (./connectors.ts), and at
// pear's consent page installs a Slack app into the workspace: the org's own
// or Habitat's, whichever pear keeps (an org's own app avoids Slack's limit
// of one history read a minute for distributed apps, findings doc 53). Once
// the group's session grants slack.com the app starts the connector and its
// first crawl. The app's events come to this Worker's Request URL.

const PROVIDER = "slack.com";

const slackModule = () =>
  Effect.gen(function* () {
    const env = yield* AppEnv;
    const mod = yield* Effect.promise(
      () => import("@/server/connectors/slack"),
    );
    return { env, mod };
  });

export const getSlackConnector = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("connectors.slack.get", function* ({ did, org }) {
      yield* requireCan(did, org, "configureConnectors");
      const { env, mod } = yield* slackModule();
      const available = yield* orgCanConnect(did, org, PROVIDER);
      return yield* connectorView(mod.slack, org, {
        available,
        webhook: true,
        usersWhat: "the workspace's users",
        listUsers: async () =>
          (await mod.listSlackUsers(env, org))
            .filter((u) => !u.is_bot && !u.deleted && u.id !== "USLACKBOT")
            .map((u) => ({
              id: u.id,
              name: u.real_name || u.name,
              email: u.profile?.email ?? "",
            })),
      });
    }),
  );

export const linkSlackIdentities = createServerFn({ method: "POST" })
  .validator(orgInput({ identities: Schema.Record(Schema.String, Did) }))
  .handler(
    orgFn("connectors.slack.link", function* ({ did, org }, data) {
      yield* requireCan(did, org, "configureConnectors");
      const { mod } = yield* slackModule();
      const map: Record<string, DidString> = { ...data.identities };
      return yield* linkIdentities(
        mod.slack,
        org,
        map,
        mod.slackIdentitiesSet,
        "Slack",
      );
    }),
  );
