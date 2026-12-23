import { afterEach, beforeEach, expect, vi } from "vitest";

import type { Did, GroupContext } from "@habitat-network/connector-sdk";
import { Harness, memorySql } from "@habitat-network/connector-testkit";

import { Rules } from "../src/access.ts";
import { createGongConnector, type GongBody } from "../src/handlers.ts";
import { peoplePass, type PassRun, type Step } from "../src/people.ts";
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
export async function setup(gong = company(), start = NOW) {
  let now = start;
  const sql = memorySql();
  let onPoint: (what: string) => void = () => {};
  /** May answer a request in Gong's place. */
  let onRequest: (path: string, body: any) => Response | void = () => {};
  const after = async <T>(what: string, run: () => Promise<T>): Promise<T> => {
    const out = await run();
    onPoint(what);
    return out;
  };
  const base = gong.source();
  const plain = () => asyncGongStore(store);
  const h = new Harness<GongBody>(createGongConnector({ store: plain, now: () => now }), {
    sql,
    now: () => now,
    group: "did:plc:group",
    maxAttempts: 1,
    source: async (path, init) =>
      onRequest(path.split("?")[0]!, JSON.parse(init?.body ?? "null")) ?? base(path, init),
  });
  harnesses.push(h);
  const store = new GongStore(sql, h.state, () => now);
  watchPuts(h, store);
  h.state.setIdentities(Object.fromEntries(gong.users.map(({ id }) => [id, did(id)])));
  const hooked = storeVia((method, args) =>
    after(method, async () => callStore(store, method, structuredClone(args))),
  );
  const content = h.context("content");
  const pear = Object.fromEntries(
    Object.entries(content.pear).map(([name, f]) => [
      name,
      (...args: unknown[]) =>
        after(name, () => (f as (...a: unknown[]) => Promise<unknown>)(...args)),
    ]),
  );
  const ctx = { ...content, pear } as unknown as GroupContext<"content">;
  const cursors = new Map<Pass, unknown>();

  const t = {
    gong,
    h,
    store,
    /** f runs after each store and pear call of a pass. */
    onPoint: (f: typeof onPoint) => (onPoint = f),
    onRequest: (f: typeof onRequest) => (onRequest = f),
    now: () => now,
    wait: (ms: number) => (now += ms),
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
    /** One step; true when the pass is done. */
    async step(pass: Pass): Promise<boolean> {
      const client = new GongClient(ctx.source);
      const cursor = cursors.get(pass);
      const step = await pass({ ctx, store: hooked, client, now, cursor, hold: async () => {} });
      if ("done" in step) cursors.delete(pass);
      else cursors.set(pass, JSON.parse(JSON.stringify(step.cursor)));
      await t.apply();
      return "done" in step;
    },
    async run(...passes: Pass[]) {
      for (const pass of passes) {
        let steps = 0;
        while (!(await t.step(pass))) expect(++steps, "steps").toBeLessThan(500);
      }
    },
    /** Every record of the collection, by its key. */
    records(collection: string): Record<string, any> {
      const all = [...h.pear.spaces.keys()].flatMap((uri) => [
        ...h.pear.records(uri, `${NS}.${collection}`),
      ]);
      // In two spaces at once, it would be here twice.
      expect(new Set(all.map(([rkey]) => rkey)).size).toBe(all.length);
      return Object.fromEntries(all.sort(([a], [b]) => (a < b ? -1 : 1)));
    },
    /** Who reads the record; undefined when there is none. */
    readers(rkey: string, collection: string): Did[] | undefined {
      const uri = [...h.pear.spaces].find(([, s]) =>
        s.records.has(`${NS}.${collection}/${rkey}`),
      )?.[0];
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
  return t;
}
