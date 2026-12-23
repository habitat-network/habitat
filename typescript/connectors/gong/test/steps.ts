import { afterEach, beforeEach, expect, vi } from "vitest";

import { PearError, type Did, type GroupContext } from "@habitat-network/connector-sdk";
import { Harness, memorySql } from "@habitat-network/connector-testkit";

import { Rules } from "../src/access.ts";
import { createGongConnector, type GongBody } from "../src/handlers.ts";
import { peoplePass, WentOn, type PassRun, type Step } from "../src/people.ts";
import type { PassName } from "../src/schedule.ts";
import { GongClient } from "../src/source.ts";
import { createMissing, NS } from "../src/spaces.ts";
import { asyncGongStore, callStore, GongStore, storeVia } from "../src/store.ts";
import { FakeGong } from "../src/testing/fake-gong.ts";
import { watchPuts } from "./stale.ts";

export const NOW = Date.parse("2026-12-20T12:00:00Z");
export const HOUR = 3_600_000;
export const DAY = 24 * HOUR;

export const did = (user: string) => `did:plc:${user}` as Did;
export const dids = (...users: string[]) => users.map(did);

export type Pass = (run: PassRun) => Promise<Step>;

/** vp over m1 over r1; r2, a peer of r1, has access to all. All have a profile in W1. */
export function company() {
  const gong = new FakeGong();
  gong.workspaces.length = 0;
  gong.addWorkspace({ id: "W1", name: "Main" });
  for (const [id, managerId] of [["vp"], ["m1", "vp"], ["r1", "m1"], ["r2", "m1"]]) {
    gong.addUser({ id, emailAddress: `${id}@example.com`, managerId });
  }
  addProfile(gong, "report-to-them", ["vp", "m1"]);
  addProfile(gong, "own", ["r1"]);
  addProfile(gong, "all", ["r2"]);
  return gong;
}

/** The same access to calls, coaching and statistics. */
export function addProfile(gong: FakeGong, level: string, userIds: string[], workspaceId = "W1") {
  const access = { permissionLevel: level, teamLeadIds: [] };
  const all = { callsAccess: access, coachingAccess: access, insightsAccess: access };
  return gong.addProfile({ ...all, userIds, workspaceId });
}

export const CALL = `${NS}.call`;

/** In which order the harness runs what is queued. */
export interface Order {
  shuffle?: boolean;
  seed?: number;
}

const harnesses: Harness<GongBody>[] = [];
/** What was warned of in this test. */
export const warnings: unknown[][] = [];
beforeEach(() => {
  warnings.length = 0;
  vi.spyOn(console, "warn").mockImplementation((...args) => void warnings.push(args));
});
afterEach(() => {
  vi.restoreAllMocks();
  for (const h of harnesses.splice(0)) {
    expect(h.violations).toEqual([]);
    expect(h.failures).toEqual([]);
  }
});

