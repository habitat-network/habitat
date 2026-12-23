import { describe, expect, it } from "vitest";

import { GroupState, type Did } from "@habitat-network/connector-sdk";
import { memorySql } from "@habitat-network/connector-testkit";

import { asyncGongStore, callStore, GongStore } from "../src/store.ts";
import type { Spec } from "../src/spaces.ts";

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

function setup() {
  const sql = memorySql();
  const state = new GroupState(sql);
  return { state, store: new GongStore(sql, state) };
}

/** Applies what is listed, as the access lane does. */
function applyAll(store: GongStore) {
  for (const key of store.toApply(100)) {
    store.willGive(key);
    store.applied(key, store.readers(key)!.version);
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

describe("readers", () => {
  it("lists new readers until applied names their version", () => {
    const { store } = setup();
    store.addSpaces([{ ...row("stats/1", ["1"]), spec: stats("1") }]);
    expect(store.toApply(10)).toEqual(["stats/1"]);
    store.applied("stats/1", store.readers("stats/1")!.version);
    expect(store.toApply(10)).toEqual([]);
  });

  it("still lists a change made after the readers were read", () => {
    const { store } = setup();
    store.addSpaces([{ ...row("stats/1", ["1"]), spec: stats("1") }]);
    const read = store.readers("stats/1")!.version;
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

  it("ignores readers for a space that is not there", () => {
    const { store } = setup();
    store.setReaders([row("stats/none", ["1"])]);
    expect(store.toApply(10)).toEqual([]);
  });

  it("gives a space made again no version an old apply could name", () => {
    const { store } = setup();
    const add = () => store.addSpaces([{ ...row("stats/1", ["1"]), spec: stats("1") }]);
    add();
    const old = store.readers("stats/1")!.version;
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
    expect(store.waiting()).toBe(true);
  });

  it("leave a change owed when marked missing, and clear the mark once applied", () => {
    const { store } = setup();
    store.addSpaces([{ ...row("stats/1", ["1"]), spec: stats("1") }]);
    applyAll(store);
    store.setReaders([row("stats/1", ["2"])]);
    store.markMissing("stats/1");
    expect(store.toApply(10)).toEqual(["stats/1"]);
    expect(store.waiting()).toBe(true);
    applyAll(store);
    expect(store.missingSpaces()).toEqual([]);
    expect(store.waiting()).toBe(false);
  });

  it("do not count as empty while marked missing, as a deletion could be refused too", () => {
    const { store } = setup();
    store.addSpaces([{ ...row("stats/1"), spec: stats("1") }]);
    expect(store.emptySpaces(10)).toEqual(["stats/1"]);
    store.markMissing("stats/1");
    expect(store.emptySpaces(10)).toEqual([]);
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
    expect([store.waiting(), store.recomputeOwed()]).toEqual([false, false]);
    store.setPeople(people);
    expect([store.waiting(), store.recomputeOwed()]).toEqual([true, true]);
    store.recomputed();
    expect([store.waiting(), store.recomputeOwed()]).toEqual([false, false]);
    store.setPeople(people);
    expect(store.waiting()).toBe(true);
  });

  it("is while a space pear may have given readers has a newer change", () => {
    const { store } = setup();
    store.addSpaces([{ ...row("stats/1", ["1"]), spec: stats("1") }]);
    // Pear was never asked to give it readers, so nobody reads it.
    expect(store.waiting()).toBe(false);
    // Asked, but not known to have done it.
    store.willGive("stats/1");
    expect(store.waiting()).toBe(true);
    applyAll(store);
    expect(store.waiting()).toBe(false);
    store.setReaders([row("stats/1", ["2"])]);
    expect(store.waiting()).toBe(true);
    applyAll(store);
    expect(store.waiting()).toBe(false);
    store.touch(["stats/1"]);
    expect(store.waiting()).toBe(true);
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
