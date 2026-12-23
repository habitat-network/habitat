import { afterEach, describe, expect, it, vi } from "vitest";

import {
  ConnectionUnavailable,
  PearError,
  guardedAccessPear,
  RateLimited,
  type Did,
} from "@habitat-network/connector-sdk";
import { Harness, memorySql } from "@habitat-network/connector-testkit";

import {
  crawlStart,
  createGongConnector,
  poll,
  syncNow,
  type GongBody,
  type Work,
} from "../src/handlers.ts";
import { Rules } from "../src/access.ts";
import { firstTasksPass, tasksPass } from "../src/catalog.ts";
import { peoplePass, WentOn, type PassRun, type Step } from "../src/people.ts";
import { PASSES, type PassName, type ScheduledPass } from "../src/schedule.ts";
import { GongRefused } from "../src/source.ts";
import { placeAll, spaceOf } from "../src/spaces.ts";
import { asyncGongStore, callStore, GongStore, storeVia } from "../src/store.ts";
import { FakeGong } from "../src/testing/fake-gong.ts";
import { waiting, wanted, watchPuts } from "./stale.ts";

const NOW = Date.parse("2026-12-20T12:00:00Z");
const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;
const CALL = "network.habitat.connector.gong.call";
const did = (user: string) => `did:plc:${user}` as Did;

const harnesses: Harness<GongBody>[] = [];
afterEach(() => {
  vi.restoreAllMocks();
  for (const h of harnesses.splice(0)) expect(h.violations).toEqual([]);
});

/** A pass that asks Gong `requests` times in each of its steps. */
type Stub = Partial<Omit<ScheduledPass, "name">> & { requests?: number; steps?: number };

/** A tick at a time, by a clock that only sleeping and waiting move. */
function setup(stubs?: Partial<Record<PassName, Stub>>, gong = new FakeGong()) {
  let now = NOW;
  const sql = memorySql();
  const sleeps: number[] = [];
  const requestedAt: number[] = [];
  /** The passes' steps, in the order they ran. */
  const ran: string[] = [];
  const ranAt: { name: PassName; at: number }[] = [];
  let onRequest: (path: string) => unknown = () => {};
  let onStore: (method: string) => unknown = () => {};
  const stubbed = (name: PassName): ScheduledPass => {
    const { requests = 0, steps = 1, ...given } = stubs![name]!;
    return {
      name,
      everyMs: DAY,
      share: 1000,
      async run({ client, cursor }: PassRun): Promise<Step> {
        const at = (cursor as number | undefined) ?? 1;
        const began = now;
        ran.push(steps > 1 ? `${name} ${at}` : name);
        for (let i = 0; i < requests; i++) await client.workspaces();
        ranAt.push({ name, at: began });
        return at < steps ? { cursor: at + 1 } : { done: true };
      },
      ...given,
    };
  };
  const passes =
    stubs && (Object.keys({ people: {}, ...stubs }) as PassName[]).map((name) => {
      stubs[name] ??= {};
      return stubbed(name);
    });
  const base = gong.source();
  const connector = createGongConnector({
    store: () =>
      storeVia(async (method, args) => {
        await onStore(method);
        return callStore(store, method, structuredClone(args));
      }),
    now: () => now,
    sleep: async (ms) => {
      sleeps.push(ms);
      now += ms;
    },
    passes,
  });
  const h = new Harness<GongBody>(connector, {
    sql,
    now: () => now,
    group: "did:plc:group",
    maxAttempts: 1,
    source: async (path, init) => {
      requestedAt.push(now);
      const answer = await onRequest(path);
      return answer instanceof Response ? answer : base(path, init);
    },
  });
  harnesses.push(h);
  const store = new GongStore(sql, h.state, () => now);
  watchPuts(h, store);
  h.state.setIdentities(Object.fromEntries(gong.users.map(({ id }) => [id, did(id)])));
  const t = {
    gong,
    h,
    store,
    sleeps,
    ran,
    /** When each step began that ended: one without requests left does not. */
    ranAt,
    requestedAt,
    now: () => now,
    wait: (ms: number) => (now += ms),
    onRequest: (f: typeof onRequest) => (onRequest = f),
    onStore: (f: typeof onStore) => (onStore = f),
    /** Runs the access work for these spaces now, whatever else is running. */
    apply: (...keys: string[]) =>
      connector.handleAccess(h.context("access"), { t: "apply", keys }),
    /** A tick alone: what it queues is left. */
    tick: (body: PassName[] = []) =>
      connector.handleContent(h.context("content"), { t: "tick", now: body }),
    async send(work: Work[]) {
      for (const { lane, body } of work) h.enqueue(lane, body);
      await h.drain();
      expect(h.failures).toEqual([]);
    },
    /** What the cron does every 5 minutes, for so long. */
    async cron(ms: number, each: () => void = () => {}) {
      for (const end = now + ms; now < end; ) {
        const next = now + 5 * MINUTE;
        await t.send(poll());
        each();
        now = Math.max(now, next);
      }
    },
    /** The passes' steps since last asked. */
    steps: () => ran.splice(0),
    pass: (name: PassName) => store.status().passes.find((p) => p.name === name),
    /** Spaces with readers that pear was not given; `had` if it gave them others before. */
    owe(count: number, had = false) {
      const keys = Array.from({ length: count }, (_, i) => `stats/${1000 + i}`);
      store.addSpaces(
        keys.map((key) => ({
          key,
          spec: { kind: "stats", user: key.slice(6) },
          users: [],
          through: [],
        })),
      );
      if (had) for (const key of keys) store.beginApply(key);
      return keys;
    },
    /** The keys queued to be applied, a list for each message. */
    queued: () =>
      h.queues.access.splice(0).flatMap(({ body }) => {
        const b = body as GongBody;
        return b.t === "apply" ? [b.keys] : [];
      }),
  };
  return t;
}

describe("a tick", () => {
  it("runs due passes in order and resumes one from its cursor", async () => {
    const t = setup({ people: {}, recent: { steps: 3, requests: 15 }, month: { requests: 30 } });
    await t.tick();
    // 45 requests: the third step ran to its end.
    expect(t.steps()).toEqual(["people", "recent 1", "recent 2", "recent 3"]);
    await t.tick();
    expect(t.steps()).toEqual(["month"]);
    await t.tick();
    expect(t.steps()).toEqual([]);
    expect(t.store.status().passes.map((p) => p.name)).toEqual(["people", "recent", "month"]);
    t.wait(DAY);
    t.onRequest(() => {
      if (t.ran.at(-1) === "recent 2") throw new Error("crash");
    });
    await t.tick();
    expect(t.steps()).toEqual(["people", "recent 1", "recent 2", "month"]);
    t.onRequest(() => {});
    t.wait(HOUR);
    await t.tick();
    expect(t.steps()).toEqual(["recent 2", "recent 3"]);
  });

  it("runs a pass again by when it started, however long it took", async () => {
    const t = setup({ recent: { everyMs: HOUR, steps: 2, requests: 40 } });
    await t.tick();
    t.wait(50 * MINUTE);
    await t.tick();
    expect(t.steps()).toEqual(["people", "recent 1", "recent 2"]);
    expect(t.pass("recent")!.tookMs).toBeGreaterThan(50 * MINUTE);
    t.wait(10 * MINUTE);
    await t.tick();
    expect(t.steps()).toEqual(["recent 1"]);
  });

  it("runs a pass at the tick nearest its time, though it began later in one", async () => {
    const t = setup({ people: { requests: 30 }, recent: { everyMs: 15 * MINUTE, requests: 1 } });
    const at: number[] = [];
    await t.cron(HOUR, () => {
      if (t.steps().includes("recent")) at.push((t.requestedAt.at(-1)! - NOW) / MINUTE);
    });
    expect(at.map(Math.floor)).toEqual([0, 15, 30, 45]);
  });

  it("stops a pass at its share and still runs the others", async () => {
    const t = setup({
      recent: { share: 5, steps: 9, requests: 2 },
      month: { requests: 1 },
    });
    await t.tick();
    // The third step was cut off after one request.
    expect(t.steps()).toEqual(["people", "recent 1", "recent 2", "recent 3", "month"]);
    expect(t.requestedAt).toHaveLength(6);
    expect(t.pass("recent")).toEqual({ name: "recent", noRequestsLeft: true });
    expect(t.store.status().requestsToday).toBe(6);
    await t.tick();
    expect(t.requestedAt).toHaveLength(6);
    t.steps();
    t.wait(12 * HOUR);
    expect(t.pass("recent")).toEqual({ name: "recent" });
    await t.tick();
    expect(t.steps().slice(0, 2)).toEqual(["recent 3", "recent 4"]);
  });

  it("says so of a pass that stops by itself with more to read, until midnight", async () => {
    let more = true;
    const run = async (): Promise<Step> => ({ done: true, ...(more && { noRequestsLeft: true }) });
    const t = setup({ tasks: { everyMs: HOUR, run } });
    await t.tick();
    expect(t.pass("tasks")!.noRequestsLeft).toBe(true);
    t.wait(HOUR);
    more = false;
    await t.tick();
    expect(t.pass("tasks")!.noRequestsLeft).toBeUndefined();
    t.wait(HOUR);
    more = true;
    await t.tick();
    expect(t.pass("tasks")!.noRequestsLeft).toBe(true);
    t.wait(11 * HOUR);
    expect(t.pass("tasks")!.noRequestsLeft).toBeUndefined();
  });

  it("stops passes that share a pool once they used it up together", async () => {
    const pool = { pool: "reports", share: 5 };
    let left: number[] = [];
    const run = async ({ client, left: has }: PassRun): Promise<Step> => {
      left.push(has);
      await client.workspaces();
      return left.length < 9 ? { cursor: 1 } : { done: true };
    };
    const t = setup({ stats: { ...pool, requests: 3 }, scorecards: { ...pool, run }, all: {} });
    await t.tick();
    expect(left).toEqual([2, 1, 0]);
    expect(t.steps()).toEqual(["people", "stats", "all"]);
    expect(t.store.status().requestsToday).toBe(5);
    expect(t.pass("scorecards")!.noRequestsLeft).toBe(true);
    // It made its last request, and had all it asked for.
    expect(t.pass("stats")!.noRequestsLeft).toBeUndefined();
    expect(t.pass("all")!.noRequestsLeft).toBeUndefined();
    t.wait(12 * HOUR);
    left = [];
    await t.tick();
    // The first is still to come today: what it cost last is not counted as left.
    expect(left).toEqual([2, 1, 0, 0, 0, 0]);
  });

  it("keeps back what a pass of the pool is still to cost today, and no more once it ran", async () => {
    const pool = { pool: "reports", share: 50 };
    const left: number[] = [];
    const run = async ({ left: has }: PassRun): Promise<Step> => {
      left.push(has);
      return { done: true };
    };
    const t = setup({
      stats: { ...pool, requests: 7 },
      scorecards: { ...pool, everyMs: HOUR, run },
    });
    await t.tick();
    t.wait(12 * HOUR);
    await t.tick();
    t.wait(12 * HOUR);
    await t.tick();
    // First it had run, then it was to come, then it had run again.
    expect(left).toEqual([43, 43, 43]);
    expect(t.steps().filter((name) => name === "stats")).toHaveLength(2);
  });

  it("begins a run where the last one said, also after a failure", async () => {
    const from: unknown[] = [];
    const run = async ({ cursor }: PassRun): Promise<Step> => {
      from.push(cursor);
      if (from.length === 2) throw new Error("no");
      return { done: true, next: from.length };
    };
    const t = setup({ recent: { everyMs: HOUR, run } });
    for (let i = 0; i < 3; i++) {
      await t.tick();
      t.wait(HOUR);
    }
    expect(from).toEqual([undefined, 1, 1]);
  });

  it("reports what a pass went on past, and goes on from there an hour later", async () => {
    const from: unknown[] = [];
    const run = async ({ cursor }: PassRun): Promise<Step> => {
      from.push(cursor);
      if (from.length === 1) throw new WentOn("one part refused", { part: 2 });
      return { done: true };
    };
    const t = setup({ recent: { run } });
    await t.tick();
    expect(t.pass("recent")).toEqual({ name: "recent", error: "one part refused" });
    await t.tick();
    expect(from).toHaveLength(1);
    t.wait(HOUR);
    await t.tick();
    expect(from).toEqual([undefined, { part: 2 }]);
    expect(t.pass("recent")!.error).toBeUndefined();
    expect(t.pass("recent")!.tookMs).toBeGreaterThanOrEqual(HOUR);
  });

  it("says what a run left unread until one ends that did not, and does not wait", async () => {
    let unread: string | undefined = "trackers: HTTP 500";
    const run = async ({ cursor }: PassRun): Promise<Step> =>
      cursor ? { done: true, error: unread } : { cursor: 1 };
    const t = setup({ recent: { everyMs: HOUR, run } });
    let between: string | undefined;
    t.onStore((method) => {
      if (method === "savePass") between = t.pass("recent")?.error;
    });
    await t.tick();
    expect(t.pass("recent")).toMatchObject({ error: "trackers: HTTP 500", tookMs: 0 });
    const { finishedAt } = t.pass("recent")!;
    t.wait(HOUR);
    await t.tick();
    // Also while the next run was on its way.
    expect(between).toBe("trackers: HTTP 500");
    expect(t.pass("recent")!.finishedAt).toBeGreaterThan(finishedAt!);
    expect(t.pass("recent")!.error).toBe("trackers: HTTP 500");
    unread = undefined;
    t.wait(HOUR);
    await t.tick();
    expect(t.pass("recent")!.error).toBeUndefined();
  });

  it("stops a tick after 40 requests", async () => {
    const t = setup({ recent: { steps: 100, requests: 1 } });
    await t.tick();
    expect(t.requestedAt).toHaveLength(40);
    await t.tick();
    expect(t.requestedAt).toHaveLength(80);
    expect(t.ran.at(-1)).toBe("recent 80");
  });

  it("starts no step once it has run for 5 minutes", async () => {
    const t = setup({ recent: { steps: 100, requests: 1 } });
    t.onRequest(() => void t.wait(MINUTE));
    await t.tick();
    expect(t.requestedAt).toHaveLength(5);
  });

  it("sends at most one request a second", async () => {
    const t = setup({ recent: { steps: 3, requests: 2 } });
    // The third takes 400 ms.
    t.onRequest(() => t.requestedAt.length === 3 && void t.wait(400));
    await t.tick();
    // The first waits too: a tick may have ended just now.
    expect(t.sleeps).toEqual([1000, 1000, 1000, 600, 1000, 1000]);
    await t.tick(["recent"]);
    const gaps = t.requestedAt.slice(1).map((at, i) => at - t.requestedAt[i]!);
    expect(gaps).toHaveLength(11);
    expect(Math.min(...gaps)).toBe(1000);
  });

  it("lets only one tick run", async () => {
    const t = setup({ recent: { requests: 2 } });
    let others = 0;
    t.onRequest(async () => {
      if (others++ === 0) await t.tick(["people"]);
    });
    await t.tick();
    // The second ran nothing, but the first did what it was asked for.
    expect(t.steps()).toEqual(["people", "recent", "people"]);
    await t.tick(["recent"]);
    expect(t.steps()).toEqual(["recent"]);
  });

  it("runs nothing else until users and profiles were read once", async () => {
    let fail = true;
    const people = {
      run: async (): Promise<Step> => {
        if (fail) throw new GongRefused("/v2/users", 403, ["Missing scope"]);
        return { done: true };
      },
    };
    const t = setup({ people, recent: {} });
    await t.tick();
    t.wait(30 * MINUTE);
    await t.tick(["recent"]);
    expect(t.steps()).toEqual([]);
    fail = false;
    t.wait(30 * MINUTE);
    await t.tick();
    expect(t.steps()).toEqual(["recent"]);
    // Afterwards one that fails holds up nothing.
    fail = true;
    await t.tick(["people", "recent"]);
    expect(t.steps()).toEqual(["recent"]);
  });
});

