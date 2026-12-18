import { createServerFn } from "@tanstack/react-start";
import type { DidString } from "@atproto/syntax";
import { Effect, Schema } from "effect";
import { BadRequest } from "@/server/effect/errors";
import { Did, orgFn, orgInput } from "@/server/effect/orgFn";
import { AppEnv } from "@/server/effect/services";
import { requireCan } from "@/server/group/access";
import { orgCanConnect } from "@/server/fns/orgClient";
import type { SourceUserView } from "@/server/fns/connectors";

// The Google Drive connector's setup (src/server/connectors/drive.ts): an
// admin authorizes the group with the connectors' scopes
// (./connectors.ts), and at pear's consent page signs in to Google as a
// Workspace admin through the org's own OAuth client or Habitat's (pear
// keeps both). Once the group's session grants drive.google.com the app
// starts the connector and its first crawl.
//
// The connector sees what that admin sees in Drive.

const PROVIDER = "drive.google.com";

export interface DriveConnectorView {
  // Whether pear has a Google OAuth client to connect the org with.
  available: boolean;
  connected: boolean;
  connection: string | null;
  // The domain's users, keyed by email: Drive names users by email.
  users: SourceUserView[];
  usersError: string | null;
  identities: Record<string, string>;
}

const driveModule = () =>
  Effect.gen(function* () {
    const env = yield* AppEnv;
    const mod = yield* Effect.promise(
      () => import("@/server/connectors/drive"),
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

export const getDriveConnector = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("connectors.drive.get", function* ({ did, org }) {
      yield* requireCan(did, org, "configureConnectors");
      const { env, mod } = yield* driveModule();
      const available = yield* orgCanConnect(did, org, PROVIDER);
      const group = mod.driveGroup(env, org);
      const connected = yield* reach("reading the connector", () =>
        mod.driveRegistry(env).hasGroup(org),
      );
      const source = connected
        ? ((yield* reach("reading the connector", () =>
            group.getSetting("source"),
          )) as { connection?: string } | undefined)
        : undefined;
      const identities = connected
        ? yield* reach("reading the connector", () => group.identities())
        : {};
      const view: DriveConnectorView = {
        available,
        connected,
        connection: source?.connection ?? null,
        users: [],
        usersError: null,
        identities,
      };
      if (connected) {
        yield* reach("listing the domain's users", () =>
          mod.listDriveUsers(env, org),
        ).pipe(
          Effect.map((users) => {
            view.users = users.map((u) => {
              const email = u.primaryEmail.toLowerCase();
              return { id: email, name: u.name?.fullName ?? email, email };
            });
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

export const linkDriveIdentities = createServerFn({ method: "POST" })
  .validator(orgInput({ identities: Schema.Record(Schema.String, Did) }))
  .handler(
    orgFn("connectors.drive.link", function* ({ did, org }, data) {
      yield* requireCan(did, org, "configureConnectors");
      const { env, mod } = yield* driveModule();
      if (
        !(yield* reach("reading the connector", () =>
          mod.driveRegistry(env).hasGroup(org),
        ))
      ) {
        return yield* new BadRequest({
          message: "Start the Drive connector before linking its users.",
        });
      }
      // Drive names users by email, in any case.
      const map: Record<string, DidString> = {};
      for (const [email, member] of Object.entries(data.identities)) {
        map[email.trim().toLowerCase()] = member;
      }
      yield* reach("linking identities", () =>
        mod.enqueueDrive(env, org, mod.driveIdentitiesSet(map)),
      );
      return { linked: Object.keys(map).length };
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
          mod.driveRegistry(env).hasGroup(org),
        ))
      ) {
        return yield* new BadRequest({
          message: "Start the Drive connector before syncing it.",
        });
      }
      yield* reach("syncing", () =>
        mod.enqueueDrive(env, org, mod.drivePollChanges()),
      );
      return {};
    }),
  );
