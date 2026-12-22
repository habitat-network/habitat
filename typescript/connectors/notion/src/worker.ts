// The Notion connector's Cloudflare Worker pieces
// ("@habitat-network/connector-notion/worker"). Kept apart from the main
// entry, which runs in Node (tests), because the SDK's Durable Objects
// import "cloudflare:workers".
//
// The SDK's ConnectorGroup reaches the source with one connection (the
// `source` setting). Notion reads with many, one per member who shared
// theirs, so NotionConnectorGroup adds two RPC methods: the group's usable
// connections, and a request through any one of them. Both go to pear from
// the group's Durable Object, which holds the way to pear as the group.

import {
  ConnectorGroup,
  fromRpcError,
  groupStubIn,
  type SourceRequest,
  type SourceResponse,
} from "@habitat-network/connector-sdk/worker";
import {
  ConnectionUnavailable,
  PearError,
  proxySource,
  sourceFetch,
  type Did,
  type GroupContext,
} from "@habitat-network/connector-sdk";

import { listUsableConnections, NOTION_PROVIDER, type NotionConnection, type NotionSources } from "./source.ts";

/**
 * A request's outcome as plain data: RPC loses error classes, and the
 * connector tells an unusable connection (that member reads nothing now)
 * from a failure to retry.
 */
export type ConnectionResult =
  | { ok: true; response: SourceResponse }
  | { ok: false; unavailable?: string; pear?: { status: number; error: string; message?: string } };

/** The host's group object for the Notion connector: implement pearFetch as for any ConnectorGroup. */
export abstract class NotionConnectorGroup<E = unknown> extends ConnectorGroup<E> {
  /** The group's connections its session may use (listUsable). */
  async notionConnections(): Promise<NotionConnection[]> {
    return listUsableConnections(this.pearFetch(), NOTION_PROVIDER);
  }

  /** One request to Notion through pear's proxy, with this connection's token. */
  async notionRequest(connection: string, req: SourceRequest): Promise<ConnectionResult> {
    try {
      return { ok: true, response: await proxySource(this.pearFetch(), connection, req) };
    } catch (err) {
      if (err instanceof ConnectionUnavailable) return { ok: false, unavailable: err.message };
      if (err instanceof PearError) {
        const message = err.message.startsWith(`${err.error}: `)
          ? err.message.slice(err.error.length + 2)
          : undefined;
        return { ok: false, pear: { status: err.status, error: err.error, message } };
      }
      throw err;
    }
  }
}

/** NotionSources over the group's NotionConnectorGroup. */
export function notionWorkerSources<G extends NotionConnectorGroup>(
  groups: DurableObjectNamespace<G>,
  group: Did,
): NotionSources {
  const stub = groupStubIn(groups, group) as unknown as DurableObjectStub<NotionConnectorGroup>;
  return {
    async connections() {
      try {
        return (await stub.notionConnections()) as NotionConnection[];
      } catch (err) {
        throw fromRpcError(err);
      }
    },
    fetch: (connection) =>
      sourceFetch(async (req) => {
        const out = (await stub.notionRequest(connection, req)) as ConnectionResult;
        if (out.ok) {
          return {
            ...out.response,
            headers: out.response.headers.map(([n, v]): [string, string] => [n ?? "", v ?? ""]),
          };
        }
        if (out.unavailable !== undefined) throw new ConnectionUnavailable(out.unavailable);
        const p = out.pear!;
        throw new PearError(p.status, p.error, p.message);
      }),
  };
}

/** The connector's sources in a Worker: pass to createNotionConnector. */
export function workerSources<G extends NotionConnectorGroup>(
  groups: DurableObjectNamespace<G>,
): (ctx: GroupContext) => NotionSources {
  return (ctx) => notionWorkerSources(groups, ctx.group);
}
