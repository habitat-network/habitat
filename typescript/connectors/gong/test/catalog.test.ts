import { describe, expect, it } from "vitest";

import { ConnectionUnavailable, PearError, RateLimited } from "@habitat-network/connector-sdk";

import { catalogPass, firstTasksPass, tasksPass } from "../src/catalog.ts";
import { peoplePass } from "../src/people.ts";
import { NS, SpacesMissing } from "../src/spaces.ts";
import type { FakeGong } from "../src/testing/fake-gong.ts";
import { addProfile, company, DAY, did, dids, setup as start, warnings } from "./steps.ts";

const FLOWS = "/v2/flows";
const STEPS = "/v2/flows/steps";
const TASKS = "/v2/tasks";
const TRACKERS = "/v2/settings/trackers";
const SCORECARDS = "/v2/settings/scorecards";
const OUTCOMES = "/v2/call-outcomes";
const EVERYONE = dids("m1", "r1", "r2", "vp");

type T = Awaited<ReturnType<typeof setup>>;

/** The company of the other tests, with a second workspace where only r1 and r2 have a profile. */
function twoWorkspaces() {
  const gong = company();
  gong.addWorkspace({ id: "W2", name: "Second" });
  addProfile(gong, "own", ["r1", "r2"], "W2");
  return gong;
}

async function setup(gong: FakeGong = twoWorkspaces()) {
  const t = await start(gong);
  return {
    ...t,
    /** The ids of the records of a kind. */
    held: (kind: string) => Object.keys(t.records(`${NS}.${kind}`)),
    of: (kind: string, rkey: string) => t.readers(rkey, `${NS}.${kind}`),
    /** The next day's run, past what it reports. */
    async nextDay(pass = catalogPass) {
      t.wait(DAY);
      return t.runOn(pass);
    },
    /** Whom flows were asked for, and tasks: "user workspace". */
    listers: () => t.asked(FLOWS).map((q) => q.flowOwnerEmail.split("@")[0]),
    taskLists: () => t.asked(TASKS).map(({ filter: f }) => `${f.userId} ${f.workspaceId}`),
    engage(...users: string[]) {
      for (const user of gong.users) user.engage = users.includes(user.id);
    },
    /** More users, without Gong Engage, with a profile in the first workspace. */
    async addWithout(count: number) {
      const ids = Array.from({ length: count }, (_, i) => `u${i + 10}`);
      for (const id of ids) {
        t.gong.addUser({ id, emailAddress: `${id}@example.com`, engage: false });
      }
      addProfile(t.gong, "own", ids);
      await t.run(peoplePass);
      return ids;
    },
    link: (...users: string[]) =>
      t.h.state.setIdentities(Object.fromEntries(users.map((user) => [user, did(user)]))),
  };
}

/** One of everything the catalog mirrors, but the workspaces and users of setup. */
function settle(gong: FakeGong) {
  const { keywordTrackers, aiTrackers, scorecards, briefs, outcomes } = gong.settings;
  keywordTrackers.push({ trackerId: "k1", trackerName: "Price", workspaceId: "W1" });
  aiTrackers.push({ trackerId: "a1", trackerName: "Risk", workspaceId: "W2" });
  scorecards.push({ scorecardId: "s1", workspaceId: "W1", questions: [] });
  briefs.push({ briefId: "b1", briefName: "Handover", workspaceId: "W2" });
  outcomes.push({ callOutcome: "Connected", displayOrder: 1 });
  gong.addFlow({ id: "f1", name: "Outreach" });
}

/** Each list: its path, what holds its items in the fake, and one kind of record from it. */
const LISTS = [
  ["workspaces", "/v2/workspaces", (g: FakeGong) => g.workspaces, "workspace", "W2"],
  ["trackers", TRACKERS, (g: FakeGong) => g.settings.keywordTrackers, "keywordTracker", "k1"],
  ["AI trackers", TRACKERS, (g: FakeGong) => g.settings.aiTrackers, "aiTracker", "a1"],
  ["scorecards", SCORECARDS, (g: FakeGong) => g.settings.scorecards, "scorecard", "s1"],
  ["briefs", "/v2/settings/briefs", (g: FakeGong) => g.settings.briefs, "briefType", "b1"],
  ["outcomes", OUTCOMES, (g: FakeGong) => g.settings.outcomes, "callOutcome", "Connected"],
  ["users", "/v2/users", (g: FakeGong) => g.users, "user", "r2"],
  ["flows", FLOWS, (g: FakeGong) => g.flows, "flow", "f1"],
] as const;

/** How a list can fail, and whether that is reported on the connectors page. */
const FAILURES: [string, () => Response, reported: boolean][] = [
  ["a 400", () => refusal(400), false],
  ["a 403", () => refusal(403), false],
  ["a 404", () => refusal(404), false],
  ["a 403 not of Gong's", () => blocked(), true],
  ["a 401", () => refusal(401), true],
  ["a 500", () => refusal(500), true],
  ["another shape", () => Response.json({ things: [] }), true],
  ["no JSON", () => new Response("<html>"), true],
];
const refusal = (status: number) => Response.json({ errors: ["No"] }, { status });
/** As a firewall answers, or a wrong host. */
const blocked = () => new Response("<html>Blocked</html>", { status: 403 });

describe("the catalog", () => {
  it("puts each workspace's settings in its catalog, read by those with a profile there", async () => {
    const t = await setup();
    settle(t.gong);
    await t.run(catalogPass);
    const there = dids("r1", "r2");
    for (const [kind, rkey, readers] of [
      ["workspace", "W1", EVERYONE],
      ["workspace", "W2", there],
      ["keywordTracker", "k1", EVERYONE],
      ["aiTracker", "a1", there],
      ["scorecard", "s1", EVERYONE],
      ["briefType", "b1", there],
    ] as const) {
      expect(t.of(kind, rkey), `${kind} ${rkey}`).toEqual(readers);
    }
    expect(t.where("a1", `${NS}.aiTracker`)).toEqual(t.where("W2", `${NS}.workspace`));
    // As Gong sent it: nothing of the connector's own but its type.
    expect(t.records(`${NS}.aiTracker`).a1).toEqual({
      $type: `${NS}.aiTracker`,
      trackerId: "a1",
      trackerName: "Risk",
      workspaceId: "W2",
    });
  });

  it("puts users, call outcomes and company flows in the company's catalog", async () => {
    const gong = twoWorkspaces();
    gong.addUser({ id: "left", emailAddress: "left@example.com", active: false });
    gong.addUser({ id: "new", emailAddress: "new@example.com", phoneNumber: null });
    const t = await setup(gong);
    settle(gong);
    Object.assign(gong.flows[0]!, { folderName: "Sales", steps: [{ id: "1", stepOrder: 1 }] });
    await t.run(catalogPass);
    expect(t.held("user")).toEqual(["left", "m1", "new", "r1", "r2", "vp"]);
    // Not by the new user, who has no profile anywhere.
    for (const [kind, id] of [["user", "left"], ["callOutcome", "Connected"], ["flow", "f1"]]) {
      expect(t.of(kind!, id!), kind).toEqual(EVERYONE);
    }
    expect(t.records(`${NS}.user`).new).toEqual({
      $type: `${NS}.user`,
      id: "new",
      emailAddress: "new@example.com",
      active: true,
    });
    expect(t.records(`${NS}.flow`).f1).toEqual({
      $type: `${NS}.flow`,
      id: "f1",
      name: "Outreach",
      visibility: "Company",
      folderName: "Sales",
      steps: [{ id: "1", stepOrder: 1 }],
    });
  });

  it("asks Gong once a list, and writes nothing that is unchanged", async () => {
    const t = await setup();
    settle(t.gong);
    await t.run(catalogPass);
    // Six lists, two workspaces' flows, and the steps of one.
    expect(t.gong.requests).toHaveLength(9);
    t.h.pear.calls.length = 0;
    expect(await t.nextDay()).toEqual([]);
    expect(t.h.pear.calls).toEqual([]);
  });

  it.each([
    ["Left a message / é", "Left~20~a~20~message~20~~2f~~20~~e9~"],
    [".", /^~[0-9a-f]{32}$/],
    ["..", /^~[0-9a-f]{32}$/],
    ["é".repeat(300), /^~[0-9a-f]{32}$/],
  ])("gives the call outcome %j a key pear takes", async (callOutcome, key) => {
    const t = await setup();
    t.gong.settings.outcomes.push({ callOutcome });
    await t.run(catalogPass);
    const [rkey] = t.held("callOutcome");
    expect(rkey).toEqual(typeof key === "string" ? key : expect.stringMatching(key));
    expect(t.records(`${NS}.callOutcome`)[rkey!]).toMatchObject({ callOutcome });
    t.gong.settings.outcomes.length = 0;
    await t.nextDay();
    expect(t.held("callOutcome")).toEqual([]);
  });

  it("skips a setting that names no workspace, or one that is not known", async () => {
    const t = await setup();
    t.gong.settings.keywordTrackers.push(
      { trackerId: "none" },
      { trackerId: "null", workspaceId: null },
      { trackerId: "other", workspaceId: "W9" },
      { trackerId: "good", workspaceId: "W1" },
    );
    expect(await t.runOn(catalogPass)).toEqual([]);
    expect(t.held("keywordTracker")).toEqual(["good"]);
  });

  it("takes a setting that moved along, also to a workspace not known", async () => {
    const t = await setup();
    settle(t.gong);
    await t.run(catalogPass);
    const [tracker] = t.gong.settings.keywordTrackers;
    tracker!.workspaceId = "W2";
    await t.nextDay();
    expect(t.of("keywordTracker", "k1")).toEqual(dids("r1", "r2"));
    tracker!.workspaceId = "W9";
    await t.nextDay();
    expect(t.held("keywordTracker")).toEqual([]);
  });

  it("leaves out a record too large for pear, and says so", async () => {
    const t = await setup();
    settle(t.gong);
    t.gong.settings.keywordTrackers.push({
      trackerId: "big",
      workspaceId: "W1",
      filterQuery: "x".repeat(1_000_001),
    });
    await t.run(catalogPass);
    expect(t.held("keywordTracker")).toEqual(["k1"]);
    expect(warnings).toEqual([
      ["gong connector: record too large for pear", expect.objectContaining({ id: "big" })],
    ]);
  });

  it("writes the next day what was held back", async () => {
    const t = await setup();
    settle(t.gong);
    await t.run(catalogPass);
    const { key } = t.store.spaces("catalog").find((s) => s.key.endsWith("W1"))!;
    t.gong.settings.keywordTrackers.push({ trackerId: "k2", workspaceId: "W1" });
    t.onPoint((_, what) => {
      if (what === "/v2/settings/trackers") t.store.touch([key]);
    });
    await t.nextDay();
    expect(t.held("keywordTracker")).toEqual(["k1"]);
    t.onPoint(() => {});
    await t.nextDay();
    expect(t.held("keywordTracker")).toEqual(["k1", "k2"]);
  });
});

