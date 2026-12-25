import type { DidString } from "@atproto/syntax";
import {
  ConnectorRegistry,
  sharedWorkerSources,
  workerContext,
  type LaneQueues,
} from "@habitat-network/connector-sdk/worker";
import type {
  FetchHandler,
  GroupContext,
} from "@habitat-network/connector-sdk";
import {
  chooseObjects,
  ChoiceRefused,
  crawlStart,
  createSalesforceConnector,
  DEFAULT_OBJECTS,
  poll,
  runFor,
  SALESFORCE_PROVIDER,
  status as readStatus,
  syncNow,
  type AsyncSalesforceStore,
  type SalesforceBody,
  type SalesforceOptions,
  type SalesforceStatus,
} from "@habitat-network/connector-salesforce";
import {
  SalesforceConnectorGroup as SalesforceGroupBase,
  workerStore,
} from "@habitat-network/connector-salesforce/worker";
import { Effect } from "effect";
import {
  CLIENT_METADATA_PATH,
  trimTrailingSlashes,
} from "internal/oauthClient";
import {
  defaultsLine,
  failingLine,
  memberLabel,
  NOT_READ,
  ownConnection,
  PICK_ORG,
  refusalLine,
  salesforceProgress,
  sortObjects,
  syncWaits,
  type OwnConnection,
  type SalesforceObjectView,
} from "@/lib/salesforceConnector";
import { BadRequest } from "@/server/effect/errors";
import { AppEnv, messageOf } from "@/server/effect/services";
import {
  myConnections,
  reach,
  requireRunning,
  setMemberShared,
  type MemberConnectionView,
} from "@/server/fns/connectorShared";
import { memberCanConnect } from "@/server/fns/orgClient";
import {
  groupAccess,
  groupCapabilities,
  requireCan,
} from "@/server/group/access";
import { enabledConnectors } from "./catalog";
import { connectorPearFetch, hostConnector } from "./host";
import { memberConnectUrl } from "./memberConnect";

// The Salesforce connector (typescript/connectors/salesforce), hosted in
// this Worker (./host.ts). As Notion's it reads with each member's own
// connection, those they shared with the org's connectors, so it starts with
// none of its own. Salesforce sends no webhooks: the short cron queues a
// tick, which does whatever is due with its share of the org's API calls.
// See docs/superpowers/specs/2026-12-22-salesforce-connector-design.md.

export class SalesforceConnectorGroup extends SalesforceGroupBase<Env> {
  private fetchAsConnector: FetchHandler | undefined;

  protected pearFetch(): FetchHandler {
    return (this.fetchAsConnector ??= connectorPearFetch(
      this.env,
      "salesforce",
      this.did,
    ));
  }
}

export class SalesforceConnectorRegistry extends ConnectorRegistry<Env> {}

const optionsOf = (env: Env): SalesforceOptions => ({
  store: workerStore(env.SALESFORCE_CONNECTOR),
  sources: sharedWorkerSources(env.SALESFORCE_CONNECTOR, SALESFORCE_PROVIDER),
});

const queuesOf = (env: Env) =>
  ({
    access: env.SALESFORCE_CONNECTOR_ACCESS,
    content: env.SALESFORCE_CONNECTOR_CONTENT,
  }) as LaneQueues<SalesforceBody>;

export const salesforce = hostConnector<SalesforceBody>({
  id: "salesforce",
  connector: (env) => createSalesforceConnector(optionsOf(env)),
  group: (env) => env.SALESFORCE_CONNECTOR,
  registry: (env) => env.SALESFORCE_CONNECTOR_REGISTRY,
  queues: queuesOf,
  queueNames: ["connector-salesforce-access", "connector-salesforce-content"],
  // The long cron polls too, so its crawl needs no tick of its own.
  crawlStart: () => crawlStart().filter(({ body }) => body.t !== "tick"),
  onStart: crawlStart,
  poll,
});

// salesforceStore is the connector's own tables in the group's object.
export const salesforceStore = (
  env: Env,
  org: DidString,
): AsyncSalesforceStore =>
  // It reads nothing of the context but the group.
  workerStore(env.SALESFORCE_CONNECTOR)({ group: org } as GroupContext);

// What only those who configure connectors see: the status names orgs,
// objects and people that a member's own Salesforce may not show them.
export interface SalesforceAdminView {
  // The org that is mirrored, once one is picked.
  org: string | null;
  // Those of the shared connections.
  orgs: SalesforceStatus["orgs"];
  objects: SalesforceObjectView[];
  // One for each connection.
  members: {
    did: string;
    user: string | null;
    label: string;
    // Which objects can't be read with it.
    failing: string | null;
  }[];
  progress: string[];
}

