import { describe, expect, it } from "vitest";

import { GroupState, type Did } from "@habitat-network/connector-sdk";
import { memorySql } from "@habitat-network/connector-testkit";

import { asyncGongStore, callStore, GongStore } from "../src/store.ts";
import type { Spec } from "../src/spaces.ts";
import { waiting } from "./stale.ts";

const A = "did:plc:a" as Did;
const B = "did:plc:b" as Did;
const CALL = "network.habitat.connector.gong.call";

const stats = (user: string): Spec => ({ kind: "stats", user });
const coverage = (user: string): Spec => ({ kind: "coverage", workspace: "1", user });
const row = (key: string, users: string[] = [], through: string[] = []) => ({
  key,
  users,
  through,
});

function setup(now?: () => number) {
  const sql = memorySql();
  const state = new GroupState(sql);
  return { sql, state, store: new GongStore(sql, state, now) };
}

/** Applies what is listed, as the access lane does. */
function applyAll(store: GongStore) {
  for (const key of store.toApply(100)) {
    store.applied(key, store.beginApply(key)!);
  }
}

describe("people", () => {
  it("are undefined until set, and come back as set", () => {
    const { store } = setup();
    expect(store.people()).toBeUndefined();
    const people = {
      persons: [{ id: "1", email: "zoë😀@example.com", active: true }],
      profiles: [],
      workspaces: ["9"],
    };
    store.setPeople(people);
    expect(store.people()).toEqual(people);
  });

  it("may be longer than a row can be, and shorter the next time", () => {
    const { store } = setup();
    const persons = Array.from({ length: 30_000 }, (_, i) => ({
      id: String(i),
      email: `person-${i}-é@example.com`,
      active: true,
      managerId: "0",
    }));
    const people = { persons, profiles: [], workspaces: [] };
    expect(JSON.stringify(people).length).toBeGreaterThan(2_000_000);
    store.setPeople(people);
    expect(store.people()).toEqual(people);
    store.setPeople({ persons: [], profiles: [], workspaces: [] });
    expect(store.people()!.persons).toEqual([]);
  });
});

