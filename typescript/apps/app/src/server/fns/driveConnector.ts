import { createServerFn } from "@tanstack/react-start";
import type { DidString } from "@atproto/syntax";
import { Effect, Schema } from "effect";
import { BadRequest } from "@/server/effect/errors";
import { Did, orgFn, orgInput } from "@/server/effect/orgFn";
import { AppEnv } from "@/server/effect/services";
import { requireCan } from "@/server/group/access";
import { orgCanConnect } from "@/server/fns/orgClient";
import {
  connectorView,
  linkIdentities,
  reach,
} from "@/server/fns/connectorShared";

// The Google Drive connector's setup (src/server/connectors/drive.ts): an
// admin authorizes the group with the connectors' scopes
// (./connectors.ts), and at pear's consent page signs in to Google as a
// Workspace admin through the org's own OAuth client or Habitat's (pear
// keeps both). Once the group's session grants drive.google.com the app
// starts the connector and its first crawl.
//
// The connector sees what that admin sees in Drive.

const PROVIDER = "drive.google.com";

const driveModule = () =>
  Effect.gen(function* () {
    const env = yield* AppEnv;
    const mod = yield* Effect.promise(
      () => import("@/server/connectors/drive"),
    );
    return { env, mod };
  });

export const getDriveConnector = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("connectors.drive.get", function* ({ did, org }) {
      yield* requireCan(did, org, "configureConnectors");
      const { env, mod } = yield* driveModule();
      const available = yield* orgCanConnect(did, org, PROVIDER);
      return yield* connectorView(mod.drive, org, {
        available,
        webhook: false,
        usersWhat: "the domain's users",
        listUsers: async () =>
          (await mod.listDriveUsers(env, org)).map((u) => {
            const email = u.primaryEmail.toLowerCase();
            return { id: email, name: u.name?.fullName ?? email, email };
          }),
      });
    }),
  );

export const linkDriveIdentities = createServerFn({ method: "POST" })
  .validator(orgInput({ identities: Schema.Record(Schema.String, Did) }))
  .handler(
    orgFn("connectors.drive.link", function* ({ did, org }, data) {
      yield* requireCan(did, org, "configureConnectors");
      const { mod } = yield* driveModule();
      // Drive names users by email, in any case.
      const map: Record<string, DidString> = {};
      for (const [email, member] of Object.entries(data.identities)) {
        map[email.trim().toLowerCase()] = member;
      }
      return yield* linkIdentities(
        mod.drive,
        org,
        map,
        mod.driveIdentitiesSet,
        "Drive",
      );
    }),
  );

// syncDriveConnector reads Drive's changes feed now, rather than at the
// next poll.
export const syncDriveConnector = createServerFn({ method: "POST" })
  .validator(orgInput())
  .handler(
    orgFn("connectors.drive.sync", function* ({ did, org }) {
      yield* requireCan(did, org, "configureConnectors");
      const { env, mod } = yield* driveModule();
      if (
        !(yield* reach("reading the connector", () =>
          mod.drive.registryOf(env).hasGroup(org),
        ))
      ) {
        return yield* new BadRequest({
          message: "Start the Drive connector before syncing it.",
        });
      }
      yield* reach("syncing", () =>
        mod.drive.enqueue(env, org, mod.drivePollChanges()),
      );
      return {};
    }),
  );
