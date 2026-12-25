import type { DidString } from "@atproto/syntax";
import {
  ConnectorRegistry,
  fromRpcError,
  type LaneQueues,
} from "@habitat-network/connector-sdk/worker";
import type { FetchHandler } from "@habitat-network/connector-sdk";
import {
  createNotionConnector,
  memberConnections,
  NOTION_PROVIDER,
  syncPoll,
  syncStart,
  type NotionBody,
} from "@habitat-network/connector-notion";
import {
  NotionConnectorGroup as NotionGroupBase,
  workerSources,
} from "@habitat-network/connector-notion/worker";
import { connectorPearFetch, hostConnector } from "./host";

export { syncStart as notionSyncStart } from "@habitat-network/connector-notion";

// The Notion connector (typescript/connectors/notion), hosted in this
// Worker (./host.ts). It reads with each member's own Notion connection,
// those the member shared with the org's connectors (pear's listUsable
// lists them with the member's DID), so it starts with no connection of
// its own and its group object never holds a Notion token. Notion sends
// the app no webhooks: the connector re-reads every member's view on the
// short cron, and an admin can "Sync now"; the long cron does nothing more.
// See docs/superpowers/specs/2026-12-18-notion-connector-design.md.

export class NotionConnectorGroup extends NotionGroupBase<Env> {
  private fetchAsConnector: FetchHandler | undefined;

  protected pearFetch(): FetchHandler {
    return (this.fetchAsConnector ??= connectorPearFetch(
      this.env,
      "notion",
      this.did,
    ));
  }
}

export class NotionConnectorRegistry extends ConnectorRegistry<Env> {}

export const notion = hostConnector<NotionBody>({
  id: "notion",
  // The connector's sources are this env's group objects: it reads
  // through each group's NotionConnectorGroup.
  connector: (env) =>
    createNotionConnector({ sources: workerSources(env.NOTION_CONNECTOR) }),
  group: (env) => env.NOTION_CONNECTOR,
  registry: (env) => env.NOTION_CONNECTOR_REGISTRY,
  queues: (env) =>
    ({
      access: env.NOTION_CONNECTOR_ACCESS,
      content: env.NOTION_CONNECTOR_CONTENT,
    }) as LaneQueues<NotionBody>,
  queueNames: ["connector-notion-access", "connector-notion-content"],
  crawlStart: syncStart,
  periodicCrawl: false,
  // A poll leaves a sync that is still running to finish; a share change
  // or "Sync now" (syncStart) does not wait.
  poll: syncPoll,
});

export const notionGroup = notion.groupOf;
export const notionRegistry = notion.registryOf;
export const enqueueNotion = notion.enqueue;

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
  const all = memberConnections(
    await stub.sharedConnections(NOTION_PROVIDER).catch((err: unknown) => {
      throw fromRpcError(err);
    }),
  );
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
