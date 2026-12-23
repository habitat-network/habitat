import { DatabaseSync } from "node:sqlite";

import { describe, expect, it } from "vitest";

import { asyncGroupState, GroupState, type Sql } from "../src/state.ts";

function memorySql(): Sql {
  const db = new DatabaseSync(":memory:");
  return {
    exec<T>(query: string, ...params: unknown[]): T[] {
      const stmt = db.prepare(query);
      // Statements that return no rows (DDL, writes) are run, not iterated.
      if (stmt.columns().length === 0) {
        stmt.run(...(params as never[]));
        return [];
      }
      return stmt.all(...(params as never[])) as T[];
    },
  };
}

function setup() {
  let t = 1_000;
  const sql = memorySql();
  const state = new GroupState(sql, () => t);
  return { sql, state, tick: (ms = 1) => (t += ms) };
}

describe("settings", () => {
  it("round-trips JSON values", () => {
    const { state } = setup();
    expect(state.getSetting("x")).toBeUndefined();
    state.setSetting("x", { a: [1, 2] });
    expect(state.getSetting("x")).toEqual({ a: [1, 2] });
    state.setSetting("x", 3);
    expect(state.getSetting<number>("x")).toBe(3);
  });

  it("schema creation is idempotent", () => {
    const { sql, state } = setup();
    state.setSetting("x", 1);
    expect(new GroupState(sql).getSetting("x")).toBe(1);
  });
});

describe("known items", () => {
  it("remember, isKnown, forget", () => {
    const { state } = setup();
    state.remember("c1", "m1");
    expect(state.isKnown("c1", "m1")).toBe(true);
    expect(state.isKnown("c2", "m1")).toBe(false);
    state.forget("c1", "m1");
    expect(state.isKnown("c1", "m1")).toBe(false);
  });

  it("keys lists a scope's items, sorted, and no other scope's", () => {
    const { state } = setup();
    expect(state.keys("c1")).toEqual([]);
    state.remember("c1", "m2");
    state.remember("c1", "m1");
    state.remember("c1/t", "x");
    state.remember("c2", "y");
    expect(state.keys("c1")).toEqual(["m1", "m2"]);
    state.forget("c1", "m1");
    expect(state.keys("c1")).toEqual(["m2"]);
  });

  it("forgetScope drops a scope's items and crawls, and no other scope's", () => {
    const { state } = setup();
    state.remember("messages:C1", "m1");
    state.remember("messages:C1", "m2");
    state.remember("messages:C2", "m1");
    const crawl = state.beginCrawl("messages:C1");
    state.markSeen(crawl, ["m3"]);
    state.forgetScope("messages:C1");
    expect(state.isKnown("messages:C1", "m1")).toBe(false);
    expect(state.isKnown("messages:C1", "m3")).toBe(false);
    expect(state.isKnown("messages:C2", "m1")).toBe(true);
    // The crawl is gone too: it can no longer remember or delete anything.
    expect(() => state.markSeen(crawl, ["m4"])).toThrow(/unknown crawl/);
    expect(state.finishCrawl(crawl)).toEqual([]);
    expect(state.isKnown("messages:C1", "m4")).toBe(false);
  });

  it("forgetScope drops sub-scopes (scope/...) too, and not a scope that only shares a prefix", () => {
    const { state } = setup();
    state.remember("replies:C1", "t1");
    state.remember("replies:C1/t1", "r1");
    state.remember("replies:C10/t1", "r1");
    state.remember("replies:C1x", "r1");
    const crawl = state.beginCrawl("replies:C1/t1");
    state.forgetScope("replies:C1");
    expect(state.isKnown("replies:C1", "t1")).toBe(false);
    expect(state.isKnown("replies:C1/t1", "r1")).toBe(false);
    expect(() => state.markSeen(crawl, ["r2"])).toThrow(/unknown crawl/);
    expect(state.isKnown("replies:C10/t1", "r1")).toBe(true);
    expect(state.isKnown("replies:C1x", "r1")).toBe(true);
  });
});

