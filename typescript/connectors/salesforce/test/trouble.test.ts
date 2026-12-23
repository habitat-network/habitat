// What one member's connection answers for days must cost only that member; what Salesforce answers
// to all of them, or pear to nobody, must cost nobody anything. With the connector's own ticks.

import { beforeEach, describe, expect, it, vi } from "vitest";

import { PearError } from "@habitat-network/connector-sdk";

import { FakeSalesforce } from "../src/testing/fake-salesforce.ts";
import { Bed, did, type Trouble } from "./bed.ts";

const OPP = "Opportunity";
const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const QUARTER = 15 * MINUTE;
const LIMIT = { status: 403, code: "REQUEST_LIMIT_EXCEEDED" };
const MANY = { status: 429, code: "TOO_MANY" };
const BUSY = { status: 503, code: "SERVER_UNAVAILABLE" };

beforeEach(() => void vi.spyOn(console, "warn").mockImplementation(() => {}));

function setup(...names: string[]) {
  const bed = new Bed();
  bed.sf.pageSize = 2;
  bed.users("anna", "ben", "cat");
  bed.store.setObjects([OPP]);
  bed.shared(...names);
  return bed;
}
const records = (bed: Bed, n: number, ...names: string[]) =>
  Array.from({ length: n }, (_, i) => bed.record(OPP, { Name: `deal ${i}`, Amount: i }, ...names));
const reads = (bed: Bed, name: string, ids: string[]) =>
  ids.flatMap((id, i) => (bed.reads(name, id).length > 0 ? [i] : []));
const expectSound = (bed: Bed) => expect([bed.h.violations, bed.h.failures]).toEqual([[], []]);

/** Ticks every quarter of an hour, for so long; the ticks that threw. */
async function days(bed: Bed, ms: number, each: (at: number) => void = () => {}) {
  let failed = 0;
  for (let at = QUARTER; at <= ms; at += QUARTER) {
    if (await bed.tick(QUARTER)) failed++;
    each(at);
  }
  return failed;
}

/** When anna lost what was taken from her, got what is new, and ben read nothing any more. */
async function watch(bed: Bed, ids: string[], ms: number) {
  bed.share(ids[0]!, "anna", false);
  const [fresh] = records(bed, 1, "anna");
  const seen: { lost?: number; got?: number; benNone?: number } = {};
  const failed = await days(bed, ms, (at) => {
    if (reads(bed, "anna", [ids[0]!]).length === 0) seen.lost ??= at;
    if (reads(bed, "anna", [fresh!]).length === 1) seen.got ??= at;
    if (reads(bed, "ben", ids).length === 0) seen.benNone ??= at;
    expect(bed.store.progress.paused()).toEqual([]);
  });
  return { ...seen, failed };
}

