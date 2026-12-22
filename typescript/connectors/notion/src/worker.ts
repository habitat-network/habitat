// The Notion connector's Cloudflare Worker pieces
// ("@habitat-network/connector-notion/worker"). Kept apart from the main
// entry, which runs in Node (tests), because the SDK's Durable Objects
// import "cloudflare:workers".
//
// Notion reads with many connections, one per member who shared theirs, so
// its group object is the SDK's SharedConnectionsGroup.

import { SharedConnectionsGroup, sharedWorkerSources } from "@habitat-network/connector-sdk/worker";
import type { GroupContext } from "@habitat-network/connector-sdk";

import { NOTION_PROVIDER, type NotionSources } from "./source.ts";

/** The host's group object for the Notion connector: implement pearFetch as for any ConnectorGroup. */
export abstract class NotionConnectorGroup<E = unknown> extends SharedConnectionsGroup<E> {}

/** The connector's sources in a Worker: pass to createNotionConnector. */
export function workerSources<G extends NotionConnectorGroup>(
  groups: DurableObjectNamespace<G>,
): (ctx: GroupContext) => NotionSources {
  return sharedWorkerSources(groups, NOTION_PROVIDER);
}
