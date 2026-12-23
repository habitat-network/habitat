// A client for Gong's API (https://help.gong.io/apidocs) over a SourceFetch: a path on the
// company's own API host, with the company's token added by pear's credential proxy. It never holds
// the token.
//
// Failures:
// - 429 → RateLimited (Retry-After, else a minute), unless the client's `limited` waits it out: then
//   the same request is sent again.
// - 401, 403 → GongRefused, with Gong's message, which names a missing scope.
// - A page cursor Gong no longer knows → CursorExpired: list again from the first page.
// - An answer over the 5 MB pear's proxy returns → TooLarge: ask for less.
// - 404 on a listing is Gong's way to say "none", but only in Gong's own words and on the first
//   page. Anywhere else, reading it as the end would make the rest look deleted.
// - An answer that is not JSON, lacks its list, or is a page of what Gong documents as not paged →
//   BadAnswer: it does not say what there is.
// - Any other status → GongError. What pear throws is passed on.

import { PearError, RateLimited, type SourceFetch } from "@habitat-network/connector-sdk";

import type { Access, Profile } from "./access.ts";

/** Pear's provider for Gong connections. */
export const GONG_PROVIDER = "gong.io";

/** Gong no longer knows a page's cursor. The listing starts again; nothing is known to be gone. */
export class CursorExpired extends Error {
  constructor(message: string) {
    super(message);
    this.name = "CursorExpired";
  }
}

/** The answer is larger than pear's proxy returns. */
export class TooLarge extends Error {
  constructor(message: string) {
    super(message);
    this.name = "TooLarge";
  }
}

/** The answer is not of the shape Gong documents. */
export class BadAnswer extends Error {
  constructor(message: string) {
    super(message);
    this.name = "BadAnswer";
  }
}

/** Gong answered with an error status. */
export class GongError extends Error {
  readonly status: number;
  /** Gong's own messages; undefined when the answer was not one of Gong's. */
  readonly errors?: string[];
  constructor(path: string, status: number, errors?: string[]) {
    const detail = errors?.join("; ").slice(0, 300);
    super(`gong ${path}: HTTP ${status}${detail ? ` (${detail})` : ""}`);
    this.name = "GongError";
    this.status = status;
    this.errors = errors;
  }
}

/** 401 or 403: a scope the token lacks, or something the company or user does not have. */
export class GongRefused extends GongError {
  constructor(path: string, status: number, errors?: string[]) {
    super(path, status, errors);
    this.name = "GongRefused";
  }
}

export interface Page<T> {
  items: T[];
  cursor?: string;
}

/** ISO date-times, or YYYY-MM-DD for statistics. `to` is exclusive. */
export interface Range {
  from: string;
  to: string;
}

// Gong's own objects, with the fields the connector reads. The rest are kept as Gong sends them,
// and any field may be null or missing.

export interface GongUser {
  id: string;
  emailAddress?: string | null;
  firstName?: string | null;
  lastName?: string | null;
  active?: boolean;
  managerId?: string | null;
  [field: string]: unknown;
}

/**
 * A permission profile's access settings, and the switches, as Gong sends them, for the pages those
 * settings are for. profileUsers says who has it.
 */
export type GongProfile = Omit<Profile, "userIds"> & {
  coaching?: unknown;
  teamStats?: unknown;
  activity?: unknown;
};

export interface GongCall {
  metaData: {
    id: string;
    started: string;
    workspaceId?: string;
    primaryUserId?: string;
    isPrivate?: boolean;
  };
  parties?: { userId?: string; methods?: string[] }[];
  // What content adds.
  content?: unknown;
  interaction?: unknown;
  collaboration?: unknown;
}

export interface Transcript {
  callId: string;
  transcript: unknown[];
}

export interface AnsweredScorecard {
  answeredScorecardId: string;
  callId?: string | null;
  reviewedUserId?: string | null;
  /** Null when Gong AI filled it in. */
  reviewerUserId?: string | null;
  visibilityType?: string | null;
  [field: string]: unknown;
}

