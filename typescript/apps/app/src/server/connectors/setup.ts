import type { Session } from "@atproto/oauth-client";
import type { DidString } from "@atproto/syntax";
import { network } from "api";
import { Effect } from "effect";
import { DrizzleSessionStore, DrizzleStateStore } from "internal/oauthClient";
import { getDb } from "@/db";
import { BadRequest } from "@/server/effect/errors";
import { AppEnv, messageOf } from "@/server/effect/services";
import type { OAuthAppState } from "@/server/oauth";
import { Xrpc } from "@/server/xrpc/client";
import {
  covers,
  enabledConnectors,
  keepPrevious,
  type ConnectorId,
  type ConnectorSpec,
} from "./catalog";

// What happens to the group's connectors when an admin authorizes the
// group (completeOAuth in fns/auth.ts), and the page's view of them.
//
// The group has one session, which every connector runs on. Pear narrows a
// new one to what the authorizing admin may grant, so it can carry fewer
// connector scopes than the session it replaces. A narrower session never
// replaces a working one: when the new session can't run a connector the
// previous one ran, the previous one is put back and the admin is told.

const sessions = (env: Env) =>
  new DrizzleSessionStore(getDb(env), env.APP_CREDENTIALS_KEY);

const connectorsOf = (env: Env) =>
  enabledConnectors(String(env.APP_CONNECTORS));

const reach = <A>(what: string, call: () => Promise<A>) =>
  Effect.tryPromise({
    try: call,
    catch: (cause) =>
      new BadRequest({ message: `${what}: ${messageOf(cause)}` }),
  });

// previousGroupSession is the group session an OAuth callback is about to
// replace, read before the callback runs: the callback stores the new one
// under the same DID. The pending request's state says which group it is.
// Undefined for a flow that isn't a group authorize, or a group with none.
export const previousGroupSession = Effect.fn("previousGroupSession")(
  function* (params: Record<string, string>) {
    const env = yield* AppEnv;
    if (!params.state) return undefined;
    const db = getDb(env);
    return yield* Effect.promise(async () => {
      const pending = await new DrizzleStateStore(
        db,
        env.APP_CREDENTIALS_KEY,
      ).get(params.state!);
      if (!pending?.appState) return undefined;
      const app = JSON.parse(pending.appState) as OAuthAppState;
      if (app.kind !== "org") return undefined;
      return sessions(env).get(app.orgDid);
    }).pipe(Effect.orElseSucceed(() => undefined));
  },
);

// settleGroupSession decides between the group's new session and the one
// it replaced: it puts the previous one back when the new one can't run a
// connector the previous one ran, and returns those connectors.
export const settleGroupSession = Effect.fn("settleGroupSession")(function* (
  org: DidString,
  previous: Session | undefined,
) {
  const env = yield* AppEnv;
  if (!previous) return [] as ConnectorId[];
  const store = sessions(env);
  const next = yield* reach("reading the new session", () => store.get(org));
  const lost = keepPrevious(
    previous.tokenSet.scope,
    next?.tokenSet.scope,
    connectorsOf(env),
  );
  if (lost.length > 0) {
    yield* reach("keeping the previous session", () =>
      store.set(org, previous),
    );
    yield* Effect.logInfo("kept the group's previous session", { org, lost });
  }
  return lost;
});

// Runner is how the app sets up and reads one connector's objects.
interface Runner {
  connection(org: DidString): Promise<string | undefined>;
  running(org: DidString): Promise<boolean>;
  // start's connection is undefined for a connector that reads with
  // members' connections (ConnectorSpec.memberConnections).
  start(org: DidString, connection: string | undefined): Promise<void>;
}

export const runnerFor = (env: Env, id: ConnectorId) =>
  Effect.promise(async (): Promise<Runner> => {
    if (id === "slack") {
      const m = await import("./slack");
      return {
        connection: async (org) =>
          (
            (await m.slackGroup(env, org).getSetting("source")) as
              { connection?: string } | undefined
          )?.connection,
        running: (org) => m.slackRegistry(env).hasGroup(org),
        start: async (org, connection) => {
          await m.slackGroup(env, org).setSetting("source", { connection });
          await m.slackRegistry(env).addGroup(org);
          // A webhook route that can't be read must not keep the group
          // from its first crawl: the next crawl retries it.
          await m.refreshSlackWebhookAccount(env, org).catch((err: unknown) =>
            console.error("slack: refreshing the webhook account failed", {
              org,
              error: err instanceof Error ? err.message : String(err),
            }),
          );
          await m.enqueueSlack(env, org, m.slackCrawlStart());
        },
      };
    }
    if (id === "github") {
      const m = await import("./github");
      return {
        connection: async (org) =>
          (
            (await m.githubGroup(env, org).getSetting("source")) as
              { connection?: string } | undefined
          )?.connection,
        running: (org) => m.githubRegistry(env).hasGroup(org),
        start: async (org, connection) => {
          await m.githubGroup(env, org).setSetting("source", { connection });
          await m.githubRegistry(env).addGroup(org);
          // A webhook route that can't be read must not keep the group
          // from its first crawl: the next crawl retries it.
          await m.refreshGitHubWebhookAccount(env, org).catch((err: unknown) =>
            console.error("github: refreshing the webhook account failed", {
              org,
              error: err instanceof Error ? err.message : String(err),
            }),
          );
          await m.enqueueGitHub(env, org, m.githubCrawlStart());
        },
      };
    }
    if (id === "drive") {
      const m = await import("./drive");
      return {
        connection: async (org) =>
          (
            (await m.driveGroup(env, org).getSetting("source")) as
              { connection?: string } | undefined
          )?.connection,
        running: (org) => m.driveRegistry(env).hasGroup(org),
        start: async (org, connection) => {
          await m.driveGroup(env, org).setSetting("source", { connection });
          await m.driveRegistry(env).addGroup(org);
          await m.enqueueDrive(env, org, m.driveCrawlStart());
        },
      };
    }
    if (id === "notion") {
      // Notion reads with the members' shared connections, which its
      // sources list at each sync: it keeps no connection of its own.
      const m = await import("./notion");
      return {
        connection: async () => undefined,
        running: (org) => m.notionRegistry(env).hasGroup(org),
        start: async (org) => {
          await m.notionRegistry(env).addGroup(org);
          await m.enqueueNotion(env, org, m.notionSyncStart());
        },
      };
    }
    const m = await import("./reference");
    return {
      connection: async (org) =>
        (
          (await m.referenceGroup(env, org).getSetting("source")) as
            { connection?: string } | undefined
        )?.connection,
      running: (org) => m.referenceRegistry(env).hasGroup(org),
      start: async (org, connection) => {
        await m.referenceGroup(env, org).setSetting("source", { connection });
        await m.referenceRegistry(env).addGroup(org);
        await m.enqueueReference(env, org, m.crawlStart());
      },
    };
  });

