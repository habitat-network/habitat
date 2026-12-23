import { describe, expect, it } from "vitest";

import { RateLimited } from "@habitat-network/connector-sdk";

import { peoplePass } from "../src/people.ts";
import { coachingPass, statsPass } from "../src/stats.ts";
import {
  addProfile,
  company,
  DAY,
  dids,
  HOUR,
  NOW,
  setup as start,
  warnings,
  type Pass,
} from "./steps.ts";

const NS = "network.habitat.connector.gong";
const KINDS = ["interactionStats", "aggregateActivity", "dailyActivity"];
const AGGREGATE = "/v2/stats/activity/aggregate";
const DAILY = "/v2/stats/activity/day-by-day";
const COACHING = "/v2/coaching";

type T = Awaited<ReturnType<typeof setup>>;

/** Wants what is since then. Gong's today is the earliest it can be in any time zone. */
async function setup({ gong = company(), at = NOW, since = "2026-11-10T00:00:00Z" } = {}) {
  const t = await start(gong, { at });
  t.store.setSince(since);
  const today = () => (gong.today = new Date(t.now() - 12 * HOUR).toISOString().slice(0, 10));
  today();
  return {
    ...t,
    records: (kind: string) => t.records(`${NS}.${kind}`),
    readers: (rkey: string, kind: string) => t.readers(rkey, `${NS}.${kind}`),
    wait(ms: number) {
      t.wait(ms);
      today();
    },
    /** A call of r1's on that day. */
    call: (day: string, primaryUserId = "r1") =>
      gong.addCall({ started: `${day}T10:00:00Z`, primaryUserId }),
    keys: (kind = "aggregateActivity") => Object.keys(t.records(`${NS}.${kind}`)),
    /** How many calls the record says the user had. */
    hosted: (rkey: string) =>
      t.records(`${NS}.aggregateActivity`)[rkey]?.userAggregateActivityStats.callsAsHost,
    /** The ranges asked for since last asked, once each. */
    ranges: (path = AGGREGATE) => [
      ...new Set(
        t.asked(path).map((b) =>
          b.filter ? `${b.filter.fromDate} ${b.filter.toDate}` : `${b.from} ${b.to}`,
        ),
      ),
    ],
  };
}

