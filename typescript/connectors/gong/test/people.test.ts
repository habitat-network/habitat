import { afterEach, describe, expect, it, vi } from "vitest";

import {
  MEMBER_EMAIL_COLLECTION,
  METADATA_SPACE_TYPE,
  PearError,
  RateLimited,
  type AccessPear,
  type Connector,
  type Did,
  type GroupContext,
  type Lane,
} from "@habitat-network/connector-sdk";
import { Harness, memorySql } from "@habitat-network/connector-testkit";

import { Rules } from "../src/access.ts";
import { createGongConnector, identitiesSet, type GongBody } from "../src/handlers.ts";
import { PASSES } from "../src/schedule.ts";
import {
  desiredReaders,
  IS_MEMBERSPACE,
  placeAll,
  removeAll,
  spaceKey,
  spaceOf,
  type CallsSpec,
  type Spec,
} from "../src/spaces.ts";
import { asyncGongStore, callStore, GongStore, storeVia } from "../src/store.ts";
import { FakeGong } from "../src/testing/fake-gong.ts";
import { waiting, watchPuts } from "./stale.ts";

const NS = "network.habitat.connector.gong";
const CALL = `${NS}.call`;
const did = (user: string) => `did:plc:${user}` as Did;
const dids = (...users: string[]) => users.map(did);
const access = (permissionLevel: string) => ({ permissionLevel, teamLeadIds: [] });
const levels = (level: string) => ({
  callsAccess: access(level),
  coachingAccess: access(level),
  insightsAccess: access(level),
});
const USERS = "/v2/permission-profile/users";
const MINUTE = 60_000;

/**
 * vp over m1 over r1 and r2; m2 reports to nobody; "all" sees everything. All have a profile in
 * Main ("W1"); r1 has one in "W2" too.
 */
function company() {
  const gong = new FakeGong();
  gong.workspaces.length = 0;
  gong.addWorkspace({ id: "W1", name: "Main" });
  gong.addWorkspace({ id: "W2", name: "West" });
  const user = (id: string, managerId?: string) =>
    gong.addUser({ id, emailAddress: `${id}@example.com`, managerId });
  user("vp");
  user("m1", "vp");
  user("m2");
  user("r1", "m1");
  user("r2", "m1");
  user("all");
  gong.addProfile({ id: "P1", ...levels("report-to-them"), userIds: ["vp", "m1", "m2"] });
  gong.addProfile({ id: "P2", ...levels("own"), userIds: ["r1", "r2"] });
  gong.addProfile({ id: "P3", ...levels("all"), userIds: ["all"] });
  gong.addProfile({ id: "P4", ...levels("own"), workspaceId: "W2", userIds: ["r1"] });
  return gong;
}

interface Order {
  shuffle?: boolean;
  seed?: number;
}

const harnesses: Harness<GongBody>[] = [];
afterEach(() => {
  for (const h of harnesses.splice(0)) expect(h.violations).toEqual([]);
});

