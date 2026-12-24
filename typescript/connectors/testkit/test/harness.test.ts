import { describe, expect, it } from "vitest";

import {
  RateLimited,
  RetryAfter,
  type AccessPear,
  type Connector,
  type ContentPear,
  type Did,
  type PearApi,
} from "@habitat-network/connector-sdk";

import { FakePear, Harness, memorySql } from "../src/index.ts";

const GROUP: Did = "did:plc:testgroup";
const ALICE: Did = "did:plc:alice";
const MALLORY: Did = "did:plc:mallory";
const TYPE = "network.habitat.connector.toy.box";
const COLL = "network.habitat.connector.toy.item";

type Toy =
  | { t: "ok" }
  | { t: "createWithReaders" }
  | { t: "contentSetsReaders" }
  | { t: "accessWritesRecord" }
  | { t: "accessDeletesRecord" }
  | { t: "unmappedReader" };

/** A connector that does one thing right and breaks each rule once on request. */
const toy: Connector<Toy> = {
  async handleContent(ctx, body) {
    const space = await ctx.pear.createClosedSpace(TYPE, "b1");
    switch (body.t) {
      case "ok":
        await ctx.pear.putRecords(space, [{ collection: COLL, rkey: "r1", value: { $type: COLL } }]);
        return;
      case "createWithReaders":
        await (ctx.pear.createClosedSpace as (...a: unknown[]) => Promise<string>)(TYPE, "b2", [ALICE]);
        return;
      case "contentSetsReaders":
        await (ctx.pear as unknown as PearApi).setMembers(space, [ALICE]);
        return;
    }
  },
  async handleAccess(ctx, body) {
    const space = await ctx.pear.createClosedSpace(TYPE, "b1");
    const gen = await ctx.state.nextGeneration("b1");
    switch (body.t) {
      case "ok":
        await ctx.pear.setMembers(space, [ALICE], { key: "b1", gen });
        return;
      case "accessWritesRecord":
        await (ctx.pear as unknown as PearApi).putRecords(space, [
          { collection: COLL, rkey: "r2", value: { $type: COLL } },
        ]);
        return;
      case "accessDeletesRecord":
        await (ctx.pear as unknown as PearApi).deleteRecords(space, [{ collection: COLL, rkey: "r1" }]);
        return;
      case "unmappedReader":
        await ctx.pear.setMembers(space, [ALICE, MALLORY], { key: "b1", gen });
        return;
    }
  },
};

function toyHarness() {
  const h = new Harness(toy, { group: GROUP });
  h.state.setIdentities({ U1: ALICE });
  return h;
}

describe("rule checks", () => {
  it("a well-behaved run records no violation", async () => {
    const h = toyHarness();
    h.enqueue("content", { t: "ok" });
    h.enqueue("access", { t: "ok" });
    await h.drain();
    expect(h.violations).toEqual([]);
    const space = h.pear.spaceUri(TYPE, "b1");
    expect(h.pear.readers(space)).toEqual([ALICE]);
    expect([...h.pear.records(space, COLL).keys()]).toEqual(["r1"]);
  });

  it.each([
    ["content", "createWithReaders", /created with readers/],
    ["content", "contentSetsReaders", /\[content\] setMembers/],
    ["access", "accessWritesRecord", /\[access\] putRecords/],
    ["access", "accessDeletesRecord", /\[access\] deleteRecords/],
    ["access", "unmappedReader", /reader did:plc:mallory .* not a mapped identity/],
  ] as const)("%s %s is a violation", async (lane, t, pattern) => {
    const h = toyHarness();
    h.enqueue(lane, { t });
    await h.drain();
    expect(h.violations).toHaveLength(1);
    expect(h.violations[0]).toMatch(pattern);
  });

  it("with no identities every reader is a violation", async () => {
    const h = new Harness(toy, { group: GROUP });
    h.enqueue("access", { t: "ok" });
    await h.drain();
    expect(h.violations).toEqual([expect.stringMatching(/did:plc:alice .* not a mapped identity/)]);
  });
});

