// The Salesforce connector's Cloudflare Worker pieces
// ("@habitat-network/connector-salesforce/worker"). Kept apart from the main entry, which runs in
// Node (tests), because the SDK's Durable Objects import "cloudflare:workers".
//
// SalesforceConnectorGroup reads Salesforce through the members' shared connections, and keeps the
// connector's tables in the group's database, beside GroupState's. It serves them by one RPC
// method, so a change to many rows is one call and nothing runs in between.

import {
  durableSql,
  groupStubIn,
  SharedConnectionsGroup,
} from "@habitat-network/connector-sdk/worker";
import type { GroupContext } from "@habitat-network/connector-sdk";

import { callStore, storeVia, type AsyncSalesforceStore } from "./store-rpc.ts";
import { SalesforceStore } from "./store.ts";

/** The host's group object for Salesforce: implement pearFetch as for any ConnectorGroup. */
export abstract class SalesforceConnectorGroup<E = unknown> extends SharedConnectionsGroup<E> {
  private readonly store = new SalesforceStore(durableSql(this.ctx.storage.sql), this.state);

  /** One SalesforceStore call, by name. */
  salesforce(method: string, args: unknown[]): unknown {
    return callStore(this.store, method, args);
  }
}

/** The connector's store in a Worker: pass to createSalesforceConnector. */
export function workerStore<G extends SalesforceConnectorGroup>(
  groups: DurableObjectNamespace<G>,
): (ctx: GroupContext) => AsyncSalesforceStore {
  return (ctx) => {
    const stub = groupStubIn(groups, ctx.group) as unknown as {
      salesforce(method: string, args: unknown[]): Promise<unknown>;
    };
    return storeVia((method, args) => stub.salesforce(method, args));
  };
}