export interface SalesforceConnectorView {
  // Whether the deployment runs the Salesforce connector (APP_CONNECTORS).
  enabled: boolean;
  // Whether pear can connect a member's Salesforce (it has an OAuth client).
  available: boolean;
  // Whether the connector runs in the group.
  connected: boolean;
  // Why the connector's state is not known: then the rest says nothing of it.
  error: string | null;
  // May the caller pick what is mirrored.
  canConfigure: boolean;
  // The caller's own Salesforce connections in this org.
  myConnections: MemberConnectionView[];
  myConnectionsError: string | null;
  // How the caller's shared connection does in the connector.
  own: OwnConnection | null;
  // Whether many records are still to be loaded.
  isLoading: boolean;
  // Pear's connection page, to connect the caller's Salesforce and share it.
  connectUrl: string;
  // The same, signing in where sandboxes do.
  connectSandboxUrl: string;
  admin: SalesforceAdminView | null;
}

// The bodies of the server functions in src/server/fns/salesforceConnector.ts.

const readingStatus = (env: Env, org: DidString) =>
  reach("reading the connector", () => readStatus(salesforceStore(env, org)));

// tickSoon has a change that was made show at once. If it can't be queued,
// the next cron does it.
const tickSoon = (env: Env, org: DidString) =>
  reach("syncing", () => salesforce.enqueue(env, org, poll())).pipe(
    Effect.catchTag("BadRequest", (e) =>
      Effect.logWarning("couldn't sync Salesforce after a change", {
        org,
        error: e.message,
      }),
    ),
  );

const adminView = (status: SalesforceStatus): SalesforceAdminView => ({
  org: status.org ?? null,
  orgs: status.orgs,
  objects: sortObjects(
    status.objects.map(({ name, label, custom, chosen }) => ({
      name,
      label,
      custom,
      chosen,
      standard: DEFAULT_OBJECTS.includes(name),
    })),
  ),
  members: status.connections.map((c) => ({
    did: c.member,
    user: c.user ?? null,
    label: memberLabel(c),
    failing: failingLine(c.failing),
  })),
  progress: salesforceProgress(status, Date.now()),
});

// salesforceView is for any member: the lists are for admins.
export const salesforceView = Effect.fn("salesforceView")(function* (
  did: DidString,
  org: DidString,
) {
  const env = yield* AppEnv;
  const access = yield* groupAccess(did, org);
  // The app's client_id is its client metadata URL (src/server/oauth.ts).
  const origin = trimTrailingSlashes(env.APP_BASE_URL);
  const connectUrl = (loginHost?: string) =>
    memberConnectUrl({
      habitatUrl: env.APP_HABITAT_URL,
      provider: SALESFORCE_PROVIDER,
      org,
      clientId: `${origin}${CLIENT_METADATA_PATH}`,
      // It names the provider, as pear's errors do not (connectReturn.ts).
      returnTo: `${origin}/g/${org}/connectors?provider=${SALESFORCE_PROVIDER}`,
      member: did,
      share: true,
      loginHost,
    });
  const view: SalesforceConnectorView = {
    enabled: enabledConnectors(String(env.APP_CONNECTORS)).some(
      (c) => c.id === "salesforce",
    ),
    available: false,
    connected: false,
    error: null,
    canConfigure: groupCapabilities(org, access).configureConnectors,
    myConnections: [],
    myConnectionsError: null,
    own: null,
    isLoading: false,
    connectUrl: connectUrl(),
    connectSandboxUrl: connectUrl("test.salesforce.com"),
    admin: null,
  };
  if (!view.enabled) return view;
  view.available = yield* memberCanConnect(did, org, SALESFORCE_PROVIDER).pipe(
    Effect.orElseSucceed(() => false),
  );
  yield* myConnections(did, org, SALESFORCE_PROVIDER).pipe(
    Effect.map((mine) => {
      view.myConnections = mine;
    }),
    Effect.catch((e) =>
      Effect.sync(() => {
        view.myConnectionsError = messageOf(e);
      }),
    ),
  );
  // Members see this beside Notion's: it is not to take the page down, nor
  // to tell them what is wrong inside.
  yield* Effect.gen(function* () {
    view.connected = yield* reach("reading the connector", () =>
      salesforce.running(env, org),
    );
    if (!view.connected) return;
    const status = yield* readingStatus(env, org);
    view.own = ownConnection(status.connections, did);
    view.isLoading = status.isLoading;
    if (view.canConfigure) view.admin = adminView(status);
  }).pipe(
    Effect.catchTag("BadRequest", (e) => {
      view.error = NOT_READ;
      return Effect.logError("couldn't read the Salesforce connector", {
        org,
        error: e.message,
      });
    }),
  );
  return view;
});

const changed = () => new BadRequest({ message: refusalLine("changed", []) });

// choosing has the connector choose the objects, in place of what was seen
// as chosen. It counts records first, with calls to Salesforce.
const choosing = (
  env: Env,
  org: DidString,
  names: readonly string[],
  seen: Parameters<typeof chooseObjects>[2],
) =>
  Effect.tryPromise({
    try: async () => {
      const ctx = workerContext(
        env.SALESFORCE_CONNECTOR,
        queuesOf(env),
      )({ group: org, lane: "content", body: {} }) as GroupContext<"content">;
      return chooseObjects(await runFor(optionsOf(env), ctx), [...names], seen);
    },
    catch: (err) => err,
  }).pipe(
    Effect.tapError((err) =>
      Effect.logWarning("a choice of Salesforce objects was not saved", {
        org,
        error: messageOf(err),
      }),
    ),
  );

