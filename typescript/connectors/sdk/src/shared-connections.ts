// Requests through any shared connection. A ConnectorGroup reaches the source
// with one connection (the `source` setting). Some connectors read with many,
// one per member who shared theirs, so SharedConnectionsGroup adds two RPC
// methods: the group's usable connections, and a request through any one of
// them. Both go to pear from the group's Durable Object, which holds the way
// to pear as the group.
//
// Part of "@habitat-network/connector-sdk/worker"; the main entry takes only
// the SharedSources type, as this file imports "cloudflare:workers".

import type { GroupContext } from "./context.ts";
import {
  ConnectionUnavailable,
  listUsableConnections,
  proxySource,
  sourceFetch,
  type SourceFetch,
  type SourceRequest,
  type SourceResponse,
  type UsableConnection,
} from "./credentials.ts";
import { ConnectorGroup, fromRpcError, groupStubIn, rpcErrors } from "./group-object.ts";
import { PearError } from "./pear.ts";

/** Where a connector reads its source: the connections, and requests through each. */
export interface SharedSources {
  /** The provider's connections the group's session may use. */
  connections(): Promise<UsableConnection[]>;
  /** Requests to the source through pear's proxy, with this connection's credential. */
  fetch(connection: string): SourceFetch;
}

/**
 * A request's outcome as plain data: RPC loses error classes, and the
 * connector tells an unusable connection (that member reads nothing now)
 * from a failure to retry.
 */
export type ConnectionResult =
  | { ok: true; response: SourceResponse }
  | { ok: false; unavailable?: string; pear?: { status: number; error: string; message?: string } };

/** A group object that reads through shared connections: implement pearFetch. */
export abstract class SharedConnectionsGroup<E = unknown> extends ConnectorGroup<E> {
  /** The group's connections to the provider its session may use (listUsable). */
  async sharedConnections(provider: string): Promise<UsableConnection[]> {
    return rpcErrors(() => listUsableConnections(this.pearFetch(), provider));
  }

  /** One request to the source through pear's proxy, with this connection's credential. */
  async sharedRequest(connection: string, req: SourceRequest): Promise<ConnectionResult> {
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

/** SharedSources in a Worker, over each group's SharedConnectionsGroup. */
export function sharedWorkerSources<G extends SharedConnectionsGroup>(
  groups: DurableObjectNamespace<G>,
  provider: string,
): (ctx: GroupContext) => SharedSources {
  return (ctx) => {
    const group = groupStubIn(groups, ctx.group);
    const stub = group as unknown as DurableObjectStub<SharedConnectionsGroup>;
    return {
      async connections() {
        try {
          return (await stub.sharedConnections(provider)) as UsableConnection[];
        } catch (err) {
          throw fromRpcError(err);
        }
      },
      fetch: (connection) =>
        sourceFetch(async (req) => {
          const out = (await stub.sharedRequest(connection, req)) as ConnectionResult;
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
  };
}