describe("a pass that fails", () => {
  it("is left for an hour, and the rest run", async () => {
    const t = setup({ recent: { requests: 1 }, month: { requests: 1 } });
    t.onRequest(() => {
      if (t.ran.at(-1) === "recent") {
        return Response.json({ errors: ["Missing scope"] }, { status: 403 });
      }
    });
    await t.tick();
    expect(t.steps()).toEqual(["people", "recent", "month"]);
    expect(t.pass("recent")!.error).toBe("gong /v2/workspaces: HTTP 403 (Missing scope)");
    expect(t.pass("month")!.error).toBeUndefined();
    t.wait(59 * MINUTE);
    await t.tick();
    expect(t.steps()).toEqual([]);
    t.onRequest(() => {});
    t.wait(MINUTE);
    await t.tick();
    expect(t.steps()).toEqual(["recent"]);
    expect(t.pass("recent")!.error).toBeUndefined();
  });

  it("runs at once when asked for, but only once for each asking", async () => {
    const t = setup({ recent: { requests: 1 } });
    t.onRequest(() => new Response("{}", { status: 500 }));
    await t.tick();
    await t.tick(["recent"]);
    await t.tick();
    expect(t.steps()).toEqual(["people", "recent", "recent"]);
  });

  it("stops the tick when Gong limits it, until Retry-After", async () => {
    const t = setup({ recent: { steps: 2, requests: 1 }, month: {} });
    t.onRequest(() => {
      if (t.requestedAt.length === 2) throw new RateLimited(7200);
    });
    await t.tick();
    expect(t.steps()).toEqual(["people", "recent 1", "recent 2"]);
    expect(t.pass("recent")!.error).toBeUndefined();
    t.wait(7199_000);
    await t.tick(["people"]);
    expect(t.steps()).toEqual([]);
    t.wait(1000);
    await t.tick();
    expect(t.steps()).toEqual(["people", "recent 2", "month"]);
  });

  it.each([
    new ConnectionUnavailable("reconnect it"),
    new PearError(403, "NotAuthorized", "reconnect it"),
    new PearError(401, "SessionUnavailable", "reconnect it"),
  ])("stops the tick when pear refuses the connection, and keeps every reader: %s", async (err) => {
    const gong = company();
    gong.addCall({ started: iso(-DAY), primaryUserId: "r1" });
    const t = setup(undefined, gong);
    await t.cron(HOUR);
    const readers = () =>
      [...t.h.pear.spaces.keys()].map((uri) => [uri, t.h.pear.effectiveReaders(uri)]);
    const before = readers();
    // The identities, the call, who sees r1's calls, r1's statistics, and two catalogs.
    expect(before).toHaveLength(6);

    t.requestedAt.length = 0;
    t.onRequest(() => {
      throw err;
    });
    await t.send(syncNow());
    expect(t.requestedAt).toHaveLength(1);
    expect(t.pass("people")!.error).toContain("reconnect it");
    await t.cron(HOUR);
    // Each pass once: then all are put off.
    expect(t.requestedAt.length).toBeLessThan(8);
    expect(readers()).toEqual(before);
    t.onRequest(() => {});
    await t.send(syncNow());
    expect(t.pass("people")!.error).toBeUndefined();
    expect(readers()).toEqual(before);
  });

  it("asks pear for nothing more when pear limits it", async () => {
    const recent = {
      run: async () => {
        t.ran.push("recent");
        throw new PearError(429, "RateLimitExceeded");
      },
    };
    const t = setup({ recent, month: {} });
    await t.tick();
    expect(t.steps()).toEqual(["people", "recent"]);
    expect(t.pass("recent")).toBeUndefined();
  });
});

describe("a users pass that Gong limits", () => {
  const limited = (seconds: number) =>
    new Response("{}", { status: 429, headers: { "retry-after": String(seconds) } });

  it("waits out a short Retry-After, and sends the same request again", async () => {
    const t = setup({ people: { requests: 4 }, recent: {} });
    const asked: string[] = [];
    t.onRequest((path) => {
      asked.push(path);
      if (asked.length >= 2 && asked.length <= 4) return limited(60);
    });
    await t.tick();
    expect(t.steps()).toEqual(["people", "recent"]);
    expect(asked).toHaveLength(7);
    expect(t.sleeps.filter((ms) => ms === MINUTE)).toHaveLength(3);
    // Gong counts them too.
    expect(t.store.spent().people).toBe(7);
    expect(t.store.status().pause).toBeUndefined();
  });

  it("sends the refused request itself again, page and all", async () => {
    const gong = new FakeGong();
    for (let i = 0; i < 150; i++) gong.addUser({ emailAddress: `u${i}@example.com` });
    const t = setup({ people: { run: peoplePass } }, gong);
    const asked: string[] = [];
    t.onRequest((path) => {
      asked.push(path);
      if (asked.length === 2) return limited(1);
    });
    await t.tick();
    expect(asked[1]).toContain("cursor=");
    expect(asked[2]).toBe(asked[1]);
    expect(t.store.people()!.persons).toHaveLength(150);
  });

  it("gives up after 3 times, until Retry-After", async () => {
    const t = setup({ people: { requests: 2 } });
    t.onRequest(() => limited(20));
    await t.tick();
    expect(t.requestedAt).toHaveLength(4);
    expect(t.pass("people")).toBeUndefined();
    expect(t.store.status().pause).toEqual({ by: "gong", until: t.now() + 20_000 });
  });

  it("pauses at once for a longer one", async () => {
    const t = setup({ people: { requests: 2 } });
    t.onRequest(() => limited(61));
    await t.tick();
    expect(t.requestedAt).toHaveLength(1);
    expect(t.store.status().pause).toEqual({ by: "gong", until: t.now() + 61_000 });
  });

  it("is the only one that waits", async () => {
    const t = setup({ recent: { requests: 2 } });
    t.onRequest(() => limited(1));
    await t.tick();
    expect(t.requestedAt).toHaveLength(1);
    expect(t.store.status().pause?.by).toBe("gong");
  });

  it("waits no longer than a queue's consumer may run", async () => {
    const t = setup({ people: { requests: 30 } });
    const began = t.now();
    // Each goes through at the third time.
    t.onRequest(() => (t.requestedAt.length % 3 ? limited(60) : undefined));
    await t.tick();
    expect(t.pass("people")).toBeUndefined();
    expect(t.now() - began).toBeGreaterThan(8 * MINUTE);
    expect(t.now() - began).toBeLessThanOrEqual(10 * MINUTE);
    expect(t.store.status().pause?.by).toBe("gong");
  });

  it("keeps the lease while it waits", async () => {
    const t = setup({ people: { requests: 3 } });
    let refused = 0;
    t.onRequest(async () => {
      const at = t.requestedAt.length;
      t.wait(4.4 * MINUTE);
      const before = t.ran.length;
      await t.tick(["people"]);
      if (t.ran.length === before) refused++;
      if (at === 1) return limited(60);
    });
    await t.tick();
    expect(refused).toBe(4);
    expect(t.pass("people")!.finishedAt).toBeDefined();
  });

  it("does not put off the next run for what was sent again", async () => {
    const t = setup({ people: { everyMs: HOUR, share: 400, requests: 16, spread: true } });
    // Every other one, so 32 requests, of which the next run needs 16.
    t.onRequest(() => (t.requestedAt.length % 2 ? limited(1) : undefined));
    await t.tick();
    t.onRequest(() => {});
    t.wait(HOUR);
    await t.tick();
    expect(t.steps()).toEqual(["people", "people"]);
  });
});

