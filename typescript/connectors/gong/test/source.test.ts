import { describe, expect, it } from "vitest";

import {
  ConnectionUnavailable,
  PearError,
  RateLimited,
  type SourceFetch,
} from "@habitat-network/connector-sdk";

import {
  BadAnswer,
  CursorExpired,
  GongClient,
  GongRefused,
  TooLarge,
  type GongCall,
} from "../src/source.ts";
import { FakeGong } from "../src/testing/fake-gong.ts";

const RANGE = { from: "2026-12-01T00:00:00Z", to: "2026-12-31T00:00:00Z" };
const DAYS = { from: "2026-12-01", to: "2026-12-31" };
const STARTED = "2026-12-10T10:00:00Z";

/** A client whose every request gets this answer: raw text, or an object as JSON. */
function answering(status: number, body: unknown, headers: Record<string, string> = {}) {
  const text = typeof body === "string" ? body : JSON.stringify(body);
  return new GongClient(async () => new Response(text, { status, headers }));
}

const refusing = (status: number, ...errors: string[]) =>
  answering(status, { requestId: "4al018gzaztcr8nbukw", errors });

function throwing(err: unknown) {
  return new GongClient(async () => {
    throw err;
  });
}

/** A fake Gong holding calls 101, 102, … each with a transcript. */
function withCalls(count: number) {
  const gong = new FakeGong();
  const owner = gong.addUser({ emailAddress: "rep@example.com" });
  const ids = Array.from({ length: count }, (_, i) => String(101 + i));
  for (const id of ids) {
    gong.addCall({ id, started: STARTED, primaryUserId: owner, transcript: `call ${id}` });
  }
  return { gong, client: new GongClient(gong.source()), ids, owner };
}

const idsOf = (calls: GongCall[]) => calls.map((call) => call.metaData.id);

/** The ids each by-id request asked for. */
const asked = (gong: FakeGong) => gong.requests.map((r) => r.body.filter.callIds);

describe("reading Gong's JSON", () => {
  const scorecards = async (text: string) =>
    (await answering(200, `{"answeredScorecards":[${text}]}`).answeredScorecards(RANGE)).items;

  it("keeps ids sent as 64-bit numbers digit for digit", async () => {
    const [scorecard] = await scorecards(
      `{"callId":7782342274025937895,"answeredScorecardId" : -9007199254740993,"scorecardId":12,
        "reviewerUserId":null,"answers":[{"questionId":18446744073709551615,"score":4}]}`,
    );
    expect(scorecard).toEqual({
      callId: "7782342274025937895",
      answeredScorecardId: "-9007199254740993",
      scorecardId: "12",
      reviewerUserId: null,
      answers: [{ questionId: "18446744073709551615", score: 4 }],
    });
  });

  it("makes strings of ids in lists, and of small ones", async () => {
    const [scorecard] = await scorecards(
      `{"id":3,"ids":[1,7782342274025937895],"callIds":[2],"paid":5,"idle":6}`,
    );
    expect(scorecard).toEqual({
      id: "3",
      ids: ["1", "7782342274025937895"],
      callIds: ["2"],
      paid: 5,
      idle: 6,
    });
  });

  it("leaves long digits inside a string alone", async () => {
    const value = { title: 'call "12345678901234567890"', note: "\\", x: "1234567890123456789" };
    expect(await scorecards(JSON.stringify(value))).toEqual([value]);
  });

  it("reads decimals with many digits as numbers", async () => {
    const numbers = `"a":0.30000000000000004,"b":-12.1234567890123456789,"c":1.5e-7`;
    expect(await scorecards(`{${numbers},"d":1234567890123456.5}`)).toEqual([
      { a: 0.30000000000000004, b: -12.123456789012346, c: 1.5e-7, d: 1234567890123456.5 },
    ]);
  });

  it("quotes nothing of an answer it cannot read", async () => {
    await expect(answering(200, "<html>secret").users()).rejects.toThrow(
      /^gong \/v2\/users: the answer is not JSON$/,
    );
  });

  it("fails on an answer without its list, rather than reading it as empty", async () => {
    await expect(answering(200, {}).calls(RANGE, false)).rejects.toThrow(/no calls/);
    await expect(answering(200, {}).profileUsers("1")).rejects.toThrow(/no users/);
  });
});

