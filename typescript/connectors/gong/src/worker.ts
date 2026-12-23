// The Gong connector's Cloudflare Worker pieces ("@habitat-network/connector-gong/worker"). Kept
// apart from the main entry, which runs in Node (tests), because the SDK's Durable Objects import
// "cloudflare:workers".
//
// GongConnectorGroup keeps the connector's tables in the group's database, beside GroupState's, and
// serves them by one RPC method, so a change to many rows is one call and nothing runs in between.

import { ConnectorGroup, durableSql, groupStubIn } from "@habitat-network/connector-sdk/worker";
import type { GroupContext } from "@habitat-network/connector-sdk";

import { callStore, GongStore, storeVia, type AsyncGongStore } from "./store.ts";

/** The host's group object for Gong: implement pearFetch as for any ConnectorGroup. */
export abstract class GongConnectorGroup<E = unknown> extends ConnectorGroup<E> {
  private readonly store = new GongStore(durableSql(this.ctx.storage.sql), this.state);

  /** One GongStore call, by name. */
  gong(method: string, args: unknown[]): unknown {
    return callStore(this.store, method, args);
  }
}

/** The connector's store in a Worker: pass to createGongConnector. */
export function workerStore<G extends GongConnectorGroup>(
  groups: DurableObjectNamespace<G>,
): (ctx: GroupContext) => AsyncGongStore {
  return (ctx) => {
    const stub = groupStubIn(groups, ctx.group) as unknown as {
      gong(method: string, args: unknown[]): Promise<unknown>;
    };
    return storeVia((method, args) => stub.gong(method, args));
  };
}
