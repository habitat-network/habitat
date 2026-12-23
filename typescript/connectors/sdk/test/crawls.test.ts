// removeGone: deleting what a crawl found gone, on a real GroupState.

import { DatabaseSync } from "node:sqlite";

import { describe, expect, it } from "vitest";

import { RetryAfter, type GroupContext } from "../src/context.ts";
import { closeCrawl, GONE_CHUNK, removeGone } from "../src/crawls.ts";
import { PearError } from "../src/pear.ts";
import { asyncGroupState, GroupState, type Sql } from "../src/state.ts";

function memorySql(): Sql {
  const db = new DatabaseSync(":memory:");
  return {
    exec<T>(query: string, ...params: unknown[]): T[] {
      const stmt = db.prepare(query);
      if (stmt.columns().length === 0) {
        stmt.run(...(params as never[]));
        return [];
      }
      return stmt.all(...(params as never[])) as T[];
    },
  };
}

const range = (n: number) => Array.from({ length: n }, (_, i) => `m${String(i).padStart(4, "0")}`);

/** A crawl of n known items that saw none of them. */
function setup(n: number) {
  const state = new GroupState(memorySql());
  state.rememberAll("c1", range(n));
  const crawl = state.beginCrawl("c1");
  const ctx = { group: "did:plc:g", state: asyncGroupState(state) } as unknown as GroupContext;
  return { state, crawl, ctx };
}

describe("removeGone", () => {
  it("keeps its progress: a retry deletes only what the failed attempt did not", async () => {
    const { state, crawl, ctx } = setup(1_000);
    const calls: string[][] = [];
    const run = (fail: boolean) =>
      removeGone(ctx, crawl, {
        size: GONE_CHUNK,
        remove: async (keys) => {
          calls.push(keys);
          if (fail && calls.length === 3) throw new Error("down");
        },
      });
    await expect(run(true)).rejects.toThrow("down");
    expect(calls.map((c) => c.length)).toEqual([200, 200, 200, 200, 200]);
    // Every other chunk is done, and the third still owed.
    expect(state.finishCrawl(crawl)).toEqual(range(1_000).slice(400, 600));
    await run(false);
    expect(calls).toHaveLength(6);
    expect(calls[5]).toEqual(calls[2]);
    expect(state.keys("c1")).toEqual([]);
    expect(() => state.markSeen(crawl, ["x"])).toThrow(/unknown crawl/);
  });

  it("one item that always fails does not hold up the others", async () => {
    const { state, crawl, ctx } = setup(4);
    const log: string[] = [];
    const run = () =>
      removeGone(ctx, crawl, {
        size: 1,
        remove: async ([key]) => {
          if (key === "m0001") throw new Error("first");
          if (key === "m0002" && !log.includes("m0003")) throw new Error("second");
          log.push(key!);
        },
      });
    await expect(run()).rejects.toThrow("first");
    expect(log).toEqual(["m0000", "m0003"]);
    await expect(run()).rejects.toThrow("first");
    expect(log).toEqual(["m0000", "m0003", "m0002"]);
    expect(state.finishCrawl(crawl)).toEqual(["m0001"]);
  });

  it.each([new RetryAfter(30, "limited"), new PearError(429, "RateLimitExceeded")])(
    "stops at once when rate limited (%s)",
    async (limited) => {
      const { state, crawl, ctx } = setup(4);
      const log: string[] = [];
      const run = removeGone(ctx, crawl, {
        size: 1,
        remove: async ([key]) => {
          log.push(key!);
          if (key === "m0001") throw limited;
        },
      });
      await expect(run).rejects.toBe(limited);
      expect(log).toEqual(["m0000", "m0001"]);
      expect(state.finishCrawl(crawl)).toEqual(["m0001", "m0002", "m0003"]);
    },
  );

  it("leaves alone an item that came back while others were deleted", async () => {
    const { state, crawl, ctx } = setup(3);
    const removed: string[] = [];
    state.setSetting("of:m0001", 1);
    state.setSetting("of:m0002", 1);
    await removeGone(ctx, crawl, {
      size: 1,
      remove: async ([key]) => {
        removed.push(key!);
        if (key === "m0000") state.remember("c1", "m0001");
        // Back just as it is deleted: known again, so what goes with it stays.
        if (key === "m0002") state.remember("c1", "m0002");
      },
      forget: (key) => [["setSetting", `of:${key}`, undefined]],
    });
    expect(removed).toEqual(["m0000", "m0002"]);
    expect(state.keys("c1")).toEqual(["m0001", "m0002"]);
    expect(state.getSetting("of:m0001")).toBe(1);
    expect(state.getSetting("of:m0002")).toBe(1);
  });

  it("stops after three refusals in a row, and leaves the rest owed", async () => {
    const { state, crawl, ctx } = setup(10);
    const refused = new PearError(403, "NotAuthorized");
    const tried: string[] = [];
    const run = removeGone(ctx, crawl, {
      size: 1,
      remove: async ([key]) => {
        tried.push(key!);
        // The third is deleted: only then does the whole session go.
        if (key !== "m0002") throw refused;
      },
    });
    await expect(run).rejects.toBe(refused);
    expect(tried).toEqual(range(6));
    expect(state.finishCrawl(crawl)).toEqual(range(10).filter((k) => k !== "m0002"));
  });

  it("counts records whose space is gone as deleted", async () => {
    const { state, crawl, ctx } = setup(2);
    await removeGone(ctx, crawl, {
      size: GONE_CHUNK,
      remove: async () => {
        throw new PearError(400, "SpaceNotFound");
      },
    });
    expect(state.keys("c1")).toEqual([]);
  });

  it("drops what goes with the whole crawl when it ends, unless a newer one took over", async () => {
    const { state, crawl, ctx } = setup(1);
    state.remember("threads", "t1");
    const removal = {
      size: 1,
      remove: async () => {},
      done: [["forget", "threads", "t1"] as ["forget", string, string]],
    };
    const newer = state.beginCrawl("c1");
    await removeGone(ctx, crawl, removal);
    expect(state.isKnown("threads", "t1")).toBe(true);
    await removeGone(ctx, newer, removal);
    expect(state.isKnown("threads", "t1")).toBe(false);
  });
});