describe("listing calls", () => {
  it("asks for no CRM context, media or tracker timings", async () => {
    const { gong, client, ids } = withCalls(1);
    const [call] = (await client.calls(RANGE, true)).items;
    await client.callsById(ids, true);
    expect(gong.requests).toHaveLength(2);
    for (const { path, body } of gong.requests) {
      expect(path).toBe("/v2/calls/extensive");
      expect(body.contentSelector).toEqual({
        context: "None",
        exposedFields: {
          parties: true,
          content: {
            structure: true,
            topics: true,
            trackers: true,
            aiTrackerSummary: true,
            brief: true,
            outline: true,
            highlights: true,
            callOutcome: true,
            keyPoints: true,
          },
          interaction: {
            speakers: true,
            video: true,
            personInteractionStats: true,
            questions: true,
          },
          collaboration: { publicComments: true },
        },
      });
    }
    expect(call).not.toHaveProperty("context");
    expect(call).not.toHaveProperty("media");
    expect(call).toHaveProperty("content");
  });

  it("asks for people only when content is not wanted", async () => {
    const { gong, client, owner } = withCalls(1);
    const [call] = (await client.calls(RANGE, false)).items;
    expect(gong.requests[0]!.body).toEqual({
      filter: { fromDateTime: RANGE.from, toDateTime: RANGE.to },
      contentSelector: { context: "None", exposedFields: { parties: true } },
    });
    expect(call).toEqual({
      metaData: expect.objectContaining({ id: "101", primaryUserId: owner, isPrivate: false }),
      parties: [expect.objectContaining({ userId: owner, methods: ["Invitee", "Attendee"] })],
    });
  });

  it("pages with the same request and Gong's cursor", async () => {
    const { gong, client } = withCalls(3);
    gong.pageSize = 2;
    const first = await client.calls(RANGE, false);
    const second = await client.calls(RANGE, false, first.cursor);
    expect([idsOf(first.items), idsOf(second.items)]).toEqual([["101", "102"], ["103"]]);
    expect(second.cursor).toBeUndefined();
    const [one, two] = gong.requests.map((r) => r.body);
    expect(two).toEqual({ ...one, cursor: first.cursor });
  });

  it("reads 404 on a listing as empty", async () => {
    const client = new GongClient(new FakeGong().source());
    const none = { items: [], cursor: undefined };
    expect(await client.calls(RANGE, true)).toEqual(none);
    expect(await client.answeredScorecards(RANGE)).toEqual(none);
    for (const kind of ["interaction", "aggregate", "daily"] as const) {
      // For daily ones, Gong documents it as a user not found.
      expect(await client.stats(kind, DAYS, ["1"])).toBeUndefined();
    }
  });

  it("does not read a 404 that is not Gong's as empty", async () => {
    await expect(answering(404, "<html>no such host").calls(RANGE, true)).rejects.toThrow(/404/);
  });

  it("starts over, rather than ending, when a later page answers 404", async () => {
    const client = refusing(404, "No calls found corresponding to the provided filters");
    await expect(client.calls(RANGE, true, "c2")).rejects.toBeInstanceOf(CursorExpired);
  });

  it("throws CursorExpired for a 400 about the cursor", async () => {
    const { gong, client } = withCalls(3);
    gong.pageSize = 2;
    const { cursor } = await client.calls(RANGE, false);
    gong.expireCursors();
    await expect(client.calls(RANGE, false, cursor)).rejects.toBeInstanceOf(CursorExpired);
    const other = refusing(400, "fromDateTime has the wrong format").calls(RANGE, false, "c");
    await expect(other).rejects.toThrow(/HTTP 400 \(fromDateTime has the wrong format\)/);
    await expect(other).rejects.not.toBeInstanceOf(CursorExpired);
  });

  it("throws TooLarge for a listing over the proxy's limit", async () => {
    const { gong, client } = withCalls(3);
    gong.responseLimit = 100;
    await expect(client.calls(RANGE, true)).rejects.toBeInstanceOf(TooLarge);
    // Pear's other failures stay as they are.
    const unreachable = new PearError(502, "UpstreamFailure", "proxy: connection refused");
    await expect(throwing(unreachable).calls(RANGE, true)).rejects.toBe(unreachable);
  });
});