function setup(order: Order = {}, gong = company()) {
  const sql = memorySql();
  let now = Date.parse("2026-12-20T12:00:00Z");
  /** Runs before each request, and may answer it. */
  let onRequest: (path: string) => Response | void = () => {};
  /** Runs before each of the connector's store calls. */
  let onStore: (method: string, args: unknown[]) => void = () => {};
  const base = gong.source();
  const asyncStore = storeVia(async (method, args) => {
    onStore(method, args);
    return callStore(store, method, structuredClone(args));
  });
  /** Makes each of the connector's pear calls. */
  type OnPear = (method: string, args: unknown[], run: () => Promise<unknown>) => Promise<unknown>;
  let onPear: OnPear = (_, __, run) => run();
  const hooked = <L extends Lane>(ctx: GroupContext<L>): GroupContext<L> => {
    const wrap = ([name, f]: [string, unknown]) => [
      name,
      (...args: unknown[]) =>
        onPear(name, args, () => (f as (...a: unknown[]) => Promise<unknown>)(...args)),
    ];
    const pear = Object.fromEntries(Object.entries(ctx.pear).map(wrap));
    return { ...ctx, pear: pear as unknown as GroupContext<L>["pear"] };
  };
  const inner = createGongConnector({
    store: () => asyncStore,
    now: () => now,
    sleep: async (ms) => void (now += ms),
    // The passes over calls have their own tests.
    passes: PASSES.filter((p) => p.name === "people"),
  });
  const connector: Connector<GongBody> = {
    handleContent: (ctx, body) => inner.handleContent(hooked(ctx), body),
    handleAccess: (ctx, body) => inner.handleAccess(hooked(ctx), body),
  };
  const h = new Harness<GongBody>(connector, {
    ...order,
    sql,
    now: () => now,
    group: "did:plc:group",
    // A failure stays one: each test says when to try again.
    maxAttempts: 1,
    source: async (path, init) => onRequest(path) ?? base(path, init),
  });
  harnesses.push(h);
  const store = new GongStore(sql, h.state, () => now);
  watchPuts(h, store);
  h.state.setIdentities(Object.fromEntries(gong.users.map(({ id }) => [id, did(id)])));

  const readers = async (spec: Spec) =>
    h.pear.effectiveReaders(spaceOf(h.group, await spaceKey(spec)));
  return {
    gong,
    h,
    store,
    connector,
    readers,
    onRequest: (f: typeof onRequest) => (onRequest = f),
    onStore: (f: typeof onStore) => (onStore = f),
    onPear: (f: OnPear) => (onPear = f),
    uri: async (spec: Spec) => spaceOf(h.group, await spaceKey(spec)),
    user: (id: string) => gong.users.find((u) => u.id === id)!,
    profile: (id: string) => gong.profiles.find((p) => p.id === id)!,
    wait: (ms: number) => (now += ms),
    /** Why the last users pass failed, if it did. */
    error: () => store.status().passes.find((p) => p.name === "people")?.error,
    /** Runs a tick, with a users pass, and all it queues. */
    async tick() {
      h.enqueue("content", { t: "tick", now: ["people"] });
      await h.drain();
    },
    /** A tick whose queued work is lost. */
    async crashedTick() {
      await connector
        .handleContent(h.context("content"), { t: "tick", now: ["people"] })
        .catch(() => {});
      h.queues.access.length = 0;
    },
    /** Puts a record in each space, and applies its readers. */
    async place(...specs: Spec[]) {
      const items = await Promise.all(
        specs.map(async (spec) => {
          const id = (await spaceKey(spec)).replace("/", ":");
          return { collection: CALL, id, spec, value: { id } };
        }),
      );
      const rules = new Rules(store.people()!);
      await placeAll(h.context("content"), asyncGongStore(store), rules, items);
      h.enqueue("access", { t: "apply", keys: store.toApply(1000) });
      await h.drain();
    },
    /** Every space's readers in pear are what the people give it; error: the last pass's. */
    async expectApplied(error?: string) {
      expect(h.failures).toEqual([]);
      expect(store.status().passes.map((p) => p.error)).toEqual([error]);
      expect(store.toApply(1000)).toEqual([]);
      expect(waiting(store)).toBe(false);
      const rules = new Rules(store.people()!);
      for (const kind of Object.keys(IS_MEMBERSPACE) as Spec["kind"][]) {
        for (const { key, spec } of store.spaces(kind)) {
          const want = await desiredReaders(rules, spec);
          const through = want.through.flatMap((k) =>
            h.pear.effectiveReaders(spaceOf(h.group, k)),
          );
          const all = [...new Set([...dids(...want.users), ...through])].sort();
          expect(h.pear.effectiveReaders(spaceOf(h.group, key)), key).toEqual(all);
        }
      }
    },
  };
}

const calls = (people: string[], isPrivate = false): CallsSpec => ({
  kind: "calls",
  workspace: "W1",
  private: isPrivate,
  people,
});
const stats = (user: string): Spec => ({ kind: "stats", user });
const coverage = (user: string): Spec => ({ kind: "coverage", workspace: "W1", user });
const EVERY_KIND: Spec[] = [
  calls(["r1"]),
  calls(["r1", "r2"], true),
  { kind: "scorecards", call: calls(["r1"]), readers: "call" },
  { kind: "scorecards", call: calls(["r1", "r2"], true), readers: "call" },
  { kind: "scorecards", call: calls(["r1"]), readers: "managers", user: "r1" },
  stats("r2"),
  { kind: "coachings", workspace: "W1", people: ["m1", "r1", "r2"] },
  { kind: "tasks", user: "r1" },
  { kind: "catalog", workspace: "W1" },
  { kind: "catalog", workspace: null },
];

