// An in-memory Gong for tests: one company's users, permission profiles, workspaces, calls,
// scorecards, flows and tasks, and the endpoints the connector reads, with Gong's response shapes,
// paging and errors.
//
// What it models, as Gong documents it:
// - One company-wide token that reads everything, private calls included.
// - Lists in pages of 100 (pageSize), with records.cursor while there are more. A cursor can expire:
//   400.
// - 404 where a listing would be empty, and for a request by id that names a call which is gone or
//   still being processed: the message lists those ids, and none of the other calls come back.
// - CRM data and media on calls only when asked for, so a test can tell that they were not.
// - Ids as strings, but as 64-bit numbers in scorecards and tasks.
// - Statistics and coaching worked out from the calls and reporting lines.
//
// source() stands in for pear's proxy too: an answer over responseLimit is pear's 502.
//
// It imports nothing at runtime, so `node server-main.ts` runs it from a read-only mount (Node
// strips the types); source(), which needs the SDK's PearError, loads it when it is needed.

import type { SourceFetch } from "@habitat-network/connector-sdk";

/** The token source() sends; a server adds those it gives out. */
export const FAKE_TOKEN = "fake-gong-token";

type Fields = Record<string, unknown>;

interface FakeUser {
  id: string;
  emailAddress: string;
  active: boolean;
  managerId?: string;
  /** Has a Gong Engage license, so flows and tasks. Not in Gong's answers. */
  engage: boolean;
  [field: string]: unknown;
}

interface FakeProfile {
  id: string;
  workspaceId: string;
  userIds: string[];
  [field: string]: unknown;
}

interface FakeParty {
  userId?: string;
  methods?: string[];
  [field: string]: unknown;
}

interface FakeCall {
  metaData: {
    id: string;
    started: string;
    workspaceId?: string;
    primaryUserId?: string;
    isPrivate?: boolean;
    [field: string]: unknown;
  };
  parties: FakeParty[];
  content: Fields;
  transcript?: { speakerId: string; topic: string; sentences: Fields[] }[];
}

interface FakeScorecard {
  answeredScorecardId: string;
  callId: string;
  callStartTime: string;
  reviewTime: string;
  reviewMethod: string;
  [field: string]: unknown;
}

interface FakeFlow {
  id: string;
  workspaceId: string;
  visibility: string;
  /** The email address of who sees it, unless its visibility is Company. */
  owner?: string;
  description?: string;
  steps: Fields[];
  [field: string]: unknown;
}

interface FakeTask {
  id: string;
  userId: string;
  workspaceId: string;
  status: string;
  type: string;
  [field: string]: unknown;
}

/** Fields Gong sends as 64-bit numbers in scorecards and tasks. */
const NUMBERS = new Set([
  "answeredScorecardId",
  "callId",
  "editorUserId",
  "id",
  "questionId",
  "questionRevisionId",
  "reviewedUserId",
  "reviewerUserId",
  "scorecardId",
  "updaterUserId",
  "userId",
  "workspaceId",
]);

/** JSON with those ids as numbers, every digit kept. */
function withNumbers(body: unknown): string {
  const marked = JSON.stringify(body, (key, value) =>
    NUMBERS.has(key) && typeof value === "string" && /^\d+$/.test(value) ? `int64:${value}` : value,
  );
  return marked.replace(/"int64:(\d+)"/g, "$1");
}

const answer = (status: number, body: unknown, headers: Record<string, string> = {}) =>
  new Response(typeof body === "string" ? body : JSON.stringify(body), {
    status,
    headers: { "content-type": "application/json", ...headers },
  });

const refuse = (status: number, ...errors: string[]) =>
  answer(status, { requestId: "fake", errors }, status === 429 ? { "retry-after": "7" } : {});

const day = (dateTime: string) => dateTime.slice(0, 10);

/** The fields of from whose names are true in wanted. */
const pick = (from: Fields, wanted: Record<string, boolean> = {}) =>
  Object.fromEntries(Object.entries(from).filter(([name]) => wanted[name]));

