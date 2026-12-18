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

// The Google Drive connector's setup (src/server/connectors/drive.ts), made
// by an admin in two steps:
// 1. the org's own Google OAuth client (an internal app in its Google
//    Cloud project, with pear's callback as a redirect URI), saved as a
//    credential integration (network.habitat.credential.putIntegration,
//    which needs the manage action on drive.google.com): its client secret
//    goes to pear;
// 2. authorizing the group with the connectors' scopes (./connectors.ts):
//    at pear's consent page a Workspace admin signs in to Google and
//    consents, and once the group's session grants drive.google.com the
//    app starts the connector and its first crawl.
//
// The connector sees what that admin sees in Drive.

const PROVIDER = "drive.google.com";
const INTEGRATION_NAME = "Google OAuth client";

export interface DriveConnectorView {
  // The org's Google OAuth client, once saved.
  app: { integration: string; clientId: string } | null;
  connected: boolean;
  connection: string | null;
  // What the admin enters as the OAuth client's redirect URI.
  redirectUri: string;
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

// redirectUrl is where Google sends the admin back after consenting: pear,
// which finishes the connection during consent.
const redirectUrl = (habitat: string) =>
  `${habitat.replace(/\/+$/, "")}/oauth/credential-callback`;

export const getDriveConnector = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("connectors.drive.get", function* ({ did, org }) {
      yield* requireCan(did, org, "configureConnectors");
      const { env, mod } = yield* driveModule();
      const pear = (yield* Xrpc).asUser(did).atHost;
      const { integrations } = yield* pear.call(
        network.habitat.credential.listIntegrations.main,
        { params: { org } },
      );
      const app = integrations.find(
        (i) => i.provider === PROVIDER && i.name === INTEGRATION_NAME,
      );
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
        app: app ? { integration: app.id, clientId: app.clientId } : null,
        connected,
        connection: source?.connection ?? null,
        redirectUri: redirectUrl(env.APP_HABITAT_URL),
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

export const saveDriveClient = createServerFn({ method: "POST" })
  .validator(orgInput({ clientId: Schema.String, clientSecret: Schema.String }))
  .handler(
    orgFn("connectors.drive.saveClient", function* ({ did, org }, data) {
      yield* requireCan(did, org, "configureConnectors");
      const clientId = data.clientId.trim();
      const clientSecret = data.clientSecret.trim();
      if (!clientId || !clientSecret) {
        return yield* new BadRequest({
          message: "The Google OAuth client's ID and secret are both needed.",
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
            secrets: [{ name: "client_secret", value: clientSecret }],
          },
        },
      );
      return { integration: integration.id };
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