/**
 * One user's statistics, with the range and time zone Gong gave for the whole answer. Gong gives
 * none with daily ones, where each day has its dates.
 */
export interface Stats {
  userId: string;
  fromDateTime?: string;
  toDateTime?: string;
  timeZone?: string;
  [field: string]: unknown;
}

/** One manager's coaching, with the range, its time zone and the workspace added. */
export interface Coaching {
  manager: { id: string; [field: string]: unknown };
  directReportsMetrics?: { report?: { id?: string }; metrics?: unknown }[];
  fromDateTime: string;
  toDateTime: string;
  timeZone: string;
  workspaceId: string;
}

export interface Flow {
  id: string;
  visibility?: string;
  [field: string]: unknown;
}

export interface Task {
  id: string;
  [field: string]: unknown;
}

/** Retry-After when Gong sends none. */
const DEFAULT_RETRY_SECONDS = 60;

/** The most ids sent in one request. */
const CALLS_BY_ID = 100;
const TRANSCRIPTS_BY_ID = 50;
const FLOWS_BY_ID = 20;

/**
 * What to return of each call. No CRM data (context), since nothing says who may see it, and no
 * media, whose URLs expire. No trackerOccurrences or aiTrackerEvidence: both together cut a page
 * from 100 calls to 25.
 */
const contentSelector = (content: boolean) => ({
  context: "None",
  exposedFields: {
    parties: true,
    ...(content && {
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
      interaction: { speakers: true, video: true, personInteractionStats: true, questions: true },
      collaboration: { publicComments: true },
    }),
  },
});

const STATS = {
  interaction: { path: "/v2/stats/interaction", list: "peopleInteractionStats" },
  aggregate: { path: "/v2/stats/activity/aggregate", list: "usersAggregateActivityStats" },
  daily: { path: "/v2/stats/activity/day-by-day", list: "usersDetailedActivities" },
};

type Answer = Record<string, unknown>;

interface Listing {
  path: string;
  /** The answer's field that holds the items. */
  list: string;
  /** Sent in the query string of a GET. */
  query?: Record<string, string | undefined>;
  /** Makes it a POST. */
  body?: Record<string, unknown>;
  cursor?: string;
  /** Gong answers 404 when there is nothing to list. */
  emptyIs404?: boolean;
}

/** before runs ahead of every request: it paces and counts. */
export class GongClient {
  private readonly source: SourceFetch;
  private readonly before: (byCalls: boolean) => Promise<void>;
  private readonly limited: (err: RateLimited, tries: number) => Promise<boolean>;

  /**
   * before: waited for before each request; byCalls: it names the calls it is about.
   * limited: waited for after a 429, the tries-th in a row for this request. True: send it again.
   */
  constructor(
    source: SourceFetch,
    before: (byCalls: boolean) => Promise<void> = async () => {},
    limited: (err: RateLimited, tries: number) => Promise<boolean> = async () => false,
  ) {
    this.source = source;
    this.before = before;
    this.limited = limited;
  }

  /** The company's users, inactive ones included. */
  async users(cursor?: string): Promise<Page<GongUser>> {
    return this.page<GongUser>({ path: "/v2/users", list: "users", cursor });
  }

  async workspaces(): Promise<{ id: string; name?: string }[]> {
    return this.whole({ path: "/v2/workspaces", list: "workspaces" });
  }

  /** A setting Gong leaves out gives no access; a level this connector does not know is kept. */
  async profiles(workspace: string): Promise<GongProfile[]> {
    const items = await this.whole<Answer & { id: string }>({
      path: "/v2/all-permission-profiles",
      list: "profiles",
      query: { workspaceId: workspace },
    });
    return items.map((profile) => ({
      id: profile.id,
      workspace,
      coaching: profile.coaching,
      teamStats: profile.teamStats,
      activity: profile.activity,
      access: {
        calls: accessOf(profile.callsAccess),
        coaching: accessOf(profile.coachingAccess),
        insights: accessOf(profile.insightsAccess),
      },
    }));
  }

