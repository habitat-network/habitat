import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { PearError } from "@habitat-network/connector-sdk";

import { refreshConnections } from "../src/connections.ts";
import { roundStep } from "../src/rounds.ts";
import type { Run } from "../src/run.ts";
import { Bed, Crash } from "./bed.ts";

const OPP = "Opportunity";
const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const LIMIT = [{ errorCode: "REQUEST_LIMIT_EXCEEDED", message: "by the test" }];

beforeEach(() => void vi.spyOn(console, "warn").mockImplementation(() => {}));
afterEach(() => void vi.restoreAllMocks());

/** These share their connections; two rows a page. */
function setup(...shared: string[]) {
  const bed = new Bed();
  bed.sf.pageSize = 2;
  bed.users("anna", "ben", "cat");
  bed.store.setObjects([OPP]);
  bed.shared(...shared);
  return bed;
}

/** n records these see. */
const records = (bed: Bed, n: number, ...names: string[]) =>
  Array.from({ length: n }, (_, i) => bed.record(OPP, { Name: `deal ${i}`, Amount: i }, ...names));
/** Which of these records the member reads, by their index: each once. */
const reads = (bed: Bed, name: string, ids: string[]) =>
  ids.flatMap((id, i) => bed.reads(name, id).map(() => i));
const pearLog = (bed: Bed) =>
  bed.log.splice(0).filter((w) => /^pear\.(put|delete|create)\w*$/.test(w)).map((w) => w.slice(5));
const listing = (after?: string) => (after ? `Id > '${after}' ORDER BY Id` : `FROM ${OPP} ORDER BY Id`);
const step = (bed: Bed, more: Partial<Run> = {}, parallel = 2) => roundStep(bed.run(more), parallel);
/** A new round, of which nothing was asked yet. */
async function begin(bed: Bed) {
  await refreshConnections(bed.run(), bed.sources);
  bed.store.progress.beginRound();
  bed.log.length = bed.sf.requests.length = 0;
}
const soql = (bed: Bed) => bed.sf.requests.flatMap((r) => r.soql);
const expectSound = (bed: Bed) => expect([bed.h.violations, bed.h.failures]).toEqual([[], []]);

