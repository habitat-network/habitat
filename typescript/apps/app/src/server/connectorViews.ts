import { type DidString, isDatetimeString } from "@atproto/syntax";
import { network } from "api";
import { Effect } from "effect";
import { connectionPageUrl } from "internal/connectionPage";
import {
  CLIENT_METADATA_PATH,
  trimTrailingSlashes,
} from "internal/oauthClient";
import {
  type ConnectorId,
  type ConnectorStatus,
  isKnownStatus,
  LINKS_PARTLY_SAVED,
  notRead,
  ownNotRead,
  SHARING_NOT_SAVED,
  type SourceId,
  UNREAD_ROLES,
  waitsLine,
} from "@/lib/connectors";
import { choiceOf, gongProgress, type SinceChoice } from "@/lib/gongConnector";
import {
  defaultsLine,
  type OwnConnection,
  refusalLine,
  type SalesforceAdminView,
  salesforceAdminView,
  UNSURE_SAVED,
} from "@/lib/salesforceConnector";
import {
  callConnectors,
  connectorsError,
  connectorsUrl,
  onFailure,
} from "@/server/connectors";
import {
  BadRequest,
  ConnectorsError,
  type HabitatError,
} from "@/server/effect/errors";
import { AppEnv, messageOf } from "@/server/effect/services";
import { memberCanConnect, orgCanConnect } from "@/server/fns/orgClient";
import {
  groupAccess,
  groupCapabilities,
  requireCan,
} from "@/server/group/access";
import { Xrpc } from "@/server/xrpc/client";

// What the connectors page reads and does (./fns/connectors.ts): the facts of
// the service that runs the connectors (./connectors.ts), in the app's words,
// beside what pear knows of the connections. Whether an account can be
// connected, a member's own connections and sharing one are pear's.
//
// An admin sees and changes everything. Notion and Salesforce read with the
// members' own connections, so any member sees their own part of those, and
// nothing that only an admin may ask is asked for them.

const api = network.habitat.connector;

// inOurWords fails with message for a call to pear that failed. Pear's own text
// is for the log.
const inOurWords = (message: string) => (e: HabitatError) =>
  Effect.logWarning("a call to pear for the connectors page failed", e).pipe(
    Effect.andThen(Effect.fail(connectorsError("unreachable", message))),
  );

const requireAdmin = (did: DidString, org: DidString) =>
  requireCan(did, org, "configureConnectors").pipe(
    Effect.catchTag("HabitatError", inOurWords(UNREAD_ROLES)),
  );

// orNot takes whether an account can be connected as no when pear can't tell,
// which is no reason to show nothing of the connector.
const orNot = <E, R>(canConnect: Effect.Effect<boolean, E, R>) =>
  canConnect.pipe(
    Effect.catch((e) =>
      Effect.logWarning("couldn't read what can be connected", e).pipe(
        Effect.as(false),
      ),
    ),
  );

export const listConnectors = (did: DidString, org: DidString) =>
  callConnectors(did, api.list.main, { params: { org } });

// startSetup answers the page of the service where did sets connector up. It
// sends the browser back to the connectors page, with the connector and what
// went wrong, if anything did, on the URL (connector, problem).
export const startSetup = Effect.fn("startSetup")(function* (
  did: DidString,
  org: DidString,
  connector: string,
) {
  yield* requireAdmin(did, org);
  const env = yield* AppEnv;
  const origin = trimTrailingSlashes(env.APP_BASE_URL) as `https://${string}`;
  const { url } = yield* callConnectors(did, api.startSetup.main, {
    body: { org, connector, returnTo: `${origin}/g/${org}/connectors` },
  });
  // The browser goes nowhere but to the service.
  const service = yield* connectorsUrl;
  if (!URL.canParse(url) || new URL(url).origin !== service?.origin) {
    yield* Effect.logError("a setup link leads away from the service", { url });
    return yield* connectorsError("unreachable");
  }
  return { redirectUrl: url as string };
});

const NAMES: Record<string, string> = {
  slack: "Slack",
  github: "GitHub",
  drive: "Drive",
  gong: "Gong",
  notion: "Notion",
  salesforce: "Salesforce",
} satisfies Record<Exclude<ConnectorId, "reference">, string>;

