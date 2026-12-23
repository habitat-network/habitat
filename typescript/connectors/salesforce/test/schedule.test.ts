// The schedule: what a tick does in which order, what it may spend, when it queues the next one, and
// what the page is told. With the connector's own ticks and a clock that only the tests move.

import { beforeEach, describe, expect, it, vi } from "vitest";

import { PearError, type SourceFetch } from "@habitat-network/connector-sdk";

import { crawlStart, poll, syncNow, type SalesforceBody } from "../src/handlers.ts";
import { DEFAULT_OBJECTS, SHOWS_TOO_LITTLE, viewOf, type Describe } from "../src/objects.ts";
import {
  chooseObjects,
  ChoiceRefused,
  runFor,
  status,
  type SalesforceStatus,
} from "../src/schedule.ts";
import { FakeSalesforce } from "../src/testing/fake-salesforce.ts";
import { Bed, Crash, did } from "./bed.ts";

const OPP = "Opportunity";
const SECOND = 1000;
const MINUTE = 60 * SECOND;
const QUARTER = 15 * MINUTE;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;
const LIMIT = { match: /./, status: 403, code: "REQUEST_LIMIT_EXCEEDED" };
const TICK: SalesforceBody = { t: "tick" };

beforeEach(() => void vi.spyOn(console, "warn").mockImplementation(() => {}));

/** Two rows a page, so that few records make many calls. */
function setup(...names: string[]) {
  const bed = new Bed({ inTime: true });
  bed.sf.pageSize = 2;
  bed.users(...names);
  bed.store.setObjects([OPP]);
  bed.shared(...names);
  return bed;
}
/** Made long enough ago that no poll finds them. */
function records(bed: Bed, n: number, ...names: string[]) {
  const all = Array.from({ length: n }, (_, i) =>
    bed.record(OPP, { Name: `deal ${i}`, Amount: i }, ...names),
  );
  bed.clock += 10 * MINUTE;
  return all;
}
const things = (bed: Bed, n: number) =>
  Array.from({ length: n }, (_, i) => {
    const name = `Thing${String(i).padStart(2, "0")}__c`;
    bed.sf.addObject({ name, fields: [{ name: "Name", type: "string" }] });
    return name;
  });
const reads = (bed: Bed, name: string, ids: string[]) =>
  ids.flatMap((id, i) => bed.reads(name, id).map(() => i));
const amounts = (bed: Bed, name: string, id: string) =>
  bed.reads(name, id).map((v) => Number(v.Amount));
const isPoll = (q: string) => q.includes("ORDER BY SystemModstamp");
const isCheck = (q: string) => q.includes("Id IN");
const isPage = (q: string) => q.includes("ORDER BY Id");
const kinds = (bed: Bed) =>
  bed.sf.requests.flatMap((r) =>
    r.soql.map((q) => (isPoll(q) ? "poll" : isCheck(q) ? "check" : isPage(q) ? "page" : "other")),
  );
const expectSound = (bed: Bed) => expect([bed.h.violations, bed.h.failures]).toEqual([[], []]);
const content = (bed: Bed) => bed.h.queues.content.map((m) => m.body as SalesforceBody);

/** All access messages, and none for content. */
async function access(bed: Bed) {
  const waiting = bed.h.queues.content.splice(0);
  await bed.h.drain();
  bed.h.queues.content.push(...waiting);
}
/** One tick and its access messages; what it queues for content waits. What it threw. */
async function alone(bed: Bed, body: SalesforceBody = TICK, later = 0): Promise<unknown> {
  bed.clock += later;
  const ctx = bed.hooked(bed.h.context("content"));
  const err = await bed.connector.handleContent(ctx, body).then(
    () => undefined,
    (e: unknown) => e,
  );
  if (!bed.dead) await access(bed);
  return err;
}
/** The one message for content that waits, taken from the queue. */
const next = (bed: Bed) => {
  expect(bed.h.queues.content).toHaveLength(1);
  return bed.h.queues.content.shift()!.body as SalesforceBody;
};

/** Changes what every request through a member's connection does. */
function through(bed: Bed, change: (name: string, send: SourceFetch) => SourceFetch) {
  const { fetch } = bed.sources;
  bed.sources.fetch = (id) => change(id.slice(2), fetch(id));
}
/** Each request takes so long. */
const slow = (bed: Bed, ms: number) =>
  through(bed, (_, send) => async (path, init) => {
    bed.clock += ms;
    return send(path, init);
  });

/** Ticks every quarter of an hour, for so long, and when each request was made. */
async function hours(bed: Bed, n: number, each: () => void = () => {}) {
  const at: number[] = [];
  for (let i = 0; i < 4 * n; i++) {
    const from = bed.sf.requests.length;
    expect(await bed.tick(QUARTER)).toBeUndefined();
    at.push(...bed.sf.requests.slice(from).map(() => bed.clock));
    each();
  }
  return at;
}
/** The most of these there were in any 24 hours. */
const mostInADay = (at: number[]) =>
  Math.max(0, ...at.map((t) => at.filter((x) => x > t - DAY && x <= t).length));

describe("a tick", () => {
  it("polls first, then checks, then the round", async () => {
    const bed = setup("anna", "ben");
    const [id] = records(bed, 5, "anna", "ben");
    bed.clock += MINUTE;
    await bed.tick();
    bed.sf.edit(id!, { Amount: 100 });
    bed.clock += HOUR;
    bed.sf.requests.length = 0;
    await bed.tick();
    const seen = kinds(bed).filter((k) => k !== "other");
    expect([...new Set(seen)]).toEqual(["poll", "check", "page"]);
    expect(seen.lastIndexOf("poll")).toBeLessThan(seen.indexOf("check"));
    expect(seen.lastIndexOf("check")).toBeLessThan(seen.indexOf("page"));
    expect(amounts(bed, "ben", id!)).toEqual([100]);
    expectSound(bed);
  });

  it("leaves half of itself to the round, however many edits there are", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 400, "anna", "ben");
    await bed.tick();
    bed.share(ids[0]!, "ben", false);
    bed.clock += HOUR - MINUTE;
    for (const id of ids.slice(1)) bed.sf.edit(id, { Amount: 100 });
    bed.sf.requests.length = 0;
    await alone(bed, TICK, MINUTE);
    const seen = kinds(bed);
    expect(seen.filter((k) => k === "poll" || k === "check").length).toBeGreaterThan(60);
    expect(seen.filter((k) => k === "page").length).toBeGreaterThan(60);
    expect(reads(bed, "ben", ids.slice(0, 1))).toEqual([]);
  });

  it("starts no round within an hour of the last one's start", async () => {
    const bed = setup("anna");
    records(bed, 1, "anna");
    await bed.tick();
    const first = bed.store.progress.round()!.startedAt;
    await bed.tick(HOUR - 1);
    expect(bed.store.progress.round()!.startedAt).toBe(first);
    await bed.tick(1);
    expect(bed.store.progress.round()!.startedAt).toBe(first + HOUR);
  });

  it("lets only one tick run", async () => {
    const bed = setup("anna");
    records(bed, 9, "anna");
    let sent = 0;
    // What the second did, looked at in the end: what is thrown here is taken for Salesforce's.
    let seen: unknown;
    through(bed, (_, send) => async (path, init) => {
      if (++sent === 3) {
        const before = sent;
        await bed.connector.handleContent(bed.h.context("content"), TICK);
        seen = { calls: sent - before, queued: content(bed) };
      }
      return send(path, init);
    });
    await bed.tick();
    expect(seen).toEqual({ calls: 0, queued: [] });
    expect(sent).toBeGreaterThan(5);
    expectSound(bed);
  });

  it("holds its lease however long it takes, and touches nothing once it lost it", async () => {
    const bed = setup("anna");
    const ids = records(bed, 30, "anna");
    // Longer than a lease, in a tick with time for it.
    bed.limits.ms = 5 * HOUR;
    slow(bed, 2 * MINUTE);
    let others = 0;
    through(bed, (_, send) => async (path, init) => {
      const res = await send(path, init);
      if (bed.h.state.acquireLease("tick", "another", 1)) others++;
      return res;
    });
    await alone(bed);
    expect(others).toBe(0);
    expect(reads(bed, "anna", ids)).toHaveLength(30);

    // One call that takes longer than the lease: by then it is another's.
    bed.clock += HOUR;
    bed.sf.edit(ids[0]!, { Amount: 100 });
    bed.clock += MINUTE;
    let once = true;
    through(bed, (_, send) => async (path, init) => {
      const res = await send(path, init);
      if (once) {
        once = false;
        bed.clock += 11 * MINUTE;
        expect(bed.h.state.acquireLease("tick", "another", HOUR)).toBe(true);
        bed.log.length = 0;
      }
      return res;
    });
    await alone(bed);
    expect(bed.log.filter((what) => /^pear\.(put|delete|create)/.test(what))).toEqual([]);
    expect(bed.h.queues.content).toEqual([]);
    expect(bed.h.state.acquireLease("tick", "third", 1)).toBe(false);
  });

  it("goes on with nothing once its lease has run out, though it is free again", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 4, "anna", "ben");
    await bed.tick();
    bed.clock += 20 * MINUTE;
    bed.sf.edit(ids[0]!, { Amount: 100 });
    bed.clock += MINUTE;
    // One call takes 11 minutes, in which two others run. The last has work left, and queues it.
    let once = true;
    let queued: SalesforceBody[] = [];
    through(bed, (_, send) => async (path, init) => {
      const res = await send(path, init);
      if (!once) return res;
      once = false;
      bed.clock += 11 * MINUTE;
      await alone(bed);
      bed.limits.calls = 1;
      await alone(bed, { t: "tick", due: true }, MINUTE);
      bed.limits.calls = undefined;
      queued = content(bed);
      bed.log.length = 0;
      return res;
    });
    await alone(bed);
    expect(queued).toHaveLength(1);
    expect(bed.log).toEqual([]);
    expect(content(bed)).toEqual(queued);
    // It is good still.
    bed.sf.requests.length = 0;
    await alone(bed, next(bed));
    expect(bed.sf.requests.length).toBeGreaterThan(0);
  });

  it("that is killed keeps others out for 10 minutes, and no longer", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 3, "anna", "ben");
    await bed.tick();
    bed.share(ids[0]!, "ben", false);
    bed.clock += HOUR;
    bed.crashAfter = (what) => what === "store.savePage";
    expect(await alone(bed)).toBeInstanceOf(Crash);
    bed.revive();
    bed.h.queues.content.length = 0;
    bed.sf.requests.length = 0;
    await bed.tick(9 * MINUTE);
    expect(bed.sf.requests).toEqual([]);
    await bed.tick(MINUTE);
    expect(bed.sf.requests.length).toBeGreaterThan(0);
    expect(reads(bed, "ben", ids)).toEqual([1, 2]);
    expectSound(bed);
  });

  it("stops a tick after 150 calls or 4 minutes", { timeout: 60_000 }, async () => {
    const bed = setup("anna");
    const ids = records(bed, 700, "anna");
    await alone(bed);
    expect(bed.sf.requests).toHaveLength(150);
    const more = next(bed);
    slow(bed, 10 * SECOND);
    bed.sf.requests.length = 0;
    await alone(bed, more);
    expect(bed.sf.requests).toHaveLength(24);
    bed.h.enqueue("content", next(bed));
    await bed.h.drain();
    expect(reads(bed, "anna", ids)).toHaveLength(700);
    expectSound(bed);
  });

  it("is queued with the poll and a round due, on demand", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 3, "anna", "ben");
    bed.clock += MINUTE;
    await bed.tick();
    const { startedAt } = bed.store.progress.round()!;
    bed.share(ids[0]!, "ben", false);
    bed.sf.edit(ids[1]!, { Amount: 100 });
    await bed.tick(MINUTE);
    expect(reads(bed, "ben", ids)).toEqual([0, 1, 2]);
    for (const { lane, body } of syncNow()) bed.h.enqueue(lane, body);
    await bed.h.drain();
    expect(bed.store.progress.round()!.startedAt).toBe(startedAt + MINUTE);
    expect(reads(bed, "ben", ids)).toEqual([1, 2]);
    expect(amounts(bed, "ben", ids[1]!)).toEqual([100]);
    // Once only.
    await bed.tick(MINUTE);
    expect(bed.store.progress.round()!.startedAt).toBe(startedAt + MINUTE);
  });

  it("is what the crons queue, and first the users to be linked", () => {
    expect(poll()).toEqual([{ lane: "content", body: TICK }]);
    expect(crawlStart()).toEqual([
      { lane: "content", body: TICK },
      { lane: "access", body: { t: "identities.match" } },
      { lane: "access", body: { t: "identities.access" } },
    ]);
  });
});

