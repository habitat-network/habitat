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
  slackConnector,
  SlackClient,
  urlVerificationChallenge,
  type SlackBody,
  type SlackUser,
} from "@habitat-network/connector-slack";

export {
  crawlStart as slackCrawlStart,
  identitiesSet as slackIdentitiesSet,
  suggestIdentities as suggestSlackIdentities,
} from "@habitat-network/connector-slack";
import { sessionHosts } from "@/server/xrpc/transport";

// The Slack connector (typescript/connectors/slack), hosted in this Worker
// like the reference connector (./reference.ts): it reaches pear with the
// group's session, and the workspace's bot token and the Slack app's
// signing secret stay in pear. Each group connects through its own Slack
// app (a credential integration), whose Events API Request URL is this
// Worker's /connectors/slack/webhook/<group DID>.

export class SlackConnectorGroup extends ConnectorGroup<Env> {
  protected pearFetch(): FetchHandler {
    const host = sessionHosts(this.env).group(this.did as DidString);
    return (path, init) => host.fetch(path as `/${string}`, init);
  }
}

export class SlackConnectorRegistry extends ConnectorRegistry<Env> {}

export function slackGroup(env: Env, org: DidString) {
  return groupStubIn(env.SLACK_CONNECTOR, org);
}

export function slackRegistry(env: Env) {
  return registryStubIn(env.SLACK_CONNECTOR_REGISTRY);
}

// listSlackUsers lists the workspace's users through pear's proxy, for
// linking them to members.
export async function listSlackUsers(
  env: Env,
  org: DidString,
): Promise<SlackUser[]> {
  const group = slackGroup(env, org);
  const source = new SlackClient(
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

function queues(env: Env): LaneQueues<SlackBody> {
  return {
    access: env.SLACK_CONNECTOR_ACCESS,
    content: env.SLACK_CONNECTOR_CONTENT,
  } as LaneQueues<SlackBody>;
}

export function enqueueSlack(
  env: Env,
  org: DidString,
  work: { lane: "access" | "content"; body: SlackBody }[],
): Promise<void> {
  return sendEnvelopes(queues(env), org, work);
}

const QUEUES = new Set(["connector-slack-access", "connector-slack-content"]);

// handleSlackQueue runs a batch from either of the connector's queues;
// false when the batch is from some other queue.
export async function handleSlackQueue(
  batch: MessageBatch<unknown>,
  env: Env,
): Promise<boolean> {
  if (!QUEUES.has(batch.queue)) return false;
  await runBatch(
    batch as MessageBatch<Envelope>,
    workerContext(env.SLACK_CONNECTOR, queues(env)),
    slackConnector,
  );
  return true;
}

// crawlSlackGroups enqueues every connected group's periodic crawl.
export async function crawlSlackGroups(env: Env): Promise<void> {
  for (const org of await slackRegistry(env).listGroups()) {
    await enqueueSlack(env, org as DidString, crawlStart());
  }
}

const WEBHOOK_PATH =
  /^\/connectors\/slack\/webhook\/(did:[a-z]+:[a-zA-Z0-9._:%-]+)$/;

export function isSlackWebhook(url: URL): boolean {
  return WEBHOOK_PATH.test(url.pathname);
}

// handleSlackWebhook takes one Events API request for a group.
//
// Slack checks a Request URL with url_verification when an admin enters it
// in the Slack app's settings, usually before the workspace is connected,
// so there is no connection yet for pear to verify with. The challenge is
// answered unverified: echoing it discloses nothing. Every event_callback
// is verified by pear with the group's connection before it becomes work.
// Slack retries a request not answered in 3 s, and work is idempotent, so a
// retry costs only a repeat read.
export async function handleSlackWebhook(
  request: Request,
  env: Env,
): Promise<Response> {
  if (request.method !== "POST") {
    return new Response("method not allowed", { status: 405 });
  }
  const org = WEBHOOK_PATH.exec(new URL(request.url).pathname)?.[1];
  if (!org) return new Response("not found", { status: 404 });
  const raw = await request.text();
  let payload: unknown;
  try {
    payload = JSON.parse(raw);
  } catch {
    return new Response("bad body", { status: 400 });
  }
  const challenge = urlVerificationChallenge(payload);
  if (challenge !== undefined) return Response.json({ challenge });

  if (!(await slackRegistry(env).hasGroup(org))) {
    return new Response("not found", { status: 404 });
  }
  const headers: Record<string, string> = {};
  request.headers.forEach((value, name) => {
    headers[name] = value;
  });
  let valid: boolean;
  try {
    valid = await slackGroup(env, org as DidString).verifyWebhook(raw, headers);
  } catch (err) {
    console.error("slack webhook: verification failed", {
      org,
      error: err instanceof Error ? err.message : String(err),
    });
    return new Response("verification unavailable", { status: 503 });
  }
  if (!valid) return new Response("bad signature", { status: 401 });
  await enqueueSlack(env, org as DidString, eventToWork(payload));
  return new Response(null, { status: 200 });
}
