import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { PearError, type Did, type GroupContext, type SpaceUri } from "@habitat-network/connector-sdk";
import { Harness, memorySql } from "@habitat-network/connector-testkit";

import { Rules, type People, type Profile } from "../src/access.ts";
import {
  batches,
  coverageOf,
  createMissing,
  desiredReaders,
  IS_MEMBERSPACE,
  placeAll,
  removeAll,
  SpacesMissing,
  spaceKey,
  spaceOf,
  type CallsSpec,
  type Placed,
  type Spec,
} from "../src/spaces.ts";
import { asyncGongStore, callStore, GongStore, storeVia } from "../src/store.ts";
import { waiting } from "./stale.ts";

const NS = "network.habitat.connector.gong";
const CALL = `${NS}.call`;
const STATS = `${NS}.interactionStats`;

function profile(workspace: string, level: string, userIds: string[]): Profile {
  const access = { level, teamLeadIds: [] };
  return {
    id: `${workspace}-${level}`,
    workspace,
    userIds,
    access: { calls: access, coaching: access, insights: access },
  };
}

/** vp over m1 over r1 and r2; "all" sees everything; gone is inactive. All in 1; r1 and m1 in 2. */
const PEOPLE: People = {
  persons: [
    { id: "vp", active: true },
    { id: "m1", active: true, managerId: "vp" },
    { id: "r1", active: true, managerId: "m1" },
    { id: "r2", active: true, managerId: "m1" },
    { id: "all", active: true },
    { id: "gone", active: false, managerId: "m1" },
    { id: "none", active: true },
    { id: "unlisted", active: true },
  ],
  profiles: [
    profile("1", "report-to-them", ["vp", "m1"]),
    profile("1", "own", ["r1", "r2", "gone"]),
    profile("1", "all", ["all"]),
    profile("1", "none", ["none"]),
    profile("2", "own", ["r1", "m1"]),
  ],
  workspaces: ["1", "2"],
};
const rules = new Rules(PEOPLE);
const did = (user: string) => `did:plc:${user}` as Did;

const calls = (people: string[], isPrivate = false, workspace = "1"): CallsSpec => ({
  kind: "calls",
  workspace,
  private: isPrivate,
  people,
});
const call = (id: string, spec: Spec, value: unknown = { id }): Placed => ({
  collection: CALL,
  id,
  spec,
  value,
});

type Hook = (when: "before" | "after", what: string) => void;

function setup() {
  const sql = memorySql();
  const h = new Harness(
    { handleContent: async () => {}, handleAccess: async () => {} },
    { sql, group: "did:plc:group" },
  );
  h.state.setIdentities(Object.fromEntries(PEOPLE.persons.map((p) => [p.id, did(p.id)])));
  const store = new GongStore(sql, h.state);
  const pear = h.pear;
  let hook: Hook = () => {};
  const base = h.context("content");
  /** Pear refuses what is put with one of these ids, and with it all that is put at once. */
  const bad = new Set<string>();
  const { putRecords } = base.pear;
  base.pear.putRecords = async (space, records) => {
    if (records.some((r) => bad.has(r.rkey))) throw new PearError(400, "InvalidRequest", "bad");
    return putRecords(space, records);
  };
  const hooked = async <T>(what: string, run: () => Promise<T>): Promise<T> => {
    hook("before", what);
    const out = await run();
    hook("after", what);
    return out;
  };
  const ctx = {
    ...base,
    pear: Object.fromEntries(
      Object.entries(base.pear).map(([name, f]) => [
        name,
        (...args: unknown[]) =>
          hooked(name, () => (f as (...a: unknown[]) => Promise<unknown>)(...args)),
      ]),
    ),
  } as unknown as GroupContext<"content">;
  const asyncStore = storeVia((method, args) =>
    hooked(method, async () => callStore(store, method, structuredClone(args))),
  );
  const uri = async (spec: Spec) => spaceOf(h.group, await spaceKey(spec));
  /** Where pear holds the call. */
  const copies = (id: string, collection = CALL): SpaceUri[] =>
    [...pear.spaces].filter(([, s]) => s.records.has(`${collection}/${id}`)).map(([u]) => u);
  return {
    h,
    pear,
    store,
    uri,
    copies,
    bad,
    setHook: (f: Hook) => (hook = f),
    place: (...items: Placed[]) => placeAll(ctx, asyncStore, rules, items),
    remove: (...ids: string[]) => removeAll(ctx, asyncStore, CALL, ids),
    /** What a tick does first with the spaces marked missing. */
    async make() {
      const specs = store.missingSpaces().map((s) => s.spec);
      await createMissing(ctx, asyncStore, rules, specs);
    },
    /** What the access lane will do with toApply. */
    async apply(limit = 100) {
      const access = h.context("access").pear;
      for (const key of store.toApply(limit)) {
        const begun = store.beginApply(key)!;
        const { users, through } = begun;
        const space = spaceOf(h.group, key);
        const kind = key.split("/")[0] as Spec["kind"];
        if (IS_MEMBERSPACE[kind]) await access.setMembers(space, users);
        else {
          const spaces = through.map((k) => spaceOf(h.group, k));
          await access.setReadRelations(space, { users, spaces });
        }
        store.applied(key, begun);
      }
    },
  };
}