describe("the allowance", () => {
  /** Passes of one pool have their share together. */
  const sum = (of: readonly ScheduledPass[]) =>
    [...new Map(of.map((p) => [p.pool ?? p.name, p.share])).values()].reduce((a, b) => a + b, 0);

  it("never exceeds 3,000 requests a day once the first sync is done", async () => {
    const lasting = PASSES.filter((p) => p.pool !== "firstSync");
    expect(sum(lasting)).toBeLessThanOrEqual(3000);
    expect(sum(PASSES)).toBeLessThanOrEqual(5000);

    for (const syncing of [true, false]) {
      // Passes that never have enough, but for people, which asks 10 times an hour.
      const ends = new Set<PassName>(syncing ? ["people"] : ["people", "firstTasks", "backfill"]);
      const greedy = PASSES.map(({ run: _, name, ...of }) => {
        return [name, { ...of, spread: false, requests: 10, steps: ends.has(name) ? 1 : 1e9 }];
      });
      const t = setup(Object.fromEntries(greedy) as Record<PassName, Stub>);
      await t.cron(11 * HOUR);
      t.wait(HOUR);
      t.requestedAt.length = 0;
      await t.cron(DAY - 10 * MINUTE);
      expect(t.store.status().firstSyncDone).toBe(!syncing);
      const most = sum(syncing ? PASSES : lasting) - 400 + 240;
      expect(t.store.status().requestsToday).toBe(most);
      expect(t.requestedAt).toHaveLength(most);
    }
  }, 60_000);

  it("finishes a users pass it began, past its share, and begins none after", async () => {
    const people = { share: 3, requests: 10, everyMs: HOUR };
    const t = setup({ people, recent: { requests: 1 } });
    await t.tick();
    expect(t.requestedAt).toHaveLength(11);
    expect(t.pass("people")!.finishedAt).toBeDefined();
    await t.tick(["people"]);
    t.wait(HOUR);
    await t.tick();
    expect(t.requestedAt).toHaveLength(11);
    expect(t.pass("people")!.error).toBeUndefined();
    t.wait(11 * HOUR);
    await t.tick();
    expect(t.requestedAt).toHaveLength(21);
  });

  it("counts by UTC day, and a clock that goes back a little starts no new one", () => {
    const t = setup({});
    const spend = () => t.store.spend("recent", 2);
    expect([spend(), spend(), spend()]).toEqual([true, true, false]);
    expect(t.store.spend("month", 2)).toBe(true);
    t.wait(12 * HOUR);
    expect(t.store.status().requestsToday).toBe(0);
    expect([spend(), spend(), spend()]).toEqual([true, true, false]);
    t.wait(-MINUTE);
    expect(spend()).toBe(false);
    expect(t.store.status().requestsToday).toBe(2);
    t.wait(2 * MINUTE);
    expect(spend()).toBe(false);
    // Once far ahead, a clock put right does not stop everything until then.
    t.wait(300 * DAY);
    expect(spend()).toBe(true);
    t.wait(-300 * DAY);
    expect([spend(), spend(), spend()]).toEqual([true, true, false]);
  });
});

describe("a pass made due", () => {
  it("runs before its time, and once", async () => {
    const t = setup({ recent: {} });
    await t.tick();
    t.steps();
    t.store.makeDue("recent");
    await t.tick();
    await t.tick();
    expect(t.steps()).toEqual(["recent"]);
    expect(t.store.due()).toEqual({});
  });

  it("runs again when made due after it began", async () => {
    const t = setup({ recent: { steps: 2, requests: 20 } });
    let asked = false;
    t.onRequest(() => {
      if (t.ran.at(-1) === "recent 2" && !asked) {
        asked = true;
        t.store.makeDue("recent");
      }
    });
    t.store.makeDue("recent");
    await t.tick();
    expect(t.steps()).toEqual(["people", "recent 1", "recent 2"]);
    expect(Object.keys(t.store.due())).toEqual(["recent"]);
    await t.tick();
    expect(t.steps()).toEqual(["recent 1", "recent 2"]);
    expect(t.store.due()).toEqual({});
  });

  it("stays due through a failure and through a day without requests left", async () => {
    const t = setup({ recent: { share: 1, requests: 1 } });
    await t.tick();
    t.steps();
    await t.tick(["recent"]);
    expect(Object.keys(t.store.due())).toEqual(["recent"]);
    t.wait(12 * HOUR);
    t.onRequest(() => new Response("{}", { status: 500 }));
    await t.tick();
    expect(Object.keys(t.store.due())).toEqual(["recent"]);
  });

  it("reads older calls once more, no first sync, for an earlier date only", async () => {
    const backfill = { everyMs: Infinity };
    const t = setup({ firstTasks: { firstSync: true, everyMs: HOUR }, backfill });
    t.store.setSince("2025-06-01T00:00:00Z");
    expect(t.store.status()).not.toHaveProperty("olderCalls");
    expect(t.store.status().firstSyncDone).toBe(false);
    await t.tick();
    expect(t.store.status().firstSyncDone).toBe(true);
    t.store.setBackfilledTo("2025-06-01T00:00:00Z");
    t.wait(400 * DAY);
    await t.tick();
    t.steps();
    for (const since of ["2026-01-01T00:00:00Z", "2025-06-01T00:00:00Z"]) {
      t.store.setSince(since);
      expect(t.store.since()).toBe(new Date(since).toISOString());
      expect(t.store.due()).toEqual({});
      expect(t.store.status()).not.toHaveProperty("olderCalls");
    }
    t.store.setSince("2020-01-01T00:00:00Z");
    expect(t.store.status()).toMatchObject({ firstSyncDone: true, olderCalls: true });
    await t.tick();
    expect(t.steps()).toEqual(["backfill"]);
    expect(t.store.status().firstSyncDone).toBe(true);
    expect(t.store.status()).not.toHaveProperty("olderCalls");
  });
});

describe("the lease", () => {
  it("is renewed while a slow users pass runs", async () => {
    const t = setup({ people: { requests: 5 } });
    let refused = 0;
    t.onRequest(async () => {
      t.wait(6 * MINUTE);
      const before = t.ran.length;
      await t.tick(["people"]);
      if (t.ran.length === before) refused++;
    });
    await t.tick();
    // The passes asked for meanwhile come later.
    expect(refused).toBe(5);
    expect(t.pass("people")!.finishedAt).toBeDefined();
  });

  it.each(["still runs", "has ended"])("lost to one that %s, saves nothing more", async (how) => {
    const t = setup({ recent: { steps: 5, requests: 1 } });
    await t.tick(["people"]);
    t.steps();
    t.wait(DAY);
    let lost = false;
    const saved: string[] = [];
    t.onRequest(async () => {
      if (t.ran.at(-1) !== "recent 2" || lost) return;
      lost = true;
      // No answer for longer than the lease lasts.
      t.wait(11 * MINUTE);
      if (how === "has ended") await t.tick();
      else expect(t.store.beginTick()).toBeDefined();
      saved.push(JSON.stringify(t.store.pass("recent")));
    });
    await t.tick();
    expect(lost).toBe(true);
    expect(JSON.stringify(t.store.pass("recent"))).toBe(saved[0]);
    if (how === "still runs") {
      t.steps();
      await t.tick();
      expect(t.steps()).toEqual([]);
    }
  });

  it("lost, hands a pass no answer that came too late", async () => {
    const answers: string[] = [];
    const recent = {
      run: async ({ client }: PassRun): Promise<Step> => {
        answers.push("asked");
        await client.workspaces();
        answers.push("answered");
        return { done: true };
      },
    };
    const t = setup({ recent });
    t.onRequest(() => {
      t.wait(11 * MINUTE);
      t.store.beginTick();
    });
    await t.tick();
    expect(answers).toEqual(["asked"]);
  });

  it("does not let a tick that lost it write to pear", async () => {
    const recent = {
      run: async ({ ctx, client }: PassRun): Promise<Step> => {
        await client.workspaces();
        t.wait(11 * MINUTE);
        t.store.beginTick();
        await ctx.pear.createClosedSpace("network.habitat.connector.gong.stats", "late");
        return { done: true };
      },
    };
    const t = setup({ recent });
    await t.tick();
    expect(t.h.pear.spaces.size).toBe(0);
    expect(t.pass("recent")).toBeUndefined();
  });

  it("is given up by a tick that throws", async () => {
    const t = setup({ recent: {} });
    t.onStore((method) => {
      if (method === "due") throw new Error("the store is down");
    });
    await expect(t.tick()).rejects.toThrow("the store is down");
    t.onStore(() => {});
    await t.tick();
    expect(t.steps()).toEqual(["people", "recent"]);
  });
});

describe("queueing readers to be applied", () => {
  it("queues each space once, 25 to a message, and again after 10 minutes", async () => {
    const t = setup({});
    const keys = t.owe(60);
    await t.tick();
    const queued = t.queued();
    expect(queued.map((k) => k.length)).toEqual([25, 25, 10]);
    expect(queued.flat()).toEqual(keys);
    // One send, though there are three.
    expect(t.h.sends).toBe(1);
    t.wait(5 * MINUTE);
    await t.tick();
    expect(t.queued()).toEqual([]);
    // They were lost.
    t.wait(5 * MINUTE);
    await t.tick();
    expect(t.queued().flat()).toEqual(keys);
  });

  it("queues a space at once when its readers change again", async () => {
    const t = setup({});
    t.owe(2);
    await t.tick();
    t.queued();
    t.store.touch(["stats/1001"]);
    await t.tick();
    expect(t.queued()).toEqual([["stats/1001"]]);
  });

  it("queues again what could not be sent", async () => {
    const t = setup({});
    const keys = t.owe(2);
    const ctx = t.h.context("content");
    const down = { ...ctx, enqueueAll: () => Promise.reject(new Error("queue down")) };
    const connector = createGongConnector({ store: () => asyncGongStore(t.store), passes: [] });
    await expect(connector.handleContent(down, { t: "tick" })).rejects.toThrow("queue down");
    await t.tick();
    expect(t.queued().flat()).toEqual(keys);
  });

  it("queues what the tick's own passes left, even when Gong does not answer", async () => {
    const recent = {
      run: async (): Promise<Step> => {
        t.owe(1);
        throw new Error("no answer");
      },
    };
    const t = setup({ recent });
    await t.tick();
    expect(t.queued()).toEqual([["stats/1000"]]);
  });
});

describe("while readers wait to be applied", () => {
  it("runs every pass: only what they would write there is held back", async () => {
    const t = setup({ recent: { steps: 3, requests: 1 } });
    t.onRequest(() => {
      if (t.ran.at(-1) === "recent 2") t.owe(1, true);
    });
    await t.tick();
    expect(t.steps()).toEqual(["people", "recent 1", "recent 2", "recent 3"]);
    expect(t.queued()).toEqual([["stats/1000"]]);
    await t.tick(["people", "recent"]);
    expect(t.steps()).toEqual(["people", "recent 1", "recent 2", "recent 3"]);
  });

  it("runs no other pass once the users pass failed with readers still owed", async () => {
    let fail = true;
    const run = async ({ store }: PassRun): Promise<Step> => {
      await store.setPeople({ persons: [], profiles: [], workspaces: [] });
      if (fail) throw new Error("crash");
      await store.recomputed();
      return { done: true };
    };
    const t = setup({ recent: {}, people: { run } });
    fail = false;
    await t.tick();
    expect(t.steps()).toEqual(["recent"]);
    fail = true;
    await t.tick(["people", "recent"]);
    expect(t.pass("people")!.error).toBe("crash");
    expect(t.steps()).toEqual([]);
    // The next tick works them out first.
    await t.tick();
    expect(t.store.recomputeOwed()).toBe(false);
    expect(t.steps()).toEqual(["recent"]);
  });

  it("says so when it lasts, and no longer than it does", async () => {
    const t = setup();
    await t.tick();
    const since = t.now();
    t.owe(2, true);
    t.wait(14 * MINUTE);
    expect(t.store.status().held).toBeUndefined();
    t.wait(MINUTE);
    expect(t.store.status().held).toEqual({ spaces: 2, since });
    // It is no failure of any pass.
    expect(t.pass("people")!.error).toBeUndefined();
    for (const key of t.store.toApply(5)) t.store.applied(key, t.store.beginApply(key)!);
    expect(t.store.status().held).toBeUndefined();
    // Another wait counts from its own beginning.
    t.owe(1, true);
    t.wait(14 * MINUTE);
    expect(t.store.status().held).toBeUndefined();
  });

  it("finishes working out readers after a crash, before any content", async () => {
    const t = setup({ recent: {} });
    await t.tick();
    t.steps();
    t.store.setPeople({ persons: [], profiles: [], workspaces: [] });
    expect(waiting(t.store)).toBe(true);
    await t.tick(["recent"]);
    expect(t.store.recomputeOwed()).toBe(false);
    expect(t.steps()).toEqual(["recent"]);
    expect(t.requestedAt).toEqual([]);
  });
});