describe("asking by id", () => {
  it("returns the other calls when one is still being processed", async () => {
    const { gong, client, ids } = withCalls(3);
    gong.processing("102");
    expect(idsOf(await client.callsById(ids, false))).toEqual(["101", "103"]);
    expect(asked(gong)).toEqual([ids, ["101", "103"]]);
  });

  it("returns the other transcripts when one is still being processed", async () => {
    const { gong, client, ids } = withCalls(50);
    gong.processing("125");
    const { transcripts } = await client.transcripts(ids);
    expect(transcripts.map((t) => t.callId)).toEqual(ids.filter((id) => id !== "125"));
    expect(transcripts[0]!.transcript).toHaveLength(1);
    expect(gong.requests).toHaveLength(2);
  });

  it("returns nothing when every call is gone", async () => {
    const { gong, client } = withCalls(0);
    expect(await client.callsById(["7", "8"], true)).toEqual([]);
    expect(gong.requests).toHaveLength(1);
  });

  it("halves a request by id whose 404 names no id", async () => {
    const { client, ids, gong } = withCalls(4);
    const source: SourceFetch = async (path, init) => {
      const answer = await gong.source()(path, init);
      if (answer.status !== 404) return answer;
      return Response.json({ requestId: "r", errors: ["No calls match"] }, { status: 404 });
    };
    gong.processing("103");
    const calls = await new GongClient(source).callsById(ids, false);
    expect(idsOf(calls)).toEqual(["101", "102", "104"]);
    expect(asked(gong)).toEqual([ids, ["101", "102"], ["103", "104"], ["103"], ["104"]]);
    expect(idsOf(await client.callsById([], false))).toEqual([]);
  });

  it("halves transcripts that are too large", async () => {
    const { gong, client, ids } = withCalls(4);
    gong.responseLimit = 500;
    expect((await client.transcripts(ids)).transcripts.map((t) => t.callId)).toEqual(ids);
    expect(asked(gong).slice(0, 2)).toEqual([ids, ["101", "102"]]);
  });

  it("gives up on one transcript that is too large alone, and returns the rest", async () => {
    const { gong, client, ids, owner } = withCalls(2);
    const long = "word ".repeat(1000);
    gong.addCall({ id: "999", started: STARTED, primaryUserId: owner, transcript: long });
    gong.responseLimit = 1000;
    const { transcripts, tooLarge } = await client.transcripts(["999", ...ids]);
    expect(transcripts.map((t) => t.callId)).toEqual(ids);
    // Named, as one that is not ready is not.
    expect(tooLarge).toEqual(["999"]);
  });

  it("reads a call that is too large alone without its content, never as gone", async () => {
    const { gong, client, owner } = withCalls(0);
    const content = { brief: "word ".repeat(1000) };
    gong.addCall({ id: "999", started: STARTED, primaryUserId: owner, content });
    gong.responseLimit = 1000;
    const calls = await client.callsById(["999"], true);
    expect(idsOf(calls)).toEqual(["999"]);
    expect(calls[0]).not.toHaveProperty("content");
    gong.responseLimit = 10;
    await expect(client.callsById(["999"], true)).rejects.toBeInstanceOf(TooLarge);
  });

  it("asks for at most 100 calls, 50 transcripts and 20 flows at a time", async () => {
    const { gong, client, ids } = withCalls(120);
    expect(await client.callsById(ids, false)).toHaveLength(120);
    expect(asked(gong).map((list) => list.length)).toEqual([100, 20]);
    gong.requests.length = 0;
    expect((await client.transcripts(ids)).transcripts).toHaveLength(120);
    expect(asked(gong).map((list) => list.length)).toEqual([50, 50, 20]);
    gong.requests.length = 0;
    const flows = Array.from({ length: 21 }, (_, i) => gong.addFlow({ name: `Flow ${i}` }));
    expect((await client.flowSteps(flows)).flows.map((flow) => flow.id)).toEqual(flows);
    expect(gong.requests.map((r) => r.body.flowIds.length)).toEqual([20, 1]);
  });

  it("asks for nothing when given no ids", async () => {
    // Without ids Gong would answer with everything.
    const { gong, client } = withCalls(1);
    expect(await client.callsById([], true)).toEqual([]);
    expect(await client.transcripts([])).toEqual({ transcripts: [], tooLarge: [] });
    expect(await client.flowSteps([])).toEqual({ flows: [], tooLarge: [] });
    expect(gong.requests).toEqual([]);
  });

  it("follows pages, so that no call is taken for gone", async () => {
    const { gong, client, ids } = withCalls(5);
    gong.pageSize = 2;
    expect(idsOf(await client.callsById(ids, false))).toEqual(ids);
  });
});

