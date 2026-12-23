import { describe, expect, it, vi } from "vitest";

import {
  RateLimited,
  RetryAfter,
  type Connector,
  type Envelope,
  type GroupContext,
} from "../src/context.ts";
import type { PearApi } from "../src/pear.ts";
import { runBatch, type QueueMessage } from "../src/queue.ts";
import { asyncGroupState, GroupState } from "../src/state.ts";

const GROUP = "did:plc:group" as const;

interface FakeMessage extends QueueMessage<Envelope> {
  acked: number;
  retries: { delaySeconds?: number }[];
}

function message(body: Envelope, attempts = 1): FakeMessage {
  const m: FakeMessage = {
    body,
    attempts,
    acked: 0,
    retries: [],
    ack() {
      m.acked++;
    },
    retry(options = {}) {
      m.retries.push(options);
    },
  };
  return m;
}

function fakePear() {
  const calls: string[] = [];
  const record =
    (name: string) =>
    async (..._args: unknown[]): Promise<any> => {
      calls.push(name);
      return name === "createClosedSpace" ? "at:space/x/y/z" : [];
    };
  const pear: PearApi = {
    createClosedSpace: record("createClosedSpace"),
    createRelationSpace: record("createRelationSpace"),
    setReadRelations: record("setReadRelations"),
    deleteSpace: record("deleteSpace"),
    putRecords: record("putRecords"),
    deleteRecords: record("deleteRecords"),
    listMembers: record("listMembers"),
    setMembers: record("setMembers"),
    listRecords: record("listRecords"),
  };
  return { calls, pear };
}

function contextFor(pear: PearApi) {
  const state = asyncGroupState(
    new GroupState({ exec: () => [] }), // the handlers here don't touch state
  );
  return (e: Envelope): GroupContext =>
    ({
      group: e.group,
      lane: e.lane,
      pear,
      state,
      source: async () => new Response(null, { status: 500 }),
      enqueue: async () => {},
      enqueueAll: async () => {},
    }) as GroupContext;
}

/** Fakes a source that answers like an HTTP API. */
async function readSource(res: Response): Promise<{ text: string }> {
  if (res.status === 429) throw RateLimited.fromResponse(res);
  if (!res.ok) throw new Error(`source ${res.status}`);
  return res.json() as Promise<{ text: string }>;
}

describe("runBatch", () => {
  it("rate limited message retries with the source's delay", async () => {
    const { calls, pear } = fakePear();
    const connector: Connector<{ id: string }> = {
      async handleContent(ctx, body) {
        const item = await readSource(
          new Response("slow down", { status: 429, headers: { "Retry-After": "7" } }),
        );
        await ctx.pear.putRecords("at:space/x/y/z", [
          { collection: "a.b.c", rkey: body.id, value: item },
        ]);
      },
      handleAccess: async () => {},
    };
    const m = message({ group: GROUP, lane: "content", body: { id: "m1" } });
    await runBatch({ messages: [m] }, contextFor(pear), connector as Connector);
    expect(m.acked).toBe(0);
    expect(m.retries).toHaveLength(1);
    expect(m.retries[0]!.delaySeconds).toBeGreaterThanOrEqual(7);
    expect(calls).toEqual([]);
  });

  it("a handler that asks to run later is retried after its delay, and not logged as failed", async () => {
    const errSpy = vi.spyOn(console, "error").mockImplementation(() => {});
    const connector: Connector = {
      async handleContent() {
        throw new RetryAfter(30, "busy");
      },
      handleAccess: async () => {},
    };
    const m = message({ group: GROUP, lane: "content", body: {} }, 4);
    await runBatch({ messages: [m] }, contextFor(fakePear().pear), connector);
    expect(m.acked).toBe(0);
    expect(m.retries).toEqual([{ delaySeconds: 30 }]);
    expect(errSpy).not.toHaveBeenCalled();
    errSpy.mockRestore();
  });

  it("one failing message does not fail its batch-mates", async () => {
    const { calls, pear } = fakePear();
    const errSpy = vi.spyOn(console, "error").mockImplementation(() => {});
    const connector: Connector<{ id: string }> = {
      async handleContent(ctx, body) {
        if (body.id === "bad") throw new Error("boom");
        await ctx.pear.putRecords("s", [{ collection: "a.b.c", rkey: body.id, value: {} }]);
      },
      async handleAccess(ctx) {
        await ctx.pear.setMembers("s", []);
      },
    };
    const good = message({ group: GROUP, lane: "content", body: { id: "good" } });
    const bad = message({ group: GROUP, lane: "content", body: { id: "bad" } }, 3);
    const access = message({ group: GROUP, lane: "access", body: { id: "c1" } });
    await runBatch({ messages: [good, bad, access] }, contextFor(pear), connector as Connector);
    expect(good.acked).toBe(1);
    expect(good.retries).toEqual([]);
    expect(access.acked).toBe(1);
    expect(bad.acked).toBe(0);
    // Other errors back off 2^attempts seconds.
    expect(bad.retries).toEqual([{ delaySeconds: 8 }]);
    expect(calls.sort()).toEqual(["putRecords", "setMembers"]);
    errSpy.mockRestore();
  });

  it("caps backoff at 300 s and dispatches by lane", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    const seen: string[] = [];
    const connector: Connector = {
      async handleContent() {
        seen.push("content");
        throw new Error("x");
      },
      async handleAccess() {
        seen.push("access");
      },
    };
    const m = message({ group: GROUP, lane: "content", body: {} }, 20);
    const a = message({ group: GROUP, lane: "access", body: {} });
    await runBatch({ messages: [m, a] }, contextFor(fakePear().pear), connector);
    expect(seen.sort()).toEqual(["access", "content"]);
    expect(m.retries).toEqual([{ delaySeconds: 300 }]);
    vi.restoreAllMocks();
  });

  it("a failure building the context retries the message", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    const m = message({ group: GROUP, lane: "content", body: {} });
    await runBatch(
      { messages: [m] },
      () => {
        throw new Error("no session");
      },
      { handleContent: async () => {}, handleAccess: async () => {} },
    );
    expect(m.retries).toEqual([{ delaySeconds: 2 }]);
    vi.restoreAllMocks();
  });
});

describe("RateLimited.fromResponse", () => {
  it("reads seconds and HTTP dates", () => {
    const now = Date.parse("2026-12-16T00:00:00Z");
    const secs = new Response(null, { status: 429, headers: { "Retry-After": "7" } });
    expect(RateLimited.fromResponse(secs).retryAfterSeconds).toBe(7);
    const date = new Response(null, {
      status: 429,
      headers: { "Retry-After": "Wed, 16 Dec 2026 00:00:30 GMT" },
    });
    expect(RateLimited.fromResponse(date, 60, now).retryAfterSeconds).toBe(30);
    const none = new Response(null, { status: 429 });
    expect(RateLimited.fromResponse(none, 11).retryAfterSeconds).toBe(11);
  });
});

describe("pearForLane", () => {
  it("leaves out what the lane may not call", async () => {
    const { pearForLane } = await import("../src/context.ts");
    const { calls, pear } = fakePear();
    const content = pearForLane(pear, "content");
    const access = pearForLane(pear, "access");
    expect("setMembers" in content).toBe(false);
    expect("setReadRelations" in content).toBe(false);
    expect("putRecords" in access).toBe(false);
    expect("deleteRecords" in access).toBe(false);
    await content.putRecords("s", []);
    await access.setMembers("s", []);
    await access.createClosedSpace("a.b.c", "k");
    expect(calls).toEqual(["putRecords", "setMembers", "createClosedSpace"]);
  });
});