describe("another Gong company", () => {
  const people = (workspaces: string[], user = "r1") => ({
    persons: [{ id: user, active: true }],
    profiles: [],
    workspaces,
  });
  const nobody = { persons: [], profiles: [], workspaces: [] };
  const DAYS = { from: "2026-01-01", to: "2027-01-01" };

  /** A store that learned something of each kind of the company of W1 and W2. */
  function learned() {
    const t = setup();
    const { store } = t;
    store.setPeople(people(["W1", "W2"]));
    store.setSince("2026-01-01T00:00:00Z");
    store.addSpaces([{ key: "stats/r1", spec: stats("r1"), users: ["r1"], through: [] }]);
    store.noteCalls([{ id: "1", started: "2026-12-10T00:00:00Z", workspace: "W1" }]);
    store.willWrite([{ collection: CALL, id: "1", key: "stats/r1", rkey: "1" }]);
    store.setBackfilledTo("2026-01-01T00:00:00Z");
    store.fixMonth("stats", "2026-01");
    store.refusedMonth("coaching", "2026-01", 100);
    store.askedTasks("r1", "W1");
    store.setEngage("r1", false);
    store.companyRefused(100);
    store.pageTooLarge();
    store.setScorecardsToToday();
    store.saw("month", ["1"]);
    store.restarted("month", 3);
    store.oweDays(["1"], 0);
    store.spend("recent", 800);
    const tick = store.beginTick()!;
    const row = { startedAt: 1, finishedAt: 1, tookMs: 0 };
    for (const name of ["people", "firstTasks", "backfill"]) store.savePass(tick, name, row);
    store.savePass(tick, "month", { ...row, run: { mark: 0, cursor: 1, requests: 0, made: 0 } });
    store.savePass(tick, "scorecards", { ...row, next: { sweep: 1 } });
    store.endTick(tick);
    return t;
  }

  /** What is known of the company, by the store's own methods and its tables. */
  const known = ({ store, sql }: ReturnType<typeof setup>) => ({
    firstSync: !store.firstSyncOpen(),
    backfilledTo: store.backfilledTo(),
    fixed: store.fixedMonths("stats", []),
    refusals: sql.exec("SELECT * FROM gong_refusals").length,
    lists: store.taskLists().length,
    engage: store.engage().length,
    refusedOn: store.companyRefusedOn(),
    tooLarge: store.pageTooLargeAt() !== undefined,
    toToday: store.scorecardsToToday(),
    seen: sql.exec("SELECT * FROM gong_seen").length,
    restarts: sql.exec("SELECT * FROM gong_restarts").length,
    owed: store.owedDays().length,
    passes: sql.exec<{ pass: string }>("SELECT pass FROM gong_passes ORDER BY pass").map((r) => r.pass),
  });
  const ALL = {
    firstSync: true,
    backfilledTo: "2026-01-01T00:00:00.000Z",
    fixed: ["2026-01"],
    refusals: 1,
    lists: 1,
    engage: 1,
    refusedOn: 100,
    tooLarge: true,
    toToday: true,
    seen: 1,
    restarts: 1,
    owed: 1,
    passes: ["backfill", "firstTasks", "month", "people", "scorecards"],
  };

  it("has none of what was learned of the last one", () => {
    const t = learned();
    expect(known(t)).toEqual(ALL);
    t.store.setPeople(people(["W8", "W9"], "b1"));
    expect(known(t)).toEqual({
      firstSync: false,
      backfilledTo: undefined,
      fixed: [],
      refusals: 0,
      lists: 0,
      engage: 0,
      refusedOn: undefined,
      tooLarge: false,
      toToday: false,
      seen: 0,
      restarts: 0,
      owed: 0,
      // It is the one that found out.
      passes: ["people"],
    });
  });

  it("leaves what is in pear known, so that it is closed and taken out", () => {
    const { store } = learned();
    const since = store.since();
    store.setPeople(people(["W9"], "b1"));
    expect(store.recomputeOwed()).toBe(true);
    expect(store.spaces("stats").map((s) => s.key)).toEqual(["stats/r1"]);
    expect(store.locations(CALL, ["1"])).toHaveLength(1);
    expect(store.unseenCalls("backfill", DAYS, store.beginWindow("backfill"))).toEqual(["1"]);
    // What the admin chose, and the day's requests.
    expect(store.since()).toBe(since);
    expect(store.spent()).toEqual({ recent: 1 });
  });

  it("is only one without any workspace of the last one", () => {
    const t = learned();
    t.store.setPeople(people(["W2", "W9"], "b1"));
    expect(known(t)).toEqual(ALL);
  });

  it.each([
    ["nothing", nobody],
    ["no users", { ...nobody, workspaces: ["W9"] }],
    ["no workspaces", people([])],
  ])("is not one that answers with %s, nor does that hide the next", (_, empty) => {
    const t = learned();
    t.store.setPeople(empty);
    expect(known(t)).toEqual(ALL);
    t.store.setPeople(people(["W1"]));
    expect(known(t)).toEqual(ALL);
    t.store.setPeople(empty);
    t.store.setPeople(people(["W9"], "b1"));
    expect(known(t).passes).toEqual(["people"]);
  });
});