// startFirst says that a connector which doesn't run has to, before what.
const startFirst = (connector: string, what: string) => {
  const name = NAMES[connector];
  const which = name ? `the ${name} connector` : "the connector";
  return onFailure("notSetUp", () =>
    Effect.fail(connectorsError("notSetUp", `Start ${which} before ${what}.`)),
  );
};

// ---- Connectors whose users are linked by hand ----

export interface SourceConnectorView {
  status: ConnectorStatus;
  // Whether pear has an app or OAuth client to connect the org with.
  available: boolean;
  connection: string | null;
  // The group connected through Habitat's app, whose events arrive at the one
  // URL Habitat set it up with: the org has no URL to set.
  sharedApp: boolean;
  users: { id: string; name: string; email: string }[];
  // Why the users couldn't be listed.
  usersError: string | null;
  // Source user ID → member DID.
  identities: Record<string, string>;
}

const SOURCES: Record<SourceId, { provider?: string; users: string }> = {
  slack: { provider: "slack.com", users: "the workspace's users" },
  github: { provider: "github.com", users: "the organization's users" },
  drive: { provider: "drive.google.com", users: "the domain's users" },
  gong: { provider: "gong.io", users: "the company's users" },
  // Connected with a key at pear's consent page, whoever asks.
  reference: { users: "the source's users" },
};

// sourceView is a source's connector in the group. One that can't be read has
// the status unknown, and leaves the rest of the page.
export const sourceView = Effect.fn("sourceView")(function* (
  did: DidString,
  org: DidString,
  connector: SourceId,
) {
  yield* requireAdmin(did, org);
  const { provider, users } = SOURCES[connector];
  type Answer = network.habitat.connector.getConnector.$OutputBody;
  const without = (status: ConnectorStatus) => () =>
    Effect.succeed<Answer>({ status, users: [], identities: [] });
  const [available, answer] = yield* Effect.all(
    [
      provider
        ? orNot(orgCanConnect(did, org, provider))
        : Effect.succeed(true),
      callConnectors(did, api.getConnector.main, {
        params: { org, connector },
      }).pipe(
        // The group has no connector at all.
        onFailure("notSetUp", without("notSetUp")),
        onFailure("unreachable", without("unknown")),
      ),
    ],
    { concurrency: "unbounded" },
  );
  return {
    status: isKnownStatus(answer.status) ? answer.status : "unknown",
    available,
    connection: answer.connection ?? null,
    sharedApp: answer.sharedApp ?? false,
    users: answer.users.map(({ id, name, email }) => ({
      id,
      name,
      email: email ?? "",
    })),
    usersError: answer.usersError
      ? `listing ${users}: ${answer.usersError}`
      : null,
    identities: Object.fromEntries(
      answer.identities.map((i) => [i.sourceUser, i.member]),
    ),
  } satisfies SourceConnectorView;
});

// MAX_CHANGES is how many links the service changes in one call.
const MAX_CHANGES = 1000;

// linkUsers changes which of a source's users are which members, null for a
// user who is nobody any more. The links of others stay as they are, as someone
// else may have changed them since the caller looked.
export const linkUsers = Effect.fn("linkUsers")(function* (
  did: DidString,
  org: DidString,
  connector: string,
  changes: Readonly<Record<string, DidString | null>>,
) {
  yield* requireAdmin(did, org);
  // Drive names users by email, in any case. A user is linked once.
  const idOf = (id: string) =>
    connector === "drive" ? id.trim().toLowerCase() : id;
  const members = new Map(
    Object.entries(changes).map(([id, member]) => [idOf(id), member]),
  );
  const identities = [...members].map(([sourceUser, member]) =>
    member ? { sourceUser, member } : { sourceUser },
  );
  let linked = 0;
  for (let from = 0; from < identities.length; from += MAX_CHANGES) {
    const answer = yield* callConnectors(did, api.linkUsers.main, {
      body: {
        org,
        connector,
        identities: identities.slice(from, from + MAX_CHANGES),
      },
    }).pipe(
      startFirst(connector, "linking its users"),
      Effect.mapError((e) =>
        from > 0 && e instanceof ConnectorsError
          ? connectorsError(e.reason, LINKS_PARTLY_SAVED)
          : e,
      ),
    );
    linked += answer.linked;
  }
  return { linked };
});

