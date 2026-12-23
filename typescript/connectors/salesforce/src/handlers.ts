// The Salesforce connector's handlers. Content work reads Salesforce, writes records and stores who
// should read each space; access work only gives pear the stored readers. So readers lost on the
// way, to a crash or a lost message, are applied by the next tick.

import {
  createIdentities,
  isSpaceNotFound,
  RetryAfter,
  type Connector,
  type Did,
  type GroupContext,
  type IdentityAccessBody,
  type IdentityContentBody,
  type Lane,
  type SharedSources,
} from "@habitat-network/connector-sdk";

import { NS } from "./objects.ts";
import {
  placeObject,
  placeSchemas,
  queueApply,
  removeObject,
  runAll,
  spaceOf,
  type Run,
} from "./place.ts";
import { SalesforceClient } from "./source.ts";
import type { AsyncSalesforceStore } from "./store-rpc.ts";

export const IDENTITIES_SPACE_TYPE = `${NS}.identities`;
export const IDENTITY_COLLECTION = `${NS}.identity`;

export type SalesforceBody =
  | { t: "tick" }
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
}

/** Replaces the mapping of Salesforce user ids to member DIDs. It names people; it grants nothing. */
export function identitiesSet(map: Record<string, Did>): Work[] {
  return [{ lane: "access", body: { t: "identities.set", map, at: Date.now() } }];
}

/** How often readers that change while they are read are read again. */
const APPLY_TRIES = 5;

/** Gives pear one space's stored readers. */
async function applyReaders(
  ctx: GroupContext<"access">,
  store: AsyncSalesforceStore,
  key: string,
): Promise<void> {
  for (let i = 0; i < APPLY_TRIES; i++) {
    // Taken before the readers are read, so that older ones never land last.
    const guard = { key, gen: await ctx.state.nextGeneration(key) };
    const readers = await store.readers(key);
    // Deleted since this was queued.
    if (!readers) return;
    const { version, users } = readers;
    // They changed since: records these may not see could be in the space by now.
    if (!(await store.applying(key, version))) continue;
    let given: boolean;
    try {
      given = await ctx.pear.setMembers(spaceOf(ctx.group, key), users, guard);
    } catch (err) {
      if (!isSpaceNotFound(err)) throw err;
      // Perhaps only refused: the readers stay owed, and placing asks for the space again.
      await store.missing(key);
      return;
    }
    // Refused, a newer apply claimed the space: it reports for itself, and may yet have failed.
    if (given) await store.applied(key, version);
    return;
  }
  throw new RetryAfter(1, `salesforce connector: the readers of ${key} keep changing`);
}

export function createSalesforceConnector(o: SalesforceOptions): Connector<SalesforceBody> {
  const now = o.now ?? Date.now;

  const identities = createIdentities({
    spaceType: IDENTITIES_SPACE_TYPE,
    collection: IDENTITY_COLLECTION,
    restage: async (ctx, changed) => queueApply(ctx, await ctx.state.stagedSpaces(changed)),
  });

  async function newRun(ctx: GroupContext<"content">, more: () => boolean): Promise<Run> {
    const store = o.store(ctx);
    const sources = o.sources(ctx);
    const ids = new Map((await store.connections()).map((c) => [c.slot, c.id]));
    return {
      ctx,
      store,
      now: now(),
      client: (slot) => new SalesforceClient(sources.fetch(ids.get(slot)!)),
      more,
    };
  }

  /** Until there is a schedule, every tick places what is known to need it. */
  async function tick(ctx: GroupContext<"content">): Promise<void> {
    let limited: RetryAfter | undefined;
    const run = await newRun(ctx, () => !limited);
    const { store } = run;
    /** At Salesforce's limit, the other objects still take away what people lost. */
    const step = async (work: () => Promise<unknown>) => {
      try {
        await work();
      } catch (err) {
        if (!(err instanceof RetryAfter)) throw err;
        limited ??= err;
      }
    };
    try {
      const chosen = await store.objects();
      const all = [...(await store.spaces()), ...(await store.schemaSpaces())];
      const gone = new Set(all.map((s) => s.object).filter((name) => !chosen.includes(name)));
      const steps = [
        ...chosen.map((object) => () => placeObject(run, object, "changed")),
        ...chosen.map((object) => () => placeSchemas(run, object)),
        ...[...gone].map((object) => () => removeObject(run, object)),
      ];
      await runAll(steps, step);
      if (limited) throw limited;
    } finally {
      // Also when something fails: readers from before may still wait.
      await queueApply(ctx, await store.toApply(Number.MAX_SAFE_INTEGER));
    }
  }

  return {
    async handleContent(ctx, body) {
      if (body.t === "tick") return tick(ctx);
      if (await identities.handleContent(ctx, body)) return;
      throw new Error(`salesforce connector: no content handler for ${body.t}`);
    },
    async handleAccess(ctx, body) {
      if (body.t === "apply") {
        const store = o.store(ctx);
        return runAll(body.keys, (key) => applyReaders(ctx, store, key));
      }
      if (await identities.handleAccess(ctx, body)) return;
      throw new Error(`salesforce connector: no access handler for ${body.t}`);
    },
  };
}