describe("readers", () => {
  it("lists new readers until applied names their version", () => {
    const { store } = setup();
    store.addSpaces([{ ...row("stats/1", ["1"]), spec: stats("1") }]);
    expect(store.toApply(10)).toEqual(["stats/1"]);
    store.applied("stats/1", store.beginApply("stats/1")!);
    expect(store.toApply(10)).toEqual([]);
  });

  it("still lists a change made after the readers were read", () => {
    const { store } = setup();
    store.addSpaces([{ ...row("stats/1", ["1"]), spec: stats("1") }]);
    const read = store.beginApply("stats/1")!;
    store.setReaders([row("stats/1", ["2"])]);
    store.applied("stats/1", read);
    expect(store.toApply(10)).toEqual(["stats/1"]);
    applyAll(store);
    // An older apply that reports late does not bring it back.
    store.applied("stats/1", read);
    expect(store.toApply(10)).toEqual([]);
  });

  it("does not mark equal readers, in any order", () => {
    const { store } = setup();
    store.addSpaces([{ ...row("stats/1", ["1", "2"], ["x", "y"]), spec: stats("1") }]);
    applyAll(store);
    store.setReaders([row("stats/1", ["2", "1", "2"], ["y", "x"])]);
    expect(store.toApply(10)).toEqual([]);
    store.setReaders([row("stats/1", ["1", "2"], ["x"])]);
    expect(store.toApply(10)).toEqual(["stats/1"]);
    expect(store.readers("stats/1")!.through).toEqual(["x"]);
  });

  it("are the members linked to the Gong users, as linked now", () => {
    const { store, state } = setup();
    store.addSpaces([{ ...row("stats/1", ["1", "2"]), spec: stats("1") }]);
    expect(store.readers("stats/1")!.users).toEqual([]);
    state.setIdentities({ 1: A });
    expect(store.readers("stats/1")!.users).toEqual([A]);
    state.setIdentities({ 1: A, 2: B });
    expect(store.readers("stats/1")!.users).toEqual([A, B]);
    store.setReaders([row("stats/1", ["2"])]);
    expect(store.readers("stats/1")!.users).toEqual([B]);
  });

  it("are marked again by touch, those of a space that is not there aside", () => {
    const { store, state } = setup();
    store.addSpaces([{ ...row("stats/1", ["1"]), spec: stats("1") }]);
    applyAll(store);
    store.touch([...state.stagedSpaces(["1"]), "stats/none"]);
    expect(store.toApply(10)).toEqual(["stats/1"]);
    expect(store.readers("stats/none")).toBeUndefined();
  });

  it("are marked by one change of links in one go, however many the spaces", () => {
    const { store, state } = setup();
    const keys = Array.from({ length: 300 }, (_, i) => `stats/${i}`);
    store.addSpaces(keys.map((key) => ({ ...row(key, ["1"]), spec: stats(key.slice(6)) })));
    for (const key of keys) store.applied(key, store.beginApply(key)!);
    state.setIdentities({ 1: A });
    const marked = store.toQueue();
    expect(marked.map((r) => r.key).sort()).toEqual([...keys].sort());
    expect(new Set(marked.map((r) => r.version)).size).toBe(1);
    // Once for the change.
    applyAll(store);
    const left = store.toQueue().map((r) => r.key);
    expect(left).toHaveLength(200);
    expect(store.staleSpaces()).toEqual([...left].sort());
  });

  it("ignores readers for a space that is not there", () => {
    const { store } = setup();
    store.setReaders([row("stats/none", ["1"])]);
    expect(store.toApply(10)).toEqual([]);
  });

  it("gives a space made again no version an old apply could name", () => {
    const { store } = setup();
    const add = () => store.addSpaces([{ ...row("stats/1", ["1"]), spec: stats("1") }]);
    add();
    const old = store.beginApply("stats/1")!;
    store.dropSpaces(["stats/1"]);
    add();
    store.applied("stats/1", old);
    expect(store.toApply(10)).toEqual(["stats/1"]);
  });
});