describe("the poll's quarter of an hour", () => {
  it("is not skipped by a cron as often, though ticks begin a little early or late", async () => {
    const bed = setup("anna");
    records(bed, 1, "anna");
    await bed.tick();
    // Before the poll, each tick reads the connections, which takes a while: now more, now less.
    const { connections } = bed.sources;
    let wait = 0;
    bed.sources.connections = async () => {
      bed.clock += wait;
      return connections();
    };
    const cron = bed.clock;
    for (let n = 1; n <= 8; n++) {
      wait = n % 2 ? 50 * SECOND : SECOND;
      bed.clock = cron + n * QUARTER + (n % 3) * 20 * SECOND;
      bed.sf.requests.length = 0;
      await bed.tick();
      expect(kinds(bed).filter((k) => k === "poll"), `tick ${n}`).toHaveLength(1);
    }
    // But a chain of ticks does not poll more often for that.
    let polls = 0;
    for (let n = 0; n < 4 * 60; n++) {
      bed.sf.requests.length = 0;
      await bed.tick(MINUTE);
      polls += kinds(bed).filter((k) => k === "poll").length;
    }
    expect(polls).toBeLessThanOrEqual(17);
  });
});

describe("the next tick", () => {
  it("is queued once, however many ticks the cron adds", async () => {
    const bed = setup("anna");
    bed.limits.calls = 10;
    records(bed, 300, "anna");
    await alone(bed);
    const first = next(bed);
    // The cron's comes before the one that waits, twice.
    await alone(bed);
    await alone(bed);
    const waiting = [first, ...content(bed)];
    bed.h.queues.content.length = 0;
    expect(waiting).toHaveLength(3);
    // Of the three, one goes on; and it does so once, though it comes twice.
    for (const body of [...waiting, ...waiting]) await alone(bed, body);
    expect(bed.h.queues.content).toHaveLength(1);
    expect(bed.sf.requests).toHaveLength(40);
  });

  it("is not queued when all is done, or nothing can be done now", async () => {
    const done = setup("anna");
    records(done, 3, "anna");
    await alone(done);
    expect(content(done)).toEqual([]);

    const spent = setup("anna");
    spent.sf.usage.limit = 2000;
    records(spent, 300, "anna");
    spent.limits.calls = 20;
    for (let body: SalesforceBody | undefined = TICK; body; ) {
      await alone(spent, body);
      body = content(spent)[0];
      spent.h.queues.content.length = 0;
    }
    // Of 400 a day, for two hours.
    expect(spent.sf.requests.length).toBeLessThanOrEqual(33);
    expect(spent.sf.requests.length).toBeGreaterThan(20);

    const waits = setup("anna");
    records(waits, 300, "anna");
    waits.limits.calls = 10;
    let calls = 0;
    through(waits, (_, send) => (path, init) => {
      if (++calls === 10) waits.trouble.set("anna", LIMIT);
      return send(path, init);
    });
    expect(await alone(waits)).toBeUndefined();
    expect(content(waits)).toEqual([]);
    expect(waits.store.progress.paused()).toEqual(["limit"]);

    const noOrg = setup("anna");
    noOrg.store.setOrg(null);
    await alone(noOrg);
    expect(content(noOrg)).toEqual([]);

    const refused = setup("anna");
    refused.refusal = new PearError(403, "NotAuthorized");
    expect(await alone(refused)).toBeUndefined();
    expect(content(refused)).toEqual([]);
  });
});

describe("the allowance", () => {
  it("stops at 20% of the org's daily calls and goes on as the hours pass", async () => {
    const bed = setup("anna");
    bed.sf.usage.limit = 1000;
    // A listing of 120 pages, and rounds have 150 calls a day.
    const ids = records(bed, 240, "anna");
    // As if nobody else used the org.
    const reset = () => void (bed.sf.usage.used = 0);
    const at = await hours(bed, 12, reset);
    expect(reads(bed, "anna", ids)).toEqual([]);
    at.push(...(await hours(bed, 10, reset)));
    expect(reads(bed, "anna", ids)).toHaveLength(240);
    at.push(...(await hours(bed, 26, reset)));
    expect(reads(bed, "anna", ids)).toHaveLength(240);
    expect(mostInADay(at)).toBeLessThanOrEqual(200);
    expect(mostInADay(at)).toBeGreaterThan(130);
  }, 30_000);

  it("spreads its calls over the day, so that no reader is forgotten waiting for them", async () => {
    const bed = setup("anna", "ben");
    bed.sf.usage.limit = 1000;
    // A round takes about 110 of the 150 calls that rounds have a day.
    const ids = records(bed, 100, "anna", "ben");
    const reset = () => void (bed.sf.usage.used = 0);
    await hours(bed, 24, reset);
    expect(reads(bed, "ben", ids)).toHaveLength(100);
    let longest = 0;
    let last = bed.clock;
    let from = bed.sf.requests.length;
    await hours(bed, 48, () => {
      reset();
      expect(reads(bed, "ben", ids)).toHaveLength(100);
      const pages = bed.sf.requests.slice(from).filter((q) => q.soql.some(isPage));
      from = bed.sf.requests.length;
      if (pages.length > 0) last = bed.clock;
      longest = Math.max(longest, bed.clock - last);
    });
    expect(longest).toBeLessThanOrEqual(3 * HOUR);
  }, 30_000);

  it("leaves a quarter of the allowance to the poll", async () => {
    const bed = setup("anna", "ben");
    bed.sf.usage.limit = 1000;
    records(bed, 120, "anna", "ben");
    const account = bed.record("Account", { Name: "a" }, "anna", "ben");
    bed.store.setObjects(["Account", OPP]);
    const reset = () => void (bed.sf.usage.used = 0);
    await hours(bed, 10, reset);
    const pages = kinds(bed).filter((k) => k === "page").length;
    // Three quarters of 200 a day.
    expect(pages).toBeLessThanOrEqual((150 * 12) / 24);
    expect(pages).toBeGreaterThan(40);
    bed.sf.edit(account, { Name: "b" });
    let found = false;
    await hours(bed, 3, () => {
      reset();
      found ||= bed.reads("ben", account).some((v) => v.Name === "b");
    });
    expect(found).toBe(true);
    expect(bed.store.progress.round()!.finishedAt).toBeUndefined();
  });

  it("leaves it to them though they do not take it yet", async () => {
    const bed = setup("anna");
    bed.sf.usage.limit = 5000;
    records(bed, 600, "anna");
    await bed.tick();
    // Of 1,000 a day, in the first two hours.
    const { recent } = bed.store.schedule.calls();
    expect(recent.round + recent.other).toBeLessThanOrEqual((750 * 2) / 24);
    expect(recent.round + recent.other).toBeGreaterThan(55);
  });

  it("holds polls to a quarter while a round needs the rest, by polling less often", async () => {
    const names = ["anna", "ben", "cat", "dan"];
    const bed = setup(...names);
    bed.sf.usage.limit = 2000;
    const some = things(bed, 5);
    const ids = some.map((o) => bed.record(o, { Name: "a" }, ...names));
    records(bed, 6000, "anna");
    bed.store.setObjects([...some, OPP]);
    const polls: number[] = [];
    const spent: number[] = [];
    let last = 0;
    await hours(bed, 30, () => {
      bed.sf.usage.used = 0;
      for (const id of ids) bed.sf.edit(id, { Name: `${bed.clock}` });
      const began = bed.store.edits.lastPoll()!;
      if (began !== last) polls.push(began);
      last = began;
      const some = bed.sf.requests
        .splice(0)
        .filter((r) => r.soql.some((q) => isPoll(q) || isCheck(q)));
      spent.push(...some.map(() => bed.clock));
    });
    const gaps = polls.slice(1).map((t, i) => t - polls[i]!);
    expect(Math.max(...gaps)).toBeLessThanOrEqual(HOUR + 2 * MINUTE);
    expect(Math.max(...gaps)).toBeGreaterThan(QUARTER);
    expect(mostInADay(spent)).toBeLessThanOrEqual(100);
    expect(mostInADay(spent)).toBeGreaterThan(50);
  }, 30_000);

  it("lets polls use all of it when no round needs the calls", { timeout: 60_000 }, async () => {
    const names = ["anna", "ben", "cat", "dan"];
    const bed = setup(...names);
    bed.sf.usage.limit = 5000;
    const some = things(bed, 5);
    const ids = some.map((o) => bed.record(o, { Name: "a" }, ...names));
    bed.store.setObjects(some);
    let polls = 0;
    let last = 0;
    const at = await hours(bed, 24, () => {
      bed.sf.usage.used = 0;
      for (const id of ids) bed.sf.edit(id, { Name: `${bed.clock}` });
      const began = bed.store.edits.lastPoll()!;
      if (began !== last) polls++;
      last = began;
    });
    expect(polls).toBeGreaterThan(80);
    // A quarter would be 250.
    expect(bed.store.schedule.calls().day.poll).toBeGreaterThan(400);
    expect(mostInADay(at)).toBeLessThanOrEqual(1000);
  });

  it("holds polls to a quarter also while more records are to be fetched than a tick can", async () => {
    const polls = async (owed: boolean) => {
      const bed = setup("anna");
      records(bed, 60, "anna");
      await bed.tick();
      // Five hours ago, a third of all.
      bed.store.schedule.sawUsage("c-anna", { used: 0, limit: 5000 });
      const add = "INSERT INTO sf_calls (part, org, kind, calls) VALUES (?, ?, 'poll', 330)";
      bed.sql.exec(add, bed.clock - 5 * HOUR, bed.sf.org.id);
      if (owed) {
        bed.sql.exec("UPDATE sf_records SET copies = copies || '*', flags = 1 WHERE copies <> ''");
        bed.store.beginPlacing(OPP, true);
      }
      bed.sf.requests.length = 0;
      bed.sf.usage.limit = 5000;
      bed.limits.batch = 1;
      slow(bed, 15 * SECOND);
      await bed.tick(QUARTER);
      expect(bed.store.owedPlacings()).toEqual(owed ? [OPP] : []);
      return kinds(bed).filter((k) => k === "poll").length;
    };
    expect(await polls(false)).toBeGreaterThan(0);
    expect(await polls(true)).toBe(0);
  });

  it("stops while the org has used 90% of its calls", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 6, "anna", "ben");
    await bed.tick();
    bed.share(ids[0]!, "ben", false);
    bed.sf.usage.used = 89_999;
    bed.sf.requests.length = 0;
    await bed.tick(HOUR);
    expect(bed.sf.requests).toHaveLength(1);
    expect(await status(bed.remote)).toMatchObject({ paused: "salesforceLimit" });
    // One call now and then shows whether that is over.
    await bed.tick(5 * MINUTE);
    expect(bed.sf.requests).toHaveLength(1);
    await bed.tick(10 * MINUTE);
    expect(bed.sf.requests).toHaveLength(2);
    bed.sf.usage.used = 10;
    await bed.tick(QUARTER);
    expect(reads(bed, "ben", ids)).toEqual([1, 2, 3, 4, 5]);
    expect((await status(bed.remote)).paused).toBeUndefined();
  });

  it("makes one call to see whether that is over, though it could ask several at once", async () => {
    const bed = setup("anna", "ben");
    const [one, two] = things(bed, 2);
    bed.store.setObjects([one!, two!]);
    // Each is the only one to be asked about theirs.
    bed.sf.hideObject(one!, bed.user("ben"));
    bed.sf.hideObject(two!, bed.user("anna"));
    bed.record(one!, { Name: "a" }, "anna");
    bed.record(two!, { Name: "b" }, "ben");
    bed.clock += MINUTE;
    await bed.tick();
    bed.sf.usage.used = 95_000;
    bed.store.schedule.sawUsage("c-anna", bed.sf.usage);
    bed.sf.requests.length = 0;
    await bed.tick(HOUR);
    expect(bed.sf.requests).toHaveLength(1);
  });

  it("counts every call that reaches Salesforce, and none that does not", async () => {
    const bed = setup("anna", "ben");
    const other = new FakeSalesforce();
    other.org.id = "00D000000000009AAA";
    other.usage.limit = 10;
    other.addUser({ name: "cat", email: "cat@example.com" });
    bed.elsewhere.set("cat", other);
    bed.shared("anna", "ben", "cat");
    const ids = records(bed, 9, "anna", "ben");
    const counted = async () => (await status(bed.remote)).calls.today;
    const made = () => bed.sf.requests.length;
    bed.clock += MINUTE;
    await bed.tick();
    expect(await counted()).toBe(made());
    expect(other.requests.length).toBeGreaterThan(1);
    bed.sf.edit(ids[0]!, { Amount: 100 });
    await bed.tick(QUARTER);
    expect(await counted()).toBe(made());
    await chooseObjects(await runFor(bed.options, bed.h.context("content")), [OPP, "Account"]);
    expect(await counted()).toBe(made());
    // The other org's limit is not ours, nor are the calls to it.
    expect((await status(bed.remote)).calls.allowed).toBe(20_000);
    // Pear passes these on to nobody.
    bed.signedOut.add("ben");
    await bed.tick(HOUR);
    expect(await counted()).toBe(made());
  });

  it("counts a call when it is sent, so that a crash does not lose it", async () => {
    const bed = setup("anna");
    records(bed, 9, "anna");
    let sent = 0;
    let atSending = -1;
    through(bed, () => async () => {
      sent++;
      atSending = (await status(bed.remote)).calls.today;
      bed.dead = true;
      throw new Crash("while Salesforce answers");
    });
    await alone(bed);
    bed.revive();
    expect([sent, atSending]).toEqual([1, 1]);
    expect((await status(bed.remote)).calls.today).toBe(1);
  });
});