export class FakeGong {
  readonly users: FakeUser[] = [];
  readonly profiles: FakeProfile[] = [];
  readonly workspaces: { id: string; name: string }[] = [];
  readonly calls: FakeCall[] = [];
  readonly scorecards: FakeScorecard[] = [];
  readonly flows: FakeFlow[] = [];
  readonly tasks: FakeTask[] = [];
  /** The company's settings, as Gong returns them. */
  readonly settings: Record<
    "keywordTrackers" | "aiTrackers" | "scorecards" | "briefs" | "outcomes",
    Fields[]
  > = { keywordTrackers: [], aiTrackers: [], scorecards: [], briefs: [], outcomes: [] };

  /** Every request, oldest first: its path with the query string, and its JSON body. */
  readonly requests: { path: string; body: any }[] = [];
  readonly tokens = new Set([FAKE_TOKEN]);
  pageSize = 100;
  /** Bytes pear's proxy returns at most. */
  responseLimit = 5 << 20;
  timeZone = "UTC";
  /** The company's day, YYYY-MM-DD. With one, statistics up to a later day are refused. */
  today?: string;
  /** Scorecards up to a later day are refused too. Gong does not say whether it does that. */
  refusesFutureScorecards = false;

  private readonly faults: { path: string; status: number; body?: unknown }[] = [];
  private readonly unready = new Set<string>();
  /** Cursors name the generation they are from; expireCursors starts another. */
  private cursors = 1;
  /** Too large for a JavaScript number, as Gong's ids are. */
  private lastId = 7782342274025937000n;

  constructor() {
    this.addWorkspace({ name: "Main" });
  }

  // ---- changing the company ---------------------------------------------

  // Each takes fields as Gong names them, fills in the rest, and returns the id.

  addWorkspace(w: { id?: string; name: string }): string {
    const id = w.id ?? this.newId();
    this.workspaces.push({ ...w, id });
    return id;
  }

  addUser(u: Partial<FakeUser> & { emailAddress: string }): string {
    const id = u.id ?? this.newId();
    this.users.push({ active: true, engage: true, ...u, id });
    return id;
  }

  /** In the first workspace, with every page open, unless told otherwise. */
  addProfile(p: Partial<FakeProfile>): string {
    const id = p.id ?? this.newId();
    this.profiles.push({
      name: `Profile ${id}`,
      workspaceId: this.main(),
      userIds: [],
      callsAndSearch: true,
      coaching: true,
      teamStats: true,
      activity: true,
      ...p,
      id,
    });
    return id;
  }

  /**
   * A call in the first workspace, not private, attended by its owner. The transcript is a line for
   * each thing said. Pass isPrivate as undefined for a call without the field.
   */
  addCall(c: {
    id?: string;
    started?: string;
    primaryUserId?: string;
    isPrivate?: boolean;
    workspaceId?: string;
    parties?: FakeParty[];
    content?: Fields;
    transcript?: string;
    [field: string]: unknown;
  }): string {
    const { parties, content = { brief: "A brief." }, transcript, ...given } = c;
    const id = given.id ?? this.newId();
    const owner = given.primaryUserId;
    this.calls.push({
      metaData: {
        title: `Call ${id}`,
        started: new Date().toISOString(),
        workspaceId: this.main(),
        isPrivate: false,
        ...given,
        id,
      },
      parties: parties ?? (owner ? [{ userId: owner, methods: ["Invitee", "Attendee"] }] : []),
      content,
      transcript: transcript
        ?.split("\n")
        .map((text) => ({
          speakerId: "1",
          topic: "Call setup",
          sentences: [{ start: 0, end: 1000, text }],
        })),
    });
    return id;
  }

  setPrivate(id: string, on: boolean): void {
    this.call(id).metaData.isPrivate = on;
  }

  /** Gong is still processing the call, or has finished. */
  processing(id: string, on = true): void {
    if (on) this.unready.add(id);
    else this.unready.delete(id);
  }

  deleteCall(id: string): void {
    this.calls.splice(this.calls.indexOf(this.call(id)), 1);
  }