describe("a round", () => {
  it("shows two members their own records", async () => {
    const bed = setup("anna", "ben");
    const both = records(bed, 3, "anna", "ben");
    const own = records(bed, 1, "anna");
    await bed.round();
    expect([reads(bed, "anna", [...both, ...own]), reads(bed, "ben", [...both, ...own])]).toEqual([
      [0, 1, 2, 3],
      [0, 1, 2],
    ]);
    expect(bed.reads("ben", OPP)).toHaveLength(1);
    expect(bed.store.progress.round()!.finishedAt).toBeDefined();
    expectSound(bed);
  });

  it("removes a record a member lost though it did not change, before the round ends", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 6, "anna", "ben");
    await bed.round();
    bed.share(ids[0]!, "ben", false);
    await begin(bed);
    // Described, then the first page of three.
    await step(bed);
    expect(await step(bed)).toBe(false);
    await bed.drain();
    expect(bed.store.progress.nextTurns(2)).toHaveLength(2);
    expect([reads(bed, "ben", ids), reads(bed, "anna", ids)]).toEqual([
      [1, 2, 3, 4, 5],
      [0, 1, 2, 3, 4, 5],
    ]);
    expectSound(bed);
  });

  it("gives a new reader a record once every connection has listed that object", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 2, "anna", "ben");
    const late = records(bed, 3, "anna");
    await bed.round();
    for (const id of late) bed.share(id, "ben");
    await begin(bed);
    await step(bed);
    // Ben alone, to the end.
    const run = bed.run();
    for (let after: string | undefined; ; ) {
      const [page] = await bed.client(1).run([{ kind: "list", object: OPP, after }]);
      if (!page || !("rows" in page)) throw new Error("no page");
      bed.store.progress.savePage(1, OPP, after, page.rows, page.done);
      if (page.done) break;
      after = page.rows.at(-1)!.id;
    }
    await roundStep(run, 1);
    await bed.drain();
    expect(reads(bed, "ben", late)).toEqual([]);
    await bed.settle();
    expect(reads(bed, "ben", [...ids, ...late])).toEqual([0, 1, 2, 3, 4]);
    expectSound(bed);
  });

  it("removes nobody past where a listing failed", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 6, "anna", "ben");
    await bed.round();
    for (const i of [0, 5]) bed.share(ids[i]!, "ben", false);
    // It is asked for once more.
    for (const _ of [1, 2]) bed.sf.failNext(bed.user("ben"), listing(ids[2]), 500);
    await bed.round();
    expect(reads(bed, "ben", ids)).toEqual([1, 2, 3, 4, 5]);
    expect(bed.store.progress.listingErrors()).toEqual([
      { slot: 1, object: OPP, error: "salesforce: HTTP 500 UNKNOWN_EXCEPTION: a fault" },
    ]);
    await bed.round();
    expect(reads(bed, "ben", ids)).toEqual([1, 2, 3, 4]);
    expect(bed.store.progress.listingErrors()).toEqual([]);
    expectSound(bed);
  });

  it("goes on where it was when one page did not come", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 6, "anna", "ben");
    await bed.round();
    for (const i of [0, 5]) bed.share(ids[i]!, "ben", false);
    bed.sf.failNext(bed.user("ben"), listing(ids[2]), 500);
    bed.sf.requests.length = 0;
    await bed.round();
    expect(reads(bed, "ben", ids)).toEqual([1, 2, 3, 4]);
    expect(soql(bed).filter((q) => q.includes(listing()))).toHaveLength(2);
    expect(bed.store.progress.listingErrors()).toEqual([]);
  });

  it("deletes a record deleted in Salesforce, and changes no space's readers", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 4, "anna", "ben");
    await bed.round();
    const spaces = bed.store.spaces().map((s) => [s.key, s.readers]);
    bed.sf.remove(ids[1]!);
    bed.log.length = 0;
    await bed.round();
    expect(bed.log).not.toContain("pear.setMembers");
    expect(bed.copies().map((c) => c.rkey)).not.toContain(ids[1]);
    expect(reads(bed, "anna", ids)).toEqual([0, 2, 3]);
    expect(bed.store.spaces().map((s) => [s.key, s.readers])).toEqual(spaces);
  });

  it("moves no record when a member joins who sees everything", async () => {
    const bed = setup("anna");
    const ids = records(bed, 5, "anna", "ben");
    await bed.round();
    pearLog(bed);
    bed.shared("anna", "ben");
    await bed.round();
    expect(reads(bed, "ben", ids)).toEqual([0, 1, 2, 3, 4]);
    expect(pearLog(bed)).toEqual([]);
  });

  it("reads for a member who joined without waiting for the next round", async () => {
    const bed = setup("anna");
    const ids = records(bed, 5, "anna", "ben");
    await bed.round();
    bed.shared("anna", "ben");
    bed.sf.requests.length = 0;
    await bed.settle();
    expect(reads(bed, "ben", ids)).toEqual([0, 1, 2, 3, 4]);
    expect(new Set(bed.sf.requests.map((r) => r.user))).toEqual(new Set([bed.user("ben")]));
  });

  it("moves no record when a member unshares, and they read nothing at once", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 5, "anna", "ben");
    await bed.round();
    pearLog(bed);
    bed.shared("anna");
    await refreshConnections(bed.run(), bed.sources);
    await bed.drain();
    expect([reads(bed, "ben", ids), bed.reads("ben", OPP)]).toEqual([[], []]);
    await bed.settle();
    expect(reads(bed, "anna", ids)).toEqual([0, 1, 2, 3, 4]);
    expect(pearLog(bed)).toEqual([]);
  });

  it("moves no record when an object is hidden from a member", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 5, "anna", "ben");
    await bed.round();
    pearLog(bed);
    bed.sf.hideObject(OPP, bed.user("ben"));
    await bed.round();
    expect([reads(bed, "ben", ids), reads(bed, "anna", ids)]).toEqual([[], [0, 1, 2, 3, 4]]);
    expect(pearLog(bed)).toEqual([]);
    bed.sf.hideObject(OPP, bed.user("ben"), false);
    await bed.round();
    expect(reads(bed, "ben", ids)).toEqual([0, 1, 2, 3, 4]);
  });

  it("takes a field away from a member without touching the others' copy", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 3, "anna", "ben");
    await bed.round();
    const [space] = bed.store.spaces();
    bed.sf.hideField(OPP, "Amount", bed.user("ben"));
    await bed.round();
    expect(bed.reads("ben", ids[1]!)).toMatchObject([{ Name: "deal 1" }]);
    expect(bed.reads("ben", ids[1]!)[0]).not.toHaveProperty("Amount");
    expect(bed.reads("anna", ids[1]!)).toMatchObject([{ Amount: "1" }]);
    expect(bed.store.spaces().map((s) => s.id)).toContain(space!.id);
    expectSound(bed);
  });

  it("reads records again in place when everyone gains a field", async () => {
    const bed = setup("anna", "ben");
    for (const name of ["anna", "ben"]) bed.sf.hideField(OPP, "Amount", bed.user(name));
    const ids = records(bed, 3, "anna", "ben");
    await bed.round();
    const before = bed.store.spaces().map((s) => s.key);
    for (const name of ["anna", "ben"]) bed.sf.hideField(OPP, "Amount", bed.user(name), false);
    pearLog(bed);
    let fewest = 3;
    bed.crashAfter = () => {
      fewest = Math.min(fewest, reads(bed, "ben", ids).length);
      return false;
    };
    await bed.round();
    expect(bed.reads("ben", ids[2]!)).toMatchObject([{ Amount: "2" }]);
    expect(bed.store.spaces().map((s) => s.key)).toEqual(before);
    expect(new Set(pearLog(bed))).toEqual(new Set(["putRecords"]));
    expect(fewest).toBe(3);
  });

  it("removes everything when the org changes", async () => {
    const bed = setup("anna", "ben");
    records(bed, 3, "anna", "ben");
    await bed.round();
    expect(bed.h.pear.spaces.size).toBeGreaterThan(0);
    bed.store.setOrg("00D000000000009AAA");
    await bed.drain();
    expect(bed.copies().flatMap((c) => c.readers)).toEqual([]);
    await bed.settle();
    // But for who is who.
    expect(bed.copies().filter((c) => c.key !== "self")).toEqual([]);
    expectSound(bed);
  });

  it("resumes a round after a crash from its cursors", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 6, "anna", "ben");
    await begin(bed);
    await step(bed);
    await step(bed);
    let calls = 0;
    bed.crashAfter = (what) => what === "store.savePage" && ++calls === 1;
    await expect(step(bed)).rejects.toThrow(Crash);
    bed.revive();
    bed.sf.requests.length = 0;
    await bed.settle();
    const pages = soql(bed).filter((q) => q.includes("ORDER BY Id"));
    expect(pages.some((q) => !q.includes("Id >"))).toBe(false);
    // Anna's second page was saved, Ben's was not.
    expect(pages.filter((q) => q.includes(ids[1]!))).toHaveLength(1);
    expect([reads(bed, "anna", ids), reads(bed, "ben", ids)]).toEqual([
      [0, 1, 2, 3, 4, 5],
      [0, 1, 2, 3, 4, 5],
    ]);
    expect(bed.store.progress.round()!.finishedAt).toBeDefined();
  });

  it("does not lose a loss to a crash after the page that showed it", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 3, "anna", "ben");
    await bed.round();
    bed.share(ids[0]!, "ben", false);
    await begin(bed);
    await step(bed);
    let saved = 0;
    bed.crashAfter = (what) => what === "store.savePage" && ++saved === 2;
    await expect(step(bed)).rejects.toThrow(Crash);
    bed.revive();
    // No more calls: nothing but what the store knows.
    await step(bed, { more: () => false });
    await bed.drain();
    expect(reads(bed, "ben", ids)).toEqual([1, 2]);
  });
});