const ORDERS: [string, Order][] = [
  ["in order", {}],
  ...[1, 2, 3, 4, 5].map((seed): [string, Order] => [`seed ${seed}`, { shuffle: true, seed }]),
];

describe.each(ORDERS)("readers, %s", (_, order) => {
  it("keeps the last readers when reading profiles fails halfway", async () => {
    const t = setup(order);
    await t.tick();
    await t.place(...EVERY_KIND);
    await t.expectApplied();
    const [before, people] = [await t.readers(calls(["r1"])), t.store.people()];
    expect(before).toEqual(dids("all", "m1", "r1", "vp"));

    for (const profile of t.gong.profiles) Object.assign(profile, levels("none"));
    let reads = 0;
    t.onRequest((path) => {
      if (path.startsWith(USERS) && ++reads === 3) return new Response("{}", { status: 500 });
    });
    await t.tick();
    expect(reads).toBe(3);
    expect(t.error()).toBe(`gong ${USERS}: HTTP 500`);
    expect(t.store.people()).toEqual(people);
    expect(await t.readers(calls(["r1"]))).toEqual(before);
    await t.expectApplied(`gong ${USERS}: HTTP 500`);

    await t.tick();
    expect(await t.readers(calls(["r1"]))).toEqual([]);
    await t.expectApplied();
  });

  it("gives a new manager their reports' calls without moving a call", async () => {
    const t = setup(order);
    await t.tick();
    await t.place(...EVERY_KIND);
    t.h.pear.calls.length = 0;
    t.user("r1").managerId = "m2";
    await t.tick();
    expect(await t.readers(calls(["r1"]))).toEqual(dids("all", "m2", "r1"));
    const methods = t.h.pear.calls.map((c) => c.method);
    expect(methods).not.toContain("putRecords");
    expect(methods).not.toContain("deleteRecords");
    await t.expectApplied();
  });

  it("closes calls to someone whose profile becomes none", async () => {
    const t = setup(order);
    await t.tick();
    await t.place(...EVERY_KIND);
    Object.assign(t.profile("P3"), levels("none"));
    await t.tick();
    expect(await t.readers(calls(["r1"]))).toEqual(dids("m1", "r1", "vp"));
    await t.expectApplied();
  });

  it("closes a private call to an attendee who is deactivated", async () => {
    const t = setup(order);
    await t.tick();
    await t.place(...EVERY_KIND);
    const call = calls(["r1", "r2"], true);
    const scorecard: Spec = { kind: "scorecards", call, readers: "call" };
    expect(await t.readers(call)).toEqual(dids("r1", "r2"));
    t.user("r2").active = false;
    await t.tick();
    expect(await t.readers(call)).toEqual(dids("r1"));
    expect(await t.readers(scorecard)).toEqual(dids("r1"));
    await t.expectApplied();
  });

  it("links active Gong users to members by email, without asking Gong", async () => {
    const t = setup(order);
    t.h.state.setIdentities({});
    t.user("r2").active = false;
    const emails = await t.h.pear.createClosedSpace(METADATA_SPACE_TYPE, "self");
    const record = (user: string, email: string) => ({
      collection: MEMBER_EMAIL_COLLECTION,
      rkey: did(user),
      value: { email },
    });
    await t.h.pear.putRecords(emails, [
      record("r1", "R1@example.com"),
      record("r2", "r2@example.com"),
    ]);
    await t.tick();
    expect(t.h.state.identities()).toEqual({ r1: did("r1") });

    await t.place(...EVERY_KIND);
    expect(await t.readers(calls(["r1"]))).toEqual(dids("r1"));
    await t.h.pear.putRecords(emails, [record("m1", "m1@example.com")]);
    t.gong.requests.length = 0;
    t.h.enqueue("access", { t: "identities.match" });
    await t.h.drain();
    expect(t.h.state.identities()).toEqual({ m1: did("m1"), r1: did("r1") });
    expect(await t.readers(calls(["r1"]))).toEqual(dids("m1", "r1"));
    expect(t.gong.requests).toEqual([]);
    expect(t.h.failures).toEqual([]);
  });

  it("closes spaces to a member who is no longer linked", async () => {
    const t = setup(order);
    await t.tick();
    await t.place(...EVERY_KIND);
    const { m1: _, ...rest } = t.h.state.identities();
    for (const { lane, body } of identitiesSet(rest)) t.h.enqueue(lane, body);
    await t.h.drain();
    expect(await t.readers(calls(["r1"]))).toEqual(dids("all", "r1", "vp"));
    expect(t.store.toApply(10)).toEqual([]);
    expect(t.h.failures).toEqual([]);
  });

  it("applies a changed link whose queued apply was lost", async () => {
    const t = setup(order);
    await t.tick();
    await t.place(...EVERY_KIND);
    const { m1: _, ...rest } = t.h.state.identities();
    const [work] = identitiesSet(rest);
    await t.connector.handleAccess(t.h.context("access"), work!.body);
    t.h.queues.access.length = 0;
    expect(waiting(t.store)).toBe(true);
    t.wait(10 * MINUTE);
    await t.tick();
    expect(await t.readers(calls(["r1"]))).toEqual(dids("all", "r1", "vp"));
    expect(waiting(t.store)).toBe(false);
  });

  it("applies readers a crash left unapplied", async () => {
    const t = setup(order);
    await t.tick();
    await t.place(...EVERY_KIND);
    t.user("r1").managerId = "m2";
    await t.crashedTick();
    expect(await t.readers(calls(["r1"]))).toEqual(dids("all", "m1", "r1", "vp"));
    expect(waiting(t.store)).toBe(true);
    t.wait(10 * MINUTE);
    await t.tick();
    expect(await t.readers(calls(["r1"]))).toEqual(dids("all", "m2", "r1"));
    await t.expectApplied();
  });

  it("ignores an apply for a space deleted meanwhile", async () => {
    const t = setup(order);
    await t.tick();
    await t.place(stats("r2"));
    const key = await spaceKey(stats("r2"));
    t.h.enqueue("access", { t: "apply", keys: [key] });
    const id = key.replace("/", ":");
    await removeAll(t.h.context("content"), asyncGongStore(t.store), CALL, [id]);
    await t.h.drain();
    expect(t.h.failures).toEqual([]);
    expect(t.h.pear.spaces.has(spaceOf(t.h.group, key))).toBe(false);
    await t.expectApplied();
  });

  it("finishes setting readers after a crash, though Gong no longer answers", async () => {
    const t = setup(order);
    await t.tick();
    await t.place(...EVERY_KIND);
    for (const profile of t.gong.profiles) Object.assign(profile, levels("none"));
    let sets = 0;
    t.onStore((method) => {
      if (method === "setReaders" && ++sets === 2) throw new Error("crash");
    });
    await t.crashedTick();
    expect(sets).toBe(2);
    expect(waiting(t.store)).toBe(true);
    expect(t.store.recomputeOwed()).toBe(true);
    expect(await t.readers(stats("r2"))).toEqual(dids("all", "m1", "r2", "vp"));

    t.onRequest(() => new Response("{}", { status: 500 }));
    t.wait(10 * MINUTE);
    await t.tick();
    for (const spec of EVERY_KIND.slice(0, 7)) expect(await t.readers(spec)).toEqual([]);
    await t.expectApplied("gong /v2/users: HTTP 500");
  });

  it("still revokes in a live space that was refused as missing for a while", async () => {
    // Pear answers SpaceNotFound for every space while the group's session is denied.
    for (const spec of [coverage("r1"), stats("r2"), calls(["r1", "r2"], true)]) {
      const t = setup(order);
      await t.tick();
      await t.place(...EVERY_KIND);
      const [uri, before] = [await t.uri(spec), await t.readers(spec)];
      const space = t.h.pear.spaces.get(uri)!;
      const records = space.records.size;
      for (const profile of t.gong.profiles) Object.assign(profile, levels("none"));
      t.h.pear.spaces.delete(uri);
      await t.tick();
      expect(waiting(t.store)).toBe(true);
      expect(t.store.missingSpaces().map((s) => s.key)).toEqual([await spaceKey(spec)]);

      t.h.pear.spaces.set(uri, space);
      expect(await t.readers(spec)).toEqual(before);
      await t.tick();
      expect(await t.readers(spec)).toEqual([]);
      expect(space.records.size).toBe(records);
      expect(t.store.missingSpaces()).toEqual([]);
      await t.expectApplied();
    }
  });

  it("makes a deleted space again, though nothing is placed in it", async () => {
    for (const spec of [coverage("r1"), stats("r2")]) {
      const t = setup(order);
      await t.tick();
      await t.place(...EVERY_KIND);
      const uri = await t.uri(spec);
      const held = [...t.h.pear.spaces.get(uri)!.records.keys()];
      await t.h.pear.deleteSpace(uri);
      Object.assign(t.profile("P3"), levels("none"));
      await t.tick();
      expect(t.h.pear.spaces.has(uri)).toBe(false);
      await t.tick();
      expect(t.h.pear.spaces.has(uri)).toBe(true);
      expect(await t.readers(spec)).not.toContain(did("all"));
      expect(await t.readers(calls(["r1"]))).toEqual(dids("m1", "r1", "vp"));
      await t.expectApplied();
      await t.place(...EVERY_KIND);
      expect([...t.h.pear.spaces.get(uri)!.records.keys()]).toEqual(held);
    }
  });
});

