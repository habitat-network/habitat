import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  ConnectionUnavailable,
  RateLimited,
  type Did,
  type GroupContext,
} from "@habitat-network/connector-sdk";
import { Harness, memorySql } from "@habitat-network/connector-testkit";

import { Rules } from "../src/access.ts";
import { allPass, backfillPass, monthPass, recentPass } from "../src/calls.ts";
import { createGongConnector, type GongBody } from "../src/handlers.ts";
import { peoplePass, type PassRun, type Step } from "../src/people.ts";
import { GongClient } from "../src/source.ts";
import { placeAll, spaceKey, spaceOf, type CallsSpec } from "../src/spaces.ts";
import { asyncGongStore, callStore, GongStore, storeVia } from "../src/store.ts";
import { FakeGong } from "../src/testing/fake-gong.ts";

const NS = "network.habitat.connector.gong";
const CALL = `${NS}.call`;
const TRANSCRIPT = `${NS}.transcript`;
const SCORECARD = `${NS}.answeredScorecard`;
const LIST = "/v2/calls/extensive";
const TRANSCRIPTS = "/v2/calls/transcript";
const NOW = Date.parse("2026-12-20T12:00:00Z");
const HOUR = 3_600_000;
const DAY = 24 * HOUR;

const did = (user: string) => `did:plc:${user}` as Did;
const dids = (...users: string[]) => users.map(did);
/** ISO time, some days before NOW. */
const ago = (days: number) => new Date(NOW - days * DAY).toISOString();
const attended = (...users: string[]) =>
  users.map((userId) => ({ userId, methods: ["Invitee", "Attendee"] }));
const spec = (people: string[], isPrivate = false, workspace = "W1"): CallsSpec => ({
  kind: "calls",
  workspace,
  private: isPrivate,
  people,
});

/** m1 over r1 and r2; "all" sees every call that is not private. All have a profile in W1. */
function company() {
  const gong = new FakeGong();
  gong.workspaces.length = 0;
  gong.addWorkspace({ id: "W1", name: "Main" });
  for (const id of ["m1", "r1", "r2", "all"]) {
    const managerId = id.startsWith("r") ? "m1" : undefined;
    gong.addUser({ id, emailAddress: `${id}@example.com`, managerId });
  }
  const profile = (level: string, userIds: string[]) => {
    const access = { permissionLevel: level, teamLeadIds: [] };
    gong.addProfile({ callsAccess: access, coachingAccess: access, userIds });
  };
  profile("report-to-them", ["m1"]);
  profile("own", ["r1", "r2"]);
  profile("all", ["all"]);
  return gong;
}

interface Order {
  shuffle?: boolean;
  seed?: number;
}
type Pass = (run: PassRun) => Promise<Step>;

const harnesses: Harness<GongBody>[] = [];
let warnings: unknown[][] = [];
beforeEach(() => {
  warnings = [];
  vi.spyOn(console, "warn").mockImplementation((...args) => void warnings.push(args));
});
afterEach(() => {
  vi.restoreAllMocks();
  for (const h of harnesses.splice(0)) {
    expect(h.violations).toEqual([]);
    expect(h.failures).toEqual([]);
  }
});