describe("a step", () => {
  it("makes no call when none are left or its time is over, and stops in between", async () => {
    const bed = setup("anna", "ben");
    records(bed, 1, "anna", "ben");
    await begin(bed);
    expect(await step(bed, { more: () => false })).toBe(true);
    expect(await step(bed, { until: bed.clock })).toBe(false);
    expect(bed.sf.requests).toEqual([]);
    let calls = 1;
    await step(bed, { more: () => calls-- > 0 });
    expect(bed.sf.requests).toHaveLength(1);
  });

  it("asks through as many connections at once as it is told", async () => {
    const bed = setup("anna", "ben", "cat");
    await begin(bed);
    await step(bed, {}, 2);
    expect(bed.sf.requests.map((r) => r.user)).toEqual([bed.user("anna"), bed.user("ben")]);
  });

  it("goes on taking away what was lost though the others are told to wait", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 4, "anna", "ben");
    await bed.round();
    bed.share(ids[0]!, "anna", false);
    await begin(bed);
    await step(bed);
    bed.sf.failNext(bed.user("ben"), "POST", 403, LIMIT);
    expect(await step(bed)).toBe(false);
    await bed.drain();
    expect(reads(bed, "anna", ids)).toEqual([1, 2, 3]);
    // Ben's copy was the same one, and only he could fetch him another.
    expect(reads(bed, "ben", ids)).toEqual([1, 2, 3]);
    bed.clock += 15 * MINUTE;
    await bed.settle();
    expect(reads(bed, "ben", ids)).toEqual([0, 1, 2, 3]);
  });

  it("places the other objects though one fails each time", async () => {
    const bed = setup("anna");
    bed.store.setObjects(["Account", OPP]);
    const account = bed.record("Account", { Name: "a" }, "anna");
    const [deal] = records(bed, 1, "anna");
    bed.before = (what, [, puts]) => {
      if (what !== "pear.putRecords") return;
      if ((puts as { rkey: string }[])[0]!.rkey === account) throw new PearError(400, "Invalid");
    };
    await begin(bed);
    await bed.steps();
    await bed.drain();
    expect([bed.reads("anna", account).length, bed.reads("anna", deal!).length]).toEqual([0, 1]);
    expect(bed.store.progress.round()!.finishedAt).toBeDefined();
    expect(bed.store.progress.placingErrors()).toEqual([{ object: "Account", error: "Invalid" }]);
    // Each later one goes on with it, and the next round comes all the same.
    bed.revive();
    await bed.settle();
    expect(bed.reads("anna", account)).toHaveLength(1);
    expect(bed.store.progress.placingErrors()).toEqual([]);
  });

  it("tries again when only the object records could not be placed", async () => {
    const bed = setup("anna");
    const [deal] = records(bed, 1, "anna");
    bed.before = (what, [, puts]) => {
      if (what !== "pear.putRecords") return;
      if ((puts as { rkey: string }[])[0]!.rkey === OPP) throw new PearError(400, "Invalid");
    };
    await begin(bed);
    await bed.steps();
    expect(bed.store.owedPlacings()).toEqual([]);
    expect(bed.store.progress.placingErrors()).toEqual([{ object: OPP, error: "Invalid" }]);
    bed.revive();
    expect(bed.store.progress.nextPlacing()).toBeUndefined();
    bed.clock += MINUTE;
    await bed.steps();
    await bed.drain();
    expect(bed.reads("anna", deal!)).toHaveLength(1);
    expect(bed.reads("anna", OPP)).toHaveLength(1);
    expect(bed.store.progress.placingErrors()).toEqual([]);
  });

  it("changes nothing when pear says NotAuthorized", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 3, "anna", "ben");
    await bed.round();
    bed.share(ids[0]!, "ben", false);
    await begin(bed);
    await step(bed);
    bed.refusal = new PearError(403, "NotAuthorized");
    bed.log.length = 0;
    await expect(step(bed)).rejects.toThrow("NotAuthorized");
    expect(pearLog(bed)).toEqual([]);
    expect(bed.store.progress.paused()).toEqual(["notAuthorized"]);
    await bed.drain();
    expect(reads(bed, "ben", ids)).toEqual([0, 1, 2]);
  });
});