describe("a connection that is told to wait", () => {
  for (const said of [LIMIT, BUSY]) {
    it(`stops nobody when it is to another org: ${said.status}`, async () => {
      const bed = setup("anna", "ben");
      const ids = records(bed, 6, "anna", "ben");
      await bed.tick();
      const other = new FakeSalesforce();
      other.org.id = "00D000000000009AAA";
      other.addUser({ name: "cat", email: "cat@example.com" });
      bed.elsewhere.set("cat", other);
      bed.shared("anna", "ben", "cat");
      bed.trouble.set("cat", { ...said, match: /query|composite/ });
      const seen = await watch(bed, ids, 72 * HOUR);
      expect(seen).toEqual({ lost: HOUR, got: HOUR, failed: 0 });
      expect(reads(bed, "ben", ids)).toEqual([0, 1, 2, 3, 4, 5]);
      expectSound(bed);
    });
  }

  for (const said of [LIMIT, MANY, BUSY]) {
    it(`costs only its member what they read, after 24 hours: ${said.status}`, async () => {
      const bed = setup("anna", "ben");
      const ids = records(bed, 6, "anna", "ben");
      await bed.tick();
      bed.trouble.set("ben", { ...said, match: /composite/ });
      const seen = await watch(bed, ids, 72 * HOUR);
      expect(seen).toEqual({ lost: HOUR, got: HOUR, benNone: 24 * HOUR, failed: 0 });
      expect(reads(bed, "anna", ids)).toEqual([1, 2, 3, 4, 5]);
      bed.trouble.clear();
      await days(bed, 2 * HOUR);
      expect(reads(bed, "ben", ids)).toEqual([0, 1, 2, 3, 4, 5]);
      expectSound(bed);
    });
  }

  for (const match of [/userinfo/, /./]) {
    for (const said of [LIMIT, BUSY]) {
      it(`stops nobody when it is new: ${said.status} at ${match}`, async () => {
        const bed = setup("anna", "ben");
        const ids = records(bed, 6, "anna", "ben", "cat");
        await bed.tick();
        bed.shared("anna", "ben", "cat");
        bed.trouble.set("cat", { ...said, match });
        const seen = await watch(bed, ids, 72 * HOUR);
        expect(seen).toEqual({ lost: HOUR, got: HOUR, failed: 0 });
        expect(reads(bed, "ben", ids)).toEqual([0, 1, 2, 3, 4, 5]);
        expect(reads(bed, "cat", ids)).toEqual([]);
        bed.trouble.clear();
        await days(bed, 2 * HOUR);
        expect(reads(bed, "cat", ids)).toEqual([0, 1, 2, 3, 4, 5]);
      });
    }
  }

  it("is not asked again before its time, and an hour later at the latest", async () => {
    const bed = setup("anna", "ben");
    records(bed, 1, "anna", "ben");
    await bed.tick();
    const wait = (seconds: string): Trouble => {
      return { ...LIMIT, match: /composite/, headers: { "retry-after": seconds } };
    };
    bed.trouble.set("ben", wait("1800"));
    await bed.tick(HOUR);
    expect(bed.troubled).toHaveLength(1);
    await bed.tick(QUARTER);
    expect(bed.troubled).toHaveLength(1);
    bed.trouble.set("ben", wait("99999999999"));
    await bed.tick(QUARTER);
    expect(bed.troubled).toHaveLength(2);
    await bed.tick(HOUR);
    expect(bed.troubled).toHaveLength(3);
    // No wait at all is one all the same: a tick would ask on and on.
    bed.trouble.set("ben", wait("0"));
    await bed.tick(HOUR);
    expect(bed.troubled).toHaveLength(4);
  });

  it("holds an object back for an hour at most after its view changed", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 3, "anna", "ben");
    await bed.tick();
    bed.sf.hideField(OPP, "Amount", bed.user("ben"));
    // The describe comes, the listing does not.
    bed.sf.failNext(bed.user("ben"), "ORDER BY", 403, [
      { errorCode: "REQUEST_LIMIT_EXCEEDED", message: "by the test" },
    ]);
    const [fresh] = records(bed, 1, "anna");
    await bed.tick(HOUR);
    expect(bed.store.progress.held()).toEqual([OPP]);
    bed.trouble.set("ben", { ...LIMIT, match: /composite/ });
    await days(bed, 2 * HOUR);
    expect(bed.store.progress.held()).toEqual([]);
    expect(reads(bed, "anna", [...ids, fresh!])).toEqual([0, 1, 2, 3]);
  });

  it("goes on where it was, though rounds begin meanwhile", async () => {
    const bed = setup("anna", "ben");
    records(bed, 9, "ben");
    await bed.tick();
    // One page an hour.
    let pages = 0;
    const run = bed.sources.fetch.bind(bed.sources);
    bed.sources.fetch = (id) => async (path, init) => {
      const isPage = id === "c-ben" && String(init?.body).includes("ORDER%20BY");
      if (isPage && ++pages % 2 === 0) {
        return new Response(JSON.stringify([{ errorCode: LIMIT.code }]), {
          status: 403,
          headers: { "retry-after": "3000" },
        });
      }
      return run(id)(path, init);
    };
    let done = 0;
    const { savePage } = bed.store.progress;
    bed.store.progress.savePage = (...args) => {
      if (args[4]) done++;
      return savePage.apply(bed.store.progress, args);
    };
    await days(bed, 10 * HOUR);
    expect(pages).toBeGreaterThan(8);
    expect(done).toBeGreaterThan(0);
  });
});