async function setup(order: Order = {}) {
  const gong = company();
  let now = NOW;
  const sql = memorySql();
  /** Runs before and after each request, store call and pear call of a pass. */
  let onPoint: (when: "before" | "after", what: string) => void = () => {};
  /** May answer a request in Gong's place. */
  let onRequest: (path: string, body: any) => Response | void = () => {};
  const point = async <T>(what: string, run: () => Promise<T>): Promise<T> => {
    onPoint("before", what);
    const out = await run();
    onPoint("after", what);
    return out;
  };
  const plain = () => asyncGongStore(store);
  const hooked = storeVia((method, args) =>
    point(method, async () => callStore(store, method, structuredClone(args))),
  );
  const base = gong.source();
  const h = new Harness<GongBody>(createGongConnector({ store: plain, now: () => now }), {
    ...order,
    sql,
    group: "did:plc:group",
    maxAttempts: 1,
    source: (path, init) =>
      point(path, async () => onRequest(path, JSON.parse(init?.body ?? "null")) ?? base(path, init)),
  });
  harnesses.push(h);
  const store = new GongStore(sql, h.state, () => now);
  h.state.setIdentities(Object.fromEntries(gong.users.map(({ id }) => [id, did(id)])));
  const content = h.context("content");
  const pear = Object.fromEntries(
    Object.entries(content.pear).map(([name, f]) => [
      name,
      (...args: unknown[]) =>
        point(name, () => (f as (...a: unknown[]) => Promise<unknown>)(...args)),
    ]),
  );
  const ctx = { ...content, pear } as unknown as GroupContext<"content">;

  /** Where each pass's last step stopped, as the schedule will keep it. */
  const cursors = new Map<Pass, unknown>();
  const t = {
    gong,
    h,
    store,
    onPoint: (f: typeof onPoint) => (onPoint = f),
    onRequest: (f: typeof onRequest) => (onRequest = f),
    wait: (ms: number) => (now += ms),
    async apply() {
      for (const key of store.toApply(1000)) h.enqueue("access", { t: "apply", keys: [key] });
      await h.drain();
    },
    /** One step; true when the pass is done. */
    async step(pass: Pass): Promise<boolean> {
      const client = new GongClient(ctx.source);
      const cursor = cursors.get(pass);
      const step = await pass({ ctx, store: hooked, client, now, cursor });
      if ("done" in step) cursors.delete(pass);
      else cursors.set(pass, JSON.parse(JSON.stringify(step.cursor)));
      await t.apply();
      return "done" in step;
    },
    /** The pass starts from its beginning, as if its cursor were lost. */
    restart: (pass: Pass) => cursors.delete(pass),
    async run(...passes: Pass[]) {
      for (const pass of passes) {
        let steps = 0;
        while (!(await t.step(pass))) expect(++steps, "steps").toBeLessThan(200);
      }
    },
    /** The spaces that hold the record. */
    where: (id: string, collection = CALL) =>
      [...h.pear.spaces].filter(([, s]) => s.records.has(`${collection}/${id}`)).map(([u]) => u),
    uri: async (s: CallsSpec) => spaceOf(h.group, await spaceKey(s)),
    record(id: string, collection = CALL): any {
      const [uri] = t.where(id, collection);
      return uri && h.pear.records(uri, collection).get(id);
    },
    readers(id: string) {
      const [uri] = t.where(id);
      return uri ? h.pear.effectiveReaders(uri) : undefined;
    },
    /** An answered scorecard on the call, that every reader of the call reads. */
    async scorecard(id: string, callId: string, call: CallsSpec) {
      const placed = {
        collection: SCORECARD,
        id,
        parent: callId,
        spec: { kind: "scorecards" as const, call, readers: "call" as const },
        value: { answeredScorecardId: id, callId },
      };
      await placeAll(content, plain(), new Rules(store.people()!), [placed]);
      await t.apply();
    },
    /** Each request for calls: its range or ids, and whether it asked for content. */
    asked: (path = LIST) =>
      gong.requests
        .filter((r) => r.path === path)
        .map(({ body: { filter, contentSelector, cursor } }) => ({
          ...(filter.callIds ? { ids: filter.callIds } : filter),
          ...(contentSelector && { content: !!contentSelector.exposedFields.content }),
          ...(cursor && { cursor }),
        })),
    /** Every call and transcript in pear, by space. */
    held: () =>
      Object.fromEntries(
        [...h.pear.spaces]
          .filter(([, s]) => s.type === `${NS}.calls`)
          .map(([uri, s]) => [uri, Object.fromEntries([...s.records].sort())])
          .sort(),
      ) as Record<string, Record<string, unknown>>,
  };
  await t.run(peoplePass);
  gong.requests.length = 0;
  return t;
}

const ORDERS: [string, Order][] = [
  ["in order", {}],
  ...[1, 2, 3].map((seed): [string, Order] => [`seed ${seed}`, { shuffle: true, seed }]),
];