describe("refusals", () => {
  it("throws RateLimited with Retry-After on 429", async () => {
    const limited = answering(429, { errors: ["limit"] }, { "retry-after": "7" }).users();
    await expect(limited).rejects.toBeInstanceOf(RateLimited);
    await expect(limited).rejects.toMatchObject({ retryAfterSeconds: 7 });
  });

  it("throws GongRefused naming the scope on 401", async () => {
    const refused = refusing(401, "Missing required scope 'api:users:read'").users();
    await expect(refused).rejects.toBeInstanceOf(GongRefused);
    await expect(refused).rejects.toMatchObject({
      status: 401,
      message: "gong /v2/users: HTTP 401 (Missing required scope 'api:users:read')",
    });
  });

  it("tells a user without Gong Engage from one without tasks", async () => {
    expect(await refusing(403, "Access denied").tasks("1", "2")).toBeUndefined();
    const other = new GongClient(async () => new Response("<html>Blocked", { status: 403 }));
    await expect(other.tasks("1", "2")).rejects.toMatchObject({ status: 403 });
    expect(await answering(200, { tasks: [] }).tasks("1", "2")).toEqual([]);
    await expect(refusing(401, "scope").tasks("1", "2")).rejects.toBeInstanceOf(GongRefused);
  });

  it("refuses a user without Gong Engage, and leaves their email out of the error", async () => {
    const refused = refusing(403, "No license").flows("rep@example.com", "1");
    await expect(refused).rejects.toBeInstanceOf(GongRefused);
    await expect(refused).rejects.toMatchObject({
      status: 403,
      message: "gong /v2/flows: HTTP 403 (No license)",
    });
  });

  it("passes on what pear and the pacing hook throw", async () => {
    const unavailable = new ConnectionUnavailable("needs an admin");
    await expect(throwing(unavailable).users()).rejects.toBe(unavailable);
    const { gong, ids } = withCalls(3);
    gong.processing("102");
    const spent = new Error("no requests left");
    let left = 1;
    const client = new GongClient(gong.source(), async () => {
      if (left-- === 0) throw spent;
    });
    await expect(client.callsById(ids, false)).rejects.toBe(spent);
    expect(gong.requests).toHaveLength(1);
  });
});