// chooseSalesforceOrg picks the Salesforce org to mirror, and then the
// default objects, which are checked as any choice is. refused says why
// those were not chosen: nothing is mirrored then until the admin chooses.
// replaces is the org the admin saw as mirrored: another's records go, so
// an admin whose page is old is not to replace what they were not asked
// about.
export const chooseSalesforceOrg = Effect.fn("chooseSalesforceOrg")(function* (
  did: DidString,
  org: DidString,
  id: string,
  replaces: string | null,
) {
  yield* requireCan(did, org, "configureConnectors");
  yield* requireRunning(
    salesforce,
    org,
    "Start the Salesforce connector before picking an organization.",
  );
  const env = yield* AppEnv;
  const status = yield* readingStatus(env, org);
  if (!status.orgs.some((o) => o.id === id)) {
    return yield* new BadRequest({
      message:
        "No shared connection belongs to that Salesforce organization any more.",
    });
  }
  const isPicked = yield* reach("saving", () =>
    salesforceStore(env, org).pickOrg(id, replaces),
  );
  if (!isPicked) return yield* changed();
  yield* Effect.logInfo("picked the Salesforce org to mirror", { org, id });
  // Also now: nobody is to read the last org's records while this counts.
  yield* tickSoon(env, org);
  const refused = yield* choosing(env, org, DEFAULT_OBJECTS, {
    org: id,
    objects: [],
  }).pipe(
    Effect.as(null),
    Effect.catch((err) =>
      Effect.succeed(
        // Someone else chose already, and that stands.
        err instanceof ChoiceRefused && err.reason === "changed"
          ? null
          : defaultsLine(refusalOf(err, new Map())),
      ),
    ),
  );
  yield* tickSoon(env, org);
  return { refused };
});

// refusalOf is why a choice was not saved, for the page. Salesforce's own
// words and pear's stay in the log.
const refusalOf = (err: unknown, labels: Map<string, string>) => {
  if (err instanceof ChoiceRefused) {
    const objects = err.objects.map((name) => labels.get(name) ?? name);
    return refusalLine(err.reason, objects, err.estimate?.hours);
  }
  return "The records could not be counted now. Try again later.";
};

// chooseSalesforceObjects chooses the objects to mirror, or fails and
// changes nothing. mirrored is the Salesforce org that the page showed, and
// removes the objects whose records the admin agreed to remove.
export const chooseSalesforceObjects = Effect.fn("chooseSalesforceObjects")(
  function* (
    did: DidString,
    org: DidString,
    mirrored: string,
    names: readonly string[],
    removes: readonly string[],
  ) {
    yield* requireCan(did, org, "configureConnectors");
    yield* requireRunning(
      salesforce,
      org,
      "Start the Salesforce connector before choosing objects.",
    );
    const env = yield* AppEnv;
    const status = yield* readingStatus(env, org);
    if (status.org === undefined) {
      return yield* new BadRequest({ message: PICK_ORG });
    }
    if (status.org !== mirrored) return yield* changed();
    const labels = new Map(status.objects.map((o) => [o.name, o.label]));
    const others = names.filter((name) => !labels.has(name));
    if (others.length > 0) {
      return yield* new BadRequest({
        message: refusalLine("notOffered", others),
      });
    }
    const goes = status.objects.filter(
      (o) => o.chosen && !names.includes(o.name),
    );
    if (goes.some((o) => !removes.includes(o.name))) {
      return yield* changed();
    }
    // What was checked here is what the connector replaces, or nothing.
    const { hours } = yield* choosing(env, org, names, {
      org: mirrored,
      objects: status.objects.flatMap((o) => (o.chosen ? [o.name] : [])),
    }).pipe(
      Effect.mapError(
        (err) => new BadRequest({ message: refusalOf(err, labels) }),
      ),
    );
    yield* tickSoon(env, org);
    return { hours: hours ?? null };
  },
);

// syncSalesforce looks for changes, and for who may see what, now rather
// than when that is next due. waits is why that does not happen yet.
export const syncSalesforce = Effect.fn("syncSalesforce")(function* (
  did: DidString,
  org: DidString,
) {
  yield* requireCan(did, org, "configureConnectors");
  yield* requireRunning(
    salesforce,
    org,
    "Start the Salesforce connector before syncing it.",
  );
  const env = yield* AppEnv;
  const status = yield* readingStatus(env, org);
  yield* reach("syncing", () => salesforce.enqueue(env, org, syncNow()));
  return { waits: syncWaits(status) ?? null };
});

// shareMySalesforce lets the org's connectors read with the caller's own
// connection, or stops them. The tick finds that out: nothing is due for it.
export const shareMySalesforce = (
  did: DidString,
  org: DidString,
  id: string,
  shared: boolean,
) => setMemberShared(salesforce, did, org, id, shared, poll);
