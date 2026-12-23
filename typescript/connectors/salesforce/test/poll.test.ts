// Edits between rounds. Salesforce has the connector's clock here, and stamps of whole seconds.

import { beforeEach, describe, expect, it, vi } from "vitest";

import { PearError } from "@habitat-network/connector-sdk";

import { bits } from "../src/bits.ts";
import { refreshConnections } from "../src/connections.ts";
import { checkStep, pollStep } from "../src/poll.ts";
import { roundStep } from "../src/rounds.ts";
import type { Run } from "../src/run.ts";
import { Bed, Crash } from "./bed.ts";

const OPP = "Opportunity";
const SECOND = 1000;
const MINUTE = 60 * SECOND;
const QUARTER = 15 * MINUTE;
const HOUR = 60 * MINUTE;
const LIMIT = { match: /composite/, status: 403, code: "REQUEST_LIMIT_EXCEEDED" };
const DOWN = { match: /composite/, status: 500, code: "UNKNOWN_EXCEPTION" };
const SIGNED_OUT = { match: /composite/, status: 401, code: "INVALID_SESSION_ID" };
const NO_API = { match: /composite/, status: 403, code: "API_DISABLED_FOR_ORG" };
const API_OFF = { ...NO_API, code: "API_CURRENTLY_DISABLED" };

beforeEach(() => void vi.spyOn(console, "warn").mockImplementation(() => {}));

const setup = (...names: string[]) => {
  const bed = new Bed({ inTime: true });
  bed.users(...names);
  bed.store.setObjects([OPP]);
  bed.shared(...names);
  return bed;
};
const deal = (bed: Bed, n: number, ...names: string[]) =>
  bed.record(OPP, { Name: `deal ${n}`, Amount: n }, ...names);
const deals = (bed: Bed, n: number, ...names: string[]) =>
  Array.from({ length: n }, (_, i) => deal(bed, i, ...names));

/** A round, of records that are not new; the next poll is due after it. */
async function listed(bed: Bed) {
  bed.clock += MINUTE;
  await bed.round();
  bed.clock += QUARTER;
  bed.sf.requests.length = bed.log.length = 0;
}

/** Steps until nothing is left that can be done now, and all messages after them. */
async function steps(bed: Bed, more: Partial<Run> = {}) {
  const run = bed.run(more);
  for (let n = 0; ; n++) {
    if (n > 500) throw new Error("never ends");
    const done = [await pollStep(run), await checkStep(run)];
    if (done.every(Boolean)) break;
  }
  await bed.drain();
}

/** A poll, some time after the last change, and all that comes of it. */
async function poll(bed: Bed, more: Partial<Run> = {}, later = MINUTE) {
  bed.clock += later;
  bed.store.edits.beginPoll();
  await steps(bed, more);
}

const amounts = (bed: Bed, name: string, id: string) =>
  bed.reads(name, id).map((v) => Number(v.Amount));
const soql = (bed: Bed, name?: string) =>
  bed.sf.requests
    .filter((r) => name === undefined || r.user === bed.user(name))
    .flatMap((r) => r.soql);
const isPoll = (q: string) => q.includes("ORDER BY SystemModstamp");
const isCheck = (q: string) => q.includes("Id IN");
const isPage = (q: string) => q.includes("ORDER BY Id");
const expectSound = (bed: Bed) => expect([bed.h.violations, bed.h.failures]).toEqual([[], []]);

/** Runs this after every call that changes something. */
const watch = (bed: Bed, look: () => void) => {
  bed.crashAfter = () => {
    look();
    return false;
  };
};