  addScorecard(s: Partial<FakeScorecard> & { callId: string }): string {
    const id = s.answeredScorecardId ?? this.newId();
    const { started } = this.call(s.callId).metaData;
    this.scorecards.push({
      callStartTime: started,
      reviewTime: started,
      reviewerUserId: null,
      reviewMethod: "MANUAL",
      visibilityType: "PUBLIC",
      answers: [],
      ...s,
      answeredScorecardId: id,
    });
    return id;
  }

  addFlow(f: Partial<FakeFlow>): string {
    const id = f.id ?? this.newId();
    this.flows.push({ workspaceId: this.main(), visibility: "Company", steps: [], ...f, id });
    return id;
  }

  addTask(t: Partial<FakeTask> & { userId: string }): string {
    const id = t.id ?? this.newId();
    this.tasks.push({
      workspaceId: this.main(),
      status: "OPEN",
      type: "MANUAL",
      actions: ["CALL"],
      ...t,
      id,
    });
    return id;
  }

  // ---- going wrong ------------------------------------------------------

  /** The next request to this path (without a query) gets this answer; a string body goes as it is. */
  failNext(path: string, status: number, body?: unknown): void {
    this.faults.push({ path, status, body });
  }

  /** No cursor given out so far works any more. */
  expireCursors(): void {
    this.cursors++;
  }

  // ---- the API ----------------------------------------------------------

  /** Requests as the connector sends them, through pear's proxy. */
  source(): SourceFetch {
    return async (path, init = {}) => {
      const res = await this.handle(
        new Request(`https://us-12345.api.gong.io${path}`, {
          method: init.method,
          headers: { ...init.headers, authorization: `Bearer ${FAKE_TOKEN}` },
          body: init.body,
        }),
      );
      const body = await res.arrayBuffer();
      if (body.byteLength > this.responseLimit) {
        const { PearError } = await import("@habitat-network/connector-sdk");
        throw new PearError(502, "UpstreamFailure", "the source's response is too large");
      }
      return new Response(body, res);
    };
  }

  handle = async (req: Request): Promise<Response> => {
    const token = /^Bearer (.+)$/.exec(req.headers.get("authorization") ?? "")?.[1];
    if (!token || !this.tokens.has(token)) return refuse(401, "Invalid access token");
    const url = new URL(req.url);
    const text = await req.text();
    let body: any;
    try {
      body = text ? JSON.parse(text) : undefined;
    } catch {
      return refuse(400, "The request body isn't valid JSON");
    }
    this.requests.push({ path: url.pathname + url.search, body });

    const fault = this.faults.findIndex((f) => f.path === url.pathname);
    if (fault >= 0) {
      const [{ status, body: given }] = this.faults.splice(fault, 1) as [(typeof this.faults)[0]];
      return given === undefined ? refuse(status, "Told to fail") : answer(status, given);
    }
    if (req.method === "POST" && !body) return refuse(400, "The request has no body");

    const query = url.searchParams;
    const cursor = body?.cursor ?? query.get("cursor") ?? undefined;
    const filter = body?.filter ?? {};
    switch (`${req.method} ${url.pathname}`) {
      case "GET /v2/users":
        return this.paged("users", this.users.map(({ engage: _, ...user }) => user), cursor);
      case "GET /v2/workspaces":
        return answer(200, { workspaces: this.workspaces });
      case "GET /v2/all-permission-profiles":
        return this.listProfiles(query.get("workspaceId"));
      case "GET /v2/permission-profile/users":
        return this.listProfileUsers(query.get("profileId"));
      case "POST /v2/calls/extensive":
        return this.listCalls(filter, body.contentSelector, cursor);
      case "POST /v2/calls/transcript":
        return this.listTranscripts(filter, cursor);
      case "POST /v2/stats/activity/scorecards":
        return this.listScorecards(filter, cursor);
      case "POST /v2/stats/interaction":
        return this.statistics("peopleInteractionStats", filter, cursor, () => ({
          personInteractionStats: [{ name: "Talk Ratio", value: 0.5 }],
        }));
      case "POST /v2/stats/activity/aggregate":
        return this.statistics("usersAggregateActivityStats", filter, cursor, (calls) => ({
          userAggregateActivityStats: { callsAsHost: calls.length },
        }));
      case "POST /v2/stats/activity/day-by-day":
        return this.statistics("usersDetailedActivities", filter, cursor, (calls) => ({
          userDailyActivityStats: [...new Set(calls.map((c) => day(c.metaData.started)))]
            .sort()
            .map((fromDate) => ({
              fromDate,
              callsAsHost: calls
                .filter((c) => day(c.metaData.started) === fromDate)
                .map((c) => c.metaData.id),
            })),
        }), false);
      case "GET /v2/coaching":
        return this.coaching(query.get("manager-id"));
      case "GET /v2/settings/trackers": {
        const { keywordTrackers, aiTrackers } = this.settings;
        const here = this.inWorkspace(query.get("workspaceId"));
        return answer(200, {
          keywordTrackers: keywordTrackers.filter(here),
          aiTrackers: aiTrackers.filter(here),
        });
      }
      case "GET /v2/settings/scorecards":
        return answer(200, withNumbers({ scorecards: this.settings.scorecards }));
      case "GET /v2/settings/briefs": {
        const here = this.inWorkspace(query.get("workspaceId"));
        return answer(200, { briefs: this.settings.briefs.filter(here) });
      }
      case "GET /v2/call-outcomes":
        return answer(200, { outcomes: this.settings.outcomes });
      case "GET /v2/flows":
        return this.listFlows(query.get("flowOwnerEmail"), query.get("workspaceId"), cursor);
      case "POST /v2/flows/steps":
        return this.flowSteps(body.flowIds ?? []);
      case "POST /v2/tasks":
        return this.listTasks(filter);
      default:
        return refuse(404, `No endpoint ${req.method} ${url.pathname}`);
    }
  };