describe("what Gong no longer lists", () => {
  it.each(LISTS)("goes: %s", async (_, __, of, kind, rkey) => {
    const t = await setup();
    settle(t.gong);
    await t.run(catalogPass);
    expect(t.held(kind)).toContain(rkey);
    const had = t.held(kind).length;
    of(t.gong).splice(of(t.gong).findLastIndex((item) => Object.values(item).includes(rkey)), 1);
    expect(await t.nextDay()).toEqual([]);
    expect(t.held(kind)).not.toContain(rkey);
    expect(t.held(kind)).toHaveLength(had - 1);
  });

  describe.each(FAILURES)("stays after %s", (_, answer, reported) => {
    it.each(LISTS)("when listing %s, and the other lists go on", async (_, path, of, kind, rkey) => {
      const t = await setup();
      settle(t.gong);
      await t.run(catalogPass);
      const before = t.held(kind);
      // Asked for by id, a flow that Gong no longer has would rightly go.
      for (const [, its, all] of LISTS) if (its !== FLOWS || path !== FLOWS) all(t.gong).splice(0);
      t.onRequest((asked) => (asked === path ? answer() : undefined));
      t.engage();
      const errors = await t.nextDay();
      expect(t.held(kind)).toEqual(before);
      expect(before).toContain(rkey);
      for (const [, other, , theirs] of LISTS) {
        // Nobody is left to list flows as.
        if (other !== path && other !== FLOWS) expect(t.held(theirs), theirs).toEqual([]);
      }
      // Tried once more an hour later.
      expect(errors).toEqual(Array(reported ? 2 : 0).fill(expect.stringContaining(path)));
    });
  });

  it("stays after an answer too large", async () => {
    const t = await setup();
    settle(t.gong);
    await t.run(catalogPass);
    t.gong.settings.keywordTrackers.length = 0;
    t.gong.settings.scorecards.length = 0;
    t.onRequest((path) => {
      t.gong.responseLimit = path === "/v2/settings/trackers" ? 10 : 5 << 20;
    });
    expect(await t.nextDay()).toEqual([]);
    expect(t.held("keywordTracker")).toEqual(["k1"]);
    expect(t.held("scorecard")).toEqual([]);
    expect(warnings).toEqual([
      ["gong connector: answer too large for pear's proxy", expect.anything()],
    ]);
  });

  it("stays while Gong limits requests, and the run goes on after that", async () => {
    const t = await setup();
    settle(t.gong);
    await t.run(catalogPass);
    t.gong.settings.keywordTrackers.length = 0;
    t.onRequest((path) => {
      if (path === "/v2/settings/trackers") throw new RateLimited(5);
    });
    t.wait(DAY);
    await expect(t.run(catalogPass)).rejects.toBeInstanceOf(RateLimited);
    expect(t.held("keywordTracker")).toEqual(["k1"]);
    t.onRequest(() => {});
    t.gong.requests.length = 0;
    await t.run(catalogPass);
    expect(t.held("keywordTracker")).toEqual([]);
    // Not the workspaces again.
    expect(t.gong.requests[0]!.path).toBe("/v2/settings/trackers");
  });

  it("has a list that failed read an hour later", async () => {
    const t = await setup();
    settle(t.gong);
    t.gong.failNext("/v2/settings/trackers", 500);
    await expect(t.run(catalogPass)).rejects.toThrow("/v2/settings/trackers: HTTP 500");
    expect(t.held("keywordTracker")).toEqual([]);
    expect(t.held("scorecard")).toEqual(["s1"]);
    t.gong.requests.length = 0;
    await t.run(catalogPass);
    expect(t.held("keywordTracker")).toEqual(["k1"]);
    expect(t.gong.requests).toHaveLength(1);
  });

  it("stays when an item has no id any more, or no setting names its workspace", async () => {
    const t = await setup();
    settle(t.gong);
    t.gong.settings.briefs.push({ briefId: "b2", workspaceId: "W1" });
    await t.run(catalogPass);
    t.gong.settings.briefs = undefined!;
    Object.assign(t.gong.settings, {
      briefs: [{ id: "b1", workspaceId: "W2" }, null, { briefId: "b3", workspaceId: "W1" }],
      keywordTrackers: [{ trackerId: "k1", workspace: "W1" }],
    });
    t.onRequest((path) => {
      // The fake filters what it lists, and has no use for null.
      if (path === "/v2/settings/briefs") return Response.json({ briefs: t.gong.settings.briefs });
    });
    const errors = await t.nextDay();
    expect(errors[0]).toContain("briefs");
    expect(t.held("briefType")).toEqual(["b1", "b2", "b3"]);
    expect(t.held("keywordTracker")).toEqual(["k1"]);
  });
});

describe("a list of several pages", () => {
  async function paged() {
    const t = await setup();
    t.gong.pageSize = 2;
    await t.run(catalogPass);
    // On the first page, so that the rest shift.
    t.gong.users.splice(0, 1);
    for (const id of ["u1", "u2"]) t.gong.addUser({ id, emailAddress: `${id}@example.com` });
    t.wait(DAY);
    /** Steps until so many pages of users were asked for. */
    const pages = async (n: number) => {
      const seen = () => t.gong.requests.filter((r) => r.path.startsWith("/v2/users")).length;
      t.gong.requests.length = 0;
      while (seen() < n) expect(await t.step(catalogPass)).toBe(false);
    };
    return { ...t, pages };
  }

  it("takes out what is gone after the last one only", async () => {
    const t = await paged();
    await t.pages(2);
    expect(t.held("user")).toEqual(["m1", "r1", "r2", "u1", "vp"]);
    await t.run(catalogPass);
    expect(t.held("user")).toEqual(["m1", "r1", "r2", "u1", "u2"]);
  });

  it("takes nothing out when a later one fails", async () => {
    const t = await paged();
    t.onRequest((path) => {
      const last = t.gong.requests.at(-1)?.path ?? "";
      if (path === "/v2/users" && last.startsWith("/v2/users")) return refusal(500);
    });
    expect((await t.runOn(catalogPass)).length).toBeGreaterThan(0);
    expect(t.held("user")).toContain("vp");
  });

  it("starts again when its cursor expired overnight, and reports one always refused", async () => {
    const t = await paged();
    await t.pages(1);
    t.gong.expireCursors();
    expect(await t.runOn(catalogPass)).toEqual([]);
    expect(t.held("user")).toEqual(["m1", "r1", "r2", "u1", "u2"]);

    t.gong.users.splice(0, 1);
    t.onRequest((path) => {
      if (path === "/v2/users") t.gong.expireCursors();
    });
    expect((await t.nextDay())[0]).toContain("/v2/users");
    expect(t.held("user")).toContain("m1");
  });
});