describe("a poll", () => {
  it("writes an edit without a round", async () => {
    const bed = setup("anna", "ben");
    const [one, two] = deals(bed, 2, "anna", "ben");
    await listed(bed);
    bed.sf.edit(one!, { Amount: 100 });
    await poll(bed);
    for (const name of ["anna", "ben"]) {
      expect([amounts(bed, name, one!), amounts(bed, name, two!)]).toEqual([[100], [1]]);
    }
    expect(soql(bed).filter(isPage)).toEqual([]);
    expectSound(bed);
  });

  it("asks every connection before writing a new record", async () => {
    const bed = setup("anna", "ben", "cat");
    deals(bed, 1, "anna", "ben", "cat");
    await listed(bed);
    const id = deal(bed, 7, "anna", "cat");
    let asked: string[] | undefined;
    watch(bed, () => {
      if (!bed.log.includes("pear.putRecords")) return;
      asked ??= ["anna", "ben", "cat"].filter((name) => soql(bed, name).some(isCheck));
    });
    await poll(bed);
    expect(asked).toEqual(["anna", "ben", "cat"]);
    expect(["anna", "ben", "cat"].map((n) => amounts(bed, n, id))).toEqual([[7], [], [7]]);
    expectSound(bed);
  });

  it("never gives new contents to someone who lost the record in the same edit", async () => {
    const bed = setup("anna", "ben");
    const ids = deals(bed, 3, "anna", "ben");
    await listed(bed);
    bed.sf.edit(ids[0]!, { Amount: 100 });
    bed.share(ids[0]!, "ben", false);
    const seen = new Set<number>();
    watch(bed, () => amounts(bed, "ben", ids[0]!).forEach((n) => seen.add(n)));
    await poll(bed);
    expect([...seen]).toEqual([0]);
    expect([amounts(bed, "anna", ids[0]!), amounts(bed, "ben", ids[0]!)]).toEqual([[100], []]);
    expect(amounts(bed, "ben", ids[1]!)).toEqual([1]);
    expectSound(bed);
  });

  it("asks nothing when nothing changed", async () => {
    const bed = setup("anna", "ben");
    deals(bed, 3, "anna", "ben");
    await listed(bed);
    await poll(bed);
    expect(bed.sf.requests).toHaveLength(1);
    expect(soql(bed).map(isPoll)).toEqual([true]);
    expect(bed.log.filter((what) => what.startsWith("pear."))).toEqual([]);
  });

  it("picks up edits made while the last poll ran", async () => {
    const bed = setup("anna", "ben");
    const ids = deals(bed, 2, "anna", "ben");
    await listed(bed);
    bed.sf.edit(ids[0]!, { Amount: 100 });
    const stamp = Date.parse(bed.sf.stampOf(ids[0]!).replace("+0000", "Z"));
    bed.sf.edit(ids[1]!, { Amount: 200 });
    // Its transaction is not over yet: nobody is shown it.
    const late = bed.sf.records.get(ids[1]!)!;
    bed.sf.records.delete(ids[1]!);
    await poll(bed);
    const from = bed.store.edits.polledTo(OPP)!.stamp;
    expect(Date.parse(from.replace("+0000", "Z"))).toBe(stamp - 5 * MINUTE);
    bed.sf.records.set(ids[1]!, late);
    await poll(bed, {}, QUARTER);
    expect([amounts(bed, "ben", ids[0]!), amounts(bed, "ben", ids[1]!)]).toEqual([[100], [200]]);
  });

  it("begins where the first round did", async () => {
    const bed = setup("anna");
    const id = deal(bed, 1, "anna");
    bed.clock += MINUTE;
    await refreshConnections(bed.run(), bed.sources);
    expect(bed.store.edits.polledTo(OPP)).toBeUndefined();
    bed.store.progress.beginRound();
    const from = Date.parse(bed.store.edits.polledTo(OPP)!.stamp.replace("+0000", "Z"));
    expect(from).toBe(bed.clock - 5 * MINUTE);
    await bed.settle();
    bed.clock += MINUTE;
    bed.sf.edit(id, { Amount: 5 });
    await poll(bed);
    expect(amounts(bed, "anna", id)).toEqual([5]);
  });

  it("moves past 5,000 records with one stamp, and does not read them for ever", async () => {
    const bed = setup("anna");
    await listed(bed);
    const all = Array.from({ length: 5000 }, (_, i) => ({ Name: `d${i}`, Amount: i }));
    const ids = bed.sf.addRecords(OPP, all);
    for (const id of ids) bed.share(id, "anna");
    bed.clock += SECOND;
    const last = deal(bed, 9999, "anna");
    await poll(bed);
    expect(amounts(bed, "anna", last)).toEqual([9999]);
    expect(bed.copies().filter((c) => c.rkey !== OPP && c.key !== "self")).toHaveLength(5001);
    expect(soql(bed).filter(isPoll)).toHaveLength(3);
    await poll(bed, {}, 2 * HOUR);
    bed.sf.requests.length = 0;
    await poll(bed, {}, QUARTER);
    expect(soql(bed).filter(isPoll)).toHaveLength(1);
    expect(soql(bed).filter(isCheck)).toEqual([]);
  });

  it("goes on where it was when the calls run out", async () => {
    const bed = setup("anna");
    bed.sf.pageSize = 2;
    await listed(bed);
    const ids = deals(bed, 6, "anna");
    bed.clock += MINUTE;
    bed.store.edits.beginPoll();
    let left = 2;
    await steps(bed, { more: () => left-- > 0 });
    const { id } = bed.store.edits.polledTo(OPP)!;
    expect(ids).toContain(id);
    bed.sf.requests.length = 0;
    await poll(bed);
    expect(soql(bed).find(isPoll)).toContain(id);
    expect(ids.map((x) => amounts(bed, "anna", x)[0])).toEqual([0, 1, 2, 3, 4, 5]);
  });

  it("takes the objects by turn, so that long backlogs hold up no other", async () => {
    const bed = setup("anna");
    const objects = Array.from({ length: 7 }, (_, i) => `Thing${i}__c`);
    for (const name of objects) {
      bed.sf.addObject({ name, fields: [{ name: "Name", type: "string" }] });
    }
    bed.store.setObjects(objects);
    await listed(bed);
    bed.sf.pageSize = 2;
    for (const o of objects) {
      const many = Array.from({ length: o < "Thing5" ? 9 : 1 }, () => ({ Name: "x" }));
      for (const id of bed.sf.addRecords(o, many)) bed.share(id, "anna");
    }
    bed.clock += MINUTE;
    bed.store.edits.beginPoll();
    const asked = async () => {
      const from = bed.sf.requests.length;
      await pollStep(bed.run());
      const all = bed.sf.requests.slice(from).flatMap((r) => r.soql.filter(isPoll));
      return objects.filter((o) => all.some((q) => q.includes(`FROM ${o} `)));
    };
    expect(await asked()).toEqual(objects.slice(0, 5));
    expect(await asked()).toEqual([...objects.slice(0, 3), ...objects.slice(5)]);
    expect(await asked()).toEqual(objects.slice(0, 5));
  });

  it("goes through the connection that listed the most", async () => {
    const bed = setup("anna", "ben", "cat");
    deals(bed, 2, "anna");
    deals(bed, 5, "ben");
    deals(bed, 3, "cat");
    await listed(bed);
    expect(bed.store.edits.bestSlot(OPP)).toBe(bed.slotOf("ben"));
    await poll(bed);
    expect(soql(bed, "ben").filter(isPoll)).toHaveLength(1);
    // What only others read waits for a round.
    const hers = deal(bed, 50, "anna");
    await poll(bed);
    expect(amounts(bed, "anna", hers)).toEqual([]);
    await bed.round();
    await steps(bed);
    expect(amounts(bed, "anna", hers)).toEqual([50]);
  });

  it("goes on through the next best connection, from the same place", async () => {
    for (const how of ["limit", "down", "ended"]) {
      const bed = setup("anna", "ben", "cat");
      const id = deal(bed, 1, "anna", "ben", "cat");
      deals(bed, 5, "ben");
      deals(bed, 3, "cat");
      await listed(bed);
      const from = bed.store.edits.polledTo(OPP);
      bed.sf.edit(id, { Amount: 100 });
      if (how === "limit") bed.trouble.set("ben", LIMIT);
      if (how === "down") bed.trouble.set("ben", DOWN);
      if (how === "ended") bed.signedOut.add("ben");
      bed.clock += MINUTE;
      bed.store.edits.beginPoll();
      await pollStep(bed.run());
      expect(bed.store.edits.polledTo(OPP), how).toEqual(from);
      bed.sf.requests.length = 0;
      await steps(bed);
      expect(soql(bed, "cat").filter(isPoll), how).toHaveLength(1);
      // The space is written to only once ben is out of it.
      bed.clock += MINUTE;
      await steps(bed);
      expect([amounts(bed, "anna", id), amounts(bed, "cat", id)], how).toEqual([[100], [100]]);
    }
  });

  it("stops no other object when one always fails, nor asks for it on and on", async () => {
    const names = ["anna", "ben", "cat", "dan", "eve"];
    const bed = setup(...names);
    bed.store.setObjects(["Account", OPP]);
    const account = bed.record("Account", { Name: "a" }, ...names);
    const id = deal(bed, 1, ...names);
    await listed(bed);
    bed.sf.edit(id, { Amount: 100 });
    bed.sf.edit(account, { Name: "b" });
    const fail = (match: RegExp) => {
      for (const n of names) for (let i = 0; i < 9; i++) bed.sf.failNext(bed.user(n), match, 500);
    };
    fail(/FROM Account.*ORDER BY/);
    await poll(bed);
    expect(amounts(bed, "ben", id)).toEqual([100]);
    expect(soql(bed).filter(isPoll)).toHaveLength(1);
    expect(bed.store.edits.pollErrors()).toMatchObject([{ object: "Account" }]);
    // The next one begins with those that were not tried.
    const failed = () => 45 - bed.sf["faults"].length;
    expect(failed()).toBe(3);
    await poll(bed);
    expect(failed()).toBe(5);
    bed.sf["faults"].length = 0;
    // Its checks fail for everyone.
    fail(/Account\/describe/);
    bed.sf.edit(id, { Amount: 200 });
    await poll(bed);
    expect(amounts(bed, "ben", id)).toEqual([200]);
    expect(bed.reads("ben", account)).toMatchObject([{ Name: "a" }]);
    expect(failed()).toBe(5);
    bed.sf["faults"].length = 0;
    await poll(bed, {}, QUARTER);
    expect(bed.reads("ben", account)).toMatchObject([{ Name: "b" }]);
    expect(bed.store.edits.pollErrors()).toEqual([]);
  });
});