describe("statistics", () => {
  it("are three records a user and month, as Gong sent them", async () => {
    const t = await setup();
    const id = t.call("2026-12-03");
    await t.run(statsPass);
    const range = {
      fromDateTime: "2026-12-01T00:00:00Z",
      toDateTime: "2026-12-20T00:00:00Z",
      timeZone: "UTC",
    };
    const user = { userId: "r1", userEmailAddress: "r1@example.com" };
    expect(KINDS.map((kind) => t.records(kind))).toEqual([
      {
        "r1:2026-12": {
          $type: `${NS}.interactionStats`,
          ...user,
          personInteractionStats: [{ name: "Talk Ratio", value: "0.5" }],
          ...range,
        },
      },
      {
        "r1:2026-12": {
          $type: `${NS}.aggregateActivity`,
          ...user,
          userAggregateActivityStats: { callsAsHost: 1 },
          ...range,
        },
      },
      {
        "r1:2026-12": {
          $type: `${NS}.dailyActivity`,
          ...user,
          userDailyActivityStats: [{ fromDate: "2026-12-03", callsAsHost: [id] }],
        },
      },
    ]);
    expect(t.readers("r1:2026-12", "aggregateActivity")).toEqual(dids("m1", "r1", "r2", "vp"));
  });

  it("needs a viewer to cover the user in every workspace for statistics", async () => {
    const gong = company();
    gong.addWorkspace({ id: "W2", name: "Other" });
    addProfile(gong, "own", ["r1", "r2"], "W2");
    addProfile(gong, "report-to-them", ["m1"], "W2");
    const t = await setup({ gong });
    t.call("2026-12-03");
    await t.run(statsPass);
    // Not r2 or vp, who cover r1 in the first alone.
    expect(t.readers("r1:2026-12", "aggregateActivity")).toEqual(dids("m1", "r1"));
  });

  it("keeps one record a user a month, and replaces only the current month", async () => {
    const t = await setup();
    t.call("2026-11-12");
    t.call("2026-12-03");
    await t.run(statsPass);
    expect(t.keys()).toEqual(["r1:2026-11", "r1:2026-12"]);
    expect(t.ranges()).toEqual(["2026-12-01 2026-12-20", "2026-11-01 2026-12-01"]);
    t.call("2026-11-13");
    t.call("2026-12-04");
    t.wait(DAY);
    await t.run(statsPass);
    expect(t.ranges()).toEqual(["2026-12-01 2026-12-21"]);
    expect(t.keys()).toEqual(["r1:2026-11", "r1:2026-12"]);
    expect([t.hosted("r1:2026-11"), t.hosted("r1:2026-12")]).toEqual([1, 2]);
  });

  it("fixes a month once read two days after it ended", async () => {
    // The company's day may still be 30 November.
    const at = Date.parse("2026-12-01T11:00:00Z");
    const t = await setup({ at });
    const asked: string[][] = [];
    for (let i = 0; i < 5; i++) {
      await t.run(statsPass);
      asked.push(t.ranges());
      t.wait(DAY);
    }
    expect(asked).toEqual([
      ["2026-11-01 2026-11-30"],
      // The first of a month: nothing of it is over.
      ["2026-11-01 2026-12-01"],
      ["2026-12-01 2026-12-02", "2026-11-01 2026-12-01"],
      ["2026-12-01 2026-12-03", "2026-11-01 2026-12-01"],
      ["2026-12-01 2026-12-04"],
    ]);
  });

  it.each([
    ["2027-01-01T00:00:00Z", ["2026-12-01 2026-12-31"]],
    ["2027-01-01T11:59:59Z", ["2026-12-01 2026-12-31"]],
    ["2027-01-01T12:00:00Z", ["2026-12-01 2027-01-01"]],
    ["2027-01-02T12:00:00Z", ["2027-01-01 2027-01-02", "2026-12-01 2027-01-01"]],
    ["2026-12-31T12:00:00Z", ["2026-12-01 2026-12-31"]],
    ["2028-03-01T00:00:00Z", ["2028-02-01 2028-02-29"]],
    ["2028-03-01T12:00:00Z", ["2028-02-01 2028-03-01"]],
  ])("never asks for a day that has not begun in the company's time zone: %s", async (at, want) => {
    const now = Date.parse(at);
    // The fake refuses a later day, as Gong does.
    const t = await setup({ at: now, since: new Date(now - 2 * DAY).toISOString() });
    await t.run(statsPass);
    expect(t.ranges()).toEqual(want);
  });

  it("asks for active users, 100 a request", async () => {
    const gong = company();
    for (let i = 0; i < 250; i++) gong.addUser({ id: `u${i}`, emailAddress: `u${i}@example.com` });
    gong.addUser({ id: "left", emailAddress: "left@example.com", active: false });
    const t = await setup({ gong, since: "2026-12-05T00:00:00Z" });
    await t.run(statsPass);
    const users = t.asked(AGGREGATE).map((b) => b.filter.userIds as string[]);
    expect(users.map((u) => u.length)).toEqual([100, 100, 54]);
    expect(new Set(users.flat()).size).toBe(254);
    expect(users.flat()).not.toContain("left");
  });

  it("of a user who left stay, for whom the rules say", async () => {
    const t = await setup();
    t.call("2026-11-12");
    t.call("2026-12-03");
    await t.run(statsPass);
    t.gong.users.find((user) => user.id === "r1")!.active = false;
    t.wait(DAY);
    // Twice: a user missed once keeps the workspace.
    await t.run(peoplePass, peoplePass, statsPass);
    expect(t.keys()).toEqual(["r1:2026-11", "r1:2026-12"]);
    expect(t.readers("r1:2026-11", "aggregateActivity")).toEqual([]);
    t.gong.users.splice(t.gong.users.findIndex((user) => user.id === "r1"), 1);
    await t.run(peoplePass, statsPass);
    expect(t.keys()).toEqual(["r1:2026-11", "r1:2026-12"]);
  });

  it("that Gong no longer gives go, but not when it answers 404", async () => {
    const t = await setup();
    const id = t.call("2026-12-03");
    t.call("2026-12-03", "r2");
    await t.run(statsPass);
    expect(t.keys()).toEqual(["r1:2026-12", "r2:2026-12"]);
    t.gong.deleteCall(id);
    await t.run(statsPass);
    for (const kind of KINDS) expect(t.keys(kind)).toEqual(["r2:2026-12"]);
    t.gong.calls.length = 0;
    await t.run(statsPass);
    for (const kind of KINDS) expect(t.keys(kind)).toEqual(["r2:2026-12"]);
  });

  it.each([
    ["an error", () => new Response("{}", { status: 500 })],
    ["a rate limit", () => { throw new RateLimited(5); }],
  ])("stay after %s, and the run goes on from there", async (_, answer) => {
    const t = await setup();
    const id = t.call("2026-12-03");
    t.call("2026-12-03", "r2");
    await t.run(statsPass);
    t.gong.deleteCall(id);
    t.onRequest((path) => (path === DAILY ? answer() : undefined));
    await expect(t.run(statsPass)).rejects.toThrow();
    for (const kind of KINDS) expect(t.keys(kind)).toHaveLength(2);
    t.onRequest(() => {});
    await t.run(statsPass);
    for (const kind of KINDS) expect(t.keys(kind)).toEqual(["r2:2026-12"]);
  });

  it("are asked for fewer users at a time when an answer is too large", async () => {
    const t = await setup({ since: "2026-12-05T00:00:00Z" });
    for (const user of ["m1", "r1", "r2", "vp"]) t.call("2026-12-03", user);
    await t.run(statsPass);
    t.asked(DAILY);
    t.wait(DAY);
    t.onRequest((path, body) => {
      const { userIds } = body?.filter ?? {};
      const tooLarge = path === DAILY && (userIds.length > 2 || userIds.includes("vp"));
      t.gong.responseLimit = tooLarge ? 10 : 5 << 20;
    });
    await t.run(statsPass);
    expect(t.asked(DAILY).map((b) => b.filter.userIds)).toEqual([
      ["m1", "r1", "r2", "vp"],
      ["m1", "r1"],
      ["r2", "vp"],
      ["r2"],
      ["vp"],
    ]);
    // Too large alone, it stays as it was; the user's others are new.
    expect(t.keys("dailyActivity")).toHaveLength(4);
    expect(t.records("aggregateActivity")["vp:2026-12"].toDateTime).toContain("2026-12-21");
    expect(warnings).toEqual([[expect.stringContaining("too large"), expect.anything()]]);
  });
});