describe("crawls", () => {
  it("finishCrawl returns known items the crawl did not see, and forgetGone forgets them", () => {
    const { state, tick } = setup();
    state.remember("c1", "old");
    state.remember("c1", "kept");
    state.remember("c2", "other");
    tick();
    const crawl = state.beginCrawl("c1");
    state.markSeen(crawl, ["kept", "new"]);
    expect(state.finishCrawl(crawl)).toEqual(["old"]);
    expect(state.forgetGone(crawl, ["old"])).toEqual(["old"]);
    expect(state.isKnown("c1", "old")).toBe(false);
    expect(state.isKnown("c1", "kept")).toBe(true);
    expect(state.isKnown("c1", "new")).toBe(true);
    expect(state.isKnown("c2", "other")).toBe(true);
  });

  it("finishCrawl keeps items remembered after the crawl began", () => {
    const { state } = setup();
    state.remember("c1", "gone");
    // No clock tick anywhere: the guard must not depend on wall time moving.
    const crawl = state.beginCrawl("c1");
    state.markSeen(crawl, ["a"]);
    state.remember("c1", "fromEvent"); // an event, mid-crawl, not seen by it
    state.markSeen(crawl, ["b"]);
    expect(state.finishCrawl(crawl)).toEqual(["gone"]);
    expect(state.isKnown("c1", "fromEvent")).toBe(true);
  });

  it("an item re-remembered by an event during the crawl is kept", () => {
    const { state } = setup();
    state.remember("c1", "x");
    const crawl = state.beginCrawl("c1");
    state.remember("c1", "x");
    expect(state.finishCrawl(crawl)).toEqual([]);
    expect(state.isKnown("c1", "x")).toBe(true);
  });

  it("a superseded crawl's finishCrawl returns []", () => {
    const { state } = setup();
    state.remember("c1", "old");
    const first = state.beginCrawl("c1");
    const second = state.beginCrawl("c1");
    state.markSeen(first, ["seenByFirst"]);
    expect(state.finishCrawl(first)).toEqual([]);
    expect(state.isKnown("c1", "old")).toBe(true);
    // markSeen on the superseded crawl still remembered the item.
    expect(state.isKnown("c1", "seenByFirst")).toBe(true);
    // The newer crawl still decides: neither item was seen by it, and
    // seenByFirst was remembered after it began.
    expect(state.finishCrawl(second)).toEqual(["old"]);
    expect(state.isKnown("c1", "seenByFirst")).toBe(true);
  });

  it("a crawl of another scope is not superseded", () => {
    const { state } = setup();
    state.remember("c1", "a");
    state.remember("c2", "b");
    const c1 = state.beginCrawl("c1");
    const c2 = state.beginCrawl("c2");
    expect(state.finishCrawl(c1)).toEqual(["a"]);
    expect(state.finishCrawl(c2)).toEqual(["b"]);
  });

  it("finishCrawl returns the same items until they are forgotten, over a restart too", () => {
    const { sql, state } = setup();
    state.remember("c1", "a");
    const crawl = state.beginCrawl("c1");
    expect(state.finishCrawl(crawl)).toEqual(["a"]);
    expect(state.isKnown("c1", "a")).toBe(true);
    // The caller's retry lists its last page again.
    state.markSeen(crawl, ["b"]);
    expect(new GroupState(sql).finishCrawl(crawl)).toEqual(["a"]);
    // Part of them, with the crawl going on.
    state.forgetGone(crawl, ["a"]);
    expect(state.finishCrawl(crawl)).toEqual([]);
    expect(state.keys("c1")).toEqual(["b"]);
    state.endCrawl(crawl);
    expect(() => state.markSeen(crawl, ["b"])).toThrow(/unknown crawl/);
    // Ending twice, or a crawl nobody knows, does nothing.
    state.remember("c1", "a");
    expect(state.forgetGone(crawl, ["a"])).toEqual([]);
    state.endCrawl(crawl);
    state.endCrawl("nope");
    expect(state.isKnown("c1", "a")).toBe(true);
  });

  it("a new crawl finds what an unended one's caller did not delete", () => {
    const { state } = setup();
    state.remember("c1", "a");
    expect(state.finishCrawl(state.beginCrawl("c1"))).toEqual(["a"]);
    expect(state.finishCrawl(state.beginCrawl("c1"))).toEqual(["a"]);
  });

  it("an item remembered again after finishCrawl is neither returned again nor forgotten", () => {
    const { state } = setup();
    state.remember("c1", "a");
    state.remember("c1", "b");
    const crawl = state.beginCrawl("c1");
    expect(state.finishCrawl(crawl)).toEqual(["a", "b"]);
    state.remember("c1", "a");
    expect(state.stillGone(crawl, ["a", "b"])).toEqual(["b"]);
    // What goes with an item is dropped only if the item is.
    state.setSetting("of:a", 1);
    state.setSetting("of:b", 1);
    state.remember("in:b", "x");
    state.stageReaders("b", ["U1"]);
    expect(
      state.forgetGone(crawl, ["a", "b"], {
        a: [["setSetting", "of:a", undefined]],
        b: [["setSetting", "of:b", undefined], ["forgetScope", "in:b"], ["dropStaged", "b"]],
      }),
    ).toEqual(["b"]);
    expect(state.keys("c1")).toEqual(["a"]);
    expect(state.getSetting("of:a")).toBe(1);
    expect(state.getSetting("of:b")).toBeUndefined();
    expect(state.keys("in:b")).toEqual([]);
    expect(state.stagedSpaces(["U1"])).toEqual([]);
  });

  it("a crawl superseded since finishCrawl forgets what was deleted, and finds nothing more gone", () => {
    const { state } = setup();
    state.remember("c1", "a");
    state.remember("c1", "b");
    const first = state.beginCrawl("c1");
    expect(state.finishCrawl(first)).toEqual(["a", "b"]);
    const second = state.beginCrawl("c1");
    expect(state.finishCrawl(first)).toEqual([]);
    expect(state.stillGone(first, ["b"])).toEqual([]);
    expect(state.forgetGone(first, ["a"])).toEqual(["a"]);
    state.endCrawl(first);
    expect(state.finishCrawl(second)).toEqual(["b"]);
  });

  it("beginCrawl drops crawls of its scope superseded and older than a day", () => {
    const { sql, state, tick } = setup();
    const crawls = () => sql.exec<{ id: string }>("SELECT id FROM connector_crawls").map((r) => r.id);
    const other = state.beginCrawl("c2");
    state.beginCrawl("c2");
    const old = state.beginCrawl("c1");
    tick(60_000);
    const later = state.beginCrawl("c1");
    // A day after old began: its messages may still be retried until then.
    tick(24 * 60 * 60 * 1000 - 60_000);
    state.beginCrawl("c1");
    expect(crawls()).toContain(old);
    tick(1);
    state.beginCrawl("c1");
    expect(crawls()).not.toContain(old);
    expect(crawls()).toContain(later);
    expect(crawls()).toContain(other);
  });

  it("a superseded crawl still in use is kept, however long ago it began", () => {
    const { state, tick } = setup();
    const slow = state.beginCrawl("c1");
    for (let hours = 0; hours < 60; hours += 20) {
      state.beginCrawl("c1");
      tick(20 * 60 * 60 * 1000);
      // A page, though an empty one.
      state.markSeen(slow, []);
    }
    state.beginCrawl("c1");
    state.markSeen(slow, ["a"]);
    expect(state.isKnown("c1", "a")).toBe(true);
  });

  it("markSeen of 1,000 keys works in one call", () => {
    const { state } = setup();
    const keys = Array.from({ length: 1000 }, (_, i) => `m${i}`);
    for (const k of keys) state.remember("c1", k);
    state.remember("c1", "stale");
    const crawl = state.beginCrawl("c1");
    state.markSeen(crawl, keys);
    expect(state.finishCrawl(crawl)).toEqual(["stale"]);
    expect(keys.every((k) => state.isKnown("c1", k))).toBe(true);
  });

  it("markSeen of an unknown crawl throws", () => {
    const { state } = setup();
    expect(() => state.markSeen("nope", ["a"])).toThrow();
  });
});