  /** The ids of the active users who have the profile. */
  async profileUsers(profile: string): Promise<string[]> {
    const items = await this.whole<{ id?: unknown } | null>({
      path: "/v2/permission-profile/users",
      list: "users",
      query: { profileId: profile },
    });
    return realIds(items.map((user) => user?.id));
  }

  async calls(range: Range, content: boolean, cursor?: string): Promise<Page<GongCall>> {
    return this.page<GongCall>({
      path: "/v2/calls/extensive",
      list: "calls",
      body: {
        filter: { fromDateTime: range.from, toDateTime: range.to },
        contentSelector: contentSelector(content),
      },
      cursor,
      emptyIs404: true,
    });
  }

  /**
   * Those of the calls Gong has and has finished processing. One whose content is too large to be
   * returned comes without it, though content was asked for: never put it over a fuller record.
   */
  async callsById(ids: string[], content: boolean): Promise<GongCall[]> {
    return this.byIds(ids, CALLS_BY_ID, {
      read: (some) =>
        this.everyPage<GongCall>({
          path: "/v2/calls/extensive",
          list: "calls",
          body: { filter: { callIds: some }, contentSelector: contentSelector(content) },
        }),
      // Left out, it would be taken for a call Gong no longer has.
      tooLarge: (id, err) => {
        if (!content) throw err;
        return this.callsById([id], false);
      },
    });
  }

  /** The transcripts that are ready, and the ids of those too large to be read. */
  async transcripts(ids: string[]): Promise<{ transcripts: Transcript[]; tooLarge: string[] }> {
    const tooLarge: string[] = [];
    const transcripts = await this.byIds<Transcript>(ids, TRANSCRIPTS_BY_ID, {
      read: (some) =>
        this.everyPage<Transcript>({
          path: "/v2/calls/transcript",
          list: "callTranscripts",
          body: { filter: { callIds: some } },
        }),
      tooLarge: async (id) => {
        tooLarge.push(id);
        return [];
      },
    });
    return { transcripts, tooLarge };
  }

  /**
   * Answered scorecards, by a person or by Gong AI, of the calls that started in the range, or of
   * the reviews completed in it. Gong filters by day in the company's time zone, which this does
   * not know, so date-times bring the days around them too.
   */
  async answeredScorecards(
    range: Range,
    cursor?: string,
    by: "call" | "review" = "call",
  ): Promise<Page<AnsweredScorecard>> {
    return this.page<AnsweredScorecard>({
      path: "/v2/stats/activity/scorecards",
      list: "answeredScorecards",
      body: {
        filter: {
          [`${by}FromDate`]: dayOf(range.from, -1),
          [`${by}ToDate`]: dayOf(range.to, 2),
          reviewMethod: "BOTH",
        },
      },
      cursor,
      emptyIs404: true,
    });
  }

  /**
   * The statistics of those of the users who have any. The range is days, in the company's time
   * zone; Gong refuses a `to` after today. For the whole company at once it can time out: ask for
   * some 100 users. Undefined for a 404: none of them has any or, as Gong documents it for daily
   * ones, a user is not found, which says nothing about the others.
   */
  async stats(
    kind: keyof typeof STATS,
    range: Range,
    users: string[],
  ): Promise<Stats[] | undefined> {
    const out: Stats[] = [];
    // Asked for no one, Gong would answer for everyone.
    if (users.length === 0) return out;
    let cursor: string | undefined;
    do {
      let page: Page<{ userId: string }> & { answer: Answer };
      try {
        page = await this.list<{ userId: string }>({
          ...STATS[kind],
          body: { filter: { fromDate: range.from, toDate: range.to, userIds: users } },
          cursor,
        });
      } catch (err) {
        // On a later page it comes as CursorExpired.
        if (isGongs404(err)) return undefined;
        throw err;
      }
      const { fromDateTime, toDateTime, timeZone } = page.answer as Partial<Record<string, string>>;
      const whole = { fromDateTime, toDateTime, timeZone };
      const given = Object.fromEntries(Object.entries(whole).filter(([, value]) => value));
      out.push(...page.items.map((item) => ({ ...item, ...given })));
      cursor = page.cursor;
    } while (cursor);
    return out;
  }