// ConnectorStatus is where one connector stands in a group:
//   - "running": it has a connection and syncs (one that reads with
//     members' connections runs once granted, with however many shared);
//   - "noConnection": the session grants it, but no connection the session
//     may use exists (the admin skipped connecting it at consent);
//   - "notAuthorized": the group's session doesn't grant it, or there is
//     none: an admin has to authorize the group again, and one whose roles
//     can grant it.
export type ConnectorStatus = "running" | "noConnection" | "notAuthorized";

export interface ConnectorState {
  id: ConnectorId;
  name: string;
  status: ConnectorStatus;
  connection: string | null;
}

// usableConnections is, per connector, the group's connections its session
// may use for everything the connector does: for one that reads with
// members' connections, the members' shared ones.
const usableConnections = Effect.fn("usableConnections")(function* (
  org: DidString,
  specs: readonly ConnectorSpec[],
) {
  const xrpc = yield* Xrpc;
  const { connections } = yield* xrpc
    .asGroup(org)
    .call(network.habitat.credential.listUsable.main);
  return new Map(
    specs.map((s) => [
      s.id,
      connections
        .filter(
          (c) =>
            c.provider === s.provider &&
            !!c.member === !!s.memberConnections &&
            s.actions.every((a) => (c.actions ?? []).includes(a)),
        )
        .map((c) => c.id),
    ]),
  );
});

// startConnectors starts every connector the group's session grants and has
// a connection for, keeping the connection a running connector already
// uses while the session may still use it. It returns each connector's
// state.
export const startConnectors = Effect.fn("startConnectors")(function* (
  org: DidString,
) {
  const env = yield* AppEnv;
  const specs = connectorsOf(env);
  const session = yield* reach("reading the group's session", () =>
    sessions(env).get(org),
  );
  const granted = specs.filter((s) => covers(session?.tokenSet.scope, s));
  const usable =
    granted.length > 0
      ? yield* usableConnections(org, granted)
      : new Map<ConnectorId, string[]>();
  const out: ConnectorState[] = [];
  for (const spec of specs) {
    const runner = yield* runnerFor(env, spec.id);
    const choices = usable.get(spec.id);
    if (!choices) {
      out.push({ ...view(spec), status: "notAuthorized", connection: null });
      continue;
    }
    if (spec.memberConnections) {
      // Members share their connections whenever they like, before or
      // after: the connector starts with none and reads with those its
      // sources list at each sync.
      yield* reach(`starting ${spec.name}`, () => runner.start(org, undefined));
      yield* Effect.logInfo("started a connector", {
        org,
        connector: spec.id,
        sharedConnections: choices.length,
      });
      out.push({ ...view(spec), status: "running", connection: null });
      continue;
    }
    const current = yield* reach("reading the connector", () =>
      runner.connection(org),
    );
    const connection =
      current && choices.includes(current) ? current : choices[0];
    if (!connection) {
      out.push({ ...view(spec), status: "noConnection", connection: null });
      continue;
    }
    yield* reach(`starting ${spec.name}`, () => runner.start(org, connection));
    yield* Effect.logInfo("started a connector", {
      org,
      connector: spec.id,
      connection,
    });
    out.push({ ...view(spec), status: "running", connection });
  }
  return out;
});

// connectorStates is each connector's state, without changing anything.
export const connectorStates = Effect.fn("connectorStates")(function* (
  org: DidString,
) {
  const env = yield* AppEnv;
  const session = yield* reach("reading the group's session", () =>
    sessions(env).get(org),
  );
  const out: ConnectorState[] = [];
  for (const spec of connectorsOf(env)) {
    const runner = yield* runnerFor(env, spec.id);
    if (!covers(session?.tokenSet.scope, spec)) {
      out.push({ ...view(spec), status: "notAuthorized", connection: null });
      continue;
    }
    const running = yield* reach("reading the connector", () =>
      runner.running(org),
    );
    const connection = running
      ? yield* reach("reading the connector", () => runner.connection(org))
      : undefined;
    out.push({
      ...view(spec),
      status:
        running && (connection || spec.memberConnections)
          ? "running"
          : "noConnection",
      connection: connection ?? null,
    });
  }
  return out;
});

const view = (spec: ConnectorSpec) => ({ id: spec.id, name: spec.name });