describe("spaces", () => {
  it("are paged by kind", () => {
    const { store } = setup();
    for (const user of ["1", "2", "3"]) {
      store.addSpaces([{ ...row(`stats/${user}`), spec: stats(user) }]);
      store.addSpaces([{ ...row(`coverage/1:${user}`), spec: coverage(user) }]);
    }
    const first = store.spaces("stats", undefined, 2);
    expect(first).toEqual([
      { key: "stats/1", spec: stats("1") },
      { key: "stats/2", spec: stats("2") },
    ]);
    expect(store.spaces("stats", "stats/2", 2).map((s) => s.key)).toEqual(["stats/3"]);
  });

  it("are empty before the first record and after the last, and known in between", () => {
    const { store } = setup();
    const at = { collection: CALL, key: "stats/1" };
    store.addSpaces([{ ...row("stats/1"), spec: stats("1") }]);
    expect(store.emptySpaces(10)).toEqual(["stats/1"]);
    expect(store.knownSpaces(["stats/1"])).toEqual([]);
    store.willWrite([
      { ...at, id: "a", rkey: "a" },
      { ...at, id: "b", rkey: "b" },
    ]);
    expect(store.emptySpaces(10)).toEqual([]);
    expect(store.knownSpaces(["stats/1", "stats/2"])).toEqual(["stats/1"]);
    store.deleted([{ ...at, id: "a" }]);
    expect(store.emptySpaces(10)).toEqual([]);
    store.dropSpaces(["stats/1"]);
    expect(store.readers("stats/1")).toBeDefined();
    store.deleted([{ ...at, id: "b" }]);
    expect(store.emptySpaces(10)).toEqual(["stats/1"]);
    store.dropSpaces(["stats/1"]);
    expect(store.readers("stats/1")).toBeUndefined();
    expect(store.emptySpaces(10)).toEqual([]);
  });

  it("keep one marked missing, readers and all, but not what its records held", () => {
    const { store, state } = setup();
    const spec = stats("1");
    const add = () => store.addSpaces([{ ...row("stats/1", ["1"]), spec }]);
    const at = { collection: CALL, id: "a", key: "stats/1" };
    add();
    store.willWrite([{ ...at, rkey: "a" }]);
    store.wrote([{ ...at, hash: "h" }]);
    applyAll(store);
    expect(store.missingSpaces()).toEqual([]);
    store.markMissing("stats/1");
    expect(store.missingSpaces()).toEqual([{ key: "stats/1", spec }]);
    expect(store.knownSpaces(["stats/1"])).toEqual([]);
    expect(state.stagedSpaces(["1"])).toEqual(["stats/1"]);
    expect(store.locations(CALL, ["a"]).map((l) => l.hash)).toEqual([null]);
    add();
    expect(store.missingSpaces()).toEqual([]);
    expect(store.knownSpaces(["stats/1"])).toEqual(["stats/1"]);
    expect(store.toApply(10)).toEqual(["stats/1"]);
    // Pear may have had it all along, with readers.
    expect(waiting(store)).toBe(true);
  });

  it("leave a change owed when marked missing, and clear the mark once applied", () => {
    const { store } = setup();
    store.addSpaces([{ ...row("stats/1", ["1"]), spec: stats("1") }]);
    applyAll(store);
    store.setReaders([row("stats/1", ["2"])]);
    store.markMissing("stats/1");
    expect(store.toApply(10)).toEqual(["stats/1"]);
    expect(waiting(store)).toBe(true);
    applyAll(store);
    expect(store.missingSpaces()).toEqual([]);
    expect(waiting(store)).toBe(false);
  });

  it("do not count as empty while marked missing, as a deletion could be refused too", () => {
    const { store } = setup();
    store.addSpaces([{ ...row("stats/1"), spec: stats("1") }]);
    expect(store.emptySpaces(10)).toEqual(["stats/1"]);
    store.markMissing("stats/1");
    expect(store.emptySpaces(10)).toEqual([]);
  });

  it("stay while an apply may be under way, and are given readers again to end it", () => {
    let now = 1e12;
    const { store } = setup(() => now);
    store.addSpaces([{ ...row("stats/1", ["1"]), spec: stats("1") }]);
    expect(store.emptySpaces(10)).toEqual(["stats/1"]);
    const first = store.beginApply("stats/1")!;
    const second = store.beginApply("stats/1")!;
    expect(second.gen).toBeGreaterThan(first.gen);
    // Deleted in pear as they began, it is not forgotten either.
    store.dropSpaces(["stats/1"]);
    expect(store.readers("stats/1")).toBeDefined();
    store.applied("stats/1", first);
    expect(store.toApply(10)).toEqual([]);
    expect(store.emptySpaces(10)).toEqual([]);
    // The second was lost.
    const [due] = store.toQueue();
    expect(due!.key).toBe("stats/1");
    store.queued([due!]);
    expect(store.toQueue()).toEqual([]);
    now += 10 * 60_000;
    expect(store.toQueue()).toEqual([due]);
    store.applied("stats/1", store.beginApply("stats/1")!);
    expect([store.toQueue(), store.beginApply("stats/1")]).toEqual([[], undefined]);
    expect(store.emptySpaces(10)).toEqual(["stats/1"]);
    store.dropSpaces(["stats/1"]);
    expect(store.readers("stats/1")).toBeUndefined();
  });

  it("have no apply under way once pear answered that one is missing", () => {
    const { store } = setup();
    const add = () => store.addSpaces([{ ...row("stats/1", ["1"]), spec: stats("1") }]);
    add();
    store.markMissing("stats/1", store.beginApply("stats/1")!.gen);
    add();
    expect(store.emptySpaces(10)).toEqual(["stats/1"]);
  });

  describe("a day after pear was given them", () => {
    const MINUTE = 60_000;
    const DAY = 24 * 60 * MINUTE;

    /** So many spaces, all applied at once; run gives what each tick of a time marks again. */
    function applied(count: number) {
      let now = Date.parse("2026-12-20T12:00:00Z");
      const { store } = setup(() => now);
      const keys = Array.from({ length: count }, (_, i) => `coverage/1:${i}`);
      store.addSpaces(keys.map((key) => ({ ...row(key, ["1"]), spec: coverage(key.slice(11)) })));
      const apply = () => {
        const marked = store.toQueue().map((r) => r.key);
        for (const key of marked) store.applied(key, store.beginApply(key)!);
        return marked;
      };
      expect(apply()).toHaveLength(count);
      const run = (ms: number) => {
        const ticks: string[][] = [];
        for (const end = now + ms; now < end; ) {
          now += 5 * MINUTE;
          store.refreshReaders();
          expect(store.staleSpaces()).toEqual([]);
          ticks.push(apply());
        }
        return ticks;
      };
      return { store, keys, run, wait: (ms: number) => (now += ms) };
    }

    it("are to be given again, each space once and a few at a tick", () => {
      const { keys, run } = applied(2000);
      for (let day = 0; day < 3; day++) {
        const ticks = run(DAY);
        // Each at its own time of day, so never longer than a day apart.
        expect(ticks.flat().sort()).toEqual([...keys].sort());
        expect(Math.max(...ticks.map((t) => t.length))).toBeLessThanOrEqual(10);
      }
    });

    it("are not all given at once after a time without ticks", () => {
      const few = applied(60);
      few.wait(3 * DAY);
      const ticks = few.run(20 * MINUTE).map((t) => t.length);
      expect(ticks.slice(0, 2)).toEqual([25, 25]);
      // One or two more, whose own time came meanwhile.
      expect(ticks[2]! + ticks[3]!).toBeLessThan(13);
      const many = applied(6000);
      many.wait(3 * DAY);
      expect(many.run(10 * MINUTE).map((t) => t.length)).toEqual([30, 30]);
    });

    it("are left while pear limits requests, and in a space it says is missing", () => {
      const { store, keys, wait } = applied(3);
      wait(3 * DAY);
      store.pauseUntil(store.now() + MINUTE, "pear");
      store.refreshReaders();
      expect(store.toApply(10)).toEqual([]);
      wait(MINUTE);
      store.markMissing(keys[0]!);
      store.refreshReaders();
      expect(store.toApply(10).sort()).toEqual(keys.slice(1));
    });
  });

  it("never drops a coverage space", () => {
    const { store } = setup();
    store.addSpaces([{ ...row("coverage/1:2"), spec: coverage("2") }]);
    expect(store.emptySpaces(10)).toEqual([]);
    store.dropSpaces(["coverage/1:2"]);
    expect(store.knownSpaces(["coverage/1:2"])).toEqual(["coverage/1:2"]);
  });
});