  /**
   * The coaching by each manager who reports directly to seniorManager. The range is in UTC: Gong
   * names no time zone here.
   */
  async coaching(workspace: string, seniorManager: string, range: Range): Promise<Coaching[]> {
    const items = await this.whole<Pick<Coaching, "manager" | "directReportsMetrics">>({
      path: "/v2/coaching",
      list: "coachingData",
      query: {
        "workspace-id": workspace,
        "manager-id": seniorManager,
        from: range.from,
        to: range.to,
      },
    });
    return items.map((item) => ({
      ...item,
      fromDateTime: range.from,
      toDateTime: range.to,
      timeZone: "UTC",
      workspaceId: workspace,
    }));
  }

  /**
   * Trackers come in two lists, and nothing in a tracker says which: each gets a `trackerList`,
   * "keywordTrackers" or "aiTrackers", which is not Gong's and must not be stored. Call outcomes
   * are the company's, whatever the workspace.
   */
  async settings(
    kind: "trackers" | "scorecards" | "briefs" | "outcomes",
    workspace?: string,
  ): Promise<Record<string, unknown>[]> {
    const query = { workspaceId: workspace };
    switch (kind) {
      case "trackers": {
        const path = "/v2/settings/trackers";
        const answer = await this.request({ path, query });
        refuseCursor(answer, path);
        return ["keywordTrackers", "aiTrackers"].flatMap((trackerList) =>
          listIn<Answer>(answer, trackerList, path).map((item) => ({ ...item, trackerList })),
        );
      }
      case "scorecards": {
        // This one has no workspace parameter: Gong lists every workspace's.
        const path = "/v2/settings/scorecards";
        const items = await this.whole<Answer>({ path, list: "scorecards" });
        return workspace ? items.filter((item) => item.workspaceId === workspace) : items;
      }
      case "briefs":
        return this.whole({ path: "/v2/settings/briefs", list: "briefs", query });
      case "outcomes":
        return this.whole({ path: "/v2/call-outcomes", list: "outcomes" });
    }
  }

  /** The flows this user sees; Gong's own 403 for one without a Gong Engage license. */
  async flows(ownerEmail: string, workspace: string, cursor?: string): Promise<Page<Flow>> {
    return this.page<Flow>({
      path: "/v2/flows",
      list: "flows",
      query: { flowOwnerEmail: ownerEmail, workspaceId: workspace },
      cursor,
    });
  }

  /** The flows with their steps that Gong still has, and the ids of those too large to be read. */
  async flowSteps(ids: string[]): Promise<{ flows: Flow[]; tooLarge: string[] }> {
    const tooLarge: string[] = [];
    const flows = await this.byIds(ids, FLOWS_BY_ID, {
      read: (some) =>
        this.everyPage<Flow>({ path: "/v2/flows/steps", list: "flows", body: { flowIds: some } }),
      tooLarge: async (id) => {
        tooLarge.push(id);
        return [];
      },
    });
    return { flows, tooLarge };
  }

  /** All the user's tasks there, whatever their status; undefined without Gong Engage (403). */
  async tasks(user: string, workspace: string): Promise<Task[] | undefined> {
    try {
      return await this.whole<Task>({
        path: "/v2/tasks",
        list: "tasks",
        body: {
          filter: {
            userId: user,
            workspaceId: workspace,
            types: ["FLOW", "MANUAL"],
            taskAction: ["CALL"],
            status: ["OPEN", "DONE", "DISMISSED"],
          },
        },
      });
    } catch (err) {
      if (isGongs403(err)) return undefined;
      throw err;
    }
  }