describe("the calls of an org", () => {
  /** Anna's connection is to one org, and ben's to another. */
  function two() {
    const bed = setup("anna", "ben");
    const other = new FakeSalesforce({
      org: { id: "00D000000000009AAA", name: "Other" },
      now: () => bed.clock,
      sameSecond: true,
    });
    other.addUser({ name: "ben", email: "ben@example.com" });
    const theirs = other.addRecord(OPP, { Name: "theirs" });
    other.share(theirs, other.userByEmail("ben@example.com")!.id, true);
    bed.elsewhere.set("ben", other);
    return { bed, other, theirs };
  }

  it("do not count against another that is chosen", async () => {
    const { bed, other, theirs } = two();
    // More than there may be before a limit is known.
    records(bed, 300, "anna");
    await bed.tick();
    expect(bed.store.schedule.calls().day.round).toBeGreaterThan(100);
    bed.store.setOrg(other.org.id);
    bed.store.setObjects([OPP]);
    await bed.tick(5 * MINUTE);
    expect(bed.reads("ben", theirs)).toHaveLength(1);
    expect(await status(bed.remote)).toMatchObject({ calls: { allowed: 20_000 } });
    expect((await status(bed.remote)).calls.today).toBeLessThan(20);
    // Those of the first are not forgotten when it is chosen again.
    bed.store.setOrg(bed.sf.org.id);
    expect(bed.store.schedule.calls().day.round).toBeGreaterThan(100);
  });

  it("go by its own limit from the first answer on, though more were made than are let through", async () => {
    const { bed, other, theirs } = two();
    records(bed, 6, "anna");
    await bed.tick();
    bed.store.setOrg(other.org.id);
    bed.store.setObjects([OPP]);
    bed.sql.exec("DELETE FROM sf_usage");
    // Say, of connections that ended again and again.
    for (let i = 0; i < 150; i++) bed.store.schedule.callSent("other", "c-ben");
    for (let i = 0; i < 24; i++) await bed.tick(5 * MINUTE);
    expect(bed.reads("ben", theirs)).toHaveLength(1);
  });

  it("go on though another org has used all of its own", async () => {
    const { bed, other } = two();
    await bed.tick();
    expect(bed.store.org()).not.toBe(other.org.id);
    bed.store.schedule.sawUsage("c-ben", { used: 100, limit: 100 });
    expect(bed.store.progress.paused()).toEqual([]);
    expect(bed.store.schedule.calls().allowed).toBe(20_000);
  });

  it("are at most 100 an hour before its limit is known", async () => {
    const names = Array.from({ length: 75 }, (_, i) => `m${i}`);
    const bed = setup(...names);
    bed.store.setOrg(null);
    await bed.tick();
    expect(bed.sf.requests.length).toBeLessThanOrEqual(100);
    await bed.tick(5 * MINUTE);
    expect(bed.sf.requests.length).toBeLessThanOrEqual(100);
    await bed.tick(75 * MINUTE);
    expect(bed.store.connections().filter((c) => c.org)).toHaveLength(75);
  });
});

describe("while the org has used 90% of its calls", () => {
  /** The org's own use goes on so for these hours; ticks every quarter. */
  const busy = (bed: Bed, n: number, each: () => void = () => {}) =>
    hours(bed, n, () => {
      bed.sf.usage.used = 95_000;
      each();
    });
  async function read(): Promise<{ bed: Bed; ids: string[] }> {
    const bed = setup("anna", "ben");
    const ids = records(bed, 160, "anna", "ben");
    for (let i = 0; i < 4; i++) await bed.tick(MINUTE);
    bed.sf.usage.used = 95_000;
    return { bed, ids };
  }

  it("nobody's listing grows old for a day, and then it does", async () => {
    const { bed, ids } = await read();
    bed.sf.requests.length = 0;
    await busy(bed, 46);
    expect(reads(bed, "ben", ids)).toHaveLength(160);
    expect((await status(bed.remote)).paused).toBe("salesforceLimit");
    // An org that is always so would keep what someone lost readable for good.
    await busy(bed, 4);
    expect(reads(bed, "ben", ids)).toEqual([]);
    // Though the one call that looks whether it is over was for a listing now and then.
    expect(kinds(bed)).toContain("page");
    expect((await status(bed.remote)).paused).toBe("salesforceLimit");
  });

  it("a free hour gives back an hour of that day, not all, though listings got through", async () => {
    const { bed, ids } = await read();
    await busy(bed, 20);
    bed.sf.usage.used = 10;
    await hours(bed, 1);
    bed.sf.usage.used = 95_000;
    // They were listed anew: five hours are left of the day, and the listing lasts 24 beside.
    await busy(bed, 27);
    expect(reads(bed, "ben", ids)).toHaveLength(160);
    await busy(bed, 4);
    expect(reads(bed, "ben", ids)).toEqual([]);
  });

  it("is over with the next call, or tick, after one that heard so", async () => {
    const { bed } = await read();
    const { schedule, progress } = bed.store;
    const heard = () => {
      schedule.sawUsage("c-anna", { used: 95_000, limit: 100_000 });
      schedule.sawUsage("c-anna", { used: 10, limit: 100_000 });
      // The call that heard it was sent before.
      expect(progress.paused()).toEqual(["busy"]);
    };
    heard();
    schedule.callSent("round", "c-anna");
    expect(progress.paused()).toEqual([]);
    // This tick has nothing to ask.
    await bed.tick(MINUTE);
    bed.sf.requests.length = 0;
    heard();
    await bed.tick(MINUTE);
    expect(bed.sf.requests).toEqual([]);
    expect(progress.paused()).toEqual([]);
  });

  it("is over when there is no connection left, by which it could be seen", async () => {
    const { bed } = await read();
    bed.store.schedule.sawUsage("c-anna", bed.sf.usage);
    bed.shared();
    await bed.tick(QUARTER);
    expect(bed.store.progress.paused()).toEqual([]);
  });

  it("the day is no longer when the clock goes back", async () => {
    const { bed, ids } = await read();
    await busy(bed, 1);
    bed.clock -= 100 * HOUR;
    await busy(bed, 52);
    expect(reads(bed, "ben", ids)).toEqual([]);
  });
});

