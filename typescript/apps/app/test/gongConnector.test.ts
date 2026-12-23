import type { DidString } from "@atproto/syntax";
import type { GongStatus } from "@habitat-network/connector-gong";
import { env } from "cloudflare:workers";
import { Cause, Effect, Exit, Layer } from "effect";
import { describe, expect, it } from "vitest";
import {
  choiceOf,
  gongProgress,
  sinceOf,
  SINCE_CHOICES,
} from "@/lib/gongConnector";
import {
  gong,
  gongStore,
  gongView,
  chooseGongSince,
  syncGong,
} from "@/server/connectors/gong";
import { BadRequest, Forbidden } from "@/server/effect/errors";
import { AppEnv } from "@/server/effect/services";
import { ADMIN_ROLE, fakeGroupAccess, MEMBER_ROLE } from "./fakeGroup";
import { fakeXrpc, type FakeRequest } from "./fakeXrpc";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;
const NOW = Date.parse("2026-12-20T12:00:00Z");

const status = (over: Partial<GongStatus> = {}): GongStatus => ({
  since: "2025-12-20T12:00:00.000Z",
  backfilledTo: "2025-12-20T12:00:00.000Z",
  firstSyncDone: true,
  requestsToday: 100,
  passes: [{ name: "all", finishedAt: NOW - HOUR, tookMs: HOUR }],
  ...over,
});
const progress = (over: Partial<GongStatus> = {}) =>
  gongProgress(status(over), NOW);

const UP_TO_DATE = "Up to date. Every call is checked again once a day";

