import type { DidString } from "@atproto/syntax";
import {
  ConnectorRegistry,
  type LaneQueues,
} from "@habitat-network/connector-sdk/worker";
import type {
  FetchHandler,
  GroupContext,
} from "@habitat-network/connector-sdk";
import {
  crawlStart,
  createGongConnector,
  identitiesSet,
  poll,
  syncNow,
  type AsyncGongStore,
  type GongBody,
} from "@habitat-network/connector-gong";
import {
  GongConnectorGroup as GongGroupBase,
  workerStore,
} from "@habitat-network/connector-gong/worker";
import { Effect } from "effect";
import {
  choiceOf,
  EARLIEST_SINCE,
  gongProgress,
  syncWaits,
  type SinceChoice,
} from "@/lib/gongConnector";
import { BadRequest } from "@/server/effect/errors";
import { AppEnv } from "@/server/effect/services";
import {
  connectorView,
  linkIdentities,
  reach,
  requireRunning,
  type SourceConnectorView,
} from "@/server/fns/connectorShared";
import type { SourceUserView } from "@/server/fns/connectors";
import { orgCanConnect } from "@/server/fns/orgClient";
import { requireCan } from "@/server/group/access";
import { connectorPearFetch, hostConnector } from "./host";

// The Gong connector (typescript/connectors/gong), hosted in this Worker
// (./host.ts): the company's Gong token, which a tech admin approved, stays
// in pear. Gong sends no webhooks: the short cron queues a tick, which runs
// whatever is due and spends Gong's requests one a second.
// See docs/superpowers/specs/2026-12-22-gong-connector-design.md.

export class GongConnectorGroup extends GongGroupBase<Env> {
  private fetchAsConnector: FetchHandler | undefined;

  protected pearFetch(): FetchHandler {
    return (this.fetchAsConnector ??= connectorPearFetch(
      this.env,
      "gong",
      this.did,
    ));
  }
}

export class GongConnectorRegistry extends ConnectorRegistry<Env> {}

export const gong = hostConnector<GongBody>({
  id: "gong",
  connector: (env) =>
    createGongConnector({ store: workerStore(env.GONG_CONNECTOR) }),
  group: (env) => env.GONG_CONNECTOR,
  registry: (env) => env.GONG_CONNECTOR_REGISTRY,
  queues: (env) =>
    ({
      access: env.GONG_CONNECTOR_ACCESS,
      content: env.GONG_CONNECTOR_CONTENT,
    }) as LaneQueues<GongBody>,
  queueNames: ["connector-gong-access", "connector-gong-content"],
  crawlStart,
  // The first crawl, but with a sync that also runs at once what stopped as
  // the connection was refused, rather than up to an hour later. A list that
  // Gong refused while the others went on waits for its next day.
  onStart: () => [
    ...crawlStart().filter(({ body }) => body.t !== "tick"),
    ...syncNow(),
  ],
  poll,
});

// gongStore is the connector's own tables in the group's object.
export const gongStore = (env: Env, org: DidString): AsyncGongStore =>
  // It reads nothing of the context but the group.
  workerStore(env.GONG_CONNECTOR)({ group: org } as GroupContext);

// listGongUsers is the active Gong users, as the connector last read them:
// opening the page spends none of the day's requests to Gong.
async function listGongUsers(store: AsyncGongStore): Promise<SourceUserView[]> {
  const people = await store.people();
  return (people?.persons ?? [])
    .filter((p) => p.active)
    .map(({ id, email, name }) => ({
      id,
      name: name ?? email ?? id,
      email: email ?? "",
    }));
}

export interface GongConnectorView extends SourceConnectorView {
  // How far back calls are mirrored, the choice that is, if any still, and
  // how far the connector got. Null while it isn't running.
  mirrored: {
    since: string;
    choice: SinceChoice | null;
    progress: string[];
  } | null;
}

// The bodies of the server functions in src/server/fns/gongConnector.ts.

export const gongView = Effect.fn("gongView")(function* (
  did: DidString,
  org: DidString,
) {
  yield* requireCan(did, org, "configureConnectors");
  const store = gongStore(yield* AppEnv, org);
  const base = yield* connectorView(gong, org, {
    available: yield* orgCanConnect(did, org, "gong.io"),
    webhook: false,
    usersWhat: "the company's users",
    listUsers: () => listGongUsers(store),
  });
  const view: GongConnectorView = { ...base, mirrored: null };
  if (base.connected) {
    const status = yield* reach("reading the connector", () => store.status());
    const now = Date.now();
    view.mirrored = {
      since: status.since,
      choice: choiceOf(status.since, now) ?? null,
      progress: gongProgress(status, now),
    };
  }
  return view;
});

// chooseGongSince sets how far back calls are mirrored. An earlier date than
// before makes the connector read on from where it stopped; a later one
// takes nothing out.
export const chooseGongSince = Effect.fn("chooseGongSince")(function* (
  did: DidString,
  org: DidString,
  since: string,
) {
  yield* requireCan(did, org, "configureConnectors");
  const at = Date.parse(since);
  // Not a number for what is no date.
  if (!(at >= Date.parse(EARLIEST_SINCE) && at <= Date.now())) {
    return yield* new BadRequest({
      message: "Choose a date from 2015 on that isn't in the future.",
    });
  }
  const env = yield* AppEnv;
  yield* requireRunning(
    gong,
    org,
    "Start the Gong connector before choosing how far back it goes.",
  );
  yield* reach("saving", () => gongStore(env, org).setSince(since));
  return {};
});

// linkGong queues the map of Gong users to members.
export const linkGong = Effect.fn("linkGong")(function* (
  did: DidString,
  org: DidString,
  identities: Record<string, DidString>,
) {
  yield* requireCan(did, org, "configureConnectors");
  return yield* linkIdentities(gong, org, identities, identitiesSet, "Gong");
});

// syncGong looks for new calls and changes of who may see them now, rather
// than when they are next due. waits is why that does not happen yet.
export const syncGong = Effect.fn("syncGong")(function* (
  did: DidString,
  org: DidString,
) {
  yield* requireCan(did, org, "configureConnectors");
  const env = yield* AppEnv;
  yield* requireRunning(
    gong,
    org,
    "Start the Gong connector before syncing it.",
  );
  const status = yield* reach("reading the connector", () =>
    gongStore(env, org).status(),
  );
  yield* reach("syncing", () => gong.enqueue(env, org, syncNow()));
  return { waits: syncWaits(status, Date.now()) ?? null };
});