describe("flows", () => {
  it("mirrors no personal or shared flow, nor one of a visibility not known", async () => {
    const t = await setup();
    const owner = "m1@example.com";
    for (const visibility of ["Personal", "Shared", "Team", "company", undefined, null]) {
      t.gong.addFlow({ visibility: visibility as string, owner });
    }
    const id = t.gong.addFlow({ name: "Open" });
    // Whatever a listing returns.
    t.onRequest((path) => {
      if (path !== FLOWS) return;
      const flows = t.gong.flows.map(({ steps: _, ...flow }) => flow);
      return Response.json({ flows, records: {} });
    });
    await t.run(catalogPass);
    expect(t.held("flow")).toEqual([id]);
    // Nor are the steps of the others asked for.
    expect(t.asked(STEPS).map((body) => body.flowIds)).toEqual([[id], [id]]);
  });

  it.each(["Personal", undefined])("takes out one whose visibility is now %s", async (visibility) => {
    const t = await setup();
    const [closed, open] = [t.gong.addFlow({}), t.gong.addFlow({})];
    await t.run(catalogPass);
    expect(t.held("flow")).toEqual([closed, open]);
    // As the owner sees it. At once, though the listing then fails.
    Object.assign(t.gong.flows[0]!, { visibility, owner: "m1@example.com" });
    t.onRequest((path) => (path === STEPS ? refusal(500) : undefined));
    if (!visibility) {
      t.onRequest((path) => {
        if (path === STEPS) return refusal(500);
        if (path === FLOWS) return Response.json({ flows: [{ id: closed }, { id: open }] });
      });
    }
    await t.nextDay();
    expect(t.held("flow")).not.toContain(closed);
  });

  it("goes by the steps' answer when that names another visibility", async () => {
    const t = await setup();
    const id = t.gong.addFlow({});
    t.onRequest((path) => {
      if (path === STEPS) return Response.json({ flows: [{ id, visibility: "Personal" }] });
    });
    await t.run(catalogPass);
    expect(t.held("flow")).toEqual([]);
  });

  it("leaves one whose steps are too large, and mirrors the others", async () => {
    const t = await setup();
    const ids = [1, 2, 3].map((n) => t.gong.addFlow({ name: `Flow ${n}` }));
    await t.run(catalogPass);
    t.gong.flows[0]!.name = "Renamed";
    t.gong.flows[1]!.steps.push({ body: "x".repeat(5 << 20) });
    expect(await t.nextDay()).toEqual([]);
    expect(t.held("flow")).toEqual(ids);
    expect(t.records(`${NS}.flow`)[ids[0]!].name).toBe("Renamed");
    expect(warnings).toContainEqual([
      "gong connector: answer too large for pear's proxy",
      expect.objectContaining({ id: ids[1] }),
    ]);
  });

  it("takes along those of a workspace that is gone", async () => {
    const t = await setup();
    const [, kept] = [t.gong.addFlow({ workspaceId: "W2" }), t.gong.addFlow({})];
    await t.run(catalogPass);
    expect(t.held("flow")).toHaveLength(2);
    t.gong.workspaces.pop();
    await t.run(peoplePass);
    await t.nextDay();
    expect(t.held("flow")).toEqual([kept]);
  });

  it("keeps one that moved to another workspace", async () => {
    const t = await setup();
    const id = t.gong.addFlow({});
    await t.run(catalogPass);
    for (const workspaceId of ["W2", "W1"]) {
      t.gong.flows[0]!.workspaceId = workspaceId;
      await t.nextDay();
      await t.nextDay();
      expect(t.held("flow")).toEqual([id]);
    }
  });
});

describe("whom flows are listed as", () => {
  it("is looked for among users with Gong Engage, and remembered", async () => {
    const t = await setup(company());
    const id = t.gong.addFlow({});
    t.engage("r2");
    await t.run(catalogPass);
    expect(t.listers()).toEqual(["m1", "r1", "r2"]);
    expect(t.held("flow")).toEqual([id]);
    await t.nextDay();
    expect(t.listers()).toEqual(["r2"]);
  });

  it.each(["is deactivated", "loses Engage", "has no address"])(
    "is another when that one %s, and nothing is lost",
    async (what) => {
      const t = await setup(company());
      const id = t.gong.addFlow({});
      t.engage("r1", "vp");
      await t.run(catalogPass);
      expect(t.listers()).toEqual(["m1", "r1"]);
      const r1 = t.gong.users.find((u) => u.id === "r1")!;
      if (what === "is deactivated") r1.active = false;
      else if (what === "loses Engage") r1.engage = false;
      else r1.emailAddress = "";
      await t.run(peoplePass);
      const steps: string[][] = [];
      t.onPoint(() => void steps.push(t.held("flow")));
      await t.nextDay();
      expect(new Set(steps.flat())).toEqual(new Set([id]));
      // m1 had none yesterday.
      expect(t.listers()).toEqual(what === "loses Engage" ? ["r1", "r2", "vp"] : ["r2", "vp"]);
      expect(t.held("flow")).toEqual([id]);
    },
  );

  it("is looked for among at most 10 a run, others each day, the same after a week", async () => {
    const gong = company();
    const more = Array.from({ length: 21 }, (_, i) => `u${i + 10}`);
    for (const id of more) gong.addUser({ id, emailAddress: `${id}@example.com` });
    addProfile(gong, "own", more);
    const t = await setup(gong);
    t.engage();
    const all = ["m1", "r1", "r2", ...more, "vp"];
    await t.run(catalogPass);
    expect(t.listers()).toEqual(all.slice(0, 10));
    await t.nextDay();
    expect(t.listers()).toEqual(all.slice(10, 20));
    await t.nextDay();
    expect(t.listers()).toEqual(all.slice(20));
    for (let day = 3; day < 7; day++) await t.nextDay();
    expect(t.listers()).toEqual([]);
    await t.nextDay();
    expect(t.listers()).toEqual(all.slice(0, 10));
  });

  it("is someone with a profile in the workspace", async () => {
    const t = await setup();
    t.gong.addFlow({ workspaceId: "W2" });
    await t.run(catalogPass);
    const asked = t.asked(FLOWS).map((q) => `${q.flowOwnerEmail.split("@")[0]} ${q.workspaceId}`);
    expect(asked.sort()).toEqual(["m1 W1", "r1 W2"]);
    expect(t.held("flow")).toHaveLength(1);
  });

  it("is found in a workspace though another has only users without Engage", async () => {
    const t = await setup();
    await t.addWithout(75);
    t.engage("r2");
    t.gong.profiles.find((p) => p.userIds.includes("r2"))!.userIds = [];
    await t.run(peoplePass, peoplePass);
    const id = t.gong.addFlow({ workspaceId: "W2" });
    await t.run(catalogPass);
    expect(t.listers().length).toBeLessThanOrEqual(11);
    expect(t.held("flow")).toEqual([id]);
    // Known now, whatever the others use up. And it is no longer the company's.
    Object.assign(t.gong.flows[0]!, { visibility: "Personal", owner: "r2@example.com" });
    await t.nextDay();
    expect(t.listers()[0]).toBe("r2");
    expect(t.held("flow")).toEqual([]);
  });

  it("is looked for in all of many workspaces within some days", async () => {
    const gong = company();
    for (let i = 10; i < 32; i++) {
      gong.addWorkspace({ id: `X${i}`, name: "More" });
      const users = Array.from({ length: 20 }, (_, n) => `x${i}-${n + 10}`);
      for (const id of users) {
        gong.addUser({ id, emailAddress: `${id}@example.com`, engage: false });
      }
      addProfile(gong, "own", users, `X${i}`);
    }
    const t = await setup(gong);
    t.engage();
    const asked = new Set<string>();
    for (let day = 0; day < 23; day++) {
      await t.nextDay();
      const lists = t.asked(FLOWS);
      expect(lists).toHaveLength(10);
      for (const { workspaceId } of lists) asked.add(workspaceId);
    }
    expect(asked.size).toBe(23);
  });

  it("is another one known when Gong refuses the addresses of three", async () => {
    const t = await setup(company());
    const id = t.gong.addFlow({});
    for (const user of ["m1", "r1", "r2", "vp"]) t.store.setEngage(user, true);
    const asked: string[] = [];
    t.onRequest((path, _, query) => {
      if (path !== FLOWS) return;
      const user = query.get("flowOwnerEmail")!.split("@")[0]!;
      asked.push(user);
      if (user !== "vp") return refusal(400);
    });
    await t.nextDay();
    expect(asked).toEqual(["m1", "r1", "r2"]);
    asked.length = 0;
    await t.nextDay();
    expect(asked).toEqual(["vp"]);
    expect(t.held("flow")).toEqual([id]);
  });

  it("is still the same after Gong once refused the address", async () => {
    const t = await setup(company());
    t.engage("r2");
    await t.run(catalogPass);
    let refused = 0;
    t.onRequest((path) => (path === FLOWS && refused++ === 0 ? refusal(400) : undefined));
    await t.nextDay();
    await t.addWithout(5);
    t.listers();
    await t.nextDay();
    expect(t.listers()).toEqual(["r2"]);
  });

  it("is not asked without end when Gong refuses all who have Engage", async () => {
    const t = await setup();
    const more = await t.addWithout(20);
    for (const user of ["m1", "r1", "r2", "vp", ...more]) t.store.setEngage(user, true);
    t.onRequest((path) => (path === FLOWS ? refusal(400) : undefined));
    let asked = 0;
    t.onPoint((when, what) => void (when === "before" && what === FLOWS && asked++));
    expect(await t.runOn(catalogPass)).toEqual([]);
    expect(asked).toBeLessThanOrEqual(6);
  });

  it("is another the next day when Gong refuses the address", async () => {
    const t = await setup(company());
    const id = t.gong.addFlow({});
    let refused = 0;
    t.onRequest((path) => (path === FLOWS && refused++ === 0 ? refusal(400) : undefined));
    await t.run(catalogPass);
    expect(t.held("flow")).toEqual([id]);
    t.listers();
    await t.nextDay();
    expect(t.listers()).toEqual(["r1"]);
  });
});

