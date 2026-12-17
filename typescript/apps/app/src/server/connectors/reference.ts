import type { DidString } from "@atproto/syntax";
import {
  ConnectorGroup,
  ConnectorRegistry,
  fromRpcError,
  groupStubIn,
  registryStubIn,
  sendEnvelopes,
  workerContext,
  type LaneQueues,
} from "@habitat-network/connector-sdk/worker";
import {
  runBatch,
  sourceFetch,
  type Envelope,
  type FetchHandler,
} from "@habitat-network/connector-sdk";
import {
  crawlStart,
  eventToWork,
  referenceConnector,
  SourceClient,
  type ReferenceBody,
  type SourceUser,
} from "@habitat-network/connector-reference";

export {
  crawlStart,
  identitiesSet,
} from "@habitat-network/connector-reference";
import { sessionHosts } from "@/server/xrpc/transport";

// The reference connector (typescript/connectors/reference), hosted in this
// Worker: it mirrors the fake chat source's channels into the group's
// spaces. Hosting it here, rather than as a Worker with its own OAuth
// client, means it reaches pear with the session the app already holds for
// the group (its GroupHost), and its consumer is the app's client_id in
// pear's credential store. The source's API token and webhook secret stay
// in pear: the connector sends every source request through
// network.habitat.credential.proxy and checks webhooks with
// network.habitat.credential.verifyWebhook.
//
// One ReferenceConnectorGroup per group, named by the group's DID, keeps the
// connector's state; the two queues carry access work (readers) and
// content work (records); the cron trigger enqueues each connected group's
// periodic crawl.

export class ReferenceConnectorGroup extends ConnectorGroup<Env> {
  protected pearFetch(): FetchHandler {
    const host = sessionHosts(this.env).group(this.did as DidString);
    return (path, init) => host.fetch(path as `/${string}`, init);
  }
}

export class ReferenceConnectorRegistry extends ConnectorRegistry<Env> {}

export function referenceGroup(env: Env, org: DidString) {
  return groupStubIn(env.REFERENCE_CONNECTOR, org);
}

export function referenceRegistry(env: Env) {
  return registryStubIn(env.REFERENCE_CONNECTOR_REGISTRY);
}

// listSourceUsers lists the source's users, through pear's proxy with the
// group's connection, for linking them to members.
export async function listSourceUsers(
  env: Env,
  org: DidString,
): Promise<SourceUser[]> {
  const group = referenceGroup(env, org);
  const source = new SourceClient(
    sourceFetch(async (req) => {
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
    }),
  );
  return source.allUsers();
}

function queues(env: Env): LaneQueues<ReferenceBody> {
  return {
    access: env.REFERENCE_CONNECTOR_ACCESS,
    content: env.REFERENCE_CONNECTOR_CONTENT,
  } as LaneQueues<ReferenceBody>;
}

// enqueueReference sends work for org to the connector's queues.
export function enqueueReference(
  env: Env,
  org: DidString,
  work: { lane: "access" | "content"; body: ReferenceBody }[],
): Promise<void> {
  return sendEnvelopes(queues(env), org, work);
}

const QUEUES = new Set([
  "connector-reference-access",
  "connector-reference-content",
]);

// handleReferenceQueue runs a batch from either of the connector's queues;
// false when the batch is from some other queue.
export async function handleReferenceQueue(
  batch: MessageBatch<unknown>,
  env: Env,
): Promise<boolean> {
  if (!QUEUES.has(batch.queue)) return false;
  await runBatch(
    batch as MessageBatch<Envelope>,
    workerContext(env.REFERENCE_CONNECTOR, queues(env)),
    referenceConnector,
  );
  return true;
}

// crawlReferenceGroups enqueues the periodic crawl of every group that
// added the connector: it reconciles what webhooks missed.
export async function crawlReferenceGroups(env: Env): Promise<void> {
  for (const org of await referenceRegistry(env).listGroups()) {
    await enqueueReference(env, org as DidString, crawlStart());
  }
}

const WEBHOOK_PATH =
  /^\/connectors\/reference\/webhook\/(did:[a-z]+:[a-zA-Z0-9._:%-]+)$/;

// isReferenceWebhook says whether a request is for the connector's webhook
// route, /connectors/reference/webhook/<group DID>.
export function isReferenceWebhook(url: URL): boolean {
  return WEBHOOK_PATH.test(url.pathname);
}

// handleReferenceWebhook takes one source webhook delivery for a group: pear
// checks its signature with the group's connection, then its event becomes
// queue work. Unknown groups and bad signatures are refused before any work
// is queued.
export async function handleReferenceWebhook(
  request: Request,
  env: Env,
): Promise<Response> {
  if (request.method !== "POST") {
    return new Response("method not allowed", { status: 405 });
  }
  const org = WEBHOOK_PATH.exec(new URL(request.url).pathname)?.[1];
  if (!org) return new Response("not found", { status: 404 });
  if (!(await referenceRegistry(env).hasGroup(org))) {
    return new Response("not found", { status: 404 });
  }
  const raw = await request.text();
  const headers: Record<string, string> = {};
  request.headers.forEach((value, name) => {
    headers[name] = value;
  });
  let valid: boolean;
  try {
    valid = await referenceGroup(env, org as DidString).verifyWebhook(
      raw,
      headers,
    );
  } catch (err) {
    console.error("reference webhook: verification failed", {
      org,
      error: err instanceof Error ? err.message : String(err),
    });
    return new Response("verification unavailable", { status: 503 });
  }
  if (!valid) return new Response("bad signature", { status: 401 });
  let event: { type?: unknown; channelId?: unknown; messageId?: unknown };
  try {
    event = JSON.parse(raw) as typeof event;
  } catch {
    return new Response("bad body", { status: 400 });
  }
  const work = eventToWork({
    type: String(event.type ?? ""),
    channelId:
      typeof event.channelId === "string" ? event.channelId : undefined,
    messageId:
      typeof event.messageId === "string" ? event.messageId : undefined,
  });
  await enqueueReference(env, org as DidString, work);
  return new Response(null, { status: 204 });
}
