import { createServerFn } from "@tanstack/react-start";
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
import { connectorStatus, reach } from "@/server/connectors/setup";
import {
  myConnections,
  setMemberShared,
  type MemberConnectionView,
} from "@/server/fns/connectorShared";
import { connectionPageUrl } from "internal/connectionPage";
import {
  CLIENT_METADATA_PATH,
  trimTrailingSlashes,
} from "internal/oauthClient";

// The Notion connector's setup (src/server/connectors/notion.ts).
//
// An admin starts it by setting it up (./connectors.ts), which grants it
// credential:notion.com?action=proxy. It reads with the members' own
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
  myConnection: MemberConnectionView | null;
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

// notionConnectUrl is pear's page for did to connect their Notion, shared with
// org's connectors unless they untick it, and to come back from.
export function notionConnectUrl(
  env: Pick<Env, "APP_BASE_URL" | "APP_HABITAT_URL">,
  org: string,
  did: string,
): string {
  // The app's client_id is its client metadata URL (src/server/oauth.ts).
  const origin = trimTrailingSlashes(env.APP_BASE_URL);
  return connectionPageUrl(
    {
      provider: PROVIDER,
      org,
      owner: "member",
      share: true,
      returnTo: `${origin}/g/${org}/connectors?connector=notion`,
    },
    {
      serverUrl: env.APP_HABITAT_URL,
      clientId: `${origin}${CLIENT_METADATA_PATH}`,
      did,
    },
  );
}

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
      const view: NotionConnectorView = {
        enabled,
        available: false,
        connected: false,
        canSync,
        sharedMembers: [],
        sharedMembersError: null,
        myConnection: null,
        myConnectionError: null,
        connectUrl: notionConnectUrl(env, org, did),
      };
      if (!enabled) return view;
      view.available = yield* memberCanConnect(did, org, PROVIDER).pipe(
        Effect.orElseSucceed(() => false),
      );
      view.connected = (yield* connectorStatus(org, mod.notion)) === "running";
      yield* myConnections(did, org, PROVIDER).pipe(
        Effect.map((mine) => {
          view.myConnection =
            mine.find((m) => m.status === "active") ?? mine[0] ?? null;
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
// Notion connection, or stops them, and syncs the connector at once if the
// group runs it.
export const setMyNotionShared = createServerFn({ method: "POST" })
  .validator(orgInput({ id: Schema.String, shared: Schema.Boolean }))
  .handler(
    orgFn("connectors.notion.share", function* ({ did, org }, data) {
      const { mod } = yield* notionModule();
      return yield* setMemberShared(
        mod.notion,
        did,
        org,
        data.id,
        data.shared,
        mod.notionSyncStart,
      );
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