// syncConnector looks for changes at the source now, rather than when that is
// next due. waits is why that doesn't happen yet.
export const syncConnector = Effect.fn("syncConnector")(function* (
  did: DidString,
  org: DidString,
  connector: string,
) {
  yield* requireAdmin(did, org);
  const { waits } = yield* callConnectors(did, api.sync.main, {
    body: { org, connector },
  }).pipe(startFirst(connector, "syncing it"));
  return { waits: waitsLine(waits, Date.now()) ?? null };
});

// ---- Gong ----

export interface GongConnectorView extends SourceConnectorView {
  // How far back calls are mirrored, and how far that is. Null unless the
  // connector runs.
  mirrored: {
    since: string;
    // Which of the page's choices that is, if one.
    choice: SinceChoice | null;
    progress: string[];
  } | null;
  statusError: string | null;
}

export const gongView = Effect.fn("gongView")(function* (
  did: DidString,
  org: DidString,
) {
  const base = yield* sourceView(did, org, "gong");
  const view: GongConnectorView = {
    ...base,
    mirrored: null,
    statusError: null,
  };
  if (base.status !== "running") return view;
  yield* callConnectors(did, api.gong.getStatus.main, { params: { org } }).pipe(
    Effect.map((status) => {
      const now = Date.now();
      view.mirrored = {
        since: status.since,
        choice: choiceOf(status.since, now) ?? null,
        progress: gongProgress(status, now),
      };
    }),
    onFailure("notSetUp", () => Effect.void),
    onFailure("unreachable", () =>
      Effect.sync(() => void (view.statusError = notRead("Gong"))),
    ),
  );
  return view;
});

// chooseGongSince sets how far back calls are mirrored. An earlier date than
// before makes the connector read on from where it stopped; a later one takes
// nothing out.
export const chooseGongSince = Effect.fn("chooseGongSince")(function* (
  did: DidString,
  org: DidString,
  since: string,
) {
  yield* requireAdmin(did, org);
  if (!isDatetimeString(since)) return yield* connectorsError("invalidSince");
  yield* callConnectors(did, api.gong.setSince.main, {
    body: { org, since },
  }).pipe(startFirst("gong", "choosing how far back it goes"));
  return {};
});

// ---- Connectors that read with members' own connections ----

export interface MemberConnectionView {
  id: string;
  account: string | null;
  status: string;
  shared: boolean;
}

// myConnections is did's own connections to provider in org: listConnections
// lists the org's and the caller's member connections.
const myConnections = Effect.fn("myConnections")(function* (
  did: DidString,
  org: DidString,
  provider: string,
) {
  const pear = (yield* Xrpc).asUser(did).atHost;
  const { connections } = yield* pear.call(
    network.habitat.credential.listConnections.main,
    { params: { org } },
  );
  return connections
    .filter((c) => c.provider === provider && c.owner === "member")
    .map((c): MemberConnectionView => ({
      id: c.id,
      account: c.account ?? null,
      status: c.status,
      shared: c.shared,
    }));
});

// mineAt is did's side of a connector that reads with members' connections, as
// pear has it. The page still shows the connector when pear can't be read.
const mineAt = Effect.fn("mineAt")(function* (
  did: DidString,
  org: DidString,
  connector: "notion" | "salesforce",
) {
  const provider = `${connector}.com`;
  const [available, mine] = yield* Effect.all(
    [
      orNot(memberCanConnect(did, org, provider)),
      myConnections(did, org, provider).pipe(
        Effect.map((connections) => ({
          connections,
          error: null as string | null,
        })),
        Effect.catch((e) =>
          Effect.logWarning("couldn't read a member's connections", e).pipe(
            Effect.as({
              connections: [] as MemberConnectionView[],
              error: ownNotRead(NAMES[connector]!),
            }),
          ),
        ),
      ),
    ],
    { concurrency: "unbounded" },
  );
  return { available, ...mine };
});