describe("FakePear", () => {
  it("models pear's space, member and record semantics", async () => {
    const pear = new FakePear(GROUP);
    const uri = await pear.createClosedSpace(TYPE, "s1");
    expect(uri).toBe(`at:space/${GROUP}/${TYPE}/s1`);
    expect(await pear.createClosedSpace(TYPE, "s1")).toBe(uri);
    // The authority is listed as a member of a new memberspace.
    expect(await pear.listMembers(uri)).toEqual([GROUP]);
    await pear.setMembers(uri, [ALICE, GROUP]);
    expect((await pear.listMembers(uri)).sort()).toEqual([ALICE, GROUP].sort());
    await pear.setMembers(uri, []);
    expect(await pear.listMembers(uri)).toEqual([GROUP]);
    expect(pear.readers(uri)).toEqual([]);

    await pear.putRecords(uri, [{ collection: COLL, rkey: "a", value: { $type: COLL, n: 1 } }]);
    await pear.putRecords(uri, [{ collection: COLL, rkey: "a", value: { $type: COLL, n: 2 } }]);
    expect(await pear.listRecords(uri, COLL)).toEqual([{ rkey: "a", value: { $type: COLL, n: 2 } }]);
    await pear.deleteRecords(uri, [{ collection: COLL, rkey: "a" }]);
    await pear.deleteRecords(uri, [{ collection: COLL, rkey: "a" }]);
    expect(await pear.listRecords(uri, COLL)).toEqual([]);

    await pear.deleteSpace(uri);
    await pear.deleteSpace(uri);
    await pear.deleteRecords(uri, [{ collection: COLL, rkey: "a" }]);
    await expect(pear.putRecords(uri, [{ collection: COLL, rkey: "a", value: {} }])).rejects.toMatchObject({
      error: "SpaceNotFound",
    });
    await expect(pear.setMembers(uri, [])).rejects.toMatchObject({ error: "SpaceNotFound" });
  });

  it("records the lane of each call", async () => {
    const pear = new FakePear(GROUP);
    await pear.forLane("content").createClosedSpace(TYPE, "s1");
    expect(pear.calls).toEqual([{ lane: "content", method: "createClosedSpace", space: undefined }]);
  });
});

describe("a refused session", () => {
  it("every call fails 403 NotAuthorized, and changes nothing, while refused", async () => {
    const pear = new FakePear(GROUP);
    const space = await pear.createClosedSpace(TYPE, "s1");
    pear.refused = true;
    const refusal = { status: 403, error: "NotAuthorized" };
    await expect(pear.deleteSpace(space)).rejects.toMatchObject(refusal);
    await expect(pear.createClosedSpace(TYPE, "s2")).rejects.toMatchObject(refusal);
    await expect(pear.listRecords(space, "a.b.c")).rejects.toMatchObject(refusal);
    // As pear: a missing space is not told apart.
    await expect(pear.listMembers("at:space/x/y/z")).rejects.toMatchObject(refusal);
    pear.refused = false;
    expect(pear.spaceKeys(TYPE)).toEqual(["s1"]);
    await pear.deleteSpace(space);
  });

  it("refuseOnce refuses the first of each named call on each space", async () => {
    const pear = new FakePear(GROUP);
    const a = await pear.createClosedSpace(TYPE, "a");
    const b = await pear.createClosedSpace(TYPE, "b");
    pear.refuseOnce("deleteSpace");
    await expect(pear.deleteSpace(a)).rejects.toMatchObject({ error: "NotAuthorized" });
    await pear.listRecords(a, "a.b.c");
    await pear.deleteSpace(a);
    await expect(pear.deleteSpace(b)).rejects.toMatchObject({ error: "NotAuthorized" });
    expect(pear.spaceKeys(TYPE)).toEqual(["b"]);
  });
});