describe("users and profiles", () => {
  it("pages users, inactive ones included", async () => {
    const gong = new FakeGong();
    const boss = gong.addUser({ emailAddress: "boss@example.com" });
    const rep = gong.addUser({ emailAddress: "rep@example.com", managerId: boss, active: false });
    gong.pageSize = 1;
    const client = new GongClient(gong.source());
    const first = await client.users();
    const second = await client.users(first.cursor);
    expect(first.items).toMatchObject([{ id: boss, active: true }]);
    expect(second).toMatchObject({ items: [{ id: rep, managerId: boss, active: false }] });
    expect(second.cursor).toBeUndefined();
  });

  it("reads each workspace's profiles, and who has them", async () => {
    const gong = new FakeGong();
    const west = gong.addWorkspace({ name: "West" });
    const lead = gong.addUser({ emailAddress: "lead@example.com" });
    const gone = gong.addUser({ emailAddress: "gone@example.com", active: false });
    const id = gong.addProfile({
      workspaceId: west,
      callsAccess: { permissionLevel: "own", teamLeadIds: [lead] },
      coachingAccess: { permissionLevel: "something-new", teamLeadIds: [] },
      insightsAccess: { permissionLevel: "all", teamLeadIds: [] },
      coaching: false,
      userIds: [lead, gone],
    });
    const client = new GongClient(gong.source());
    const workspaces = await client.workspaces();
    expect(workspaces.map((w) => w.name)).toEqual(["Main", "West"]);
    expect(await client.profiles(workspaces[0]!.id)).toEqual([]);
    expect(await client.profiles(west)).toEqual([
      {
        id,
        workspace: west,
        coaching: false,
        teamStats: true,
        activity: true,
        access: {
          calls: { level: "own", teamLeadIds: [lead] },
          coaching: { level: "something-new", teamLeadIds: [] },
          insights: { level: "all", teamLeadIds: [] },
        },
      },
    ]);
    expect(await client.profileUsers(id)).toEqual([lead]);
  });

  it("gives a missing setting no access, and drops empty ids", async () => {
    const profiles = [
      { id: "1", callsAccess: { permissionLevel: "own", teamLeadIds: [null, "", "5"] } },
      { id: "2", callsAccess: null, coachingAccess: {}, insightsAccess: { permissionLevel: null } },
    ];
    const none = { level: "none", teamLeadIds: [] };
    expect(await answering(200, { profiles }).profiles("W")).toEqual([
      {
        id: "1",
        workspace: "W",
        access: { calls: { level: "own", teamLeadIds: ["5"] }, coaching: none, insights: none },
      },
      { id: "2", workspace: "W", access: { calls: none, coaching: none, insights: none } },
    ]);
    const users = [{ id: "7" }, { id: null }, { id: "" }, {}, null];
    expect(await answering(200, { users }).profileUsers("1")).toEqual(["7"]);
  });
});