describe("the whole org", () => {
  for (const names of [["anna", "ben"], ["anna"]]) {
    for (const said of [LIMIT, BUSY]) {
      it(`stands still while all of ${names} are told to wait: ${said.status}`, async () => {
        const bed = setup(...names);
        const ids = records(bed, 6, "anna", "ben");
        await bed.tick();
        const [last] = names.slice(-1);
        for (const name of names) bed.trouble.set(name, { ...said, match: /./ });
        bed.share(ids[0]!, "anna", false);
        const failed = await days(bed, 72 * HOUR, () => {
          expect(reads(bed, last!, ids)).toEqual([0, 1, 2, 3, 4, 5]);
        });
        // The next tick of the cron asks again, not one more of each that found nobody to ask.
        expect(failed).toBe(0);
        expect(bed.store.progress.paused()).toEqual(["limit"]);
        bed.trouble.clear();
        await days(bed, 3 * HOUR);
        expect(bed.store.progress.paused()).toEqual([]);
        expect(reads(bed, "anna", ids)).toEqual([1, 2, 3, 4, 5]);
        if (names.length > 1) expect(reads(bed, "ben", ids)).toEqual([0, 1, 2, 3, 4, 5]);
        expect(bed.h.violations).toEqual([]);
      });
    }
  }

  it("stands still though a connection to another org answers", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 6, "anna", "ben");
    const other = new FakeSalesforce();
    other.org.id = "00D000000000009AAA";
    other.addUser({ name: "cat", email: "cat@example.com" });
    bed.elsewhere.set("cat", other);
    bed.shared("anna", "ben", "cat");
    await bed.tick();
    for (const name of ["anna", "ben"]) bed.trouble.set(name, { ...LIMIT, match: /./ });
    await days(bed, 30 * HOUR);
    expect(bed.store.progress.paused()).toEqual(["limit"]);
    expect(reads(bed, "ben", ids)).toHaveLength(6);
  });

  it("does not stand still once one of them answers something else, be it an error", async () => {
    for (const said of [
      { status: 401, code: "INVALID_SESSION_ID" },
      { status: 500, code: "UNKNOWN_EXCEPTION" },
    ]) {
      const bed = setup("anna", "ben");
      records(bed, 2, "anna", "ben");
      await bed.tick();
      for (const n of ["anna", "ben"]) bed.trouble.set(n, { ...LIMIT, match: /composite/ });
      await bed.tick(HOUR);
      expect(bed.store.progress.paused()).toEqual(["limit"]);
      bed.trouble.set("ben", { ...said, match: /composite/ });
      await bed.tick(QUARTER);
      expect(bed.store.progress.paused()).toEqual([]);
    }
  });

  it("does not stand still once a poll is answered, though the object is refused", async () => {
    const bed = setup("anna", "ben");
    records(bed, 2, "anna", "ben");
    await bed.tick();
    for (const n of ["anna", "ben"]) bed.trouble.set(n, { ...LIMIT, match: /composite/ });
    await bed.tick(HOUR);
    expect(bed.store.progress.paused()).toEqual(["limit"]);
    bed.trouble.clear();
    for (const n of ["anna", "ben"]) {
      const refused = [{ errorCode: "INVALID_TYPE", message: "by the test" }];
      bed.sf.failNext(bed.user(n), /ORDER BY SystemModstamp/, 400, refused);
    }
    // No other question comes after that.
    bed.limits.calls = 1;
    bed.clock += QUARTER;
    await bed.connector.handleContent(bed.hooked(bed.h.context("content")), { t: "tick" });
    expect(bed.store.progress.paused()).toEqual([]);
  });

  it("does not stand still for one who waits while another answers now and then", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 6, "anna", "ben");
    await bed.tick();
    bed.trouble.set("ben", { ...LIMIT, match: /composite/ });
    // anna fails too, in every second hour.
    await days(bed, 30 * HOUR, (at) => {
      if (at % (2 * HOUR) < HOUR) bed.trouble.set("anna", { ...LIMIT, match: /composite/ });
      else bed.trouble.delete("anna");
    });
    await days(bed, 30 * HOUR, () => bed.trouble.delete("anna"));
    expect(reads(bed, "ben", ids)).toEqual([]);
    expect(reads(bed, "anna", ids)).toEqual([0, 1, 2, 3, 4, 5]);
  });
});