describe("spaceKey", () => {
  it("is readable for coverage, stats, tasks and catalog", async () => {
    const key = (spec: Spec) => spaceKey(spec);
    expect(await key({ kind: "coverage", workspace: "1", user: "2" })).toBe("coverage/1:2");
    expect(await key({ kind: "coverage", workspace: "1", user: null })).toBe("coverage/1");
    expect(await key({ kind: "stats", user: "2" })).toBe("stats/2");
    expect(await key({ kind: "tasks", user: "2" })).toBe("tasks/2");
    expect(await key({ kind: "catalog", workspace: "1" })).toBe("catalog/workspace:1");
    expect(await key({ kind: "catalog", workspace: null })).toBe("catalog/company");
  });

  it("is 128 bits of hex for the rest, whatever the order of the people", async () => {
    const key = await spaceKey(calls(["a", "b"]));
    expect(key).toMatch(/^calls\/[0-9a-f]{32}$/);
    expect(await spaceKey(calls(["b", "a", "b"]))).toBe(key);
  });

  it("is a valid record key, and never the same for two specs", async () => {
    const ids = ["1", "", ".", "..", ":", "~", "a:b", "a", "b", "a~3a~b", "a@40", "40@a", "é"];
    ids.push("company", "null", "workspace", "a/b", "a,b", '"', "~~");
    const specs: Spec[] = [{ kind: "catalog", workspace: null }];
    for (const a of ids) {
      specs.push({ kind: "stats", user: a }, { kind: "tasks", user: a });
      specs.push({ kind: "catalog", workspace: a }, { kind: "coverage", workspace: a, user: null });
      for (const readers of ["call", "managers", "managersAndUser", "user"] as const) {
        specs.push({ kind: "scorecards", call: calls(["p"]), readers, user: a });
      }
      for (const b of ids) {
        specs.push({ kind: "coverage", workspace: a, user: b });
        specs.push(calls([b], true, a), calls([b], false, a));
        specs.push({ kind: "coachings", workspace: a, people: [b] });
        if (a < b) specs.push(calls([a, b]), { kind: "coachings", workspace: "w", people: [a, b] });
      }
    }
    for (const readers of ["call", "managers", "managersAndUser", "user"] as const) {
      for (const c of [calls(["p"]), calls(["p"], true), calls([]), calls(["p"], false, "2")]) {
        specs.push({ kind: "scorecards", call: c, readers });
      }
    }
    const distinct = new Set(specs.map((s) => JSON.stringify(s)));
    const keys = await Promise.all([...distinct].map((s) => spaceKey(JSON.parse(s) as Spec)));
    expect(new Set(keys).size).toBe(distinct.size);
    for (const key of keys) {
      const skey = key.slice(key.indexOf("/") + 1);
      expect(skey).toMatch(/^[A-Za-z0-9._~:-]{1,512}$/);
      expect([".", ".."]).not.toContain(skey);
    }
  });
});