describe.each(ORDERS)("calls, %s", (_, order) => {
  it("puts a call in the space of its owner and attendees", async () => {
    const t = await setup(order);
    const id = t.gong.addCall({
      started: ago(1),
      primaryUserId: "r1",
      parties: [...attended("r2"), { methods: ["Attendee"], name: "Customer" }],
      transcript: "hello",
    });
    await t.run(recentPass);
    const uri = await t.uri(spec(["r1", "r2"]));
    expect(t.where(id)).toEqual([uri]);
    expect(t.where(id, TRANSCRIPT)).toEqual([uri]);
    expect(t.readers(id)).toEqual(dids("all", "m1", "r1", "r2"));
    expect(t.record(id)).toMatchObject({ $type: CALL, metaData: { id }, content: {} });
    expect(t.record(id, TRANSCRIPT).transcript[0].sentences[0].text).toBe("hello");
  });

  it("gives someone invited who did not attend nothing", async () => {
    const t = await setup(order);
    const parties = [...attended("r1"), { userId: "r2", methods: ["Invitee"] }, { userId: "r2" }];
    const id = t.gong.addCall({ started: ago(1), primaryUserId: "r1", parties });
    await t.run(recentPass);
    expect(t.readers(id)).toEqual(dids("all", "m1", "r1"));
  });

  it("treats a call with no private flag as private", async () => {
    const t = await setup(order);
    const id = t.gong.addCall({ started: ago(1), primaryUserId: "r1", isPrivate: undefined });
    await t.run(recentPass);
    expect(t.where(id)).toEqual([await t.uri(spec(["r1"], true))]);
    expect(t.readers(id)).toEqual(dids("r1"));
  });

  it("lets neither a manager nor a viewer with all read a private call", async () => {
    const t = await setup(order);
    const parties = attended("r1", "r2");
    const id = t.gong.addCall({ started: ago(1), primaryUserId: "r1", isPrivate: true, parties });
    await t.run(recentPass);
    expect(t.readers(id)).toEqual(dids("r1", "r2"));
  });

  it.each([
    ["recentPass", recentPass],
    ["monthPass", monthPass],
    ["allPass", allPass],
  ])("takes a call made private out of its space before any other write: %s", async (_, pass) => {
    const t = await setup(order);
    const call = { primaryUserId: "r1", transcript: "secret" };
    const id = t.gong.addCall({ ...call, started: ago(1) });
    const other = t.gong.addCall({ ...call, started: ago(1.2) });
    await t.run(recentPass, backfillPass);
    await t.scorecard("s1", id, spec(["r1"]));
    await t.scorecard("s2", other, spec(["r1"]));
    const before = await t.uri(spec(["r1"]));
    expect(t.where(id)).toEqual([before]);

    t.gong.setPrivate(id, true);
    // New ones on the same page, listed before and after it.
    const added = [1.5, 0.5].map((d) => t.gong.addCall({ ...call, started: ago(d) }));
    t.gong.requests.length = 0;
    const late: string[] = [];
    t.onPoint((when, what) => {
      const later = t.gong.requests.length > 0 && what.startsWith("/");
      if (when !== "before" || !(later || what === "putRecords")) return;
      for (const [record, collection] of [[id, CALL], [id, TRANSCRIPT], ["s1", SCORECARD]]) {
        if (t.where(record!, collection).length > 0 && !t.where(id).includes(closed)) {
          late.push(`${collection} at ${what}`);
        }
      }
    });
    const closed = await t.uri(spec(["r1"], true));
    await t.run(pass);
    expect(late).toEqual([]);
    expect(t.where(id)).toEqual([closed]);
    expect(t.where(id, TRANSCRIPT)).toEqual([closed]);
    expect(t.readers(id)).toEqual(dids("r1"));
    // Its scorecard comes back by the scorecards pass; the other call's stayed.
    expect(t.where("s1", SCORECARD)).toEqual([]);
    expect(t.where("s2", SCORECARD)).toHaveLength(1);
    expect(t.store.due()).toEqual(["scorecards"]);
    for (const c of added) expect(t.where(c, TRANSCRIPT)).toEqual([before]);
  });

  it("deletes a call Gong no longer has, with its transcript and scorecards", async () => {
    const t = await setup(order);
    const call = { started: ago(1), primaryUserId: "r1", transcript: "hello" };
    const [gone, kept] = [t.gong.addCall(call), t.gong.addCall(call)];
    await t.run(recentPass);
    await t.scorecard("s1", gone, spec(["r1"]));
    await t.scorecard("s2", kept, spec(["r1"]));
    t.gong.deleteCall(gone);
    await t.run(monthPass);
    expect(t.where(gone)).toEqual([]);
    expect(t.where(gone, TRANSCRIPT)).toEqual([]);
    expect(t.where("s1", SCORECARD)).toEqual([]);
    for (const [id, collection] of [[kept, CALL], [kept, TRANSCRIPT], ["s2", SCORECARD]]) {
      expect(t.where(id!, collection)).toHaveLength(1);
    }
    expect(t.store.call([gone])).toEqual([]);
    expect(t.store.due()).toEqual([]);
  });

  it("goes back month by month, newest first, to the chosen date", async () => {
    const t = await setup(order);
    t.store.setSince("2025-11-14T09:30:00Z");
    const at = ["2026-12-19", "2026-01-31", "2025-12-31", "2025-11-14", "2025-11-13"].map((d) =>
      t.gong.addCall({ started: `${d}T23:00:00Z`, primaryUserId: "r1", transcript: d }),
    );
    await t.run(backfillPass);
    const windows = t.asked().map(({ fromDateTime, toDateTime }) => [fromDateTime, toDateTime]);
    expect(windows).toHaveLength(14);
    expect(windows[0]).toEqual(["2026-12-01T00:00:00.000Z", "2026-12-20T12:00:00.000Z"]);
    expect(windows.slice(-3)).toEqual([
      ["2026-01-01T00:00:00.000Z", "2026-02-01T00:00:00.000Z"],
      ["2025-12-01T00:00:00.000Z", "2026-01-01T00:00:00.000Z"],
      ["2025-11-14T09:30:00.000Z", "2025-12-01T00:00:00.000Z"],
    ]);
    // Each window starts where the next newer one's does not reach.
    expect(windows.slice(1).map(([, to]) => to)).toEqual(windows.slice(0, -1).map(([f]) => f));
    expect(t.asked().every((r) => r.content)).toBe(true);
    expect(at.map((id) => t.where(id, TRANSCRIPT).length)).toEqual([1, 1, 1, 1, 0]);
    expect(t.store.backfilledTo()).toBe("2025-11-14T09:30:00.000Z");

    t.gong.requests.length = 0;
    await t.run(backfillPass);
    expect(t.gong.requests).toEqual([]);
  });
});