describe("scorecards, statistics and coaching", () => {
  it("asks for manual and automatic scorecards by the day of the call", async () => {
    const { gong, client, ids, owner } = withCalls(1);
    gong.addScorecard({ callId: ids[0]!, reviewedUserId: owner, reviewMethod: "AUTOMATIC" });
    const { items } = await client.answeredScorecards(RANGE);
    expect(items).toMatchObject([{ callId: ids[0], reviewedUserId: owner, reviewerUserId: null }]);
    // The days are in the company's time zone, a day behind or ahead of UTC; the last is exclusive.
    expect(gong.requests[0]!.body).toEqual({
      filter: { callFromDate: "2026-11-30", callToDate: "2027-01-02", reviewMethod: "BOTH" },
    });
    await client.answeredScorecards(DAYS);
    expect(gong.requests[1]!.body.filter).toMatchObject({
      callFromDate: "2026-12-01",
      callToDate: "2026-12-31",
    });
  });

  it("asks for scorecards by the day of the review", async () => {
    const { gong, client, ids } = withCalls(1);
    const add = (reviewTime: string) => gong.addScorecard({ callId: ids[0]!, reviewTime });
    const [first] = ["2026-12-30T23:00:00Z", "2026-12-31T00:00:00Z"].map(add);
    const { items } = await client.answeredScorecards(DAYS, undefined, "review");
    expect(items).toMatchObject([{ answeredScorecardId: first }]);
    expect(gong.requests[0]!.body.filter).toEqual({
      reviewFromDate: "2026-12-01",
      reviewToDate: "2026-12-31",
      reviewMethod: "BOTH",
    });
  });

  const range = {
    fromDateTime: "2026-12-01T00:00:00Z",
    toDateTime: "2026-12-31T00:00:00Z",
    timeZone: "UTC",
  };
  it.each([
    ["interaction", "/v2/stats/interaction", "personInteractionStats", range],
    ["aggregate", "/v2/stats/activity/aggregate", "userAggregateActivityStats", range],
    // Gong gives none for these: each day in it has its own dates.
    ["daily", "/v2/stats/activity/day-by-day", "userDailyActivityStats", {}],
  ] as const)("reads %s statistics, with Gong's range", async (kind, path, field, given) => {
    const { gong, client, owner } = withCalls(2);
    expect(await client.stats(kind, DAYS, [owner])).toStrictEqual([
      {
        userId: owner,
        userEmailAddress: expect.any(String),
        [field]: expect.anything(),
        ...given,
      },
    ]);
    const filter = { fromDate: DAYS.from, toDate: DAYS.to, userIds: [owner] };
    expect(gong.requests).toEqual([{ path, body: { filter } }]);
  });

  it("reads statistics of the users asked for alone, on every page", async () => {
    const { gong, client, owner } = withCalls(1);
    const ids = ["7", "8", "9"].map((id) => {
      gong.addUser({ id, emailAddress: `${id}@example.com` });
      gong.addCall({ started: "2026-12-02T10:00:00Z", primaryUserId: id });
      return id;
    });
    gong.pageSize = 2;
    const read = await client.stats("aggregate", DAYS, ids);
    expect(read!.map((item) => item.userId)).toEqual(ids);
    gong.requests.length = 0;
    // Asked with no ids, Gong would answer with everyone's.
    expect(await client.stats("aggregate", DAYS, [])).toEqual([]);
    expect(gong.requests).toEqual([]);
    expect(await client.stats("aggregate", DAYS, [owner])).toHaveLength(1);
  });

  it("are refused for a range that ends after today, as Gong does", async () => {
    const { gong, client, owner } = withCalls(1);
    gong.today = "2026-12-30";
    await expect(client.stats("daily", DAYS, [owner])).rejects.toThrow("HTTP 400");
    gong.today = "2026-12-31";
    expect(await client.stats("daily", DAYS, [owner])).toHaveLength(1);
  });

  it("adds the range, time zone and workspace to coaching", async () => {
    const gong = new FakeGong();
    const vp = gong.addUser({ emailAddress: "vp@example.com" });
    const manager = gong.addUser({ emailAddress: "m@example.com", managerId: vp });
    const rep = gong.addUser({ emailAddress: "r@example.com", managerId: manager });
    const client = new GongClient(gong.source());
    expect(await client.coaching("W1", vp, RANGE)).toEqual([
      {
        manager: expect.objectContaining({ id: manager }),
        directReportsMetrics: [
          { report: expect.objectContaining({ id: rep }), metrics: expect.anything() },
        ],
        fromDateTime: RANGE.from,
        toDateTime: RANGE.to,
        timeZone: "UTC",
        workspaceId: "W1",
      },
    ]);
    const { pathname, searchParams } = new URL(gong.requests[0]!.path, "https://gong");
    expect(pathname).toBe("/v2/coaching");
    expect(Object.fromEntries(searchParams)).toEqual({
      "workspace-id": "W1",
      "manager-id": vp,
      from: RANGE.from,
      to: RANGE.to,
    });
    expect(await client.coaching("W1", manager, RANGE)).toEqual([]);
  });
});

