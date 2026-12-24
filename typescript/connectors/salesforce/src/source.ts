// A client for Salesforce's REST API over a SourceFetch: a path on the
// connection's instance, with the member's OAuth token added by pear's
// credential proxy. Salesforce answers every request as that member, so what
// is missing from an answer is what they cannot see. That is why an answer
// is taken for one only when it is clearly complete: the connector takes
// records away from people because a listing leaves them out.
//
// Up to five questions travel as one Composite request, which counts as one
// of the org's daily API calls.
//
// Failures, of a call as a whole:
// - 401, and 403 when the API is off for the member → SessionRefused, a
//   ConnectionUnavailable: the connection reads nothing now.
// - 403 REQUEST_LIMIT_EXCEEDED (the org's daily calls), 429, 503 → RateLimited.
// - Another refusal with an error code → SalesforceRefused.
// - Anything else → Error, and pear's own errors as they are.
// A part of a Composite request that fails is that part's `error`, unless
// what it says is true of the whole connection (the first two, but for 503).

import {
  ConnectionUnavailable,
  PearError,
  RateLimited,
  type SourceFetch,
} from "@habitat-network/connector-sdk";

import { listFilter, type Describe, type ObjectSummary } from "./objects.ts";

/** Pear's provider for Salesforce connections. */
export const SALESFORCE_PROVIDER = "salesforce.com";

const API = "/services/data/v64.0";
/** Queries and sObject Collections in one Composite request (Salesforce's limit). */
const PARTS_PER_CALL = 5;
/** Those and others, such as describes, together. */
const MOST_PER_CALL = 25;
/** Rows in one answer to a query (Salesforce's limit). */
const PAGE = 2000;
/** Ids in one question: 400 keep the query's URL well under Salesforce's 16,384 bytes. */
const MAX_AMONG = 400;
const MAX_FETCH = 200;
/** When to ask again: the daily limit counts the last 24 hours, so it eases slowly. */
const LIMIT_RETRY_SECONDS = 15 * 60;
const BUSY_RETRY_SECONDS = 60;

/** Salesforce refused a request. `code` is its errorCode, such as INVALID_FIELD. */
export class SalesforceRefused extends Error {
  readonly code: string;
  /** What was refused is a part of a Composite request, not the call. */
  ofPart = false;
  constructor(code: string, message?: string) {
    super(message ? `${code}: ${message}` : code);
    this.name = "SalesforceRefused";
    this.code = code;
  }
}

/**
 * The codes that say the member cannot use the object at all: hidden from them, or not there. They
 * were read in search excerpts of Salesforce's documentation, not in a real org's answers, and are
 * to be checked on one. So one alone takes no reader away: a describe must say the same.
 *
 * Any other refusal is about the request, or passes. INVALID_FIELD too: it says that they see other
 * fields than we knew, not that they see nothing.
 */
const NO_ACCESS = new Set(["INVALID_TYPE", "NOT_FOUND", "INSUFFICIENT_ACCESS"]);

/**
 * Whether Salesforce says that the member cannot use the object that was asked about. Only a part of
 * a Composite answer says that. The same code for the call as a whole is about something else, such
 * as an address or a version of the API that is not there.
 */
export const noAccess = (err: unknown): boolean =>
  err instanceof SalesforceRefused && err.ofPart && NO_ACCESS.has(err.code);

/** The org's calls of the day are used up, by whoever made them. */
export const LIMIT_REACHED = "REQUEST_LIMIT_EXCEEDED";

/** The limit is reached; another RateLimited only says that Salesforce is busy. */
export class LimitReached extends RateLimited {
  readonly code = LIMIT_REACHED;
}

/** Salesforce lets this member use its API no more: they, or their admin, must act. */
export class SessionRefused extends ConnectionUnavailable {
  /** Salesforce's errorCode, if it gave one. */
  readonly code?: string;
  constructor(message: string, code?: string) {
    super(message);
    this.name = "SessionRefused";
    this.code = code;
  }
}

/** A record as a listing has it: its id and its SystemModstamp, as Salesforce writes them. */
export interface Listed {
  id: string;
  stamp: string;
}

export type Part =
  /** The records after an id, in order of id. */
  | { kind: "list"; object: string; after?: string }
  /** The records changed since one of them did, in order of change. */
  | { kind: "changed"; object: string; since: Listed }
  /** Which of these records the member can read; at most 400. */
  | { kind: "among"; object: string; ids: string[] }
  | { kind: "count"; object: string }
  /** The object with the fields this member sees. Not one of the five queries of a call. */
  | { kind: "describe"; object: string }
  /**
   * The records themselves, with these fields; at most 200. One the member
   * cannot read is missing. One too large to pass on is in `tooLarge`: they
   * can read it, but nobody gets a copy.
   */
  | { kind: "fetch"; object: string; fields: string[]; ids: string[] };