describe("gongProgress", () => {
  const syncing = { firstSyncDone: false, passes: [] };

  it("says how far back the first sync got", () => {
    const backfilledTo = "2026-03-01T00:00:00.000Z";
    expect(progress({ ...syncing, backfilledTo })).toEqual([
      "First sync: calls back to March 2026 so far, going back to December 2025",
    ]);
    expect(progress({ ...syncing, backfilledTo: undefined })).toEqual([
      "First sync: no calls so far, going back to December 2025",
    ]);
  });

  it("does not say calls are still to come when only tasks are", () => {
    expect(progress(syncing)).toEqual([
      "First sync: calls back to December 2025 are here, some tasks may still be missing",
    ]);
  });

  it("says that all is up to date, and how often every call is checked", () => {
    expect(progress()).toEqual([UP_TO_DATE]);
    expect(
      progress({
        passes: [{ name: "all", finishedAt: NOW - HOUR, tookMs: DAY }],
      }),
    ).toEqual([UP_TO_DATE]);
    // Not claimed before every call was checked once.
    expect(progress({ passes: [] })).toEqual(["Up to date"]);
  });

  it("says how many days checking every call takes when it is more than one", () => {
    const passes = (tookMs: number): GongStatus["passes"] => [
      { name: "all", finishedAt: NOW - HOUR, tookMs },
    ];
    expect(progress({ passes: passes(DAY + 1) })).toEqual([
      "Checking every call again takes 2 days",
    ]);
    expect(progress({ passes: passes(2 * DAY + HOUR) })).toEqual([
      "Checking every call again takes 3 days",
    ]);
  });

  it("does not say up to date when every call was last checked days ago", () => {
    const passes: GongStatus["passes"] = [
      { name: "all", finishedAt: NOW - 4.5 * DAY, tookMs: HOUR },
    ];
    expect(progress({ passes })).toEqual([
      "Every call was last checked 5 days ago",
    ]);
  });

  it("gives what Gong refused, once, and not as up to date", () => {
    const error = "gong /v2/calls: HTTP 403 (Missing scope)";
    const passes: GongStatus["passes"] = [
      ...status().passes,
      { name: "recent", error },
      { name: "month", error },
    ];
    expect(progress({ passes })).toEqual([`Gong refused a request: ${error}`]);
  });

  it("does not blame Gong for what Habitat refused", () => {
    const passes: GongStatus["passes"] = [
      { name: "recent", error: "NotAuthorized: not granted" },
    ];
    expect(progress({ passes })).toEqual([
      "Something went wrong and is tried again: NotAuthorized: not granted",
    ]);
  });

  it("says who asked for a pause, and how long it still is", () => {
    const pause = { by: "gong", until: NOW + 9.5 * MINUTE } as const;
    expect(progress({ pause })).toEqual([
      "Gong asked for a pause. The sync goes on in 10 minutes",
    ]);
    expect(progress({ pause: { by: "pear", until: NOW + MINUTE } })).toEqual([
      "Habitat asked for a pause. The sync goes on in 1 minute",
    ]);
    expect(
      progress({ pause: { by: "gong", until: NOW + 90 * MINUTE } }),
    ).toEqual(["Gong asked for a pause. The sync goes on in 2 hours"]);
    // Read a moment ago, and over since.
    expect(progress({ pause: { by: "gong", until: NOW } })).toEqual([
      UP_TO_DATE,
    ]);
  });

  it("says that the day's requests are used up, also in the first sync", () => {
    const used =
      "Today's requests to Gong are used up for some of the data. It goes on after midnight UTC";
    const passes: GongStatus["passes"] = [
      ...status().passes,
      { name: "recent", noRequestsLeft: true },
      { name: "month", noRequestsLeft: true },
    ];
    expect(progress({ passes })).toEqual([used]);
    expect(progress({ firstSyncDone: false, passes })).toEqual([
      "First sync: calls back to December 2025 are here, some tasks may still be missing",
      used,
    ]);
  });

  it("says how old tasks may be once it is more than two days", () => {
    expect(progress({ oldestTasksAt: NOW - 2 * DAY })).toEqual([UP_TO_DATE]);
    expect(progress({ oldestTasksAt: NOW - 4.5 * DAY })).toEqual([
      "Some tasks were last checked 5 days ago",
    ]);
  });

  it("counts the spaces that wait for their readers to change", () => {
    const since = NOW - 100 * MINUTE;
    expect(progress({ held: { spaces: 3, since } })).toEqual([
      "3 spaces have had nothing new for 2 hours: Habitat has not yet changed who can read them",
    ]);
    expect(progress({ held: { spaces: 1, since } })).toEqual([
      "1 space has had nothing new for 2 hours: Habitat has not yet changed who can read it",
    ]);
  });

  it("never names a pass or a queue", () => {
    const names = ["people", "firstTasks", "backfill", "all", "month"] as const;
    const lines = progress({
      firstSyncDone: false,
      oldestTasksAt: NOW - 9 * DAY,
      held: { spaces: 2, since: NOW - DAY },
      pause: { by: "gong", until: NOW + HOUR },
      passes: names.map((name) => ({ name, noRequestsLeft: true })),
    });
    expect(lines).toHaveLength(5);
    expect(lines.join("\n")).not.toMatch(/pass\b|queue|backfill|firstTasks/i);
  });
});

describe("how far back calls are mirrored", () => {
  it("is 3 months, a year, 2 years, or 1 January 2015", () => {
    expect(SINCE_CHOICES.map(({ id }) => sinceOf(id, NOW))).toEqual([
      "2026-09-20T12:00:00.000Z",
      "2025-12-20T12:00:00.000Z",
      "2024-12-20T12:00:00.000Z",
      "2015-01-01T00:00:00.000Z",
    ]);
  });

  it("is a day of the shorter month it lands in", () => {
    const may31 = Date.parse("2026-05-31T12:00:00Z");
    expect(sinceOf("3months", may31)).toBe("2026-02-28T12:00:00.000Z");
  });

  it("is shown as the choice it was, until the date is a month off", () => {
    for (const { id } of SINCE_CHOICES) {
      expect(choiceOf(sinceOf(id, NOW), NOW)).toBe(id);
    }
    expect(choiceOf(sinceOf("year", NOW), NOW + 20 * DAY)).toBe("year");
    expect(choiceOf(sinceOf("year", NOW), NOW + 40 * DAY)).toBeUndefined();
    expect(choiceOf(sinceOf("all", NOW), NOW + 400 * DAY)).toBe("all");
  });
});

const ADMIN = "did:plc:admin" as DidString;
const MEMBER = "did:plc:member" as DidString;

