// What a connector's handlers see: the group, its lane, pear limited to what
// the lane may do, the group's state, and a way to enqueue follow-up work.

import type { Did, PearApi, ReadRelations, SpaceUri } from "./pear.ts";
import type { SourceFetch } from "./credentials.ts";
import type { AsyncGroupState } from "./state.ts";

/** The two queues: access work sets readers, content work writes records. */
export type Lane = "access" | "content";

/** A queue message: which group, which lane, and what to look at. */
export interface Envelope<B = unknown> {
  group: Did;
  lane: Lane;
  body: B;
}

/** Content work never sets readers. */
export type ContentPear = Omit<PearApi, "setMembers" | "setReadRelations">;
/**
 * Names an access result: `key` is what it is about (say, one channel) and
 * `gen` the generation taken from GroupState.nextGeneration before reading the
 * source. Only the newest generation's result for a key is applied.
 */
export interface Guard {
  key: string;
  gen: number;
}

/**
 * Access work never writes records. Its setMembers and setReadRelations take
 * a guard and return false, changing nothing, when a newer result for the
 * same key was applied.
 */
export type AccessPear = Omit<
  PearApi,
  "putRecords" | "deleteRecords" | "setMembers" | "setReadRelations"
> & {
  setMembers(space: SpaceUri, readers: Did[], guard?: Guard): Promise<boolean>;
  setReadRelations(space: SpaceUri, readers: ReadRelations, guard?: Guard): Promise<boolean>;
};

export interface GroupContext<L extends Lane = Lane> {
  group: Did;
  lane: L;
  pear: L extends "access" ? AccessPear : ContentPear;
  /** GroupState methods, async (Durable Object RPC). */
  state: AsyncGroupState;
  /**
   * Requests to the group's source, through pear's credential proxy: the
   * connector names a path and pear adds the connection's credential.
   */
  source: SourceFetch;
  enqueue(lane: Lane, body: unknown): Promise<void>;
  /**
   * enqueue for many bodies, in as few requests as Queues allows: an
   * invocation may make only so many. If it throws, some may have been sent.
   */
  enqueueAll(lane: Lane, bodies: unknown[]): Promise<void>;
}

export interface Connector<B = unknown> {
  handleContent(ctx: GroupContext<"content">, body: B): Promise<void>;
  handleAccess(ctx: GroupContext<"access">, body: B): Promise<void>;
}

/**
 * Thrown by a handler whose message should run again after a delay, and has
 * not failed: the queue retries it then, without logging an error.
 */
export class RetryAfter extends Error {
  readonly retryAfterSeconds: number;
  constructor(retryAfterSeconds: number, message?: string) {
    super(message ?? `retry after ${retryAfterSeconds}s`);
    this.name = "RetryAfter";
    this.retryAfterSeconds = retryAfterSeconds;
  }
}

/** Thrown by a handler when the source rate-limits it. */
export class RateLimited extends RetryAfter {
  constructor(retryAfterSeconds: number, message?: string) {
    super(retryAfterSeconds, message ?? `rate limited; retry after ${retryAfterSeconds}s`);
    this.name = "RateLimited";
  }

  /**
   * From a 429 response's Retry-After header (seconds or an HTTP date);
   * `fallbackSeconds` when the header is missing or unreadable.
   */
  static fromResponse(res: Response, fallbackSeconds = 60, now = Date.now()): RateLimited {
    const header = res.headers.get("retry-after");
    let seconds = fallbackSeconds;
    if (header !== null) {
      const n = Number(header);
      if (header.trim() !== "" && Number.isFinite(n) && n >= 0) {
        seconds = n;
      } else {
        const at = Date.parse(header);
        if (!Number.isNaN(at)) seconds = Math.max(0, (at - now) / 1000);
      }
    }
    return new RateLimited(seconds);
  }
}

/** Narrows a full PearApi to what a lane may call, at runtime too. */
export function pearForLane<L extends Lane>(
  pear: PearApi,
  lane: L,
): L extends "access" ? AccessPear : ContentPear {
  const { setMembers, setReadRelations, putRecords, deleteRecords, ...common } = pear;
  const bind = <F extends (...args: never[]) => unknown>(f: F) => f.bind(pear) as F;
  const shared = Object.fromEntries(
    Object.entries(common).map(([k, f]) => [k, bind(f as (...a: never[]) => unknown)]),
  ) as Omit<PearApi, "setMembers" | "setReadRelations" | "putRecords" | "deleteRecords">;
  const narrowed =
    lane === "access"
      ? {
          ...shared,
          setMembers: async (space: SpaceUri, readers: Did[]) => {
            await setMembers.call(pear, space, readers);
            return true;
          },
          setReadRelations: async (space: SpaceUri, readers: ReadRelations) => {
            await setReadRelations.call(pear, space, readers);
            return true;
          },
        }
      : { ...shared, putRecords: bind(putRecords), deleteRecords: bind(deleteRecords) };
  return narrowed as L extends "access" ? AccessPear : ContentPear;
}

/**
 * An AccessPear whose setMembers honours guards: the generation is claimed and
 * the readers written under one lock per key, so two results for the same key
 * can never interleave and an older one never lands after a newer one. The
 * lock is in memory, so every guarded write for a group must run in one
 * isolate: the group's Durable Object, or the test harness.
 */
export function guardedAccessPear(pear: PearApi, state: AsyncGroupState): AccessPear {
  const base = pearForLane(pear, "access");
  const tails = new Map<string, Promise<unknown>>();
  async function guarded(guard: Guard, write: () => Promise<void>): Promise<boolean> {
    const prev = tails.get(guard.key) ?? Promise.resolve();
    const run = prev
      .catch(() => {})
      .then(async () => {
        if (!(await state.claimGeneration(guard.key, guard.gen))) return false;
        await write();
        return true;
      });
    tails.set(guard.key, run);
    try {
      return await run;
    } finally {
      if (tails.get(guard.key) === run) tails.delete(guard.key);
    }
  }
  return {
    ...base,
    async setMembers(space, readers, guard) {
      if (!guard) return base.setMembers(space, readers);
      return guarded(guard, () => pear.setMembers(space, readers));
    },
    async setReadRelations(space, readers, guard) {
      if (!guard) return base.setReadRelations(space, readers);
      return guarded(guard, () => pear.setReadRelations(space, readers));
    },
  };
}