describe("a month that ended", () => {
  it("is not fixed while a record of it was held back", async () => {
    const t = await setup();
    t.call("2026-11-12");
    t.call("2026-12-03");
    let steps = 0;
    while (!(await t.step(statsPass))) if (++steps === 1) t.store.touch(["stats/r1"]);
    // step() applies readers only after each step: November was read with r1's space held.
    expect(t.keys()).toEqual(["r1:2026-12"]);
    t.ranges();
    await t.run(statsPass);
    expect(t.ranges()).toEqual(["2026-12-01 2026-12-20", "2026-11-01 2026-12-01"]);
    expect(t.keys()).toEqual(["r1:2026-11", "r1:2026-12"]);
    await t.run(statsPass);
    expect(t.ranges()).toEqual(["2026-12-01 2026-12-20"]);
  });

  it("is fixed when a record of it was too large for pear", async () => {
    const t = await setup();
    t.call("2026-11-12");
    t.onRequest((path) => {
      if (path !== AGGREGATE) return;
      const item = { userId: "r1", userAggregateActivityStats: "x".repeat(1_000_001) };
      return Response.json({ usersAggregateActivityStats: [item] });
    });
    await t.run(statsPass);
    expect(t.keys()).toEqual([]);
    expect(t.keys("dailyActivity")).toEqual(["r1:2026-11"]);
    expect(warnings).toHaveLength(2);
    t.ranges(DAILY);
    await t.run(statsPass);
    expect(t.ranges(DAILY)).toEqual(["2026-12-01 2026-12-20"]);
  });

  it("is not fixed when Gong has a user's activity, but not by the day", async () => {
    const t = await setup();
    t.call("2026-11-12");
    t.gong.failNext(DAILY, 404, { errors: ["User not found"] });
    t.gong.failNext(DAILY, 404, { errors: ["User not found"] });
    await t.run(statsPass);
    expect(t.keys("dailyActivity")).toEqual([]);
    await t.run(statsPass);
    expect(t.keys("dailyActivity")).toEqual(["r1:2026-11"]);
    t.ranges();
    await t.run(statsPass);
    expect(t.ranges()).toEqual(["2026-12-01 2026-12-20"]);
  });

  it("is read again when pear lost one of its spaces", async () => {
    const t = await setup();
    t.call("2026-11-12");
    t.call("2026-11-12", "r2");
    await t.run(statsPass);
    expect(t.keys()).toEqual(["r1:2026-11", "r2:2026-11"]);
    const [uri] = [...t.h.pear.spaces.keys()].filter((u) => u.endsWith("stats/r1"));
    t.h.pear.spaces.delete(uri!);
    t.store.markMissing("stats/r1");
    expect(t.keys()).toEqual(["r2:2026-11"]);
    await t.make();
    await t.run(statsPass);
    expect(t.keys()).toEqual(["r1:2026-11", "r2:2026-11"]);
    t.ranges();
    await t.run(statsPass);
    expect(t.ranges()).toEqual(["2026-12-01 2026-12-20"]);
  });

  it("is not read again for ever for a user who left before", async () => {
    const t = await setup();
    t.call("2026-11-12");
    await t.run(statsPass);
    t.gong.users.find((user) => user.id === "r1")!.active = false;
    await t.run(peoplePass);
    t.store.markMissing("stats/r1");
    await t.make();
    await t.run(statsPass);
    expect(t.ranges()).toContain("2026-11-01 2026-12-01");
    await t.run(statsPass);
    expect(t.ranges()).toEqual(["2026-12-01 2026-12-20"]);
  });
});