describe("waiting", () => {
  const people = { persons: [], profiles: [], workspaces: [] };

  it("is from setting the people until every space's readers were worked out", () => {
    const { store } = setup();
    expect([waiting(store), store.recomputeOwed()]).toEqual([false, false]);
    store.setPeople(people);
    expect([waiting(store), store.recomputeOwed()]).toEqual([true, true]);
    store.recomputed();
    expect([waiting(store), store.recomputeOwed()]).toEqual([false, false]);
    store.setPeople(people);
    expect(waiting(store)).toBe(true);
  });

  it("is while a space pear may have given readers has a newer change", () => {
    const { store } = setup();
    store.addSpaces([{ ...row("stats/1", ["1"]), spec: stats("1") }]);
    // Pear was never asked to give it readers, so nobody reads it.
    expect(waiting(store)).toBe(false);
    // Asked, but not known to have done it.
    store.beginApply("stats/1");
    expect(waiting(store)).toBe(true);
    applyAll(store);
    expect(waiting(store)).toBe(false);
    store.setReaders([row("stats/1", ["2"])]);
    expect(waiting(store)).toBe(true);
    applyAll(store);
    expect(waiting(store)).toBe(false);
    store.touch(["stats/1"]);
    expect(waiting(store)).toBe(true);
  });
});