describe("a change of links that reaches many spaces", () => {
  it("restages 1,000 spaces in one send, 25 to a message", async () => {
    const t = setup();
    const users = Array.from({ length: 1000 }, (_, i) => `u${1000 + i}`);
    t.store.addSpaces(
      users.map((u) => ({ key: `stats/${u}`, spec: stats(u), users: ["new"], through: [] })),
    );
    const [work] = identitiesSet({ ...t.h.state.identities(), new: did("new") });
    await t.connector.handleAccess(t.h.context("access"), work!.body);
    expect(t.h.queues.access).toHaveLength(40);
    const keys = t.h.queues.access.flatMap((m) => (m.body as { keys: string[] }).keys);
    expect(keys.sort()).toEqual(users.map((u) => `stats/${u}`));
    // And one for publishing the links.
    expect(t.h.sends).toBe(2);
  });

  it("is not undone by an older one that comes later", async () => {
    vi.useFakeTimers({ toFake: ["Date"], now: 1000 });
    try {
      const t = setup();
      const { m1: _, ...rest } = t.h.state.identities();
      const [older] = identitiesSet({ ...rest, m1: did("m1") });
      vi.setSystemTime(2000);
      const [newer] = identitiesSet(rest);
      for (const work of [newer!, older!]) t.h.enqueue(work.lane, work.body);
      await t.h.drain();
      expect(t.h.state.identities()).toEqual(rest);
    } finally {
      vi.useRealTimers();
    }
  });
});

