import { afterEach, describe, expect, it, vi } from "vitest";

import {
  ConnectionUnavailable,
  PearError,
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
import type { PassRun, Step } from "../src/people.ts";
import { PASSES, type PassName, type ScheduledPass } from "../src/schedule.ts";
import { GongRefused } from "../src/source.ts";
import { asyncGongStore, callStore, GongStore, storeVia } from "../src/store.ts";
import { FakeGong } from "../src/testing/fake-gong.ts";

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
  let onRequest: (path: string) => unknown = () => {};
  let onStore: (method: string) => void = () => {};
  const stubbed = (name: PassName): ScheduledPass => {
    const { requests = 0, steps = 1, ...given } = stubs![name]!;
    return {
      name,
      everyMs: DAY,
      share: 1000,
      async run({ client, cursor }: PassRun): Promise<Step> {
        const at = (cursor as number | undefined) ?? 1;
        ran.push(steps > 1 ? `${name} ${at}` : name);
        for (let i = 0; i < requests; i++) await client.workspaces();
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
        onStore(method);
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
  h.state.setIdentities(Object.fromEntries(gong.users.map(({ id }) => [id, did(id)])));
  const t = {
    gong,
    h,
    store,
    sleeps,
    ran,
    requestedAt,
    now: () => now,
    wait: (ms: number) => (now += ms),
    onRequest: (f: typeof onRequest) => (onRequest = f),
    onStore: (f: typeof onStore) => (onStore = f),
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
      if (had) for (const key of keys) store.willGive(key);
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
    expect(t.pass("recent")).toEqual({ name: "recent" });
    expect(t.store.status().requestsToday).toBe(6);
    await t.tick();
    expect(t.requestedAt).toHaveLength(6);
    t.steps();
    t.wait(12 * HOUR);
    await t.tick();
    expect(t.steps().slice(0, 2)).toEqual(["recent 3", "recent 4"]);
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
    // The identities, the call, and who sees r1's calls.
    expect(before).toHaveLength(3);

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

describe("the allowance", () => {
  const sum = (of: readonly ScheduledPass[]) => of.reduce((n, p) => n + p.share, 0);

  it("never exceeds 3,000 requests a day once the first sync is done", async () => {
    expect(sum(PASSES.filter((p) => p.name !== "backfill"))).toBeLessThanOrEqual(3000);
    expect(sum(PASSES)).toBeLessThanOrEqual(5000);

    for (const syncing of [true, false]) {
      // Passes that never have enough, but for people, which asks 10 times an hour.
      const ends = new Set<PassName>(syncing ? ["people"] : ["people", "backfill"]);
      const greedy = PASSES.map(({ name, everyMs, share }) => {
        return [name, { everyMs, share, requests: 10, steps: ends.has(name) ? 1 : 1e9 }];
      });
      const t = setup(Object.fromEntries(greedy) as Record<PassName, Stub>);
      await t.cron(11 * HOUR);
      t.wait(HOUR);
      t.requestedAt.length = 0;
      await t.cron(DAY - 10 * MINUTE);
      expect(t.store.status().firstSyncDone).toBe(!syncing);
      const most = sum(PASSES.filter((p) => syncing || p.name !== "backfill")) - 400 + 240;
      expect(t.store.status().requestsToday).toBe(most);
      expect(t.requestedAt).toHaveLength(most);
    }
  }, 60_000);

  it("finishes a users pass it began, past its share, and begins none after", async () => {
    const t = setup({ people: { share: 3, requests: 10 }, recent: { requests: 1 } });
    await t.tick();
    expect(t.requestedAt).toHaveLength(11);
    expect(t.pass("people")!.finishedAt).toBeDefined();
    await t.tick(["people"]);
    expect(t.requestedAt).toHaveLength(11);
    expect(t.pass("people")!.error).toBeUndefined();
    t.wait(12 * HOUR);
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

  it("is the first sync when the chosen date changes", async () => {
    const backfill = { everyMs: Infinity };
    const t = setup({ backfill });
    expect(t.store.status().firstSyncDone).toBe(false);
    await t.tick();
    expect(t.store.status().firstSyncDone).toBe(true);
    t.wait(400 * DAY);
    await t.tick();
    t.steps();
    t.store.setSince("2020-01-01T00:00:00Z");
    expect(t.store.status().firstSyncDone).toBe(false);
    await t.tick();
    expect(t.steps()).toEqual(["backfill"]);
    expect(t.store.status().firstSyncDone).toBe(true);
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
  it("runs the users pass, and no pass that writes content", async () => {
    const t = setup({ recent: {}, month: {} });
    await t.tick();
    t.steps();
    t.owe(1, true);
    await t.tick(["people", "recent"]);
    expect(t.steps()).toEqual(["people"]);
    expect(t.queued()).toEqual([["stats/1000"]]);
    t.store.applied("stats/1000", t.store.readers("stats/1000")!.version);
    await t.tick();
    expect(t.steps()).toEqual(["recent"]);
  });

  it("ends the tick when a pass's step makes them wait", async () => {
    const t = setup({ recent: { steps: 3, requests: 1 } });
    t.onRequest(() => {
      if (t.ran.at(-1) === "recent 2") t.owe(1, true);
    });
    await t.tick();
    expect(t.steps()).toEqual(["people", "recent 1", "recent 2"]);
    expect(t.queued()).toEqual([["stats/1000"]]);
  });

  it("says so when it lasts, and no longer than it does", async () => {
    const t = setup({ recent: { everyMs: 15 * MINUTE } });
    await t.tick();
    t.owe(2, true);
    t.wait(20 * MINUTE);
    await t.tick();
    expect(t.pass("people")!.error).toBeUndefined();
    t.wait(15 * MINUTE);
    await t.tick();
    expect(t.pass("people")!.error).toBe(
      "nothing new is copied since 2026-12-20T12:20:00.000Z: Habitat has not yet changed who " +
        "reads 2 spaces",
    );
    for (const key of t.store.toApply(5)) t.store.applied(key, t.store.readers(key)!.version);
    expect(t.pass("people")!.error).toBeUndefined();
    await t.tick();
    // Another wait counts from its own beginning.
    t.owe(1, true);
    t.wait(20 * MINUTE);
    await t.tick();
    expect(t.pass("people")!.error).toBeUndefined();
  });

  it("finishes working out readers after a crash, before any content", async () => {
    const t = setup({ recent: {} });
    await t.tick();
    t.steps();
    t.store.setPeople({ persons: [], profiles: [], workspaces: [] });
    expect(t.store.waiting()).toBe(true);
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
    // The others may have been there all along, with old readers: content waits for them.
    expect(t.steps()).toEqual(["people"]);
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
  const profile = (permissionLevel: string, userId: string) =>
    gong.addProfile({ callsAccess: { permissionLevel, teamLeadIds: [] }, userIds: [userId] });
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
      ["all", 1440, 700],
      ["backfill", Infinity, 2000],
    ]);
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