describe("what someone lost", () => {
  /** A bed in which ben has lost a record of each object, as a page showed, and it is not placed. */
  async function lost(bed: Bed, objects: string[]) {
    bed.store.setObjects(objects);
    const ids = objects.map((o) => bed.record(o, { Name: "a" }, "anna", "ben"));
    bed.clock += MINUTE;
    await bed.tick();
    const slot = bed.slotOf("ben");
    for (const o of objects) {
      bed.store.page(slot, o, {}, []);
      bed.store.progress.lose(o);
    }
    bed.log.length = bed.sf.requests.length = 0;
    return ids;
  }

  it("is taken from them though no call is left", async () => {
    const bed = setup("anna", "ben");
    const ids = await lost(bed, things(bed, 3));
    bed.sf.usage.limit = 10;
    bed.store.schedule.sawUsage("c-anna", { used: 0, limit: 10 });
    await bed.tick(QUARTER);
    expect(bed.sf.requests).toEqual([]);
    for (const id of ids) expect(bed.reads("ben", id)).toEqual([]);
    expectSound(bed);
  });

  it("is taken from them while no connection may be used", async () => {
    const bed = setup("anna", "ben");
    const ids = await lost(bed, things(bed, 3));
    bed.refusal = new PearError(403, "NotAuthorized");
    await bed.tick(QUARTER);
    for (const id of ids) expect(bed.reads("ben", id)).toEqual([]);
  });

  it("goes before what others gain, in all objects", async () => {
    const bed = setup("anna", "ben", "cat");
    const objects = things(bed, 4);
    const ids = await lost(bed, objects);
    // Someone else is to read a new one of the first, which takes a fetch.
    const more = bed.record(objects[0]!, { Name: "new" }, "cat");
    for (const id of ids) bed.share(id, "ben", false);
    bed.clock += MINUTE;
    await bed.tick(HOUR);
    const first = bed.log.indexOf("pear.putRecords");
    expect(first).toBeGreaterThan(0);
    // From then on pear is given the fewer readers, by messages of their own.
    const taken = bed.log.slice(0, first).filter((w) => w === "store.setReaders");
    expect(taken.length).toBeGreaterThanOrEqual(4);
    for (const id of ids) expect(bed.reads("ben", id)).toEqual([]);
    expect(bed.reads("cat", more)).toHaveLength(1);
  });

  it("is done in the next tick when the time is over, by turn", async () => {
    const bed = setup("anna", "ben");
    const objects = things(bed, 6);
    // Two records each, so that losing one is a deletion.
    bed.store.setObjects(objects);
    const pairs = objects.map((o) =>
      ["a", "b"].map((Name) => bed.record(o, { Name }, "anna", "ben")),
    );
    bed.clock += MINUTE;
    await bed.tick();
    const slot = bed.slotOf("ben");
    objects.forEach((o, i) => {
      const [, kept] = pairs[i]!;
      bed.store.page(slot, o, {}, [{ id: kept!, stamp: bed.sf.stampOf(kept!) }]);
      bed.store.progress.lose(o);
    });
    // Each deletion takes 90 s, so a tick has time for three.
    bed.before = (what) => {
      if (what === "pear.deleteRecords") bed.clock += 90 * SECOND;
    };
    const left = () => pairs.filter(([id]) => bed.reads("ben", id!).length > 0).length;
    await alone(bed, TICK, 5 * MINUTE);
    expect(left()).toBeGreaterThan(0);
    const before = left();
    await alone(bed, next(bed));
    expect(left()).toBeLessThan(before);
    for (let n = 0; left() > 0 && n < 5; n++) await alone(bed, next(bed));
    expect(left()).toBe(0);
  });

  it("does not wait for an object whose deletions take all the time, and fail", async () => {
    const bed = setup("anna", "ben");
    const objects = things(bed, 3);
    bed.store.setObjects(objects);
    const pairs = objects.map((o) =>
      ["a", "b"].map((Name) => bed.record(o, { Name }, "anna", "ben")),
    );
    bed.clock += MINUTE;
    await bed.tick();
    const slot = bed.slotOf("ben");
    objects.forEach((o, i) => {
      const [, kept] = pairs[i]!;
      bed.store.page(slot, o, {}, [{ id: kept!, stamp: bed.sf.stampOf(kept!) }]);
      bed.store.progress.lose(o);
    });
    const of = new Set(bed.store.spaces(objects[0]).map((s) => bed.uri(s.key)));
    bed.before = (what, [space]) => {
      if (what !== "pear.deleteRecords" || !of.has(String(space))) return;
      bed.clock += 5 * MINUTE;
      throw new PearError(500, "InternalServerError");
    };
    for (let n = 0; n < 3; n++) await alone(bed, TICK, MINUTE);
    expect(pairs.map(([id]) => bed.reads("ben", id!).length)).toEqual([1, 0, 0]);
  });

  it("is applied when a crash left it unapplied", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 3, "anna", "ben");
    await bed.tick();
    bed.shared("anna");
    bed.crashAfter = (what) => what === "store.syncLinks";
    await alone(bed);
    bed.revive();
    bed.h.queues.access.length = 0;
    expect(reads(bed, "ben", ids)).toEqual([0, 1, 2]);
    // Another tick seems to run still: what is stored is given to pear all the same.
    await alone(bed, TICK, MINUTE);
    expect(reads(bed, "ben", ids)).toEqual([]);
    expect(reads(bed, "anna", ids)).toEqual([0, 1, 2]);
  });

  it("applies readers a crash left unapplied", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 3, "anna", "ben");
    bed.crashAfter = (what) => what === "store.setReaders";
    await alone(bed);
    bed.revive();
    bed.h.queues.access.length = bed.h.queues.content.length = 0;
    expect(reads(bed, "ben", ids)).toEqual([]);
    await bed.tick(10 * MINUTE);
    expect(reads(bed, "ben", ids)).toEqual([0, 1, 2]);
  });
});

describe("an admin who lost the role", () => {
  it("changes nothing when the admin lost the role, and goes on once another authorizes", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 3, "anna", "ben");
    await bed.tick();
    bed.share(ids[0]!, "ben", false);
    bed.refusal = new PearError(403, "NotAuthorized");
    bed.log.length = 0;
    for (let n = 0; n < 60; n++) expect(await bed.tick(HOUR)).toBeUndefined();
    expect(bed.log.filter((w) => /^pear\.(put|delete|create)/.test(w))).toEqual([]);
    expect(reads(bed, "ben", ids)).toEqual([0, 1, 2]);
    expect(await status(bed.remote)).toMatchObject({ paused: "notAuthorized" });
    bed.refusal = undefined;
    await bed.tick(QUARTER);
    expect(reads(bed, "ben", ids)).toEqual([1, 2]);
    expect((await status(bed.remote)).paused).toBeUndefined();
  });
});

describe("the objects", () => {
  it("do not wait for one that fails every time, whose error shows until it works", async () => {
    const bed = setup("anna");
    const objects = things(bed, 4);
    bed.store.setObjects(objects);
    // Alone in its space, and pear refuses it.
    const ids = objects.map((o) => bed.record(o, { Name: "a" }, "anna"));
    bed.before = (what, [, puts]) => {
      const some = what === "pear.putRecords" ? (puts as { rkey: string }[]) : [];
      if (some.some((p) => p.rkey === ids[0])) throw new PearError(400, "InvalidRequest");
    };
    const errors = async () =>
      (await status(bed.remote)).objects.filter((o) => o.error).map((o) => [o.name, o.error]);
    for (let n = 0; n < 3; n++) {
      expect(await bed.tick(QUARTER)).toBeUndefined();
      expect(reads(bed, "anna", ids)).toEqual([1, 2, 3]);
      expect(await errors()).toEqual([[objects[0], "InvalidRequest"]]);
    }
    bed.before = () => {};
    await hours(bed, 25);
    expect(reads(bed, "anna", ids)).toEqual([0, 1, 2, 3]);
    expect(await errors()).toEqual([]);
  });

  it("take turns when there is no time for all", async () => {
    const bed = setup("anna");
    const objects = things(bed, 6);
    bed.store.setObjects(objects);
    for (const o of objects) bed.record(o, { Name: "a" }, "anna");
    bed.clock += MINUTE;
    await bed.tick();
    // The object records of all are to be written again, and each takes a minute.
    for (const s of bed.store.schemaSpaces()) bed.store.setHolds(s.id, "");
    const written: string[] = [];
    bed.before = (what, [, puts]) => {
      if (what !== "pear.putRecords") return;
      bed.clock += 50 * SECOND;
      written.push(...(puts as { rkey: string }[]).map((p) => p.rkey));
    };
    await alone(bed, TICK, 5 * MINUTE);
    expect(written.length).toBeLessThan(6);
    for (let n = 0; written.length < 6 && n < 6; n++) await alone(bed, next(bed));
    expect(new Set(written)).toEqual(new Set(objects));
  });

  it("do not wait for one whose object record takes all the time, and fails", async () => {
    const bed = setup("anna");
    const objects = things(bed, 3);
    bed.store.setObjects(objects);
    for (const o of objects) bed.record(o, { Name: "a" }, "anna");
    bed.clock += MINUTE;
    await bed.tick();
    for (const s of bed.store.schemaSpaces()) bed.store.setHolds(s.id, "");
    // The one whose turn it is.
    const [slow] = bed.store.schedule.inTurn("rest").objects;
    const errors = async () =>
      (await status(bed.remote)).objects.filter((o) => o.error).map((o) => [o.name, o.error]);
    const written = new Set<string>();
    bed.before = (what, [, puts]) => {
      if (what !== "pear.putRecords") return;
      const [{ rkey }] = puts as [{ rkey: string }];
      if (rkey !== slow) return void written.add(rkey);
      bed.clock += 5 * MINUTE;
      throw new PearError(400, "InvalidRequest");
    };
    await alone(bed, TICK, MINUTE);
    expect(await errors()).toEqual([[slow, "InvalidRequest"]]);
    for (let n = 0; n < 2; n++) await alone(bed, TICK, MINUTE);
    expect([...written].sort()).toEqual(objects.filter((o) => o !== slow));
    bed.before = () => {};
    for (let n = 0; n < 2; n++) await alone(bed, TICK, MINUTE);
    expect(await errors()).toEqual([]);
  });

  it("do not wait for one that has work for a whole tick, every tick", async () => {
    const bed = setup("anna");
    const objects = things(bed, 3);
    bed.store.setObjects(objects);
    for (const o of objects) bed.record(o, { Name: "a" }, "anna");
    bed.clock += MINUTE;
    await bed.tick();
    // The one whose turn it is.
    const [slow] = bed.store.schedule.inTurn("rest").objects;
    const spaces = bed.store.schemaSpaces();
    for (const s of spaces) bed.store.setHolds(s.id, "");
    const written = new Set<string>();
    bed.before = (what, [, puts]) => {
      if (what !== "pear.putRecords") return;
      const [{ rkey }] = puts as [{ rkey: string }];
      written.add(rkey);
      if (rkey === slow) bed.clock += 5 * MINUTE;
    };
    for (let n = 0; n < 3; n++) {
      for (const s of spaces) if (s.object === slow) bed.store.setHolds(s.id, "");
      await alone(bed, TICK, MINUTE);
    }
    expect([...written].sort()).toEqual(objects);
  });

  it("no longer chosen are removed by later ticks", async () => {
    const bed = setup("anna");
    const ids = records(bed, 3, "anna");
    const account = bed.record("Account", { Name: "a" }, "anna");
    bed.store.setObjects([OPP, "Account"]);
    await bed.tick();
    const run = await runFor(bed.options, bed.h.context("content"));
    await chooseObjects(run, ["Account"]);
    await bed.tick(5 * MINUTE);
    expect(reads(bed, "anna", ids)).toEqual([]);
    expect(bed.reads("anna", account)).toHaveLength(1);
    expect(bed.copies().filter((c) => c.rkey === OPP || ids.includes(c.rkey))).toEqual([]);
    expect(bed.store.spaces(OPP)).toEqual([]);
    expect(bed.sql.exec("SELECT 1 FROM sf_records WHERE object = ?", OPP)).toEqual([]);
  });
});