describe("what is asked for", () => {
  it("stores no CRM fields and no media", async () => {
    const t = await setup();
    const id = t.gong.addCall({ started: ago(1), primaryUserId: "r1", media: "Video" });
    const context = [{ system: "Salesforce", objects: [] }];
    // As if Gong sent them unasked.
    t.onRequest((path) => {
      if (path !== LIST) return;
      const { metaData, parties } = t.gong.calls[0]!;
      const call = {
        metaData,
        parties: parties.map((p) => ({ ...p, context })),
        content: { brief: "A brief." },
        context,
        media: { audioUrl: "https://media.example/audio" },
      };
      return Response.json({ records: {}, calls: [call] });
    });
    await t.run(recentPass);
    expect(t.record(id)).toMatchObject({ content: { brief: "A brief." } });
    expect(JSON.stringify(t.record(id))).not.toMatch(/Salesforce|audioUrl|"context"/);
    // Gong's word for video or audio is a field of the call, not a link.
    expect(t.record(id).metaData.media).toBe("Video");
  });

  it("asks again for a transcript that was not ready", async () => {
    const t = await setup();
    const call = { started: ago(1), primaryUserId: "r1", transcript: "hello" };
    const [slow, ready] = [t.gong.addCall(call), t.gong.addCall(call)];
    t.gong.processing(slow);
    await t.run(recentPass);
    expect(t.where(slow)).toHaveLength(1);
    expect(t.where(slow, TRANSCRIPT)).toEqual([]);
    expect(t.where(ready, TRANSCRIPT)).toHaveLength(1);
    t.gong.processing(slow, false);
    t.gong.requests.length = 0;
    await t.run(recentPass);
    expect(t.where(slow, TRANSCRIPT)).toHaveLength(1);
    expect(t.asked(TRANSCRIPTS)).toEqual([{ ids: [slow] }]);
    t.gong.requests.length = 0;
    await t.run(recentPass);
    expect(t.asked(TRANSCRIPTS)).toEqual([]);
  });

  it("asks for an old call's missing transcript once, and a young one's each time", async () => {
    const t = await setup();
    const [old, young] = [45, 10].map((d) =>
      t.gong.addCall({ started: ago(d), primaryUserId: "r1" }),
    );
    await t.run(backfillPass);
    t.gong.requests.length = 0;
    await t.run(allPass, monthPass);
    expect(t.asked(TRANSCRIPTS)).toEqual([{ ids: [young] }, { ids: [young] }]);
    // One that moved lost what it had, so it is asked for whatever its age.
    t.gong.setPrivate(old!, true);
    t.gong.requests.length = 0;
    await t.run(allPass);
    expect(t.asked(TRANSCRIPTS)).toContainEqual({ ids: [old] });
  });

  it("reads content of listed calls without it only when new, moved or unknown", async () => {
    const t = await setup();
    const call = { primaryUserId: "r1", transcript: "hello" };
    const [a, b, c] = [3, 2.5, 2.2].map((d) => t.gong.addCall({ ...call, started: ago(d) }));
    await t.run(monthPass);
    expect(t.asked()).toEqual([
      expect.objectContaining({ content: false }),
      { ids: [a, b, c], content: true },
    ]);
    expect(t.record(a!)).toMatchObject({ content: { brief: "A brief." } });
    t.gong.requests.length = 0;
    await t.run(monthPass);
    expect(t.asked()).toEqual([expect.objectContaining({ content: false })]);

    // Someone deleted the space, so what its records hold is not known.
    const key = await spaceKey(spec(["r1"]));
    await t.h.pear.deleteSpace(spaceOf(t.h.group, key));
    t.store.markMissing(key);
    t.gong.requests.length = 0;
    await t.run(allPass, monthPass);
    expect(t.asked()).toEqual([
      expect.objectContaining({ content: false }),
      { ids: [a, b, c], content: true },
    ]);
    for (const id of [a!, b!, c!]) {
      expect(t.record(id)).toMatchObject({ content: { brief: "A brief." } });
      expect(t.where(id, TRANSCRIPT)).toHaveLength(1);
    }
  });

  it("places a call by what its content came with, if it was made private since listed", async () => {
    const t = await setup();
    const call = { primaryUserId: "r1", transcript: "hello", started: ago(3) };
    const [fresh, known] = [t.gong.addCall(call), t.gong.addCall(call)];
    await t.run(monthPass);
    await t.scorecard("s1", known, spec(["r1"]));
    t.store.forgetCalls([fresh]);
    const key = await spaceKey(spec(["r1"]));
    t.store.willWrite([{ collection: CALL, id: known, key, rkey: known }]);
    t.onRequest((_, body) => {
      if (body?.filter.callIds) for (const id of [fresh, known]) t.gong.setPrivate(id, true);
    });
    await t.run(monthPass);
    for (const id of [fresh, known]) {
      expect(t.readers(id)).toEqual(dids("r1"));
      expect(t.where(id, TRANSCRIPT)).toEqual([await t.uri(spec(["r1"], true))]);
    }
    expect(t.where("s1", SCORECARD)).toEqual([]);
    expect(t.store.due()).toEqual(["scorecards"]);
  });
});

