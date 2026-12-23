import { describe, expect, it } from "vitest";

import { RateLimited } from "@habitat-network/connector-sdk";

import { backfillPass, monthPass, recentPass } from "../src/calls.ts";
import { scorecardsPass } from "../src/scorecards.ts";
import { company, DAY, dids, HOUR, NOW, setup as start, warnings } from "./steps.ts";

const PATH = "/v2/stats/activity/scorecards";
const COLLECTION = "answeredScorecard";
const ago = (days: number) => new Date(NOW - days * DAY).toISOString();

type T = Awaited<ReturnType<typeof setup>>;

async function setup(gong = company()) {
  const t = await start(gong);
  return {
    ...t,
    call: (c: object = {}) => gong.addCall({ started: ago(1), primaryUserId: "r1", ...c }),
    /** Filled in by m1, about r1. */
    scorecard: (callId: string, s: object = {}) =>
      gong.addScorecard({ callId, reviewedUserId: "r1", reviewerUserId: "m1", ...s }),
    held: () => Object.keys(t.records(COLLECTION)),
    of: (id: string) => t.readers(id, COLLECTION),
  };
}

describe("who reads a scorecard", () => {
  it.each([
    ["PUBLIC", ["m1", "r1", "r2", "vp"]],
    ["MANAGERS", ["m1", "vp"]],
    ["MANAGERS_AND_REVIEWEE", ["m1", "r1", "vp"]],
    ["PRIVATE", ["m1"]],
    ["OPT_IN_USERS", ["m1"]],
    ["SOMETHING_NEW", ["m1"]],
    ["constructor", ["m1"]],
    [null, ["m1"]],
  ])("a %s scorecard is read by %j", async (visibilityType, readers) => {
    const t = await setup();
    const id = t.scorecard(t.call(), { visibilityType });
    await t.run(recentPass, scorecardsPass);
    expect(t.of(id)).toEqual(dids(...readers));
  });

  it("lets no manager read a scorecard on a report's private call", async () => {
    const t = await setup();
    const call = t.call({ isPrivate: true });
    const readers = async (visibilityType: string) => {
      const id = t.scorecard(call, { visibilityType });
      await t.run(recentPass, scorecardsPass);
      return t.of(id);
    };
    expect(await readers("PUBLIC")).toEqual(dids("r1"));
    expect(await readers("MANAGERS")).toEqual([]);
    expect(await readers("MANAGERS_AND_REVIEWEE")).toEqual(dids("r1"));
    expect(await readers("PRIVATE")).toEqual([]);
  });

  it("gives an automatic scorecard with no reviewer and PRIVATE to nobody", async () => {
    const t = await setup();
    const call = t.call();
    const automatic = { reviewerUserId: null, reviewMethod: "AUTOMATIC" };
    const ids = [
      t.scorecard(call, { ...automatic, visibilityType: "PRIVATE" }),
      t.scorecard(call, { visibilityType: "MANAGERS", reviewedUserId: null }),
    ];
    await t.run(recentPass, scorecardsPass);
    for (const id of ids) expect(t.of(id)).toEqual([]);
  });

  it("follows a change of its visibility", async () => {
    const t = await setup();
    const id = t.scorecard(t.call());
    await t.run(recentPass, scorecardsPass);
    t.gong.scorecards[0]!.visibilityType = "PRIVATE";
    await t.run(scorecardsPass);
    expect(t.of(id)).toEqual(dids("m1"));
  });
});

describe("a scorecard's call", () => {
  it("is found by its 64-bit id, and the record is what Gong sent", async () => {
    const t = await setup();
    const call = t.call({ id: "7782342274025937895" });
    const answers = [{ questionId: "9007199254740993", score: 4.5, answerText: null }];
    const id = t.scorecard(call, { answers });
    await t.run(recentPass, scorecardsPass);
    expect(t.records(COLLECTION)[id]).toEqual({
      $type: `network.habitat.connector.gong.${COLLECTION}`,
      answeredScorecardId: id,
      callId: call,
      callStartTime: ago(1),
      reviewedUserId: "r1",
      reviewerUserId: "m1",
      reviewMethod: "MANUAL",
      visibilityType: "PUBLIC",
      answers: [{ questionId: "9007199254740993", score: "4.5" }],
    });
  });

  it("skips a scorecard whose call is not mirrored", async () => {
    const t = await setup();
    const id = t.scorecard(t.call());
    await t.run(scorecardsPass);
    expect(t.held()).toEqual([]);
    await t.run(recentPass, scorecardsPass);
    expect(t.held()).toEqual([id]);
  });

  it("moves a scorecard when its call becomes private", async () => {
    const t = await setup();
    const call = t.call();
    const id = t.scorecard(call);
    await t.run(recentPass, scorecardsPass);
    expect(t.of(id)).toEqual(dids("m1", "r1", "r2", "vp"));
    t.gong.setPrivate(call, true);
    await t.run(recentPass);
    expect(t.of(id)).toBeUndefined();
    expect(Object.keys(t.store.due())).toEqual(["scorecards"]);
    await t.run(scorecardsPass);
    expect(t.of(id)).toEqual(dids("r1"));
  });

  it("gets nothing new where it is while it leaves, nor keeps there what left", async () => {
    const t = await setup();
    const call = t.call();
    const [old, moved] = [t.scorecard(call), t.scorecard(call, { visibilityType: "PRIVATE" })];
    await t.run(recentPass, scorecardsPass);
    // A crash as the call, made private, was about to leave.
    t.store.leavingSpace([call]);
    const added = t.scorecard(call);
    t.gong.scorecards[1]!.visibilityType = "PUBLIC";
    await t.run(scorecardsPass);
    expect(t.held()).toEqual([old]);
    await t.run(recentPass, scorecardsPass);
    expect(t.held()).toEqual([old, moved, added]);
  });

  it("gone from here takes along those a crash left", async () => {
    const t = await setup();
    const call = t.call();
    t.scorecard(call);
    await t.run(recentPass, scorecardsPass);
    t.store.forgetCalls([call]);
    await t.run(scorecardsPass);
    expect(t.held()).toEqual([]);
  });
});