export type PartResult =
  | { rows: Listed[]; done: boolean }
  | { count: number }
  | { describe: Describe }
  | { records: Record<string, unknown>[]; tooLarge: string[] }
  | { error: Error };

/** The org's API calls in the last 24 hours, by everyone, and its limit. */
export interface Usage {
  used: number;
  limit: number;
}

// ---- Requests ----------------------------------------------------------------

const ID = /^[A-Za-z0-9]{18}$/;
const NAME = /^[A-Za-z][A-Za-z0-9_]*$/;
/** Salesforce answers in UTC, always; stamps are compared as text, so nothing else will do. */
const STAMP = /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{3})?)(?:Z|\+0000)$/;

/** The value, if it matches: it goes into SOQL and URLs as it is. */
function checked(pattern: RegExp, value: string, what: string): string {
  if (!pattern.test(value)) throw new Error(`salesforce: not ${what}: ${JSON.stringify(value)}`);
  return value;
}

const idIn = (id: string) => `'${checked(ID, id, "a record id")}'`;
const nameIn = (name: string) => checked(NAME, name, "a name");

function atMost(max: number, items: string[], what: string): string[] {
  if (items.length < 1 || items.length > max) {
    throw new Error(`salesforce: ${items.length} ${what}, not 1 to ${max}`);
  }
  return items;
}

interface Subrequest {
  method: "GET" | "POST";
  url: string;
  body?: unknown;
}

const query = (soql: string) => `${API}/query?q=${encodeURIComponent(soql)}`;

const describeUrl = (object: string) => `${API}/sobjects/${nameIn(object)}/describe`;

function soqlOf(part: Exclude<Part, { kind: "fetch" | "describe" }>): string {
  const object = nameIn(part.object);
  const where = (...conditions: (string | undefined)[]) => {
    const all = conditions.filter((c) => c !== undefined);
    return all.length ? ` WHERE ${all.join(" AND ")}` : "";
  };
  const filter = listFilter(object);
  const rows = `SELECT Id, SystemModstamp FROM ${object}`;
  switch (part.kind) {
    case "list": {
      const after = part.after === undefined ? undefined : `Id > ${idIn(part.after)}`;
      return `${rows}${where(filter, after)} ORDER BY Id LIMIT ${PAGE}`;
    }
    case "changed": {
      // As SOQL's reference writes a time; answers have "….000+0000", and SOQL takes no "+0000".
      const at = checked(STAMP, part.since.stamp, "a stamp").replace(/(\.000)?(Z|\+0000)$/, "Z");
      const later = `SystemModstamp > ${at}`;
      const same = `SystemModstamp = ${at} AND Id > ${idIn(part.since.id)}`;
      const since = `(${later} OR (${same}))`;
      return `${rows}${where(filter, since)} ORDER BY SystemModstamp, Id LIMIT ${PAGE}`;
    }
    case "among": {
      const ids = atMost(MAX_AMONG, part.ids, "ids").map(idIn).join(",");
      return `${rows}${where(filter, `Id IN (${ids})`)}`;
    }
    case "count":
      return `SELECT COUNT() FROM ${object}${where(filter)}`;
  }
}

function subrequest(part: Part): Subrequest {
  if (part.kind === "describe") return { method: "GET", url: describeUrl(part.object) };
  if (part.kind !== "fetch") return { method: "GET", url: query(soqlOf(part)) };
  atMost(MAX_FETCH, part.ids, "ids").forEach(idIn);
  atMost(Infinity, part.fields, "fields").forEach(nameIn);
  return {
    method: "POST",
    url: `${API}/composite/sobjects/${nameIn(part.object)}`,
    body: { ids: part.ids, fields: part.fields },
  };
}

// ---- Answers -----------------------------------------------------------------

type Json = Record<string, unknown>;
const isObject = (v: unknown): v is Json =>
  typeof v === "object" && v !== null && !Array.isArray(v);

const unclear = (what: string) => new Error(`salesforce: ${what}`);

/** A query's answer: its rows' records, and whether Salesforce has no more. */
function queryAnswer(body: unknown): { records: unknown[]; done: boolean; total: number } {
  if (
    !isObject(body) ||
    !Array.isArray(body.records) ||
    typeof body.done !== "boolean" ||
    !Number.isSafeInteger(body.totalSize)
  ) {
    throw unclear("the answer to a query is not one");
  }
  return { records: body.records, done: body.done, total: body.totalSize as number };
}