describe("a connection", () => {
  it("that ended is described and listed again as soon as it works, without a round", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 3, "anna", "ben");
    await bed.round();
    await begin(bed);
    bed.signedOut.add("ben");
    await bed.settle();
    expect([reads(bed, "ben", ids), reads(bed, "anna", ids)]).toEqual([[], [0, 1, 2]]);
    expect(bed.store.connections()[1]!.error).toBe("not active");
    const { startedAt } = bed.store.progress.round()!;
    bed.signedOut.clear();
    bed.clock += HOUR;
    await bed.settle();
    expect(reads(bed, "ben", ids)).toEqual([0, 1, 2]);
    expect(bed.store.progress.round()!.startedAt).toBe(startedAt);
    expect(bed.store.connections()[1]!.error).toBeUndefined();
    expectSound(bed);
  });

  it("does not end at the first refused session, but at one in a later tick", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 3, "anna", "ben");
    await bed.round();
    const refuse = () => bed.sf.failNext(bed.user("ben"), "/composite", 401);
    await begin(bed);
    refuse();
    await step(bed);
    await bed.settle();
    expect(reads(bed, "ben", ids)).toEqual([0, 1, 2]);
    bed.clock += 5 * MINUTE;
    refuse();
    await step(bed);
    await bed.drain();
    expect(reads(bed, "ben", ids)).toEqual([]);
    expect(reads(bed, "anna", ids)).toEqual([0, 1, 2]);
  });

  it("keeps its view when a describe fails for another reason than no access", async () => {
    for (const [status, errorCode] of [
      [500, "UNKNOWN_EXCEPTION"],
      [503, "SERVER_UNAVAILABLE"],
      [400, "INVALID_FIELD"],
    ] as const) {
      const bed = setup("anna", "ben");
      bed.store.setObjects([OPP, "Account"]);
      const ids = records(bed, 3, "anna", "ben");
      await bed.round();
      const account = bed.record("Account", { Name: "new" }, "ben");
      bed.sf.failNext(bed.user("ben"), `${OPP}/describe`, status, [{ errorCode, message: "x" }]);
      await bed.round();
      expect(reads(bed, "ben", ids), errorCode).toEqual([0, 1, 2]);
      expect(bed.store.progress.listingErrors(), errorCode).toMatchObject([{ slot: 1, object: OPP }]);
      expect(bed.reads("ben", account), errorCode).toHaveLength(1);
    }
  });

  it("loses the object only when a describe confirms what a listing said", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 3, "anna", "ben");
    await bed.round();
    const code = [{ errorCode: "INVALID_TYPE", message: "x" }];
    bed.sf.failNext(bed.user("ben"), listing(), 400, code);
    await bed.round();
    expect(reads(bed, "ben", ids)).toEqual([0, 1, 2]);
    await begin(bed);
    await step(bed);
    // Hidden between the describe and the listing.
    bed.sf.hideObject(OPP, bed.user("ben"));
    await bed.settle();
    expect(reads(bed, "ben", ids)).toEqual([]);
  });

  it("lists again before it reads in a new view, so not what it lost since", async () => {
    const bed = setup("anna", "ben");
    bed.sf.hideField(OPP, "Amount", bed.user("ben"));
    const ids = records(bed, 5, "anna", "ben");
    await bed.round();
    bed.sf.hideField(OPP, "Amount", bed.user("ben"), false);
    bed.share(ids[4]!, "ben", false);
    let leaked = false;
    bed.crashAfter = () => {
      leaked ||= bed.reads("ben", ids[4]!).some((v) => "Amount" in v);
      return false;
    };
    await bed.round();
    expect(leaked).toBe(false);
    expect(reads(bed, "ben", ids)).toEqual([0, 1, 2, 3]);
    expect(bed.reads("ben", ids[0]!)).toMatchObject([{ Amount: "0" }]);
  });

  it("is described soon when a fetch says that a field is not there", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 3, "anna");
    for (const id of ids) bed.share(id, "ben");
    await begin(bed);
    // Hidden once all is listed, from the one through whom it is fetched.
    let done = 0;
    bed.crashAfter = (what) => {
      if (what === "store.finishObject" && done++ === 0) {
        bed.sf.hideField(OPP, "Amount", bed.user("anna"));
      }
      return false;
    };
    const { startedAt } = bed.store.progress.round()!;
    await bed.settle();
    expect(bed.store.progress.round()!.startedAt).toBe(startedAt);
    expect(bed.reads("anna", ids[1]!)).toMatchObject([{ Name: "deal 1" }]);
    expect(bed.reads("anna", ids[1]!)[0]).not.toHaveProperty("Amount");
    expect(bed.reads("ben", ids[1]!)).toMatchObject([{ Amount: "1" }]);
    expectSound(bed);
  });

  it("lists anew when Salesforce knows its place no more, and is not done before", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 5, "anna", "ben");
    await bed.round();
    bed.share(ids[4]!, "ben", false);
    const gone = [{ errorCode: "INVALID_QUERY_LOCATOR", message: "x" }];
    bed.sf.failNext(bed.user("ben"), listing(ids[1]), 400, gone);
    await begin(bed);
    await bed.settle();
    const first = (name: string) =>
      bed.sf.requests.filter((r) => r.user === bed.user(name) && r.soql[0]?.endsWith("LIMIT 2000"))
        .filter((r) => !r.soql[0]!.includes("Id >")).length;
    expect([first("anna"), first("ben")]).toEqual([1, 2]);
    expect(reads(bed, "ben", ids)).toEqual([0, 1, 2, 3]);
  });
});