describe("a run that takes days", () => {
  it.each([
    ["statistics", statsPass, AGGREGATE],
    ["coaching", coachingPass, COACHING],
  ])("reads the current month first each day, then goes on where it was: %s", async (...of) => {
    const [, pass, path] = of;
    const gong = company();
    // Three requests' worth of users, and three senior managers.
    for (let i = 0; i < 250; i++) gong.addUser({ id: `u${i}`, emailAddress: `u${i}@example.com` });
    for (const [id, managerId] of [["b1"], ["b2", "b1"], ["b3", "b2"], ["b4", "b3"]]) {
      gong.addUser({ id, emailAddress: `${id}@example.com`, managerId });
    }
    const t = await setup({ gong, since: "2026-08-10T00:00:00Z" });
    const months: string[] = [];
    /** Enough for the current month, and a third of the older ones. */
    for (let day = 0; day < 4; day++) {
      let done = false;
      for (let step = 0; step < 7 && !done; step++) {
        done = await t.step(pass);
        const [range] = t.ranges(path);
        if (range) months.push(range.slice(5, 7));
      }
      t.wait(DAY);
      if (done) break;
      months.push("|");
    }
    const want = "12 12 12 11 11 11 10 | 12 12 12 10 10 09 09 | 12 12 12 09 08 08 08";
    expect(months.join(" ")).toBe(want);
  });
});