describe("a check", () => {
  it("asks again when the record changed once more before it was fetched", async () => {
    const bed = setup("anna", "ben");
    const [id] = deals(bed, 2, "anna", "ben");
    await listed(bed);
    bed.sf.edit(id!, { Amount: 100 });
    // Once both have answered, ben loses it with another edit.
    let done = false;
    bed.before = (what) => {
      if (what !== "store.trying" || done) return;
      done = true;
      bed.clock += MINUTE;
      bed.sf.edit(id!, { Amount: 200 });
      bed.share(id!, "ben", false);
    };
    const seen = new Set<number>();
    watch(bed, () => amounts(bed, "ben", id!).forEach((n) => seen.add(n)));
    await poll(bed);
    expect(done).toBe(true);
    expect(seen).not.toContain(200);
    // It is asked about once its second is over.
    bed.clock += MINUTE;
    await steps(bed);
    expect([amounts(bed, "anna", id!), amounts(bed, "ben", id!)]).toEqual([[200], []]);
    expect(seen).not.toContain(200);
    expectSound(bed);
  });

  it("counts for nothing while the second of the edit may go on", async () => {
    const bed = setup("anna", "ben");
    const [id] = deals(bed, 2, "anna", "ben");
    await listed(bed);
    bed.sf.edit(id!, { Amount: 100 });
    const stamp = bed.sf.stampOf(id!);
    const seen = new Set<number>();
    watch(bed, () => amounts(bed, "ben", id!).forEach((n) => seen.add(n)));
    await poll(bed, {}, 0);
    bed.sf.edit(id!, { Amount: 200 });
    bed.share(id!, "ben", false);
    expect(bed.sf.stampOf(id!)).toBe(stamp);
    await steps(bed);
    expect(bed.copies().map((c) => Number(c.value.Amount))).not.toContain(100);
    bed.clock += 10 * SECOND;
    await steps(bed);
    expect([amounts(bed, "anna", id!), amounts(bed, "ben", id!)]).toEqual([[200], []]);
    expect([...seen]).toEqual([0]);
  });

  it("is needed also for what a listing shows right after it was made", async () => {
    const bed = setup("anna", "ben");
    const id = deal(bed, 1, "anna", "ben");
    const stamp = bed.sf.stampOf(id);
    let done = false;
    // All have listed it. In the same second ben loses it.
    bed.before = (what) => {
      if (what !== "store.finishObject" || done) return;
      done = true;
      bed.sf.edit(id, { Amount: 2 });
      bed.share(id, "ben", false);
    };
    await bed.round();
    expect([done, bed.sf.stampOf(id)]).toEqual([true, stamp]);
    expect(bed.reads("ben", id)).toEqual([]);
    bed.clock += MINUTE;
    await steps(bed);
    expect([amounts(bed, "anna", id), amounts(bed, "ben", id)]).toEqual([[2], []]);
  });

  for (const [how, trouble] of [
    ["is told to wait", LIMIT],
    ["fails", DOWN],
    ["has its session refused", SIGNED_OUT],
  ] as const) {
    it(`takes the record from a connection that ${how}, until the next round`, async () => {
      const bed = setup("anna", "ben", "cat");
      const ids = deals(bed, 3, "anna", "ben", "cat");
      await listed(bed);
      bed.sf.edit(ids[0]!, { Amount: 100 });
      bed.trouble.set("ben", trouble);
      const seen = new Set<number>();
      watch(bed, () => amounts(bed, "ben", ids[0]!).forEach((n) => seen.add(n)));
      await poll(bed);
      const now = () => ["anna", "ben", "cat"].map((n) => amounts(bed, n, ids[0]!));
      expect(now()).toEqual([[100], [], [100]]);
      expect([...seen]).toEqual([0]);
      expect(amounts(bed, "ben", ids[1]!)).toEqual([1]);
      bed.trouble.clear();
      await poll(bed, {}, HOUR);
      expect(now()).toEqual([[100], [], [100]]);
      await bed.round();
      expect(now()).toEqual([[100], [100], [100]]);
      expectSound(bed);
    });
  }

  for (const [how, trouble] of [
    ["says that the limit is reached", LIMIT],
    ["fails", DOWN],
    ["refuses the session", SIGNED_OUT],
    ["says that the API is not for the org", NO_API],
    ["says that the API is off now", API_OFF],
  ] as const) {
    it(`takes the record from nobody when Salesforce ${how} for all after some`, async () => {
      const names = ["anna", "ben", "cat", "dan", "eve", "fay"];
      const bed = setup(...names);
      const id = deal(bed, 1, ...names);
      await listed(bed);
      bed.sf.edit(id, { Amount: 100 });
      bed.clock += MINUTE;
      bed.store.edits.beginPoll();
      await pollStep(bed.run());
      // The first four answer.
      await checkStep(bed.run());
      for (const name of names) bed.trouble.set(name, trouble);
      await steps(bed).catch((err: Error) => expect(err.name).toBe("RateLimited"));
      await bed.drain();
      const now = () => names.map((name) => amounts(bed, name, id)[0]);
      expect(now()).toEqual(names.map(() => 1));
      bed.trouble.clear();
      bed.clock += QUARTER;
      await steps(bed);
      expect(now()).toEqual(names.map(() => 100));
    });
  }

  it("takes a record at once from those who say that they lost it, before all have answered", async () => {
    const names = ["anna", "ben", "cat", "dan", "eve", "fay"];
    const bed = setup(...names);
    const [id, other] = deals(bed, 2, ...names);
    await listed(bed);
    bed.sf.edit(id!, { Amount: 100 });
    bed.share(id!, "ben", false);
    bed.clock += MINUTE;
    bed.store.edits.beginPoll();
    await pollStep(bed.run());
    // Four of the six.
    await checkStep(bed.run());
    await bed.drain();
    expect(soql(bed, "ben").filter(isCheck)).toHaveLength(1);
    expect([amounts(bed, "ben", id!), amounts(bed, "ben", other!)]).toEqual([[], [1]]);
    // The copy that they shared is gone. The others have the new one once all have answered.
    await steps(bed);
    expect(amounts(bed, "anna", id!)).toEqual([100]);
  });

  it("asks nothing while the whole org waits, but takes away what was lost", async () => {
    const bed = setup("anna", "ben");
    const [id, other] = deals(bed, 2, "anna", "ben");
    await listed(bed);
    bed.sf.edit(id!, { Amount: 100 });
    bed.share(id!, "ben", false);
    bed.clock += MINUTE;
    const { edits, progress } = bed.store;
    edits.beginPoll();
    await pollStep(bed.run());
    const [view] = bed.store.views(OPP);
    const rows = [{ id: id!, stamp: bed.sf.stampOf(id!) }];
    edits.checked(bed.slotOf("ben"), OPP, edits.question(), [id!], [], view!);
    // Anna is told to wait as she is asked.
    for (const name of ["anna", "ben"]) bed.trouble.set(name, LIMIT);
    progress.limited(bed.slotOf("ben"), 60);
    await expect(checkStep(bed.run())).rejects.toThrow();
    await bed.drain();
    expect([amounts(bed, "ben", id!), amounts(bed, "ben", other!)]).toEqual([[], [1]]);
    expect(progress.resting()).toBe(true);
    // All have answered, so there is something to fetch.
    edits.checked(bed.slotOf("anna"), OPP, edits.question(), [id!], rows, view!);
    for (const name of ["anna", "ben"]) progress.limited(bed.slotOf(name), 60);
    expect([progress.nextEdited(), progress.resting()]).toEqual([OPP, true]);
    bed.sf.requests.length = bed.log.length = 0;
    expect([await checkStep(bed.run()), await pollStep(bed.run())]).toEqual([true, true]);
    expect(bed.sf.requests).toEqual([]);
    expect(progress.nextEdited()).toBe(OPP);
  });

  it("takes it from one that fails also while nothing of the object may be written", async () => {
    const bed = setup("anna", "ben", "cat");
    const id = deal(bed, 1, "anna", "ben", "cat");
    await listed(bed);
    // Until cat has listed the object in the new view, it is held.
    bed.sf.hideField(OPP, "Amount", bed.user("cat"));
    bed.trouble.set("ben", DOWN);
    bed.sf.edit(id, { Amount: 100 });
    await poll(bed);
    expect(bed.store.progress.held()).toEqual([OPP]);
    expect([amounts(bed, "anna", id), amounts(bed, "ben", id)]).toEqual([[1], []]);
  });

  it("leaves a record with its only reader while that one cannot be asked", async () => {
    const bed = setup("anna", "ben");
    bed.sf.hideObject(OPP, bed.user("anna"));
    const id = deal(bed, 1, "ben");
    await listed(bed);
    bed.sf.edit(id, { Amount: 100 });
    bed.clock += MINUTE;
    bed.store.edits.beginPoll();
    await pollStep(bed.run());
    bed.trouble.set("ben", DOWN);
    await steps(bed);
    expect(amounts(bed, "ben", id)).toEqual([1]);
    bed.trouble.clear();
    await poll(bed, {}, QUARTER);
    expect(amounts(bed, "ben", id)).toEqual([100]);
  });

  it("does not wait for a connection that ended", async () => {
    const bed = setup("anna", "ben");
    const id = deal(bed, 1, "anna", "ben");
    await listed(bed);
    bed.sf.edit(id, { Amount: 100 });
    bed.clock += MINUTE;
    bed.store.edits.beginPoll();
    await pollStep(bed.run());
    // Anna has answered when ben goes.
    const [first] = bed.store.edits.nextChecks(1);
    const rows = [{ id, stamp: bed.sf.stampOf(id) }];
    const [view] = bed.store.views(OPP);
    bed.store.edits.checked(first!.slot, OPP, first!, [id], rows, view!);
    bed.shared("anna");
    await refreshConnections(bed.run(), bed.sources);
    await steps(bed);
    // The space is written to only once ben is out of it.
    bed.clock += MINUTE;
    await steps(bed);
    expect(amounts(bed, "anna", id)).toEqual([100]);
  });

  it("knows of a field hidden since, and of an object, in the same call", async () => {
    const bed = setup("anna", "ben", "cat");
    const [id] = deals(bed, 2, "anna", "ben", "cat");
    await listed(bed);
    bed.sf.hideField(OPP, "Amount", bed.user("ben"));
    bed.sf.hideObject(OPP, bed.user("cat"));
    bed.sf.edit(id!, { Name: "new", Amount: 100 });
    const seen = new Set<unknown>();
    watch(bed, () => {
      for (const n of ["ben", "cat"]) bed.reads(n, id!).forEach((v) => seen.add(v.Amount));
    });
    await poll(bed);
    expect(seen).not.toContain("100");
    expect(amounts(bed, "anna", id!)).toEqual([0]); // Held, until ben has listed in his view.
    // One call for each.
    const checks = bed.sf.requests.filter((r) => r.soql.some(isCheck));
    expect(checks).toHaveLength(3);
    await bed.settle();
    expect(bed.reads("ben", id!)).toMatchObject([{ Name: "new" }]);
    expect(bed.reads("ben", id!)[0]).not.toHaveProperty("Amount");
    expect([amounts(bed, "anna", id!), bed.reads("cat", id!)]).toEqual([[100], []]);
    expect(seen).not.toContain("100");
    expectSound(bed);
  });

  it("leaves a field that was gained to the next round, and moves nobody for it", async () => {
    const bed = setup("anna", "ben");
    for (const n of ["anna", "ben"]) bed.sf.hideField(OPP, "Amount", bed.user(n));
    const [id, other] = deals(bed, 2, "anna", "ben");
    await listed(bed);
    for (const n of ["anna", "ben"]) bed.sf.hideField(OPP, "Amount", bed.user(n), false);
    bed.sf.edit(id!, { Name: "new" });
    await poll(bed);
    expect(bed.reads("ben", id!)).toMatchObject([{ Name: "new" }]);
    expect(bed.reads("ben", other!)).toHaveLength(1);
    expect(bed.store.spaces()).toHaveLength(1);
    await bed.round();
    expect(amounts(bed, "ben", id!)).toEqual([0]);
  });

  /**
   * All gain Amount and Description. In a round anna and ben are described, and wait for cat. Then
   * fields are hidden from ben again, a record is edited, and a check asks them all.
   */
  async function gainedAndHidden(...hidden: string[]) {
    const all = ["anna", "ben", "cat"];
    const bed = setup(...all);
    const both = ["Amount", "Description"];
    const hide = (n: string, fields: string[], on: boolean) =>
      fields.forEach((f) => bed.sf.hideField(OPP, f, bed.user(n), on));
    for (const n of all) hide(n, both, true);
    const [id] = [0, 1].map((n) =>
      bed.record(OPP, { Name: `${n}`, Amount: n, Description: `${n}` }, ...all),
    ) as [string, string];
    await listed(bed);
    for (const n of all) hide(n, both, false);
    await refreshConnections(bed.run(), bed.sources);
    bed.store.progress.beginRound();
    for (let i = 0; i < 2; i++) await roundStep(bed.run(), 1);
    const waiting = bed.sql.exec("SELECT slot FROM sf_listings WHERE gained IS NOT NULL");
    expect(waiting).toHaveLength(2);
    hide("ben", hidden, true);
    bed.clock += MINUTE;
    bed.sf.edit(id, { Amount: 777, Description: "777" });
    const seen = new Set<unknown>();
    watch(bed, () => {
      for (const v of bed.reads("ben", id)) for (const f of hidden) seen.add(v[f]);
    });
    await poll(bed);
    for (let i = 0; i < 2; i++) {
      await bed.settle();
      await steps(bed);
    }
    expect(bed.reads("anna", id)).toMatchObject([{ Amount: "777", Description: "777" }]);
    expectSound(bed);
    return { seen: [...seen], reads: bed.reads("ben", id) };
  }

  it("overrules an older describe that a gained field waits with", async () => {
    const { seen, reads } = await gainedAndHidden("Amount", "Description");
    expect(seen).toEqual([undefined]);
    expect(reads).toHaveLength(1);
  });

  it("overrules it also when some of what was gained is still there", async () => {
    const { seen, reads } = await gainedAndHidden("Amount");
    expect(seen).toEqual([undefined]);
    expect(reads).toMatchObject([{ Description: "777" }]);
  });

  it("takes the name of a hidden field that is not mirrored out of the object record", async () => {
    const bed = setup("anna", "ben");
    const THING = "Thing__c";
    bed.sf.addObject({
      name: THING,
      fields: [
        { name: "Name", type: "string" },
        { name: "Tax__c", type: "currency", calculated: true },
      ],
    });
    bed.store.setObjects([THING]);
    const id = bed.record(THING, { Name: "a" }, "anna", "ben");
    await listed(bed);
    const names = () =>
      bed.reads("ben", THING).flatMap((v) => (v.fields as { name: string }[]).map((f) => f.name));
    expect(names()).toContain("Tax__c");
    bed.sf.hideField(THING, "Tax__c", bed.user("ben"));
    bed.sf.edit(id, { Name: "b" });
    await poll(bed);
    expect(bed.reads("ben", id)).toMatchObject([{ Name: "b" }]);
    expect(names()).toContain("Name");
    expect(names()).not.toContain("Tax__c");
  });

  it("does so also while the member waits with a gained field", async () => {
    const bed = setup("anna", "ben");
    await listed(bed);
    const { edits, progress } = bed.store;
    const [had] = bed.store.views(OPP);
    const [anna, ben] = [bed.slotOf("anna"), bed.slotOf("ben")];
    const more = { hash: "more", fields: [...had!.fields, "Z"], dropped: ["Body", "Tax"] };
    const d = { name: OPP, fields: more.fields.map((name) => ({ name, type: "string" })) } as never;
    progress.beginRound();
    progress.described(anna, OPP, more, d);
    edits.checked(anna, OPP, edits.question(), [], [], { ...more, dropped: ["Body"] }, d);
    progress.described(ben, OPP, more, d);
    expect(bed.store.views(OPP)).toMatchObject([{ hash: "more", dropped: ["Body"] }]);
  });

  it("takes the objects in turns", async () => {
    const bed = setup("anna");
    const objects = Array.from({ length: 7 }, (_, i) => `Thing${i}__c`);
    for (const name of objects) {
      bed.sf.addObject({ name, fields: [{ name: "Name", type: "string" }] });
    }
    bed.store.setObjects(objects);
    await listed(bed);
    for (const o of objects.slice(0, 5)) {
      const many = Array.from({ length: 1000 }, () => ({ Name: "x" }));
      for (const id of bed.sf.addRecords(o, many)) bed.share(id, "anna");
    }
    for (const o of objects.slice(5)) bed.record(o, { Name: "a" }, "anna");
    bed.clock += MINUTE;
    bed.store.edits.beginPoll();
    while (!(await pollStep(bed.run())));
    bed.sf.requests.length = 0;
    const asked = async () => {
      const from = bed.sf.requests.length;
      await checkStep(bed.run());
      const all = bed.sf.requests.slice(from).flatMap((r) => r.soql.filter(isCheck));
      return objects.filter((o) => all.some((q) => q.includes(`FROM ${o} `)));
    };
    expect(await asked()).toEqual(objects.slice(0, 5));
    expect(await asked()).toEqual([...objects.slice(0, 3), ...objects.slice(5)]);
    expect(await asked()).toEqual(objects.slice(0, 5));
  });

  it("shows other objects' edits though one has thousands", async () => {
    const bed = setup("anna");
    bed.store.setObjects([OPP, "Account"]);
    await listed(bed);
    for (const id of bed.sf.addRecords(OPP, Array.from({ length: 4500 }, () => ({ Name: "x" })))) {
      bed.share(id, "anna");
    }
    const account = bed.record("Account", { Name: "a" }, "anna");
    bed.clock += MINUTE;
    bed.store.edits.beginPoll();
    while (!(await pollStep(bed.run())));
    const [check] = bed.store.edits.nextChecks(1);
    expect(check!.about.map((a) => [a.object, a.ids.length])).toEqual([
      [OPP, 1600],
      ["Account", 1],
    ]);
    await steps(bed);
    expect(bed.reads("anna", account)).toHaveLength(1);
    expect(bed.copies().filter((c) => c.rkey.startsWith("006"))).toHaveLength(4500);
  });

  it("changes nothing when pear says NotAuthorized, and stops the clock", async () => {
    const bed = setup("anna", "ben");
    const id = deal(bed, 1, "anna", "ben");
    await listed(bed);
    bed.sf.edit(id, { Amount: 2 });
    bed.clock += MINUTE;
    bed.store.edits.beginPoll();
    await pollStep(bed.run());
    bed.refusal = new PearError(403, "NotAuthorized");
    for (const step of [checkStep, pollStep]) {
      bed.store.edits.beginPoll();
      await expect(step(bed.run())).rejects.toThrow("NotAuthorized");
    }
    expect(bed.store.progress.paused()).toEqual(["notAuthorized"]);
    expect([amounts(bed, "anna", id), amounts(bed, "ben", id)]).toEqual([[1], [1]]);
  });

  it("is needed for a new record that a listing finds before a poll does", async () => {
    const bed = setup("anna", "ben");
    deals(bed, 1, "anna", "ben");
    await listed(bed);
    const id = deal(bed, 7, "anna", "ben");
    bed.clock += MINUTE;
    // Anna alone lists again, as after a change of her view.
    const slot = bed.slotOf("anna");
    const rows = [...bed.sf.records.values()].map((x) => ({ id: x.id, stamp: bed.sf.stampOf(x.id) }));
    bed.store.page(slot, OPP, {}, rows, bed.clock);
    expect(bed.store.toCheck(OPP, 9).map((x) => x.id)).toEqual([id]);
    await poll(bed);
    expect([amounts(bed, "anna", id), amounts(bed, "ben", id)]).toEqual([[7], [7]]);
  });

  it("ends well after a crash at any call", async () => {
    let crashes = 0;
    for (let n = 1; ; n++) {
      const bed = setup("anna", "ben");
      const [id, other] = deals(bed, 2, "anna", "ben");
      await listed(bed);
      bed.sf.edit(id!, { Amount: 100 });
      bed.share(id!, "ben", false);
      const fresh = deal(bed, 7, "anna");
      let left = n;
      bed.crashAfter = () => --left === 0;
      const err = await poll(bed).then(
        () => undefined,
        (e: unknown) => e,
      );
      if (err === undefined) break;
      expect(err).toBeInstanceOf(Crash);
      crashes++;
      bed.revive();
      watch(bed, () => expect(amounts(bed, "ben", id!), `call ${n}`).not.toContain(100));
      for (let i = 0; i < 3; i++) await poll(bed, {}, 2 * MINUTE);
      const reads = ["anna", "ben"].map((m) => [id!, other!, fresh].map((x) => amounts(bed, m, x)));
      expect(reads, `call ${n}`).toEqual([
        [[100], [1], [7]],
        [[], [1], []],
      ]);
      expectSound(bed);
    }
    expect(crashes).toBeGreaterThan(20);
  });
});