describe("a view that changed", () => {
  it("is listed first also when its fields were gained, so nobody reads what they lost", async () => {
    for (const all of [false, true]) {
      const bed = setup("anna", "ben");
      const less = all ? ["anna", "ben"] : ["ben"];
      for (const name of less) bed.sf.hideField(OPP, "Amount", bed.user(name));
      const ids = records(bed, 6, "anna", "ben");
      await bed.round();
      for (const name of less) bed.sf.hideField(OPP, "Amount", bed.user(name), false);
      // Anna's loss is on the first page, ben's on the last.
      bed.share(ids[0]!, "anna", false);
      bed.share(ids[5]!, "ben", false);
      await begin(bed);
      const leaks: string[] = [];
      bed.crashAfter = (what) => {
        if (bed.reads("ben", ids[5]!).some((v) => "Amount" in v)) leaks.push(what);
        return false;
      };
      while (!(await step(bed, {}, 3))) await bed.drain();
      await bed.drain();
      expect(leaks, `${less} gained it`).toEqual([]);
      expect(reads(bed, "ben", ids)).toEqual([0, 1, 2, 3, 4]);
    }
  });

  it("lets others lose what they lost meanwhile, and nothing is written", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 6, "anna", "ben");
    await bed.round();
    bed.sf.hideField(OPP, "Amount", bed.user("ben"));
    bed.share(ids[0]!, "anna", false);
    bed.share(ids[5]!, "ben", false);
    await begin(bed);
    await step(bed);
    await bed.drain();
    // The first pages: anna's says what she lost, ben's is not the last.
    await step(bed);
    await bed.drain();
    expect(bed.store.progress.held()).toEqual([OPP]);
    expect(reads(bed, "anna", ids)).not.toContain(0);
    expect(pearLog(bed).filter((what) => what === "putRecords")).toHaveLength(1);
    expect(bed.reads("ben", ids[5]!)).toEqual([]);
    await bed.steps();
    await bed.settle();
    expect([reads(bed, "anna", ids), reads(bed, "ben", ids)]).toEqual([
      [1, 2, 3, 4, 5],
      [0, 1, 2, 3, 4],
    ]);
  });

  it("is not described for ever when that fails after others gained the same", async () => {
    const bed = setup("anna", "ben", "cat");
    const ids = records(bed, 2, "anna", "ben", "cat");
    for (const n of ["anna", "ben", "cat"]) bed.sf.hideField(OPP, "Amount", bed.user(n));
    await bed.round();
    for (const n of ["anna", "ben"]) bed.sf.hideField(OPP, "Amount", bed.user(n), false);
    await begin(bed);
    await step(bed);
    bed.shared("anna", "ben");
    await refreshConnections(bed.run(), bed.sources);
    bed.trouble.set("anna", { match: /composite/, status: 500, code: "UNKNOWN_EXCEPTION" });
    await bed.steps();
    await bed.settle();
    expect(bed.troubled.length).toBeLessThan(5);
    expect(bed.reads("ben", ids[0]!)).toMatchObject([{ Amount: "0" }]);
    expect(bed.reads("anna", ids[0]!)).toHaveLength(1);
  });
});

