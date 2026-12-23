// Loads that take days: an org with few calls, and as many records as chooseObjects lets it have, or
// nearly. What members read of an object lasts 24 hours from when they listed it, so each is to list
// all of it again before that, however many records wait to be fetched.
//
// All is a hundredth of its size: pages have 20 records rather than 2,000, and a call fetches 5
// rather than 500. So a round takes as many calls as in the org that is meant.

import { beforeEach, describe, expect, it, vi } from "vitest";

import { Bed, did } from "./bed.ts";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const PAGE = 20;
const LIMIT = 15_000;

beforeEach(() => void vi.spyOn(console, "warn").mockImplementation(() => {}));

const names = Array.from({ length: 10 }, (_, i) => `m${i}`);

/** Each number is the pages of one object, of which everyone sees all. */
function setup(pages: number[]) {
  const bed = new Bed({ inTime: true });
  bed.sf.pageSize = PAGE;
  bed.limits.batch = 5;
  bed.sf.usage.limit = LIMIT;
  bed.users(...names);
  bed.shared(...names);
  const objects = pages.map((n, i) => {
    const name = `Thing${String(i).padStart(2, "0")}__c`;
    bed.sf.addObject({ name, fields: [{ name: "Name", type: "string" }] });
    return { name, n };
  });
  // As chooseObjects does.
  bed.store.schedule.saveCounts(Object.fromEntries(objects.map(({ name, n }) => [name, n * PAGE])));
  bed.store.setObjects(objects.map((o) => o.name));
  const ids = objects.flatMap(({ name, n }) =>
    bed.sf.addRecords(name, Array.from({ length: n * PAGE - 5 }, () => ({ Name: "x" }))),
  );
  for (const id of ids) for (const name of names) bed.share(id, name);
  bed.clock += 10 * MINUTE;
  return { bed, ids };
}

/** As chooseObjects says. */
function estimate(pages: number[]): number {
  const all = pages.reduce((sum, n) => sum + n, 0);
  const calls = Math.max(Math.ceil(all / 5), ...pages) + Math.ceil(pages.length / 5);
  return (names.length * calls) / ((0.15 * LIMIT) / 24);
}

/** Of which object which connection reads what it listed. */
const pairs = (bed: Bed) =>
  new Set(
    bed.sql
      .exec<{ pair: string }>(
        `SELECT l.object || ' ' || l.slot AS pair FROM sf_listings l
         JOIN sf_slot_views v ON v.object = l.object AND v.slot = l.slot
         WHERE v.hash IS NOT NULL AND l.reach IS NOT NULL`,
      )
      .map((r) => r.pair),
  );

/** Everyone listed all objects, and each record is in a space. */
const isPlaced = (bed: Bed, isSettled: boolean) =>
  pairs(bed).size === names.length * bed.store.objects().length &&
  bed.store.owedPlacings().length === 0 &&
  bed.sql.exec(`SELECT 1 FROM sf_records WHERE ${isSettled ? "flags <> 0" : "copies = ''"} LIMIT 1`)
    .length === 0;

/**
 * Ticks of a cron, until all is placed, but for `least` hours. How many it took; nobody loses an
 * object.
 */
async function load(bed: Bed, { each = () => {}, most = 240, least = 0, isSettled = true } = {}): Promise<number> {
  const from = bed.clock;
  let had = pairs(bed);
  let last = 0;
  for (let i = 1; i <= most * 12; i++) {
    bed.sf.usage.used = 0;
    each();
    bed.clock = Math.max(bed.clock, from + i * 5 * MINUTE);
    expect(await bed.tick()).toBeUndefined();
    const now = pairs(bed);
    const at = `after ${(i / 12).toFixed(1)} hours`;
    expect([...had].filter((pair) => !now.has(pair)), at).toEqual([]);
    had = now;
    if (!isPlaced(bed, isSettled)) last = i;
    else if (i >= least * 12) return (last + 1) / 12;
  }
  throw new Error(`not placed after ${most} hours`);
}

/** How many copies of records the member reads. */
const reads = (bed: Bed, name: string) => {
  let n = 0;
  for (const s of bed.h.pear.spaces.values()) {
    if (s.members.has(did(name))) for (const r of s.records.values()) if (r.value.Name) n++;
  }
  return n;
};
const report = (what: string, hours: number) => {
  if (process.env.REPORT) process.stdout.write(`${what}: ${hours.toFixed(1)} h\n`);
};

const even = (pages: number) => Array.from({ length: 20 }, () => pages);
/** The largest comes last, and takes as many calls as all of them together. */
const uneven = [...Array.from({ length: 19 }, () => 22), 107];

describe("a load that takes days", () => {
  it.each([
    ["9 hours", even(20), 0],
    ["9 hours, with edits", even(20), 2],
    ["10.2 hours", even(23), 0],
    ["10.2 hours, with edits", even(23), 2],
    ["11.95 hours", even(27), 0],
    ["11.95 hours, with edits", even(27), 2],
    ["11.95 hours, most of them for one object", uneven, 0],
  ])("comes to its end, and nobody is forgotten: rounds of %s", { timeout: 120_000 }, async (what, pages, edits) => {
    expect(estimate(pages)).toBeLessThanOrEqual(12);
    const { bed, ids } = setup(pages);
    let e = 0;
    const each = () => {
      for (let k = 0; k < edits; k++) bed.sf.edit(ids[(e += 977) % ids.length]!, { Name: `e${e}` });
    };
    const hours = await load(bed, { each, isSettled: edits === 0 });
    report(`${what}, estimate ${estimate(pages).toFixed(2)}`, hours);
    expect(names.map((name) => reads(bed, name))).toEqual(names.map(() => ids.length));
    expect(bed.h.violations).toEqual([]);
  });

  it("goes on so when nearly every record is to be fetched again", { timeout: 120_000 }, async () => {
    const { bed, ids } = setup(even(27));
    // Loaded at once.
    bed.sf.usage.limit = 1e9;
    await load(bed);
    bed.sf.usage.limit = LIMIT;
    bed.sql.exec("DELETE FROM sf_calls");
    // Someone reads half of it no more, which only rounds find.
    const lost = ids.filter((_, i) => i % 2 === 0);
    for (const id of lost) bed.share(id, "m0", false);
    const hours = await load(bed, { least: 48 });
    report("half of all records moved", hours);
    expect(reads(bed, "m0")).toBe(ids.length - lost.length);
    expect(reads(bed, "m1")).toBe(ids.length);
    // And each record edited, which a poll finds.
    for (const id of ids) bed.sf.edit(id, { Name: "new" });
    report("all records edited", await load(bed, { least: 48 }));
    expect(names.map((name) => reads(bed, name))[1]).toBe(ids.length);
    expect(bed.h.violations).toEqual([]);
  });
});
