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
  syncWaits,
  unlinkedLine,
} from "@/lib/gongConnector";
import {
  gong,
  gongStore,
  gongView,
  chooseGongSince,
  linkGong,
  syncGong,
} from "@/server/connectors/gong";
import { BadRequest, Forbidden } from "@/server/effect/errors";
import { AppEnv } from "@/server/effect/services";
import { storeConnectorSession } from "./connectorSession";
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
      "First sync: recent calls first, going back to December 2025",
    ]);
  });

  it("does not say calls are still to come when only tasks are", () => {
    expect(progress(syncing)).toEqual([
      "First sync: calls back to December 2025 are here, some tasks may still be missing",
    ]);
  });

  it("says that older calls are being fetched, not that it is the first sync", () => {
    const older = {
      olderCalls: true,
      since: "2024-12-20T12:00:00.000Z",
    } as const;
    expect(progress(older)).toEqual([
      "Fetching older calls: back to December 2025 so far, going back to December 2024",
    ]);
    // Set back again before it began: there is nothing to fetch.
    expect(progress({ olderCalls: true })).toEqual([UP_TO_DATE]);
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
    // Also when checking them takes more than a day.
    const slow = (days: number): GongStatus["passes"] => [
      { name: "all", finishedAt: NOW - days * DAY, tookMs: 1.5 * DAY },
    ];
    expect(progress({ passes: slow(1.4) })).toEqual([
      "Checking every call again takes 2 days",
    ]);
    expect(progress({ passes: slow(9) })).toEqual([
      "Every call was last checked 9 days ago",
    ]);
  });

  it("says when every call was last checked if that is more than a day ago", () => {
    const passes = (ms: number): GongStatus["passes"] => [
      { name: "all", finishedAt: NOW - ms, tookMs: HOUR },
    ];
    expect(progress({ passes: passes(DAY + HOUR) })).toEqual([UP_TO_DATE]);
    expect(progress({ passes: passes(29.5 * HOUR) })).toEqual([
      "Up to date. Every call was last checked 30 hours ago",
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

  it("does not say Gong refused what it failed to answer", () => {
    const passes: GongStatus["passes"] = [
      { name: "recent", error: "gong /v2/calls: HTTP 503" },
      { name: "month", error: "gong /v2/users: the answer has no users" },
      { name: "all", error: "PearError: HTTP503" },
    ];
    expect(progress({ passes })).toEqual([
      "Gong did not answer as expected: gong /v2/calls: HTTP 503",
      "Gong did not answer as expected: gong /v2/users: the answer has no users",
      "Something went wrong and is tried again: PearError: HTTP503",
    ]);
  });

  it("tells apart the failures that one kind of data had", () => {
    const [bad, denied] = [
      "gong /v2/flows: HTTP 500",
      "gong /v2/tasks: HTTP 403 (no; never)",
    ];
    const passes: GongStatus["passes"] = [
      { name: "catalog", error: `${bad}; ${denied}` },
      { name: "tasks", error: denied },
    ];
    expect(progress({ passes })).toEqual([
      `Gong did not answer as expected: ${bad}`,
      `Gong refused a request: ${denied}`,
    ]);
  });

  it("says what to do, once, when Habitat lost the connection", () => {
    const error = "credentials: reauthorization required";
    const passes: GongStatus["passes"] = [
      { name: "recent", error, refused: true },
      { name: "month", error: "NotAuthorized", refused: true },
    ];
    expect(progress({ passes })).toEqual([
      "Habitat can no longer use the Gong connection. Authorize Gong above again.",
    ]);
  });

  it("says to authorize again, once, when Gong itself refuses the connection", () => {
    const [calls, tasks] = [
      "gong /v2/calls: HTTP 401 (Missing scope api:calls:read)",
      "gong /v2/tasks: HTTP 401",
    ];
    const passes: GongStatus["passes"] = [
      { name: "recent", error: calls },
      { name: "tasks", error: tasks },
    ];
    expect(progress({ passes })).toEqual([
      `Gong refused a request: ${calls}`,
      `Gong refused a request: ${tasks}`,
      "Gong does not accept the connection for this. Authorize Gong above again.",
    ]);
    // Pear's refusal says so already.
    const refused: GongStatus["passes"] = [
      ...passes,
      { name: "all", error: "NotAuthorized", refused: true },
    ];
    expect(
      progress({ passes: refused }).filter((l) => l.includes("Authorize")),
    ).toHaveLength(1);
  });

  it("says when who may see what was last read, if long ago, and never up to date", () => {
    const people = (ms: number): Partial<GongStatus> => ({
      passes: [...status().passes, { name: "people", finishedAt: NOW - ms }],
    });
    expect(progress(people(6 * HOUR))).toEqual([UP_TO_DATE]);
    expect(progress(people(6.5 * HOUR))).toEqual([
      "Who may see what was last read 7 hours ago",
    ]);
    expect(progress(people(30 * HOUR))).toEqual([
      "Who may see what was last read 30 hours ago",
    ]);
    expect(progress(people(3 * DAY))).toEqual([
      "Who may see what was last read 3 days ago",
    ]);
    // Also in the first sync.
    expect(progress({ ...people(7 * HOUR), firstSyncDone: false }).at(-1)).toBe(
      "Who may see what was last read 7 hours ago",
    );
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

  it("says why a sync asked for now has to wait", () => {
    const waits = (over: Partial<GongStatus>) => syncWaits(status(over), NOW);
    expect(waits({})).toBeUndefined();
    const pause = { by: "gong", until: NOW + HOUR } as const;
    expect(waits({ pause })).toBe(
      "Gong asked for a pause. The sync goes on in 60 minutes",
    );
    const used = (name: "recent" | "people" | "stats") =>
      waits({ passes: [{ name, noRequestsLeft: true }] });
    for (const name of ["recent", "people"] as const) {
      expect(used(name)).toContain("used up");
    }
    // Not part of such a sync.
    expect(used("stats")).toBeUndefined();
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

describe("unlinkedLine", () => {
  const users = ["1", "2", "3"].map((id) => ({ id }));

  it("counts the users who are linked to nobody", () => {
    // A link of someone who is not a user any more counts for nothing.
    expect(unlinkedLine(users, { "1": "did:plc:a", "9": "did:plc:b" })).toBe(
      "Not linked to a member, so reading nothing: 2 of 3 Gong users",
    );
  });

  it("is not there when all are linked, or none is known", () => {
    const all = { "1": "did:plc:a", "2": "did:plc:b", "3": "did:plc:c" };
    expect(unlinkedLine(users, all)).toBeUndefined();
    expect(unlinkedLine([], {})).toBeUndefined();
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

// The server functions' bodies, over the connector's own Durable Objects. No
// pear answers here, so any request to Gong would fail.
describe("the Gong connector's server functions", () => {
  let groups = 0;
  async function setup({ running = true } = {}) {
    const org = `did:plc:gong${++groups}` as DidString;
    if (running) {
      await storeConnectorSession("gong", org);
      await gong
        .groupOf(env as Env, org)
        .setSetting("source", { connection: "conn-1" });
      await gong.registryOf(env as Env).addGroup(org);
    }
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
    const sent: unknown[] = [];
    // Nothing consumes the work here: a tick would ask Gong.
    const queue = {
      sendBatch: async (messages: { body: { body: unknown } }[]) =>
        void sent.push(...messages.map((m) => m.body.body)),
    };
    const layer = Layer.mergeAll(
      access,
      pear,
      Layer.succeed(AppEnv, {
        ...env,
        GONG_CONNECTOR_ACCESS: queue,
        GONG_CONNECTOR_CONTENT: queue,
      } as unknown as Env),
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
    return { org, store: gongStore(env as Env, org), sent, failure, value };
  }

  it("list users from the store, without a request to Gong", async () => {
    const { org, store, value } = await setup();
    await store.setPeople({
      persons: [
        { id: "1", email: "ann@example.com", active: true },
        {
          id: "4",
          email: "bo@example.com",
          name: "Bo Diaz",
          active: true,
        },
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
        { id: "4", name: "Bo Diaz", email: "bo@example.com" },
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
    const { org, store, sent, failure } = await setup();
    const before = await store.since();
    for (const effect of [
      gongView(MEMBER, org),
      chooseGongSince(MEMBER, org, "2024-01-01T00:00:00Z"),
      syncGong(MEMBER, org),
      linkGong(MEMBER, org, { "1": MEMBER }),
    ]) {
      expect(await failure(effect)).toBeInstanceOf(Forbidden);
    }
    expect(await store.since()).toBe(before);
    expect(sent).toEqual([]);
  });

  it("link users to members", async () => {
    const { org, sent, value } = await setup();
    const map = { "1": MEMBER };
    expect(await value(linkGong(ADMIN, org, map))).toEqual({ linked: 1 });
    expect(sent).toEqual([expect.objectContaining({ map })]);
  });

  it("sync, and say so if that has to wait", async () => {
    const { org, store, sent, value } = await setup();
    expect(await value(syncGong(ADMIN, org))).toEqual({ waits: null });
    await store.pauseUntil(Date.now() + HOUR);
    const { waits } = await value(syncGong(ADMIN, org));
    expect(waits).toContain("Gong asked for a pause");
    // Queued all the same: the first tick after the pause runs it.
    expect(sent).toHaveLength(2);
  });

  it("need a running connector to sync or to go further back", async () => {
    const { org, failure } = await setup({ running: false });
    for (const effect of [
      chooseGongSince(ADMIN, org, "2024-01-01T00:00:00Z"),
      syncGong(ADMIN, org),
      linkGong(ADMIN, org, { "1": MEMBER }),
    ]) {
      expect(await failure(effect)).toBeInstanceOf(BadRequest);
    }
  });
});