describe("coaching", () => {
  /** What Gong should be asked, of each senior manager. */
  const asked = (t: T) => t.asked(COACHING).map((q) => q["manager-id"]);

  it("asks for coaching by senior manager", async () => {
    const t = await setup({ since: "2026-12-05T00:00:00Z" });
    await t.run(coachingPass);
    expect(t.asked(COACHING)).toEqual([
      {
        "workspace-id": "W1",
        "manager-id": "vp",
        from: "2026-12-01T00:00:00Z",
        to: "2026-12-20T00:00:00Z",
      },
    ]);
    expect(t.records("coaching")).toEqual({
      "m1:W1:2026-12": {
        $type: `${NS}.coaching`,
        manager: { id: "m1", emailAddress: "m1@example.com" },
        directReportsMetrics: ["r1", "r2"].map((id) => ({
          report: { id, emailAddress: `${id}@example.com` },
          metrics: { callsListened: [] },
        })),
        fromDateTime: "2026-12-01T00:00:00Z",
        toDateTime: "2026-12-20T00:00:00Z",
        timeZone: "UTC",
        workspaceId: "W1",
      },
    });
  });

  it("asks in every workspace, and not of one who is only their own manager", async () => {
    const gong = company();
    gong.addWorkspace({ id: "W2", name: "Other" });
    gong.addUser({ id: "self", emailAddress: "self@example.com", managerId: "self" });
    // Their manager is no user Gong lists.
    gong.addUser({ id: "x", emailAddress: "x@example.com", managerId: "unknown" });
    gong.addUser({ id: "y", emailAddress: "y@example.com", managerId: "x" });
    const t = await setup({ gong, since: "2026-12-05T00:00:00Z" });
    await t.run(coachingPass);
    expect(asked(t)).toEqual(["vp", "vp"]);
    expect(t.keys("coaching")).toEqual(["m1:W1:2026-12", "m1:W2:2026-12"]);
  });

  it("shows coaching only to those who cover the manager and everyone in it", async () => {
    const gong = company();
    // Covers m1 and r1, but not r2.
    gong.addUser({ id: "lead", emailAddress: "lead@example.com" });
    const own = { permissionLevel: "own", teamLeadIds: [] };
    const access = { permissionLevel: "own", teamLeadIds: ["m1"] };
    gong.addProfile({ callsAccess: own, coachingAccess: access, userIds: ["lead"] });
    const t = await setup({ gong, since: "2026-12-05T00:00:00Z" });
    await t.run(coachingPass);
    const readers = () => t.readers("m1:W1:2026-12", "coaching");
    expect(readers()).toEqual(dids("lead", "m1", "r2", "vp"));
    // Someone who is under nobody the others cover.
    t.onRequest((path) => {
      if (path !== COACHING) return;
      const reports = ["r1", "other"].map((id) => ({ report: { id }, metrics: {} }));
      return Response.json({
        coachingData: [{ manager: { id: "m1" }, directReportsMetrics: reports }],
      });
    });
    await t.run(coachingPass);
    expect(readers()).toEqual(dids("r2"));
    // Nor someone Gong does not name.
    t.onRequest((path) => {
      if (path !== COACHING) return;
      const reports = [{ report: { id: "r1" } }, { metrics: {} }];
      return Response.json({
        coachingData: [{ manager: { id: "m1" }, directReportsMetrics: reports }],
      });
    });
    await t.run(coachingPass);
    expect(readers()).toEqual(dids("r2"));
  });

  it("does not store coaching with nobody in it, and takes out what it had", async () => {
    const t = await setup({ since: "2026-12-05T00:00:00Z" });
    await t.run(coachingPass);
    expect(t.keys("coaching")).toEqual(["m1:W1:2026-12"]);
    t.onRequest((path) => {
      if (path !== COACHING) return;
      return Response.json({ coachingData: [{ manager: { id: "m1" }, directReportsMetrics: [] }] });
    });
    await t.run(coachingPass);
    expect(t.keys("coaching")).toEqual([]);
  });

  it("takes out what it had though pear refuses another record of the month", async () => {
    const t = await setup({ since: "2026-12-05T00:00:00Z" });
    await t.run(coachingPass);
    t.onRequest((path) => {
      if (path !== COACHING) return;
      const directReportsMetrics = [{ report: { id: "r1" }, metrics: {} }];
      return Response.json({ coachingData: [{ manager: { id: "r2" }, directReportsMetrics }] });
    });
    t.refusePuts();
    await expect(t.run(coachingPass)).rejects.toThrow();
    expect(t.keys("coaching")).toEqual([]);
  });

  /** Two senior managers: b1 over b2 over b3, and vp. */
  async function two(since = "2026-12-05T00:00:00Z") {
    const gong = company();
    for (const [id, managerId] of [["b1"], ["b2", "b1"], ["b3", "b2"]]) {
      gong.addUser({ id, emailAddress: `${id}@example.com`, managerId });
    }
    const t = await setup({ gong, since });
    await t.run(coachingPass);
    t.gong.requests.length = 0;
    return t;
  }

  it("keeps a manager's record when they move from one senior manager to another", async () => {
    const t = await two();
    expect(t.keys("coaching")).toEqual(["b2:W1:2026-12", "m1:W1:2026-12"]);
    t.gong.users.find((user) => user.id === "m1")!.managerId = "b1";
    await t.run(peoplePass);
    t.onPoint((when, what) => {
      if (when === "after" && what === "putRecords") expect(t.keys("coaching")).toContain("m1:W1:2026-12");
    });
    await t.run(coachingPass);
    expect(t.keys("coaching")).toEqual(["b2:W1:2026-12", "m1:W1:2026-12"]);
  });

  it.each([
    ["an error", () => new Response("{}", { status: 500 })],
    ["a rate limit", () => { throw new RateLimited(5); }],
  ])("takes nothing out when it ends in %s", async (_, answer) => {
    const t = await two();
    t.gong.users.find((user) => user.id === "b3")!.managerId = undefined;
    t.onRequest((path) => {
      if (path === COACHING && t.gong.requests.length > 0) return answer();
    });
    await expect(t.run(coachingPass)).rejects.toThrow();
    expect(t.keys("coaching")).toHaveLength(2);
    t.onRequest(() => {});
    await t.run(coachingPass);
    expect(t.keys("coaching")).toEqual(["m1:W1:2026-12"]);
  });

  it.each(["too large", "refused"])("goes on past one answer %s, taking nothing out", async (how) => {
    const t = await two("2026-11-10T00:00:00Z");
    t.wait(DAY);
    t.gong.users.find((user) => user.id === "b3")!.managerId = undefined;
    let first = true;
    t.onRequest((path) => {
      t.gong.responseLimit = 5 << 20;
      if (path !== COACHING || !first) return;
      first = false;
      if (how === "refused") return Response.json({ errors: ["No"] }, { status: 400 });
      t.gong.responseLimit = 10;
    });
    await t.run(coachingPass);
    expect(t.keys("coaching")).toHaveLength(4);
    expect(t.records("coaching")["m1:W1:2026-12"].toDateTime).toContain("2026-12-21");
    expect(warnings).toHaveLength(1);
  });

  it("asks for a month no more after refusals on 5 days, but for the current one", async () => {
    const t = await two("2026-12-05T00:00:00Z");
    t.store.setSince("2026-11-10T00:00:00Z");
    let n = 0;
    t.onRequest((path) => {
      // b1's, the first of the two.
      if (path === COACHING && n++ % 2 === 0) return Response.json({}, { status: 400 });
    });
    const asked: number[] = [];
    for (let day = 0; day < 7; day++) {
      // More than once a day counts once.
      for (let i = 0; i < 2; i++) await t.run(coachingPass);
      asked.push(t.ranges(COACHING).length);
      t.wait(DAY);
    }
    expect(asked).toEqual([2, 2, 2, 2, 2, 1, 1]);
    // The answers there were are here.
    expect(t.keys("coaching")).toEqual(["b2:W1:2026-12", "m1:W1:2026-11", "m1:W1:2026-12"]);
  });

  it("fixes a month only when reading it took nothing out", async () => {
    const t = await setup({ at: Date.parse("2026-12-02T12:00:00Z") });
    await t.run(coachingPass);
    t.gong.users.find((user) => user.id === "m1")!.managerId = undefined;
    t.asked(COACHING);
    // The list of users is older than what Gong now says: perhaps m1 is under someone else.
    for (const want of [2, 2, 1]) {
      t.wait(DAY);
      await t.run(coachingPass);
      expect(t.ranges(COACHING)).toHaveLength(want);
    }
    expect(t.keys("coaching")).toEqual([]);
  });

  it("asks nothing, and takes nothing out, when nobody is a senior manager", async () => {
    const t = await two();
    for (const user of t.gong.users) user.managerId = undefined;
    await t.run(peoplePass);
    t.gong.requests.length = 0;
    await t.run(coachingPass);
    expect(asked(t)).toEqual([]);
    expect(t.keys("coaching")).toHaveLength(2);
  });
});