describe("the readers that pear has", () => {
  it("are given to it again once a day, spread over the ticks", async () => {
    const bed = setup("anna", "ben");
    const objects = things(bed, 6);
    bed.store.setObjects(objects);
    for (const o of objects) bed.record(o, { Name: "a" }, "anna", "ben");
    bed.clock += MINUTE;
    await bed.tick();
    await hours(bed, 24);
    // An old request reached pear late.
    const keys = [...bed.store.spaces(), ...bed.store.schemaSpaces()].map((s) => s.key);
    expect(keys).toHaveLength(12);
    bed.users("eve");
    for (const key of keys) bed.h.pear.spaces.get(bed.uri(key) as never)!.members.add(did("eve"));
    const wrong = () =>
      keys.filter((key) => bed.h.pear.effectiveReaders(bed.uri(key) as never).includes(did("eve")));
    const seen: number[] = [];
    await hours(bed, 25, () => void seen.push(wrong().length));
    expect(seen.at(-1)).toBe(0);
    // One in two hours, not all at once.
    const steps = seen.map((n, i) => (i ? seen[i - 1]! : 12) - n);
    expect(Math.max(...steps)).toBe(1);
    expectSound(bed);
  }, 30_000);

  it("are not all given again at once when the clock goes back", async () => {
    const bed = setup("anna");
    const objects = things(bed, 10);
    bed.store.setObjects(objects);
    for (const o of objects) bed.record(o, { Name: "a" }, "anna");
    bed.clock += MINUTE;
    await bed.tick();
    await bed.tick(MINUTE);
    const { schedule } = bed.store;
    schedule.applyAgain();
    bed.clock -= 100 * HOUR;
    expect(schedule.applyAgain()).toEqual([]);
    // And they go on from there.
    bed.clock += 12 * HOUR;
    expect(schedule.applyAgain().length).toBeGreaterThan(5);
  });
});

/** Answers counts by what `count` says for a member and object; undefined: as the fake does. */
type Counts = (name: string, object: string) => number | { status: number; code: string } | undefined;
function counting(bed: Bed, count: Counts) {
  through(bed, (name, send) => async (path, init) => {
    const res = await send(path, init);
    const asked = init?.body ? JSON.parse(String(init.body)).compositeRequest : undefined;
    if (!asked) return res;
    const answer = (await res.json()) as { compositeResponse: Record<string, unknown>[] };
    asked.forEach((part: { url: string }, i: number) => {
      const soql = decodeURIComponent(part.url);
      const [, object] = /SELECT COUNT\(\) FROM (\w+)/.exec(soql) ?? [];
      const n = object && count(name, object);
      if (n === undefined || n === "") return;
      const own = answer.compositeResponse[i]!;
      if (typeof n === "number") {
        own.body = { totalSize: n, done: true, records: [] };
        own.httpStatusCode = 200;
      } else {
        own.body = [{ errorCode: n.code, message: "by the test" }];
        own.httpStatusCode = n.status;
      }
    });
    return new Response(JSON.stringify(answer), { status: res.status, headers: res.headers });
  });
}
const choose = async (bed: Bed, names: string[]) =>
  chooseObjects(await runFor(bed.options, bed.h.context("content")), names);
const refusal = async (bed: Bed, names: string[]) => {
  const err = await choose(bed, names).then(
    () => undefined,
    (e: unknown) => e,
  );
  expect(err).toBeInstanceOf(ChoiceRefused);
  return err as ChoiceRefused;
};

describe("an idle tick", () => {
  /** What it asks of the records' table, from its second one on. */
  async function asked(n: number, change: (bed: Bed) => Promise<void> | void) {
    const bed = setup("anna", "ben");
    bed.store.setObjects([OPP, "User"]);
    records(bed, n, "anna", "ben");
    await bed.tick();
    await change(bed);
    for (let i = 0; i < 3; i++) await bed.tick(MINUTE);
    const { exec } = bed.sql;
    const seen: string[] = [];
    bed.sql.exec = ((q: string, ...params: never[]) => {
      seen.push(q.replace(/\s+/g, " ").trim());
      return exec.call(bed.sql, q, ...params);
    }) as typeof exec;
    await bed.tick(MINUTE);
    return { bed, seen };
  }
  /** But for those that seek the ones to be checked, and there are none. */
  const ofRecords = (seen: string[]) =>
    seen.filter((q) => /sf_records|sf_people/.test(q) && !/flags <> 0 AND flags >= 2/.test(q));

  it("reads no records when all is done", async () => {
    const { bed, seen } = await asked(20, () => {});
    expect(bed.store.owedPlacings()).toEqual([]);
    expect(ofRecords(seen)).toEqual([]);
  });

  it("reads no records while a first load waits for calls", async () => {
    const { bed, seen } = await asked(40, (b) => {
      // As if all were to be written again, and no call were left.
      b.store.schedule.sawUsage("c-anna", { used: 0, limit: 10 });
      b.sql.exec("UPDATE sf_records SET copies = copies || '*', flags = 1 WHERE copies <> ''");
      b.store.beginPlacing(OPP, true);
    });
    expect(bed.store.owedPlacings()).toEqual([OPP]);
    expect(ofRecords(seen)).toEqual([]);
  });

  it("still takes at once what someone loses then, and lets in who needs no copy", async () => {
    const { bed } = await asked(40, (b) => {
      b.store.schedule.sawUsage("c-anna", { used: 0, limit: 10 });
      b.sql.exec("UPDATE sf_records SET copies = copies || '*', flags = 1 WHERE copies <> ''");
      b.store.beginPlacing(OPP, true);
    });
    const [first] = bed.store.spaces(OPP);
    expect(first!.records).toBe(40);
    const slot = bed.slotOf("ben");
    bed.store.page(slot, OPP, {}, []);
    bed.store.progress.lose(OPP);
    await bed.tick(MINUTE);
    const left = bed.copies().filter((c) => c.value.Amount !== undefined);
    expect(left.filter((c) => c.readers.includes(did("ben")))).toEqual([]);
    expect(left.filter((c) => c.readers.includes(did("anna")))).toHaveLength(40);
  });

  it("counts the spaces no more than each quarter of an hour", async () => {
    const { seen } = await asked(6, () => {});
    expect(seen.filter((q) => /COUNT.* FROM sf_spaces/.test(q))).toEqual([]);
  });

  it("goes through an object again after any change that a placement goes by", async () => {
    const { bed } = await asked(6, () => {});
    const { store, sql } = bed;
    const changes = [
      `INSERT INTO sf_records (object, id, stamp, listed, target, asked, copies, flags)
       VALUES ('${OPP}', 'x', '', '', '', '', '', 1)`,
      ...["stamp = 'x'", "target = 'x'", "copies = 'x'", "flags = 2"].map(
        (set) => `UPDATE sf_records SET ${set}`,
      ),
      `INSERT INTO sf_spaces (id, key, object, view, schema) VALUES (999, 'x', '${OPP}', '', 0)`,
      ...["view = 'x'", "readers = 'x'", "records = records + 1", "version = version + 1"].map(
        (set) => `UPDATE sf_spaces SET ${set}`,
      ),
      ...["applied = applied + 1", "given = NULL", "missing = 1"].map(
        (set) => `UPDATE sf_spaces SET ${set}`,
      ),
      `INSERT INTO sf_slot_views (object, slot, hash) VALUES ('${OPP}', 9, 'x')`,
      "UPDATE sf_slot_views SET hash = NULL",
      "DELETE FROM sf_slot_views",
    ];
    const pass = () => {
      store.beginPass(OPP);
      store.endPass(OPP, "nothing");
      expect(store.passed(OPP)).toBe("nothing");
    };
    pass();
    // Only seen again: the next listing's end takes it over.
    sql.exec("UPDATE sf_records SET listed = 'x'");
    expect(store.passed(OPP)).toBe("nothing");
    for (const change of changes) {
      pass();
      sql.exec(change);
      expect(store.passed(OPP), change).toBeUndefined();
    }
    pass();
    store.forgetObject(OPP);
    expect(store.passed(OPP)).toBeUndefined();
  });

  it("goes through no spaces to find those that wait for something", async () => {
    const { bed, seen } = await asked(6, () => {});
    const scans = [...new Set(seen)]
      .filter((q) => /^SELECT/.test(q) && /sf_spaces/.test(q))
      .filter((q) => {
        const holes = Array.from({ length: (q.match(/\?/g) ?? []).length }, () => "[]");
        const plan = bed.sql.exec<{ detail: string }>(`EXPLAIN QUERY PLAN ${q}`, ...holes);
        return plan.some(({ detail }) => /^SCAN (sf_spaces|s)\b(?!.*USING.*INDEX)/.test(detail));
      });
    expect(scans).toEqual([]);
  });
});