describe("generations", () => {
  it("access results apply newest generation only", () => {
    const { state } = setup();
    const older = state.nextGeneration("channel:c1");
    const newer = state.nextGeneration("channel:c1");
    expect(newer).toBeGreaterThan(older);
    // The newer sync finishes first; the older one lands last and is dropped.
    expect(state.claimGeneration("channel:c1", newer)).toBe(true);
    expect(state.claimGeneration("channel:c1", older)).toBe(false);
  });

  it("in order, each generation applies once", () => {
    const { state } = setup();
    const g1 = state.nextGeneration("k");
    const g2 = state.nextGeneration("k");
    expect(state.claimGeneration("k", g1)).toBe(true);
    expect(state.claimGeneration("k", g1)).toBe(false);
    expect(state.claimGeneration("k", g2)).toBe(true);
    expect(state.claimGeneration("k", g2)).toBe(false);
  });

  it("keys are independent; unissued generations throw", () => {
    const { state } = setup();
    expect(state.nextGeneration("a")).toBe(1);
    expect(state.nextGeneration("b")).toBe(1);
    expect(() => state.claimGeneration("a", 5)).toThrow(RangeError);
  });
});

describe("leases", () => {
  it("one holder at a time: a second is refused until the first releases", () => {
    const { state } = setup();
    expect(state.acquireLease("settle", "a", 60_000)).toBe(true);
    expect(state.acquireLease("settle", "b", 60_000)).toBe(false);
    // Another key is another lease.
    expect(state.acquireLease("other", "b", 60_000)).toBe(true);
    state.releaseLease("settle", "a");
    expect(state.acquireLease("settle", "b", 60_000)).toBe(true);
  });

  it("only the holder releases", () => {
    const { state } = setup();
    expect(state.acquireLease("settle", "a", 60_000)).toBe(true);
    state.releaseLease("settle", "b");
    expect(state.acquireLease("settle", "b", 60_000)).toBe(false);
  });

  it("a lease its holder never released is taken once it expires", () => {
    const { state, tick } = setup();
    expect(state.acquireLease("settle", "a", 60_000)).toBe(true);
    tick(59_999);
    expect(state.acquireLease("settle", "b", 60_000)).toBe(false);
    tick(1);
    expect(state.acquireLease("settle", "b", 60_000)).toBe(true);
    // The late holder's release does not free the new holder's lease.
    state.releaseLease("settle", "a");
    expect(state.acquireLease("settle", "c", 60_000)).toBe(false);
  });

  it("the holder acquiring again extends its lease", () => {
    const { state, tick } = setup();
    expect(state.acquireLease("settle", "a", 60_000)).toBe(true);
    tick(30_000);
    expect(state.acquireLease("settle", "a", 60_000)).toBe(true);
    tick(59_999);
    expect(state.acquireLease("settle", "b", 60_000)).toBe(false);
  });
});