describe("the last known readers", () => {
  /** Ben's listings fail from now on; a round each hour. */
  async function failing(bed: Bed, hours: number) {
    for (let h = 0; h < hours; h++) {
      bed.clock += HOUR;
      for (const _ of [1, 2]) bed.sf.failNext(bed.user("ben"), listing(), 500);
      await refreshConnections(bed.run(), bed.sources);
      bed.store.progress.beginRound();
      await bed.steps();
      await bed.drain();
    }
  }

  it("keeps readers 24 hours after a connection's last complete listing, and no longer", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 3, "anna", "ben");
    await bed.round();
    await failing(bed, 23);
    expect(reads(bed, "ben", ids)).toEqual([0, 1, 2]);
    await failing(bed, 1);
    expect([reads(bed, "ben", ids), reads(bed, "anna", ids)]).toEqual([[], [0, 1, 2]]);
    await bed.round();
    expect(reads(bed, "ben", ids)).toEqual([0, 1, 2]);
    expectSound(bed);
  });

  it("does not count hours while pear says NotAuthorized, and changes nothing", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 3, "anna", "ben");
    await bed.round();
    await failing(bed, 10);
    bed.refusal = new PearError(403, "NotAuthorized");
    bed.log.length = 0;
    for (let h = 0; h < 100; h++) {
      await expect(refreshConnections(bed.run(), bed.sources)).rejects.toThrow("NotAuthorized");
      bed.clock += HOUR;
    }
    expect(bed.log.filter((w) => w.startsWith("pear."))).toEqual([]);
    bed.refusal = undefined;
    await failing(bed, 12);
    expect(reads(bed, "ben", ids)).toEqual([0, 1, 2]);
    await failing(bed, 3);
    expect(reads(bed, "ben", ids)).toEqual([]);
  });

  it("keeps readers while Salesforce's limit is reached", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 3, "anna", "ben");
    await bed.round();
    await begin(bed);
    for (let h = 0; h < 60; h++) {
      for (const name of ["anna", "ben"]) bed.sf.failNext(bed.user(name), "POST", 403, LIMIT);
      await expect(step(bed)).rejects.toMatchObject({ name: "RateLimited" });
      bed.sf["faults"].length = 0;
      bed.clock += HOUR;
    }
    expect(bed.store.progress.paused()).toEqual(["limit"]);
    await bed.drain();
    expect(reads(bed, "ben", ids)).toEqual([0, 1, 2]);
    // One answer is enough.
    await step(bed, {}, 1);
    expect(bed.store.progress.paused()).toEqual([]);
  });
});