describe("a choice of objects", () => {
  const many = (n: number) => Array.from({ length: n }, (_, i) => `m${i}`);
  /** A bed in which these connections are known. */
  const known = (names: string[], limit = 200_000) => {
    const bed = setup(...names);
    bed.sf.usage.limit = limit;
    bed.connect(...names);
    bed.calm();
    return bed;
  };

  it("estimates 1.9 hours for 100 connections, 200,000 records and 200,000 calls a day", async () => {
    const bed = known(many(100));
    const names = things(bed, 20);
    counting(bed, () => 10_000);
    const { hours: took, counts } = await choose(bed, names);
    expect(took).toBeCloseTo(1.92, 2);
    expect(counts).toEqual(Object.fromEntries(names.map((n) => [n, 10_000])));
    expect(bed.store.objects()).toEqual(names);
    // Of no more than five connections.
    expect(new Set(bed.sf.requests.map((r) => r.user)).size).toBe(5);
    expect(bed.sf.requests).toHaveLength(20);
  });

  it("refuses objects whose rounds would take over 12 hours, and keeps the last choice", async () => {
    const bed = known(many(100));
    const names = things(bed, 20);
    counting(bed, () => 100_000);
    const before = JSON.stringify(bed.sql.exec("SELECT * FROM sf_listings"));
    const err = await refusal(bed, names);
    expect(err.estimate!.hours).toBeCloseTo((204 * 100) / 1250, 2);
    expect(bed.store.objects()).toEqual([OPP]);
    expect(JSON.stringify(bed.sql.exec("SELECT * FROM sf_listings"))).toBe(before);
  });

  it("refuses an object too large to count", async () => {
    const bed = known(["anna", "ben"]);
    const [small, large] = things(bed, 2);
    // Too large for anna, who sees all of it; ben sees ten.
    counting(bed, (name, object) => {
      if (object === small) return 10;
      return name === "anna" ? { status: 400, code: "QUERY_TIMEOUT" } : 10;
    });
    const err = await refusal(bed, [small!, large!]);
    expect(err.objects).toEqual([large]);
    expect(err.message).toContain(large);
    expect(err.message).not.toContain(small);
    expect(bed.store.objects()).toEqual([OPP]);
    expect(await choose(bed, [small!])).toMatchObject({ counts: { [small!]: 10 } });
  });

  it("goes by the most that anyone sees, and asks those who see the most", async () => {
    const names = many(8);
    const bed = known(names);
    const [one] = things(bed, 1);
    // Only the last listed much so far.
    bed.sql.exec("UPDATE sf_listings SET reach = 1000 * slot");
    counting(bed, (name) => (name === "m7" ? 50_000 : 10));
    expect((await choose(bed, [one!])).counts).toEqual({ [one!]: 50_000 });
  });

  it("counts through others when one cannot be asked, and not at all when nobody can", async () => {
    const bed = known(["anna", "ben"]);
    const [one] = things(bed, 1);
    counting(bed, () => 10);
    bed.trouble.set("anna", LIMIT);
    expect((await choose(bed, [one!])).counts).toEqual({ [one!]: 10 });
    bed.trouble.set("ben", LIMIT);
    await expect(choose(bed, ["Account"])).rejects.toThrow();
    expect(bed.store.objects()).toEqual([one]);
  });

  it("takes an object that nobody sees for empty, and refuses those not offered", async () => {
    const bed = known(["anna"]);
    bed.sf.hideObject("Quote", bed.user("anna"));
    expect((await choose(bed, ["Account", "Quote"])).counts).toEqual({ Account: 0, Quote: 0 });
    expect((await refusal(bed, ["Account", "FeedItem"])).objects).toEqual(["FeedItem"]);
    expect((await refusal(bed, ["Account", "x' OR"])).objects).toEqual(["x' OR"]);
    expect(bed.store.objects()).toEqual(["Account", "Quote"]);
  });

  it("tells the first round how long each takes, so that it begins with the longest", async () => {
    const bed = known(["anna"]);
    const names = things(bed, 3);
    for (let i = 0; i < 9; i++) bed.record(names[2]!, { Name: "a" }, "anna");
    await choose(bed, names);
    const [turn] = await (async () => {
      bed.store.progress.beginRound();
      for (const t of bed.store.progress.nextTurns(1)) {
        for (const o of "ask" in t ? t.ask! : []) {
          const view = { hash: "x", fields: ["Id", "SystemModstamp"], dropped: [] };
          const fields = view.fields.map((name) => ({ name, type: "string" }));
          bed.store.progress.described(t.slot, o, view, { name: o, fields } as never);
        }
      }
      return bed.store.progress.nextTurns(1);
    })();
    expect(turn).toMatchObject({ list: [names[2], names[0], names[1]].map((object) => ({ object })) });
  });

  /** All calls of the day are made. */
  function short(names: string[]) {
    const bed = known(["anna"], 500);
    bed.store.setObjects(names);
    bed.store.schedule.sawUsage("c-anna", { used: 0, limit: 500 });
    for (let i = 0; i < 100; i++) bed.store.schedule.callSent("round", "c-anna");
    bed.sf.requests.length = 0;
    return bed;
  }

  it("may use 50 calls a day beyond the share, and is refused when those are used up", async () => {
    const bed = short([OPP]);
    for (let i = 0; i < 50; i++) await choose(bed, [i % 2 ? "Contact" : "Account"]);
    expect(bed.sf.requests).toHaveLength(50);
    expect(bed.store.objects()).toEqual(["Contact"]);
    await expect(choose(bed, ["Account"])).rejects.toThrow();
    expect(bed.sf.requests).toHaveLength(50);
    expect(bed.store.objects()).toEqual(["Contact"]);
    // They take none from rounds and polls, nor from the next day.
    expect(bed.store.schedule.calls().day.round).toBe(100);
    bed.clock += DAY + HOUR;
    await choose(bed, ["Account"]);
  });

  it("asks nothing while the org has used 90% of its calls", async () => {
    const bed = short([OPP]);
    bed.store.schedule.sawUsage("c-anna", { used: 450, limit: 500 });
    bed.clock += HOUR;
    await expect(choose(bed, ["Account"])).rejects.toThrow();
    expect(bed.sf.requests).toEqual([]);
  });

  it("of fewer objects, or the same, needs no calls", async () => {
    const bed = short([OPP, "Account", "Contact"]);
    bed.store.schedule.sawUsage("c-anna", { used: 499, limit: 500 });
    await choose(bed, ["Contact", OPP, "Account"]);
    expect(await choose(bed, [OPP, "Account"])).toEqual({ counts: {} });
    expect(bed.store.objects()).toEqual([OPP, "Account"]);
    await expect(choose(bed, [OPP, "Contact"])).rejects.toThrow();
    // Also one that nobody may choose any more.
    bed.store.schedule.saveList([
      { name: OPP, label: "x", custom: false, queryable: false },
      { name: "Account", label: "x", custom: false, queryable: true },
    ]);
    bed.sql.exec("UPDATE sf_listings SET state = 'done', reach = 0 WHERE object = ?", OPP);
    const { hours: took, counts } = await choose(bed, [OPP]);
    expect(took).toBeCloseTo(1 / 3.125, 2);
    expect(counts).toEqual({ Opportunity: 0 });
    expect(await choose(bed, [])).toEqual({ hours: 0, counts: {} });
    expect(bed.store.objects()).toEqual([]);
    expect(bed.sf.requests).toEqual([]);
  });
});

describe("a choice while others change it", () => {
  /** Anna's connection is known, and OPP is chosen; while records are counted, `meanwhile` runs. */
  function during(meanwhile: (bed: Bed) => void) {
    const bed = setup("anna");
    bed.connect("anna");
    bed.calm();
    let isFirst = true;
    counting(bed, () => {
      if (isFirst) meanwhile(bed);
      isFirst = false;
      return 10;
    });
    return bed;
  }

  it("does not undo what another chose while it counted", async () => {
    const bed = during((b) => b.store.setObjects([OPP, "Asset"]));
    expect((await refusal(bed, [OPP, "Lead"])).reason).toBe("changed");
    expect(bed.store.objects()).toEqual([OPP, "Asset"]);
    expect(bed.store.schedule.counts()).toEqual({});
  });

  it("does not land on an org picked while it counted", async () => {
    const other = "00D000000000009AAA";
    const bed = during((b) => b.store.setOrg(other));
    expect((await refusal(bed, [OPP, "Lead"])).reason).toBe("changed");
    expect([bed.store.org(), bed.store.objects()]).toEqual([other, []]);
  });

  it("goes by what the caller saw, and then asks nothing", async () => {
    const bed = during(() => {});
    bed.sf.requests.length = 0;
    const run = await runFor(bed.options, bed.h.context("content"));
    const org = bed.store.org()!;
    for (const seen of [
      { org, objects: [OPP, "Case"] },
      { org: "00D000000000009AAA", objects: [OPP] },
    ]) {
      const err = await chooseObjects(run, ["Lead"], seen).catch((e: unknown) => e);
      expect(err).toMatchObject({ reason: "changed" });
    }
    expect(bed.sf.requests).toEqual([]);
    await chooseObjects(run, ["Lead"], { org, objects: [OPP] });
    expect(bed.store.objects()).toEqual(["Lead"]);
  });

  it("has no estimate for an object that was not listed to its end", async () => {
    const bed = setup("anna", "ben");
    bed.connect("anna", "ben");
    bed.calm();
    bed.store.schedule.sawUsage("c-anna", { used: 0, limit: 100_000 });
    bed.store.setObjects([OPP, "Account", "Lead"]);
    const set = (object: string, slot: string, to: string) =>
      bed.sql.exec(
        `UPDATE sf_listings SET ${to} WHERE object = ? AND slot = ?`,
        object,
        bed.slotOf(slot),
      );
    for (const object of [OPP, "Account"]) {
      set(object, "anna", "state = 'done', reach = 4000");
      set(object, "ben", "state = 'list', reach = NULL, counted = 2000");
    }
    // Ben may see far more than anna.
    expect(await choose(bed, [OPP, "Account"])).toEqual({ counts: {} });
    set(OPP, "ben", "state = 'done', reach = 5000");
    const { hours: took, counts } = await choose(bed, [OPP]);
    expect(took).toBeGreaterThan(0);
    expect(counts).toEqual({ [OPP]: 5000 });
  });
});

describe("before any object is chosen", () => {
  it("no round and no poll begins, and the first one does as soon as some are", async () => {
    const bed = setup("anna");
    const ids = records(bed, 3, "anna");
    bed.store.setObjects([]);
    await bed.tick();
    await bed.tick(2 * HOUR);
    expect(bed.store.progress.round()).toBeUndefined();
    expect(bed.store.edits.lastPoll()).toBeUndefined();
    expect(content(bed)).toEqual([]);
    // It read which objects there are.
    expect(bed.store.schedule.list().length).toBeGreaterThan(0);
    await choose(bed, [OPP]);
    await bed.tick(MINUTE);
    expect(reads(bed, "anna", ids)).toEqual([0, 1, 2]);
    expectSound(bed);
  });

  it("the records of the org before go, and its choice does not come back", async () => {
    const bed = setup("anna");
    const ids = records(bed, 3, "anna");
    await bed.tick();
    expect(reads(bed, "anna", ids)).toHaveLength(3);
    bed.store.pickOrg("00D000000000009AAA", bed.sf.org.id);
    await bed.tick(MINUTE);
    expect(reads(bed, "anna", ids)).toEqual([]);
    expect(bed.store.spaces(OPP)).toEqual([]);
    expect(bed.store.progress.round()).toBeUndefined();
  });
});