describe("several at once", () => {
  it("rememberAll records every key in one statement, and none for an empty list", () => {
    const { sql, state } = setup();
    state.rememberAll("found", ["b", "a", "b"]);
    state.rememberAll("found", []);
    expect(state.keys("found")).toEqual(["a", "b"]);
    // As remember: a later one is newer to a crawl.
    const crawl = state.beginCrawl("found");
    state.rememberAll("found", ["a"]);
    expect(state.finishCrawl(crawl)).toEqual(["b"]);
    state.forgetGone(crawl, ["b"]);
    expect(sql.exec("SELECT COUNT(*) AS n FROM connector_known")[0]).toEqual({ n: 1 });
  });

  it("batch runs its calls in order and returns each one's result", () => {
    const { state } = setup();
    state.setSetting("k", { v: 1 });
    const out = state.batch([
      ["getSetting", "k"],
      ["setSetting", "k", { v: 2 }],
      ["getSetting", "k"],
      ["getSetting", "none"],
      ["rememberAll", "s", ["x", "y"]],
      ["isKnown", "s", "x"],
      ["forget", "s", "x"],
      ["keys", "s"],
      ["acquireLease", "l", "a", 10],
      ["acquireLease", "l", "b", 10],
    ]);
    expect(out).toEqual([
      { v: 1 }, undefined, { v: 2 }, undefined, undefined, true, undefined, ["y"], true, false,
    ]);
    expect(state.batch([])).toEqual([]);
  });

  it("batch refuses what is not one of its calls", () => {
    const { state } = setup();
    expect(() => state.batch([["constructor"] as never])).toThrow(/batch/);
    expect(() => state.batch([["batch", []] as never])).toThrow(/batch/);
  });
});