describe("drain", () => {
  type Chain = { n: number; lane: "access" | "content" };
  function chainConnector(log: string[]): Connector<Chain> {
    const handle = async (
      ctx: { lane: string; enqueue(l: "access" | "content", b: unknown): Promise<void> },
      body: Chain,
    ) => {
      log.push(`${ctx.lane}:${body.n}`);
      if (body.n < 3) await ctx.enqueue(body.lane, { n: body.n + 1, lane: body.lane });
    };
    return { handleAccess: handle, handleContent: handle };
  }

  it("runs messages handlers enqueue until both lanes are empty", async () => {
    const log: string[] = [];
    const h = new Harness(chainConnector(log));
    h.enqueue("access", { n: 1, lane: "access" });
    h.enqueue("content", { n: 1, lane: "content" });
    expect(await h.drain()).toEqual({ processed: 6, remaining: 0 });
    expect(log.sort()).toEqual(["access:1", "access:2", "access:3", "content:1", "content:2", "content:3"]);
  });

  it("stops at maxMessages", async () => {
    const h = new Harness(chainConnector([]));
    h.enqueue("access", { n: 1, lane: "access" });
    expect(await h.drain(2)).toEqual({ processed: 2, remaining: 1 });
  });

  it("shuffle is reproducible per seed and reorders within a lane", async () => {
    const order = async (seed: number) => {
      const seen: number[] = [];
      const c: Connector<number> = {
        handleAccess: async (_ctx, n) => void seen.push(n),
        handleContent: async (_ctx, n) => void seen.push(100 + n),
      };
      const h = new Harness(c, { shuffle: true, seed });
      for (let i = 0; i < 10; i++) {
        h.enqueue("access", i);
        h.enqueue("content", i);
      }
      await h.drain();
      return seen;
    };
    const a = await order(1);
    expect(await order(1)).toEqual(a);
    expect(await order(2)).not.toEqual(a);
    const accessOnly = a.filter((n) => n < 100);
    expect(accessOnly).not.toEqual([...accessOnly].sort((x, y) => x - y));
    expect(a).toHaveLength(20);
  });

  it("RateLimited puts the message back; other errors retry then dead-letter", async () => {
    let limited = 2;
    const c: Connector<string> = {
      async handleAccess(_ctx, body) {
        if (body === "limited" && limited-- > 0) throw new RateLimited(7);
        if (body === "broken") throw new Error("boom");
      },
      async handleContent() {},
    };
    const h = new Harness(c, { maxAttempts: 3 });
    h.enqueue("access", "limited");
    h.enqueue("access", "broken");
    const out = await h.drain();
    expect(out.remaining).toBe(0);
    expect(h.failures.filter((f) => f.error instanceof RateLimited)).toHaveLength(2);
    expect(h.deadLetters).toEqual([{ lane: "access", body: "broken", attempts: 3 }]);
  });

  it("enqueueAll queues every body, and counts the sends Queues would need", async () => {
    const h = new Harness<number>({ handleAccess: async () => {}, handleContent: async () => {} });
    const ctx = h.context("content");
    await ctx.enqueueAll("access", Array.from({ length: 101 }, (_, i) => i));
    await ctx.enqueue("content", 7);
    expect(h.queues.access.map((m) => m.body)).toEqual(Array.from({ length: 101 }, (_, i) => i));
    expect(h.sends).toBe(3);
  });

  it("RetryAfter puts the message back without counting an attempt", async () => {
    let busy = 7;
    const c: Connector<string> = {
      async handleAccess() {},
      async handleContent() {
        if (busy-- > 0) throw new RetryAfter(30, "busy");
      },
    };
    const h = new Harness(c, { maxAttempts: 3 });
    h.enqueue("content", "later");
    const out = await h.drain();
    expect(out).toEqual({ processed: 8, remaining: 0 });
    expect(h.deadLetters).toEqual([]);
  });

  it("runs GroupState on the clock it is given", () => {
    let t = 1_000;
    const h = new Harness(toy, { now: () => t });
    expect(h.state.acquireLease("k", "a", 10)).toBe(true);
    expect(h.state.acquireLease("k", "b", 10)).toBe(false);
    t += 10;
    expect(h.state.acquireLease("k", "b", 10)).toBe(true);
  });

  it("a handler's state takes several calls at once", async () => {
    const h = new Harness(toy);
    const state = h.context("content").state;
    await state.rememberAll("s", ["a", "b"]);
    expect(await state.batch([["keys", "s"], ["isKnown", "s", "c"]])).toEqual([["a", "b"], false]);
  });

  it("access results go through the generation guard", async () => {
    const h = new Harness(toy, { group: GROUP, sql: memorySql() });
    h.state.setIdentities({ a: ALICE, m: MALLORY });
    const access = h.context("access").pear as AccessPear;
    const space = await access.createClosedSpace(TYPE, "b9");
    const g1 = h.state.nextGeneration("b9");
    const g2 = h.state.nextGeneration("b9");
    expect(await access.setMembers(space, [ALICE], { key: "b9", gen: g2 })).toBe(true);
    expect(await access.setMembers(space, [MALLORY], { key: "b9", gen: g1 })).toBe(false);
    expect(h.pear.readers(space)).toEqual([ALICE]);
    // Content context types out setMembers.
    const content: ContentPear = h.context("content").pear;
    expect(typeof content.putRecords).toBe("function");
  });
});