describe("a tick", () => {
  it("begins a round, an hour from the last at least, and runs it", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 3, "anna", "ben");
    const tick = async () => {
      bed.h.enqueue("content", { t: "tick" });
      await bed.h.drain();
      return bed.store.progress.round()!.startedAt;
    };
    const first = await tick();
    expect(reads(bed, "ben", ids)).toEqual([0, 1, 2]);
    expect(bed.reads("ben", OPP)).toHaveLength(1);
    bed.share(ids[0]!, "ben", false);
    bed.clock += HOUR - 1;
    expect(await tick()).toBe(first);
    expect(reads(bed, "ben", ids)).toEqual([0, 1, 2]);
    bed.clock += 1;
    expect(await tick()).toBe(first + HOUR);
    expect(reads(bed, "ben", ids)).toEqual([1, 2]);
    expectSound(bed);
  });

  it("writes nothing for a member's new view until they listed the object in it", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 3, "anna", "ben");
    const tick = async () => {
      bed.h.enqueue("content", { t: "tick" });
      await bed.h.drain();
    };
    await tick();
    bed.sf.hideField(OPP, "Amount", bed.user("ben"));
    bed.share(ids[0]!, "ben", false);
    // Refused once: ben is described, and not asked for the listing in this tick.
    bed.sf.failNext(bed.user("ben"), listing(), 401, [
      { errorCode: "INVALID_SESSION_ID", message: "expired" },
    ]);
    bed.clock += HOUR;
    await tick();
    expect(bed.store.progress.held()).toEqual([OPP]);
    // But for the object record of that view, which has no values.
    expect(bed.copies().filter((c) => c.key !== "self" && c.rkey !== OPP)).toHaveLength(3);
    expect(reads(bed, "ben", ids)).toEqual([]);
    expect(reads(bed, "anna", ids)).toEqual([0, 1, 2]);
    bed.clock += 5 * MINUTE;
    await tick();
    expect(reads(bed, "ben", ids)).toEqual([1, 2]);
    expectSound(bed);
  });
});