describe("desiredReaders", () => {
  const users = async (spec: Spec, r = rules) => (await desiredReaders(r, spec)).users;
  const scorecard = (
    c: CallsSpec,
    readers: Extract<Spec, { kind: "scorecards" }>["readers"],
    user?: string,
  ): Spec => ({ kind: "scorecards", call: c, readers, user });

  it("of coverage are those who may see the user's calls", async () => {
    const coverage = (user: string | null): Spec => ({ kind: "coverage", workspace: "1", user });
    expect(await users(coverage("r1"))).toEqual(["all", "m1", "r1", "vp"]);
    expect(await users(coverage(null))).toEqual(["all"]);
  });

  it("of a call are its people's coverage, or nobody in particular's", async () => {
    expect(await desiredReaders(rules, calls(["r1", "r2"]))).toEqual({
      users: [],
      through: ["coverage/1:r1", "coverage/1:r2"],
    });
    expect(await desiredReaders(rules, calls([]))).toEqual({ users: [], through: ["coverage/1"] });
  });

  it("of a private call are its people who read their own, and no more", async () => {
    expect(await desiredReaders(rules, calls(["gone", "none", "r1", "unlisted"], true))).toEqual({
      users: ["r1"],
      through: [],
    });
    expect(await desiredReaders(rules, calls([], true))).toEqual({ users: [], through: [] });
  });

  it("of a scorecard every reader sees are the call's", async () => {
    for (const c of [calls(["r1"]), calls([]), calls(["r1", "none"], true)]) {
      expect(await desiredReaders(rules, scorecard(c, "call"))).toEqual(
        await desiredReaders(rules, c),
      );
      expect(coverageOf(scorecard(c, "call"))).toEqual(coverageOf(c));
    }
  });

  it("of any other scorecard are those named who read the call", async () => {
    const open = calls(["r1"]);
    expect(await desiredReaders(rules, scorecard(open, "managers", "r1"))).toEqual({
      users: ["m1", "vp"],
      through: [],
    });
    expect(await users(scorecard(open, "managersAndUser", "r1"))).toEqual(["m1", "r1", "vp"]);
    expect(await users(scorecard(open, "user", "all"))).toEqual(["all"]);
    expect(await users(scorecard(open, "user", "r2"))).toEqual([]);
    expect(await users(scorecard(calls([]), "user", "all"))).toEqual(["all"]);
    expect(await users(scorecard(calls([]), "user", "r1"))).toEqual([]);
    const closed = calls(["r1"], true);
    expect(await users(scorecard(closed, "managers", "r1"))).toEqual([]);
    expect(await users(scorecard(closed, "managersAndUser", "r1"))).toEqual(["r1"]);
    expect(await users(scorecard(closed, "user", "all"))).toEqual([]);
    for (const readers of ["managers", "managersAndUser", "user"] as const) {
      expect(await users(scorecard(open, readers))).toEqual([]);
    }
  });

  it("of statistics cover the user in every workspace", async () => {
    // all, m1 and vp cover r1 in 1, but nobody else does in 2.
    expect(await users({ kind: "stats", user: "r1" })).toEqual(["r1"]);
    expect(await users({ kind: "stats", user: "r2" })).toEqual(["all", "m1", "r2", "vp"]);
  });

  it("of statistics of someone with no profile are nobody", async () => {
    expect(rules.workspacesOf("unlisted")).toEqual([]);
    expect(await users({ kind: "stats", user: "unlisted" })).toEqual([]);
  });

  it("of coaching cover everyone in it", async () => {
    const coachings = (people: string[]): Spec => ({ kind: "coachings", workspace: "1", people });
    expect(await users(coachings(["m1", "r1"]))).toEqual(["all", "m1", "vp"]);
    expect(await users(coachings(["r1", "r2", "vp"]))).toEqual(["all", "vp"]);
    expect(await users(coachings([]))).toEqual([]);
  });

  it("of tasks are the user, if active", async () => {
    expect(await users({ kind: "tasks", user: "r1" })).toEqual(["r1"]);
    expect(await users({ kind: "tasks", user: "gone" })).toEqual([]);
    expect(await users({ kind: "tasks", user: "nobody" })).toEqual([]);
  });

  it("of a catalog are active users with a profile there, or anywhere", async () => {
    const catalog = (workspace: string | null): Spec => ({ kind: "catalog", workspace });
    expect(await users(catalog("1"))).toEqual(["all", "m1", "none", "r1", "r2", "vp"]);
    expect(await users(catalog("2"))).toEqual(["m1", "r1"]);
    expect(await users(catalog("3"))).toEqual([]);
    expect(await users(catalog(null))).toEqual(["all", "m1", "none", "r1", "r2", "vp"]);
  });
});

describe("batches", () => {
  it("splits by count and by size, and sends an item too large alone", () => {
    expect(batches([1, 2, 3], 2)).toEqual([[1, 2], [3]]);
    const size = (n: number) => n * 1_000_000;
    expect(batches([1, 3, 1, 9, 1], 10, size)).toEqual([[1, 3], [1], [9], [1]]);
    expect(batches([])).toEqual([]);
  });
});

