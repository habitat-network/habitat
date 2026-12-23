// Harness: runs a connector's handlers in Node against a FakePear and a
// GroupState on in-memory SQLite, with the two queues modelled as lists.
//
// drain() runs messages one at a time, including the ones handlers enqueue,
// until both lanes are empty. With `shuffle`, each step picks a lane and a
// message within it from a seeded PRNG, so a test sees at-least-once,
// out-of-order delivery reproducibly. A RetryAfter error (RateLimited is
// one) puts the message back (no real delay, so a handler that waits on
// something outside the drain is run again at once: bound such a drain with
// maxMessages); any other error puts it back until maxAttempts, then
// dead-letters it, as the queue's retry and dead-letter queue would.

import {
  asyncGroupState,
  GroupState,
  guardedAccessPear,
  RetryAfter,
  sendBatches,
  type AccessPear,
  type AsyncGroupState,
  type Connector,
  type ContentPear,
  type Did,
  type GroupContext,
  type Lane,
  type SourceFetch,
  type Sql,
} from "@habitat-network/connector-sdk";

import { FakePear } from "./fake-pear.ts";
import { memorySql } from "./sql.ts";

export interface HarnessOptions {
  group?: Did;
  /** Interleave the lanes and reorder within each, from `seed`. */
  shuffle?: boolean;
  seed?: number;
  /** Attempts before a failing message is dead-lettered. Default 5. */
  maxAttempts?: number;
  sql?: Sql;
  /** GroupState's clock. Default Date.now. */
  now?: () => number;
  /**
   * The group's source, as handlers reach it through pear's credential
   * proxy. Default: every request fails.
   */
  source?: SourceFetch;
  /**
   * The DIDs a reader may be. Default: the DIDs in GroupState's identities;
   * none mapped means no reader is allowed.
   */
  allowedReaders?: (state: GroupState) => Iterable<Did>;
}

export interface QueuedMessage {
  lane: Lane;
  body: unknown;
  /** Failed attempts so far (RetryAfter aside). */
  attempts: number;
}

export interface Failure {
  lane: Lane;
  body: unknown;
  error: unknown;
}

export interface DrainResult {
  /** Handler runs, successful or not. */
  processed: number;
  /** Messages still queued (maxMessages was reached). */
  remaining: number;
}

/** mulberry32: small, fast, seedable. */
function prng(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

export class Harness<B = unknown> {
  readonly group: Did;
  readonly pear: FakePear;
  readonly state: GroupState;
  readonly asyncState: AsyncGroupState;
  readonly queues: Record<Lane, QueuedMessage[]> = { access: [], content: [] };
  /** The requests to Queues the handlers' enqueue and enqueueAll would have made. */
  sends = 0;
  /** Every body enqueued, by a test or a handler, in order. */
  readonly sent: { lane: Lane; body: unknown }[] = [];
  /** Every failed run, RetryAfter included. */
  readonly failures: Failure[] = [];
  /** Messages that failed maxAttempts times. */
  readonly deadLetters: QueuedMessage[] = [];

  private readonly connector: Connector<B>;
  private readonly random?: () => number;
  private readonly maxAttempts: number;
  private readonly accessPear: AccessPear;
  private readonly contentPear: ContentPear;
  private nextLane: Lane = "access";
  private readonly source: SourceFetch;

  constructor(connector: Connector<B>, opts: HarnessOptions = {}) {
    this.connector = connector;
    this.group = opts.group ?? "did:plc:testgroup";
    this.maxAttempts = opts.maxAttempts ?? 5;
    this.source =
      opts.source ??
      (async (path) => {
        throw new Error(`harness: no source configured (request for ${path})`);
      });
    if (opts.shuffle) this.random = prng(opts.seed ?? 1);
    this.state = new GroupState(opts.sql ?? memorySql(), opts.now);
    this.asyncState = asyncGroupState(this.state);
    const allowed =
      opts.allowedReaders ??
      ((s: GroupState) => Object.values(s.identities()));
    this.pear = new FakePear(this.group, {
      allowedReaders: () => new Set(allowed(this.state)),
    });
    // The access lane writes readers through the SDK's guard, as the group
    // Durable Object does. Both lanes keep the methods they must not call,
    // so a breach is recorded as a violation instead of a TypeError.
    const access = this.pear.forLane("access");
    this.accessPear = {
      ...access,
      ...guardedAccessPear(access, this.asyncState),
    } as AccessPear;
    this.contentPear = this.pear.forLane("content");
  }

  /** Rule breaches seen by the fake pear. */
  get violations(): string[] {
    return this.pear.violations;
  }

  enqueue(lane: Lane, body: B | unknown): void {
    // A queue message is serialised; a body that does not survive is a bug.
    this.queues[lane].push({ lane, body: structuredClone(body), attempts: 0 });
    this.sent.push({ lane, body: structuredClone(body) });
  }

  /**
   * The bodies enqueued more than once, their crawl aside: work a retry
   * repeated, or a crawl begun again.
   */
  repeats(): unknown[] {
    const seen = new Set<string>();
    return this.sent
      .map(({ lane, body }) => ({ lane, ...(body as object), crawl: undefined }))
      .filter((body) => {
        const key = JSON.stringify(body);
        return seen.has(key) || !seen.add(key);
      });
  }

  pending(): number {
    return this.queues.access.length + this.queues.content.length;
  }

  /** The context a handler of this lane sees. */
  context<L extends Lane>(lane: L): GroupContext<L> {
    return {
      group: this.group,
      lane,
      pear: (lane === "access" ? this.accessPear : this.contentPear) as GroupContext<L>["pear"],
      state: this.asyncState,
      source: this.source,
      enqueue: async (l: Lane, body: unknown) => {
        this.sends++;
        this.enqueue(l, body);
      },
      enqueueAll: async (l: Lane, bodies: unknown[]) => {
        this.sends += sendBatches(bodies).length;
        for (const body of bodies) this.enqueue(l, body);
      },
    };
  }

  /** Runs messages, and what they enqueue, until both lanes are empty or maxMessages ran. */
  async drain(maxMessages = 10_000): Promise<DrainResult> {
    let processed = 0;
    while (processed < maxMessages) {
      const msg = this.take();
      if (!msg) break;
      processed++;
      try {
        if (msg.lane === "access") {
          await this.connector.handleAccess(this.context("access"), msg.body as B);
        } else {
          await this.connector.handleContent(this.context("content"), msg.body as B);
        }
      } catch (error) {
        this.failures.push({ lane: msg.lane, body: msg.body, error });
        if (error instanceof RetryAfter) {
          this.queues[msg.lane].push(msg);
        } else if (++msg.attempts >= this.maxAttempts) {
          this.deadLetters.push(msg);
        } else {
          this.queues[msg.lane].push(msg);
        }
      }
    }
    return { processed, remaining: this.pending() };
  }

  private take(): QueuedMessage | undefined {
    const lanes = (["access", "content"] as const).filter((l) => this.queues[l].length > 0);
    if (lanes.length === 0) return undefined;
    let lane: Lane;
    let index = 0;
    if (this.random) {
      lane = lanes[Math.floor(this.random() * lanes.length)]!;
      index = Math.floor(this.random() * this.queues[lane].length);
    } else {
      // Round robin between lanes, first in first out within each.
      lane = lanes.includes(this.nextLane) ? this.nextLane : lanes[0]!;
      this.nextLane = lane === "access" ? "content" : "access";
    }
    return this.queues[lane].splice(index, 1)[0];
  }
}