function listed(body: unknown): { rows: Listed[]; done: boolean } {
  const { records, done, total } = queryAnswer(body);
  const rows = records.map((r) => {
    if (!isObject(r) || !ID.test(String(r.Id)) || !STAMP.test(String(r.SystemModstamp))) {
      throw unclear("a row without an id or a stamp");
    }
    return { id: r.Id as string, stamp: r.SystemModstamp as string };
  });
  if (done ? total !== rows.length : rows.length === 0) {
    throw unclear(`${rows.length} rows of ${total}`);
  }
  return { rows, done: done && rows.length < PAGE };
}

/** A stamp as a time, as `since` may write UTC another way than Salesforce does. */
const timeOf = (stamp: string) => Date.parse(stamp.replace(/\+0000$/, "Z"));

/** What a part's answer says; throws when it is not clearly a complete one. */
function read(part: Part, body: unknown): PartResult {
  switch (part.kind) {
    case "list": {
      const page = listed(body);
      // Records missing between two ids count as lost, so the order must hold.
      let last = part.after ?? "";
      for (const { id } of page.rows) {
        if (id <= last) throw unclear(`${part.object} ids out of order: ${id} after ${last}`);
        last = id;
      }
      return page;
    }
    case "changed": {
      // The last row is where the next page starts: were it not the latest,
      // the changes between would be passed over.
      const page = listed(body);
      let last = part.since;
      for (const row of page.rows) {
        const later = timeOf(row.stamp) - timeOf(last.stamp);
        if (later < 0 || (later === 0 && row.id <= last.id)) {
          throw unclear(`${part.object} changes out of order: ${row.id} after ${last.id}`);
        }
        last = row;
      }
      return page;
    }
    case "among": {
      const page = listed(body);
      const asked = new Set(part.ids);
      // delete: a record twice is as wrong as one not asked about.
      if (!page.done || !page.rows.every((r) => asked.delete(r.id))) {
        throw unclear(`an answer about other ${part.object} records than asked`);
      }
      return page;
    }
    case "count": {
      const { done, total } = queryAnswer(body);
      if (!done || total < 0) throw unclear("the answer to a count is not one");
      return { count: total };
    }
    case "describe": {
      const describe = described(part.object, body);
      if (describe instanceof Error) throw describe;
      return { describe };
    }
    case "fetch": {
      // One entry for each id; null for a record this member cannot read.
      // Salesforce does not promise the order, so only the ids are relied on.
      if (!Array.isArray(body) || body.length !== part.ids.length) {
        throw unclear("the answer to a fetch is not one");
      }
      const keep = new Set(["attributes", "Id", ...part.fields]);
      const asked = new Set<unknown>(part.ids);
      const records = body.flatMap((r: unknown) => {
        if (r === null) return [];
        if (!isObject(r) || !asked.delete(r.Id)) {
          throw unclear(`a fetch of ${part.object} answered with something else`);
        }
        return [Object.fromEntries(Object.entries(r).filter(([name]) => keep.has(name)))];
      });
      return { records, tooLarge: [] };
    }
  }
}

/** The errors in a failed answer: Salesforce sends a list of them, or plain text. */
function errorsIn(body: unknown): { code: string; message?: string }[] {
  return (Array.isArray(body) ? body : [body]).filter(isObject).flatMap((e) =>
    typeof e.errorCode === "string"
      ? [{ code: e.errorCode, message: typeof e.message === "string" ? e.message : undefined }]
      : [],
  );
}

/** Session errors that come with 403. userinfo answers a bad token in plain text. */
const SESSION = ["API_DISABLED_FOR_ORG", "API_CURRENTLY_DISABLED", "Bad_OAuth_Token"];

/** What a failed answer means. `body` is parsed JSON, or text that is none. */
function failure(status: number, body: unknown, headers = new Headers()): Error {
  const errors = errorsIn(body);
  const codes = typeof body === "string" ? [body.trim()] : errors.map((e) => e.code);
  const text = errors.map((e) => [e.code, e.message].filter(Boolean).join(": ")).join("; ");
  const what = `salesforce: HTTP ${status}${text ? ` ${text}` : ""}`;
  if (status === 401 || (status === 403 && codes.some((c) => SESSION.includes(c)))) {
    const code = errors[0]?.code ?? codes.find((c) => SESSION.includes(c));
    return new SessionRefused(what, code);
  }
  const retry = (seconds: number) =>
    RateLimited.fromResponse(new Response(null, { headers }), seconds);
  if (codes.includes(LIMIT_REACHED)) {
    return new LimitReached(retry(LIMIT_RETRY_SECONDS).retryAfterSeconds);
  }
  if (status === 429 || status === 503) return retry(BUSY_RETRY_SECONDS);
  const [first] = errors;
  if (first && status >= 400 && status < 500) {
    return new SalesforceRefused(first.code, first.message);
  }
  return new Error(what);
}