describe("a listing that does not end", () => {
  /** Five calls on three pages, all mirrored; the first is then deleted in Gong. */
  async function halfway() {
    const t = await setup();
    t.gong.pageSize = 2;
    const ids = [6, 5, 4, 3, 2.5].map((d) =>
      t.gong.addCall({ started: ago(d), primaryUserId: "r1", transcript: "hello" }),
    );
    await t.run(monthPass);
    t.gong.deleteCall(ids[0]!);
    t.gong.requests.length = 0;
    return { ...t, ids, held: () => ids.filter((id) => t.where(id).length > 0) };
  }

  it("deletes nothing when a listing fails halfway", async () => {
    const t = await halfway();
    await t.step(monthPass);
    t.gong.failNext(LIST, 500);
    await expect(t.step(monthPass)).rejects.toThrow("HTTP 500");
    expect(t.held()).toEqual(t.ids);
    // It goes on from the page that failed.
    await t.run(monthPass);
    expect(t.held()).toEqual(t.ids.slice(1));
    expect(t.asked().filter((r) => !r.ids && !r.cursor)).toHaveLength(1);
  });

  it.each([
    ["about the cursor", (t: { gong: FakeGong }) => t.gong.expireCursors()],
    [
      "that names no cursor",
      (t: { gong: FakeGong }) => t.gong.failNext(LIST, 400, { errors: ["Bad request"] }),
    ],
  ])("starts the window again after a 400 %s, and deletes nothing", async (_, refuse) => {
    const t = await halfway();
    await t.step(monthPass);
    refuse(t);
    await t.step(monthPass);
    expect(t.held()).toEqual(t.ids);
    // Seen before, but gone by the time the window is listed again.
    t.gong.deleteCall(t.ids[1]!);
    t.gong.requests.length = 0;
    await t.step(monthPass);
    expect(t.asked()).toEqual([expect.not.objectContaining({ cursor: expect.anything() })]);
    // What it saw before it started again does not count.
    expect(t.store.unseenCalls("month", { from: ago(30), to: ago(0) }, 1e9)).toEqual([
      ...t.ids.slice(0, 2),
      ...t.ids.slice(4),
    ]);
    await t.run(monthPass);
    expect(t.held()).toEqual(t.ids.slice(2));
  });

  it("fails on a 400 to the first page", async () => {
    const t = await halfway();
    t.gong.failNext(LIST, 400);
    await expect(t.step(monthPass)).rejects.toThrow("HTTP 400");
  });

  it.each([
    new RateLimited(5),
    new ConnectionUnavailable("not connected"),
    new Error("network"),
  ])("deletes nothing when asking by id answers %s", async (err) => {
    const t = await halfway();
    t.onRequest((_, body) => {
      if (body.filter.callIds) throw err;
    });
    await expect(t.run(monthPass)).rejects.toBe(err);
    expect(t.held()).toEqual(t.ids);
    t.onRequest(() => {});
    await t.run(monthPass);
    expect(t.held()).toEqual(t.ids.slice(1));
  });
});

describe("a call missing from its window", () => {
  it("keeps a call that moved to another date", async () => {
    const t = await setup();
    const id = t.gong.addCall({ started: ago(10), primaryUserId: "r1", transcript: "hello" });
    await t.run(monthPass);
    t.gong.calls[0]!.metaData.started = ago(50);
    await t.run(monthPass);
    expect(t.where(id)).toHaveLength(1);
    // It belongs to another window now.
    t.gong.requests.length = 0;
    await t.run(monthPass);
    expect(t.asked()).toEqual([expect.objectContaining({ content: false })]);
    expect(t.store.unseenCalls("other", { from: ago(51), to: ago(49) }, 1e9)).toEqual([id]);
  });

  it("closes one that Gong has only by id and that became private", async () => {
    const t = await setup();
    const id = t.gong.addCall({ started: ago(10), primaryUserId: "r1", transcript: "hello" });
    await t.run(monthPass);
    Object.assign(t.gong.calls[0]!.metaData, { started: ago(50), isPrivate: true });
    await t.run(monthPass);
    expect(t.readers(id)).toEqual(dids("r1"));
    expect(t.store.due()).toEqual(["scorecards"]);
  });

  it("asks for 100 a step, and gets through them all", async () => {
    const t = await setup();
    const call = { started: ago(10), primaryUserId: "r1" };
    const ids = Array.from({ length: 250 }, () => t.gong.addCall(call));
    await t.run(monthPass);
    for (const id of ids.slice(0, 120)) t.gong.deleteCall(id);
    // Gong lists none of them, but still has the rest by id.
    t.onRequest((path, body) => {
      if (path === LIST && !body.filter.callIds) return Response.json({ records: {}, calls: [] });
    });
    const asked: number[] = [];
    for (let done = false; !done; ) {
      t.gong.requests.length = 0;
      done = await t.step(monthPass);
      asked.push(new Set(t.asked().flatMap((r) => r.ids ?? [])).size);
    }
    expect(asked).toEqual([0, 100, 100, 50, 0]);
    expect(ids.filter((id) => t.where(id).length > 0)).toEqual(ids.slice(120));
  });

  it("does not ask for one another pass found while the window was listed", async () => {
    const t = await setup();
    t.gong.pageSize = 1;
    for (const d of [1.5, 1]) t.gong.addCall({ started: ago(d), primaryUserId: "r1" });
    await t.step(monthPass);
    // Listed after the window passed its date.
    const late = t.gong.addCall({ started: ago(1.7), primaryUserId: "r1" });
    await t.run(recentPass);
    expect(t.where(late)).toHaveLength(1);
    t.gong.requests.length = 0;
    await t.run(monthPass);
    expect(t.asked().flatMap((r) => r.ids ?? [])).not.toContain(late);
    expect(t.where(late)).toHaveLength(1);
  });
});