/** Runs passes a step at a time, users and profiles once to begin with. */
export async function setup(gong = company(), { at = NOW, ...order }: Order & { at?: number } = {}) {
  let now = at;
  /** The requests the pass has left today. */
  let left = Infinity;
  const sql = memorySql();
  /** Runs before and after each request, store call and pear call of a pass. */
  let onPoint: (when: "before" | "after", what: string) => void = () => {};
  /** May answer a request in Gong's place. */
  let onRequest: (path: string, body: any, query: URLSearchParams) => Response | void = () => {};
  const point = async <T>(what: string, run: () => Promise<T>): Promise<T> => {
    onPoint("before", what);
    const out = await run();
    onPoint("after", what);
    return out;
  };
  const base = gong.source();
  const plain = () => asyncGongStore(store);
  const h = new Harness<GongBody>(createGongConnector({ store: plain, now: () => now }), {
    ...order,
    sql,
    now: () => now,
    group: "did:plc:group",
    maxAttempts: 1,
    source: (path, init) => {
      const name = path.split("?")[0]!;
      left--;
      return point(
        name,
        async () =>
          onRequest(
            name,
            JSON.parse(init?.body ?? "null"),
            new URLSearchParams(path.split("?")[1]),
          ) ?? base(path, init),
      );
    },
  });
  harnesses.push(h);
  const store = new GongStore(sql, h.state, () => now);
  watchPuts(h, store);
  h.state.setIdentities(Object.fromEntries(gong.users.map(({ id }) => [id, did(id)])));
  const hooked = storeVia((method, args) =>
    point(method, async () => callStore(store, method, structuredClone(args))),
  );
  const content = h.context("content");
  const bad = new Set<string>();
  const { putRecords } = content.pear;
  content.pear.putRecords = async (space, records) => {
    const at = records.findIndex((r) => bad.has(r.rkey));
    if (at >= 0) throw new PearError(400, "InvalidRequest", `writes[${at}]: invalid record: bad`);
    return putRecords(space, records);
  };
  const pear = Object.fromEntries(
    Object.entries(content.pear).map(([name, f]) => [
      name,
      (...args: unknown[]) =>
        point(name, () => (f as (...a: unknown[]) => Promise<unknown>)(...args)),
    ]),
  );
  const ctx = { ...content, pear } as unknown as GroupContext<"content">;
  /** Whether the pass that ended last had more to read than requests. */
  let short = false;
  /** What passes said, as they ended, that they could not read. */
  const unread: string[] = [];
  /** Where each pass's last step stopped, as the schedule keeps it. */
  const cursors = new Map<Pass, unknown>();
  const goOn = (pass: Pass, cursor: unknown) =>
    cursor === undefined
      ? cursors.delete(pass)
      : cursors.set(pass, JSON.parse(JSON.stringify(cursor)));

  const t = {
    gong,
    h,
    store,
    onPoint: (f: typeof onPoint) => (onPoint = f),
    onRequest: (f: typeof onRequest) => (onRequest = f),
    /** From now on, pear can write no record. */
    failPuts() {
      onPoint = (when, what) => {
        if (when === "before" && what === "putRecords") throw new PearError(503, "HTTP503");
      };
    },
    /** From now on, pear refuses these records, and with one all that is put at once. */
    refuse: (...rkeys: string[]) => void rkeys.forEach((rkey) => bad.add(rkey)),
    short: () => short,
    now: () => now,
    wait: (ms: number) => (now += ms),
    /** From now on the pass has so many requests left. */
    allow: (requests: number) => (left = requests),
    /** The pass goes on from there; without a cursor, from its beginning. */
    goOn,
    async apply() {
      for (const key of store.toApply(1000)) h.enqueue("access", { t: "apply", keys: [key] });
      await h.drain();
    },
    /** What a tick does first with the spaces marked missing. */
    async make() {
      const specs = store.missingSpaces().map((s) => s.spec);
      await createMissing(content, plain(), new Rules(store.people()!), specs);
      await t.apply();
    },
    /** Every pass of the first sync has ended, or only these. */
    endFirstSync(names: PassName[] = ["firstTasks", "backfill"]) {
      sql.exec("DELETE FROM gong_counters WHERE name = 'firstSyncOver'");
      const tick = store.beginTick()!;
      for (const name of ["firstTasks", "backfill"] satisfies PassName[]) {
        store.savePass(tick, name, names.includes(name) ? { startedAt: 1, finishedAt: 1 } : {});
      }
      store.endTick(tick);
    },
    /** One step; true when the pass is done. */
    async step(pass: Pass): Promise<boolean> {
      const client = new GongClient(ctx.source);
      const cursor = cursors.get(pass);
      const run = { ctx, store: hooked, client, now, left, cursor, hold: async () => {} };
      let step: Step;
      try {
        step = await pass(run);
      } catch (err) {
        if (err instanceof WentOn) goOn(pass, err.cursor);
        throw err;
      }
      const done = "done" in step;
      if ("done" in step) short = step.noRequestsLeft === true;
      if ("done" in step && step.error) unread.push(step.error);
      goOn(pass, "done" in step ? step.next : step.cursor);
      await t.apply();
      return done;
    },
    async run(...passes: Pass[]) {
      for (const pass of passes) {
        let steps = 0;
        while (!(await t.step(pass))) expect(++steps, "steps").toBeLessThan(500);
      }
    },
    /** Runs passes until they end, on past what they report. Gives what that was. */
    async runOn(...passes: Pass[]): Promise<string[]> {
      const errors: string[] = [];
      for (const pass of passes) {
        while (!(await t.run(pass).then(() => true, (e: Error) => void errors.push(e.message)))) {
          expect(errors.length).toBeLessThan(20);
        }
        errors.push(...unread.splice(0));
      }
      return errors;
    },
    /** Every record of the collection, by its key. */
    records(collection: string): Record<string, any> {
      const all = [...h.pear.spaces.keys()].flatMap((uri) => [...h.pear.records(uri, collection)]);
      // In two spaces at once, it would be here twice.
      expect(new Set(all.map(([rkey]) => rkey)).size).toBe(all.length);
      return Object.fromEntries(all.sort(([a], [b]) => (a < b ? -1 : 1)));
    },
    /** The spaces that hold the record. */
    where: (rkey: string, collection = CALL) =>
      [...h.pear.spaces].filter(([, s]) => s.records.has(`${collection}/${rkey}`)).map(([u]) => u),
    /** Who reads the record; undefined when there is none. */
    readers(rkey: string, collection = CALL): Did[] | undefined {
      const [uri] = t.where(rkey, collection);
      return uri ? h.pear.effectiveReaders(uri) : undefined;
    },
    /** The bodies, or queries, of the requests to this path since last asked. */
    asked: (path: string) =>
      gong.requests
        .splice(0)
        .filter((r) => r.path.split("?")[0] === path)
        .map(({ path, body }): any =>
          body ?? Object.fromEntries(new URLSearchParams(path.split("?")[1])),
        ),
  };
  await t.run(peoplePass);
  gong.requests.length = 0;
  t.endFirstSync();
  return t;
}