describe("flows of a workspace without anyone to list them as", () => {
  async function lost(count = 1) {
    const t = await setup();
    const ids = Array.from({ length: count }, () => t.gong.addFlow({ workspaceId: "W2" }));
    const other = t.gong.addFlow({});
    await t.run(catalogPass);
    expect(t.held("flow")).toEqual([...ids, other]);
    // r1 and r2 are in both. Now nobody of the second has it.
    t.engage("vp", "m1");
    t.asked(FLOWS);
    return { ...t, ids, other };
  }

  it("are asked for by id, 20 at a time, and go once not the company's or gone", async () => {
    const t = await lost(25);
    t.gong.flows[0]!.visibility = "Personal";
    t.gong.flows[1]!.visibility = undefined!;
    t.gong.flows.splice(2, 1);
    let steps = 0;
    t.onPoint((when, what) => void (when === "before" && what === STEPS && steps++));
    expect(await t.nextDay()).toEqual([]);
    expect(t.held("flow")).toEqual([...t.ids.slice(3), t.other]);
    // One for the other workspace, two here, and one more as Gong names the one that is gone.
    expect(steps).toBe(4);
  });

  it.each(FAILURES)("stay after %s", async (_, answer, reported) => {
    const t = await lost();
    t.onRequest((path, body) => {
      if (path === STEPS && body.flowIds.includes(t.ids[0])) return answer();
    });
    const errors = await t.nextDay();
    // Gong's words for an id it does not have.
    if (answer().status === 404) expect(t.held("flow")).toEqual([t.other]);
    else expect(t.held("flow")).toEqual([...t.ids, t.other]);
    expect(errors).toHaveLength(reported ? 2 : 0);
  });
});

it("a flow asked for by id whose answer is too large stays", async () => {
  const t = await setup();
  const id = t.gong.addFlow({});
  await t.run(catalogPass);
  t.engage();
  t.onPoint((when, what) => {
    if (what === STEPS) t.gong.responseLimit = when === "before" ? 5 : Infinity;
  });
  expect(await t.nextDay()).toEqual([]);
  expect(t.held("flow")).toEqual([id]);
  expect(warnings.length).toBeGreaterThan(0);
});

it("a flow is checked by id when listing its workspace fails", async () => {
  const t = await setup();
  const [mine, open] = [t.gong.addFlow({}), t.gong.addFlow({})];
  await t.run(catalogPass);
  Object.assign(t.gong.flows[0]!, { visibility: "Personal", owner: "m1@example.com" });
  t.onRequest((path) => (path === FLOWS ? refusal(500) : undefined));
  const errors = await t.nextDay();
  expect(t.held("flow")).not.toContain(mine);
  expect(t.held("flow")).toEqual([open]);
  // For each of the two workspaces, and that is still said.
  expect(errors).toHaveLength(2);
  for (const error of errors) expect(error.split("; ")).toHaveLength(2);

  t.onRequest((path) => (path === FLOWS || path === STEPS ? refusal(500) : undefined));
  for (const error of await t.nextDay()) expect(error.split("; ")).toHaveLength(2);
  expect(t.held("flow")).toEqual([open]);
});

it("what a list no longer has goes though pear fails another of its records", async () => {
  const t = await setup();
  settle(t.gong);
  t.engage("r1");
  t.gong.addFlow({ id: "f2", name: "Second" });
  await t.run(catalogPass);
  t.gong.settings.outcomes.splice(0, 1, { callOutcome: "Busy", displayOrder: 1 });
  t.failPuts();
  await expect(t.nextDay()).rejects.toThrow();
  expect(t.held("callOutcome")).toEqual([]);
});

it("goes on past a record that pear refuses, to the lists after it", async () => {
  const t = await setup();
  settle(t.gong);
  t.gong.settings.outcomes.push({ callOutcome: "Busy", displayOrder: 2 });
  t.engage("r1");
  await t.run(catalogPass);
  for (const outcome of t.gong.settings.outcomes) outcome.isPositive = true;
  t.gong.flows.length = 0;
  t.refuse("Busy");
  expect(await t.nextDay()).toEqual([]);
  expect(t.held("callOutcome")).toEqual(["Connected"]);
  expect(t.records(`${NS}.callOutcome`).Connected).toMatchObject({ isPositive: true });
  expect(t.held("flow")).toEqual([]);
});

