import type { DidString } from "@atproto/syntax";
import {
  ConnectorGroup,
  fromRpcError,
  groupStubIn,
  registryStubIn,
  routeSharedWebhook,
  sendEnvelopes,
  workerContext,
  type ConnectorRegistry,
  type LaneQueues,
} from "@habitat-network/connector-sdk/worker";
import {
  runBatch,
  sourceFetch,
  type Connector,
  type Envelope,
  type FetchHandler,
  type Lane,
  type SourceFetch,
  type UsableConnection,
} from "@habitat-network/connector-sdk";
import { PdsSession } from "@/server/hosts/pdsSession";
import { hostRequest } from "@/server/xrpc/transport";
import type { ConnectorId } from "./catalog";

// How this Worker hosts a connector (typescript/connectors/*): each
// connector's group object holds the connector's own session for the group
// (see PdsSession), and reaches pear with it, so the source's credentials
// stay in pear. Each connector module describes itself with a HostDef;
// hostConnector turns that into its queue consumer, webhook route, cron work
// and start, which setup.ts and entry.ts reach through HOSTED.

/** One piece of queue work for a group. */
export type Work<B> = { lane: Lane; body: B };

/**
 * Sends to pear as the group, with the connector's session for it. It holds
 * the session, so a group object calls this once.
 */
export function connectorPearFetch(
  env: Env,
  id: ConnectorId,
  did: string,
): FetchHandler {
  // A connector's session is only its credential: forgetting it leaves the
  // group as it is.
  const session = new PdsSession(env, did, async () => {}, id);
  return async (path, init) =>
    session.send(await hostRequest(path as `/${string}`, init));
}

/**
 * base, reaching pear with the connector's session: what each connector's
 * group object extends. The object holds the one session from the start.
 */
export function withConnectorSession<
  B extends abstract new (...args: any[]) => ConnectorGroup<Env>,
>(base: B, id: ConnectorId) {
  abstract class WithConnectorSession extends base {
    private readonly fetchAsConnector = connectorPearFetch(
      this.env,
      id,
      this.did,
    );

    protected pearFetch(): FetchHandler {
      return this.fetchAsConnector;
    }
  }
  return WithConnectorSession;
}

export type GroupStub = DurableObjectStub<ConnectorGroup<Env>>;
export type RegistryStub = DurableObjectStub<ConnectorRegistry<Env>>;

export interface HostDef<B> {
  id: ConnectorId;
  connector(env: Env): Connector<B>;
  group(env: Env): DurableObjectNamespace<ConnectorGroup<Env>>;
  registry(env: Env): DurableObjectNamespace<ConnectorRegistry<Env>>;
  queues(env: Env): LaneQueues<B>;
  queueNames: readonly [access: string, content: string];
  /** Work for a group's first crawl, and for the long cron's. */
  crawlStart(): Work<B>[];
  /**
   * Work for when an admin connects the group, or connects it again; default
   * crawlStart.
   */
  onStart?(): Work<B>[];
  /** Whether the long cron crawls every group; default true. */
  periodicCrawl?: boolean;
  /** Work for the short cron; omit for none. */
  poll?(): Work<B>[];
  /**
   * The source's webhooks: for a group at /connectors/<id>/webhook/<DID>,
   * and, with sharedPath, from Habitat's own app for every org.
   */
  webhook?: {
    /** Where Habitat's shared app sends every org's webhooks; omit for none. */
    sharedPath?: `/connectors/${string}/webhook`;
    /**
     * An answer needing no verification (Slack's url_verification, GitHub's
     * ping). payload is undefined when the body isn't JSON.
     */
    unverified?(request: Request, payload: unknown): Response | undefined;
    /** The source account a shared webhook is about. */
    accountOf?(payload: unknown): string | undefined;
    toWork(request: Request, payload: unknown): Work<B>[];
    /**
     * Read the body as JSON only once it verified: a bad signature is 401
     * whatever the body. Default false: 400 before verification.
     */
    parseAfterVerify?: boolean;
    /** The status of an accepted webhook; default 200. */
    acceptedStatus?: number;
  };
}

