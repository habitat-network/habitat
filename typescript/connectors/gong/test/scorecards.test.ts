import { describe, expect, it } from "vitest";

import { RateLimited } from "@habitat-network/connector-sdk";

import { backfillPass, monthPass, recentPass } from "../src/calls.ts";
import { scorecardsPass } from "../src/scorecards.ts";
import {
  company,
  DAY,
  dids,
  HOUR,
  NOW,
  setup as start,
  warnings,
} from "./steps.ts";

const PATH = "/v2/stats/activity/scorecards";
const COLLECTION = "network.habitat.connector.gong.answeredScorecard";
const ago = (days: number) => new Date(NOW - days * DAY).toISOString();

type T = Awaited<ReturnType<typeof setup>>;

async function setup(gong = company()) {
  const t = await start(gong);
  return {
    ...t,
    /** The day after, it lists by review and begins a sweep once more. */
    async nextDay() {
      t.wait(DAY);
      await t.run(scorecardsPass);
    },
    call: (c: object = {}) => gong.addCall({ started: ago(1), primaryUserId: "r1", ...c }),
    /** Each request for scorecards since last asked: by what days, and whether on a later page. */
    listed: () =>
      t.asked(PATH).map(({ filter: f, cursor }) => {
        const by = f.reviewFromDate ? "review" : "call";
        const [from, to] = [f[`${by}FromDate`], f[`${by}ToDate`]].map((day) => day.slice(5));
        return `${by} ${from} ${to}${cursor ? " +" : ""}`;
      }),
    /** Filled in by m1, about r1. As the call started, unless said when. */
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
    const kinds = ["PUBLIC", "MANAGERS", "MANAGERS_AND_REVIEWEE", "PRIVATE"];
    const ids = kinds.map((visibilityType) => t.scorecard(call, { visibilityType }));
    await t.run(recentPass, scorecardsPass);
    expect(ids.map(t.of)).toEqual([dids("r1"), [], dids("r1"), []]);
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
    await t.nextDay();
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
      $type: COLLECTION,
      answeredScorecardId: id,
      callId: call,
      callStartTime: ago(1),
      reviewTime: ago(1),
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
    await t.run(recentPass);
    await t.nextDay();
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
    t.listed();
    // What the sweep leaves of the day's requests is for this.
    t.allow(30);
    await t.run(scorecardsPass);
    expect(t.of(id)).toEqual(dids("r1"));
    // The day of its call, and those around it.
    expect(t.listed()).toEqual(["call 12-18 12-21"]);
    await t.run(scorecardsPass);
    expect(t.listed()).toEqual([]);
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
    // Not again and again while the call waits.
    t.listed();
    await t.run(recentPass, scorecardsPass);
    expect(t.listed()).toEqual([]);
    t.wait(4 * HOUR);
    await t.run(scorecardsPass);
    expect(t.held()).toEqual([old, moved, added]);
  });

  it("gone from here takes along those a crash left", async () => {
    const t = await setup();
    const call = t.call();
    t.scorecard(call);
    await t.run(recentPass, scorecardsPass);
    t.store.forgetCalls([call]);
    await t.nextDay();
    expect(t.held()).toEqual([]);
  });

  it.each(["too large", "refused"])("is looked for the next day if the answer is %s", async (how) => {
    const t = await setup();
    t.gong.pageSize = 2;
    const call = t.call({ started: ago(20) });
    const ids = [1, 2, 3].map(() => t.scorecard(call));
    await t.run(monthPass, scorecardsPass);
    t.gong.setPrivate(call, true);
    await t.run(monthPass);
    let bad = true;
    t.onRequest((path, body) => {
      t.gong.responseLimit = 5 << 20;
      if (!bad || path !== PATH || !body.cursor) return;
      if (how === "refused") return new Response("{}", { status: 400 });
      t.gong.responseLimit = 10;
    });
    t.allow(30);
    const errors = await t.runOn(scorecardsPass);
    expect(errors).toEqual(how === "refused" ? [expect.stringContaining("HTTP 400")] : []);
    expect(t.held()).toEqual(ids.slice(0, 2));
    bad = false;
    t.listed();
    await t.run(scorecardsPass);
    expect(t.listed()).toEqual([]);
    await t.nextDay();
    expect(t.held()).toEqual(ids);
    expect(ids.map(t.of)).toEqual(ids.map(() => dids("r1")));
  });

  it("may move at any time of a sweep: its scorecards come back, and no others go", async () => {
    let steps = 0;
    for (let moveAt = 0; moveAt === 0 || moveAt < steps; moveAt++) {
      const t = await setup();
      t.gong.pageSize = 2;
      // The second is in the newest window, and not in the days listed around the next one.
      const calls = [1, 4, 12].map((days) => t.call({ started: ago(days) }));
      const ids = calls.flatMap((call) => [1, 2, 3].map(() => t.scorecard(call)));
      await t.run(monthPass);
      const want = new Map(ids.map((id) => [id, dids("m1", "r1", "r2", "vp")]));
      steps = 0;
      for (let done = false; !done; steps++) {
        if (steps === moveAt) {
          t.gong.setPrivate(calls[1]!, true);
          await t.run(monthPass);
          // One more, that perhaps only the listing of that day brings.
          ids.splice(6, 0, t.scorecard(calls[1]!));
          for (const id of ids.slice(3, 7)) want.set(id, dids("r1"));
        }
        done = await t.step(scorecardsPass);
      }
      await t.run(scorecardsPass);
      expect(Object.fromEntries(t.held().map((id) => [id, t.of(id)])), `at ${moveAt}`).toEqual(
        Object.fromEntries(want),
      );
    }
    expect(steps).toBeGreaterThan(8);
  });
});

