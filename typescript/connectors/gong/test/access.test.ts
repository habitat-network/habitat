import { describe, expect, it } from "vitest";

import { Rules, type Access, type Kind, type People, type Profile } from "../src/access.ts";

// ceo ─ vp ─┬─ m1 ─┬─ r1
//           │      └─ r2
//           └─ m2 ─── r3
const MANAGERS: Record<string, string | undefined> = {
  ceo: undefined,
  vp: "ceo",
  m1: "vp",
  m2: "vp",
  r1: "m1",
  r2: "m1",
  r3: "m2",
};
const EVERYONE = Object.keys(MANAGERS);

const access = (level: string, teamLeadIds: string[] = []): Access => ({ level, teamLeadIds });

const profile = (
  userIds: string[],
  calls: Access,
  { workspace = "W1", coaching = access("none"), insights = access("none"), id = "P" } = {},
): Profile => ({ id, workspace, userIds, access: { calls, coaching, insights } });

function company(
  profiles: Profile[],
  { managers = MANAGERS, inactive = [] as string[] } = {},
): Rules {
  const people: People = {
    persons: Object.entries(managers).map(([id, managerId]) => ({
      id,
      managerId,
      active: !inactive.includes(id),
    })),
    profiles,
    workspaces: ["W1", "W2"],
  };
  return new Rules(people);
}

const seenBy = (rules: Rules, viewer: string, kind: Kind = "calls") =>
  EVERYONE.filter((subject) => rules.covers(viewer, subject, "W1", kind));