// connectUrl is pear's page for did to connect their account, shared with org's
// connectors unless they untick it, and to come back from.
const connectUrl = (
  env: Env,
  did: DidString,
  org: DidString,
  connector: "notion" | "salesforce",
  loginHost?: string,
) => {
  // The app's client_id is its client metadata URL (./oauth.ts).
  const origin = trimTrailingSlashes(env.APP_BASE_URL);
  return connectionPageUrl(
    {
      provider: `${connector}.com`,
      org,
      owner: "member",
      share: true,
      loginHost,
      returnTo: `${origin}/g/${org}/connectors?connector=${connector}`,
    },
    {
      serverUrl: env.APP_HABITAT_URL,
      clientId: `${origin}${CLIENT_METADATA_PATH}`,
      did,
    },
  );
};

const mayConfigure = (did: DidString, org: DidString) =>
  groupAccess(did, org).pipe(
    Effect.map((a) => groupCapabilities(org, a).configureConnectors),
    Effect.catchTag("HabitatError", inOurWords(UNREAD_ROLES)),
  );

export interface NotionConnectorView {
  // Whether pear can connect a member's Notion (it has an OAuth client).
  available: boolean;
  // Whether the connector runs in the group.
  connected: boolean;
  // Why that can't be told.
  error: string | null;
  // May the caller start a sync (admins).
  canSync: boolean;
  // The members whose shared connections the connector reads with.
  sharedMembers: { did: string; account: string | null }[];
  // The caller's own Notion connection in this org, if any.
  myConnection: MemberConnectionView | null;
  myConnectionError: string | null;
  // Pear's connection page, to connect the caller's Notion and share it.
  connectUrl: string;
}

export const notionView = Effect.fn("notionView")(function* (
  did: DidString,
  org: DidString,
) {
  const [canSync, mine, status] = yield* Effect.all(
    [
      mayConfigure(did, org),
      mineAt(did, org, "notion"),
      callConnectors(did, api.notion.getStatus.main, { params: { org } }).pipe(
        Effect.map(({ sharedMembers }) => ({
          connected: true,
          error: null,
          sharedMembers: sharedMembers.map((m) => ({
            did: m.member as string,
            account: m.account ?? null,
          })),
        })),
        onFailure("notSetUp", () =>
          Effect.succeed({ connected: false, error: null, sharedMembers: [] }),
        ),
        onFailure("unreachable", () =>
          Effect.succeed({
            connected: false,
            error: notRead("Notion"),
            sharedMembers: [],
          }),
        ),
      ),
    ],
    { concurrency: "unbounded" },
  );
  const { connections } = mine;
  return {
    ...status,
    available: mine.available,
    canSync,
    myConnection:
      connections.find((c) => c.status === "active") ?? connections[0] ?? null,
    myConnectionError: mine.error,
    connectUrl: connectUrl(yield* AppEnv, did, org, "notion"),
  } satisfies NotionConnectorView;
});

export interface SalesforceConnectorView {
  // Whether pear can connect a member's Salesforce (it has an OAuth client).
  available: boolean;
  connected: boolean;
  // Why the connector itself can't be read.
  error: string | null;
  canConfigure: boolean;
  // The caller's own connections in this org.
  myConnections: MemberConnectionView[];
  myConnectionsError: string | null;
  // How the connector does with the caller's own.
  own: OwnConnection | null;
  // Many of the records are still to come.
  isLoading: boolean;
  connectUrl: string;
  connectSandboxUrl: string;
  // Only for those who configure connectors.
  admin: SalesforceAdminView | null;
}

export const salesforceView = Effect.fn("salesforceView")(function* (
  did: DidString,
  org: DidString,
) {
  const canConfigure = yield* mayConfigure(did, org);
  const params = { params: { org } };
  const [mine, status] = yield* Effect.all(
    [
      mineAt(did, org, "salesforce"),
      Effect.all(
        [
          callConnectors(did, api.salesforce.getOwnStatus.main, params),
          canConfigure
            ? callConnectors(did, api.salesforce.getStatus.main, params)
            : Effect.succeed(null),
        ],
        { concurrency: "unbounded" },
      ).pipe(
        Effect.map(([own, admin]) => ({
          connected: true,
          error: null,
          own: own.own ?? null,
          isLoading: own.isLoading,
          admin: admin && salesforceAdminView(admin, Date.now()),
        })),
        onFailure("notSetUp", () =>
          Effect.succeed({ ...NO_STATUS, error: null }),
        ),
        onFailure("unreachable", () =>
          Effect.succeed({ ...NO_STATUS, error: notRead("Salesforce") }),
        ),
      ),
    ],
    { concurrency: "unbounded" },
  );
  const env = yield* AppEnv;
  return {
    ...status,
    available: mine.available,
    canConfigure,
    myConnections: mine.connections,
    myConnectionsError: mine.error,
    connectUrl: connectUrl(env, did, org, "salesforce"),
    connectSandboxUrl: connectUrl(
      env,
      did,
      org,
      "salesforce",
      "test.salesforce.com",
    ),
  } satisfies SalesforceConnectorView;
});