it("a list of objects that was read of the org before is not kept", async () => {
  const bed = setup("anna", "ben");
  const other = new FakeSalesforce({ org: { id: "00D000000000009AAA", name: "Other" } });
  other.addUser({ name: "ben", email: "ben@example.com" });
  other.addObject({ name: "OnlyOther__c", fields: [{ name: "Name", type: "string" }] });
  bed.sf.addObject({ name: "OnlyHere__c", fields: [{ name: "Name", type: "string" }] });
  bed.elsewhere.set("ben", other);
  let isFirst = true;
  bed.before = (what) => {
    if (what !== "store.saveList" || !isFirst) return;
    isFirst = false;
    bed.store.setOrg(other.org.id);
  };
  await bed.tick();
  const custom = () => bed.store.schedule.list().filter((o) => o.custom).map((o) => o.name);
  expect(isFirst).toBe(false);
  expect(custom()).toEqual([]);
  await bed.tick(MINUTE);
  expect(custom()).toEqual(["OnlyOther__c"]);
});

describe("a tick that fetched much", () => {
  it("stops, queues the next one, and has taken what was lost", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 60, "anna", "ben");
    await bed.tick();
    for (const id of ids) bed.sf.edit(id, { Name: "x".repeat(1000) });
    bed.share(ids[0]!, "ben", false);
    bed.limits.batch = 5;
    bed.limits.read = 12_000;
    let body: SalesforceBody | undefined = TICK;
    let ticks = 0;
    bed.clock += HOUR;
    for (; body && ticks < 50; ticks++) {
      const from = bed.sf.requests.length;
      expect(await alone(bed, body, SECOND)).toBeUndefined();
      const fetches = bed.sf.requests.slice(from).flatMap((r) => r.soql).length;
      expect(fetches).toBeLessThan(150);
      body = bed.h.queues.content.shift()?.body as SalesforceBody | undefined;
    }
    // 60 records of over 1,000 characters, and a tick is over once it read 12,000.
    expect(ticks).toBeGreaterThanOrEqual(5);
    expect(ticks).toBeLessThan(20);
    expect(reads(bed, "ben", ids)).not.toContain(0);
    expect(bed.reads("anna", ids[1]!)[0]!.Name).toHaveLength(1000);
    expectSound(bed);
  });
});

describe("a tick in which edits fetch much", () => {
  it("leaves half of what it may read to the round, and the rest to the next ones", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 200, "anna", "ben");
    await bed.tick();
    bed.share(ids[0]!, "ben", false);
    bed.clock += HOUR - MINUTE;
    for (const id of ids.slice(1)) bed.sf.edit(id, { Name: "x".repeat(1000) });
    bed.sf.pageSize = 50;
    bed.limits.batch = 5;
    bed.limits.read = 30_000;
    bed.sf.requests.length = 0;
    expect(await alone(bed, TICK, MINUTE)).toBeUndefined();
    const seen = bed.sf.requests.map((r) => {
      const [q] = r.soql;
      if (!q) return JSON.stringify(r.body ?? "").includes('"ids"') ? "fetch" : "other";
      return isPoll(q) ? "poll" : isPage(q) ? "page" : "other";
    });
    expect(seen).toContain("poll");
    expect(seen).toContain("page");
    // Five records of over 1,000 characters each: three calls are half of 30,000.
    const before = seen.slice(0, seen.indexOf("page")).filter((what) => what === "fetch");
    expect(before.length).toBeGreaterThan(0);
    expect(before.length).toBeLessThanOrEqual(3);
    for (let i = 0; i < 40 && bed.h.queues.content.length > 0; i++) await alone(bed, next(bed));
    expect(bed.h.queues.content).toEqual([]);
    expect(bed.reads("ben", ids[1]!)[0]!.Name).toHaveLength(1000);
    expect(bed.reads("anna", ids[199]!)[0]!.Name).toHaveLength(1000);
    expect(reads(bed, "ben", ids.slice(0, 1))).toEqual([]);
    expectSound(bed);
  });
});

describe("a load of records", () => {
  /** What the page is told after each tick, every five minutes. */
  async function watch(bed: Bed, n: number, each: (i: number) => void = () => {}) {
    const seen: SalesforceStatus[] = [];
    for (let i = 0; i < n * 12; i++) {
      each(i);
      expect(await bed.tick(5 * MINUTE)).toBeUndefined();
      seen.push(await status(bed.remote));
    }
    return seen;
  }
  const isUnplaced = (bed: Bed) =>
    bed.sql.exec("SELECT 1 FROM sf_records WHERE copies = '' LIMIT 1").length > 0;

  it("is told from rounds that are only slow, also when objects are added later", { timeout: 60_000 }, async () => {
    const bed = setup("anna", "ben");
    const [one, two] = things(bed, 2);
    const make = (object: string, n: number) => {
      for (let i = 0; i < n; i++) bed.record(object, { Name: `${i}` }, "anna", "ben");
    };
    make(one!, 60);
    make(two!, 400);
    bed.sf.pageSize = 10;
    bed.limits.batch = 5;
    bed.sf.usage.limit = 1000;
    bed.store.setObjects([one!]);
    bed.clock += 10 * MINUTE;
    const first = await watch(bed, 24);
    expect(first[0]).toMatchObject({ isLoading: true, round: { loads: true } });
    expect(first.at(-1)).toMatchObject({ isLoading: false, round: { loads: false } });
    expect(first.at(-1)!.round!.tookMs).toBeGreaterThan(0);

    bed.store.setObjects([one!, two!]);
    expect((await status(bed.remote)).isLoading).toBe(true);
    let last = 0;
    const seen = await watch(bed, 120, (i) => {
      if (isUnplaced(bed)) last = i;
    });
    expect(last).toBeGreaterThan(12);
    // While some are in no space yet, and for the round in which the last ones came.
    expect(seen.slice(0, last).map((s) => s.isLoading)).not.toContain(false);
    const end = seen.findIndex((s) => !s.isLoading);
    const started = seen[end]!.round!.startedAt;
    const same = seen.slice(end).filter((s) => s.round!.startedAt === started);
    expect(same.map((s) => [s.round!.loads, s.round!.tookMs]))
      .toEqual(same.map(() => [true, undefined]));
    expect(seen.at(-1)).toMatchObject({ isLoading: false, round: { loads: false } });
    // Once all is loaded, how long they take is told, however long that is.
    expect(seen.at(-1)!.round!.tookMs).toBeGreaterThan(12 * HOUR);
  });

  it("is not a trickle of edits and new records", { timeout: 60_000 }, async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 60, "anna", "ben");
    await watch(bed, 3);
    const seen = await watch(bed, 24, (i) => {
      bed.sf.edit(ids[i % ids.length]!, { Amount: i });
      if (i % 6 === 0) bed.record(OPP, { Name: `new ${i}` }, "anna", "ben");
    });
    expect(seen.filter((s) => s.isLoading || s.round!.loads)).toEqual([]);
    expect(seen.every((s) => s.round!.tookMs !== undefined)).toBe(true);
  });

  it("is what a member brings who sees far more than all others", async () => {
    const bed = setup("anna", "ben");
    records(bed, 3, "anna");
    bed.shared("anna");
    await watch(bed, 3);
    records(bed, 1200, "ben");
    bed.shared("anna", "ben");
    bed.sf.pageSize = 500;
    bed.sf.usage.limit = 1500;
    bed.limits.batch = 20;
    const seen = await watch(bed, 6);
    expect(seen.some((s) => s.isLoading)).toBe(true);
  });

  it("is over once a round found that nobody sees the object", async () => {
    const bed = setup("anna");
    records(bed, 3, "anna");
    bed.sf.hideObject("Quote", bed.user("anna"));
    bed.store.setObjects([OPP, "Quote"]);
    expect((await watch(bed, 3)).at(-1)).toMatchObject({ isLoading: false });
  });
});