describe("settings, flows and tasks", () => {
  it("reads each kind of setting", async () => {
    const gong = new FakeGong();
    const main = gong.workspaces[0]!.id;
    gong.settings.keywordTrackers.push({ trackerId: "1", workspaceId: main });
    gong.settings.aiTrackers.push({ trackerId: "2", workspaceId: main });
    gong.settings.scorecards.push(
      { scorecardId: "3", workspaceId: main },
      { scorecardId: "4", workspaceId: "99" },
    );
    gong.settings.briefs.push({ briefId: "5", workspaceId: main });
    gong.settings.outcomes.push({ callOutcome: "Connected" });
    const client = new GongClient(gong.source());
    expect(await client.settings("trackers", main)).toEqual([
      { trackerId: "1", workspaceId: main, trackerList: "keywordTrackers" },
      { trackerId: "2", workspaceId: main, trackerList: "aiTrackers" },
    ]);
    expect(await client.settings("scorecards")).toHaveLength(2);
    // Gong lists every workspace's scorecards; the client keeps the one asked for.
    expect(await client.settings("scorecards", main)).toMatchObject([{ scorecardId: "3" }]);
    expect(await client.settings("briefs", main)).toMatchObject([{ briefId: "5" }]);
    expect(await client.settings("outcomes")).toEqual([{ callOutcome: "Connected" }]);
    expect(gong.requests.map((r) => r.path)).toEqual([
      `/v2/settings/trackers?workspaceId=${main}`,
      "/v2/settings/scorecards",
      "/v2/settings/scorecards",
      `/v2/settings/briefs?workspaceId=${main}`,
      "/v2/call-outcomes",
    ]);
  });

  it("lists the flows a user sees, and their steps", async () => {
    const gong = new FakeGong();
    const main = gong.workspaces[0]!.id;
    gong.addUser({ emailAddress: "rep@example.com" });
    const open = gong.addFlow({ name: "Open", steps: [{ id: "1", stepOrder: 1 }] });
    const own = gong.addFlow({ visibility: "Personal", owner: "rep@example.com" });
    gong.addFlow({ visibility: "Personal", owner: "other@example.com" });
    const client = new GongClient(gong.source());
    const { items } = await client.flows("rep@example.com", main);
    expect(items.map((flow) => flow.id)).toEqual([open, own]);
    expect(items[0]).not.toHaveProperty("steps");
    // One deleted since it was listed does not cost the others.
    expect(await client.flowSteps(["404", open])).toMatchObject({
      flows: [{ id: open, steps: [{ id: "1", stepOrder: 1 }] }],
      tooLarge: [],
    });
  });

  it("asks for every task of a user in a workspace", async () => {
    const gong = new FakeGong();
    const main = gong.workspaces[0]!.id;
    const rep = gong.addUser({ emailAddress: "rep@example.com" });
    const id = gong.addTask({ userId: rep, status: "DONE" });
    const client = new GongClient(gong.source());
    expect(await client.tasks(rep, main)).toMatchObject([{ id, userId: rep, status: "DONE" }]);
    expect(gong.requests[0]).toEqual({
      path: "/v2/tasks",
      body: {
        filter: {
          userId: rep,
          workspaceId: main,
          types: ["FLOW", "MANUAL"],
          taskAction: ["CALL"],
          status: ["OPEN", "DONE", "DISMISSED"],
        },
      },
    });
  });
});

describe("a listing that Gong documents as not paged", () => {
  type Read = (client: GongClient) => Promise<unknown>;
  const LISTINGS: [string, Read][] = [
    ["workspaces", (c) => c.workspaces()],
    ["profiles", (c) => c.profiles("1")],
    ["users", (c) => c.profileUsers("1")],
    ["coachingData", (c) => c.coaching("1", "2", { from: STARTED, to: STARTED })],
    ["tasks", (c) => c.tasks("1", "2")],
    ["scorecards", (c) => c.settings("scorecards")],
    ["briefs", (c) => c.settings("briefs", "1")],
    ["outcomes", (c) => c.settings("outcomes")],
    ["trackers", (c) => c.settings("trackers", "1")],
  ];

  it.each(LISTINGS)("is refused with a cursor, as the rest would look gone: %s", async (list, read) => {
    const body = { [list]: [], keywordTrackers: [], aiTrackers: [] };
    const paged = { ...body, records: { totalRecords: 200, cursor: "next" } };
    await expect(read(answering(200, paged))).rejects.toBeInstanceOf(BadAnswer);
    await expect(read(answering(200, paged))).rejects.toThrow(/^gong \/v2\/\S+: /);
    // That it was the only page is fine.
    const whole = { ...body, records: { totalRecords: 0, cursor: null } };
    expect(await read(answering(200, whole))).toEqual([]);
  });
});

describe("the fake", () => {
  it("fails the next request to a path, as told", async () => {
    const { gong, client } = withCalls(1);
    gong.failNext("/v2/calls/extensive", 500);
    await expect(client.calls(RANGE, false)).rejects.toThrow(/HTTP 500/);
    gong.failNext("/v2/calls/extensive", 429);
    await expect(client.calls(RANGE, false)).rejects.toBeInstanceOf(RateLimited);
    expect((await client.calls(RANGE, false)).items).toHaveLength(1);
  });

  it("sends ids as numbers where Gong does", async () => {
    const { gong, ids, owner } = withCalls(1);
    gong.addScorecard({ callId: ids[0]!, reviewedUserId: owner });
    const body = JSON.stringify({ filter: { reviewMethod: "BOTH" } });
    const answer = await gong.source()("/v2/stats/activity/scorecards", { method: "POST", body });
    expect(await answer.text()).toContain(`"callId":101,`);
  });
});