describe("a space pear refuses to make", () => {
  it("holds up neither the readers of other kinds nor the other spaces", async () => {
    const t = setup();
    await t.tick();
    await t.place(...EVERY_KIND);
    const [refused, other] = [coverage("r1"), stats("r2")];
    const keys = [await spaceKey(refused), await spaceKey(other)];
    for (const key of keys) t.store.markMissing(key);
    await t.h.pear.deleteSpace(await t.uri(refused));
    for (const profile of t.gong.profiles) Object.assign(profile, levels("none"));
    const denied = new PearError(403, "NotAuthorized");
    t.onPear(async (method, args, run) => {
      if (method === "createClosedSpace" && `coverage/${args[1]}` === keys[0]) throw denied;
      return run();
    });
    await t.tick();
    // The users and profiles were read all the same.
    expect(t.h.failures).toEqual([]);
    expect(t.error()).toBeUndefined();
    for (const spec of EVERY_KIND.slice(3, 7)) expect(await t.readers(spec)).toEqual([]);
    expect(t.store.missingSpaces().map((s) => s.key)).toEqual([keys[0]]);
    t.onPear((_, __, run) => run());
    t.wait(60 * MINUTE);
    await t.tick();
    await t.expectApplied();
  });
});

describe("a first apply not known to have ended", () => {
  /** A space with no readers yet, whose first apply is queued. */
  async function fresh() {
    const t = setup();
    await t.tick();
    const id = "stats:r2";
    const item = { collection: CALL, id, spec: stats("r2"), value: { id } };
    const store = asyncGongStore(t.store);
    await placeAll(t.h.context("content"), store, new Rules(t.store.people()!), [item]);
    expect(waiting(t.store)).toBe(false);
    t.h.enqueue("access", { t: "apply", keys: ["stats/r2"] });
    return t;
  }

  it("keeps the store waiting when only saying so failed", async () => {
    const t = await fresh();
    t.onStore((method) => {
      if (method === "applied") throw new Error("crash");
    });
    await t.h.drain();
    expect(await t.readers(stats("r2"))).toEqual(dids("all", "m1", "r2", "vp"));
    expect(waiting(t.store)).toBe(true);
  });

  it("keeps the store waiting when the write failed partway", async () => {
    const t = await fresh();
    t.onPear(async (method, args, run) => {
      if (method !== "setMembers") return run();
      t.h.pear.spaces.get(args[0] as string)!.members.add(did("all"));
      throw new Error("cut off");
    });
    await t.h.drain();
    expect(await t.readers(stats("r2"))).toEqual(dids("all"));
    expect(waiting(t.store)).toBe(true);
  });

  it("keeps the store waiting when the readers change right after they were read", async () => {
    const t = await fresh();
    let read = false;
    const seen: boolean[] = [];
    /** Whatever apply does next, a people pass comes before it. */
    const change = () => {
      if (!read) return;
      read = false;
      t.store.setReaders([{ key: "stats/r2", users: ["r2"], through: [] }]);
      seen.push(waiting(t.store));
    };
    t.onStore((method) => {
      change();
      read = method === "beginApply";
    });
    t.onPear((_, __, run) => {
      change();
      return run();
    });
    await t.h.drain();
    expect(seen).toEqual([true]);
    expect(waiting(t.store)).toBe(true);
  });
});