describe("the listing", () => {
  it("goes back month by month to the chosen date, newest first", async () => {
    const t = await setup();
    t.store.setSince("2026-10-15T00:00:00Z");
    await t.run(scorecardsPass);
    // Gong's days are the company's: the client asks for the days around them too.
    expect(t.asked(PATH).map((b) => [b.filter.callFromDate, b.filter.callToDate])).toEqual([
      ["2026-11-30", "2026-12-22"],
      ["2026-10-31", "2026-12-03"],
      ["2026-10-14", "2026-11-03"],
    ]);
  });

  it("goes back to the oldest call when a later date was chosen since", async () => {
    const t = await setup();
    const id = t.scorecard(t.call({ started: ago(25) }));
    await t.run(monthPass, scorecardsPass);
    t.store.setSince(ago(2));
    await t.run(scorecardsPass);
    expect(t.held()).toEqual([id]);
  });

  it("that takes days begins each with the newest calls, then goes on where it was", async () => {
    const t = await setup();
    t.store.setSince("2026-09-10T00:00:00Z");
    t.gong.pageSize = 2;
    const calls = ["09", "10", "11", "12"].map((m) => t.call({ started: `2026-${m}-12T10:00:00Z` }));
    for (const call of calls) for (let i = 0; i < 6; i++) t.scorecard(call);
    t.asked(PATH);
    const months: string[] = [];
    let added: string | undefined;
    await t.run(backfillPass);
    for (let day = 0, done = false; !done; day++) {
      for (let step = 0; step < 6 && !done; step++) {
        done = await t.step(scorecardsPass);
        const [asked] = t.asked(PATH);
        if (!asked) continue;
        const from = new Date(Date.parse(asked.filter.callFromDate) + 2 * DAY).toISOString();
        months.push(from.slice(5, 7) + (asked.cursor ? "+" : ""));
      }
      if (added) expect(t.held()).toContain(added);
      if (day < 2) added = t.scorecard(calls[3]!);
      t.wait(DAY);
      months.push("|");
    }
    expect(months.join(" ").split(" | ")).toEqual([
      "12 12+ 12+ 11 11+ 11+",
      "12 12+ 12+ 12+ 10 10+",
      "12 12+ 12+ 12+ 10+ 09",
      "12 12+ 12+ 12+ 09+ 09+",
      "|",
    ]);
    expect(t.held()).toHaveLength(26);
    // Nor does another such run take out what it saw on the days before its last.
    while (!(await t.step(scorecardsPass))) if (t.asked(PATH).length > 0) t.wait(DAY / 4);
    expect(t.held()).toHaveLength(26);
  });

  /** Three pages of two this month, one gone from Gong since they were read. */
  async function paged() {
    const t = await setup();
    t.gong.pageSize = 2;
    const call = t.call();
    const ids = Array.from({ length: 6 }, () => t.scorecard(call));
    await t.run(recentPass, scorecardsPass);
    expect(t.held()).toEqual(ids);
    t.gong.scorecards.splice(1, 1);
    t.gong.requests.length = 0;
    return { ...t, ids, left: ids.filter((id) => id !== ids[1]) };
  }

  it("takes out what it no longer has, once it was read to its end", async () => {
    const t = await paged();
    while (!(await t.step(scorecardsPass))) {
      // The first month's pages are read, but not the older months.
      if (t.asked(PATH).some((b) => b.filter.callFromDate > "2026-02")) {
        expect(t.held()).toEqual(t.ids);
      }
    }
    expect(t.held()).toEqual(t.left);
  });

  it.each([
    ["an error", () => new Response("{}", { status: 500 })],
    ["a rate limit", () => { throw new RateLimited(5); }],
    ["an answer too large", undefined],
  ])("takes nothing out when it ends in %s, and goes on from there", async (_, answer) => {
    const t = await paged();
    t.onRequest((path, body) => {
      if (path !== PATH || !body.cursor) return;
      if (answer) return answer();
      t.gong.responseLimit = 10;
    });
    await expect(t.run(scorecardsPass)).rejects.toThrow();
    expect(t.held()).toEqual(t.ids);
    t.onRequest(() => {});
    t.gong.responseLimit = 5 << 20;
    await t.run(scorecardsPass);
    expect(t.held()).toEqual(t.left);
  });

  it("starts the month again when a cursor is refused, but not for ever", async () => {
    const t = await paged();
    await t.step(scorecardsPass);
    t.gong.expireCursors();
    await t.run(scorecardsPass);
    expect(t.held()).toEqual(t.left);
    const asked = () => t.asked(PATH).filter((b) => b.filter.callFromDate === "2026-11-30");
    expect(asked().map((b) => !!b.cursor)).toEqual([false, true, false, true, true]);

    t.gong.scorecards.splice(0, 1);
    t.onRequest((path, body) => {
      if (path === PATH && body.cursor) return new Response("{}", { status: 400 });
    });
    await expect(t.run(scorecardsPass)).rejects.toThrow("HTTP 400");
    expect(t.held()).toEqual(t.left);
  });

  it("fails on a refusal of its first page", async () => {
    const t = await setup();
    t.gong.failNext(PATH, 400);
    await expect(t.run(scorecardsPass)).rejects.toThrow("HTTP 400");
  });
});

