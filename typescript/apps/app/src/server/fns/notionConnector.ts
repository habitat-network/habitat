import { createServerFn } from "@tanstack/react-start";
import type { DidString } from "@atproto/syntax";
import { network } from "api";
import { Effect, Schema } from "effect";
import { BadRequest } from "@/server/effect/errors";
import { orgFn, orgInput } from "@/server/effect/orgFn";
import { AppEnv, messageOf } from "@/server/effect/services";
import {
  groupAccess,
  groupCapabilities,
  requireCan,
} from "@/server/group/access";
import { memberCanConnect } from "@/server/fns/orgClient";
import { enabledConnectors } from "@/server/connectors/catalog";
import { memberConnectUrl } from "@/server/connectors/memberConnect";
import {
  CLIENT_METADATA_PATH,
  trimTrailingSlashes,
} from "internal/oauthClient";
import { Xrpc } from "@/server/xrpc/client";

// The Notion connector's setup (src/server/connectors/notion.ts).
//
// An admin starts it by authorizing the group with the connectors' scopes
// (credential:notion.com?action=proxy). It reads with the members' own
// Notion connections, so every member, not only admins, sees this: each
// connects their Notion on pear's connection page (owner=member, share=1)
// and chooses there, and later here, whether the org's connectors may read
// with it (pear's `shared`, set only by the member). A page in Habitat is
// read by the members whose shared connections reach it.
// See docs/superpowers/specs/2026-12-18-notion-connector-design.md.

const PROVIDER = "notion.com";

export interface NotionSharedMemberView {
  did: string;
  account: string | null;
}

export interface NotionMyConnectionView {
  id: string;
  account: string | null;
  status: string;
  shared: boolean;
}

export interface NotionConnectorView {
  // Whether the deployment runs the Notion connector (APP_CONNECTORS).
  enabled: boolean;
  // Whether pear can connect a member's Notion (it has an OAuth client).
  available: boolean;
  // Whether the connector runs in the group.
  connected: boolean;
  // May the caller start a sync (admins).
  canSync: boolean;
  // The members whose shared connections the connector reads with.
  sharedMembers: NotionSharedMemberView[];
  sharedMembersError: string | null;
  // The caller's own Notion connection in this org, if any.
  myConnection: NotionMyConnectionView | null;
  myConnectionError: string | null;
  // Pear's connection page, to connect the caller's Notion and share it.
  connectUrl: string;
}

const notionModule = () =>
  Effect.gen(function* () {
    const env = yield* AppEnv;
    const mod = yield* Effect.promise(
      () => import("@/server/connectors/notion"),
    );
    return { env, mod };
  });

const reach = <A>(what: string, call: () => Promise<A>) =>
  Effect.tryPromise({
    try: call,
    catch: (cause) =>
      new BadRequest({ message: `${what}: ${messageOf(cause)}` }),
  });

// myNotionConnections is the caller's own notion.com connections in org:
// listConnections lists the org's and the caller's member connections.
const myNotionConnections = (did: DidString, org: DidString) =>
  Effect.gen(function* () {
    const pear = (yield* Xrpc).asUser(did).atHost;
    const { connections } = yield* pear.call(
      network.habitat.credential.listConnections.main,
      { params: { org } },
    );
    return connections.filter(
      (c) => c.provider === PROVIDER && c.owner === "member",
    );
  });

export const getNotionConnector = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    // Any member: orgFn checks membership. Sync is for admins.
    orgFn("connectors.notion.get", function* ({ did, org }) {
      const { env, mod } = yield* notionModule();
      const access = yield* groupAccess(did, org);
      const canSync = groupCapabilities(org, access).configureConnectors;
      const enabled = enabledConnectors(String(env.APP_CONNECTORS)).some(
        (c) => c.id === "notion",
      );
      // The app's client_id is its client metadata URL (src/server/oauth.ts).
      const origin = trimTrailingSlashes(env.APP_BASE_URL);
      const connectUrl = memberConnectUrl({
        habitatUrl: env.APP_HABITAT_URL,
        provider: PROVIDER,
        org,
        clientId: `${origin}${CLIENT_METADATA_PATH}`,
        returnTo: `${origin}/g/${org}/connectors`,
        member: did,
        share: true,
      });
      const view: NotionConnectorView = {
        enabled,
        available: false,
        connected: false,
        canSync,
        sharedMembers: [],
        sharedMembersError: null,
        myConnection: null,
        myConnectionError: null,
        connectUrl,
      };
      if (!enabled) return view;
      view.available = yield* memberCanConnect(did, org, PROVIDER).pipe(
        Effect.orElseSucceed(() => false),
      );
      view.connected = yield* reach("reading the connector", () =>
        mod.notionRegistry(env).hasGroup(org),
      );
      yield* myNotionConnections(did, org).pipe(
        Effect.map((mine) => {
          const c = mine.find((m) => m.status === "active") ?? mine[0];
          view.myConnection = c
            ? {
                id: c.id,
                account: c.account ?? null,
                status: c.status,
                shared: c.shared,
              }
            : null;
        }),
        Effect.catch((e) =>
          Effect.sync(() => {
            view.myConnectionError = messageOf(e);
          }),
        ),
      );
      if (view.connected) {
        // The page still shows the connector when pear can't be read.
        yield* reach("listing the members who shared", () =>
          mod.notionSharedMembers(env, org),
        ).pipe(
          Effect.map((members) => {
            view.sharedMembers = members;
          }),
          Effect.catchTag("BadRequest", (e) =>
            Effect.sync(() => {
              view.sharedMembersError = e.message;
            }),
          ),
        );
      }
      return view;
    }),
  );

// setMyNotionShared lets the org's connectors read with the caller's own
// Notion connection, or stops them. Pear lets only the connection's member
// change it.
export const setMyNotionShared = createServerFn({ method: "POST" })
  .validator(orgInput({ id: Schema.String, shared: Schema.Boolean }))
  .handler(
    orgFn("connectors.notion.share", function* ({ did, org }, data) {
      const pear = (yield* Xrpc).asUser(did).atHost;
      yield* pear.call(network.habitat.credential.setShared.main, {
        body: { org, id: data.id, shared: data.shared },
      });
      yield* Effect.logInfo("set a member's Notion connection shared", {
        org,
        connection: data.id,
        shared: data.shared,
      });
      return { shared: data.shared };
    }),
  );

// syncNotionConnector re-reads every shared view now, rather than at the
// next poll.
export const syncNotionConnector = createServerFn({ method: "POST" })
  .validator(orgInput())
  .handler(
    orgFn("connectors.notion.sync", function* ({ did, org }) {
      yield* requireCan(did, org, "configureConnectors");
      const { env, mod } = yield* notionModule();
      if (
        !(yield* reach("reading the connector", () =>
          mod.notionRegistry(env).hasGroup(org),
        ))
      ) {
        return yield* new BadRequest({
          message: "Start the Notion connector before syncing it.",
        });
      }
      yield* reach("syncing", () =>
        mod.enqueueNotion(env, org, mod.notionSyncStart()),
      );
      return {};
    }),
  );