describe("a user missed while profiles are read", () => {
  it("keeps their statistics closed for one pass, and no longer", async () => {
    const t = setup();
    await t.tick();
    await t.place(stats("r1"));
    // "all" covers r1 in W1, but nobody else does in W2.
    expect(await t.readers(stats("r1"))).toEqual(dids("r1"));
    t.profile("P4").userIds = [];
    await t.tick();
    expect(await t.readers(stats("r1"))).toEqual([]);
    const none = { level: "none", teamLeadIds: [] };
    expect(t.store.people()!.profiles.filter((p) => p.workspace === "W2")).toEqual([
      expect.objectContaining({ id: "P4", userIds: [] }),
      {
        id: "missed",
        workspace: "W2",
        userIds: ["r1"],
        access: { calls: none, coaching: none, insights: none },
      },
    ]);
    await t.tick();
    expect(t.store.people()!.profiles.map((p) => p.id)).toEqual(["P1", "P2", "P3", "P4"]);
    expect(await t.readers(stats("r1"))).toEqual(dids("all", "m1", "r1", "vp"));
    await t.expectApplied();
  });

  it("changes nothing for one found again in the next pass", async () => {
    const t = setup();
    await t.tick();
    await t.place(stats("r1"));
    t.profile("P4").userIds = [];
    await t.tick();
    t.profile("P4").userIds = ["r1"];
    await t.tick();
    expect(t.store.people()!.profiles.map((p) => p.id)).toEqual(["P1", "P2", "P3", "P4"]);
    expect(await t.readers(stats("r1"))).toEqual(dids("r1"));
  });

  it("holds when the workspace itself is no longer listed", async () => {
    const t = setup();
    await t.tick();
    await t.place(stats("r1"));
    t.gong.workspaces.pop();
    await t.tick();
    expect(await t.readers(stats("r1"))).toEqual([]);
  });

  it("does not count one moved to another profile there", async () => {
    const t = setup();
    await t.tick();
    t.profile("P2").userIds = ["r2"];
    t.profile("P1").userIds.push("r1");
    await t.tick();
    expect(t.store.people()!.profiles.map((p) => p.id)).toEqual(["P1", "P2", "P3", "P4"]);
  });
});