describe("asyncGroupState", () => {
  it("exposes the same state as promises", async () => {
    const { state } = setup();
    const a = asyncGroupState(state);
    await a.remember("c1", "x");
    expect(await a.isKnown("c1", "x")).toBe(true);
    expect(state.isKnown("c1", "x")).toBe(true);
  });
});

describe("identities and staged readers", () => {
  const A = "did:plc:a" as const;
  const B = "did:plc:b" as const;

  it("setIdentities replaces the mapping and returns the source ids that changed", () => {
    const { state } = setup();
    const first = state.setIdentities({ U1: A, U2: B });
    expect(first.ids).toEqual(["U1", "U2"]);
    expect(state.identities()).toEqual({ U1: A, U2: B });
    state.clearRestage(first);
    expect(state.setIdentities({ U1: A, U2: B }).ids).toEqual([]);
    // U1 removed, U2 remapped, U3 added.
    expect(state.setIdentities({ U2: A, U3: B }).ids).toEqual(["U1", "U2", "U3"]);
    expect(state.identities()).toEqual({ U2: A, U3: B });
  });

  it("changed source ids stay owed a restage until cleared, over a restart too", () => {
    const { sql, state } = setup();
    expect(state.owedRestage().ids).toEqual([]);
    state.setIdentities({ U1: A, U2: B });
    // The same map again changes nothing, and still returns what is owed.
    expect(state.setIdentities({ U1: A, U2: B }).ids).toEqual(["U1", "U2"]);
    // A later change adds to it.
    const owed = state.setIdentities({ U1: A, U2: B, U3: A });
    expect(owed.ids).toEqual(["U1", "U2", "U3"]);
    expect(new GroupState(sql).owedRestage()).toEqual(owed);
    state.clearRestage(owed);
    expect(state.owedRestage().ids).toEqual([]);
  });

  it("clearRestage keeps an id that changed again since, and one it was not given", () => {
    const { state } = setup();
    const first = state.setIdentities({ U1: A, U2: B });
    // U1 unlinked and U3 linked while the first change was being restaged.
    const second = state.setIdentities({ U2: B, U3: A });
    state.clearRestage(first);
    expect(state.owedRestage().ids).toEqual(["U1", "U3"]);
    state.clearRestage(second);
    expect(state.owedRestage().ids).toEqual([]);
    // Clearing late takes nothing owed since.
    state.setIdentities({ U1: A });
    state.clearRestage(second);
    expect(state.owedRestage().ids).toEqual(["U1", "U2", "U3"]);
  });

  it("addIdentities links only source ids that have no link, and owes them a restage", () => {
    const { state } = setup();
    state.clearRestage(state.setIdentities({ U1: A, U2: B }));
    const owed = state.addIdentities({ U1: B, U3: A });
    expect(owed.ids).toEqual(["U3"]);
    expect(state.identities()).toEqual({ U1: A, U2: B, U3: A });
    state.clearRestage(owed);
    expect(state.addIdentities({ U1: B, U3: B }).ids).toEqual([]);
    expect(state.addIdentities({}).ids).toEqual([]);
    expect(state.identities()).toEqual({ U1: A, U2: B, U3: A });
  });

  it("setIdentities ignores a map older than the newest applied, and returns what is owed", () => {
    const { sql, state } = setup();
    state.setIdentities({ U1: A }, 10);
    expect(state.setIdentities({}, 20).ids).toEqual(["U1"]);
    // The older one again: nothing changes, and the restage is still owed.
    expect(state.setIdentities({ U1: A }, 10).ids).toEqual(["U1"]);
    expect(state.identities()).toEqual({});
    // Remembered over a restart.
    new GroupState(sql).setIdentities({ U1: A }, 19);
    expect(state.identities()).toEqual({});
    // A newer map that changes nothing is remembered too.
    state.setIdentities({}, 30);
    state.setIdentities({ U1: A }, 25);
    expect(state.identities()).toEqual({});
    // Of two made at the same time, the later delivered wins.
    state.setIdentities({ U2: B }, 30);
    expect(state.identities()).toEqual({ U2: B });
  });

  it("a map with no time is applied, and leaves the newest time as it was", () => {
    const { state } = setup();
    state.setIdentities({ U1: A }, 20);
    state.setIdentities({ U2: B });
    expect(state.identities()).toEqual({ U2: B });
    state.setIdentities({ U1: A }, 19);
    expect(state.identities()).toEqual({ U2: B });
    state.setIdentities({ U1: A }, 20);
    expect(state.identities()).toEqual({ U1: A });
  });

  it("stagedReaders resolves the staged source ids to mapped DIDs", () => {
    const { state } = setup();
    expect(state.stagedReaders("C1")).toBeUndefined();
    state.stageReaders("C1", ["U1", "U2", "U9"]);
    expect(state.stagedReaders("C1")).toEqual([]);
    state.setIdentities({ U1: A, U2: B, U3: A });
    expect(state.stagedReaders("C1")).toEqual([A, B]);
    // Staging replaces the list; an empty list is still staged.
    state.stageReaders("C1", ["U2"]);
    expect(state.stagedReaders("C1")).toEqual([B]);
    state.stageReaders("C1", []);
    expect(state.stagedReaders("C1")).toEqual([]);
  });

  it("a space staged for all resolves to every mapped DID", () => {
    const { state } = setup();
    state.stageReaders("C1", "all");
    state.setIdentities({ U1: A, U2: B, U3: A });
    expect(state.stagedReaders("C1")).toEqual([A, B]);
    state.stageReaders("C1", ["U1"]);
    expect(state.stagedReaders("C1")).toEqual([A]);
  });

  it("stagedSpaces finds the spaces a source id is staged in, and those staged for all", () => {
    const { state } = setup();
    state.stageReaders("C1", ["U1", "U2"]);
    state.stageReaders("C2", ["U2"]);
    state.stageReaders("C3", "all");
    state.stageReaders("C4", []);
    expect(state.stagedSpaces(["U1"])).toEqual(["C1", "C3"]);
    expect(state.stagedSpaces(["U2", "U1"])).toEqual(["C1", "C2", "C3"]);
    expect(state.stagedSpaces(["U7"])).toEqual(["C3"]);
    expect(state.stagedSpaces([])).toEqual([]);
  });

  it("dropStaged forgets a space", () => {
    const { state } = setup();
    state.stageReaders("C1", ["U1"]);
    state.dropStaged("C1");
    expect(state.stagedReaders("C1")).toBeUndefined();
    expect(state.stagedSpaces(["U1"])).toEqual([]);
  });
});