  /**
   * Reads at most `size` ids at a time. Gong refuses the whole request (404) when it lacks one of
   * them or is still processing it: the ids it names are dropped, and if it names none, the list is
   * halved until the missing ones stand alone. A list whose answer is too large is halved too.
   */
  private async byIds<T>(
    ids: string[],
    size: number,
    how: { read(ids: string[]): Promise<T[]>; tooLarge(id: string, err: TooLarge): Promise<T[]> },
  ): Promise<T[]> {
    // Asked with no ids, Gong would answer with everything.
    if (ids.length === 0) return [];
    let step = size;
    if (ids.length <= size) {
      try {
        return await how.read(ids);
      } catch (err) {
        if (isGongs404(err)) {
          const named = new Set(err.errors.join(" ").split(/[^\w-]+/));
          const rest = ids.filter((id) => !named.has(id));
          if (rest.length < ids.length) return this.byIds(rest, size, how);
          if (ids.length === 1) return [];
        } else if (err instanceof TooLarge) {
          if (ids.length === 1) return how.tooLarge(ids[0]!, err);
        } else {
          throw err;
        }
        step = Math.ceil(ids.length / 2);
      }
    }
    const out: T[] = [];
    for (let i = 0; i < ids.length; i += step) {
      out.push(...(await this.byIds(ids.slice(i, i + step), size, how)));
    }
    return out;
  }

  private async everyPage<T>(listing: Listing): Promise<T[]> {
    const out: T[] = [];
    let cursor: string | undefined;
    do {
      const page = await this.page<T>({ ...listing, cursor });
      out.push(...page.items);
      cursor = page.cursor;
    } while (cursor);
    return out;
  }

  /** Of a listing that Gong documents as not paged. */
  private async whole<T>(listing: Omit<Listing, "cursor">): Promise<T[]> {
    const { items, answer } = await this.list<T>(listing);
    refuseCursor(answer, listing.path);
    return items;
  }

  private async page<T>(listing: Listing): Promise<Page<T>> {
    const { items, cursor } = await this.list<T>(listing);
    return { items, cursor };
  }

  /** A page, and the whole answer it came in. */
  private async list<T>(listing: Listing): Promise<Page<T> & { answer: Answer }> {
    const { path, list, cursor, emptyIs404 } = listing;
    let answer: Answer;
    try {
      answer = await this.request(listing);
    } catch (err) {
      if (cursor && (isGongs404(err) || isAboutCursor(err))) throw new CursorExpired(err.message);
      if (emptyIs404 && isGongs404(err)) return { items: [], cursor: undefined, answer: {} };
      throw err;
    }
    const items = listIn<T>(answer, list, path);
    return { items, cursor: cursorIn(answer), answer };
  }

  private async request({ path, query = {}, body, cursor }: Omit<Listing, "list">): Promise<Answer> {
    let target = path;
    if (!body) {
      const params = new URLSearchParams();
      for (const [name, value] of Object.entries({ ...query, cursor })) {
        if (value !== undefined) params.set(name, value);
      }
      if (params.size > 0) target += `?${params}`;
    }
    const { callIds } = (body?.filter ?? {}) as { callIds?: string[] };
    let res: Response;
    for (let tries = 1; ; tries++) {
      await this.before(callIds !== undefined);
      try {
        res = await this.source(target, {
          method: body ? "POST" : "GET",
          headers: {
            accept: "application/json",
            ...(body && { "content-type": "application/json" }),
          },
          ...(body && { body: JSON.stringify({ ...body, cursor }) }),
        });
      } catch (err) {
        if (isOverLimit(err)) throw new TooLarge(`gong ${path}: the answer is too large`);
        throw err;
      }
      if (res.status !== 429) break;
      await res.body?.cancel();
      const err = RateLimited.fromResponse(res, DEFAULT_RETRY_SECONDS);
      if (!(await this.limited(err, tries))) throw err;
    }
    // Errors name the path without its query, which can hold an email address.
    const text = await res.text();
    if (!res.ok) {
      const Refusal = res.status === 401 || res.status === 403 ? GongRefused : GongError;
      throw new Refusal(path, res.status, errorsIn(text));
    }
    try {
      return parseGong(text) as Answer;
    } catch {
      // A SyntaxError would quote the answer, which may be from a call.
      throw new BadAnswer(`gong ${path}: the answer is not JSON`);
    }
  }
}