describe("a space pear says is missing", () => {
  function missing(count = 1) {
    const t = setup({ recent: {} });
    t.store.setPeople({ persons: [], profiles: [], workspaces: [] });
    t.store.recomputed();
    const keys = t.owe(count);
    for (const key of keys) t.store.markMissing(key);
    // As it was found missing: by an apply.
    t.store.queued(t.store.toQueue());
    const made = () =>
      t.h.pear.calls.filter((c) => c.method === "createClosedSpace").length;
    return { ...t, keys, made };
  }

  it("is asked for again at the start of a tick, without Gong or a users pass", async () => {
    const t = missing();
    t.store.pauseUntil(t.now() + DAY);
    await t.tick();
    expect(t.store.missingSpaces()).toEqual([]);
    expect(t.made()).toBe(1);
    expect(t.steps()).toEqual([]);
    expect(t.requestedAt).toEqual([]);
    expect(t.queued()).toEqual([["stats/1000"]]);
  });

  it("is left for an hour while pear refuses it, and does not hold up the others", async () => {
    const t = missing(3);
    const asked: string[] = [];
    let refuse = true;
    const { pear } = t.h.context("content");
    const create = pear.createClosedSpace;
    pear.createClosedSpace = async (type, skey) => {
      asked.push(skey);
      if (refuse && skey === "1001") throw new PearError(403, "NotAuthorized");
      return create(type, skey);
    };
    await t.tick();
    expect(asked).toEqual(["1000", "1001", "1002"]);
    expect(t.store.missingSpaces().map((s) => s.key)).toEqual(["stats/1001"]);
    expect(t.steps()).toEqual(["people", "recent"]);
    expect(t.queued()).toEqual([["stats/1000", "stats/1002"]]);
    t.wait(59 * MINUTE);
    // Applying it again finds it missing again: that asks no sooner.
    t.store.markMissing("stats/1001");
    await t.tick();
    expect(asked).toHaveLength(3);
    refuse = false;
    t.wait(MINUTE);
    await t.tick();
    expect(asked).toHaveLength(4);
    expect(t.store.missingSpaces()).toEqual([]);
  });

  it("is one of at most 100 a tick", async () => {
    const t = missing(130);
    await t.tick();
    expect(t.made()).toBe(100);
    await t.tick();
    expect(t.made()).toBe(130);
  });
});

describe("the work queued", () => {
  it("is a tick, and links with the first", () => {
    const tick = { lane: "content", body: { t: "tick" } };
    expect(poll()).toEqual([tick]);
    expect(crawlStart()).toEqual([
      tick,
      { lane: "access", body: { t: "identities.match" } },
      { lane: "access", body: { t: "identities.access" } },
    ]);
    expect(syncNow()).toEqual([
      { lane: "content", body: { t: "tick", now: ["people", "recent"] } },
    ]);
  });
});

/** ISO time, so long after NOW. */
const iso = (ms: number) => new Date(NOW + ms).toISOString();

/** m1 over r1; "all" sees every call that is not private. */
function company() {
  const gong = new FakeGong();
  gong.workspaces.length = 0;
  gong.addWorkspace({ id: "W1", name: "Main" });
  for (const id of ["m1", "r1", "all"]) {
    const managerId = id === "r1" ? "m1" : undefined;
    gong.addUser({ id, emailAddress: `${id}@example.com`, managerId });
  }
  const profile = (permissionLevel: string, userId: string) => {
    const access = { permissionLevel, teamLeadIds: [] };
    gong.addProfile({ callsAccess: access, insightsAccess: access, userIds: [userId] });
  };
  profile("report-to-them", "m1");
  profile("own", "r1");
  profile("all", "all");
  return gong;
}

describe("with the real passes", () => {
  it("lists them in the order they come in, with their shares", () => {
    expect(PASSES.map((p) => [p.name, p.everyMs / MINUTE, p.share])).toEqual([
      ["people", 60, 400],
      ["recent", 15, 800],
      ["month", 240, 500],
      ["catalog", 1440, 50],
      ["stats", 1440, 350],
      ["coaching", 1440, 350],
      ["scorecards", 15, 350],
      ["tasks", 60, 300],
      ["all", 1440, 600],
      ["firstTasks", 60, 2000],
      ["backfill", Infinity, 2000],
    ]);
    const first = PASSES.filter((p) => p.pool === "firstSync").map((p) => p.name);
    expect(first).toEqual(["firstTasks", "backfill"]);
    const pooled = PASSES.filter((p) => p.pool === "reports").map((p) => p.name);
    expect(pooled).toEqual(["stats", "coaching", "scorecards"]);
  });

  it("mirrors the catalog and tasks", async () => {
    const gong = company();
    gong.settings.keywordTrackers.push({ trackerId: "k", workspaceId: gong.workspaces[0]!.id });
    const [task, flow] = [gong.addTask({ userId: "r1" }), gong.addFlow({})];
    const t = setup(undefined, gong);
    await t.cron(HOUR);
    const readers = (kind: string, id: string) =>
      [...t.h.pear.spaces]
        .filter(([, s]) => s.records.has(`network.habitat.connector.gong.${kind}/${id}`))
        .flatMap(([uri]) => t.h.pear.effectiveReaders(uri));
    expect(readers("task", task)).toEqual([did("r1")]);
    for (const [kind, id] of [["keywordTracker", "k"], ["flow", flow], ["user", "r1"]]) {
      expect(readers(kind!, id!), kind).toEqual(["all", "m1", "r1"].map(did));
    }
    expect(t.store.status().passes.filter((p) => p.error)).toEqual([]);
  });

  it("goes round everyone's tasks over days when they don't fit in one", async () => {
    const gong = company();
    for (let i = 10; i < 17; i++) {
      gong.addUser({ id: `u${i}`, emailAddress: `u${i}@example.com` });
      gong.profiles[1]!.userIds.push(`u${i}`);
    }
    const passes = { people: { run: peoplePass }, tasks: { share: 4, run: tasksPass } };
    const t = setup({ ...passes, firstTasks: { firstSync: true }, backfill: {} }, gong);
    // After the first sync, as if everyone was linked since.
    await t.tick();
    t.wait(DAY);
    const days: string[][] = [];
    for (let day = 0; day < 6; day++) {
      gong.requests.length = 0;
      // One tick has requests enough, and the next would find none left.
      await t.send(poll());
      await t.send(poll());
      days.push(gong.requests.flatMap(({ body }) => body?.filter?.userId ?? []));
      t.wait(DAY);
    }
    const order = ["all", "m1", "r1", ...Array.from({ length: 7 }, (_, i) => `u${i + 10}`)];
    expect(days.map((d) => d.length)).toEqual([4, 4, 4, 4, 4, 4]);
    expect(days.flat()).toEqual([...order, ...order, ...order.slice(0, 4)]);
  });

  it("closes a call made private while a first sync is running", async () => {
    const gong = company();
    gong.pageSize = 2;
    const add = (days: number) => gong.addCall({ started: iso(-days * DAY), primaryUserId: "r1" });
    const [fresh, older] = [add(1), add(20)];
    // Two calls a request: more than the first sync gets through while this runs.
    for (let i = 0; i < 4000; i++) add(35 + i / 40);
    const t = setup(undefined, gong);
    t.store.setSince(iso(-150 * DAY));
    const readers = (id: string) =>
      [...t.h.pear.spaces]
        .filter(([, s]) => s.records.has(`${CALL}/${id}`))
        .map(([uri]) => t.h.pear.effectiveReaders(uri));
    /** Runs the cron until only r1 reads the call; gives when. */
    const closed = async (id: string) => {
      for (;;) {
        await t.cron(1);
        if (JSON.stringify(readers(id)) === JSON.stringify([[did("r1")]])) return t.now();
        expect(t.now()).toBeLessThan(NOW + DAY);
      }
    };
    const monthsLeft = () => {
      const to = Date.parse(t.store.backfilledTo() ?? iso(0));
      return (to - Date.parse(t.store.since())) / (30 * DAY);
    };

    await t.cron(HOUR);
    expect(t.store.status().firstSyncDone).toBe(false);
    for (const id of [fresh, older]) expect(readers(id)).toEqual([["all", "m1", "r1"].map(did)]);

    gong.setPrivate(fresh, true);
    gong.setPrivate(older, true);
    const at = t.now();
    const month = t.store.pass("month")!.startedAt! + 4 * HOUR;
    expect(month).toBeGreaterThan(at);
    expect((await closed(fresh)) - at).toBeLessThanOrEqual(15 * MINUTE);
    expect(readers(older)).toEqual([["all", "m1", "r1"].map(did)]);
    expect(await closed(older)).toBeLessThanOrEqual(month + HOUR);
    // All this while the first sync had 3 months to go.
    expect(monthsLeft()).toBeGreaterThanOrEqual(3);
    expect(t.store.status().firstSyncDone).toBe(false);
  }, 60_000);
});

