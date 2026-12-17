import { createServerFn } from "@tanstack/react-start";
import type { DidString } from "@atproto/syntax";
import { Effect, Schema } from "effect";
import { BadRequest } from "@/server/effect/errors";
import { Did, orgFn, orgInput } from "@/server/effect/orgFn";
import { AppEnv } from "@/server/effect/services";
import { requireCan } from "@/server/group/access";
import { connectorStates } from "@/server/connectors/setup";

// Connectors the app hosts, which mirror an outside source into the group's
// spaces: Slack (./slackConnector.ts) and the reference connector over the
// fake chat source (src/server/connectors/reference.ts).
//
// An admin turns them on by authorizing the group (startGroupConnect with
// returnTo "connectors"): the group's session asks for each connector's
// credential scope, and at pear's consent page the admin picks the
// connection each one uses, or connects the source there (the reference
// chat's host, API key and webhook secret go into pear's form). Back here,
// the app starts every connector the session grants
// (src/server/connectors/setup.ts). The connector never sees the source's
// key: pear adds it to each source request.
//
// Linking identities: the source's users are mapped to members by hand
// here, on top of the email matches.

// getConnectors is each connector's state in the group.
export const getConnectors = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("connectors.list", function* ({ did, org }) {
      yield* requireCan(did, org, "configureConnectors");
      return { connectors: yield* connectorStates(org) };
    }),
  );

export interface SourceUserView {
  id: string;
  name: string;
  email: string;
}

export interface ReferenceConnectorView {
  // added: the connector runs in the group.
  added: boolean;
  connection: string | null;
  // Where the source should send its webhooks.
  webhookUrl: string;
  // The source's users, when the connector is added and the source answers.
  sourceUsers: SourceUserView[];
  // Why the source's users couldn't be listed.
  sourceError: string | null;
  // Source user id → member DID.
  identities: Record<string, string>;
}

const connectorObjects = () =>
  Effect.gen(function* () {
    const env = yield* AppEnv;
    const mod = yield* Effect.promise(
      () => import("@/server/connectors/reference"),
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

export const getReferenceConnector = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("connectors.reference.get", function* ({ did, org }) {
      yield* requireCan(did, org, "configureConnectors");
      const { env, mod } = yield* connectorObjects();
      const group = mod.referenceGroup(env, org);
      const added = yield* reach("reading the connector", () =>
        mod.referenceRegistry(env).hasGroup(org),
      );
      const source = added
        ? ((yield* reach("reading the connector", () =>
            group.getSetting("source"),
          )) as { connection?: string } | undefined)
        : undefined;
      const view: ReferenceConnectorView = {
        added,
        connection: source?.connection ?? null,
        webhookUrl: `${env.APP_BASE_URL}/connectors/reference/webhook/${org}`,
        sourceUsers: [],
        sourceError: null,
        identities: added
          ? yield* reach("reading the connector", () => group.identities())
          : {},
      };
      if (added) {
        // The page still shows the connector when the source can't be read.
        yield* reach("listing the source's users", () =>
          mod.listSourceUsers(env, org),
        ).pipe(
          Effect.map((users) => {
            view.sourceUsers = users.map(({ id, name, email }) => ({
              id,
              name,
              email,
            }));
          }),
          Effect.catchTag("BadRequest", (e) =>
            Effect.sync(() => {
              view.sourceError = e.message;
            }),
          ),
        );
      }
      return view;
    }),
  );

export const linkReferenceIdentities = createServerFn({ method: "POST" })
  .validator(
    orgInput({
      identities: Schema.Record(Schema.String, Did),
    }),
  )
  .handler(
    orgFn("connectors.reference.link", function* ({ did, org }, data) {
      yield* requireCan(did, org, "configureConnectors");
      const { env, mod } = yield* connectorObjects();
      if (
        !(yield* reach("reading the connector", () =>
          mod.referenceRegistry(env).hasGroup(org),
        ))
      ) {
        return yield* new BadRequest({
          message: "Start the connector before linking its users.",
        });
      }
      const map: Record<string, DidString> = { ...data.identities };
      yield* reach("linking identities", () =>
        mod.enqueueReference(env, org, mod.identitiesSet(map)),
      );
      return { linked: Object.keys(map).length };
    }),
  );
