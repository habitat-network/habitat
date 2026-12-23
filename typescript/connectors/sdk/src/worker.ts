// The SDK's Cloudflare Worker pieces ("@habitat-network/connector-sdk/worker"):
// the Durable Objects, webhook verification, and the glue
// that runs handlers in a queue consumer against the group's Durable Object.
// Kept apart from the main entry, which runs in Node (tests, test kit) and
// must not import "cloudflare:workers".

import type {
  AccessPear,
  ContentPear,
  Envelope,
  GroupContext,
  Lane,
} from "./context.ts";
import { fromRpcError, groupStubIn, type ConnectorGroup } from "./group-object.ts";
import { sourceFetch, type SourceResponse } from "./credentials.ts";
import type { Did } from "./pear.ts";
import { sendBatches } from "./queue.ts";
import type { AsyncGroupState } from "./state.ts";

export * from "./group-object.ts";
export * from "./credentials.ts";
export * from "./webhook.ts";
export * from "./shared-webhook.ts";
export * from "./shared-connections.ts";

/** The connector's two queues, by lane. */
export type LaneQueues<B = unknown> = Record<Lane, Queue<Envelope<B>>>;

/** Sends each item to its lane's queue as an envelope for group. */
export async function sendEnvelopes<B>(
  queues: LaneQueues<B>,
  group: Did,
  items: { lane: Lane; body: B }[],
): Promise<void> {
  for (const lane of ["access", "content"] as const) {
    const envelopes = items
      .filter((i) => i.lane === lane)
      .map(({ body }) => ({ group, lane, body }));
    for (const batch of sendBatches(envelopes)) {
      await queues[lane].sendBatch(batch.map((body) => ({ body })));
    }
  }
}

type GroupStub = DurableObjectStub<ConnectorGroup>;

/** AsyncGroupState over the group object's RPC. */
export function stubState(stub: GroupStub): AsyncGroupState {
  return {
    batch: async (calls) => (await stub.batch(calls)) as unknown[],
    getSetting: async <T>(key: string) => (await stub.getSetting(key)) as T | undefined,
    setSetting: async (key, value) => {
      await stub.setSetting(key, value);
    },
    remember: async (scope, key) => {
      await stub.remember(scope, key);
    },
    rememberAll: async (scope, keys) => {
      await stub.rememberAll(scope, keys);
    },
    forget: async (scope, key) => {
      await stub.forget(scope, key);
    },
    forgetScope: async (scope) => {
      await stub.forgetScope(scope);
    },
    isKnown: (scope, key) => stub.isKnown(scope, key),
    keys: (scope) => stub.keys(scope),
    beginCrawl: (scope) => stub.beginCrawl(scope),
    markSeen: async (crawlId, keys) => {
      await stub.markSeen(crawlId, keys);
    },
    finishCrawl: (crawlId) => stub.finishCrawl(crawlId),
    stillGone: (crawlId, keys) => stub.stillGone(crawlId, keys),
    forgetGone: (crawlId, deleted, also) => stub.forgetGone(crawlId, deleted, also),
    endCrawl: async (crawlId, also) => {
      await stub.endCrawl(crawlId, also);
    },
    nextGeneration: (key) => stub.nextGeneration(key),
    claimGeneration: (key, gen) => stub.claimGeneration(key, gen),
    acquireLease: (key, holder, ttlMs) => stub.acquireLease(key, holder, ttlMs),
    releaseLease: async (key, holder) => {
      await stub.releaseLease(key, holder);
    },
    setIdentities: (map, at) => stub.setIdentities(map, at),
    addIdentities: (links) => stub.addIdentities(links),
    owedRestage: () => stub.owedRestage(),
    clearRestage: async (owed) => {
      await stub.clearRestage(owed);
    },
    identities: () => stub.identities(),
    stageReaders: async (space, ids) => {
      await stub.stageReaders(space, ids);
    },
    stagedReaders: async (space) => (await stub.stagedReaders(space)) ?? undefined,
    stagedSpaces: (ids) => stub.stagedSpaces(ids),
    dropStaged: async (space) => {
      await stub.dropStaged(space);
    },
  };
}

/** Awaits an RPC to the group object, rebuilding a PearError it threw. */
async function rpc<T>(call: Promise<T>): Promise<T> {
  try {
    return await call;
  } catch (err) {
    throw fromRpcError(err);
  }
}

/** What both lanes may call, over RPC. */
function sharedPear(stub: GroupStub) {
  return {
    createClosedSpace: (spaceType: string, skey: string) =>
      rpc(stub.createClosedSpace(spaceType, skey)),
    createRelationSpace: (spaceType: string, skey: string) =>
      rpc(stub.createRelationSpace(spaceType, skey)),
    deleteSpace: async (space: string) => {
      await rpc(stub.deleteSpace(space));
    },
    listMembers: async (space: string) => (await rpc(stub.listMembers(space))) as Did[],
    listRecords: async (space: string, collection: string) =>
      (await rpc(stub.listRecords(space, collection))) as { rkey: string; value: unknown }[],
  };
}

/** The lane's pear over RPC: content writes records, access sets readers (guarded). */
export function stubPear<L extends Lane>(
  stub: GroupStub,
  lane: L,
): L extends "access" ? AccessPear : ContentPear {
  const shared = sharedPear(stub);
  const pear: AccessPear | ContentPear =
    lane === "access"
      ? {
          ...shared,
          setMembers: (space, readers, guard) =>
            rpc(stub.setMembersGuarded(space, readers, guard)),
          setReadRelations: (space, readers, guard) =>
            rpc(stub.setReadRelationsGuarded(space, readers, guard)),
        }
      : {
          ...shared,
          putRecords: async (space, records) => {
            await rpc(stub.putRecords(space, records));
          },
          deleteRecords: async (space, keys) => {
            await rpc(stub.deleteRecords(space, keys));
          },
        };
  return pear as L extends "access" ? AccessPear : ContentPear;
}

/**
 * The GroupContext for an envelope in a Worker: state and pear go to the
 * group's Durable Object, enqueue to the lane's queue. Pass it to runBatch.
 */
export function workerContext<B, G extends ConnectorGroup>(
  groups: DurableObjectNamespace<G>,
  queues: LaneQueues<B>,
): (e: Envelope) => GroupContext {
  return (envelope) => {
    const stub = groupStubIn(groups, envelope.group) as unknown as GroupStub;
    return {
      group: envelope.group,
      lane: envelope.lane,
      pear: stubPear(stub, envelope.lane),
      state: stubState(stub),
      source: sourceFetch(async (req): Promise<SourceResponse> => {
        const res = await rpc(stub.sourceRequest(req));
        return { ...res, headers: res.headers.map(([n, v]) => [n ?? "", v ?? ""]) };
      }),
      enqueue: async (lane: Lane, body: unknown) => {
        await queues[lane].send({ group: envelope.group, lane, body: body as B });
      },
      enqueueAll: (lane: Lane, bodies: unknown[]) =>
        sendEnvelopes(queues, envelope.group, bodies.map((body) => ({ lane, body: body as B }))),
    } as GroupContext;
  };
}