describe("placeAll", () => {
  it("leaves the old space before it writes the new one", async () => {
    const t = setup();
    await t.place(call("c", calls(["r1"])));
    const [old, next] = [await t.uri(calls(["r1"])), await t.uri(calls(["r1"], true))];
    t.pear.calls.length = 0;
    await t.place(call("c", calls(["r1"], true)));
    expect(t.pear.calls.map((c) => [c.method, c.space])).toEqual([
      ["deleteRecords", old],
      ["createRelationSpace", undefined],
      ["putRecords", next],
      ["deleteSpace", old],
    ]);
    expect(t.copies("c")).toEqual([next]);
  });

  it("takes every moved record out before it writes any", async () => {
    const t = setup();
    await t.place(call("a", calls(["r1"])), call("b", calls(["r2"])));
    t.pear.calls.length = 0;
    await t.place(call("a", calls(["r1"], true)), call("b", calls(["r2"], true)));
    const moves = t.pear.calls.map((c) => c.method).filter((m) => /Records$/.test(m));
    expect(moves).toEqual(["deleteRecords", "deleteRecords", "putRecords", "putRecords"]);
  });

  it("finds and clears a copy left by a crash after the write", async () => {
    const t = setup();
    t.setHook((when, what) => {
      if (when === "after" && what === "putRecords") throw new Error("crash");
    });
    await expect(t.place(call("c", calls(["r1"])))).rejects.toThrow("crash");
    t.setHook(() => {});
    expect(t.copies("c")).toEqual([await t.uri(calls(["r1"]))]);
    await t.place(call("c", calls(["r2"])));
    expect(t.copies("c")).toEqual([await t.uri(calls(["r2"]))]);
  });

  it("does not write an unchanged record again", async () => {
    const t = setup();
    const value = { id: "c", metaData: { title: "x" } };
    await t.place(call("c", calls(["r1"]), value));
    t.pear.calls.length = 0;
    await t.place(call("c", calls(["r1"]), value));
    expect(t.pear.calls).toEqual([]);
    await t.place(call("c", calls(["r1"]), { ...value, extra: 1 }));
    expect(t.pear.calls.map((c) => c.method)).toEqual(["putRecords"]);
  });

  it("creates a call's coverage spaces before the call's space is applied", async () => {
    const t = setup();
    await t.place(call("c", calls(["r1", "r2"])), call("d", calls([])));
    const kinds = t.store.toApply(100).map((key) => key.split("/")[0]);
    expect(kinds).toEqual(["coverage", "coverage", "coverage", "calls", "calls"]);
    // One at a time: whichever is applied first, what it reads through is there.
    while (t.store.toApply(1).length > 0) await t.apply(1);
    expect(t.h.violations).toEqual([]);
    expect(t.pear.spaceKeys(`${NS}.coverage`)).toEqual(["1", "1:r1", "1:r2"]);
    expect(t.pear.effectiveReaders(await t.uri(calls(["r1", "r2"])))).toEqual(
      ["all", "m1", "r1", "r2", "vp"].map(did),
    );
    expect(t.pear.effectiveReaders(await t.uri(calls([])))).toEqual([did("all")]);
  });

  it("deletes a space with nothing left in it", async () => {
    const t = setup();
    await t.place(call("a", calls(["r1"])), call("b", calls(["r1"])));
    const space = await t.uri(calls(["r1"]));
    await t.place(call("a", calls(["r2"])));
    expect(t.pear.spaces.has(space)).toBe(true);
    await t.place(call("b", calls(["r2"])));
    expect(t.pear.spaces.has(space)).toBe(false);
    expect(t.store.spaces("calls")).toHaveLength(1);
    // The coverage spaces stay, though r1's is read by no space now.
    expect(t.pear.spaceKeys(`${NS}.coverage`)).toEqual(["1:r1", "1:r2"]);
  });

  it("lets nobody read a statistic no one covers in both workspaces", async () => {
    const t = setup();
    const none = new Rules({
      ...PEOPLE,
      profiles: [profile("1", "all", ["all", "r1"]), profile("2", "none", ["r1", "all"])],
    });
    const spec: Spec = { kind: "stats", user: "r1" };
    const item: Placed = { collection: STATS, id: "r1:2026-11", spec, value: { calls: 3 } };
    await placeAll(t.h.context("content"), asyncGongStore(t.store), none, [item]);
    await t.apply();
    const space = await t.uri(spec);
    expect(t.pear.spaces.has(space)).toBe(true);
    expect(t.pear.effectiveReaders(space)).toEqual([]);
    // Kept, for whoever covers r1 later: a month that ended is not read from Gong again.
    expect(t.copies("r1:2026-11", STATS)).toEqual([space]);
  });

  it("writes Gong's values as records, without nulls", async () => {
    const t = setup();
    await t.place(call("c", calls(["r1"]), { id: "c", a: null, b: 0.5, c: [null, { d: null }] }));
    const [record] = t.pear.records(await t.uri(calls(["r1"])), CALL).values();
    expect(record).toEqual({ id: "c", b: "0.5", c: [{}], $type: CALL });
  });

  describe("with a record too large for pear", () => {
    afterEach(() => vi.restoreAllMocks());
    const [old, next] = [calls(["r1"]), calls(["r1"], true)];
    const large = (id: string, spec: Spec) => call(id, spec, { id, text: "x".repeat(1_000_000) });
    const quiet = () => vi.spyOn(console, "warn").mockImplementation(() => {});

    it("writes the rest, and says which it left out", async () => {
      const warn = quiet();
      const t = setup();
      const out = await t.place(large("big", next), call("c", old));
      expect(out).toEqual({ refused: [{ collection: CALL, id: "big" }], held: [] });
      const bytes = JSON.stringify({ id: "big", text: "", $type: CALL }).length + 1_000_000;
      expect(warn.mock.calls).toEqual([
        [expect.any(String), { collection: CALL, id: "big", bytes }],
      ]);
      expect(t.copies("big")).toEqual([]);
      expect(t.store.locations(CALL, ["big"])).toEqual([]);
      expect(t.copies("c")).toEqual([await t.uri(old)]);
      expect(t.pear.spaces.has(await t.uri(next))).toBe(false);
    });

    it("still takes it out of a space it no longer belongs in", async () => {
      quiet();
      const t = setup();
      await t.place(call("c", old));
      await t.place(large("c", next));
      expect(t.copies("c")).toEqual([]);
      expect(t.store.locations(CALL, ["c"])).toEqual([]);
      expect(t.pear.spaces.has(await t.uri(old))).toBe(false);
    });

    it("keeps the copy already in the right space", async () => {
      quiet();
      const t = setup();
      await t.place(call("c", old));
      await t.place(large("c", old));
      expect(t.pear.records(await t.uri(old), CALL).get("c")).toEqual({ id: "c", $type: CALL });
    });

    it("removes a copy that may or may not be what was last written", async () => {
      quiet();
      const t = setup();
      await t.place(call("c", old), call("d", old));
      t.store.willWrite([{ collection: CALL, id: "c", key: await spaceKey(old), rkey: "c" }]);
      const out = await t.place(large("c", old));
      expect(out.refused.map((r) => r.id)).toEqual(["c"]);
      expect(t.copies("c")).toEqual([]);
      expect(t.store.locations(CALL, ["c", "d"]).map((l) => l.id)).toEqual(["d"]);
    });

    it("counts bytes, up to exactly a million", async () => {
      quiet();
      const t = setup();
      const empty = JSON.stringify({ text: "", $type: CALL }).length;
      const fits = "é".repeat((1_000_000 - empty) / 2) + "x".repeat(empty % 2);
      const out = await t.place(
        call("fits", old, { text: fits }),
        call("over", old, { text: `${fits}x` }),
      );
      expect(out.refused.map((r) => r.id)).toEqual(["over"]);
      expect(t.copies("fits")).toHaveLength(1);
    });
  });

  describe("with a record that pear refuses", () => {
    let warn: ReturnType<typeof vi.spyOn>;
    beforeEach(() => (warn = vi.spyOn(console, "warn").mockImplementation(() => {})));
    afterEach(() => vi.restoreAllMocks());
    const [x, y] = [calls(["r1"], true), calls(["r2"], true)];
    const v2 = (id: string, spec = x) => call(id, spec, { id, v: 2 });
    const ids = ["a", "b", "c"];

    async function three() {
      const t = setup();
      await t.place(...ids.map((id) => call(id, x)));
      await t.apply();
      t.pear.calls.length = 0;
      const written = async () => {
        const records = [...t.pear.records(await t.uri(x), CALL).values()] as any[];
        return records.filter((r) => r.v === 2).map((r) => r.id);
      };
      return { ...t, written };
    }

    it("writes the others, takes out its copy, and says which", async () => {
      const t = await three();
      t.bad.add("b");
      const out = await t.place(...ids.map((id) => v2(id)));
      expect(out).toEqual({ refused: [{ collection: CALL, id: "b" }], held: [] });
      expect(await t.written()).toEqual(["a", "c"]);
      expect(t.copies("b")).toEqual([]);
      expect(t.store.locations(CALL, ids).map((l) => l.id)).toEqual(["a", "c"]);
      // What the record says is not for the log.
      expect(warn.mock.calls).toEqual([
        [expect.any(String), { collection: CALL, key: await spaceKey(x), rkey: "b" }],
      ]);
      expect((await t.place(...ids.map((id) => v2(id)))).refused).toHaveLength(1);
      expect(t.store.locations(CALL, ids)).toHaveLength(2);
    });

    it("leaves one sent alone out too, and no space for it", async () => {
      const t = setup();
      t.bad.add("a");
      expect((await t.place(call("a", x))).refused).toEqual([{ collection: CALL, id: "a" }]);
      expect(t.pear.spaces.has(await t.uri(x))).toBe(false);
      expect(t.store.locations(CALL, ["a"])).toEqual([]);
    });

    it("goes on where it is all there is in its space", async () => {
      const t = await three();
      t.bad.add("d");
      expect((await t.place(v2("d", y), v2("a"))).refused.map((r) => r.id)).toEqual(["d"]);
      expect(await t.written()).toEqual(["a"]);
    });

    it("fails, and deletes nothing, if all were refused, in whichever space", async () => {
      const t = await three();
      for (const id of ["a", "b", "d"]) t.bad.add(id);
      await expect(t.place(v2("a"), v2("b"), v2("d", y))).rejects.toThrow("InvalidRequest: bad");
      expect(t.pear.calls.map((c) => c.method)).not.toContain("deleteRecords");
      for (const id of ids) expect(t.copies(id)).toHaveLength(1);
    });

    it("leaves several out again that are all it sends once the others are there", async () => {
      const t = await three();
      t.bad.add("b").add("c");
      const items = ids.map((id) => v2(id));
      const refused = ["b", "c"].map((id) => ({ collection: CALL, id }));
      expect((await t.place(...items)).refused).toEqual(refused);
      expect((await t.place(...items)).refused).toEqual(refused);
      // Of one that was written since, it is not known any more.
      t.bad.clear();
      await t.place(...items);
      expect(await t.written()).toEqual(ids);
      t.bad.add("b").add("c");
      const changed = ["b", "c"].map((id) => call(id, x, { id, v: 3 }));
      await expect(t.place(...changed)).rejects.toThrow("InvalidRequest: bad");
    });

    it("knows them also after a crash at any later point", async () => {
      for (const at of ["wrote", "deleteRecords", "deleted"]) {
        const t = await three();
        t.bad.add("b").add("c");
        t.setHook((when, what) => {
          if (when === "after" && what === at) throw new Error("crash");
        });
        const items = ids.map((id) => v2(id));
        await expect(t.place(...items)).rejects.toThrow("crash");
        t.setHook(() => {});
        expect((await t.place(...items)).refused, at).toHaveLength(2);
        for (const id of ["b", "c"]) expect(t.copies(id), at).toEqual([]);
      }
    });

    it("tries nothing one by one that failed in another way", async () => {
      const t = await three();
      let puts = 0;
      t.setHook((when, what) => {
        if (when !== "before" || what !== "putRecords") return;
        puts++;
        throw new PearError(400, "InvalidSwap");
      });
      await expect(t.place(...ids.map((id) => v2(id)))).rejects.toThrow("InvalidSwap");
      expect(puts).toBe(1);
    });

    it("takes the copy out in the next run after a crash before its deletion", async () => {
      const t = await three();
      t.bad.add("b");
      t.setHook((when, what) => {
        if (when === "before" && what === "deleteRecords") throw new Error("crash");
      });
      await expect(t.place(...ids.map((id) => v2(id)))).rejects.toThrow("crash");
      expect(t.copies("b")).toHaveLength(1);
      t.setHook(() => {});
      expect((await t.place(...ids.map((id) => v2(id)))).refused.map((r) => r.id)).toEqual(["b"]);
      expect(t.copies("b")).toEqual([]);
      expect(await t.written()).toEqual(["a", "c"]);
    });

    it("writes nothing more once someone may read the space who should not", async () => {
      const t = await three();
      t.bad.add("a");
      let puts = 0;
      t.setHook((when, what) => {
        // After the batch, and a alone.
        if (when !== "before" || what !== "willWrite" || puts++ !== 2) return;
        const { r1: _, ...others } = t.h.state.identities();
        t.h.state.setIdentities(others);
      });
      const out = await t.place(...ids.map((id) => v2(id)));
      expect(out.held.map((r) => r.id)).toEqual(["b", "c"]);
      expect(await t.written()).toEqual([]);
    });
  });

  it("writes to a space someone else deleted once it was made again", async () => {
    const t = setup();
    const spec = calls(["r1"]);
    const items = [call("a", spec), call("b", spec)];
    await t.place(...items);
    await t.apply();
    const space = await t.uri(spec);
    await t.pear.deleteSpace(space);

    const changed = [call("a", spec, { id: "a", v: 2 }), items[1]!];
    await expect(t.place(...changed)).rejects.toThrow("SpaceNotFound");
    // Until pear has its readers, for all the store can tell it has older ones.
    const held = ["a", "b"].map((id) => ({ collection: CALL, id }));
    expect(await t.place(...changed)).toEqual({ refused: [], held });
    expect(t.pear.spaces.has(space)).toBe(false);
    await t.make();
    expect(await t.place(...changed)).toEqual({ refused: [], held });
    expect(t.store.toApply(10)).toEqual([await spaceKey(spec)]);
    await t.apply();
    await t.place(...changed);
    // b too, though it did not change: it went with the space.
    expect([...t.pear.records(space, CALL).keys()].sort()).toEqual(["a", "b"]);
    expect(t.pear.effectiveReaders(space)).toEqual(["all", "m1", "r1", "vp"].map(did));
    expect(t.h.violations).toEqual([]);
  });

  it("still owes the readers of a live space whose write was refused as missing", async () => {
    const t = setup();
    const spec = calls(["r1"], true);
    await t.place(call("a", spec), call("b", spec));
    const [key, uri] = [await spaceKey(spec), await t.uri(spec)];
    const space = t.pear.spaces.get(uri)!;
    t.pear.spaces.delete(uri);
    const changed = [call("a", spec, { id: "a", v: 2 }), call("b", spec)];
    await expect(t.place(...changed)).rejects.toThrow("SpaceNotFound");
    expect(t.store.toApply(10)).toEqual([key]);

    t.pear.spaces.set(uri, space);
    await t.make();
    // It was there all along, so for all the store can tell it has readers.
    expect(waiting(t.store)).toBe(true);
    await t.apply();
    expect(waiting(t.store)).toBe(false);
    expect(t.pear.effectiveReaders(uri)).toEqual([did("r1")]);
    await t.place(...changed);
    expect(t.pear.records(uri, CALL).get("a")).toMatchObject({ v: 2 });
  });

  it("writes nothing into a space read through one that is missing", async () => {
    const t = setup();
    const spec = calls(["r1"]);
    await t.place(call("c", spec));
    await t.apply();
    const [cover] = coverageOf(spec);
    await t.pear.deleteSpace(await t.uri(cover!));
    expect(t.pear.effectiveReaders(await t.uri(spec))).toEqual([]);

    t.store.markMissing(await spaceKey(cover!));
    const added = [call("c", spec), call("d", spec)];
    expect((await t.place(...added)).held.map((r) => r.id)).toEqual(["d"]);
    await t.make();
    expect(t.store.toApply(10)).toEqual([await spaceKey(cover!)]);
    await t.apply();
    expect(t.pear.effectiveReaders(await t.uri(spec))).toEqual(["all", "m1", "r1", "vp"].map(did));
    await t.place(...added);
    expect(t.copies("d")).toEqual([await t.uri(spec)]);
    expect(t.h.violations).toEqual([]);
  });

  it("moves a record whose key changes in the same space", async () => {
    const t = setup();
    const spec = calls(["r1"]);
    await t.place({ ...call("c", spec), rkey: "old" });
    await t.place({ ...call("c", spec), rkey: "new" });
    expect([...t.pear.records(await t.uri(spec), CALL).keys()]).toEqual(["new"]);
  });

  it("places a record given twice as given last", async () => {
    const t = setup();
    await t.place(call("c", calls(["r1"])), call("c", calls(["r1"], true)));
    expect(t.copies("c")).toEqual([await t.uri(calls(["r1"], true))]);
  });

  it("keeps readers when two records swap spaces", async () => {
    const t = setup();
    const [x, y] = [calls(["r1"]), calls(["r2"])];
    await t.place(call("a", x), call("b", y));
    await t.apply();
    await t.place(call("a", y), call("b", x));
    expect(t.pear.effectiveReaders(await t.uri(x))).toEqual(["all", "m1", "r1", "vp"].map(did));
    expect(t.copies("a")).toEqual([await t.uri(y)]);
    expect(t.copies("b")).toEqual([await t.uri(x)]);
  });

  it("goes on with the other spaces when pear lacks some, then says which", async () => {
    const t = setup();
    const specs = ["r1", "r2", "m1"].map((id) => calls([id], true));
    const items = (v: number) => specs.map((spec, i) => call(`c${i}`, spec, { v }));
    await t.place(...items(1));
    await t.apply();
    const uris = await Promise.all(specs.map(t.uri));
    for (const uri of uris.slice(0, 2)) t.pear.spaces.delete(uri);
    const err = await t.place(...items(2)).catch((e) => e);
    expect(err).toBeInstanceOf(SpacesMissing);
    const lost = await Promise.all(specs.slice(0, 2).map(spaceKey));
    expect(err.keys.sort()).toEqual(lost.sort());
    expect(t.store.missingSpaces().map((s) => s.key)).toEqual(lost);
    expect(t.pear.records(uris[2]!, CALL).get("c2")).toMatchObject({ v: 2 });
    // Known to be written, the others not.
    const hashes = t.store.locations(CALL, ["c0", "c1", "c2"]).map((l) => l.hash);
    expect(hashes).toEqual([null, null, expect.any(String)]);
  });

  it("writes all of a space again that goes missing between two batches", async () => {
    const t = setup();
    const spec = calls(["r1"], true);
    const items = Array.from({ length: 450 }, (_, i) => call(`c${i}`, spec));
    let puts = 0;
    const uri = await t.uri(spec);
    t.setHook((when, what) => {
      if (when === "before" && what === "putRecords" && ++puts === 2) t.pear.spaces.delete(uri);
    });
    await expect(t.place(...items)).rejects.toThrow("SpaceNotFound");
    expect(puts).toBe(2);
    await t.make();
    await t.apply();
    await t.place(...items);
    expect(t.pear.records(uri, CALL).size).toBe(450);
  });

  it("places more than one call to the store carries", async () => {
    const t = setup();
    const items = Array.from({ length: 1200 }, (_, i) => call(`c${i}`, calls(["r1"])));
    await t.place(...items);
    expect(t.pear.records(await t.uri(calls(["r1"])), CALL).size).toBe(1200);
    await t.remove(...items.map((i) => i.id));
    expect(t.pear.spaceKeys(`${NS}.calls`)).toEqual([]);
  });

  it("removes records with their spaces, and nothing else", async () => {
    const t = setup();
    await t.place(call("a", calls(["r1"])), call("b", calls(["r2"])));
    await t.remove("a", "unknown");
    expect(t.copies("a")).toEqual([]);
    expect(t.copies("b")).toEqual([await t.uri(calls(["r2"]))]);
    expect(t.pear.spaces.has(await t.uri(calls(["r1"])))).toBe(false);
    expect(t.store.locations(CALL, ["a", "b"]).map((l) => l.id)).toEqual(["b"]);
  });
});