const NO_STATUS = {
  connected: false,
  own: null,
  isLoading: false,
  admin: null,
};

// setMyShared lets the org's connectors read with did's own connection, or
// stops them (pear lets only the connection's member change it). The connector
// is then told, so that it doesn't wait for its next poll. If it can't be, that
// poll finds out.
export const setMyShared = Effect.fn("setMyShared")(function* (
  did: DidString,
  org: DidString,
  connector: "notion" | "salesforce",
  id: string,
  shared: boolean,
) {
  const pear = (yield* Xrpc).asUser(did).atHost;
  yield* pear
    .call(network.habitat.credential.setShared.main, {
      body: { org, id, shared },
    })
    .pipe(Effect.catchTag("HabitatError", inOurWords(SHARING_NOT_SAVED)));
  yield* Effect.logInfo("set a member's connection shared", {
    org,
    connector,
    connection: id,
    shared,
  });
  yield* callConnectors(
    did,
    api.refreshConnections.main,
    { body: { org, connector } },
    "3 seconds",
  ).pipe(
    Effect.catch((e) =>
      Effect.logWarning("couldn't tell a connector of a share change", {
        org,
        connector,
        error: messageOf(e),
      }),
    ),
  );
  return { shared };
});

// ---- The choice of what Salesforce mirrors ----

// Records are counted before a choice is saved, which takes a while. The member's
// PDS gives up on a service that is silent: the reference PDS after 10 seconds,
// pear after 30. This is longer than both, so that no answer is missed.
const COUNTING = "35 seconds";

// Without an answer the choice may be saved all the same.
const unsure = onFailure("unreachable", () =>
  Effect.fail(connectorsError("unreachable", UNSURE_SAVED)),
);

// chooseSalesforceOrg picks the Salesforce org to mirror, with the usual
// objects. refused says why those were not chosen: nothing is mirrored then
// until an admin chooses some. replaces is the org the admin saw as mirrored,
// as another's records go.
export const chooseSalesforceOrg = Effect.fn("chooseSalesforceOrg")(function* (
  did: DidString,
  org: DidString,
  id: string,
  replaces: string | null,
) {
  yield* requireAdmin(did, org);
  const { refused } = yield* callConnectors(
    did,
    api.salesforce.setOrg.main,
    { body: { org, id, replaces: replaces ?? undefined } },
    COUNTING,
  ).pipe(startFirst("salesforce", "picking an organization"), unsure);
  if (!refused) return { refused: null };
  const why = refusalLine(refused);
  // For any other reason the org was picked.
  if (refused.reason === "changed" || refused.reason === "orgGone") {
    return yield* new BadRequest({ message: why });
  }
  return { refused: defaultsLine(why) };
});

// chooseSalesforceObjects chooses the objects to mirror, or fails and changes
// nothing. mirrored is the Salesforce org that the page showed, and removes the
// objects whose records the admin agreed to remove. hours is null while it
// isn't known how long a check of them takes.
export const chooseSalesforceObjects = Effect.fn("chooseSalesforceObjects")(
  function* (
    did: DidString,
    org: DidString,
    mirrored: string,
    objects: readonly string[],
    removes: readonly string[],
  ) {
    yield* requireAdmin(did, org);
    const { hours, refused } = yield* callConnectors(
      did,
      api.salesforce.setObjects.main,
      { body: { org, mirrored, objects: [...objects], removes: [...removes] } },
      COUNTING,
    ).pipe(startFirst("salesforce", "choosing objects"), unsure);
    if (refused) {
      return yield* new BadRequest({ message: refusalLine(refused) });
    }
    return { hours: hours ?? null };
  },
);