describe("the listing by review", () => {
  it("brings a new scorecard on an old call within a day, for one request", async () => {
    const t = await setup();
    const call = t.call({ started: ago(200) });
    await t.run(backfillPass, scorecardsPass);
    const id = t.scorecard(call, { reviewTime: ago(-0.1) });
    t.listed();
    t.wait(DAY);
    t.allow(30);
    await t.run(scorecardsPass);
    // Its days are the company's: a day ahead of UTC, perhaps, or behind.
    expect(t.listed()).toEqual(["review 12-14 12-23"]);
    expect(t.of(id)).toEqual(dids("m1", "r1", "r2", "vp"));
    await t.run(scorecardsPass);
    expect(t.listed()).toEqual([]);
  });

  it("takes nothing out", async () => {
    const t = await setup();
    const id = t.scorecard(t.call());
    await t.run(recentPass, scorecardsPass);
    t.gong.scorecards.length = 0;
    t.allow(30);
    await t.nextDay();
    expect(t.held()).toEqual([id]);
    expect(t.short()).toBe(true);
    t.allow(100);
    await t.nextDay();
    expect(t.short()).toBe(false);
    expect(t.held()).toEqual([]);
  });

  it.each(["too large", "refused"])("that is %s on its second page is tried the next day", async (how) => {
    const t = await setup();
    t.gong.pageSize = 2;
    const call = t.call({ started: ago(40) });
    await t.run(backfillPass);
    const ids = [1, 2, 3].map(() => t.scorecard(call, { reviewTime: ago(1) }));
    t.allow(100);
    let bad = true;
    t.onRequest((path, body) => {
      t.gong.responseLimit = 5 << 20;
      if (!bad || path !== PATH || !body.cursor || !body.filter.reviewFromDate) return;
      if (how === "refused") return new Response("{}", { status: 400 });
      t.gong.responseLimit = 10;
    });
    const errors = await t.runOn(scorecardsPass);
    expect(errors).toEqual(how === "refused" ? [expect.stringContaining("HTTP 400")] : []);
    expect(warnings).toHaveLength(how === "refused" ? 0 : 1);
    // The sweep went on, and had them all.
    expect(t.held()).toEqual(ids);
    bad = false;
    t.listed();
    t.allow(32);
    await t.nextDay();
    expect(t.listed().slice(0, 2)).toEqual(["review 12-14 12-23", "review 12-14 12-23 +"]);
  });
});