/** Sforce-Limit-Info: "api-usage=18/100000", among other limits. */
export function usageOf(headers: Headers): Usage | undefined {
  const m = /(?:^|[;,\s])api-usage=(\d+)\/(\d+)/.exec(headers.get("sforce-limit-info") ?? "");
  return m ? { used: Number(m[1]), limit: Number(m[2]) } : undefined;
}

const upstream = (err: unknown): err is PearError =>
  err instanceof PearError && err.status === 502 && err.error === "UpstreamFailure";

/** Pear passes on at most 5 MB. */
const tooLarge = (err: unknown): err is PearError => upstream(err) && /too large/.test(err.message);

/** Whether pear or the connection refused before anything was sent to Salesforce. */
export const notSent = (err: unknown) =>
  err instanceof ConnectionUnavailable || (err instanceof PearError && !upstream(err));

function parsed(text: string): unknown {
  try {
    return JSON.parse(text);
  } catch {
    return undefined;
  }
}

// ---- The client --------------------------------------------------------------

export class SalesforceClient {
  private readonly source: SourceFetch;
  private readonly onCall?: (usage?: Usage) => void | Promise<void>;
  private readonly onRead?: (characters: number) => void;

  /**
   * `onCall` hears of every call made, also a failed one: each is one of the org's. `onRead`: how
   * long each answer was that had records in it, whatever they were fetched for.
   */
  constructor(
    source: SourceFetch,
    onCall?: (usage?: Usage) => void | Promise<void>,
    onRead?: (characters: number) => void,
  ) {
    this.source = source;
    this.onCall = onCall;
    this.onRead = onRead;
  }

  /** Whose connection it is, and their org. */
  async me(): Promise<{ org: string; user: string; email?: string; name?: string }> {
    const info = await this.call("GET", "/services/oauth2/userinfo");
    if (
      !isObject(info) ||
      !ID.test(String(info.organization_id)) ||
      !ID.test(String(info.user_id))
    ) {
      throw unclear("userinfo names no user or org");
    }
    return {
      org: info.organization_id as string,
      user: info.user_id as string,
      ...(typeof info.email === "string" ? { email: info.email } : {}),
      ...(typeof info.name === "string" ? { name: info.name } : {}),
    };
  }

  async orgName(): Promise<{ name: string; sandbox: boolean }> {
    const answer = await this.call("GET", query("SELECT Name, IsSandbox FROM Organization"));
    const [org] = queryAnswer(answer).records;
    if (!isObject(org) || typeof org.Name !== "string" || typeof org.IsSandbox !== "boolean") {
      throw unclear("no Organization in the answer");
    }
    return { name: org.Name, sandbox: org.IsSandbox };
  }

  /** Every object this member sees. */
  async objects(): Promise<ObjectSummary[]> {
    const answer = await this.call("GET", `${API}/sobjects`);
    const list = isObject(answer) ? answer.sobjects : undefined;
    if (!Array.isArray(list) || !list.every((o) => isObject(o) && typeof o.name === "string")) {
      throw unclear("no sobjects in the answer");
    }
    return list as ObjectSummary[];
  }

  /**
   * Each object with the fields this member sees; 5 a call. An Error that is
   * not SalesforceRefused says nothing about what they see.
   */
  async describe(objects: string[]): Promise<Record<string, Describe | Error>> {
    objects.forEach(describeUrl);
    const out: Record<string, Describe | Error> = {};
    for (let i = 0; i < objects.length; i += PARTS_PER_CALL) {
      const some = objects.slice(i, i + PARTS_PER_CALL);
      const answers = await this.halving<string, Describe | Error>(
        some,
        async (names) => {
          const bodies = await this.composite(
            names.map((n) => ({ method: "GET", url: describeUrl(n) })),
          );
          return bodies.map((b, k) => (b instanceof Error ? b : described(names[k]!, b.body)));
        },
        async (_, err) => err,
      );
      some.forEach((name, k) => (out[name] = answers[k]!));
    }
    return out;
  }

