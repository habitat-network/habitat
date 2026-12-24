// The Salesforce connector's handlers. Content work reads Salesforce, writes records and stores who
// should read each space; access work only gives pear the stored readers. So readers lost on the
// way, to a crash or a lost message, are applied by the next tick.

import {
  createIdentities,
  isSpaceNotFound,
  type Connector,
  type Did,
  type GroupContext,
  type IdentityAccessBody,
  type IdentityContentBody,
  type Lane,
  type SharedSources,
} from "@habitat-network/connector-sdk";

import { NS } from "./objects.ts";
import { queueApply, runAll, spaceOf } from "./run.ts";
import { tick } from "./schedule.ts";
import type { AsyncSalesforceStore } from "./store-rpc.ts";

export const IDENTITIES_SPACE_TYPE = `${NS}.identities`;
export const IDENTITY_COLLECTION = `${NS}.identity`;

export type SalesforceBody =
  /**
   * no: given to a tick that another one queued, as it had work left; of those only the last one goes
   * on. due: a poll and a round are due, whatever the time.
   */
  | { t: "tick"; no?: number; due?: true }
  /** Gives pear the stored readers of these spaces, by key. */
  | { t: "apply"; keys: string[] }
  | IdentityContentBody
  | IdentityAccessBody;

export type Work = { lane: Lane; body: SalesforceBody };

export interface SalesforceOptions {
  store(ctx: GroupContext): AsyncSalesforceStore;
  /** The members' shared connections. */
  sources(ctx: GroupContext): SharedSources;
  /** The clock, in ms. Default Date.now. */
  now?: () => number;
  /** What one tick may do, for tests. */
  limits?: Partial<TickLimits>;
}

/** After so many calls to Salesforce, or so much, or so long, a tick begins nothing more. */
export interface TickLimits {
  calls: number;
  /** Characters of the records it fetched. */
  read: number;
  ms: number;
  /** Records of one step. */
  batch?: number;
}

/** What the cron queues: a tick. It does what is due, and queues the next one if work is left. */
export function poll(): Work[] {
  return [{ lane: "content", body: { t: "tick" } }];
}

/** When a company connects, and now and then after: a tick, and the links of users to members. */
export function crawlStart(): Work[] {
  return [
    ...poll(),
    { lane: "access", body: { t: "identities.match" } },
    { lane: "access", body: { t: "identities.access" } },
  ];
}

/** Someone wants what is new now: a tick with the poll and a round due. */
export function syncNow(): Work[] {
  return [{ lane: "content", body: { t: "tick", due: true } }];
}

/** Replaces the mapping of Salesforce user ids to member DIDs. It names people; it grants nothing. */
export function identitiesSet(map: Record<string, Did>): Work[] {
  return [{ lane: "access", body: { t: "identities.set", map, at: Date.now() } }];
}

/** Gives pear one space's stored readers. */
async function applyReaders(
  ctx: GroupContext<"access">,
  store: AsyncSalesforceStore,
  key: string,
): Promise<void> {
  const apply = await store.beginApply(key);
  // Deleted since this was queued.
  if (!apply) return;
  const { gen, version, users } = apply;
  let given: boolean;
  try {
    given = await ctx.pear.setMembers(spaceOf(ctx.group, key), users, { key, gen });
  } catch (err) {
    if (!isSpaceNotFound(err)) throw err;
    // Its readers stay owed, and placing asks for the space again.
    await store.missing(key);
    return;
  }
  // Refused, a newer apply claimed the space: it reports for itself, and may yet have failed. And
  // if the readers changed meanwhile, those stay owed: whoever changed them queued their apply.
  if (given) await store.applied(key, version);
}

export function createSalesforceConnector(o: SalesforceOptions): Connector<SalesforceBody> {
  const identities = createIdentities({
    spaceType: IDENTITIES_SPACE_TYPE,
    collection: IDENTITY_COLLECTION,
    users: (ctx) => o.store(ctx).people(),
    restage: async (ctx, changed) => queueApply(ctx, await ctx.state.stagedSpaces(changed)),
  });

  return {
    async handleContent(ctx, body) {
      if (body.t === "tick") return tick(o, ctx, body);
      if (await identities.handleContent(ctx, body)) return;
      throw new Error(`salesforce connector: no content handler for ${body.t}`);
    },
    async handleAccess(ctx, body) {
      if (body.t === "apply") {
        const store = o.store(ctx);
        await runAll(body.keys, (key) => applyReaders(ctx, store, key));
        return;
      }
      if (await identities.handleAccess(ctx, body)) return;
      throw new Error(`salesforce connector: no access handler for ${body.t}`);
    },
  };
}