describe("a connection to another Gong company", () => {
  /** Someone who sees all, over a manager, over a rep, by ids that begin with the prefix. */
  const people = (gong: FakeGong, prefix: string) => {
    gong.addWorkspace({ id: `${prefix}W`, name: "Main" });
    for (const [name, above, level] of [
      ["boss", undefined, "all"],
      ["mid", "boss", "report-to-them"],
      ["rep", "mid", "own"],
    ] as const) {
      const id = `${prefix}${name}`;
      gong.addUser({
        id,
        emailAddress: `${id}@example.com`,
        ...(above && { managerId: `${prefix}${above}` }),
      });
      const access = { permissionLevel: level, teamLeadIds: [] };
      gong.addProfile({
        userIds: [id],
        callsAccess: access,
        coachingAccess: access,
        insightsAccess: access,
      });
    }
  };
  /** A call every 10 days, the first this many days ago. */
  const calls = (gong: FakeGong, prefix: string, first: number) => {
    for (let days = first; days > 0; days -= 10) {
      gong.addCall({
        id: `${prefix}${days}`,
        started: iso(-days * DAY),
        primaryUserId: `${prefix}rep`,
      });
    }
  };
  function connected() {
    const gong = new FakeGong();
    gong.workspaces.length = 0;
    people(gong, "a");
    calls(gong, "a", 351);
    const t = setup(undefined, gong);
    return {
      ...t,
      /** The connection is another company's. The links of the first one's users stay. */
      switchTo(prefix: string) {
        for (const list of [gong.workspaces, gong.users, gong.profiles, gong.calls]) list.length = 0;
        people(gong, prefix);
        const links = gong.users.map(({ id }) => [id, did(id)]);
        t.h.state.addIdentities(Object.fromEntries(links));
        calls(gong, prefix, 351);
      },
      ids: (kind: string) =>
        [...t.h.pear.spaces.values()]
          .flatMap((space) => [...space.records.keys()])
          .filter((key) => key.startsWith(`network.habitat.connector.gong.${kind}/`))
          .map((key) => key.slice(key.indexOf("/") + 1)),
      /** The spaces that a user of the company with this prefix reads. */
      readBy: (prefix: string) =>
        [...t.h.pear.spaces.keys()].filter(
          (uri) =>
            !uri.includes(".identities/") &&
            t.h.pear.effectiveReaders(uri).some((reader) => reader.startsWith(did(prefix))),
        ),
    };
  }

  it("reads all its history, and takes out the calls and readers of the first", async () => {
    const t = connected();
    await t.cron(DAY);
    expect(t.store.status().firstSyncDone).toBe(true);
    expect(t.ids("interactionStats").length).toBeGreaterThan(10);
    const months = t.store.fixedMonths("stats", []);
    expect(months).toHaveLength(12);

    t.switchTo("b");
    t.wait(HOUR);
    await t.send(poll());
    await t.send(poll());
    expect(t.readBy("a")).toEqual([]);
    expect(t.store.status().firstSyncDone).toBe(false);

    await t.cron(DAY);
    expect(t.store.status().firstSyncDone).toBe(true);
    const callIds = t.ids("call");
    expect(callIds).toHaveLength(36);
    expect(callIds.every((id) => id.startsWith("b"))).toBe(true);
    expect(t.store.fixedMonths("stats", [])).toEqual(months);
    const has = (kind: string, user: string, month: string) =>
      t.ids(kind).some((id) => id.includes(user) && id.includes(month));
    // The first call was in January.
    for (const month of months.filter((m) => m >= "2026-01")) {
      expect(has("interactionStats", "brep", month), month).toBe(true);
      expect(has("coaching", "bmid", month), month).toBe(true);
    }
    expect(t.readBy("a")).toEqual([]);
    expect(t.readBy("b")).not.toEqual([]);
  }, 60_000);

  it("takes out also those from before the date now chosen", async () => {
    const t = connected();
    await t.cron(6 * HOUR);
    expect(t.ids("call")).toContain("a351");
    t.store.setSince(iso(-30 * DAY));
    t.switchTo("b");
    t.wait(HOUR);
    await t.cron(2 * DAY);
    expect(t.ids("call").filter((id) => id.startsWith("a"))).toEqual([]);
  }, 60_000);

  it("brings none of its own calls from before the date now chosen", async () => {
    const t = connected();
    await t.cron(6 * HOUR);
    t.store.setSince(iso(-30 * DAY));
    t.switchTo("b");
    t.wait(HOUR);
    await t.cron(2 * DAY);
    expect(t.store.status().firstSyncDone).toBe(true);
    expect(t.ids("call").sort()).toEqual(["b1", "b11", "b21"]);
  }, 60_000);

  it.each(["fails", "has no users"])("is not seen in an answer that %s", async (how) => {
    const t = connected();
    await t.cron(6 * HOUR);
    const month = t.store.pass("month");
    const [fixed, back] = [t.store.fixedMonths("stats", []), t.store.backfilledTo()];
    t.onRequest((path) => {
      if (!path.startsWith("/v2/users")) return;
      return how === "fails"
        ? new Response("{}", { status: 500 })
        : new Response(JSON.stringify({ users: [] }));
    });
    await t.tick(["people"]);
    expect(t.pass("people")!.error === undefined).toBe(how !== "fails");
    expect(t.store.status().firstSyncDone).toBe(true);
    expect(t.store.backfilledTo()).toBe(back);
    expect(t.store.fixedMonths("stats", [])).toEqual(fixed);
    expect(t.store.pass("month").startedAt).toBeGreaterThanOrEqual(month.startedAt!);
  }, 60_000);

  it("begins every pass anew, also in the tick that finds out", async () => {
    let workspace = "W1";
    const run = async ({ store }: PassRun): Promise<Step> => {
      const persons = [{ id: `${workspace}rep`, active: true }];
      await store.setPeople({ persons, profiles: [], workspaces: [workspace] });
      await store.recomputed();
      t.ran.push("people");
      return { done: true };
    };
    const t = setup({ people: { everyMs: HOUR, run }, recent: { steps: 9, requests: 40 }, all: {} });
    await t.tick();
    await t.tick();
    expect(t.steps()).toEqual(["people", "recent 1", "recent 2"]);
    workspace = "W9";
    t.wait(HOUR);
    await t.tick();
    await t.tick();
    expect(t.steps()).toEqual(["people", "recent 1", "recent 2"]);
  });
});

describe("the passes of the first sync", () => {
  const POOL = { pool: "firstSync", share: 100, firstSync: true };

  it("take turns within their share, one alone when the other can't go on", async () => {
    const firstTasks = { ...POOL, everyMs: HOUR, requests: 1, steps: 20 };
    const backfill = { ...POOL, everyMs: Infinity, requests: 3, steps: 1e9 };
    const t = setup({ firstTasks, backfill });
    // Also across ticks, of which each ends after 40 requests.
    for (let i = 0; i < 3; i++) await t.tick();
    const names = t.steps().slice(1).map((step) => step.split(" ")[0]);
    for (let i = 0; i < 40; i++) expect(names[i]).toBe(i % 2 ? "backfill" : "firstTasks");
    expect(new Set(names.slice(40))).toEqual(new Set(["backfill"]));
    expect(t.store.status().requestsToday).toBe(100);
  });

  it("do not wait for one that failed", async () => {
    const run = async () => {
      throw new Error("no");
    };
    const firstTasks = { ...POOL, everyMs: HOUR, run };
    const backfill = { ...POOL, everyMs: Infinity, requests: 1, steps: 5 };
    const t = setup({ firstTasks, backfill });
    await t.tick();
    expect(t.steps()).toHaveLength(6);
    expect(t.store.status().firstSyncDone).toBe(false);
  });

  it("run until both have ended once: then the first tasks never come again", async () => {
    const firstTasks = { ...POOL, everyMs: HOUR };
    const backfill = { ...POOL, everyMs: Infinity, requests: 1, steps: 100 };
    const t = setup({ firstTasks, backfill });
    await t.tick();
    expect(t.steps()).toContain("firstTasks");
    expect(t.store.status().firstSyncDone).toBe(false);
    t.wait(HOUR);
    await t.tick();
    expect(t.steps()).toContain("firstTasks");
    t.wait(DAY);
    await t.tick();
    expect(t.store.status().firstSyncDone).toBe(true);
    t.steps();
    t.wait(DAY);
    await t.tick();
    expect(t.steps()).toEqual(["people"]);
    t.store.setSince("2020-01-01T00:00:00Z");
    await t.tick();
    const steps = t.steps().map((step) => step.split(" ")[0]);
    expect(steps).toContain("backfill");
    expect(steps).not.toContain("firstTasks");
  });

  it("stay open for a run under way when the other ends, and never open again", async () => {
    const firstTasks = { ...POOL, share: 1000, everyMs: HOUR, requests: 1, steps: 60 };
    const backfill = { ...POOL, share: 1000, everyMs: Infinity, requests: 1, steps: 70 };
    const t = setup({ firstTasks, backfill });
    const state = () => {
      const row = (name: PassName) => t.store.pass(name);
      return [row("backfill").finishedAt !== undefined, row("firstTasks").run !== undefined];
    };
    // Its second run is on its way when backfill ends.
    while (!state()[0]) {
      await t.tick();
      if (t.store.pass("firstTasks").finishedAt) t.wait(HOUR);
    }
    expect(state()).toEqual([true, true]);
    expect(t.store.status().firstSyncDone).toBe(false);
    t.steps();
    while (state()[1]) await t.tick();
    expect(t.steps()).toContain("firstTasks 60");
    expect(t.store.status().firstSyncDone).toBe(true);

    // Nor by a backfill under way again.
    t.store.setSince("2020-01-01T00:00:00Z");
    t.wait(DAY);
    await t.tick();
    expect(state()).toEqual([true, false]);
    expect(t.store.pass("backfill").run).toBeDefined();
    expect(t.store.firstSyncOpen()).toBe(false);
    await t.tick();
    expect(t.steps().filter((step) => step.startsWith("firstTasks"))).toEqual([]);
  });

  it("reads all linked after its first run from the first sync's share", async () => {
    const gong = company();
    for (let i = 10; i < 50; i++) {
      gong.addUser({ id: `u${i}`, emailAddress: `u${i}@example.com` });
      gong.profiles[1]!.userIds.push(`u${i}`);
    }
    const of = { ...POOL, share: 20 };
    const t = setup(
      {
        people: { run: peoplePass },
        tasks: { share: 3, everyMs: HOUR, run: tasksPass },
        firstTasks: { ...of, everyMs: HOUR, run: firstTasksPass },
        backfill: { ...of, everyMs: Infinity, requests: 1, steps: 30 },
      },
      gong,
    );
    t.h.state.setIdentities({ all: did("all") });
    await t.send(poll());
    t.h.state.setIdentities(Object.fromEntries(gong.users.map(({ id }) => [id, did(id)])));
    // 43 lists and 30 steps of backfill, at 20 a day.
    for (let day = 0; day < 5; day++) {
      t.wait(HOUR);
      await t.send(poll());
      t.wait(DAY - HOUR);
      await t.send(poll());
    }
    expect(t.store.taskLists()).toHaveLength(43);
    expect(t.store.status().firstSyncDone).toBe(true);
  });

  it("look once more for those linked just before backfill ended", async () => {
    const gong = company();
    const t = setup(
      {
        people: { run: peoplePass },
        tasks: { share: 1, everyMs: HOUR, run: tasksPass },
        firstTasks: { ...POOL, everyMs: HOUR, run: firstTasksPass },
        backfill: { ...POOL, everyMs: Infinity, requests: 1, steps: 45 },
      },
      gong,
    );
    t.h.state.setIdentities({ all: did("all") });
    await t.send(poll());
    expect(t.store.pass("firstTasks").run).toBeUndefined();
    t.h.state.setIdentities(Object.fromEntries(gong.users.map(({ id }) => [id, did(id)])));
    t.wait(5 * MINUTE);
    await t.send(poll());
    // At once, so that the first sync is not an hour longer for it.
    expect(t.store.taskLists().map((list) => list.user).sort()).toEqual(["all", "m1", "r1"]);
    expect(t.store.status().firstSyncDone).toBe(true);
  });

  it("take back an error left by the last run", async () => {
    let runs = 0;
    const run = async (): Promise<Step> => {
      // Again as backfill ends, when it is run once more.
      if (++runs === 2 || runs === 3) throw new Error("pear failed");
      return { done: true };
    };
    const firstTasks = { ...POOL, everyMs: HOUR, run };
    const backfill = { ...POOL, everyMs: Infinity, requests: 1, steps: 45 };
    const t = setup({ firstTasks, backfill });
    await t.tick();
    t.wait(HOUR);
    await t.tick();
    expect(t.pass("firstTasks")!.error).toBe("pear failed");
    // Backfill has ended, but what that run was to read is not read yet.
    expect(t.store.pass("backfill").finishedAt).toBeDefined();
    expect(t.store.status().firstSyncDone).toBe(false);
    t.wait(HOUR);
    await t.tick();
    expect(t.pass("firstTasks")!.error).toBeUndefined();
    expect(t.store.status().firstSyncDone).toBe(true);
    t.wait(DAY);
    await t.tick();
    expect(runs).toBe(4);
  });
});