describe("a scorecard not written", () => {
  it("is left out with a warning when pear would refuse its size", async () => {
    const t = await setup();
    const call = t.call();
    const id = t.scorecard(call, { answers: [{ answerText: "x".repeat(1_000_001) }] });
    const other = t.scorecard(call);
    await t.run(recentPass, scorecardsPass);
    expect(t.held()).toEqual([other]);
    expect(warnings).toEqual([
      ["gong connector: record too large for pear", expect.objectContaining({ id })],
    ]);
  });

  it("comes with the next run when its space was held back, and is not taken for gone", async () => {
    const t = await setup();
    const call = t.call();
    const id = t.scorecard(call);
    await t.run(recentPass, scorecardsPass);
    const added = t.scorecard(call);
    const { key } = t.store.spaces("scorecards")[0]!;
    t.onPoint((what) => {
      if (what === "beginWindow") t.store.touch([key]);
    });
    await t.run(scorecardsPass);
    expect(t.held()).toEqual([id]);
    t.onPoint(() => {});
    await t.run(scorecardsPass);
    expect(t.held()).toEqual([id, added]);
  });
});

describe("a crash at any point", () => {
  it("ends the same, and never shows a scorecard to more people", async () => {
    /** One unchanged, one gone, one hidden, one new, and one whose call is now private. */
    const changed = async (): Promise<T> => {
      const t = await setup();
      t.gong.pageSize = 2;
      const [open, closed] = [t.call({ id: "c1" }), t.call({ id: "c2" })];
      const add = (answeredScorecardId: string, call: string) =>
        t.scorecard(call, { answeredScorecardId });
      for (const id of ["1", "2", "3"]) add(id, open);
      add("4", closed);
      await t.run(recentPass, scorecardsPass);
      t.gong.scorecards.splice(1, 1);
      t.gong.scorecards[1]!.visibilityType = "PRIVATE";
      add("5", open);
      t.gong.setPrivate(closed, true);
      await t.run(recentPass);
      return t;
    };
    const readers = (t: T) => t.held().map((id) => [id, t.of(id)]);
    const want = [
      ["1", dids("m1", "r1", "r2", "vp")],
      ["3", dids("m1")],
      ["4", dids("r1")],
      ["5", dids("m1", "r1", "r2", "vp")],
    ];
    let points = 0;
    for (let failAt = 1; ; failAt++) {
      const t = await changed();
      let at = 0;
      let failed = "";
      t.onPoint((what) => {
        if (++at !== failAt) return;
        failed = what;
        throw new Error("crash");
      });
      const outcome = await t.run(scorecardsPass).catch((err: Error) => err.message);
      t.onPoint(() => {});
      if (!failed) {
        expect(readers(t)).toEqual(want);
        break;
      }
      expect(outcome).toBe("crash");
      points++;
      await t.apply();
      if (failAt % 2) t.wait(HOUR);
      await t.run(scorecardsPass);
      expect(readers(t), `crashed after ${failed}`).toEqual(want);
    }
    expect(points).toBeGreaterThan(30);
  }, 60_000);
});