  private listProfiles(workspace: string | null): Response {
    if (!workspace) return refuse(400, "workspaceId is missing");
    if (!this.workspaces.some((w) => w.id === workspace)) return refuse(401, "No such workspace");
    const profiles = this.profiles.filter((p) => p.workspaceId === workspace);
    return answer(200, {
      profiles: profiles.map(({ userIds: _, workspaceId: __, ...profile }) => profile),
    });
  }

  private listProfileUsers(id: string | null): Response {
    const profile = this.profiles.find((p) => p.id === id);
    if (!profile) return refuse(401, "No such permission profile");
    const users = this.users.filter((u) => u.active && profile.userIds.includes(u.id));
    return answer(200, { users: users.map(({ id, emailAddress }) => ({ id, emailAddress })) });
  }

  private listCalls(filter: any, selector: any = {}, cursor?: string): Response {
    const found = this.callsFor(filter);
    if (found instanceof Response) return found;
    const { parties, content, interaction, collaboration, media } = selector.exposedFields ?? {};
    if (content?.aiTrackerSummary && !content.trackers) {
      return refuse(400, "aiTrackerSummary requires trackers");
    }
    const crm = (selector.context ?? "None") !== "None";
    const context = (objectType: string) => [
      { system: "Salesforce", objects: [{ objectType, objectId: "0061", fields: [] }] },
    ];
    const statistics = {
      speakers: [],
      interactionStats: [{ name: "Talk Ratio", value: 0.5 }],
      video: [],
      questions: { companyCount: 1, nonCompanyCount: 2 },
    };
    const views = found.map((call) => ({
      metaData: call.metaData,
      ...(crm && { context: context("Opportunity") }),
      ...(parties && {
        parties: call.parties.map((p) => (crm ? { ...p, context: context("Contact") } : p)),
      }),
      ...(content && { content: pick(call.content, content) }),
      ...(interaction && {
        interaction: pick(statistics, {
          ...interaction,
          interactionStats: interaction.personInteractionStats,
        }),
      }),
      ...(collaboration?.publicComments && { collaboration: { publicComments: [] } }),
      ...(media && { media: { audioUrl: "https://media.example/audio" } }),
    }));
    return this.paged("calls", views, cursor);
  }

