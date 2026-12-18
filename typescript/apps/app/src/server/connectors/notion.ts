import type { DidString } from "@atproto/syntax";
import {
  ConnectorRegistry,
  groupStubIn,
  registryStubIn,
  sendEnvelopes,
  workerContext,
  type LaneQueues,
} from "@habitat-network/connector-sdk/worker";
import {
  runBatch,
  type Envelope,
  type FetchHandler,
} from "@habitat-network/connector-sdk";
import {
  createNotionConnector,
  memberConnections,
  syncStart,
  type NotionBody,
} from "@habitat-network/connector-notion";
import {
  NotionConnectorGroup as NotionGroupBase,
  workerSources,
} from "@habitat-network/connector-notion/worker";

export { syncStart as notionSyncStart } from "@habitat-network/connector-notion";
import { sessionHosts } from "@/server/xrpc/transport";

// The Notion connector (typescript/connectors/notion), hosted in this
// Worker like the Drive connector (./drive.ts). It reads with each member's
// own Notion connection, those the member shared with the org's connectors
// (pear's listUsable lists them with the member's DID), so its group object
// reaches pear with the group's session and never holds a Notion token.
// Notion sends the app no webhooks: the connector re-reads every member's
// view on a short cron, and an admin can "Sync now".
// See docs/superpowers/specs/2026-12-18-notion-connector-design.md.

export class NotionConnectorGroup extends NotionGroupBase<Env> {
  protected pearFetch(): FetchHandler {
    const host = sessionHosts(this.env).group(this.did as DidString);
    return (path, init) => host.fetch(path as `/${string}`, init);
  }
}

export class NotionConnectorRegistry extends ConnectorRegistry<Env> {}

export function notionGroup(env: Env, org: DidString) {
  return groupStubIn(env.NOTION_CONNECTOR, org);
}

export function notionRegistry(env: Env) {
  return registryStubIn(env.NOTION_CONNECTOR_REGISTRY);
}

export interface SharedMember {
  did: DidString;
  account: string | null;
}

// notionSharedMembers is the members whose shared Notion connections the
// connector reads with: the group's usable member connections, as its
// sources list them.
export async function notionSharedMembers(
  env: Env,
  org: DidString,
): Promise<SharedMember[]> {
  const stub = notionGroup(
    env,
    org,
  ) as unknown as DurableObjectStub<NotionConnectorGroup>;
  const all = memberConnections(await stub.notionConnections());
  const seen = new Map<string, SharedMember>();
  for (const c of all) {
    if (!seen.has(c.member)) {
      seen.set(c.member, {
        did: c.member as DidString,
        account: c.account ?? null,
      });
    }
  }
  return [...seen.values()];
}

function queues(env: Env): LaneQueues<NotionBody> {
  return {
    access: env.NOTION_CONNECTOR_ACCESS,
    content: env.NOTION_CONNECTOR_CONTENT,
  } as LaneQueues<NotionBody>;
}

export function enqueueNotion(
  env: Env,
  org: DidString,
  work: { lane: "access" | "content"; body: NotionBody }[],
): Promise<void> {
  return sendEnvelopes(queues(env), org, work);
}

const QUEUES = new Set(["connector-notion-access", "connector-notion-content"]);

// handleNotionQueue runs a batch from either of the connector's queues;
// false when the batch is from some other queue.
export async function handleNotionQueue(
  batch: MessageBatch<unknown>,
  env: Env,
): Promise<boolean> {
  if (!QUEUES.has(batch.queue)) return false;
  // The connector's sources are this env's group objects: it reads
  // through each group's NotionConnectorGroup.
  await runBatch(
    batch as MessageBatch<Envelope>,
    workerContext(env.NOTION_CONNECTOR, queues(env)),
    createNotionConnector({ sources: workerSources(env.NOTION_CONNECTOR) }),
  );
  return true;
}

// pollNotionGroups enqueues every connected group's sync.
export async function pollNotionGroups(env: Env): Promise<void> {
  for (const org of await notionRegistry(env).listGroups()) {
    await enqueueNotion(env, org as DidString, syncStart());
  }
}