describe("too large", () => {
  const big = (kb: number) => ({ brief: "word ".repeat(kb * 200) });
  const base = { primaryUserId: "r1", transcript: "hello" };

  it("lists without content when a page is too large, then reads content by id", async () => {
    const t = await setup();
    const call = { ...base, content: big(40) };
    const ids = [1.7, 1.6, 1.4, 1.2].map((d) => t.gong.addCall({ ...call, started: ago(d) }));
    t.gong.responseLimit = 100_000;
    await t.run(recentPass);
    const [first, second, ...byId] = t.asked();
    expect([first.content, second.content]).toEqual([true, false]);
    expect(byId.map((r) => r.ids)).toEqual([ids, ids.slice(0, 2), ids.slice(2)]);
    expect(byId.every((r) => r.content)).toBe(true);
    for (const id of ids) {
      expect(t.record(id).content.brief).toHaveLength(40_000);
      expect(t.where(id, TRANSCRIPT)).toHaveLength(1);
    }
    // Read by id again only once that is over 4 hours old.
    const asksById = async () => {
      t.gong.requests.length = 0;
      await t.run(recentPass);
      return new Set(t.asked().flatMap((r) => r.ids ?? [])).size;
    };
    t.wait(3 * HOUR);
    expect(await asksById()).toBe(0);
    t.wait(2 * HOUR);
    t.gong.calls[0]!.content = big(39);
    expect(await asksById()).toBe(4);
    expect(t.record(ids[0]!).content.brief).toHaveLength(39_000);
    expect(await asksById()).toBe(0);
  });

  it("starts a window again without content when a later page is too large", async () => {
    const t = await setup();
    t.gong.pageSize = 1;
    const ids = [1.8, 1.6].map((d) => t.gong.addCall({ ...base, started: ago(d) }));
    t.gong.calls[1]!.content = big(40);
    t.gong.responseLimit = 40_300;
    await t.run(recentPass);
    const lists = t.asked().filter((r) => !r.ids);
    expect(lists.map((r) => [r.content, !!r.cursor])).toEqual([
      [true, false],
      [true, true],
      [false, false],
      [false, true],
    ]);
    for (const id of ids) expect(t.where(id)).toHaveLength(1);
  });

  it("never puts a call without its content over one with it", async () => {
    const t = await setup();
    const id = t.gong.addCall({ ...base, started: ago(1), content: big(10) });
    await t.run(recentPass);
    t.gong.calls[0]!.content = big(40);
    t.gong.responseLimit = 20_000;
    t.wait(5 * HOUR);
    await t.run(recentPass);
    expect(t.record(id).content.brief).toHaveLength(10_000);
    // In another space there is nothing fuller to keep.
    t.gong.setPrivate(id, true);
    await t.run(recentPass);
    expect(t.where(id)).toEqual([await t.uri(spec(["r1"], true))]);
    expect(t.record(id)).not.toHaveProperty("content");
    t.gong.requests.length = 0;
    await t.run(monthPass);
    expect(t.asked()).toHaveLength(1);
  });

  it("leaves out a call pear would refuse, and does not ask for it again", async () => {
    const t = await setup();
    const id = t.gong.addCall({ ...base, started: ago(3), content: big(1100) });
    const other = t.gong.addCall({ ...base, started: ago(3) });
    await t.run(monthPass);
    expect(t.where(id)).toEqual([]);
    expect(t.where(other)).toHaveLength(1);
    expect(warnings).toEqual([
      [expect.any(String), { collection: CALL, id, bytes: expect.any(Number) }],
    ]);
    expect((warnings[0]![1] as { bytes: number }).bytes).toBeGreaterThan(1_100_000);
    t.gong.requests.length = 0;
    await t.run(monthPass);
    expect(t.gong.requests).toHaveLength(1);
    expect(warnings).toHaveLength(1);

    // It is still followed: what was kept of it closes, and goes, with it.
    expect(t.where(id, TRANSCRIPT)).toEqual([await t.uri(spec(["r1"]))]);
    t.gong.setPrivate(id, true);
    await t.run(monthPass);
    expect(t.where(id, TRANSCRIPT)).toEqual([await t.uri(spec(["r1"], true))]);
    t.gong.deleteCall(id);
    await t.run(monthPass);
    expect(t.where(id, TRANSCRIPT)).toEqual([]);
  });

  it.each([
    ["pear", 1_100_000, 5 << 20],
    ["pear's proxy", 60_000, 50_000],
  ])("leaves out a transcript too large for %s, and does not ask again", async (_, size, limit) => {
    const t = await setup();
    const id = t.gong.addCall({ ...base, started: ago(1), transcript: "x".repeat(size) });
    const other = t.gong.addCall({ ...base, started: ago(1) });
    t.gong.responseLimit = limit;
    await t.run(recentPass);
    expect(t.where(id)).toHaveLength(1);
    expect(t.where(id, TRANSCRIPT)).toEqual([]);
    expect(t.where(other, TRANSCRIPT)).toHaveLength(1);
    expect(warnings).toHaveLength(1);
    expect(warnings[0]![1]).toMatchObject({ collection: TRANSCRIPT, id });
    expect(JSON.stringify(warnings)).not.toContain("xxx");
    t.gong.requests.length = 0;
    await t.run(recentPass, monthPass);
    expect(t.asked(TRANSCRIPTS)).toEqual([]);
    expect(warnings).toHaveLength(1);
  });
});