describe("a company that gave up Gong Engage", () => {
  async function ended() {
    const t = await setup();
    const flows = [t.gong.addFlow({}), t.gong.addFlow({ workspaceId: "W2" })];
    const task = t.gong.addTask({ userId: "r1" });
    await t.run(catalogPass, tasksPass);
    t.engage();
    let refusing = true;
    let steps = 0;
    t.onRequest((path) => {
      if (path !== STEPS) return;
      steps++;
      if (refusing) return refusal(403);
    });
    return { ...t, flows, task, refuse: (on: boolean) => (refusing = on), steps: () => steps };
  }

  it("loses its flows and tasks on the second day Gong says so, at a request a day", async () => {
    const t = await ended();
    await t.nextDay();
    expect(t.steps()).toBe(1);
    expect([t.held("flow"), t.held("task")]).toEqual([t.flows, [t.task]]);
    // Not twice on one day.
    await t.run(catalogPass);
    expect(t.steps()).toBe(1);
    expect(t.held("flow")).toEqual(t.flows);
    const before = t.steps();
    await t.nextDay();
    expect(t.steps()).toBe(before + 1);
    expect([t.held("flow"), t.held("task")]).toEqual([[], []]);
    await t.nextDay();
    expect(t.steps()).toBe(before + 1);

    t.engage("m1", "r1");
    t.refuse(false);
    for (let day = 0; day < 8; day++) {
      await t.nextDay();
      await t.run(tasksPass);
    }
    expect([t.held("flow"), t.held("task")]).toEqual([t.flows, [t.task]]);
  });

  it.each(["steps", "tasks", "flows"])("keeps them when %s were answered since", async (what) => {
    const t = await ended();
    await t.nextDay();
    if (what === "steps") {
      t.refuse(false);
      await t.nextDay();
      t.refuse(true);
    } else if (what === "tasks") t.store.setEngage("r1", true);
    else {
      t.refuse(false);
      t.engage("vp");
      t.store.setEngage("vp", true);
      await t.nextDay();
      t.refuse(true);
      t.engage();
    }
    await t.nextDay();
    expect([t.held("flow"), t.held("task")]).toEqual([t.flows, [t.task]]);
    await t.nextDay();
    expect(t.held("flow")).toEqual([]);
  });

  it("keeps them when a run told so on one day ends on the next", async () => {
    const t = await ended();
    t.wait(DAY);
    let stopped = false;
    t.onPoint((when, what) => {
      if (stopped || when !== "before" || what !== "companyRefused") return;
      stopped = true;
      throw new Error("crash");
    });
    await expect(t.run(catalogPass)).rejects.toThrow("crash");
    t.wait(DAY);
    await t.run(catalogPass);
    expect([t.held("flow"), t.held("task")]).toEqual([t.flows, [t.task]]);
  });

  it("keeps them when Gong first said so while someone could still list flows", async () => {
    const t = await ended();
    // In the first workspace only, and there Gong gives their steps.
    let all = false;
    t.onRequest((path, body) => {
      if (path === STEPS && (all || body.flowIds.includes(t.flows[1]))) return refusal(403);
    });
    t.engage("vp");
    for (const user of ["m1", "r1", "r2"]) t.store.setEngage(user, false);
    await t.nextDay();
    all = true;
    t.engage();
    await t.nextDay();
    expect([t.held("flow"), t.held("task")]).toEqual([t.flows, [t.task]]);
  });

  it.each([
    ["by something in between", blocked],
    ["by Gong", () => refusal(403)],
  ])("keeps them when everything is refused %s", async (_, answer) => {
    const t = await ended();
    t.onRequest(answer);
    for (let day = 0; day < 4; day++) {
      await t.nextDay();
      await t.run(tasksPass).catch(() => {});
    }
    expect([t.held("flow"), t.held("task")]).toEqual([t.flows, [t.task]]);
  });

  it("keeps them while listing flows fails, as nobody was refused", async () => {
    const t = await ended();
    t.engage("vp");
    t.store.setEngage("vp", true);
    t.onRequest((path) => {
      if (path === FLOWS) return refusal(500);
      if (path === STEPS) return refusal(403);
    });
    for (let day = 0; day < 4; day++) await t.nextDay();
    expect([t.held("flow"), t.held("task")]).toEqual([t.flows, [t.task]]);
  });

  it("keeps them when what refuses their steps is not Gong", async () => {
    const t = await ended();
    t.onRequest((path) => (path === STEPS ? blocked() : undefined));
    for (let day = 0; day < 4; day++) await t.nextDay();
    expect([t.held("flow"), t.held("task")]).toEqual([t.flows, [t.task]]);
  });

  it("keeps the rest when a task is answered while they are taken out", async () => {
    const t = await ended();
    await t.nextDay();
    t.wait(DAY);
    let steps = 0;
    while (t.held("flow").length > 0) {
      await t.step(catalogPass);
      expect(++steps).toBeLessThan(50);
    }
    t.store.setEngage("r1", true);
    await t.run(catalogPass);
    expect(t.held("task")).toEqual([t.task]);
  });

  it("keeps them while someone can list flows", async () => {
    const t = await ended();
    t.engage("m1");
    for (let day = 0; day < 4; day++) await t.nextDay();
    expect([t.held("flow"), t.held("task")]).toEqual([t.flows, [t.task]]);
  });
});