describe("who may see whose calls", () => {
  it.each([
    ["m1", "all", [], ["ceo", "vp", "m1", "m2", "r1", "r2", "r3"]],
    ["m1", "report-to-them", [], ["m1", "r1", "r2"]],
    ["vp", "report-to-them", [], ["vp", "m1", "m2", "r1", "r2", "r3"]],
    ["r1", "managers-team", [], ["r1", "r2"]],
    ["m1", "managers-team", [], ["m1", "m2", "r1", "r2", "r3"]],
    ["ceo", "managers-team", [], ["ceo"]],
    ["r1", "own", [], ["r1"]],
    ["r1", "account", [], ["r1"]],
    ["r1", "none", [], []],
    ["r1", "none", ["m2"], []],
    ["r1", "own", ["m2"], ["r1", "m2", "r3"]],
    ["r1", "something-new", ["m2"], []],
  ])("%s with %s and team leads %j sees %j", (viewer, level, teamLeadIds, seen) => {
    const rules = company([profile([viewer], access(level, teamLeadIds))]);
    // The same people, in whatever order.
    expect(seenBy(rules, viewer).sort()).toEqual([...seen].sort());
  });

  it.each(["managers-team", "report-to-them", "own", "account", "none", "something-new"])(
    "covers nobody in particular only with all, not %s",
    (level) => {
      const rules = company([profile(["vp"], access(level, ["ceo"]))]);
      expect(rules.covers("vp", null, "W1", "calls")).toBe(false);
      expect(rules.viewers(null, "W1", "calls")).toEqual([]);
    },
  );

  it("covers nobody in particular with all", () => {
    const rules = company([profile(["r1"], access("all"))]);
    expect(rules.covers("r1", null, "W1", "calls")).toBe(true);
    expect(rules.viewers(null, "W1", "calls")).toEqual(["r1"]);
  });

  it("uses each kind's own setting", () => {
    const rules = company([
      profile(["m1"], access("own"), {
        coaching: access("report-to-them"),
        insights: access("all"),
      }),
    ]);
    expect(seenBy(rules, "m1", "calls")).toEqual(["m1"]);
    expect(seenBy(rules, "m1", "coaching")).toEqual(["m1", "r1", "r2"]);
    expect(seenBy(rules, "m1", "insights")).toEqual(EVERYONE);
  });

  it("ends at a circular reporting line", () => {
    const rules = company([profile(["r1", "m1"], access("report-to-them"))], {
      managers: { r1: "m1", m1: "r1" },
    });
    expect(rules.managersAbove("r1")).toEqual(["m1"]);
    expect(rules.managersAbove("m1")).toEqual(["r1"]);
  });

  it("ends at a circle further up the reporting line", () => {
    const managers = { d: "a", a: "b", b: "a" };
    const rules = company([profile(["a", "b", "d"], access("report-to-them"))], { managers });
    expect(rules.managersAbove("d")).toEqual(["a", "b"]);
    const seen = (viewer: string) =>
      Object.keys(managers).filter((subject) => rules.covers(viewer, subject, "W1", "calls"));
    expect(seen("a")).toEqual(["d", "a", "b"]);
    expect(seen("b")).toEqual(["d", "a", "b"]);
    expect(seen("d")).toEqual(["d"]);
  });

  it("shows someone recorded as their own manager only themself with managers-team", () => {
    const rules = company([profile(["m1"], access("managers-team"))], {
      managers: { ...MANAGERS, m1: "m1" },
    });
    expect(seenBy(rules, "m1")).toEqual(["m1"]);
  });

  it("lists the managers above a user, nearest first", () => {
    const rules = company([]);
    expect(rules.managersAbove("r1")).toEqual(["m1", "vp", "ceo"]);
    expect(rules.managersAbove("ceo")).toEqual([]);
    expect(rules.managersAbove("stranger")).toEqual([]);
  });

  it("keeps workspaces apart", () => {
    const rules = company([
      profile(["r1"], access("all")),
      profile(["r2"], access("own"), { workspace: "W2" }),
    ]);
    expect(rules.covers("r1", "r2", "W1", "calls")).toBe(true);
    expect(rules.covers("r1", "r2", "W2", "calls")).toBe(false);
    expect(rules.covers("r1", "r1", "W2", "calls")).toBe(false);
    expect(rules.viewers("r2", "W2", "calls")).toEqual(["r2"]);
    expect(rules.readsOwn("r1", "W2")).toBe(false);
    expect(rules.workspacesOf("r1")).toEqual(["W1"]);
    expect(rules.workspacesOf("m1")).toEqual([]);
  });

  it("lists each workspace a user has a profile in once", () => {
    const rules = company([
      profile(["r1"], access("own"), { workspace: "W2" }),
      profile(["r1"], access("none")),
      profile(["r1"], access("all")),
    ]);
    expect(rules.workspacesOf("r1")).toEqual(["W1", "W2"]);
  });

  it("gives an inactive user nothing, but still covers their calls", () => {
    const rules = company([profile(["m1", "r1"], access("all"))], { inactive: ["r1"] });
    expect(seenBy(rules, "r1")).toEqual([]);
    expect(rules.readsOwn("r1", "W1")).toBe(false);
    expect(rules.covers("m1", "r1", "W1", "calls")).toBe(true);
    expect(rules.viewers("r1", "W1", "calls")).toEqual(["m1"]);
  });

  it("gives nothing to someone who is not among the users", () => {
    const rules = company([profile(["stranger"], access("all"))]);
    expect(seenBy(rules, "stranger")).toEqual([]);
    expect(rules.viewers("r1", "W1", "calls")).toEqual([]);
  });

  it("lists viewers sorted", () => {
    const rules = company([profile(["r2", "ceo", "m1"], access("all"))]);
    expect(rules.viewers("r3", "W1", "calls")).toEqual(["ceo", "m1", "r2"]);
  });

  it.each([
    ["all", true],
    ["managers-team", true],
    ["report-to-them", true],
    ["own", true],
    ["account", true],
    ["none", false],
    ["something-new", false],
  ])("lets a user with %s read their own calls: %s", (level, reads) => {
    const rules = company([profile(["r1"], access(level))]);
    expect(rules.readsOwn("r1", "W1")).toBe(reads);
  });

  it.each([
    ["all", "own", ["m1"]],
    ["report-to-them", "managers-team", ["m1", "r1", "r2"]],
    ["all", "none", []],
    ["all", "something-new", []],
  ])("gives a user in %s and %s profiles only what both allow", (first, second, seen) => {
    for (const levels of [
      [first, second],
      [second, first],
    ]) {
      const rules = company(levels.map((level) => profile(["m1"], access(level))));
      expect(seenBy(rules, "m1")).toEqual(seen);
      expect(rules.readsOwn("m1", "W1")).toBe(seen.length > 0);
    }
  });
});