/** Pear's answer when the source's is over its limit (internal/pear/handlers/credential/use.go). */
const isOverLimit = (err: unknown) =>
  err instanceof PearError &&
  err.status === 502 &&
  err.error === "UpstreamFailure" &&
  err.message.includes("response is too large");

/** A 404 in Gong's own words, not one from something in between or a wrong host. */
const isGongs404 = (err: unknown): err is GongError & { errors: string[] } =>
  err instanceof GongError && err.status === 404 && err.errors !== undefined;

/** Likewise a 403. That of a firewall says nothing about who has Gong Engage. */
export const isGongs403 = (err: unknown): err is GongRefused =>
  err instanceof GongRefused && err.status === 403 && err.errors !== undefined;

/** Gong does not take the connection's token. It also says so of a profile that was deleted. */
export const isUnauthorized = (err: unknown): err is GongRefused =>
  err instanceof GongRefused && err.status === 401;

const isAboutCursor = (err: unknown): err is GongError =>
  err instanceof GongError && err.status === 400 && /cursor/i.test(err.errors?.join() ?? "");

function errorsIn(text: string): string[] | undefined {
  try {
    const { errors } = JSON.parse(text) as { errors?: unknown };
    return Array.isArray(errors) ? errors.map(String) : undefined;
  } catch {
    return undefined;
  }
}

/** Gong's cursor for the next page, if there is one. */
function cursorIn(answer: Answer): string | undefined {
  const records = answer?.records as { cursor?: string | null } | null | undefined;
  return records?.cursor || undefined;
}

/** An answer to be the whole list has more pages after all: taken for whole, they would look gone. */
function refuseCursor(answer: Answer, path: string): void {
  if (cursorIn(answer)) throw new BadAnswer(`gong ${path}: the answer has more pages`);
}

/** The items; an answer without them is a failure, since "none" would have things removed. */
function listIn<T>(answer: Answer, list: string, path: string): T[] {
  const items = answer?.[list];
  if (!Array.isArray(items)) throw new BadAnswer(`gong ${path}: the answer has no ${list}`);
  return items as T[];
}

/**
 * JSON with Gong's ids as strings. Gong sends some as 64-bit numbers, which JSON.parse would round,
 * so integers of 16 digits or more are quoted first: the pattern takes whole strings, to leave
 * digits inside them alone, and no part of a decimal.
 */
function parseGong(text: string): unknown {
  const quoted = text.replace(
    /"(?:\\.|[^"\\])*"|-?(?<![\d.])\d{16,}(?![\d.eE])/g,
    (match) => (match.startsWith('"') ? match : `"${match}"`),
  );
  return JSON.parse(quoted, (key, value: unknown) =>
    /^ids?$|Ids?$/.test(key) ? numbersAsText(value) : value,
  );
}

function numbersAsText(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(numbersAsText);
  return typeof value === "number" ? String(value) : value;
}

const realIds = (ids: unknown): string[] =>
  Array.isArray(ids) ? ids.filter((id): id is string => typeof id === "string" && id !== "") : [];

function accessOf(setting: unknown): Access {
  const { permissionLevel, teamLeadIds } = (setting ?? {}) as Answer;
  const level = typeof permissionLevel === "string" && permissionLevel ? permissionLevel : "none";
  return { level, teamLeadIds: realIds(teamLeadIds) };
}

/** The UTC day of a date-time, moved by some days; a day (YYYY-MM-DD) stays as it is. */
function dayOf(when: string, move: number): string {
  if (/^\d{4}-\d\d-\d\d$/.test(when)) return when;
  const date = new Date(when);
  date.setUTCDate(date.getUTCDate() + move);
  return date.toISOString().slice(0, 10);
}