describe("the sweep", () => {
  it("goes back week by week to the oldest call, once a day at most", async () => {
    const t = await setup();
    for (const days of [1, 22]) t.call({ started: ago(days) });
    await t.run(monthPass);
    t.listed();
    await t.run(scorecardsPass);
    // Each with the days around it, as Gong's days are the company's.
    expect(t.listed()).toEqual([
      "review 12-13 12-22",
      "call 12-13 12-22",
      "call 12-06 12-15",
      "call 11-29 12-08",
      "call 11-27 12-01",
    ]);
    await t.run(scorecardsPass);
    expect(t.listed()).toEqual([]);
    await t.nextDay();
    expect(t.listed().slice(0, 3)).toEqual([
      "review 12-14 12-23",
      "call 12-14 12-23",
      "call 12-07 12-16",
    ]);
  });

  it("goes on the next day where it stopped, and leaves some requests for calls that move", async () => {
    const t = await setup();
    for (const days of [1, 22]) t.call({ started: ago(days) });
    await t.run(monthPass);
    t.listed();
    const swept: string[][] = [];
    for (let day = 0; day < 3; day++) {
      t.allow(33);
      await t.run(scorecardsPass);
      swept.push(t.listed().filter((asked) => asked.startsWith("call")));
      t.wait(DAY);
    }
    expect(swept).toEqual([
      ["call 12-13 12-22", "call 12-06 12-15"],
      ["call 11-29 12-08", "call 11-27 12-01"],
      ["call 12-15 12-24", "call 12-08 12-17"],
    ]);
  });

  it("goes to an old call: what was hidden or deleted there is gone after one", async () => {
    const t = await setup();
    const call = t.call({ started: ago(100) });
    const [hidden, gone, kept] = [t.scorecard(call), t.scorecard(call), t.scorecard(call)];
    await t.run(backfillPass, scorecardsPass);
    expect(t.held()).toEqual([hidden, gone, kept]);
    t.gong.scorecards[0]!.visibilityType = "PRIVATE";
    t.gong.scorecards.splice(1, 1);
    await t.nextDay();
    expect(t.held()).toEqual([hidden, kept]);
    expect(t.of(hidden)).toEqual(dids("m1"));
  });

  it("keeps the scorecards of calls at the edge of a window, wherever the company is", async () => {
    const t = await setup();
    // The newest windows begin on the 14th and the 7th, those of the next day a day later.
    const at = [
      ["2026-12-14T00:00:00Z", "2026-12-13T12:00:00-12:00"],
      ["2026-12-14T00:00:00Z", "2026-12-14T14:00:00+14:00"],
      ["2026-12-13T23:59:59Z", "2026-12-13T11:59:59-12:00"],
      ["2026-12-13T23:59:59Z", "2026-12-14T13:59:59+14:00"],
      ["2026-12-07T00:00:00Z", "2026-12-06T12:00:00-12:00"],
      ["2026-12-06T23:59:59Z", "2026-12-07T13:59:59+14:00"],
    ];
    const ids = at.map(([started, callStartTime]) =>
      t.scorecard(t.call({ started }), { callStartTime }),
    );
    await t.run(monthPass, scorecardsPass);
    for (let day = 0; day < 8; day++) {
      expect(t.held()).toEqual(ids);
      t.wait(DAY);
      while (!(await t.step(scorecardsPass))) expect(t.held()).toEqual(ids);
    }
  });

  /**
   * Three pages of two on a call 10 days old, and one scorecard on an older one. Two are gone from
   * Gong since they were read, one of each.
   */
  async function paged() {
    const t = await setup();
    t.gong.pageSize = 2;
    const [call, older] = [t.call({ started: ago(10) }), t.call({ started: ago(20) })];
    const ids = Array.from({ length: 6 }, () => t.scorecard(call));
    ids.push(t.scorecard(older));
    await t.run(monthPass, scorecardsPass);
    expect(t.held()).toEqual(ids);
    t.gong.scorecards.splice(6, 1);
    t.gong.scorecards.splice(1, 1);
    t.wait(DAY);
    t.listed();
    return { ...t, ids, left: ids.filter((_, i) => i !== 1 && i !== 6) };
  }
  const WINDOW = "call 12-07 12-16";

  it("takes out what is gone though pear fails another of the window", async () => {
    const t = await setup();
    const call = t.call({ started: ago(100) });
    t.scorecard(call);
    const kept = t.scorecard(call);
    await t.run(backfillPass, scorecardsPass);
    t.gong.scorecards.splice(0, 1);
    t.scorecard(call, { reviewTime: ago(100) });
    t.failPuts();
    await expect(t.nextDay()).rejects.toThrow();
    expect(t.held()).toEqual([kept]);
  });

  it("goes on past one that pear refuses", async () => {
    const t = await paged();
    const [bad, other] = [t.ids[0]!, t.ids[2]!];
    for (const s of t.gong.scorecards) s.overallScore = 5;
    t.refuse(bad);
    await t.run(scorecardsPass);
    expect(t.held()).toEqual(t.left.filter((id) => id !== bad));
    expect(t.records(COLLECTION)[other]).toMatchObject({ overallScore: 5 });
  });

  it("takes out what Gong no longer has as each window was read to its end", async () => {
    const t = await paged();
    let pages = 0;
    while (!(await t.step(scorecardsPass))) {
      pages += t.listed().filter((asked) => asked.startsWith(WINDOW)).length;
      if (pages < 3) expect(t.held()).toEqual(t.ids);
    }
    expect(pages).toBe(3);
    expect(t.held()).toEqual(t.left);
  });

  it.each([
    ["an error", () => new Response("{}", { status: 500 })],
    ["a rate limit", () => { throw new RateLimited(5); }],
  ])("takes nothing out of a window that ends in %s, and goes on from there", async (_, answer) => {
    const t = await paged();
    t.onRequest((path, body) => {
      if (path === PATH && body.cursor) return answer();
    });
    await expect(t.run(scorecardsPass)).rejects.toThrow();
    expect(t.held()).toEqual(t.ids);
    t.onRequest(() => {});
    t.listed();
    await t.run(scorecardsPass);
    expect(t.listed().slice(0, 2)).toEqual([`${WINDOW} +`, `${WINDOW} +`]);
    expect(t.held()).toEqual(t.left);
  });

  it("goes on past a page too large, taking nothing out of that window", async () => {
    const t = await paged();
    t.onRequest((path, body) => {
      t.gong.responseLimit = path === PATH && body.cursor ? 10 : 5 << 20;
    });
    await t.run(scorecardsPass);
    expect(t.held()).toEqual(t.ids.slice(0, 6));
    expect(warnings).toEqual([
      ["gong connector: answer too large for pear's proxy", expect.anything()],
    ]);
    t.onRequest(() => {});
    t.gong.responseLimit = 5 << 20;
    await t.nextDay();
    expect(t.held()).toEqual(t.left);
  });

  it.each(["held back", "on a call to be read again"])(
    "takes out what is gone beside one %s, which is still to come",
    async (how) => {
      const t = await paged();
      const call = t.gong.calls[0]!.metaData.id;
      const added = t.scorecard(call);
      const { key } = t.store.spaces("scorecards")[0]!;
      if (how === "held back") {
        t.onPoint((_, what) => {
          if (what === PATH) t.store.touch([key]);
        });
      } else t.store.owesContent([call]);
      await t.run(scorecardsPass);
      expect(t.held()).toEqual(t.left);
      expect(t.store.owedDays()).toEqual([]);

      t.onPoint(() => {});
      t.store.gotContent([call]);
      t.wait(4 * HOUR);
      expect(t.store.owedDays()).toMatchObject([{ day: "2026-12-10" }]);
      t.allow(30);
      await t.run(scorecardsPass);
      expect(t.held()).toEqual([...t.left, added]);
      expect(t.store.owedDays()).toEqual([]);
    },
  );

  it("has one back in the next round that it missed as the pages shifted", async () => {
    const t = await paged();
    let shifted = false;
    t.onRequest((path, body) => {
      if (path !== PATH || !body.cursor || shifted) return;
      shifted = true;
      // The first page had it, so the third is on none now.
      t.gong.scorecards.shift();
    });
    await t.run(scorecardsPass);
    expect(t.held()).toEqual(t.left.filter((id) => id !== t.ids[3]));
    // No day was listed again for it.
    expect(t.listed().filter((q) => q.startsWith(WINDOW))).toEqual([WINDOW, `${WINDOW} +`]);
    expect(t.store.owedDays()).toEqual([]);
    await t.nextDay();
    expect(t.held()).toEqual(t.left.slice(1));
  });

  it("halves the window when a cursor is refused", async () => {
    const t = await paged();
    // The review listing, the newest window and what was not in it, the first page of this one.
    for (let i = 0; i < 4; i++) await t.step(scorecardsPass);
    expect(t.listed().at(-1)).toBe(WINDOW);
    t.gong.expireCursors();
    await t.run(scorecardsPass);
    expect(t.listed()).toEqual([
      `${WINDOW} +`,
      "call 12-10 12-16",
      "call 12-10 12-16 +",
      "call 12-10 12-16 +",
      // Then of a week again.
      "call 12-03 12-12",
      "call 12-03 12-12 +",
      "call 12-03 12-12 +",
      "call 11-29 12-05",
    ]);
    expect(t.held()).toEqual(t.left);
  });

  it("reports a day whose cursors are always refused, and goes on to older ones", async () => {
    const t = await paged();
    t.onRequest((path, body) => {
      if (path === PATH && body.cursor) return new Response("{}", { status: 400 });
    });
    const errors = await t.runOn(scorecardsPass);
    // The day of the call is listed with those around it.
    expect(errors).toEqual([1, 2, 3].map(() => expect.stringContaining("HTTP 400")));
    expect(t.held()).toEqual(t.ids.slice(0, 6));
    t.onRequest(() => {});
    await t.nextDay();
    expect(t.held()).toEqual(t.left);
  });

  it("comes to its end though cursors expire every night", async () => {
    const t = await setup();
    t.gong.pageSize = 2;
    // Three pages in the newest month, five in the one before.
    const days = [2, 4, 6, 8, 10, 12, 25, 27, 29, 31, 33, 35, 37, 39, 41, 43];
    const cards = days.map((d) => t.scorecard(t.call({ started: ago(d) })));
    await t.run(backfillPass, scorecardsPass);
    expect(t.held()).toEqual(cards);
    t.gong.scorecards.splice(15, 1);
    t.gong.scorecards.splice(0, 1);
    let nights = 0;
    while (t.held().length > 14) {
      expect(++nights).toBeLessThan(10);
      t.gong.expireCursors();
      t.wait(DAY);
      // Six requests, and what is left for calls that move.
      t.allow(36);
      expect(await t.runOn(scorecardsPass)).toEqual([]);
    }
    expect(t.held()).toEqual(cards.slice(1, 15));
  });

  it("fails on a refusal of its first page", async () => {
    const t = await setup();
    t.onRequest((path) => {
      if (path === PATH) return new Response("{}", { status: 400 });
    });
    await expect(t.run(scorecardsPass)).rejects.toThrow("HTTP 400");
    expect(t.store.scorecardsToToday()).toBe(false);
  });
});