describe("a crash at any point", () => {
  it.each([
    ["statistics", statsPass, KINDS],
    ["coaching", coachingPass, ["coaching"]],
  ] as [string, Pass, string[]][])("ends the same: %s", async (_, pass, kinds) => {
    /** Read a day before; since then there was more, less, and the next month's third day came. */
    const changed = async () => {
      const t = await setup({ at: Date.parse("2026-12-02T12:00:00Z") });
      const gone = t.call("2026-11-12", "r2");
      t.call("2026-11-13");
      t.gong.addUser({ id: "m2", emailAddress: "m2@example.com", managerId: "vp" });
      t.gong.addUser({ id: "r3", emailAddress: "r3@example.com", managerId: "m2" });
      t.h.state.setIdentities({ ...t.h.state.identities() });
      await t.run(peoplePass, pass);
      t.gong.deleteCall(gone);
      t.call("2026-11-14");
      t.gong.users.find((user) => user.id === "r3")!.managerId = undefined;
      t.wait(DAY);
      return t;
    };
    const finish = async (t: Awaited<ReturnType<typeof changed>>) => {
      await t.run(pass);
      // For coaching, a month that lost a record is read once more.
      await t.run(pass);
      t.gong.requests.length = 0;
      await t.run(pass);
      const paths = t.gong.requests.length;
      return { records: kinds.map((kind) => t.records(kind)), paths };
    };
    const want = await finish(await changed());
    expect(Object.keys(want.records[0]!).length).toBeGreaterThan(0);
    let points = 0;
    for (let failAt = 1; ; failAt++) {
      const t = await changed();
      let at = 0;
      let failed = "";
      t.onPoint((when, what) => {
        if (when === "before" || what.startsWith("/") || ++at !== failAt) return;
        failed = what;
        throw new Error("crash");
      });
      await t.run(pass).catch((err: Error) => expect(err.message).toBe("crash"));
      t.onPoint(() => {});
      if (!failed) break;
      points++;
      await t.apply();
      expect(await finish(t), `crashed after ${failed}`).toEqual(want);
    }
    expect(points).toBeGreaterThan(20);
  }, 60_000);
});