describe("willWrite", () => {
  const people = (key: string, users: string[], through: string[] = []) => {
    return { ...row(key, users), through };
  };

  it("refuses a space, or one read through a space, that pear has older readers of", () => {
    const { store } = setup();
    const [cover, open, other] = ["coverage/1:2", "calls/1", "calls/2"];
    const spec = { kind: "calls" as const, workspace: "1", private: false, people: ["2"] };
    store.addSpaces([
      { ...people(cover, ["1"]), spec: coverage("2") },
      { ...people(open, ["2"], [cover]), spec },
      { ...people(other, ["2"]), spec },
    ]);
    for (const key of store.toApply(10)) store.beginApply(key);
    applyAll(store);
    const write = (key: string) =>
      store.willWrite([{ collection: CALL, id: key, key, rkey: "a" }]);
    expect([write(open), write(other)]).toEqual([true, true]);
    store.setReaders([people(cover, ["3"])]);
    expect([write(open), write(other)]).toEqual([false, true]);
    // Refused, it noted nothing.
    expect(store.staleSpaces([open, other])).toEqual([]);
    applyAll(store);
    store.setReaders([people(open, ["3"], [cover])]);
    expect([write(open), write(other)]).toEqual([false, true]);
  });

  it("refuses the spaces of a user whose member changed, before they are restaged", () => {
    const { store, state } = setup();
    state.setIdentities({ 1: A, 2: B });
    for (const user of ["1", "2"]) {
      store.addSpaces([{ ...row(`stats/${user}`, [user]), spec: stats(user) }]);
    }
    applyAll(store);
    state.clearRestage(state.owedRestage());
    const write = (user: string) =>
      store.willWrite([{ collection: CALL, id: user, key: `stats/${user}`, rkey: "a" }]);
    state.setIdentities({ 2: B });
    expect([write("1"), write("2")]).toEqual([false, true]);
    applyAll(store);
    // Once for each change, though the restage is still owed.
    expect(state.owedRestage().ids).toEqual(["1"]);
    expect([write("1"), store.toQueue()]).toEqual([true, []]);
    state.setIdentities({ 1: A, 2: B });
    expect(store.toQueue().map((r) => r.key)).toEqual(["stats/1"]);
  });

  it("goes on in a space made again with the readers pear had", () => {
    const { store } = setup();
    const add = (users: string[]) =>
      store.addSpaces([{ ...row("stats/1", users), spec: stats("1") }]);
    const write = () =>
      store.willWrite([{ collection: CALL, id: "a", key: "stats/1", rkey: "a" }]);
    add(["1"]);
    store.beginApply("stats/1");
    applyAll(store);
    add(["1"]);
    expect(store.toApply(10)).toEqual(["stats/1"]);
    expect(write()).toBe(true);
    // Not with others, nor if it was missing.
    add(["2"]);
    expect(write()).toBe(false);
    add(["2"]);
    expect(write()).toBe(false);
    applyAll(store);
    expect(write()).toBe(true);
    store.markMissing("stats/1");
    add(["2"]);
    expect(write()).toBe(false);
  });
});