describe("windows", () => {
  const ranges = (t: Awaited<ReturnType<typeof setup>>) =>
    t.asked().map(({ fromDateTime, toDateTime, content }) => [fromDateTime, toDateTime, content]);

  it("are the last 2 days with content, and the last 30 without", async () => {
    const t = await setup();
    await t.run(recentPass, monthPass);
    expect(ranges(t)).toEqual([
      [ago(2), ago(0), true],
      [ago(30), ago(0), false],
    ]);
  });

  it("of all calls go from now back to where the first sync got", async () => {
    const t = await setup();
    await t.run(allPass);
    expect(t.gong.requests).toEqual([]);
    t.store.setBackfilledTo("2026-10-05T00:00:00Z");
    await t.run(allPass);
    expect(ranges(t)).toEqual([
      ["2026-12-01T00:00:00.000Z", ago(0), false],
      ["2026-11-01T00:00:00.000Z", "2026-12-01T00:00:00.000Z", false],
      ["2026-10-05T00:00:00.000Z", "2026-11-01T00:00:00.000Z", false],
    ]);
  });

  it("cover the whole last month when now is the first instant of one", async () => {
    const t = await setup();
    t.wait(Date.parse("2027-01-01T00:00:00Z") - NOW);
    t.store.setSince("2026-12-01T00:00:00Z");
    await t.run(backfillPass);
    expect(ranges(t)).toEqual([["2026-12-01T00:00:00.000Z", "2027-01-01T00:00:00.000Z", true]]);
  });

  it("do not reach before the chosen date, unless calls were read from before it", async () => {
    const t = await setup();
    const early = t.gong.addCall({ started: ago(5), primaryUserId: "r1" });
    t.store.setSince(ago(1));
    await t.run(recentPass, monthPass);
    expect(ranges(t).map(([from]) => from)).toEqual([ago(1), ago(1)]);
    expect(t.where(early)).toEqual([]);
    t.store.setBackfilledTo(ago(9));
    t.gong.requests.length = 0;
    await t.run(monthPass);
    expect(ranges(t)[0]![0]).toBe(ago(9));
  });

  it("reads further back when the date moves back, and keeps calls when it moves forward", async () => {
    const t = await setup();
    const dates = ["2026-12-10", "2026-11-20", "2026-11-05", "2026-10-20"];
    const ids = dates.map((d) =>
      t.gong.addCall({ started: `${d}T10:00:00Z`, primaryUserId: "r1", transcript: d }),
    );
    const held = () => ids.map((id) => t.where(id, TRANSCRIPT).length);
    t.store.setSince("2026-11-15T00:00:00Z");
    await t.run(backfillPass);
    expect(held()).toEqual([1, 1, 0, 0]);
    t.gong.requests.length = 0;
    t.store.setSince("2026-10-10T00:00:00Z");
    await t.run(backfillPass);
    expect(held()).toEqual([1, 1, 1, 1]);
    expect(ranges(t)).toEqual([
      ["2026-11-01T00:00:00.000Z", "2026-11-15T00:00:00.000Z", true],
      ["2026-10-10T00:00:00.000Z", "2026-11-01T00:00:00.000Z", true],
    ]);

    t.store.setSince("2026-12-01T00:00:00Z");
    await t.run(backfillPass, allPass);
    expect(held()).toEqual([1, 1, 1, 1]);
    // Those kept are still checked.
    t.gong.deleteCall(ids[3]!);
    t.gong.setPrivate(ids[2]!, true);
    await t.run(allPass);
    expect(held()).toEqual([1, 1, 1, 0]);
    expect(t.readers(ids[2]!)).toEqual(dids("r1"));
  });

  it("start a year before the first sync", async () => {
    const t = await setup();
    expect(t.store.since()).toBe("2025-12-20T12:00:00.000Z");
    t.wait(40 * DAY);
    expect(t.store.since()).toBe("2025-12-20T12:00:00.000Z");
  });
});