  private listTranscripts(filter: any, cursor?: string): Response {
    const found = this.callsFor(filter);
    if (found instanceof Response) return found;
    const transcripts = found
      .filter((call) => call.transcript)
      .map((call) => ({ callId: call.metaData.id, transcript: call.transcript }));
    return this.paged("callTranscripts", transcripts, cursor);
  }

  /** The calls a filter picks, oldest first, or Gong's refusal. */
  private callsFor(filter: {
    fromDateTime?: string;
    toDateTime?: string;
    workspaceId?: string;
    callIds?: string[];
  }): FakeCall[] | Response {
    const { callIds } = filter;
    if (callIds && filter.workspaceId) {
      return refuse(400, "callIds and workspaceId can't be sent together");
    }
    const has = (id: string) => this.calls.some((call) => call.metaData.id === id);
    const missing = callIds?.filter((id) => !has(id) || this.unready.has(id));
    if (missing?.length) {
      return refuse(404, `Calls not found or still being processed: ${missing.join(", ")}`);
    }
    const from = Date.parse(filter.fromDateTime ?? "1970-01-01T00:00:00Z");
    const to = Date.parse(filter.toDateTime ?? "9999-01-01T00:00:00Z");
    if (Number.isNaN(from) || Number.isNaN(to)) return refuse(400, "A date has the wrong format");
    const at = (call: FakeCall) => Date.parse(call.metaData.started);
    const found = this.calls
      .filter((call) => at(call) >= from && at(call) < to)
      .filter((call) => !callIds || callIds.includes(call.metaData.id))
      .filter((call) => !filter.workspaceId || call.metaData.workspaceId === filter.workspaceId)
      .sort((a, b) => at(a) - at(b));
    return found.length ? found : refuse(404, "No calls match the request");
  }

  private listScorecards(
    filter: Partial<Record<string, string>>,
    cursor?: string,
  ): Response {
    const { callFromDate = "", callToDate = "9999", reviewMethod = "MANUAL" } = filter;
    const { reviewFromDate = "", reviewToDate = "9999" } = filter;
    if (callFromDate >= callToDate || reviewFromDate >= reviewToDate) {
      return refuse(400, "fromDate must be before toDate");
    }
    const { today } = this;
    const last = filter.callToDate ?? filter.reviewToDate;
    if (this.refusesFutureScorecards && today && last && last > today) {
      return refuse(400, "toDate must not be after today");
    }
    const found = this.scorecards
      .filter((s) => reviewMethod === "BOTH" || s.reviewMethod === reviewMethod)
      .filter((s) => day(s.callStartTime) >= callFromDate && day(s.callStartTime) < callToDate)
      .filter((s) => day(s.reviewTime) >= reviewFromDate && day(s.reviewTime) < reviewToDate);
    if (!found.length) return refuse(404, "No answered scorecards match the filters");
    return this.paged("answeredScorecards", found, cursor);
  }

  /**
   * One item for each user who owns calls that started in the range of days. ranged: the answer says
   * which range that was.
   */
  private statistics(
    list: string,
    filter: { fromDate?: string; toDate?: string; userIds?: string[] },
    cursor: string | undefined,
    of: (calls: FakeCall[]) => Fields,
    ranged = true,
  ): Response {
    const { fromDate, toDate, userIds } = filter;
    if (!fromDate || !toDate || fromDate >= toDate) {
      return refuse(400, "fromDate must be before toDate");
    }
    if (this.today && toDate > this.today) return refuse(400, "toDate must not be after today");
    const inRange = this.calls.filter(({ metaData: { started } }) => {
      return day(started) >= fromDate && day(started) < toDate;
    });
    const asked = this.users.filter((user) => !userIds?.length || userIds.includes(user.id));
    const items = asked.flatMap(({ id, emailAddress }) => {
      const calls = inRange.filter((call) => call.metaData.primaryUserId === id);
      return calls.length ? [{ userId: id, userEmailAddress: emailAddress, ...of(calls) }] : [];
    });
    if (!items.length) return refuse(404, "No user had activity in the date range");
    const range = {
      fromDateTime: `${fromDate}T00:00:00Z`,
      toDateTime: `${toDate}T00:00:00Z`,
      timeZone: this.timeZone,
    };
    return this.paged(list, items, cursor, ranged ? range : {});
  }