describe("tasks", () => {
  it("are asked for linked, active users where they have a profile, and theirs alone", async () => {
    const gong = twoWorkspaces();
    gong.addUser({ id: "left", emailAddress: "left@example.com", active: false });
    const t = await setup(gong);
    t.link("r1", "m1", "left");
    const ids = [
      gong.addTask({ userId: "r1", title: "Call back" }),
      gong.addTask({ userId: "r1", workspaceId: "W2", status: "DONE" }),
      gong.addTask({ userId: "m1" }),
    ];
    gong.addTask({ userId: "r2" });
    gong.addTask({ userId: "left" });
    await t.run(tasksPass);
    expect(t.taskLists()).toEqual(["m1 W1", "r1 W1", "r1 W2"]);
    expect(t.held("task")).toEqual(ids);
    expect(ids.map((id) => t.of("task", id))).toEqual([dids("r1"), dids("r1"), dids("m1")]);
    expect(t.records(`${NS}.task`)[ids[0]!]).toEqual({
      $type: `${NS}.task`,
      id: ids[0],
      userId: "r1",
      title: "Call back",
      status: "OPEN",
      type: "MANUAL",
      actions: ["CALL"],
    });
  });

  it("asks a user without Gong Engage again only after a week, and leaves their tasks", async () => {
    const t = await setup(company());
    t.link("r1", "m1");
    const id = t.gong.addTask({ userId: "r1" });
    await t.run(tasksPass);
    t.engage("m1");
    await t.nextDay(tasksPass);
    t.taskLists();
    const days: number[] = [];
    for (let day = 1; day <= 8; day++) {
      await t.nextDay(tasksPass);
      if (t.taskLists().includes("r1 W1")) days.push(day);
    }
    expect(days).toEqual([7]);
    expect(t.of("task", id)).toEqual(dids("r1"));
  });

  it("goes by one answer for a user's workspaces, and for flows", async () => {
    const t = await setup();
    t.link("r1");
    t.engage("r2");
    await t.run(tasksPass);
    expect(t.taskLists()).toEqual(["r1 W1"]);
    t.link("r2");
    await t.nextDay(tasksPass);
    await t.run(catalogPass);
    expect(t.listers()).toEqual(["r2", "r2"]);
  });

  it("go once Gong no longer lists them", async () => {
    const t = await setup();
    const ids = ["W1", "W2", "W1"].map((workspaceId) =>
      t.gong.addTask({ userId: "r1", workspaceId }),
    );
    await t.run(tasksPass);
    t.gong.tasks.splice(0, 1);
    await t.nextDay(tasksPass);
    expect(t.held("task")).toEqual(ids.slice(1));
    t.gong.tasks.length = 0;
    await t.nextDay(tasksPass);
    expect(t.held("task")).toEqual([]);
  });

  it.each([
    ...FAILURES.filter(([name]) => name !== "a 403"),
    ["a task without a user", () => Response.json({ tasks: [{ id: "9" }] }), true] as const,
    ["a task without an id", () => Response.json({ tasks: [{ userId: "m1" }] }), true] as const,
  ])("stay after %s for one user, and the others go on", async (_, answer, reported) => {
    const t = await setup(company());
    const [old] = [t.gong.addTask({ userId: "m1" }), t.gong.addTask({ userId: "r1" })];
    await t.run(tasksPass);
    t.gong.tasks.length = 0;
    const added = t.gong.addTask({ userId: "r2" });
    t.onRequest((path, body) => {
      if (path === TASKS && body.filter.userId === "m1") return answer();
    });
    const errors = await t.nextDay(tasksPass);
    expect(errors).toEqual(reported ? [expect.stringContaining(TASKS)] : []);
    expect(t.held("task")).toEqual([old, added]);
  });

  it("stay after an answer too large", async () => {
    const t = await setup(company());
    const id = t.gong.addTask({ userId: "r1" });
    await t.run(tasksPass);
    t.gong.tasks.length = 0;
    t.gong.responseLimit = 5;
    expect(await t.nextDay(tasksPass)).toEqual([]);
    expect(t.held("task")).toEqual([id]);
    expect(warnings.length).toBeGreaterThan(0);
  });

  it("stay while Gong limits requests, and the run goes on after that", async () => {
    const t = await setup(company());
    const id = t.gong.addTask({ userId: "r1" });
    await t.run(tasksPass);
    t.gong.tasks.length = 0;
    t.onRequest((_, body) => {
      if (body.filter.userId === "r1") throw new RateLimited(5);
    });
    t.wait(DAY);
    t.taskLists();
    await expect(t.run(tasksPass)).rejects.toBeInstanceOf(RateLimited);
    expect(t.held("task")).toEqual([id]);
    t.onRequest(() => {});
    t.taskLists();
    await t.run(tasksPass);
    // It is still the first, as the one that holds some.
    expect(t.taskLists()).toEqual(["r1 W1", "m1 W1", "r2 W1", "vp W1"]);
    expect(t.held("task")).toEqual([]);
  });

  it("move with whom they are for, and between workspaces", async () => {
    const t = await setup();
    const id = t.gong.addTask({ userId: "r1" });
    await t.run(tasksPass);
    for (const [userId, workspaceId] of [["r2", "W1"], ["r1", "W1"], ["r1", "W2"], ["r1", "W1"]]) {
      Object.assign(t.gong.tasks[0]!, { userId, workspaceId });
      await t.nextDay(tasksPass);
      expect(t.of("task", id), `${userId} ${workspaceId}`).toEqual(dids(userId!));
      await t.nextDay(tasksPass);
      expect(t.of("task", id), `${userId} ${workspaceId}`).toEqual(dids(userId!));
    }
  });

  it("follow their user to another member", async () => {
    const t = await setup(company());
    const id = t.gong.addTask({ userId: "r1" });
    await t.run(tasksPass);
    t.h.state.setIdentities({ m1: did("m1"), r1: did("someone") });
    t.store.toQueue();
    await t.apply();
    expect(t.of("task", id)).toEqual(dids("someone"));
    await t.nextDay(tasksPass);
    expect(t.of("task", id)).toEqual(dids("someone"));
  });

  it("are not shown to whom they were asked for when they name someone else", async () => {
    const t = await setup(company());
    t.onRequest((path) => {
      if (path === TASKS) return Response.json({ tasks: [{ id: "9", userId: "r2" }] });
    });
    await t.run(tasksPass);
    expect(t.of("task", "9")).toEqual(dids("r2"));
  });

  it.each(["is unlinked", "is deactivated", "is gone", "has no profile there any more"])(
    "are read by nobody once their user %s, and go",
    async (what) => {
      const t = await setup(company());
      const [id, other] = [t.gong.addTask({ userId: "r1" }), t.gong.addTask({ userId: "r2" })];
      await t.run(tasksPass);
      const at = t.gong.users.findIndex((u) => u.id === "r1");
      if (what === "is unlinked") t.link("vp", "m1", "r2");
      else if (what === "is deactivated") t.gong.users[at]!.active = false;
      else if (what === "is gone") t.gong.users.splice(at, 1);
      else t.gong.profiles.find((p) => p.userIds.includes("r1"))!.userIds = [];
      t.store.toQueue();
      await t.run(peoplePass);
      // Missed once, they may only have been moved while profiles were read.
      if (what.startsWith("has no")) await t.run(peoplePass);
      else expect(t.of("task", id)).toEqual([]);
      t.taskLists();
      await t.nextDay(tasksPass);
      expect(t.taskLists()).not.toContain("r1 W1");
      expect(t.held("task")).toEqual([other]);
      expect(t.of("task", other)).toEqual(dids("r2"));
    },
  );

  it("stay with their user when listing users fails", async () => {
    const t = await setup(company());
    const id = t.gong.addTask({ userId: "r1" });
    await t.run(tasksPass);
    t.gong.users.length = 0;
    t.gong.failNext("/v2/users", 500);
    await expect(t.run(peoplePass)).rejects.toThrow("HTTP 500");
    t.onRequest((path) => (path === TASKS ? refusal(500) : undefined));
    await t.nextDay(tasksPass);
    expect(t.of("task", id)).toEqual(dids("r1"));
  });

  it("are asked for again when their user is linked again", async () => {
    const t = await setup(company());
    const id = t.gong.addTask({ userId: "r1" });
    // In a round that takes days, after theirs were read in it.
    for (let i = 0; i < 3; i++) await t.step(tasksPass);
    expect(t.taskLists()).toEqual(["m1 W1", "r1 W1"]);
    t.link("m1", "r2", "vp");
    t.wait(DAY);
    await t.step(tasksPass);
    expect(t.held("task")).toEqual([]);
    t.link("m1", "r1", "r2", "vp");
    await t.run(tasksPass);
    expect(t.taskLists()).toEqual(["r1 W1", "r2 W1", "vp W1", "m1 W1"]);
    expect(t.of("task", id)).toEqual(dids("r1"));
  });

  it("held back are not marked as read: they are the first of the next run", async () => {
    const t = await setup(company());
    for (const userId of ["m1", "r1", "r2", "vp"]) t.gong.addTask({ userId });
    await t.run(tasksPass);
    const added = t.gong.addTask({ userId: "r1" });
    const { key } = t.store.spaces("tasks").find((s) => s.key === "tasks/r1")!;
    t.onPoint((_, what) => {
      if (what === TASKS) t.store.touch([key]);
    });
    t.taskLists();
    await t.nextDay(tasksPass);
    // Not again and again meanwhile.
    expect(t.taskLists()).toEqual(["m1 W1", "r1 W1", "r2 W1", "vp W1"]);
    expect(t.held("task")).not.toContain(added);
    t.onPoint(() => {});
    await t.nextDay(tasksPass);
    expect(t.taskLists()).toEqual(["r1 W1", "m1 W1", "r2 W1", "vp W1"]);
    expect(t.held("task")).toContain(added);
  });

  it("are read of a new user first, then of those that waited longest", async () => {
    const t = await setup(company());
    t.link("m1", "r1", "r2");
    // The first step looks for what is to go.
    for (let i = 0; i < 3; i++) await t.step(tasksPass);
    expect(t.taskLists()).toEqual(["m1 W1", "r1 W1"]);
    t.wait(DAY);
    t.link("a", "m1", "r1", "r2", "vp");
    await t.run(tasksPass);
    expect(t.taskLists()).toEqual(["r2 W1", "vp W1", "m1 W1", "r1 W1"]);
    await t.run(tasksPass);
    expect(t.taskLists()).toEqual([]);
    t.wait(DAY);
    await t.run(tasksPass);
    expect(t.taskLists()).toEqual(["m1 W1", "r1 W1", "r2 W1", "vp W1"]);
  });

  it("are asked for two in three times where there are some, while any of those is due", async () => {
    const t = await setup(company());
    const more = await t.addWithout(8);
    t.engage(...more, "m1", "r1", "r2", "vp");
    const holding = more.slice(3);
    t.link("vp", ...more);
    for (const userId of holding) t.gong.addTask({ userId });
    await t.run(tasksPass);
    t.taskLists();
    const kinds = () =>
      t.taskLists().map((list) => (holding.includes(list.split(" ")[0]!) ? "T" : "-")).join("");
    t.wait(DAY);
    t.allow(4);
    await t.run(tasksPass);
    expect(kinds()).toBe("TT-T");
    expect(t.short()).toBe(true);
    // It goes on where it was: one more with tasks is to come before one of the others.
    t.wait(DAY);
    t.allow(100);
    await t.run(tasksPass);
    expect(kinds()).toBe("T-TT-TT--");
    expect(t.short()).toBe(false);
    // Without requests, but with nothing to ask for either.
    t.allow(0);
    await t.run(tasksPass);
    expect(t.short()).toBe(false);
  });

  it("leave whom they were taken from, however many have no Engage", async () => {
    const t = await setup(company());
    await t.addWithout(40);
    t.link("r1", "r2", "vp", "m1", ...t.gong.users.map((u) => u.id));
    const id = t.gong.addTask({ userId: "r1" });
    const day = async () => {
      t.allow(4);
      await t.run(tasksPass);
      t.wait(DAY);
    };
    for (let i = 0; !t.of("task", id)?.length; i++) {
      expect(i).toBeLessThan(12);
      await day();
    }
    // Past the week after which all the others are to be asked again.
    for (let i = 0; i < 12; i++) await day();
    t.gong.tasks[0]!.userId = "r2";
    await day();
    expect(t.of("task", id)).not.toEqual(dids("r1"));
    for (let i = 0; i < 12; i++) await day();
    expect(t.of("task", id)).toEqual(dids("r2"));
  });

  it("are asked for last of a user refused lately, also where they never were", async () => {
    const t = await setup();
    t.link("m1", "r1", "vp");
    t.engage("m1", "vp");
    await t.run(tasksPass);
    expect(t.taskLists()).toEqual(["m1 W1", "r1 W1", "vp W1"]);
    t.wait(7 * DAY);
    // Not first for its second workspace, where nothing was ever asked.
    await t.run(tasksPass);
    expect(t.taskLists()).toEqual(["m1 W1", "r1 W1", "vp W1"]);
  });

  it("go when their user was refused for 30 days, and come back with Engage", async () => {
    const t = await setup(company());
    t.link("r1", "m1");
    const id = t.gong.addTask({ userId: "r1" });
    await t.run(tasksPass);
    const daysUntilGone = async () => {
      for (let day = 0; ; day++) {
        await t.nextDay(tasksPass);
        if (t.held("task").length === 0) return day;
        expect(day).toBeLessThan(60);
      }
    };
    t.engage("m1");
    for (let day = 0; day < 25; day++) await t.nextDay(tasksPass);
    // Any answer but a refusal, and the 30 days begin again.
    t.engage("m1", "r1");
    for (let day = 0; day < 8; day++) await t.nextDay(tasksPass);
    t.engage("m1");
    // Asked every week: the first refusal at least 30 days after the first came on day 35.
    expect(await daysUntilGone()).toBe(36);
    t.engage("m1", "r1");
    for (let day = 0; day < 8; day++) await t.nextDay(tasksPass);
    expect(t.of("task", id)).toEqual(dids("r1"));

    // An error neither begins the 30 days nor ends them.
    t.onRequest((_, body) => (body?.filter?.userId === "r1" ? refusal(500) : undefined));
    for (let day = 0; day < 40; day++) await t.nextDay(tasksPass);
    expect(t.held("task")).toEqual([id]);
    t.onRequest(() => {});
    t.engage("m1");
    await t.nextDay(tasksPass);
    t.onRequest((_, body) => (body?.filter?.userId === "r1" ? refusal(500) : undefined));
    for (let day = 0; day < 60; day++) await t.nextDay(tasksPass);
    // Refused only once, though so long ago.
    expect(t.held("task")).toEqual([id]);
    t.onRequest(() => {});
    expect(await daysUntilGone()).toBeLessThanOrEqual(2);
  });

  it("of a refused user are asked for every week, however many others wait", async () => {
    const t = await setup(company());
    const more = await t.addWithout(60);
    t.engage(...more, "m1", "r2", "vp", "r1");
    t.link("r1", "r2", "m1", "vp", ...more);
    const [id] = ["r1", "r2", "m1"].map((userId) => t.gong.addTask({ userId }));
    await t.run(tasksPass);
    t.engage(...more, "m1", "r2", "vp");
    t.taskLists();
    const days: number[] = [];
    for (let day = 0; day < 22; day++) {
      t.allow(4);
      await t.nextDay(tasksPass);
      if (t.taskLists().includes("r1 W1")) days.push(day);
    }
    expect(days).toEqual([0, 7, 14, 21]);
    expect(t.of("task", id!)).toEqual(dids("r1"));
  });

  it("have in status since when the longest waiting list was not asked for", async () => {
    const t = await setup(company());
    t.link("m1", "r1", "r2");
    t.engage("m1", "r1");
    expect(t.store.status().oldestTasksAt).toBeUndefined();
    await t.run(tasksPass);
    const first = t.now();
    t.wait(DAY - 1);
    expect(t.store.status().oldestTasksAt).toBeUndefined();
    t.wait(1);
    t.allow(1);
    await t.run(tasksPass);
    // m1's was read just now, and r2 was refused less than a week ago.
    t.wait(2 * DAY - 1);
    expect(t.store.status().oldestTasksAt).toBe(first);
  });

  it("are read of all but those that fail, and what failed is said until it works", async () => {
    const t = await setup(company());
    let failing = ["m1", "vp"];
    t.onRequest((_, body) => (failing.includes(body?.filter?.userId) ? refusal(500) : undefined));
    const id = t.gong.addTask({ userId: "r1" });
    // Without a stop: nothing is thrown.
    await t.run(tasksPass);
    expect(t.held("task")).toEqual([id]);
    for (let day = 0; day < 2; day++) {
      expect((await t.nextDay(tasksPass)).at(-1)).toContain(`${TASKS}: HTTP 500`);
      // Nor is it forgotten by a run that has nothing to ask.
      expect(await t.runOn(tasksPass)).toEqual([expect.stringContaining("HTTP 500")]);
    }
    failing = [];
    expect(await t.nextDay(tasksPass)).toEqual([]);
  });

  it("no longer theirs go though pear fails another of the list", async () => {
    const t = await setup(company());
    t.gong.addTask({ userId: "r1" });
    await t.run(tasksPass);
    t.gong.tasks[0]!.userId = "left";
    t.gong.addTask({ userId: "r1" });
    t.failPuts();
    await t.nextDay(tasksPass);
    expect(t.held("task")).toEqual([]);
  });

  it("are asked for no more for now after 5 failures in a row", async () => {
    const t = await setup(company());
    const more = await t.addWithout(10);
    t.link(...more);
    let asked = 0;
    t.onRequest(() => (asked++, refusal(500)));
    await expect(t.run(tasksPass)).rejects.toThrow("HTTP 500");
    expect(asked).toBe(5);
    t.onRequest(() => {});
    // The others first, and the same ones only the next day.
    expect(await t.runOn(tasksPass)).toEqual([expect.stringContaining("HTTP 500")]);
    expect(t.taskLists()).toEqual(more.slice(5).map((user) => `${user} W1`));
  });

  it("leave out one too large for pear, and say so", async () => {
    const t = await setup(company());
    t.gong.addTask({ id: "1", userId: "r1", title: "x".repeat(1_000_001) });
    t.gong.addTask({ id: "2", userId: "r1" });
    await t.run(tasksPass);
    expect(t.held("task")).toEqual(["2"]);
    expect(warnings).toHaveLength(1);
  });
});