describe("a pass that needs much of its share", () => {
  /** The longest time between two starts of the pass, in minutes. */
  const longestGap = (t: ReturnType<typeof setup>, name: PassName, from: number) => {
    const at = t.ranAt.filter((r) => r.name === name && r.at >= from).map((r) => r.at);
    return Math.max(...[...at.slice(1), t.now()].map((next, i) => next - at[i]!)) / MINUTE;
  };

  it.each([
    [16, 60],
    [40, 144],
    [80, 288],
  ])("runs people evenly over the day at %i requests a pass", async (requests, every) => {
    const t = setup({ people: { everyMs: HOUR, share: 400, requests, spread: true } });
    await t.cron(12 * HOUR);
    const midnight = t.now();
    await t.cron(2 * DAY);
    // At the cron's next tick, and the passes take a minute or two themselves.
    expect(longestGap(t, "people", midnight)).toBeLessThanOrEqual(every + 7);
  });

  it.each([
    // [requests a pass, runs of the ten asked for, the longest gap in minutes]
    [16, 4, 72],
    [40, 2, 152],
    [80, 1, 303],
  ])("at %i requests, asked for ten times: %i run at once", async (requests, runs, gap) => {
    const t = setup({ people: { everyMs: HOUR, share: 400, requests, spread: true } });
    await t.cron(12 * HOUR);
    const midnight = t.now();
    await t.cron(9 * HOUR);
    const before = t.ranAt.length;
    let atOnce = 0;
    for (let i = 0; i < 10; i++) {
      const steps = t.ranAt.length;
      await t.send(syncNow());
      if (t.ranAt.length > steps) atOnce++;
      t.wait(MINUTE);
    }
    expect(atOnce).toBe(runs);
    expect(t.ranAt.length - before).toBe(runs);
    // At least half the share, less one run, is left for the rest of the day.
    expect(t.store.spent().people).toBeLessThan(200 + requests);
    await t.cron(DAY);
    expect(longestGap(t, "people", midnight)).toBeLessThanOrEqual(gap);
    const days = [midnight, midnight + DAY].map(
      (from) => t.requestedAt.filter((at) => at >= from && at < from + DAY).length,
    );
    expect(Math.max(...days)).toBeLessThan(400 + requests);
  });

  it("counts every request of a run of many steps, over several ticks", async () => {
    const month = { everyMs: HOUR, share: 480, requests: 20, steps: 5, spread: true };
    const t = setup({ month });
    await t.cron(12 * HOUR);
    const from = t.now();
    await t.cron(DAY);
    const starts = t.ran.filter((step) => step === "month 1").length;
    // 100 requests of 480: every 4.8 hours, for 36 hours.
    expect(starts).toBeGreaterThanOrEqual(7);
    expect(starts).toBeLessThanOrEqual(9);
    expect(t.requestedAt.filter((at) => at >= from).length).toBeLessThanOrEqual(480);
  });

  it("counts what the next run asks for again, not what was read of new calls", async () => {
    let read = 50;
    let runs = 0;
    const run = async ({ client }: PassRun): Promise<Step> => {
      runs++;
      await client.calls({ from: iso(-DAY), to: iso(0) }, false);
      for (; read > 0; read--) {
        await client.callsById([`1${read}`], true);
        await client.transcripts([`1${read}`]);
      }
      return { done: true };
    };
    const t = setup({ recent: { everyMs: HOUR, share: 200, spread: true, run } });
    await t.cron(6 * HOUR);
    expect(runs).toBe(6);
  });

  it("runs evenly to the end of the day when it reads as many calls by id each time", async () => {
    const run = async ({ client }: PassRun): Promise<Step> => {
      for (let i = 0; i < 8; i++) await client.calls({ from: iso(-DAY), to: iso(0) }, false);
      for (let i = 0; i < 8; i++) await client.callsById(["1"], true);
      t.ranAt.push({ name: "recent", at: t.now() });
      return { done: true };
    };
    const t = setup({ recent: { everyMs: 15 * MINUTE, share: 800, spread: true, run } });
    await t.cron(12 * HOUR);
    const midnight = t.now();
    await t.cron(DAY);
    // 16 requests of 800: every 29 minutes, at the cron's next tick.
    expect(longestGap(t, "recent", midnight)).toBeLessThanOrEqual(32);
  });

  it("lasts the day too when every run fails", async () => {
    const run = async ({ client }: PassRun): Promise<Step> => {
      for (let i = 0; i < 80; i++) await client.workspaces();
      throw new Error("broken");
    };
    const t = setup({ people: { everyMs: HOUR, share: 400, spread: true, run } });
    await t.cron(12 * HOUR);
    const from = t.now();
    await t.cron(DAY);
    const at = [...t.requestedAt.filter((ms) => ms >= from), t.now()];
    expect(Math.max(...at.slice(1).map((ms, i) => ms - at[i]!))).toBeLessThan(5 * HOUR);
  });

  it("is so for people, recent and month", () => {
    const spread = PASSES.filter((p) => p.spread).map((p) => p.name);
    expect(spread).toEqual(["people", "recent", "month"]);
  });

  it("says when it has no requests left today, and no longer than that", async () => {
    const t = setup({ recent: { share: 5, steps: 9, requests: 2 }, month: { requests: 1 } });
    await t.tick();
    expect(t.pass("recent")).toEqual({ name: "recent", noRequestsLeft: true });
    expect(t.pass("month")!.noRequestsLeft).toBeUndefined();
    t.wait(12 * HOUR);
    expect(t.pass("recent")).toEqual({ name: "recent" });
  });
});

describe("status", () => {
  it("shows a pause of Gong's with its end", async () => {
    const t = setup({ recent: { requests: 1 } });
    t.onRequest(() => {
      throw new RateLimited(600);
    });
    await t.tick();
    expect(t.store.status().pause).toEqual({ by: "gong", until: t.now() + 600_000 });
    t.wait(600_000);
    expect(t.store.status().pause).toBeUndefined();
  });

  it("shows a pause of pear's, during which pear is not asked for missing spaces", async () => {
    const recent = {
      run: async () => {
        throw new PearError(429, "RateLimitExceeded");
      },
    };
    const t = setup({ recent });
    await t.tick();
    const { by, until } = t.store.status().pause!;
    expect(by).toBe("pear");
    expect(until).toBeGreaterThan(t.now());
    expect(until).toBeLessThan(t.now() + 5 * MINUTE);
    t.store.setPeople({ persons: [], profiles: [], workspaces: [] });
    t.store.recomputed();
    for (const key of t.owe(1)) t.store.markMissing(key);
    await t.tick();
    expect(t.h.pear.calls).toEqual([]);
    t.wait(until - t.now());
    await t.tick();
    expect(t.h.pear.calls).toHaveLength(1);
  });
});

describe("a pause of pear's during one of Gong's", () => {
  it("does not end Gong's", async () => {
    const t = setup({});
    t.store.pauseUntil(t.now() + 5 * HOUR);
    t.store.setPeople({ persons: [], profiles: [], workspaces: [] });
    t.store.recomputed();
    for (const key of t.owe(1)) t.store.markMissing(key);
    t.h.context("content").pear.createClosedSpace = async () => {
      throw new PearError(429, "RateLimitExceeded");
    };
    const until = t.now() + 5 * HOUR;
    await t.tick();
    expect(t.store.status().pause).toEqual({ by: "gong", until });
    await t.cron(4 * HOUR);
    expect(t.steps()).toEqual([]);
  });
});

describe("after a reconnect", () => {
  it.each([new ConnectionUnavailable("reconnect"), new PearError(403, "NotAuthorized")])(
    "syncNow runs every pass that failed with %s at once, and no other",
    async (err) => {
      const t = setup({ recent: {}, month: { requests: 1 }, all: { requests: 1 }, stats: {} });
      t.onRequest(() => {
        if (t.ran.at(-1) === "month") throw err;
        return new Response("{}", { status: 500 });
      });
      await t.tick();
      t.onRequest(() => t.ran.at(-1) === "all" && new Response("{}", { status: 500 }));
      await t.tick();
      expect(t.steps()).toEqual(["people", "recent", "month", "all", "stats"]);
      t.onRequest(() => {});
      await t.tick(["people", "recent"]);
      // Not all: Gong failed that one, and connecting again changes nothing about it.
      expect(t.steps()).toEqual(["people", "recent", "month"]);
      await t.tick();
      expect(t.steps()).toEqual([]);
    },
  );

  it("syncNow also runs what Gong itself refused the connection for", async () => {
    const t = setup({ month: { requests: 1 }, all: { requests: 1 } });
    t.onRequest(() => new Response("{}", { status: t.ran.at(-1) === "month" ? 401 : 403 }));
    await t.tick();
    expect(t.steps()).toEqual(["people", "month", "all"]);
    t.onRequest(() => {});
    await t.tick(["people", "recent"]);
    expect(t.steps()).toEqual(["people", "month"]);
  });

  it("status says which passes pear refused the connection for", async () => {
    const t = setup({ month: { requests: 1 }, all: { requests: 1 } });
    t.onRequest(() => {
      if (t.ran.at(-1) === "month") return new Response("{}", { status: 401 });
      throw new ConnectionUnavailable("reconnect");
    });
    await t.tick();
    // Not a 401 of Gong's: what it said is told instead.
    expect(t.pass("month")).toEqual({ name: "month", error: expect.stringContaining("HTTP 401") });
    expect(t.pass("all")).toEqual({ name: "all", error: expect.any(String), refused: true });
    t.onRequest(() => {});
    await t.tick(["people"]);
    expect(t.pass("all")).not.toHaveProperty("refused");
  });
});

/** Two reps under no one; "all" sees every call that is not private. */
function twoReps() {
  const gong = company();
  gong.addUser({ id: "r2", emailAddress: "r2@example.com" });
  gong.profiles[1]!.userIds.push("r2");
  return gong;
}

/** A company synced once, by the real passes, and what to do to it. */
async function synced(gong = twoReps()) {
  const t = setup(undefined, gong);
  t.store.setSince(iso(-30 * DAY));
  const add = (user: string, days = 1, more: object = {}) =>
    gong.addCall({
      started: new Date(t.now() - days * DAY).toISOString(),
      primaryUserId: user,
      transcript: "hello",
      ...more,
    });
  const calls = { a: add("r1"), b: add("r1"), c: add("r2") };
  await t.cron(30 * MINUTE);
  const where = (id: string, collection = CALL) =>
    [...t.h.pear.spaces].filter(([, s]) => s.records.has(`${collection}/${id}`)).map(([u]) => u);
  const readers = (id: string) => t.h.pear.effectiveReaders(where(id)[0]!);
  return {
    ...t,
    add,
    calls,
    where,
    readers,
    /** The cron, though some of what is queued fails: gives the failures. */
    async failing(ms: number) {
      const failures: unknown[] = [];
      for (const end = t.now() + ms; t.now() < end; ) {
        const next = t.now() + 5 * MINUTE;
        for (const { lane, body } of poll()) t.h.enqueue(lane, body);
        await t.h.drain();
        failures.push(...t.h.failures.splice(0).map((f) => f.error));
        t.wait(Math.max(0, next - t.now()));
      }
      return failures;
    },
  };
}