export interface Hosted<B> {
  id: ConnectorId;
  groupOf(env: Env, org: DidString): GroupStub;
  registryOf(env: Env): RegistryStub;
  enqueue(env: Env, org: DidString, work: Work<B>[]): Promise<void>;
  /** Runs a batch from either of the connector's queues; false for another queue's. */
  handleQueue(batch: MessageBatch<unknown>, env: Env): Promise<boolean>;
  /**
   * The long cron: every group's periodic crawl. Fails after the last group
   * if any failed.
   */
  crawlGroups(env: Env): Promise<void>;
  /** The short cron: every group's poll. Fails as crawlGroups does. */
  pollGroups(env: Env): Promise<void>;
  /** The connection the group's connector reads with, if it has one. */
  connection(env: Env, org: DidString): Promise<string | undefined>;
  /**
   * Takes the connection away, and stops the connector as stop does: it reads
   * nothing, and changes nothing it has mirrored, until it is started with one
   * again.
   */
  clearConnection(env: Env, org: DidString): Promise<void>;
  /** The connections the connector's session for the group may use. */
  usable(env: Env, org: DidString): Promise<UsableConnection[]>;
  running(env: Env, org: DidString): Promise<boolean>;
  /**
   * Stops the connector for the group, until it is started again: no cron
   * queues work for it, and no shared webhook reaches it. What it mirrored
   * stays, with its readers.
   */
  stop(env: Env, org: DidString): Promise<void>;
  /**
   * Starts the connector for the group with connection, then its first
   * crawl. If that fails, a connector that wasn't running still isn't.
   * connection is undefined for a connector that reads with
   * members' connections (ConnectorSpec.memberConnections).
   */
  start(
    env: Env,
    org: DidString,
    connection: string | undefined,
  ): Promise<void>;
  isWebhook(url: URL): boolean;
  handleWebhook(request: Request, env: Env): Promise<Response>;
  /** Requests to the group's source through pear's proxy. */
  sourceFetch(env: Env, org: DidString): SourceFetch;
}

const errorOf = (err: unknown) =>
  err instanceof Error ? err.message : String(err);

function headersOf(request: Request): Record<string, string> {
  const headers: Record<string, string> = {};
  request.headers.forEach((value, name) => {
    headers[name] = value;
  });
  return headers;
}

const NOT_JSON = Symbol("not JSON");