describe("a page a profile does not open", () => {
  const accessOf = async (fields: Record<string, unknown>) => {
    const t = setup();
    Object.assign(t.profile("P3"), fields);
    await t.tick();
    const { calls, coaching, insights } = t.store
      .people()!
      .profiles.find((p) => p.id === "P3")!.access;
    return [calls.level, coaching.level, insights.level];
  };

  it.each([
    [{}, ["all", "all", "all"]],
    [{ coaching: false }, ["all", "none", "all"]],
    [{ coaching: undefined }, ["all", "none", "all"]],
    [{ coaching: "true" }, ["all", "none", "all"]],
    [{ teamStats: false }, ["all", "all", "none"]],
    [{ teamStats: undefined }, ["all", "all", "none"]],
    [{ activity: false }, ["all", "all", "none"]],
    [{ activity: undefined }, ["all", "all", "none"]],
    [{ callsAndSearch: false }, ["all", "all", "all"]],
    [{ callsAndSearch: undefined }, ["all", "all", "all"]],
  ])("%j leaves calls, coaching and insights at %j", async (fields, want) => {
    expect(await accessOf(fields)).toEqual(want);
  });

  it("gives no team leads either", async () => {
    const t = setup();
    Object.assign(t.profile("P2"), {
      coaching: false,
      teamStats: false,
      coachingAccess: { permissionLevel: "own", teamLeadIds: ["m1"] },
      insightsAccess: { permissionLevel: "own", teamLeadIds: ["m1"] },
    });
    await t.tick();
    const { access } = t.store.people()!.profiles.find((p) => p.id === "P2")!;
    expect([access.coaching.teamLeadIds, access.insights.teamLeadIds]).toEqual([[], []]);
  });
});

describe("a profile Gong refuses", () => {
  const usersOf = (id: string) => `${USERS}?profileId=${id}`;

  it("is left out when it was deleted since the profiles were listed", async () => {
    const t = setup();
    await t.tick();
    await t.place(calls(["r1"]));
    t.onRequest((path) => {
      const at = t.gong.profiles.findIndex((p) => p.id === "P3");
      if (path === usersOf("P3") && at >= 0) t.gong.profiles.splice(at, 1);
    });
    await t.tick();
    expect(t.error()).toBeUndefined();
    expect(t.store.people()!.profiles.map((p) => p.id)).toEqual(["P1", "P2", "P4", "missed"]);
    expect(await t.readers(calls(["r1"]))).toEqual(dids("m1", "r1", "vp"));
  });

  it("fails the pass when it is still listed and still refused", async () => {
    const t = setup();
    await t.tick();
    const people = t.store.people();
    t.user("r1").managerId = "m2";
    let refused = 0;
    t.onRequest((path) => {
      if (path !== usersOf("P3")) return;
      refused++;
      return new Response(JSON.stringify({ errors: ["Unauthorized"] }), { status: 401 });
    });
    await t.tick();
    expect(refused).toBe(2);
    expect(t.error()).toBe(`gong ${USERS}: HTTP 401 (Unauthorized)`);
    expect(t.store.people()).toEqual(people);
  });

  it("fails the pass at a second one, in whichever workspace", async () => {
    const t = setup();
    await t.tick();
    const people = t.store.people();
    t.onRequest((path) => {
      const at = t.gong.profiles.findIndex((p) => path === usersOf(p.id));
      if (at >= 0 && ["P3", "P4"].includes(t.gong.profiles[at]!.id)) t.gong.profiles.splice(at, 1);
    });
    await t.tick();
    expect(t.error()).toMatch("HTTP 401");
    expect(t.store.people()).toEqual(people);
    await t.tick();
    expect(t.error()).toBeUndefined();
  });

  it("lists the profiles again only for a 401", async () => {
    const t = setup();
    t.onRequest((path) => {
      if (path.startsWith(USERS)) return new Response("{}", { status: 403 });
    });
    await t.tick();
    expect(t.error()).toMatch("HTTP 403");
    expect(t.gong.requests.filter((r) => r.path.includes("all-permission"))).toHaveLength(1);
  });
});