describe("a Gong that refuses days to come", () => {
  /** Its day is the earliest it can be anywhere. */
  async function strict() {
    const t = await setup();
    t.gong.refusesFutureScorecards = true;
    Object.defineProperty(t.gong, "today", {
      get: () => new Date(t.now() - 12 * HOUR).toISOString().slice(0, 10),
    });
    let refused = 0;
    t.onRequest((path, { filter } = {}) => {
      if (path !== PATH) return;
      if ((filter.callToDate ?? filter.reviewToDate) > t.gong.today!) refused++;
    });
    return { ...t, refused: () => refused };
  }

  it("is asked up to its today, and refuses one request only", async () => {
    const t = await strict();
    const calls = [1, 20].map((days) => t.call({ started: ago(days) }));
    const [fresh, gone] = calls.map((call) => t.scorecard(call));
    await t.run(monthPass, scorecardsPass);
    expect(t.held()).toEqual([fresh, gone]);
    expect(t.listed().slice(0, 3)).toEqual([
      "review 12-13 12-22",
      "review 12-13 12-20",
      "call 12-13 12-20",
    ]);
    t.gong.scorecards.splice(1, 1);
    await t.nextDay();
    expect(t.held()).toEqual([fresh]);
    expect(t.refused()).toBe(1);
  });

  it("is asked for days to come again after 30 days, in case it takes them now", async () => {
    const t = await strict();
    t.call({ started: ago(1) });
    await t.run(recentPass, scorecardsPass);
    expect(t.refused()).toBe(1);
    t.wait(29 * DAY);
    await t.run(scorecardsPass);
    expect(t.refused()).toBe(1);
    t.wait(DAY);
    await t.run(scorecardsPass);
    // Refused still: left for 30 days more.
    expect(t.refused()).toBe(2);
    await t.nextDay();
    expect(t.refused()).toBe(2);
    t.gong.refusesFutureScorecards = false;
    t.wait(30 * DAY);
    t.listed();
    await t.run(scorecardsPass);
    // It is the 19th: not only up to its today any more.
    expect(t.listed()[0]).toBe("review 02-12 02-21");
  });

  it("is asked for a day that is over when all calls are of one that is not", async () => {
    const t = await strict();
    t.wait(18 * HOUR);
    const id = t.scorecard(t.call({ started: "2026-12-21T01:00:00Z" }));
    await t.run(recentPass, scorecardsPass);
    expect(t.listed().at(-1)).toBe("call 12-19 12-20");
    expect(t.held()).toEqual([]);
    t.wait(DAY);
    await t.run(scorecardsPass);
    await t.nextDay();
    expect(t.held()).toEqual([id]);
  });

  it("has nothing taken out of the days it was not asked for", async () => {
    const t = await strict();
    t.gong.refusesFutureScorecards = false;
    // Where the company is, the call started the day after.
    const id = t.scorecard(t.call({ started: "2026-12-20T11:00:00Z" }), {
      callStartTime: "2026-12-21T01:00:00+14:00",
      reviewTime: ago(30),
    });
    await t.run(recentPass, scorecardsPass);
    expect(t.held()).toEqual([id]);
    t.gong.refusesFutureScorecards = true;
    await t.nextDay();
    expect(t.held()).toEqual([id]);
  });

  it("gives back the scorecards of a call that moved today once the day is over", async () => {
    const t = await strict();
    t.gong.refusesFutureScorecards = false;
    const call = t.call({ started: ago(0.1) });
    const id = t.scorecard(call);
    await t.run(recentPass, scorecardsPass);
    t.gong.refusesFutureScorecards = true;
    t.gong.setPrivate(call, true);
    await t.run(recentPass);
    t.allow(30);
    await t.run(scorecardsPass);
    expect(t.held()).toEqual([]);
    // Not asked for again and again meanwhile.
    t.listed();
    await t.run(scorecardsPass);
    expect(t.listed()).toEqual([]);
    for (let i = 0; i < 6; i++) {
      t.wait(4 * HOUR);
      await t.run(scorecardsPass);
    }
    expect(t.of(id)).toEqual(dids("r1"));
    for (let i = 0; i < 6; i++) {
      t.wait(4 * HOUR);
      await t.run(scorecardsPass);
    }
    t.wait(4 * HOUR);
    expect(t.store.owedDays()).toEqual([]);
  });
});