export function hostConnector<B>(def: HostDef<B>): Hosted<B> {
  const { id, webhook } = def;
  const queueNames = new Set<string>(def.queueNames);
  const groupOf = (env: Env, org: DidString) =>
    groupStubIn(def.group(env), org) as GroupStub;
  const registryOf = (env: Env) =>
    registryStubIn(def.registry(env)) as RegistryStub;
  const enqueue = (env: Env, org: DidString, work: Work<B>[]) =>
    sendEnvelopes(def.queues(env), org, work);

  // eachGroup does something for every group, past those it fails for: they
  // must not keep the others from it, tick after tick.
  const eachGroup = async (
    env: Env,
    what: string,
    run: (org: DidString) => Promise<void>,
  ) => {
    const orgs = await registryOf(env).listGroups();
    let failed = 0;
    for (const org of orgs) {
      try {
        await run(org as DidString);
      } catch (err) {
        failed++;
        console.error(`${id}: ${what} a group failed`, {
          org,
          error: errorOf(err),
        });
      }
    }
    if (failed > 0) {
      throw new Error(
        `${id}: ${what} failed for ${failed} of ${orgs.length} groups`,
      );
    }
  };

  // refreshWebhookAccount records the account by which webhooks of
  // Habitat's shared app reach the group, or records that none does (the
  // group connected through the org's own app), so a shared webhook's
  // backfill doesn't ask it again. Failures are logged: a route that can't
  // be read must not keep the group from its crawl, and the next crawl
  // retries it (a shared webhook's backfill too, once its cooldown is over).
  const refreshWebhookAccount = async (env: Env, org: DidString) => {
    if (!webhook?.sharedPath) return;
    try {
      const account = await groupOf(env, org).sharedWebhookAccount();
      await registryOf(env).setWebhookAccount(org, account);
    } catch (err) {
      console.error(`${id}: refreshing the webhook account failed`, {
        org,
        error: errorOf(err),
      });
    }
  };

  const perGroupPath = new RegExp(
    `^/connectors/${id}/webhook/(did:[a-z]+:[a-zA-Z0-9._:%-]+)$`,
  );

  return {
    id,
    groupOf,
    registryOf,
    enqueue,

    async handleQueue(batch, env) {
      if (!queueNames.has(batch.queue)) return false;
      const queues = def.queues(env);
      await runBatch(
        batch as MessageBatch<Envelope>,
        workerContext(def.group(env), queues),
        def.connector(env) as Connector,
      );
      return true;
    },

    async crawlGroups(env) {
      if (def.periodicCrawl === false) return;
      // Also refreshes how the shared app's webhooks reach each group: an
      // admin may have reconnected it to another account, or another app.
      await eachGroup(env, "crawling", async (org) => {
        await refreshWebhookAccount(env, org);
        await enqueue(env, org, def.crawlStart());
      });
    },

    async pollGroups(env) {
      const { poll } = def;
      if (!poll) return;
      await eachGroup(env, "polling", (org) => enqueue(env, org, poll()));
    },

    async connection(env, org) {
      const source = (await groupOf(env, org).getSetting("source")) as
        { connection?: string } | undefined;
      return source?.connection;
    },

    async clearConnection(env, org) {
      await groupOf(env, org).setSetting("source", undefined);
      await registryOf(env).removeGroup(org);
    },

    stop: (env, org) => registryOf(env).removeGroup(org),

    async usable(env, org) {
      try {
        return (await groupOf(
          env,
          org,
        ).usableConnections()) as UsableConnection[];
      } catch (err) {
        throw fromRpcError(err);
      }
    },

    running: (env, org) => registryOf(env).hasGroup(org),

    async start(env, org, connection) {
      if (connection !== undefined) {
        await groupOf(env, org).setSetting("source", { connection });
      }
      const registry = registryOf(env);
      const wasRunning = await registry.hasGroup(org);
      await registry.addGroup(org);
      try {
        await refreshWebhookAccount(env, org);
        await enqueue(env, org, (def.onStart ?? def.crawlStart)());
      } catch (err) {
        if (!wasRunning) await registry.removeGroup(org);
        throw err;
      }
    },

    isWebhook(url) {
      if (!webhook) return false;
      return (
        url.pathname === webhook.sharedPath || perGroupPath.test(url.pathname)
      );
    },

    // handleWebhook takes one webhook request: for a group, at its own URL,
    // or from Habitat's shared app, for the groups connected to the account
    // it is about. Pear verifies each with the group's connection before it
    // becomes work, and checks it is about the connection's own account.
    async handleWebhook(request, env) {
      if (request.method !== "POST") {
        return new Response("method not allowed", { status: 405 });
      }
      const path = new URL(request.url).pathname;
      const org = perGroupPath.exec(path)?.[1] as DidString | undefined;
      if (!webhook || (!org && path !== webhook.sharedPath)) {
        return new Response("not found", { status: 404 });
      }
      const raw = await request.text();
      let payload: unknown;
      try {
        payload = JSON.parse(raw);
      } catch {
        payload = NOT_JSON;
      }
      const answer = webhook.unverified?.(
        request,
        payload === NOT_JSON ? undefined : payload,
      );
      if (answer) return answer;
      const badBody = () => new Response("bad body", { status: 400 });
      if (payload === NOT_JSON && !webhook.parseAfterVerify) return badBody();
      const headers = headersOf(request);
      const accepted = () =>
        new Response(null, { status: webhook.acceptedStatus ?? 200 });

      if (!org) {
        if (payload === NOT_JSON) return badBody();
        return routeSharedWebhook({
          account: webhook.accountOf?.(payload),
          groups: (account) => registryOf(env).groupsForWebhookAccount(account),
          // Concurrently: Slack retries a request not answered in 3 s.
          // This webhook is not verified yet, so the registry bounds what
          // it can cause: a few groups at once, and each group, whether or
          // not its route could be read, once per cooldown
          // (claimWebhookBackfill). The long cron asks every group anyway.
          backfill: async () => {
            const orgs = await registryOf(env).claimWebhookBackfill();
            await Promise.all(
              orgs.map((o) => refreshWebhookAccount(env, o as DidString)),
            );
          },
          deliver: async (group) => {
            const g = group as DidString;
            const valid = await groupOf(env, g).verifyWebhook(raw, headers);
            if (valid) await enqueue(env, g, webhook.toWork(request, payload));
            return valid;
          },
        });
      }

      if (!(await registryOf(env).hasGroup(org))) {
        return new Response("not found", { status: 404 });
      }
      let valid: boolean;
      try {
        valid = await groupOf(env, org).verifyWebhook(raw, headers);
      } catch (err) {
        console.error(`${id} webhook: verification failed`, {
          org,
          error: errorOf(err),
        });
        return new Response("verification unavailable", { status: 503 });
      }
      if (!valid) return new Response("bad signature", { status: 401 });
      if (payload === NOT_JSON) return badBody();
      await enqueue(env, org, webhook.toWork(request, payload));
      return accepted();
    },

    sourceFetch(env, org) {
      const group = groupOf(env, org);
      return sourceFetch(async (req) => {
        try {
          const res = await group.sourceRequest(req);
          return {
            ...res,
            headers: res.headers.map(([n, v]): [string, string] => [
              n ?? "",
              v ?? "",
            ]),
          };
        } catch (err) {
          throw fromRpcError(err);
        }
      });
    },
  };
}

/**
 * One firing of a cron: every connector's polls and, with crawl, crawls. One
 * that fails does not keep the others from theirs; the cron fails after them.
 */
export async function runCron(
  hosted: Hosted<unknown>[],
  env: Env,
  { crawl }: { crawl: boolean },
): Promise<void> {
  const errors: string[] = [];
  const failed = (err: unknown) => void errors.push(errorOf(err));
  for (const h of hosted) await h.pollGroups(env).catch(failed);
  if (crawl) for (const h of hosted) await h.crawlGroups(env).catch(failed);
  if (errors.length > 0) throw new Error(errors.join("; "));
}

/**
 * Every connector the app hosts, loaded when first used. entry.ts loops
 * over these for webhooks, queues and crons; setup.ts starts and reads them.
 */
export const HOSTED: Record<ConnectorId, () => Promise<Hosted<unknown>>> = {
  reference: async () => (await import("./reference")).reference,
  slack: async () => (await import("./slack")).slack,
  github: async () => (await import("./github")).github,
  drive: async () => (await import("./drive")).drive,
  notion: async () => (await import("./notion")).notion,
  gong: async () => (await import("./gong")).gong,
  salesforce: async () => (await import("./salesforce")).salesforce,
};