describe("the first sync of tasks", () => {
  it("reads each list once, and tasks leaves those to it until backfill ended too", async () => {
    const t = await setup();
    const id = t.gong.addTask({ userId: "r1", workspaceId: "W2" });
    t.endFirstSync([]);
    await t.run(tasksPass);
    expect(t.taskLists()).toEqual([]);
    t.link("r1", "m1");
    await t.run(firstTasksPass);
    expect(t.taskLists()).toEqual(["m1 W1", "r1 W1", "r1 W2"]);
    expect(t.of("task", id)).toEqual(dids("r1"));
    await t.run(firstTasksPass);
    expect(t.taskLists()).toEqual([]);

    t.endFirstSync(["firstTasks"]);
    t.link("r1", "m1", "vp");
    await t.run(tasksPass);
    expect(t.taskLists()).toEqual([]);
    await t.run(firstTasksPass);
    expect(t.taskLists()).toEqual(["vp W1"]);

    t.endFirstSync();
    t.link("r1", "m1", "vp", "r2");
    await t.run(firstTasksPass);
    expect(t.taskLists()).toEqual([]);
    await t.run(tasksPass);
    expect(t.taskLists()).toEqual(["r2 W1", "r2 W2"]);
  });

  it("goes on after backfill ended, with those linked meanwhile, each list once", async () => {
    const t = await setup(company());
    const all = ["m1", "r1", "r2", "vp", ...(await t.addWithout(20))];
    t.engage(...all);
    t.endFirstSync([]);
    t.link(all[0]!);
    const tick = t.store.beginTick()!;
    const save = (row: object) => t.store.savePass(tick, "firstTasks", row);
    save({ finishedAt: 1, run: {} });
    t.store.savePass(tick, "backfill", { finishedAt: 1 });
    let steps = 0;
    // One more is linked at each step. It ends all the same: there are only so many lists.
    while (!(await t.step(firstTasksPass))) t.link(...all.slice(0, ++steps + 1));
    expect(steps).toBe(all.length);
    expect(t.taskLists().sort()).toEqual(all.map((user) => `${user} W1`).sort());
    save({ finishedAt: 2 });
    expect(t.store.status().firstSyncDone).toBe(true);
  });

  it.each([["the first tasks", firstTasksPass], ["tasks", tasksPass]])(
    "goes on past a list whose records pear fails, and says so: %s",
    async (_, pass) => {
      const t = await setup(company());
      for (const userId of ["m1", "r1", "r2", "vp"]) t.gong.addTask({ userId });
      if (pass === firstTasksPass) t.endFirstSync([]);
      let user = "";
      let failure: Error | undefined = new PearError(503, "HTTP503", "bad record");
      t.onRequest((_, body) => void (user = body.filter.userId));
      t.onPoint((when, what) => {
        if (failure && user === "m1" && when === "before" && what === "putRecords") throw failure;
      });
      await t.runOn(pass);
      expect(t.taskLists()).toEqual(["m1 W1", "r1 W1", "r2 W1", "vp W1"]);
      expect(t.held("task")).toHaveLength(3);
      const said = [expect.stringContaining("bad record")];
      expect(await t.runOn(tasksPass)).toEqual(said);
      failure = undefined;
      expect(await t.nextDay(tasksPass)).toEqual([]);
      expect(t.held("task")).toHaveLength(4);
    },
  );

  it.each([
    ["a rate limit", new PearError(429, "RateLimitExceeded")],
    ["a refused connection", new ConnectionUnavailable("no")],
    ["a refused group", new PearError(401, "AuthRequired")],
    ["a missing space", new SpacesMissing(["tasks/m1"])],
    ["a lost tick", new Error("lost")],
  ])("stops at %s, and asks for the same list again", async (_, failure) => {
    const t = await setup(company());
    t.gong.addTask({ userId: "m1" });
    t.endFirstSync([]);
    let on = true;
    t.onPoint((when, what) => {
      if (on && when === "before" && what === "putRecords") throw failure;
    });
    await expect(t.run(firstTasksPass)).rejects.toThrow(failure.message);
    on = false;
    await t.make();
    t.taskLists();
    await t.run(firstTasksPass);
    expect(t.taskLists()[0]).toBe("m1 W1");
    expect(t.held("task")).toHaveLength(1);
  });

  it.each([
    ["backfill failed since", { finishedAt: 1, error: "no" }, { finishedAt: 2 }],
    ["backfill runs again", { finishedAt: 1, run: {} }, { finishedAt: 2 }],
    ["it ended before backfill", { finishedAt: 2 }, { finishedAt: 1 }],
    ["it failed since", { finishedAt: 1 }, { finishedAt: 2, error: "no" }],
  ])("is not over while %s", async (_, backfill, firstTasks) => {
    const t = await setup();
    t.endFirstSync([]);
    const tick = t.store.beginTick()!;
    const save = (name: string, row: object) => t.store.savePass(tick, name, row);
    save("backfill", backfill);
    save("firstTasks", firstTasks);
    expect(t.store.firstSyncOpen()).toBe(true);
    save("backfill", { finishedAt: 3 });
    save("firstTasks", { finishedAt: 3 });
    expect(t.store.firstSyncOpen()).toBe(false);
  });

  it("is followed by tasks trying a removal that pear failed again the next day", async () => {
    const t = await setup(company());
    const all = ["m1", "r1", "r2", "vp", ...(await t.addWithout(16))];
    t.engage(...all);
    t.link(...all);
    for (const userId of all) t.gong.addTask({ userId });
    await t.run(tasksPass);
    // The oldest of them, that goes to the back of a round of 5 days once read.
    const [moved] = t.gong.tasks;
    moved!.userId = "left";
    t.onPoint((when, what) => {
      if (when !== "before" || what !== "deleteRecords") return;
      t.onPoint(() => {});
      throw new PearError(503, "HTTP503");
    });
    t.allow(4);
    await t.nextDay(tasksPass);
    expect(t.of("task", moved!.id)).toEqual(dids("m1"));
    t.allow(4);
    await t.nextDay(tasksPass);
    expect(t.held("task")).not.toContain(moved!.id);
  });

  it("is followed by tasks whose rounds some that pear always fails don't stop", async () => {
    const t = await setup(company());
    const all = ["m1", "r1", "r2", "vp", ...(await t.addWithout(16))];
    t.engage(...all);
    t.link(...all);
    for (const userId of all) t.gong.addTask({ userId });
    await t.run(tasksPass);
    const bad = ["m1", "r1", "r2"];
    for (const task of t.gong.tasks) task.title = "New";
    let user = "";
    t.onRequest((_, body) => void (user = body.filter.userId));
    t.onPoint((when, what) => {
      if (when !== "before" || what !== "putRecords" || !bad.includes(user)) return;
      throw new PearError(503, "HTTP503");
    });
    t.taskLists();
    const asked: string[] = [];
    for (let day = 0; day < 5; day++) {
      t.allow(7);
      await t.nextDay(tasksPass);
      const lists = t.taskLists();
      // Each once a day at most, though before all others.
      expect(new Set(lists).size).toBe(lists.length);
      asked.push(...lists);
    }
    // 17 others, at the 4 a day that are left.
    expect(new Set(asked).size).toBe(all.length);
    const titles = Object.values(t.records(`${NS}.task`)).map((task) => task.title);
    expect(titles.filter((title) => title === "New")).toHaveLength(17);
  });

  it("is followed by tasks that are read though as many as a day has always fail", async () => {
    const t = await setup(company());
    const all = ["m1", "r1", "r2", "vp", ...(await t.addWithout(8))];
    t.engage(...all);
    t.link(...all);
    for (const userId of all) t.gong.addTask({ userId });
    await t.run(tasksPass);
    const bad = ["m1", "r1", "r2", "u10"];
    for (const task of t.gong.tasks) task.title = "New";
    let user = "";
    t.onRequest((_, body) => void (user = body.filter.userId));
    t.onPoint((when, what) => {
      if (when !== "before" || what !== "putRecords" || !bad.includes(user)) return;
      throw new PearError(503, "HTTP503");
    });
    // They fail on two days, and then wait like the 8 others.
    for (let day = 0; day < 4; day++) {
      t.allow(bad.length);
      await t.nextDay(tasksPass);
    }
    const titles = Object.values(t.records(`${NS}.task`)).map((task) => task.title);
    expect(titles.filter((title) => title === "New")).toHaveLength(8);
  });

  it("still reads those again a day later while it is open", async () => {
    const t = await setup(company());
    t.endFirstSync([]);
    await t.run(firstTasksPass);
    t.taskLists();
    await t.nextDay(tasksPass);
    expect(t.taskLists()).toEqual(["m1 W1", "r1 W1", "r2 W1", "vp W1"]);
  });

  it("leaves out users known to have no Engage, also once their week is over", async () => {
    const t = await setup();
    t.endFirstSync([]);
    t.engage("m1", "vp");
    await t.run(firstTasksPass);
    expect(t.taskLists()).toEqual(["m1 W1", "r1 W1", "r2 W1", "vp W1"]);
    t.wait(8 * DAY);
    await t.run(firstTasksPass);
    expect(t.taskLists()).toEqual([]);
  });

  it("asks once for a list that fails, and waits after 5 in a row", async () => {
    const t = await setup(company());
    t.link("m1", "r1", "r2", "vp", ...(await t.addWithout(3)));
    t.endFirstSync([]);
    t.onRequest(() => refusal(500));
    await expect(t.run(firstTasksPass)).rejects.toThrow("HTTP 500");
    t.onRequest(() => {});
    await t.run(firstTasksPass);
    expect(t.taskLists()).toEqual(["u12 W1", "vp W1"]);
    // Tasks says so until they work.
    expect(await t.runOn(tasksPass)).toEqual([expect.stringContaining("HTTP 500")]);
    expect(await t.nextDay(tasksPass)).toEqual([]);
  });
});