// The server functions' bodies, over the connector's own Durable Objects. The
// group has no session, so any request to Gong would fail.
describe("the Gong connector's server functions", () => {
  let groups = 0;
  async function setup({ running = true } = {}) {
    const org = `did:plc:gong${++groups}` as DidString;
    if (running) await gong.registryOf(env as Env).addGroup(org);
    const access = fakeGroupAccess({
      roles: [ADMIN_ROLE, MEMBER_ROLE],
      memberships: [
        { rkey: ADMIN, value: { roles: ["admin", "member"] } },
        { rkey: MEMBER, value: { roles: ["member"] } },
      ],
    });
    const pear = fakeXrpc((_req: FakeRequest) =>
      Response.json({
        providers: [
          {
            id: "gong.io",
            name: "Gong",
            connect: "redirect",
            mcp: false,
            available: false,
            orgConnect: "redirect",
            orgAvailable: true,
          },
        ],
      }),
    );
    const layer = Layer.mergeAll(
      access,
      pear,
      Layer.succeed(AppEnv, env as Env),
    );
    const run = <A, E, R>(effect: Effect.Effect<A, E, R>) =>
      Effect.runPromiseExit(
        effect.pipe(Effect.provide(layer)) as Effect.Effect<A, E, never>,
      );
    const failure = async (effect: Effect.Effect<unknown, unknown, any>) => {
      const exit = await run(effect);
      return Exit.isFailure(exit) ? Cause.squash(exit.cause) : undefined;
    };
    const value = async <A, E, R>(effect: Effect.Effect<A, E, R>) => {
      const exit = await run(effect);
      if (Exit.isFailure(exit)) throw Cause.squash(exit.cause);
      return exit.value;
    };
    return { org, store: gongStore(env as Env, org), failure, value };
  }

  it("list users from the store, without a request to Gong", async () => {
    const { org, store, value } = await setup();
    await store.setPeople({
      persons: [
        { id: "1", email: "ann@example.com", active: true },
        { id: "2", active: true },
        { id: "3", email: "left@example.com", active: false },
      ],
      profiles: [],
      workspaces: ["W1"],
    });
    const view = await value(gongView(ADMIN, org));
    expect(view).toMatchObject({
      available: true,
      connected: true,
      usersError: null,
      users: [
        { id: "1", name: "ann@example.com", email: "ann@example.com" },
        { id: "2", name: "2", email: "" },
      ],
    });
    expect(view.mirrored?.choice).toBe("year");
    expect(view.mirrored?.progress).toHaveLength(1);
    expect((await store.status()).requestsToday).toBe(0);
  });

  it("show no progress before the connector runs", async () => {
    const { org, value } = await setup({ running: false });
    const view = await value(gongView(ADMIN, org));
    expect(view).toMatchObject({ connected: false, users: [], mirrored: null });
  });

  it("set how far back to go", async () => {
    const { org, store, value } = await setup();
    await value(chooseGongSince(ADMIN, org, "2024-01-01T00:00:00Z"));
    expect(await store.since()).toBe("2024-01-01T00:00:00.000Z");
  });

  it("refuse a date in the future, before 2015, or that is none", async () => {
    const { org, store, failure } = await setup();
    const before = await store.since();
    const tomorrow = new Date(Date.now() + DAY).toISOString();
    for (const since of [tomorrow, "2014-12-31T00:00:00Z", "soon"]) {
      const err = await failure(chooseGongSince(ADMIN, org, since));
      expect(err, since).toBeInstanceOf(BadRequest);
    }
    expect(await store.since()).toBe(before);
  });

  it("refuse who may not configure connectors", async () => {
    const { org, store, failure } = await setup();
    const before = await store.since();
    for (const effect of [
      gongView(MEMBER, org),
      chooseGongSince(MEMBER, org, "2024-01-01T00:00:00Z"),
      syncGong(MEMBER, org),
    ]) {
      expect(await failure(effect)).toBeInstanceOf(Forbidden);
    }
    expect(await store.since()).toBe(before);
  });

  it("need a running connector to sync or to go further back", async () => {
    const { org, failure } = await setup({ running: false });
    for (const effect of [
      chooseGongSince(ADMIN, org, "2024-01-01T00:00:00Z"),
      syncGong(ADMIN, org),
    ]) {
      expect(await failure(effect)).toBeInstanceOf(BadRequest);
    }
  });
});
