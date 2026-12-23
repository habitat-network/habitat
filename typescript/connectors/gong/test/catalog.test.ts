import { describe, expect, it } from "vitest";

import { RateLimited } from "@habitat-network/connector-sdk";

import { catalogPass, tasksPass } from "../src/catalog.ts";
import { peoplePass } from "../src/people.ts";
import { NS } from "../src/spaces.ts";
import type { FakeGong } from "../src/testing/fake-gong.ts";
import { addProfile, company, DAY, did, dids, setup as start, warnings } from "./steps.ts";

const FLOWS = "/v2/flows";
const STEPS = "/v2/flows/steps";
const TASKS = "/v2/tasks";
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
  ["trackers", "/v2/settings/trackers", (g: FakeGong) => g.settings.keywordTrackers, "keywordTracker", "k1"],
  ["AI trackers", "/v2/settings/trackers", (g: FakeGong) => g.settings.aiTrackers, "aiTracker", "a1"],
  ["scorecards", "/v2/settings/scorecards", (g: FakeGong) => g.settings.scorecards, "scorecard", "s1"],
  ["briefs", "/v2/settings/briefs", (g: FakeGong) => g.settings.briefs, "briefType", "b1"],
  ["outcomes", "/v2/call-outcomes", (g: FakeGong) => g.settings.outcomes, "callOutcome", "Connected"],
  ["users", "/v2/users", (g: FakeGong) => g.users, "user", "r2"],
  ["flows", FLOWS, (g: FakeGong) => g.flows, "flow", "f1"],
] as const;

/** How a list can fail, and whether that is reported on the connectors page. */
const FAILURES: [string, () => Response, reported: boolean][] = [
  ["a 400", () => refusal(400), false],
  ["a 403", () => refusal(403), false],
  ["a 404", () => refusal(404), false],
  ["a 401", () => refusal(401), true],
  ["a 500", () => refusal(500), true],
  ["another shape", () => Response.json({ things: [] }), true],
  ["no JSON", () => new Response("<html>"), true],
];
const refusal = (status: number) => Response.json({ errors: ["No"] }, { status });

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
      for (const [, , all] of LISTS) all(t.gong).splice(0);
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
    expect(asked).toEqual(["m1 W1", "r1 W2"]);
    expect(t.held("flow")).toHaveLength(1);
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

describe("tasks", () => {
  it("are asked for linked, active users only, where they have a profile, and theirs alone", async () => {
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
    expect(t.taskLists()).toEqual(["r1 W1", "r2 W1", "vp W1"]);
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
    expect(t.taskLists()).toEqual(["r1 W1", "r2 W1", "vp W1"]);
    expect(t.of("task", id)).toEqual(dids("r1"));
  });

  it("held back are not marked as read: they are the first of the next run", async () => {
    const t = await setup(company());
    t.gong.addTask({ userId: "r1" });
    await t.run(tasksPass);
    const added = t.gong.addTask({ userId: "r1" });
    const { key } = t.store.spaces("tasks")[0]!;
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
    expect(t.taskLists()).toEqual(["r2 W1", "vp W1"]);
    t.wait(DAY);
    await t.run(tasksPass);
    expect(t.taskLists()).toEqual(["m1 W1", "r1 W1", "r2 W1", "vp W1"]);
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
      t.gong.tasks[0]!.userId = "r2";
      t.gong.tasks.splice(1, 1);
      t.gong.addTask({ id: "4", userId: "r1" });
      t.link("vp", "r1", "r2");
    },
  };

  it.each([
    ["the catalog", catalog, 40],
    ["tasks", tasks, 40],
  ])("ends the same, and never shows anything to more people: %s", async (_, of, least) => {
    const { pass, kinds } = of;
    const changed = async () => {
      const t = await setup();
      of.begin(t);
      await t.run(pass);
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