describe("a crash at any point", () => {
  /** Settles a company, and then has one of each kind of change: gone, moved, new and closed. */
  const catalog = {
    pass: catalogPass,
    kinds: ["workspace", "keywordTracker", "callOutcome", "flow"],
    begin(t: T) {
      settle(t.gong);
      t.gong.addFlow({ id: "f2" });
    },
    change({ gong }: T) {
      gong.settings.keywordTrackers[0]!.workspaceId = "W2";
      gong.settings.outcomes[0]!.callOutcome = "Reached";
      Object.assign(gong.flows[0]!, { visibility: "Personal", owner: "m1@example.com" });
    },
  };
  const tasks = {
    pass: tasksPass,
    kinds: ["task"],
    begin({ gong }: T) {
      for (const [id, userId] of [["1", "r1"], ["2", "r1"], ["3", "m1"]]) {
        gong.addTask({ id, userId: userId! });
      }
    },
    change(t: T) {
      t.gong.tasks[0]!.userId = "left";
      t.gong.tasks.splice(1, 1);
      t.gong.addTask({ id: "4", userId: "r1" });
      t.link("vp", "r1", "r2");
    },
  };

  it.each([
    ["the catalog", catalog, 40],
    ["tasks", tasks, 40],
    ["the first tasks", { ...tasks, pass: firstTasksPass, open: true, change() {} }, 20],
  ])("ends the same, and never shows anything to more people: %s", async (_, of, least) => {
    const { pass, kinds } = of;
    const changed = async () => {
      const t = await setup();
      of.begin(t);
      if ("open" in of) t.endFirstSync([]);
      else await t.run(pass);
      of.change(t);
      t.wait(DAY);
      return t;
    };
    const all = (t: T) =>
      kinds.flatMap((kind) => t.held(kind).map((id) => [`${kind} ${id}`, t.of(kind, id)!] as const));

    const calm = await changed();
    const before = new Map(all(calm));
    await calm.run(pass);
    const want = all(calm);
    const after = new Map(want);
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
      for (const [name, readers] of all(t)) {
        const may = [...(before.get(name) ?? []), ...(after.get(name) ?? [])];
        for (const reader of readers) expect(may, `${name} after ${failed}`).toContain(reader);
      }
      await t.apply();
      await t.run(pass);
      expect(all(t), `crashed after ${failed}`).toEqual(want);
    }
    expect(points).toBeGreaterThan(least);
  }, 60_000);
});