describe("the status", () => {
  it("tells of orgs, objects, connections, the round and the calls", async () => {
    const bed = setup("anna", "ben");
    const other = new FakeSalesforce({ org: { id: "00D000000000009AAA", name: "Other" } });
    other.addUser({ name: "cat", email: "cat@example.com" });
    bed.users("dan");
    bed.elsewhere.set("cat", other);
    bed.shared("anna", "ben", "cat", "dan");
    bed.trouble.set("dan", { match: /composite/, status: 403, code: "API_DISABLED_FOR_ORG" });
    records(bed, 3, "anna", "ben");
    const [thing] = things(bed, 1);
    const began = bed.clock;
    slow(bed, SECOND);
    await bed.tick();
    await bed.tick(HOUR);
    const got = await status(bed.remote);
    expect(got.orgs).toEqual([
      { id: bed.sf.org.id, name: "Fake Org", sandbox: false, members: 3 },
      { id: other.org.id, name: "Other", sandbox: false, members: 1 },
    ]);
    expect(got.org).toBe(bed.sf.org.id);
    const objects = new Map(got.objects.map((o) => [o.name, o]));
    expect(objects.get(OPP)).toEqual({ name: OPP, label: OPP, custom: false, chosen: true });
    expect(objects.get(thing!)).toEqual({ name: thing, label: thing, custom: true, chosen: false });
    expect(got.connections).toEqual([
      { member: did("anna"), user: "anna", state: "reading" },
      { member: did("ben"), user: "ben", state: "reading" },
      { member: did("cat"), user: "cat", state: "otherOrg" },
      { member: did("dan"), user: "dan", state: "failed", error: "API_DISABLED_FOR_ORG" },
    ]);
    const { startedAt, finishedAt, tookMs } = got.round!;
    expect(startedAt).toBeGreaterThan(began);
    expect(finishedAt! - startedAt).toBe(tookMs);
    expect(tookMs).toBeGreaterThan(0);
    expect(got.polledAt).toBeGreaterThanOrEqual(began + HOUR);
    expect(got.calls).toEqual({
      today: bed.sf.requests.length + bed.troubled.length,
      allowed: 20_000,
    });
    expect(got.paused).toBeUndefined();
    // As it comes through RPC.
    expect(structuredClone(got)).toEqual(got);
    expect(JSON.parse(JSON.stringify(got))).toEqual(got);
  });

  it("says how long the last round took while the next one runs", async () => {
    const bed = setup("anna");
    records(bed, 20, "anna");
    slow(bed, SECOND);
    await bed.tick();
    await bed.tick(HOUR);
    const { tookMs } = (await status(bed.remote)).round!;
    bed.limits.calls = 3;
    await alone(bed, TICK, HOUR);
    const { round } = await status(bed.remote);
    expect(round!.finishedAt).toBeUndefined();
    expect(tookMs).toBeGreaterThan(0);
    expect(round!.tookMs).toBe(tookMs);
  });

  it("offers the default objects until the org's own are known", async () => {
    const bed = setup("anna");
    things(bed, 1);
    bed.store.setObjects([]);
    const chosen = async () => (await status(bed.remote)).objects.filter((o) => o.chosen);
    const names = async () => (await status(bed.remote)).objects.map((o) => o.name);
    expect(await names()).toEqual([...DEFAULT_OBJECTS].sort());
    expect(await chosen()).toEqual([]);
    await bed.tick();
    expect(await names()).toContain("Thing00__c");
  });

  it("calls nobody's connection reading while no object is chosen", async () => {
    const bed = setup("anna", "ben");
    records(bed, 3, "anna", "ben");
    const states = async () => (await status(bed.remote)).connections.map((c) => c.state);
    await bed.tick();
    expect(await states()).toEqual(["reading", "reading"]);
    bed.store.setObjects([]);
    expect(await states()).toEqual(["waiting", "waiting"]);
    await hours(bed, 2);
    expect(await states()).toEqual(["waiting", "waiting"]);
  });

  /** What fails for each member, by name. */
  const failing = async (bed: Bed) =>
    (await status(bed.remote)).connections.map((c) => c.failing?.map((o) => [o.label, o.error]));

  it("tells whose connection cannot list an object, also while the next round runs", async () => {
    const bed = setup("anna", "ben");
    bed.store.setObjects([OPP, "Event"]);
    const ids = records(bed, 3, "anna", "ben");
    const event = bed.record("Event", { Subject: "s" }, "anna", "ben");
    // Each query for events names it.
    bed.sf.hideField("Event", "IsPrivate", bed.user("ben"));
    await bed.tick(MINUTE);
    expect(await failing(bed)).toEqual([undefined, [["Event", "INVALID_FIELD"]]]);
    expect(reads(bed, "anna", [...ids, event])).toEqual([0, 1, 2, 3]);
    expect(reads(bed, "ben", [...ids, event])).toEqual([0, 1, 2]);
    const { connections } = await status(bed.remote);
    expect(connections.map((c) => c.state)).toEqual(["reading", "reading"]);
    bed.store.progress.beginRound();
    expect(await failing(bed)).toEqual([undefined, [["Event", "INVALID_FIELD"]]]);
    bed.sf.hideField("Event", "IsPrivate", bed.user("ben"), false);
    await hours(bed, 2);
    expect(await failing(bed)).toEqual([undefined, undefined]);
    expect(reads(bed, "ben", [event])).toEqual([0]);
  });

  /** From now on ben's describes fail: the whole call, or each part of it. */
  function failDescribes(bed: Bed, how: string) {
    if (how === "call") {
      bed.trouble.set("ben", { match: /composite/, status: 500, code: "UNKNOWN_EXCEPTION" });
      return;
    }
    through(bed, (name, send) => async (path, init) => {
      const res = await send(path, init);
      if (name !== "ben" || !init?.body?.includes("compositeRequest")) return res;
      const asked = JSON.parse(init.body).compositeRequest as { url: string }[];
      const got = (await res.json()) as { compositeResponse: object[] };
      got.compositeResponse = got.compositeResponse.map((part, i) =>
        /describe/.test(asked[i]!.url) ? { ...part, httpStatusCode: 500, body: [] } : part,
      );
      return new Response(JSON.stringify(got), { headers: res.headers });
    });
  }
  const known = async (bed: Bed, name: string) => {
    const { connections } = await status(bed.remote);
    const { failing = [] } = connections[bed.slotOf(name)]!;
    return Object.fromEntries(failing.map((o) => [o.label, o.known]));
  };

  it.each(["call", "part"])(
    "tells which failing objects a connection knows of, when the describe fails as a %s",
    async (how) => {
      for (const isNew of [true, false]) {
        const bed = setup("anna", "ben");
        const [secret] = things(bed, 1);
        bed.store.setObjects([OPP, secret!]);
        bed.sf.hideObject(secret!, bed.user("ben"));
        records(bed, 1, "anna", "ben");
        if (!isNew) await bed.tick();
        failDescribes(bed, how);
        await hours(bed, 2);
        // One who is new has seen neither: for all we know Salesforce hides both.
        expect(await known(bed, "ben"), `new: ${isNew}`).toEqual({ [OPP]: !isNew, [secret!]: false });
        expect(await known(bed, "anna")).toEqual({});
      }
    },
  );

  it("counts an object as known that was described, though it cannot be mirrored", async () => {
    const bed = setup("anna", "ben");
    bed.sf.hideField(OPP, "SystemModstamp", bed.user("ben"));
    records(bed, 1, "anna", "ben");
    await bed.tick();
    expect(await known(bed, "ben")).toEqual({ [OPP]: true });
  });

  it("tells no more of what failed for a connection once that has ended", async () => {
    const bed = setup("anna", "ben");
    bed.store.setObjects([OPP, "Event"]);
    records(bed, 3, "anna", "ben");
    bed.sf.hideField("Event", "IsPrivate", bed.user("ben"));
    await bed.tick();
    const event = async () => (await status(bed.remote)).objects.find((o) => o.name === "Event");
    expect((await event())!.error).toBe("INVALID_FIELD");
    bed.trouble.set("ben", { match: /composite/, status: 403, code: "API_DISABLED_FOR_ORG" });
    await hours(bed, 2);
    expect((await event())!.error).toBeUndefined();
    expect(await failing(bed)).toEqual([undefined, undefined]);
  });

  it("tells of an object that lacks what is needed to mirror it, for those it lacks it for", async () => {
    const bed = setup("anna", "ben");
    const [thing] = things(bed, 1);
    bed.store.setObjects([OPP, thing!]);
    const ids = [...records(bed, 3, "anna", "ben"), bed.record(thing!, { Name: "a" }, "anna", "ben")];
    bed.sf.hideField(thing!, "SystemModstamp", bed.user("ben"));
    await bed.tick(MINUTE);
    expect(await failing(bed)).toEqual([undefined, [[thing, SHOWS_TOO_LITTLE]]]);
    const { objects, round } = await status(bed.remote);
    expect(objects.filter((o) => o.error)).toEqual([]);
    expect(round!.finishedAt).toBeDefined();
    expect(reads(bed, "anna", ids)).toEqual([0, 1, 2, 3]);
    expect(reads(bed, "ben", ids)).toEqual([0, 1, 2]);
    // As soon as they are described anew, before it is listed.
    bed.sf.hideField(thing!, "SystemModstamp", bed.user("ben"), false);
    bed.store.progress.beginRound();
    expect(await failing(bed)).toEqual([undefined, [[thing, SHOWS_TOO_LITTLE]]]);
    const d = (await bed.run().client(bed.slotOf("ben")).describe([thing!]))[thing!] as Describe;
    bed.store.progress.described(bed.slotOf("ben"), thing!, (await viewOf(d))!, d);
    expect(await failing(bed)).toEqual([undefined, undefined]);
    await hours(bed, 2);
    expect(reads(bed, "ben", ids)).toEqual([0, 1, 2, 3]);
  });

  it("tells so too when an edit is checked", async () => {
    const bed = setup("anna", "ben");
    const ids = records(bed, 3, "anna", "ben");
    await bed.tick();
    bed.clock += MINUTE;
    bed.sf.hideField(OPP, "SystemModstamp", bed.user("ben"));
    bed.sf.edit(ids[0]!, { Name: "new" });
    // Only a poll, and the check after it.
    await alone(bed, TICK, QUARTER);
    expect(await failing(bed)).toEqual([undefined, [[OPP, SHOWS_TOO_LITTLE]]]);
    expect(reads(bed, "ben", ids)).toEqual([]);
  });

  it("tells the org's limit from Salesforce being busy", async () => {
    const bed = setup("anna");
    records(bed, 1, "anna");
    await bed.tick();
    bed.trouble.set("anna", { match: /./, status: 503, code: "SERVER_UNAVAILABLE" });
    await bed.tick(HOUR);
    expect(bed.store.progress.paused()).toEqual(["limit"]);
    expect((await status(bed.remote)).paused).toBe("salesforceBusy");
    bed.trouble.set("anna", LIMIT);
    await bed.tick(HOUR);
    expect((await status(bed.remote)).paused).toBe("salesforceLimit");
    bed.trouble.clear();
    await bed.tick(HOUR);
    expect((await status(bed.remote)).paused).toBeUndefined();
  });

  it("says that the day's share is used up, and waits for the connection told to", async () => {
    const bed = setup("anna", "ben");
    bed.sf.usage.limit = 200;
    records(bed, 60, "anna", "ben");
    await bed.tick();
    expect(await status(bed.remote)).toMatchObject({ paused: "budget" });
    bed.sf.usage.limit = 100_000;
    bed.trouble.set("ben", LIMIT);
    await hours(bed, 26);
    const { connections } = await status(bed.remote);
    expect(connections.map((c) => c.state)).toEqual(["reading", "waiting"]);
  });

  it("holds no token and no address of a connection", async () => {
    const bed = setup("anna", "ben", "cat");
    records(bed, 1, "anna");
    await bed.tick();
    const secret = "at://did:plc:x/network.habitat.connection/3abc 00Dxx!AQEAQ.TOKEN_OF_BEN https://x";
    const { fetch } = bed.sources;
    bed.sources.fetch = (id) =>
      id === "c-anna"
        ? fetch(id)
        : async () => {
            if (id === "c-ben") throw new PearError(500, "Failed", secret);
            const body = [{ errorCode: "INVALID_SESSION_ID", message: secret }];
            return new Response(JSON.stringify(body), { status: 401 });
          };
    await hours(bed, 2);
    bed.store.setError(bed.slotOf("ben"), secret);
    const got = await status(bed.remote);
    expect(got.connections.map((c) => c.error)).toEqual([
      undefined,
      expect.any(String),
      "INVALID_SESSION_ID",
    ]);
    expect(JSON.stringify(got)).not.toMatch(/at:\/\/|AQEAQ|https:|TOKEN|c-ben/);
  });

  it("does not read the records", async () => {
    const bed = setup("anna");
    records(bed, 3, "anna");
    await bed.tick();
    const { exec } = bed.sql;
    const asked: string[] = [];
    (bed.sql as { exec: typeof exec }).exec = (query, ...params) => {
      asked.push(query);
      return exec(query, ...params);
    };
    await status(bed.remote);
    expect(asked.length).toBeGreaterThan(0);
    expect(asked.filter((q) => q.includes("sf_records"))).toEqual([]);
  });
});
