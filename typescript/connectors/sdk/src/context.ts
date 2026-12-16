// What a connector's handlers see: the group, its lane, pear limited to what
// the lane may do, the group's state, and a way to enqueue follow-up work.

import type { Did, PearApi } from "./pear.ts";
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
export type ContentPear = Omit<PearApi, "setMembers">;
/** Access work never writes records. */
export type AccessPear = Omit<PearApi, "putRecords" | "deleteRecords">;

export interface GroupContext<L extends Lane = Lane> {
  group: Did;
  lane: L;
  pear: L extends "access" ? AccessPear : ContentPear;
  /** GroupState methods, async (Durable Object RPC). */
  state: AsyncGroupState;
  enqueue(lane: Lane, body: unknown): Promise<void>;
}

export interface Connector<B = unknown> {
  handleContent(ctx: GroupContext<"content">, body: B): Promise<void>;
  handleAccess(ctx: GroupContext<"access">, body: B): Promise<void>;
}

/** Thrown by a handler when the source rate-limits it. */
export class RateLimited extends Error {
  readonly retryAfterSeconds: number;
  constructor(retryAfterSeconds: number, message?: string) {
    super(message ?? `rate limited; retry after ${retryAfterSeconds}s`);
    this.name = "RateLimited";
    this.retryAfterSeconds = retryAfterSeconds;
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
  const { setMembers, putRecords, deleteRecords, ...common } = pear;
  const bind = <F extends (...args: never[]) => unknown>(f: F) => f.bind(pear) as F;
  const shared = Object.fromEntries(
    Object.entries(common).map(([k, f]) => [k, bind(f as (...a: never[]) => unknown)]),
  ) as Omit<PearApi, "setMembers" | "putRecords" | "deleteRecords">;
  const narrowed =
    lane === "access"
      ? { ...shared, setMembers: bind(setMembers) }
      : { ...shared, putRecords: bind(putRecords), deleteRecords: bind(deleteRecords) };
  return narrowed as L extends "access" ? AccessPear : ContentPear;
}