describe("a scorecard not written", () => {
  it("is left out with a warning when pear would refuse its size", async () => {
    const t = await setup();
    const call = t.call();
    const answers = [{ answerText: "x".repeat(1_000_001) }];
    const id = t.scorecard(call, { answers, reviewTime: ago(30) });
    const other = t.scorecard(call);
    await t.run(recentPass, scorecardsPass);
    expect(t.held()).toEqual([other]);
    expect(warnings).toEqual([
      ["gong connector: record too large for pear", expect.objectContaining({ id })],
    ]);
  });

  it("comes some hours later when its space was held back", async () => {
    const t = await setup();
    const call = t.call();
    const id = t.scorecard(call);
    await t.run(recentPass, scorecardsPass);
    const added = t.scorecard(call);
    const { key } = t.store.spaces("scorecards")[0]!;
    t.onPoint((when, what) => {
      if (when === "after" && what.startsWith("/")) t.store.touch([key]);
    });
    await t.nextDay();
    expect(t.held()).toEqual([id]);
    t.onPoint(() => {});
    t.allow(30);
    await t.run(scorecardsPass);
    expect(t.held()).toEqual([id]);
    t.wait(4 * HOUR);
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
      t.wait(DAY);
      return t;
    };
    const everyone = dids("m1", "r1", "r2", "vp");
    /** Who may read each: whoever did before, and whoever is to. */
    const may: Record<string, string[]> = {
      1: everyone,
      2: everyone,
      3: everyone,
      4: dids("r1"),
      5: everyone,
    };
    const check = (t: T, when: string) => {
      for (const id of t.held()) {
        const others = t.of(id)!.filter((reader) => !may[id]!.includes(reader));
        expect(others, `${id} ${when}`).toEqual([]);
      }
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
      t.onPoint((when, what) => {
        if (when === "before" || what.startsWith("/") || ++at !== failAt) return;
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
      check(t, `as it crashed after ${failed}`);
      await t.apply();
      check(t, `once applied, crashed after ${failed}`);
      if (failAt % 2) t.wait(HOUR);
      await t.run(scorecardsPass);
      expect(readers(t), `crashed after ${failed}`).toEqual(want);
    }
    expect(points).toBeGreaterThan(30);
  }, 60_000);
});