describe("an outage of ours", () => {
  /** Ends with the first tick after it: what anyone read less at any moment of that. */
  async function after(bed: Bed, ids: string[]) {
    let fewest = ids.length;
    bed.crashAfter = () => {
      for (const n of ["anna", "ben"]) fewest = Math.min(fewest, reads(bed, n, ids).length);
      return false;
    };
    expect(await bed.tick(QUARTER)).toBeUndefined();
    return fewest;
  }

  it("takes nothing from anyone after 25 hours without a tick", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 6, "anna", "ben");
    await bed.tick();
    bed.clock += 25 * HOUR;
    expect(await after(bed, ids)).toBe(6);
    expectSound(bed);
  });

  it("takes nothing from anyone after pear answered 500 for 25 hours", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 6, "anna", "ben");
    await bed.tick();
    bed.refusal = new PearError(500, "InternalServerError");
    expect(await days(bed, 25 * HOUR)).toBe(100);
    bed.refusal = undefined;
    // Lost meanwhile: found by the first listing.
    const [own] = records(bed, 1, "anna", "ben");
    bed.share(ids[0]!, "ben", false);
    expect(await after(bed, ids.slice(1))).toBe(5);
    expect(reads(bed, "ben", [...ids, own!])).toEqual([1, 2, 3, 4, 5, 6]);
  });

  it("does not count the time that pear failed, though it answers now and then", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 6, "anna", "ben");
    await bed.tick();
    bed.trouble.set("ben", { status: 500, code: "UNKNOWN_EXCEPTION", match: /composite/ });
    // One quarter of each hour it is found to answer, and one until it is found not to.
    for (let hour = 0; hour < 40; hour++) {
      bed.refusal = new PearError(500, "InternalServerError");
      await days(bed, 3 * QUARTER);
      bed.refusal = undefined;
      await bed.tick(QUARTER);
    }
    expect(reads(bed, "ben", ids)).toHaveLength(6);
  });

  it("leaves a connection that failed before it the time that it had used", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 6, "anna", "ben");
    await bed.tick();
    bed.trouble.set("ben", { status: 500, code: "UNKNOWN_EXCEPTION", match: /composite/ });
    await days(bed, 20 * HOUR);
    bed.clock += 40 * HOUR;
    await bed.tick();
    // Of the gap, one hour counts.
    await days(bed, 3 * HOUR - QUARTER);
    expect(reads(bed, "ben", ids)).toHaveLength(6);
    await bed.tick(QUARTER);
    expect(reads(bed, "ben", ids)).toEqual([]);
    expect(reads(bed, "anna", ids)).toHaveLength(6);
  });
});

describe("a member with two connections", () => {
  it("reads through the younger when the older cannot be used", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 2, "anna", "ben");
    const own = records(bed, 1, "anna");
    const { connections } = bed.sources;
    bed.sources.connections = async () =>
      (await connections()).map((c) => ({ ...c, member: did("anna") }));
    await bed.tick();
    expect(bed.store.connections().map((c) => c.counts)).toEqual([true, false]);
    expect(reads(bed, "anna", [...ids, ...own])).toEqual([0, 1, 2]);
    // Its userinfo answers still.
    bed.trouble.set("anna", { status: 403, code: "API_DISABLED_FOR_ORG", match: /composite|query/ });
    await days(bed, 2 * HOUR);
    expect(bed.store.connections().map((c) => c.counts)).toEqual([false, true]);
    // What the younger's user sees, and no more.
    expect(reads(bed, "anna", [...ids, ...own])).toEqual([0, 1]);
    // It stays so, without a gap.
    await days(bed, 30 * HOUR, () => expect(reads(bed, "anna", ids)).toEqual([0, 1]));
    expect(bed.reads("anna", own[0]!)).toEqual([]);
    bed.shared("anna");
    bed.trouble.clear();
    await days(bed, 2 * HOUR);
    expect(reads(bed, "anna", [...ids, ...own])).toEqual([0, 1, 2]);
  });
});
