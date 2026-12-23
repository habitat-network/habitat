// The Gong connector's handlers. Content work reads Gong, writes records and stores who should read
// each space; access work only gives pear the stored readers. So readers lost on the way, to a
// crash or a lost message, are applied by the next tick.

import {
  createIdentities,
  isSpaceNotFound,
  type Connector,
  type Did,
  type GroupContext,
  type IdentityAccessBody,
  type IdentityContentBody,
  type Lane,
} from "@habitat-network/connector-sdk";

import { peoplePass, type Step } from "./people.ts";
import { GongClient } from "./source.ts";
import { batches, IS_MEMBERSPACE, NS, runAll, spaceOf, type Spec } from "./spaces.ts";
import type { AsyncGongStore } from "./store.ts";

export const IDENTITIES_SPACE_TYPE = `${NS}.identities`;
export const IDENTITY_COLLECTION = `${NS}.identity`;

export type PassName =
  | "people"
  | "recent"
  | "month"
  | "scorecards"
  | "catalog"
  | "stats"
  | "coaching"
  | "tasks"
  | "all"
  | "backfill";

export type GongBody =
  /** now: passes to run whether due or not. */
  | { t: "tick"; now?: PassName[] }
  /** Gives pear the stored readers of these spaces, by key. */
  | { t: "apply"; keys: string[] }
  | IdentityContentBody
  | IdentityAccessBody;

export type Work = { lane: Lane; body: GongBody };

export interface GongOptions {
  store(ctx: GroupContext): AsyncGongStore;
  /** The clock, in ms. Default Date.now. */
  now?: () => number;
  /** Waits between requests. Default setTimeout. */
  sleep?: (ms: number) => Promise<void>;
}

/** Spaces in one apply message. */
const APPLY_BATCH = 25;

/** Replaces the mapping of Gong user ids to member DIDs; readers follow, without asking Gong. */
export function identitiesSet(map: Record<string, Did>): Work[] {
  return [{ lane: "access", body: { t: "identities.set", map, at: Date.now() } }];
}

async function queueApply(ctx: GroupContext, keys: string[]): Promise<void> {
  const bodies = batches(keys, APPLY_BATCH).map((part): GongBody => ({ t: "apply", keys: part }));
  await ctx.enqueueAll("access", bodies);
}

/** Gives pear one space's stored readers. */
async function applyReaders(
  ctx: GroupContext<"access">,
  store: AsyncGongStore,
  key: string,
): Promise<void> {
  // Taken before the readers are read, so that older ones never land last.
  const guard = { key, gen: await ctx.state.nextGeneration(key) };
  // Before they are read: a people pass in between must find the store waiting, or content would be
  // written while the older readers are being given.
  await store.willGive(key);
  const readers = await store.readers(key);
  // Deleted since this was queued.
  if (!readers) return;
  const { version, users, through } = readers;
  const space = spaceOf(ctx.group, key);
  const kind = key.slice(0, key.indexOf("/")) as Spec["kind"];
  let given: boolean;
  try {
    if (IS_MEMBERSPACE[kind]) {
      given = await ctx.pear.setMembers(space, users, guard);
    } else {
      const spaces = through.map((k) => spaceOf(ctx.group, k));
      given = await ctx.pear.setReadRelations(space, { users, spaces }, guard);
    }
  } catch (err) {
    if (!isSpaceNotFound(err)) throw err;
    // Perhaps only refused: the readers stay owed, and the people pass asks for the space again.
    await store.markMissing(key);
    return;
  }
  // Refused, a newer apply claimed the space: it reports for itself, and may yet have failed.
  if (given) await store.applied(key, version);
}

export function createGongConnector(o: GongOptions): Connector<GongBody> {
  const now = o.now ?? Date.now;

  const identities = createIdentities({
    spaceType: IDENTITIES_SPACE_TYPE,
    collection: IDENTITY_COLLECTION,
    users: async (ctx) => {
      const { persons = [] } = (await o.store(ctx).people()) ?? {};
      return persons.filter((p) => p.active).map(({ id, email }) => ({ id, email }));
    },
    restage: async (ctx, changed) => {
      const keys = await ctx.state.stagedSpaces(changed);
      const store = o.store(ctx);
      for (const part of batches(keys)) await store.touch(part);
      await queueApply(ctx, keys);
    },
  });

  /** Until there is a schedule, every tick reads the users and profiles. */
  async function tick(ctx: GroupContext<"content">): Promise<void> {
    const store = o.store(ctx);
    const client = new GongClient(ctx.source);
    try {
      let step: Step = { cursor: undefined };
      while ("cursor" in step) {
        step = await peoplePass({ ctx, store, client, now: now(), cursor: step.cursor });
      }
    } finally {
      // Even when Gong does not answer: readers from before may still wait.
      await queueApply(ctx, await store.toApply(Number.MAX_SAFE_INTEGER));
    }
  }

  async function apply(ctx: GroupContext<"access">, keys: string[]): Promise<void> {
    const store = o.store(ctx);
    await runAll(keys, (key) => applyReaders(ctx, store, key));
  }

  return {
    async handleContent(ctx, body) {
      if (body.t === "tick") return tick(ctx);
      if (await identities.handleContent(ctx, body)) return;
      throw new Error(`gong connector: no content handler for ${body.t}`);
    },
    async handleAccess(ctx, body) {
      if (body.t === "apply") return apply(ctx, body.keys);
      if (await identities.handleAccess(ctx, body)) return;
      throw new Error(`gong connector: no access handler for ${body.t}`);
    },
  };
}