describe("a crash at any call", () => {
  const open = calls(["r1"]);
  const shared = calls(["r1", "r2"]);
  const closed = calls(["r1"], true);
  /** b alone empties a space; c only changes; d is new; e stays. */
  const before = [
    call("a", open),
    call("b", shared),
    call("c", closed, { id: "c", v: 1 }),
    call("e", open),
  ];
  const after = [
    call("a", closed),
    call("b", closed),
    call("c", closed, { id: "c", v: 2 }),
    call("d", shared),
    call("e", open),
  ];
  const removed = async (t: ReturnType<typeof setup>) => t.remove("a", "b", "c", "d", "e");

  /** What is done after the crash: the same, back to the start, elsewhere, or removal. */
  const retries: [string, Placed[] | undefined][] = [
    ["the same placement", after],
    ["the placement before", before],
    ["another placement", after.map((i) => ({ ...i, spec: calls(["r2"], true) }))],
    ["removal", undefined],
  ];
  const attempts: [string, (t: ReturnType<typeof setup>) => Promise<unknown>][] = [
    ["a placement", (t) => t.place(...after)],
    ["a removal", removed],
  ];
  const cases = attempts.flatMap(([a, run]) => retries.map(([r, items]) => ({ a, run, r, items })));

  it.each(cases)("in $a leaves no copy behind, then $r", async ({ run, items }) => {
    let points = 0;
    for (let failAt = 1; ; failAt++) {
      const t = setup();
      await t.place(...before);
      await t.apply();
      const uris = new Map<string, SpaceUri[]>();
      for (const item of [...before, ...after]) {
        uris.set(item.id, [...(uris.get(item.id) ?? []), await t.uri(item.spec)]);
      }
      const leaving = ["a", "b"].map((id) => [id, uris.get(id)![0]!] as const);

      let calls = 0;
      let failed = "";
      const check = (what: string) => {
        const twice = [..."abcde"].filter((id) => t.copies(id).length > 1);
        expect(twice, `in two spaces around ${what}`).toEqual([]);
      };
      t.setHook((when, what) => {
        check(what);
        if (when === "before" && what === "putRecords") {
          const left = leaving.filter(([id, old]) => t.copies(id).includes(old));
          expect(left, "still in the old space as writing begins").toEqual([]);
        }
        // A crash before each call, and one right after it.
        if (++calls === failAt) {
          failed = `${when} ${what}`;
          throw new Error("crash");
        }
      });
      const outcome = await run(t).then(
        () => undefined,
        (err: Error) => err,
      );
      if (!failed) {
        expect(outcome).toBeUndefined();
        break;
      }
      expect(outcome?.message).toBe("crash");
      points++;
      // What access work applies meanwhile finds every space it needs.
      await t.apply().catch((err: { error?: string }) => {
        expect(err.error, failed).toBe("SpaceNotFound");
      });

      const targets = new Map<string, SpaceUri>();
      for (const item of items ?? []) targets.set(item.id, await t.uri(item.spec));
      t.setHook((when, what) => {
        check(what);
        if (when === "before" && what === "putRecords") {
          const left = [...targets].filter(([id, uri]) => t.copies(id).some((at) => at !== uri));
          expect(left, `still elsewhere as writing begins, crashed ${failed}`).toEqual([]);
        }
      });
      if (items) await t.place(...items);
      else await removed(t);
      await t.apply();

      // Each record is in its space alone, with its new value and that space's readers.
      for (const item of items ?? []) {
        const uri = await t.uri(item.spec);
        expect(t.copies(item.id), `${item.id}, crashed ${failed}`).toEqual([uri]);
        expect(t.pear.records(uri, CALL).get(item.id), failed).toEqual({
          ...(item.value as object),
          $type: CALL,
        });
        const want = await desiredReaders(rules, item.spec);
        const through = want.through.flatMap((k) =>
          t.pear.effectiveReaders(spaceOf(t.h.group, k)),
        );
        expect(t.pear.effectiveReaders(uri), failed).toEqual(
          [...new Set([...want.users.map(did), ...through])].sort(),
        );
      }
      const given = new Set((items ?? []).map((i) => i.id));
      for (const id of "abcde") {
        const kept = t.copies(id);
        if (!given.has(id) && !items) expect(kept, `${id}, crashed ${failed}`).toEqual([]);
        expect(kept.length, `${id}, crashed ${failed}`).toBeLessThan(2);
      }
      // No space is left without a record, and the store knows exactly those there are.
      const inPear = [...t.pear.spaces].filter(([, s]) => s.type === `${NS}.calls`);
      const known = t.store.spaces("calls").map((s) => spaceOf(t.h.group, s.key));
      expect(inPear.filter(([, s]) => s.records.size === 0)).toEqual([]);
      expect(inPear.map(([u]) => u).sort(), failed).toEqual(known.sort());
      expect(t.h.violations, failed).toEqual([]);
    }
    expect(points).toBeGreaterThan(20);
  });
});