describe("answers that come late", () => {
  /** Ben is taken from the record, or given it, by one kind of answer while the other is on its way. */
  async function crossing(first: "page" | "check") {
    const bed = setup("anna", "ben");
    const id = deal(bed, 1, "anna", "ben");
    await listed(bed);
    const { edits, progress } = bed.store;
    const slot = bed.slotOf("ben");
    const [view] = bed.store.views(OPP);
    progress.beginRound();
    progress.described(slot, OPP, view!);
    const rows = [{ id, stamp: bed.sf.stampOf(id) }];
    const before = edits.question();
    const after = edits.question();
    if (first === "page") {
      // The page was fetched before ben lost the record.
      edits.checked(slot, OPP, after, [id], [], view!);
      expect(progress.savePage(slot, OPP, undefined, rows, true, before)).toBe(0);
      // It is asked for again.
      expect(progress.nextTurns(4)).toContainEqual({ slot, list: [{ object: OPP }] });
    } else {
      progress.savePage(slot, OPP, undefined, [], true, after);
      edits.checked(slot, OPP, before, [id], rows, view!);
    }
    bed.store.gains(OPP);
    return bits.has(bed.store.lots(OPP)[0]!.readers, slot);
  }

  it("give nobody back what a later answer took: a page after a check", async () => {
    expect(await crossing("page")).toBe(false);
  });

  it("give nobody back what a later answer took: a check after a page", async () => {
    expect(await crossing("check")).toBe(false);
  });

  it("give nobody a new record that a later check did not: a page after it", async () => {
    const bed = setup("anna", "ben");
    deals(bed, 1, "anna", "ben");
    await listed(bed);
    const { edits, progress } = bed.store;
    const [anna, ben] = [bed.slotOf("anna"), bed.slotOf("ben")];
    const [view] = bed.store.views(OPP);
    const id = deal(bed, 2, "anna");
    const rows = [{ id, stamp: bed.sf.stampOf(id) }];
    bed.clock += MINUTE;
    progress.beginRound();
    progress.described(ben, OPP, view!);
    edits.beginPoll();
    await pollStep(bed.run());
    // Fetched while ben could read it still.
    const before = edits.question();
    edits.checked(ben, OPP, edits.question(), [id], [], view!);
    progress.savePage(ben, OPP, undefined, rows, true, before);
    edits.checked(anna, OPP, edits.question(), [id], rows, view!);
    expect(bed.store.toCheck(OPP, 9)).toEqual([]);
    const lot = bed.store.lots(OPP).find((l) => l.spaces.length === 0);
    expect(bits.slots(lot!.readers)).toEqual([anna]);
  });

  it("do not count when the view changed since they were asked for", async () => {
    const bed = setup("anna", "ben");
    const id = deal(bed, 1, "anna", "ben");
    await listed(bed);
    bed.sf.edit(id, { Amount: 100 });
    bed.clock += MINUTE;
    const { edits, progress } = bed.store;
    edits.beginPoll();
    await pollStep(bed.run());
    const [one, two] = edits.nextChecks(2);
    const [view] = bed.store.views(OPP);
    const less = { ...view!, hash: "less", fields: view!.fields.filter((f) => f !== "Amount") };
    const rows = [{ id, stamp: bed.sf.stampOf(id) }];
    // One has answered, and one is about to, when they turn out to see less.
    edits.checked(one!.slot, OPP, one!, [id], rows, view!);
    for (const { slot } of [one!, two!]) progress.described(slot, OPP, less);
    edits.checked(two!.slot, OPP, two!, [id], rows, view!);
    expect(bed.store.toCheck(OPP, 9)).toHaveLength(1);
    expect(edits.nextChecks(4).map((c) => c.slot).sort()).toEqual([one!.slot, two!.slot].sort());
  });
});