describe("requests for 1,000 calls", () => {
  // The other 12 are for the months without any.
  it("are few, and fewer once they are mirrored", async () => {
    const t = await setup();
    for (let i = 0; i < 1000; i++) {
      t.gong.addCall({ started: ago(1 + i / 2000), primaryUserId: "r1", transcript: "hello" });
    }
    const cost = async (pass: Pass) => {
      t.gong.requests.length = 0;
      await t.run(pass);
      return t.gong.requests.length;
    };
    expect(await cost(backfillPass)).toBe(30 + 12);
    expect(await cost(recentPass)).toBe(10);
    expect(await cost(monthPass)).toBe(10);
    expect(await cost(allPass)).toBe(10 + 12);
  });
});

describe("a crash at any point", () => {
  /** What the pass finds: a call unchanged, gone, made private, changed in content, and new. */
  async function changed() {
    const t = await setup();
    t.gong.pageSize = 2;
    const add = (id: string, days: number, people = ["r1"]) =>
      t.gong.addCall({
        id,
        started: ago(days),
        primaryUserId: people[0],
        parties: attended(...people),
        transcript: `call ${id}`,
      });
    add("same", 1.9);
    add("gone", 1.8);
    add("closed", 1.7);
    add("edited", 1.6);
    await t.run(recentPass);
    await t.scorecard("s1", "closed", spec(["r1"]));
    await t.scorecard("s2", "gone", spec(["r1"]));
    t.gong.deleteCall("gone");
    t.gong.setPrivate("closed", true);
    t.gong.calls.find((c) => c.metaData.id === "edited")!.content = { brief: "Changed." };
    add("new", 1.5, ["r1", "r2"]);
    return t;
  }
  type T = Awaited<ReturnType<typeof changed>>;

  const passes = [
    { p: "recentPass", pass: recentPass, other: monthPass },
    { p: "monthPass", pass: monthPass, other: recentPass },
  ];
  /** What comes between the crash and the pass going on. */
  const between: { b: string; then: (t: T, pass: Pass, other: Pass) => unknown }[] = [
    { b: "nothing", then: () => {} },
    { b: "another pass", then: (t, _, other) => t.run(other) },
    { b: "its cursor lost", then: (t, pass) => t.restart(pass) },
  ];
  const cases = passes.flatMap((p) => between.map((b) => ({ ...p, ...b })));

  it.each(cases)("$p ends the same, with $b in between", async ({ pass, other, then }) => {
    const heldBy = (t: T) => {
      const held = t.held();
      // A pass that lists without content does not see that it changed.
      for (const s of Object.values(held)) if (pass === monthPass) delete s[`${CALL}/edited`];
      return held;
    };
    const whole = await changed();
    await whole.run(pass);
    const want = heldBy(whole);
    const old = await whole.uri(spec(["r1"]));

    let points = 0;
    for (let failAt = 1; ; failAt++) {
      const t = await changed();
      let at = 0;
      let failed = "";
      t.onPoint((when, what) => {
        // It is on the first page, so it closes before anything at all is written.
        if (when === "before" && what === "putRecords") {
          const open = [...t.where("closed"), ...t.where("closed", TRANSCRIPT)].includes(old);
          expect(open, `still open as writing begins, crashed ${failed}`).toBe(false);
        }
        // Before the next is the same place.
        if (when === "after" && ++at === failAt) {
          failed = `after ${what}`;
          throw new Error("crash");
        }
      });
      const outcome = await t.run(pass).then(
        () => undefined,
        (err: Error) => err.message,
      );
      if (!failed) {
        expect(outcome).toBeUndefined();
        break;
      }
      expect(outcome).toBe("crash");
      points++;
      await t.apply();
      await then(t, pass, other);
      await t.run(pass);

      expect(heldBy(t), `crashed ${failed}`).toEqual(want);
      expect(t.where("s1", SCORECARD), failed).toEqual([]);
      expect(t.where("s2", SCORECARD), failed).toEqual([]);
      expect(t.store.due(), failed).toEqual(["scorecards"]);
      expect(t.readers("closed"), failed).toEqual(dids("r1"));
      const known = t.store.unseenCalls("other", { from: ago(9), to: ago(0) }, 1e9);
      expect(known, failed).toEqual(["same", "closed", "edited", "new"]);
    }
    expect(points).toBeGreaterThan(40);
    // A hundred syncs, one for each point.
  }, 60_000);

  it("still asks for an old call's transcript, once the call itself was written", async () => {
    const t = await setup();
    const id = t.gong.addCall({ started: ago(45), primaryUserId: "r1", transcript: "hello" });
    await t.run(backfillPass);
    t.gong.setPrivate(id, true);
    t.onPoint((when, what) => {
      if (when === "after" && what === "wrote") throw new Error("crash");
    });
    await expect(t.run(allPass)).rejects.toThrow("crash");
    t.onPoint(() => {});
    expect(t.where(id)).toEqual([await t.uri(spec(["r1"], true))]);
    await t.run(allPass);
    expect(t.where(id, TRANSCRIPT)).toEqual(t.where(id));
  });
});