describe("locations", () => {
  const at = { collection: CALL, id: "a", key: "stats/1" };

  it("have a hash only while what is there is known", () => {
    const { store } = setup();
    const hash = () => store.locations(CALL, ["a", "other"]).map((l) => l.hash);
    expect(hash()).toEqual([]);
    store.willWrite([{ ...at, rkey: "a" }]);
    expect(hash()).toEqual([null]);
    store.wrote([{ ...at, hash: "h1" }]);
    expect(hash()).toEqual(["h1"]);
    store.willWrite([{ ...at, rkey: "a" }]);
    expect(hash()).toEqual([null]);
    store.wrote([{ ...at, hash: "h2" }]);
    store.willDelete([at]);
    expect(hash()).toEqual([null]);
    store.deleted([at]);
    expect(hash()).toEqual([]);
  });

  it("finds records by parent and by space", () => {
    const { store } = setup();
    store.willWrite([
      { ...at, id: "a", rkey: "a", parent: "p1" },
      { ...at, id: "a", rkey: "a", parent: "p1", key: "stats/2" },
      { ...at, id: "b", rkey: "b", parent: "p2" },
      { ...at, id: "c", rkey: "c" },
    ]);
    expect(store.childrenOf(CALL, ["p1", "p3"])).toEqual(["a"]);
    expect(store.idsIn("stats/1", CALL)).toEqual(["a", "b", "c"]);
    expect(store.idsIn("stats/1", "other")).toEqual([]);
  });
});

describe("calls", () => {
  const TRANSCRIPT = "network.habitat.connector.gong.transcript";
  const DEC = { from: "2026-12-01T00:00:00Z", to: "2027-01-01T00:00:00Z" };
  const call = (id: string, started = "2026-12-10T10:00:00Z") => ({ id, started, workspace: "1" });

  /** A store where the call "a" was placed with its transcript, and its content read at 5. */
  function placed() {
    const { store } = setup(() => 5);
    store.noteCalls([call("a")]);
    for (const collection of [CALL, TRANSCRIPT]) {
      const at = { collection, id: "a", key: "calls/1" };
      store.willWrite([{ ...at, rkey: "a" }]);
      store.wrote([{ ...at, hash: "h" }]);
    }
    store.gotTranscript(["a"]);
    store.gotContent(["a"]);
    return store;
  }

  it("say where a call is, and what was read of it", () => {
    const store = placed();
    store.noteCalls([call("b")]);
    const a = {
      id: "a",
      key: "calls/1",
      transcript: true,
      tries: 0,
      askedAt: 0,
      contentAt: 5,
    };
    expect(store.call(["b", "a", "unknown"])).toEqual([
      a,
      { id: "b", transcript: false, tries: 0, askedAt: 0, contentAt: 0 },
    ]);
    store.noteCalls([call("a", "2026-11-10T10:00:00Z")]);
    expect(store.call(["a"])).toEqual([a]);
    store.leavingSpace(["a"]);
    expect(store.call(["a"])).toEqual([{ ...a, transcript: false, contentAt: 0 }]);
    store.forgetCalls(["a"]);
    expect(store.call(["a"])).toEqual([]);
  });

  it("count as not read while what is in the space is not known", () => {
    const lost = placed();
    lost.markMissing("calls/1");
    expect(lost.call(["a"])).toMatchObject([{ transcript: false, contentAt: 0 }]);
    const cut = placed();
    cut.willDelete([{ collection: TRANSCRIPT, id: "a", key: "calls/1" }]);
    // The call itself is as it was.
    expect(cut.call(["a"])).toMatchObject([{ transcript: false, contentAt: 5 }]);
  });

  it("count the tries for a transcript until it comes or the call moves", () => {
    let now = 7;
    const { store } = setup(() => now);
    const tries = () => store.call(["a"]).map((c) => [c.transcript, c.tries, c.askedAt])[0];
    store.noteCalls([call("a")]);
    store.noTranscript(["a"]);
    now = 9;
    store.noTranscript(["a"]);
    store.noteCalls([call("a")]);
    expect(tries()).toEqual([false, 2, 9]);
    store.gotTranscript(["a"]);
    expect(tries()).toEqual([true, 0, 0]);
    store.noTranscript(["a"]);
    expect(tries()).toEqual([false, 1, 9]);
    store.leavingSpace(["a"]);
    expect(tries()).toEqual([false, 0, 0]);
  });

  it("have windows whose restarts count until one gets further, or they end", () => {
    const { store } = setup();
    expect([3, 3, 2, 3].map((pages) => store.restarted("month", pages))).toEqual([1, 2, 3, 4]);
    expect(store.restarted("all", 3)).toBe(1);
    expect(store.restarted("month", 4)).toBe(1);
    store.clearRestarts("month");
    expect(store.restarted("month", 1)).toBe(1);
    expect(store.restarted("all", 3)).toBe(2);
  });

  it("have no space while they may be in two", () => {
    const store = placed();
    store.willWrite([{ collection: CALL, id: "a", key: "calls/2", rkey: "a" }]);
    expect(store.call(["a"])[0]).not.toHaveProperty("key");
  });

  it("are unseen when known before the window began, in its range, and not listed since", () => {
    const { store } = setup();
    store.noteCalls([
      call("last", "2027-01-01T00:00:00Z"),
      call("first", "2026-12-01T01:00:00+01:00"),
      call("before", "2026-12-01T00:30:00+01:00"),
      call("listed"),
      call("missed"),
    ]);
    const begun = store.beginWindow("month");
    store.noteCalls([call("later"), call("listed")]);
    store.saw("month", ["listed"]);
    store.saw("all", ["missed"]);
    expect(store.unseenCalls("month", DEC, begun)).toEqual(["first", "missed"]);
    // Begun again, nothing was listed yet.
    const again = store.beginWindow("month");
    expect(store.unseenCalls("month", DEC, again)).toEqual(["first", "later", "listed", "missed"]);
    // The other pass's window is its own.
    expect(store.unseenCalls("all", DEC, begun)).toEqual(["first", "listed"]);
  });

  it("have a chosen date, first a year back, and how far back they were read", () => {
    let now = Date.parse("2028-02-29T10:00:00Z");
    const { store } = setup(() => now);
    expect(store.backfilledTo()).toBeUndefined();
    expect(store.since()).toBe("2027-03-01T10:00:00.000Z");
    now += 1e9;
    expect(store.since()).toBe("2027-03-01T10:00:00.000Z");
    store.setSince("2026-01-02");
    store.setBackfilledTo("2027-05-01T02:00:00+02:00");
    expect(store.since()).toBe("2026-01-02T00:00:00.000Z");
    expect(store.backfilledTo()).toBe("2027-05-01T00:00:00.000Z");
    expect(() => store.setSince("soon")).toThrow(RangeError);
    expect(store.since()).toBe("2026-01-02T00:00:00.000Z");
  });

  it("make a pass due, however often", () => {
    const { store } = setup();
    expect(store.due()).toEqual({});
    store.makeDue("scorecards");
    store.makeDue("scorecards");
    expect(Object.keys(store.due())).toEqual(["scorecards"]);
  });
});