describe("spaces that went missing in pear", () => {
  const TRANSCRIPT = CALL.replace(/call$/, "transcript");

  it.each([1, 5])("%i of them hold recent up for one tick", async (count) => {
    const gong = twoReps();
    const users = Array.from({ length: count }, (_, i) => `x${i}`);
    for (const id of users) gong.addUser({ id, emailAddress: `${id}@example.com` });
    gong.profiles[1]!.userIds.push(...users);
    for (const primaryUserId of users) gong.addCall({ started: iso(-DAY), primaryUserId });
    const t = await synced(gong);
    const lost = gong.calls.slice(0, count).map((c) => c.metaData.id);
    for (const id of lost) t.h.pear.spaces.delete(t.where(id)[0]!);
    for (const call of gong.calls) call.content = { brief: "Changed." };
    const last = t.add("r2", 0.5);
    t.wait(15 * MINUTE);
    await t.send(poll());
    // The rest was written though pear lacked those.
    expect(t.where(last)).toHaveLength(1);
    expect(t.pass("recent")!.error).toContain("SpaceNotFound");
    expect(t.store.missingSpaces()).toHaveLength(count);
    t.wait(5 * MINUTE);
    await t.send(poll());
    expect(t.store.missingSpaces()).toEqual([]);
    expect(t.pass("recent")!.error).toBeUndefined();
    await t.cron(20 * MINUTE);
    for (const id of lost) expect(t.where(id)).toHaveLength(1);
  });

  it("hold it up for an hour when pear refuses to make one", async () => {
    const t = await synced();
    t.h.pear.spaces.delete(t.where(t.calls.a)[0]!);
    t.gong.calls[0]!.content = { brief: "Changed." };
    const { pear } = t.h.context("content");
    pear.createRelationSpace = async () => {
      throw new PearError(403, "NotAuthorized");
    };
    t.wait(15 * MINUTE);
    await t.send(poll());
    const finished = t.pass("recent")!.finishedAt;
    expect(t.pass("recent")!.error).toContain("SpaceNotFound");
    await t.cron(50 * MINUTE);
    expect(t.pass("recent")!.finishedAt).toBe(finished);
    await t.cron(20 * MINUTE);
    // Then it leaves that space out, and goes on.
    expect(t.pass("recent")!.finishedAt).toBeGreaterThan(finished!);
    expect(t.pass("recent")!.error).toBeUndefined();
  });

  it("hold it up for an hour when the same one goes missing again right away", async () => {
    let runs = 0;
    const run = async ({ ctx, store }: PassRun): Promise<Step> => {
      runs++;
      const rules = new Rules((await store.people())!);
      const spec = { kind: "stats" as const, user: "1000" };
      await placeAll(ctx, store, rules, [{ collection: CALL, id: "c", spec, value: { runs } }]);
      return { done: true };
    };
    const t = setup({ recent: { run, everyMs: 15 * MINUTE } });
    t.store.setPeople({ persons: [], profiles: [], workspaces: [] });
    await t.cron(5 * MINUTE);
    expect(runs).toBe(1);
    const lose = () => t.h.pear.spaces.clear();
    lose();
    // Fails; made again, but held until its readers are applied; fails again.
    const at: number[] = [];
    await t.cron(45 * MINUTE, () => {
      if (t.pass("recent")!.error) at.push(runs);
      else if (t.store.toApply(1).length === 0) lose();
    });
    const failed = runs;
    expect(at.length).toBeGreaterThan(1);
    await t.cron(30 * MINUTE);
    expect(runs).toBe(failed);
    await t.cron(40 * MINUTE);
    expect(runs).toBeGreaterThan(failed);
  });

  it("have the transcripts beside the calls again too", async () => {
    const t = await synced();
    t.h.pear.spaces.delete(t.where(t.calls.a)[0]!);
    t.gong.calls[0]!.content = { brief: "Changed." };
    await t.cron(HOUR);
    for (const id of [t.calls.a, t.calls.b]) expect(t.where(id, TRANSCRIPT)).toHaveLength(1);
  });
});

describe("a space whose readers pear refuses to change", () => {
  const TRANSCRIPT = CALL.replace(/call$/, "transcript");

  /** "all" lost their access, but pear never says so of who sees r1's calls. */
  async function refused() {
    const t = await synced();
    const { pear } = t.h.context("access");
    const set = pear.setMembers;
    let refuse = true;
    pear.setMembers = async (space, readers, guard) => {
      if (refuse && space.endsWith("coverage/W1:r1")) throw new PearError(500, "ServerError");
      return set(space, readers, guard);
    };
    t.gong.profiles[2]!.userIds = [];
    await t.failing(HOUR);
    expect(t.readers(t.calls.a)).toContain(did("all"));
    expect(t.readers(t.calls.c)).toEqual([did("r2")]);
    return { ...t, accept: () => (refuse = false) };
  }

  it("keeps new records out, and stops nothing else", async () => {
    const t = await refused();
    const { a, b, c } = t.calls;
    const old = t.where(a);
    t.gong.setPrivate(a, true);
    t.gong.setPrivate(c, true);
    t.gong.calls.find((x) => x.metaData.id === b)!.content = { brief: "Secret." };
    const [held, free] = [t.add("r1", 0.5), t.add("r2", 0.5)];
    await t.failing(20 * MINUTE);
    // Those made private left, and that very space too.
    expect(t.readers(a)).toEqual([did("r1")]);
    expect(t.readers(c)).toEqual([did("r2")]);
    for (const id of [a, c]) expect(t.where(id, TRANSCRIPT)).toEqual(t.where(id));
    expect(t.where(b)).toEqual(old);
    expect(JSON.stringify([...t.h.pear.spaces.get(old[0]!)!.records])).not.toContain("Secret");
    expect(t.where(held)).toEqual([]);
    expect(t.where(free)).toHaveLength(1);
    expect(t.where(free, TRANSCRIPT)).toHaveLength(1);
    for (const name of ["people", "recent"] as const) {
      expect(t.now() - t.pass(name)!.finishedAt!).toBeLessThan(HOUR + 20 * MINUTE);
    }

    t.accept();
    await t.failing(40 * MINUTE);
    expect(t.where(held)).toEqual(old);
    expect(t.where(held, TRANSCRIPT)).toEqual(old);
    expect(JSON.stringify([...t.h.pear.spaces.get(old[0]!)!.records])).toContain("Secret");
    expect(t.readers(held)).toEqual(["m1", "r1"].map(did));
  });

  it("has what is held back neither fetched again and again, nor taken for gone", async () => {
    const t = await refused();
    const [held, old] = [t.add("r1", 0.5), t.add("r1", 10)];
    t.gong.requests.length = 0;
    await t.failing(10 * HOUR);
    const byId = t.gong.requests.filter((r) =>
      [held, old].some((id) => r.body?.filter?.callIds?.includes(id)),
    );
    expect(byId).toEqual([]);
    expect(t.store.call([held, old])).toHaveLength(2);
    expect(t.where(held)).toEqual([]);
    t.accept();
    await t.failing(5 * HOUR);
    for (const id of [held, old]) expect(t.where(id, TRANSCRIPT)).toHaveLength(1);
  });

  it("has what changed meanwhile read once it is over, though no longer recent", async () => {
    const t = await refused();
    const { b } = t.calls;
    t.gong.calls.find((x) => x.metaData.id === b)!.content = { brief: "Secret." };
    await t.failing(2 * DAY);
    const record = () => JSON.stringify(t.h.pear.records(t.where(b)[0]!, CALL).get(b));
    expect(record()).not.toContain("Secret");
    t.accept();
    await t.failing(6 * HOUR);
    expect(record()).toContain("Secret");
  });

  it("is counted in status after 15 minutes, with those read through it", async () => {
    const t = await refused();
    const { spaces, since } = t.store.status().held!;
    expect(spaces).toBe(2);
    expect(new Date(since).toISOString()).toMatch(/^2026-12-20T1\d:/);
    t.accept();
    await t.failing(20 * MINUTE);
    expect(t.store.status().held).toBeUndefined();
    t.owe(1, true);
    t.wait(14 * MINUTE);
    expect(t.store.status().held).toBeUndefined();
    t.wait(MINUTE);
    expect(t.store.status().held).toMatchObject({ spaces: 1 });
  });
});

describe("any order of changes, and of what pear refuses", () => {
  it.each([1, 2, 3, 4, 5, 6])("lets nobody read what they should not (%i)", async (seed) => {
    let state = seed * 7919;
    const random = (n: number) => (state = (state * 48271) % 2147483647) % n;
    const t = await synced();
    const access = t.h.context("access").pear;
    let refuse = true;
    for (const name of ["setMembers", "setReadRelations"] as const) {
      const give = access[name] as (...args: unknown[]) => Promise<boolean>;
      (access as Record<string, unknown>)[name] = async (...args: unknown[]) => {
        // Before or after pear did it.
        const how = refuse ? random(4) : 3;
        if (how === 0) throw new PearError(500, "ServerError");
        const given = await give(...args);
        if (how === 1) throw new PearError(500, "ServerError");
        return given;
      };
    }
    const all = t.gong.profiles[2]!;
    const kinds = ["PUBLIC", "MANAGERS", "MANAGERS_AND_REVIEWEE", "PRIVATE"];
    const anyKind = () => ({ visibilityType: kinds[random(kinds.length)]! });
    const change = [
      () => t.add(random(2) ? "r1" : "r2", random(20) / 10),
      () => (all.userIds = all.userIds.length > 0 ? [] : ["all"]),
      () => {
        const call = t.gong.calls[random(t.gong.calls.length)]!;
        t.gong.setPrivate(call.metaData.id, random(2) === 0);
      },
      () => {
        const call = t.gong.calls[random(t.gong.calls.length)]!;
        // Of older calls, a change of content is not looked for.
        if (t.now() - Date.parse(call.metaData.started) > 1.9 * DAY) return;
        call.content = { brief: `v${random(1e6)}` };
      },
      () => {
        const { id, primaryUserId } = t.gong.calls[random(t.gong.calls.length)]!.metaData;
        const names = { reviewedUserId: primaryUserId, reviewerUserId: "m1" };
        t.gong.addScorecard({ callId: id, ...names, ...anyKind() });
        t.store.makeDue("scorecards");
      },
      () => {
        const cards = t.gong.scorecards;
        if (cards.length > 0) Object.assign(cards[random(cards.length)]!, anyKind());
        t.store.makeDue("scorecards");
      },
      () => {
        // Deleted by someone, and found so: else nothing makes it again until it is written to.
        const kind = (["calls", "stats", "scorecards"] as const)[random(3)]!;
        const spaces = t.store.spaces(kind);
        if (spaces.length === 0) return;
        const { key } = spaces[random(spaces.length)]!;
        t.h.pear.spaces.delete(spaceOf(t.h.group, key));
        t.store.markMissing(key);
      },
    ];
    // watchPuts looks at every write.
    for (let i = 0; i < 40; i++) {
      change[random(change.length)]!();
      await t.failing(15 * MINUTE);
    }
    refuse = false;
    await t.failing(12 * HOUR);
    for (const name of ["scorecards", "stats"]) t.store.makeDue(name);
    await t.failing(HOUR);
    expect(waiting(t.store)).toBe(false);
    for (const { metaData, content } of t.gong.calls) {
      const { id, isPrivate, primaryUserId } = metaData as Record<string, any>;
      expect(t.where(id), id).toHaveLength(1);
      expect(JSON.stringify(t.h.pear.records(t.where(id)[0]!, CALL).get(id))).toContain(
        JSON.stringify(content),
      );
      const others = isPrivate ? [] : [...(primaryUserId === "r1" ? ["m1"] : []), ...all.userIds];
      expect(t.readers(id), id).toEqual([primaryUserId, ...others].map(did).sort());
    }
    expect(t.gong.scorecards.length).toBeGreaterThan(0);
    for (const card of t.gong.scorecards) {
      const { answeredScorecardId: id, visibilityType, callId } = card;
      const [uri, ...more] = t.where(id, CALL.replace(/call$/, "answeredScorecard"));
      expect(more).toEqual([]);
      const named: Record<string, string[]> = {
        PUBLIC: ["all", "m1", "r1", "r2"],
        MANAGERS: ["m1"],
        MANAGERS_AND_REVIEWEE: ["m1", card.reviewedUserId as string],
        PRIVATE: ["m1"],
      };
      const who = named[visibilityType as string]!.map(did);
      const want = t.readers(callId).filter((reader) => who.includes(reader));
      expect(t.h.pear.effectiveReaders(uri!), id).toEqual(want);
    }
    for (const { key, spec } of t.store.spaces("stats")) {
      const { user } = spec as { user: string };
      const want = [user, ...(user === "r1" ? ["m1"] : []), ...all.userIds].map(did).sort();
      expect(t.h.pear.effectiveReaders(spaceOf(t.h.group, key)), key).toEqual(want);
    }
  }, 60_000);
});

/** A promise, and what ends it. */
function gate() {
  let open = () => {};
  const passed = new Promise<void>((resolve) => (open = resolve));
  return { open, passed };
}