describe("reading people", () => {
  it("reads every page of users, and takes a user not said to be active as inactive", async () => {
    const t = setup();
    t.gong.pageSize = 2;
    Object.assign(t.user("vp"), { active: undefined, managerId: null, emailAddress: null });
    await t.tick();
    const { persons, workspaces } = t.store.people()!;
    expect(persons.map((p) => p.id)).toEqual(["vp", "m1", "m2", "r1", "r2", "all"]);
    expect(persons.slice(0, 2)).toEqual([
      { id: "vp", active: false },
      { id: "m1", email: "m1@example.com", active: true, managerId: "vp" },
    ]);
    expect(workspaces).toEqual(["W1", "W2"]);
  });

  it("keeps the users' names, for the page that links them", async () => {
    const t = setup();
    Object.assign(t.user("vp"), { firstName: " Vera ", lastName: "Price" });
    Object.assign(t.user("m1"), { firstName: null, lastName: "Moss" });
    Object.assign(t.user("m2"), { firstName: "", lastName: " " });
    await t.tick();
    const names = t.store.people()!.persons.map((p) => p.name);
    expect(names).toEqual(["Vera Price", "Moss", undefined, undefined, undefined, undefined]);
  });

  it("sends the store no more at once than it takes, however many readers", async () => {
    const gong = company();
    const ids = Array.from({ length: 60 }, (_, i) => `${i}-`.padEnd(1500, "x"));
    for (const id of ids) gong.addUser({ id, emailAddress: `${id.slice(0, 5)}@example.com` });
    gong.addProfile({ id: "P5", ...levels("all"), userIds: ids });
    const t = setup({}, gong);
    t.store.addSpaces(
      ids.map((user, i) => {
        return { key: `coverage/${i}`, spec: coverage(user), users: [], through: [] };
      }),
    );
    const sizes: number[] = [];
    t.onStore((method, args) => {
      if (method === "setReaders") sizes.push(JSON.stringify(args[0]).length);
    });
    await t.crashedTick();
    expect(sizes.length).toBeGreaterThan(1);
    expect(Math.max(...sizes)).toBeLessThan(4_100_000);
    expect(t.store.recomputeOwed()).toBe(false);
  });
});

describe("apply", () => {
  /** A company with two spaces whose changed readers are not applied, and an access context. */
  async function changed(pear: Partial<AccessPear>) {
    const t = setup();
    await t.tick();
    await t.place(stats("r1"), stats("r2"));
    for (const profile of t.gong.profiles) Object.assign(profile, levels("none"));
    await t.crashedTick();
    const keys = t.store.toApply(10);
    expect(keys).toEqual(["stats/r1", "stats/r2"]);
    const ctx = t.h.context("access");
    const access = { ...ctx, pear: { ...ctx.pear, ...pear } };
    const run = (of = keys) => t.connector.handleAccess(access, { t: "apply", keys: of });
    return { ...t, ctx, run };
  }

  it("does not say readers are applied when a newer apply had claimed them", async () => {
    // The newer one may still have failed: it says so itself when it has not.
    const t = await changed({ setMembers: async () => false });
    await t.run();
    expect(t.store.toApply(10)).toEqual(["stats/r1", "stats/r2"]);
  });

  it("applies the rest when one space fails, and then fails", async () => {
    const failed = new PearError(500, "ServerError");
    const t = await changed({
      setMembers: async (space, readers, guard) => {
        if (space.endsWith("/r1")) throw failed;
        return t.ctx.pear.setMembers(space, readers, guard);
      },
    });
    await expect(t.run()).rejects.toBe(failed);
    expect(t.store.toApply(10)).toEqual(["stats/r1"]);
    expect(await t.readers(stats("r2"))).toEqual([]);
  });

  it.each([new RateLimited(5), new PearError(429, "RateLimitExceeded")])(
    "asks pear for nothing more after %s, and fails with it",
    async (limited) => {
      const asked: string[] = [];
      const errors = [new PearError(500, "ServerError"), limited];
      const t = await changed({
        setMembers: async (space) => {
          asked.push(space);
          throw errors[asked.length - 1];
        },
      });
      t.store.addSpaces([{ key: "stats/r3", spec: stats("r3"), users: [], through: [] }]);
      await expect(t.run(["stats/r1", "stats/r2", "stats/r3"])).rejects.toBe(limited);
      expect(asked).toHaveLength(2);
    },
  );

  it("is queued for at most 25 spaces a message", async () => {
    const t = setup();
    const users = Array.from({ length: 60 }, (_, i) => `u${String(i).padStart(2, "0")}`);
    t.store.addSpaces(
      users.map((u) => ({ key: `stats/${u}`, spec: stats(u), users: [], through: [] })),
    );
    await t.connector.handleContent(t.h.context("content"), { t: "tick" });
    const bodies = t.h.queues.access.map((m) => m.body as GongBody);
    const keys = bodies.flatMap((b) => (b.t === "apply" ? [b.keys] : []));
    expect(keys.map((k) => k.length)).toEqual([25, 25, 10]);
    expect(keys.flat()).toEqual(users.map((u) => `stats/${u}`));
  });
});