describe("ticks", () => {
  it("run one at a time, and only the newest saves where a pass stands", () => {
    let now = Date.parse("2026-12-20T12:00:00Z");
    const sql = memorySql();
    const store = new GongStore(sql, new GroupState(sql, () => now), () => now);
    const first = store.beginTick()!;
    expect(store.beginTick()).toBeUndefined();
    now += 9 * 60_000;
    expect(store.holdTick(first)).toBe(true);
    now += 9 * 60_000;
    expect(store.beginTick()).toBeUndefined();
    expect(store.savePass(first, "recent", { startedAt: 1 })).toBe(true);
    now += 60_000;
    const second = store.beginTick()!;
    store.makeDue("recent");
    // Though the second gave up its lease, the first is over.
    store.endTick(second);
    expect(store.holdTick(first)).toBe(false);
    expect(store.savePass(first, "recent", { startedAt: 2 }, 99)).toBe(false);
    expect(store.pass("recent")).toEqual({ startedAt: 1 });
    expect(Object.keys(store.due())).toEqual(["recent"]);
    // Nor does the first end a third one's lease.
    expect(store.beginTick()).toBeDefined();
    store.endTick(first);
    expect(store.beginTick()).toBeUndefined();
  });
});

describe("calls by name", () => {
  it("run the store's methods and nothing else", async () => {
    const { store } = setup();
    await asyncGongStore(store).addSpaces([{ ...row("stats/1"), spec: stats("1") }]);
    expect(callStore(store, "toApply", [10])).toEqual(["stats/1"]);
    for (const name of ["nextVersion", "constructor", "now", "sql"]) {
      expect(() => callStore(store, name, [])).toThrow(TypeError);
    }
  });
});