/** Lets everything run that waits for no gate. */
const settle = () => new Promise<void>((resolve) => setImmediate(resolve));

describe("applies that overlap a change of readers", () => {
  it("never leave the older readers, whichever began or landed first", async () => {
    const t = await synced();
    const key = "coverage/W1:r1";
    const members = () => t.h.pear.effectiveReaders(spaceOf(t.h.group, key));
    expect(members()).toEqual(["all", "m1", "r1"].map(did));
    t.store.touch([key]);

    // B has begun, but not read the readers.
    const [b, a] = [gate(), gate()];
    let first = true;
    t.onStore((method) => {
      if (method !== "beginApply" || !first) return;
      first = false;
      return b.passed;
    });
    const doneB = t.apply(key);
    await settle();
    // A has read the old ones, and is about to ask pear.
    const { pear } = t.h.context("access");
    const set = pear.setMembers;
    pear.setMembers = async (...args) => {
      pear.setMembers = set;
      await a.passed;
      return set(...args);
    };
    const doneA = t.apply(key);
    await settle();
    t.store.setReaders([{ key, users: ["r1"], through: [] }]);
    b.open();
    await doneB;
    a.open();
    await doneA;
    // The message queued for the change.
    await t.apply(key);
    expect(members()).toEqual([did("r1")]);
    expect(t.store.toApply(10)).toEqual([]);
  });

  it("let nobody read a new record in a space deleted and made again meanwhile", async () => {
    const t = await synced();
    // What pear is asked for, once sent, takes until the gate opens.
    const sent = gate();
    const raw = t.h.pear.forLane("access");
    let asked = 0;
    const slow = guardedAccessPear(
      {
        ...raw,
        setReadRelations: async (...args: Parameters<typeof raw.setReadRelations>) => {
          asked++;
          await sent.passed;
          return raw.setReadRelations(...args);
        },
      } as unknown as Parameters<typeof guardedAccessPear>[0],
      t.h.asyncState,
    );
    const { pear } = t.h.context("access");
    const own = pear.setReadRelations;
    pear.setReadRelations = slow.setReadRelations;

    const old = t.add("r2", 0.5);
    t.gong.setPrivate(old, true);
    t.wait(15 * MINUTE);
    await t.tick();
    const [space] = t.where(old);
    const late = t.apply(`calls/${space!.split("/").at(-1)}`);
    await settle();
    expect(asked).toBe(1);

    // r2 leaves; then the call goes, and its space; and another comes.
    t.gong.users.find((user) => user.id === "r2")!.active = false;
    t.gong.deleteCall(old);
    t.wait(HOUR);
    await t.tick();
    expect(t.h.pear.spaces.get(space!)?.records.size ?? 0).toBe(0);
    const next = t.add("r2", 0.4);
    t.gong.setPrivate(next, true);
    t.wait(15 * MINUTE);
    await t.tick();
    sent.open();
    await late;
    expect(t.where(next).flatMap((uri) => t.h.pear.effectiveReaders(uri))).toEqual([]);
    pear.setReadRelations = own;
    await t.failing(HOUR);
    expect(t.where(next)).toEqual([space]);
    expect(t.readers(next)).toEqual([]);
    // No apply is under way, so now it goes with its last record.
    t.gong.deleteCall(next);
    await t.failing(HOUR);
    expect(t.h.pear.spaces.has(space!)).toBe(false);
  });

  const seeds = [1, 2, 3];
  it.each(seeds)("show no record to more people, however late (%i)", async (n) => {
    let state = n * 7919;
    const random = (max: number) => (state = (state * 48271) % 2147483647) % max;
    const t = await synced();
    const { pear } = t.h.context("access");
    const own = { ...pear };
    // Each request to pear is under way until its gate opens.
    let gates: ReturnType<typeof gate>[] = [];
    let slow = true;
    const raw = t.h.pear.forLane("access") as unknown as Record<string, Function>;
    const later = (name: string) => async (...args: unknown[]) => {
      if (slow) {
        const sent = gate();
        gates.push(sent);
        await sent.passed;
      }
      return raw[name]!(...args);
    };
    const guarded = guardedAccessPear(
      {
        ...raw,
        setMembers: later("setMembers"),
        setReadRelations: later("setReadRelations"),
      } as unknown as Parameters<typeof guardedAccessPear>[0],
      t.h.asyncState,
    );
    Object.assign(pear, {
      setMembers: guarded.setMembers,
      setReadRelations: guarded.setReadRelations,
    });

    const users = t.gong.users.filter((user) => ["r1", "r2"].includes(user.id));
    const steps = [
      () => void t.gong.setPrivate(t.add(users[random(2)]!.id, random(20) / 10), random(2) === 0),
      () => t.gong.calls.length > 0 &&
        t.gong.deleteCall(t.gong.calls[random(t.gong.calls.length)]!.metaData.id),
      () => (users[random(2)]!.active = random(2) === 0),
      () => {
        const linked = t.h.state.identities();
        const { r1: _, ...rest } = linked;
        t.h.state.setIdentities("r1" in linked ? rest : { ...rest, r1: did("r1") });
      },
      () => void applying.push(t.apply(...t.store.toApply(3)).catch(() => {})),
      () => void applying.push(t.apply(...t.store.toApply(100)).catch(() => {})),
      () => gates.splice(random(gates.length || 1), 1)[0]?.open(),
      () => gates.splice(random(gates.length || 1), 1)[0]?.open(),
      async () => {
        t.wait(15 * MINUTE * (1 + random(5)));
        await t.tick(random(2) ? ["people", "recent"] : []);
      },
    ];
    const applying: Promise<unknown>[] = [];
    /** By record, everyone who should have read it at any time since it was written. */
    const could = new Map<object, Set<Did>>();
    for (let i = 0; i < 300; i++) {
      if (i > 0) await steps[random(steps.length)]!();
      await settle();
      for (const [uri, { type, records }] of t.h.pear.spaces) {
        if (!type.endsWith(".calls")) continue;
        const now = wanted(t.store, `calls/${uri.split("/").at(-1)}`);
        for (const record of records.values()) {
          const may = could.get(record as object) ?? new Set();
          could.set(record as object, may);
          for (const reader of now) may.add(reader);
          for (const reader of t.h.pear.effectiveReaders(uri)) {
            expect(may.has(reader), `step ${i}: ${reader} reads ${uri}`).toBe(true);
          }
        }
      }
    }
    // A request sent before a member was unlinked lands after it: no fault of what sent it.
    const late = t.h.pear.violations.filter((v) => !v.endsWith("is not a mapped identity"));
    expect(late).toEqual([]);
    slow = false;
    for (const { open } of gates.splice(0)) open();
    await Promise.all(applying);
    t.h.pear.violations.length = 0;
    Object.assign(pear, own);
    t.h.queues.access.length = 0;
    for (const user of users) user.active = true;
    t.h.state.setIdentities({ ...t.h.state.identities(), r1: did("r1") });
    await t.failing(12 * HOUR);
    expect(waiting(t.store)).toBe(false);
    for (const { metaData } of t.gong.calls) {
      const { id, isPrivate, primaryUserId } = metaData as Record<string, any>;
      const others = isPrivate ? [] : ["all", ...(primaryUserId === "r1" ? ["m1"] : [])];
      expect(t.readers(id), id).toEqual([primaryUserId, ...others].map(did).sort());
    }
    const held = [...t.h.pear.spaces.values()].filter((s) => s.type.endsWith(".calls"));
    expect(held.filter((s) => s.records.size === 0)).toEqual([]);
  }, 60_000);
});

describe("readers pear has though it was given newer ones", () => {
  it("are put right within a day, and hold nothing back meanwhile", async () => {
    const t = await synced();
    const uri = spaceOf(t.h.group, "coverage/W1:r1");
    const right = t.h.pear.effectiveReaders(uri);
    // A request thought to have failed reached pear after the one that followed it.
    await t.h.pear.forLane("access").setMembers(uri, ["all", "m1", "r1", "r2"].map(did));
    expect(t.h.pear.effectiveReaders(uri)).not.toEqual(right);
    let ticks = 0;
    await t.cron(DAY, () => {
      expect(t.store.staleSpaces()).toEqual([]);
      if (t.h.pear.effectiveReaders(uri).length > right.length) ticks++;
    });
    expect(ticks).toBeGreaterThan(0);
    expect(t.h.pear.effectiveReaders(uri)).toEqual(right);
  });
});

describe("the scorecards of a call that moves", () => {
  const SCORECARD = CALL.replace(/call$/, "answeredScorecard");

  it.each([1, 3])("come back at once, also if step %i of a listing was done", async (steps) => {
    const gong = twoReps();
    gong.pageSize = 2;
    const t = await synced(gong);
    const { a, c } = t.calls;
    const cards = [a, a, c, c, c, c].map((callId) =>
      gong.addScorecard({ callId, reviewedUserId: "r1", reviewerUserId: "m1" }),
    );
    // The next day's listing is under way when the call moves, by a pass that comes before this one.
    let listed = 0;
    let movedAt = 0;
    t.onRequest((path) => {
      if (path.includes("/scorecards") && ++listed === steps) {
        gong.setPrivate(a, true);
        t.store.makeDue("recent");
        movedAt = t.now();
      }
    });
    while (!movedAt && t.now() < NOW + 2 * DAY) await t.cron(5 * MINUTE);
    await t.cron(20 * MINUTE);
    const readers = cards.map((id) => t.where(id, SCORECARD).map((u) => t.h.pear.effectiveReaders(u)));
    const [closed, open] = [[["r1"].map(did)], [["all", "r2"].map(did)]];
    expect(readers).toEqual([closed, closed, open, open, open, open]);
    expect(t.store.owedDays()).toEqual([]);
  });
});

describe("a member unlinked", () => {
  const unlink = (t: Awaited<ReturnType<typeof synced>>) => {
    const { all: _, ...rest } = t.h.state.identities();
    t.h.state.setIdentities(rest);
  };

  it("reads nothing written before their spaces are marked", async () => {
    const t = await synced();
    const added = t.add("r1", 0.5);
    unlink(t);
    t.wait(15 * MINUTE);
    // A write they could read is a violation.
    await t.tick();
    expect(t.where(added)).toEqual([]);
    await t.failing(30 * MINUTE);
    expect(t.where(added)).toHaveLength(1);
    expect(t.readers(added)).toEqual(["m1", "r1"].map(did));
  });

  it("loses their access by the next tick, though the message that says so was lost", async () => {
    const t = await synced();
    unlink(t);
    await t.failing(10 * MINUTE);
    expect(t.readers(t.calls.a)).toEqual(["m1", "r1"].map(did));
    expect(t.store.toApply(10)).toEqual([]);
  });
});

describe("working out readers", () => {
  it("stops between pages of spaces when the lease is lost", async () => {
    const t = setup({});
    t.store.setPeople({ persons: [], profiles: [], workspaces: [] });
    t.owe(1100);
    let pages = 0;
    t.onStore((method) => {
      if (method !== "spaces" || t.store.spaces("stats", "", 1).length === 0) return;
      if (++pages === 3) {
        t.wait(11 * MINUTE);
        t.store.beginTick();
      }
    });
    await t.tick();
    expect(pages).toBe(3);
    expect(t.store.recomputeOwed()).toBe(true);
    expect(t.steps()).toEqual([]);
  });
});

describe("an apply queued twice", () => {
  it("asks pear nothing for readers it has", async () => {
    const t = await synced();
    t.h.pear.calls.length = 0;
    const [key] = t.store.spaces("coverage").map((s) => s.key);
    await t.send([{ lane: "access", body: { t: "apply", keys: [key!] } }]);
    expect(t.h.pear.calls).toEqual([]);
    t.store.touch([key!]);
    await t.send([{ lane: "access", body: { t: "apply", keys: [key!, key!] } }]);
    expect(t.h.pear.calls).toHaveLength(1);
  });
});