describe("the ticks", () => {
  it("poll every quarter of an hour, while a round goes on or not", async () => {
    const bed = setup("anna", "ben");
    const [id] = deals(bed, 2, "anna", "ben");
    bed.clock += MINUTE;
    expect(await bed.tick()).toBeUndefined();
    const began = bed.store.progress.round()!.startedAt;
    bed.sf.edit(id!, { Amount: 100 });
    bed.sf.requests.length = 0;
    await bed.tick(5 * MINUTE);
    expect(soql(bed).filter(isPoll)).toEqual([]);
    await bed.tick(10 * MINUTE);
    expect([amounts(bed, "anna", id!), amounts(bed, "ben", id!)]).toEqual([[100], [100]]);
    expect(soql(bed).filter(isPoll)).toHaveLength(1);
    expect(bed.store.progress.round()!.startedAt).toBe(began);
    // One whose listing does not end.
    bed.sf.edit(id!, { Amount: 200 });
    bed.clock += 50 * MINUTE;
    for (let i = 0; i < 50; i++) bed.sf.failNext(bed.user("ben"), /ORDER BY Id/, 500);
    await bed.tick();
    expect(amounts(bed, "anna", id!)).toEqual([200]);
    expectSound(bed);
  });
});

describe("what a poll costs", () => {
  it("is 6 calls when nothing changed, and 6 a connection when all of 30 objects did", async () => {
    const names = Array.from({ length: 50 }, (_, i) => `m${i}`);
    const bed = setup(...names);
    const objects = Array.from({ length: 30 }, (_, i) => `Thing${i}__c`);
    for (const name of objects) {
      bed.sf.addObject({ name, fields: [{ name: "Name", type: "string" }] });
    }
    bed.store.setObjects(objects);
    const ids = objects.flatMap((o) =>
      Array.from({ length: 10 }, (_, i) => bed.record(o, { Name: `${i}` }, ...names)),
    );
    await listed(bed);
    await poll(bed);
    expect(bed.sf.requests).toHaveLength(6);
    const cost = async (edited: string[]) => {
      for (const id of edited) bed.sf.edit(id, { Name: "new" });
      bed.sf.requests.length = 0;
      await poll(bed, {}, QUARTER);
      const count = (has: (r: (typeof bed.sf.requests)[number]) => boolean) =>
        bed.sf.requests.filter(has).length;
      const polls = count((r) => r.soql.some(isPoll));
      const checks = count((r) => r.soql.some(isCheck));
      for (const id of edited) expect(bed.reads("m49", id)).toMatchObject([{ Name: "new" }]);
      return { polls, checks, fetches: bed.sf.requests.length - polls - checks };
    };
    // 200 edits: in all of the objects, and in five.
    expect(await cost(ids.filter((_, i) => i % 3 !== 2))).toEqual({
      polls: 6,
      checks: 300,
      fetches: 30,
    });
    const five = objects.slice(0, 5).flatMap((o) =>
      Array.from({ length: 40 }, (_, i) => bed.record(o, { Name: `${i}` }, ...names)),
    );
    expect(await cost(five)).toEqual({ polls: 6, checks: 50, fetches: 5 });
  }, 60_000);
});