  /** Each active manager right below the senior one, with everybody under them. */
  private coaching(senior: string | null): Response {
    if (!senior) return refuse(400, "manager-id is missing");
    const reportsOf = (id: string) => this.users.filter((u) => u.managerId === id);
    const below = (id: string, seen = new Set([id])): FakeUser[] =>
      reportsOf(id)
        .filter((u) => !seen.has(u.id) && seen.add(u.id))
        .flatMap((u) => [u, ...below(u.id, seen)]);
    const person = ({ id, emailAddress }: FakeUser) => ({ id, emailAddress });
    const managers = reportsOf(senior).filter((u) => u.active && reportsOf(u.id).length);
    return answer(200, {
      coachingData: managers.map((manager) => ({
        manager: person(manager),
        directReportsMetrics: below(manager.id).map((report) => ({
          report: person(report),
          metrics: { callsListened: [] },
        })),
      })),
    });
  }

  private listFlows(email: string | null, workspace: string | null, cursor?: string): Response {
    if (!email) return refuse(400, "flowOwnerEmail is missing");
    if (!this.users.some((u) => u.emailAddress === email && u.engage)) {
      return refuse(403, "The user doesn't have a Gong Engage license");
    }
    const flows = this.flows
      .filter((f) => f.workspaceId === (workspace ?? this.main()))
      .filter((f) => f.visibility === "Company" || f.owner === email);
    return this.paged(
      "flows",
      flows.map(({ steps: _, description: __, owner: ___, workspaceId: ____, ...flow }) => flow),
      cursor,
    );
  }

  private flowSteps(ids: string[]): Response {
    if (ids.length < 1 || ids.length > 20) return refuse(400, "flowIds must have 1 to 20 ids");
    const missing = ids.find((id) => !this.flows.some((f) => f.id === id));
    if (missing) return refuse(404, `No flow found with ID ${missing}`);
    const flows = this.flows.filter((f) => ids.includes(f.id));
    return answer(200, {
      flows: flows.map(({ owner: _, workspaceId: __, ...flow }) => flow),
    });
  }

  private listTasks(filter: {
    userId?: string;
    workspaceId?: string;
    types?: string[];
    taskAction?: string[];
    status?: string[];
  }): Response {
    const { userId, workspaceId = this.main(), types, taskAction, status } = filter;
    if (!userId || !types || !taskAction || !status) return refuse(400, "A field is missing");
    if (!this.users.some((u) => u.id === userId && u.engage)) return refuse(403, "Access denied");
    const tasks = this.tasks
      .filter((t) => t.userId === userId && t.workspaceId === workspaceId)
      .filter((t) => types.includes(t.type) && status.includes(t.status));
    return answer(200, withNumbers({ tasks: tasks.map(({ workspaceId: _, ...task }) => task) }));
  }

  // ---- internals --------------------------------------------------------

  private paged(list: string, items: unknown[], cursor?: string, more: Fields = {}): Response {
    const [generation, from] = (cursor ?? `${this.cursors}.0`).split(".").map(Number);
    if (generation !== this.cursors || !Number.isInteger(from)) {
      return refuse(400, "The cursor isn't valid or has expired");
    }
    const end = from! + this.pageSize;
    const page = items.slice(from, end);
    const body = {
      requestId: "fake",
      records: {
        totalRecords: items.length,
        currentPageSize: page.length,
        currentPageNumber: from! / this.pageSize,
        ...(end < items.length && { cursor: `${this.cursors}.${end}` }),
      },
      [list]: page,
      ...more,
    };
    return answer(200, list === "answeredScorecards" ? withNumbers(body) : body);
  }

  private inWorkspace(workspace: string | null) {
    return (item: Fields) => !workspace || item.workspaceId === workspace;
  }

  private call(id: string): FakeCall {
    const call = this.calls.find((c) => c.metaData.id === id);
    if (!call) throw new Error(`no call ${id}`);
    return call;
  }

  private main(): string {
    return this.workspaces[0]!.id;
  }

  private newId(): string {
    return String(++this.lastId);
  }
}
