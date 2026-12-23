import { createServerFn } from "@tanstack/react-start";
import type { DidString } from "@atproto/syntax";
import { Effect, Schema } from "effect";
import { Did, orgFn, orgInput } from "@/server/effect/orgFn";
import { requireCan } from "@/server/group/access";
import { linkIdentities } from "@/server/fns/connectorShared";

// The Gong connector's setup (src/server/connectors/gong.ts, which also has
// the bodies of these functions): an admin authorizes the group with the
// connectors' scopes (./connectors.ts), and at pear's consent page signs in
// to Gong as a tech admin, through the org's own Gong integration or
// Habitat's (pear keeps both). Once the group's session grants gong.io the
// app starts the connector and its first sync.

const gongModule = () =>
  Effect.promise(() => import("@/server/connectors/gong"));

export const getGongConnector = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("connectors.gong.get", function* ({ did, org }) {
      const mod = yield* gongModule();
      return yield* mod.gongView(did, org);
    }),
  );

export const linkGongIdentities = createServerFn({ method: "POST" })
  .validator(orgInput({ identities: Schema.Record(Schema.String, Did) }))
  .handler(
    orgFn("connectors.gong.link", function* ({ did, org }, data) {
      yield* requireCan(did, org, "configureConnectors");
      const mod = yield* gongModule();
      const map: Record<string, DidString> = { ...data.identities };
      return yield* linkIdentities(
        mod.gong,
        org,
        map,
        mod.gongIdentitiesSet,
        "Gong",
      );
    }),
  );

// syncGongConnector reads recent calls and who may see whose now, rather
// than when they are next due.
export const syncGongConnector = createServerFn({ method: "POST" })
  .validator(orgInput())
  .handler(
    orgFn("connectors.gong.sync", function* ({ did, org }) {
      const mod = yield* gongModule();
      return yield* mod.syncGong(did, org);
    }),
  );

// setGongSince sets how far back calls are mirrored: an ISO date-time.
export const setGongSince = createServerFn({ method: "POST" })
  .validator(orgInput({ since: Schema.String }))
  .handler(
    orgFn("connectors.gong.since", function* ({ did, org }, { since }) {
      const mod = yield* gongModule();
      return yield* mod.chooseGongSince(did, org, since);
    }),
  );
