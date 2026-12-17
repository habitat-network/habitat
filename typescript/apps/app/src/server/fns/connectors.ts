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

// Connectors the app hosts, which mirror an outside source into the group's
// spaces. Only the reference connector, over the fake chat source, exists
// so far (src/server/connectors/reference.ts).
//
// Adding one is three steps, made by an admin:
// 1. a connection in pear's credential store, holding the source's API key
//    and webhook secret (network.habitat.credential.addConnection, as the
//    member);
// 2. a grant of that connection to this app, the consumer, for the proxy
//    and webhook checks (network.habitat.credential.grant);
// 3. the connector's own setup: its group object names the connection, the
//    group joins the periodic crawl, and the first crawl starts.
//
// The connector never sees the key: pear adds it to each source request.
//
// Linking identities: the source's users are mapped to members by hand
// here, since pear tells the group no member's email.

const PROVIDER = "fakechat";
const CONNECTION_NAME = "Reference chat";

export interface SourceUserView {
  id: string;
  name: string;
  email: string;
}

export interface ReferenceConnectorView {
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

export const addReferenceConnector = createServerFn({ method: "POST" })
  .validator(
    orgInput({
      host: Schema.String,
      apiKey: Schema.String,
      webhookSecret: Schema.String,
    }),
  )
  .handler(
    orgFn("connectors.reference.add", function* ({ did, org }, data) {
      yield* requireCan(did, org, "configureConnectors");
      const host = data.host.trim();
      if (!host || !data.apiKey || !data.webhookSecret) {
        return yield* new BadRequest({
          message:
            "The source's host, API key and webhook secret are all needed.",
        });
      }
      const env = yield* AppEnv;
      const consumer = clientMetadata(env.APP_BASE_URL).client_id;
      if (!consumer) {
        return yield* new BadRequest({ message: "The app has no client_id." });
      }
      const pear = (yield* Xrpc).asUser(did).atHost;
      const { connection } = yield* pear.call(
        network.habitat.credential.addConnection.main,
        {
          body: {
            org,
            provider: PROVIDER,
            name: CONNECTION_NAME,
            fields: [
              { name: "host", value: host },
              { name: "apiKey", value: data.apiKey },
              { name: "webhookSecret", value: data.webhookSecret },
            ],
          },
        },
      );
      yield* pear.call(network.habitat.credential.grant.main, {
        body: {
          org,
          connection: connection.id,
          consumer,
          actions: ["proxy", "verify"],
        },
      });
      const { mod } = yield* connectorObjects();
      yield* reach("setting up the connector", async () => {
        await mod
          .referenceGroup(env, org)
          .setSetting("source", { connection: connection.id });
        await mod.referenceRegistry(env).addGroup(org);
        await mod.enqueueReference(env, org, mod.crawlStart());
      });
      yield* Effect.logInfo("added the reference connector", {
        org,
        connection: connection.id,
      });
      return { connection: connection.id };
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
          message: "Add the connector before linking its users.",
        });
      }
      const map: Record<string, DidString> = { ...data.identities };
      yield* reach("linking identities", () =>
        mod.enqueueReference(env, org, mod.identitiesSet(map)),
      );
      return { linked: Object.keys(map).length };
    }),
  );