describe("closeCrawl", () => {
  function closing(n: number) {
    const { state, crawl, ctx } = setup(n);
    const log: unknown[] = [];
    ctx.enqueue = async (_lane, body) => void log.push(body);
    return { state, crawl, ctx, log };
  }
  const work = { t: "crawl.gone" };

  it("enqueues the next stage, then the removals, and deletes nothing itself", async () => {
    const { state, crawl, ctx, log } = closing(2);
    state.setSetting("of:m0001", 1);
    await closeCrawl(ctx, crawl, work, {
      atOnce: (key) => [["setSetting", `of:${key}`, undefined]],
      next: async () => void log.push(["next", state.getSetting("of:m0001")]),
    });
    expect(log).toEqual([["next", undefined], work]);
    expect(state.finishCrawl(crawl)).toEqual(range(2));
  });

  it("ends a crawl that found nothing gone, without a message", async () => {
    const { state, crawl, ctx, log } = closing(0);
    await closeCrawl(ctx, crawl, work);
    expect(log).toEqual([]);
    expect(() => state.markSeen(crawl, [])).toThrow(/unknown crawl/);
  });

  it("leaves the crawl as it was if the next stage was not sent", async () => {
    const { state, crawl, ctx, log } = closing(1);
    const next = async () => {
      throw new Error("down");
    };
    await expect(closeCrawl(ctx, crawl, work, { next })).rejects.toThrow("down");
    expect(log).toEqual([]);
    state.markSeen(crawl, []);
  });
});