  /**
   * At most 5 questions, and describes beside them, as one call; a result for each, in order.
   * Salesforce answers them in that order too.
   */
  async run(parts: Part[]): Promise<PartResult[]> {
    const queries = parts.filter((p) => p.kind !== "describe").length;
    if (queries > PARTS_PER_CALL || parts.length > MOST_PER_CALL) {
      throw new Error(`salesforce: ${parts.length} parts, not ${PARTS_PER_CALL}`);
    }
    parts.forEach(subrequest);
    if (parts.length === 0) return [];
    return this.halving(
      parts,
      async (some) => {
        const onRead = some.some((part) => part.kind === "fetch") ? this.onRead : undefined;
        const answers = await this.composite(some.map(subrequest), onRead);
        return answers.map((a, i): PartResult => {
          if (a instanceof Error) return { error: a };
          try {
            return read(some[i]!, a.body);
          } catch (err) {
            return { error: err as Error };
          }
        });
      },
      (part, err) => this.fetchLess(part, err),
    );
  }

  /** A part whose answer is too large by itself: a fetch, by halves. */
  private async fetchLess(part: Part, err: PearError): Promise<PartResult> {
    if (part.kind !== "fetch") return { error: err };
    if (part.ids.length === 1) {
      console.warn(`salesforce: ${part.object} ${part.ids[0]} is too large to fetch; left out`);
      return { records: [], tooLarge: part.ids };
    }
    const middle = Math.ceil(part.ids.length / 2);
    const records: Record<string, unknown>[] = [];
    const tooLarge: string[] = [];
    for (const ids of [part.ids.slice(0, middle), part.ids.slice(middle)]) {
      const [half] = await this.run([{ ...part, ids }]);
      if (!half || !("records" in half)) return half ?? { error: err };
      records.push(...half.records);
      tooLarge.push(...half.tooLarge);
    }
    return { records, tooLarge };
  }

  /** `send` for all items, or for halves of them while the answer is too large. */
  private async halving<T, R>(
    items: T[],
    send: (items: T[]) => Promise<R[]>,
    alone: (item: T, err: PearError) => Promise<R>,
  ): Promise<R[]> {
    try {
      return await send(items);
    } catch (err) {
      if (!tooLarge(err)) throw err;
      if (items.length === 1) return [await alone(items[0]!, err)];
      const middle = Math.ceil(items.length / 2);
      const first = await this.halving(items.slice(0, middle), send, alone);
      return [...first, ...(await this.halving(items.slice(middle), send, alone))];
    }
  }

  /** One Composite request: each subrequest's body, or why it has none. */
  private async composite(
    requests: Subrequest[],
    onRead?: (characters: number) => void,
  ): Promise<({ body: unknown } | Error)[]> {
    const body = {
      allOrNone: false,
      compositeRequest: requests.map((r, i) => ({ ...r, referenceId: `part${i}` })),
    };
    const answer = await this.call("POST", `${API}/composite`, body, onRead);
    const parts = isObject(answer) ? answer.compositeResponse : undefined;
    if (!Array.isArray(parts)) throw unclear("the answer to a composite request is not one");
    return requests.map((_, i) => {
      const part = parts.filter(isObject).find((p) => p.referenceId === `part${i}`);
      if (!part) return unclear("no answer to a part of a composite request");
      const status = Number(part.httpStatusCode);
      if (status === 200) return { body: part.body };
      const err = failure(status, part.body);
      const all = err instanceof SessionRefused || (err instanceof RateLimited && status !== 503);
      if (all) throw err;
      if (err instanceof SalesforceRefused) err.ofPart = true;
      return err;
    });
  }

  private async call(
    method: string,
    path: string,
    body?: unknown,
    onRead?: (characters: number) => void,
  ): Promise<unknown> {
    let res: Response;
    try {
      res = await this.source(path, {
        method,
        headers: {
          accept: "application/json",
          ...(body !== undefined ? { "content-type": "application/json" } : {}),
        },
        ...(body !== undefined ? { body: JSON.stringify(body) } : {}),
      });
    } catch (err) {
      if (!notSent(err)) await this.onCall?.();
      throw err;
    }
    await this.onCall?.(usageOf(res.headers));
    const text = await res.text();
    onRead?.(text.length);
    const json = parsed(text);
    if (res.status !== 200) throw failure(res.status, json ?? text, res.headers);
    if (json === undefined) throw unclear("the answer is not JSON");
    return json;
  }
}

/** The describe of `name`, or an Error if that is not what this is. */
function described(name: string, body: unknown): Describe | Error {
  const ok =
    isObject(body) &&
    body.name === name &&
    typeof body.queryable === "boolean" &&
    Array.isArray(body.fields) &&
    body.fields.every(
      (f) => isObject(f) && typeof f.name === "string" && typeof f.type === "string",
    );
  return ok ? (body as unknown as Describe) : unclear(`the describe of ${name} is not one`);
}
