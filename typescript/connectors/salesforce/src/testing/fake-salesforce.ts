// An in-memory Salesforce for tests: one org's users, objects and records, the
// endpoints the connector calls, each answered as its caller sees the org, and
// methods that change the org.
//
// FakeSalesforce.handle is a `(req: Request) => Promise<Response>` handler, so
// a test can call it in process (source) and an e2e bed can wrap it in a
// server (server.ts, which adds OAuth). Requests carry the token as pear's
// credential proxy adds it: `Authorization: Bearer <token>`.
//
// What it models, as Salesforce documents it:
// - Who sees what: a record only once it is shared with a user (users
//   themselves are seen by everyone), a field or an object unless it is
//   hidden from them. Queries leave out what the caller cannot see, a fetch
//   has null for it, a hidden field is INVALID_FIELD and a hidden object does
//   not exist.
// - 18-character ids that sort in the order records were made, and a
//   SystemModstamp that an edit moves and a change of sharing does not.
// - /sobjects, /sobjects/{name}/describe, /query, /composite and, in it,
//   /composite/sobjects/{name}; userinfo; the Sforce-Limit-Info header.
// - Only the SOQL the connector sends. Anything else is MALFORMED_QUERY, so
//   a query this fake does not understand never looks like an empty result.
//
// It imports nothing at runtime, so `node server-main.ts` runs it from a
// read-only mount (Node strips the types).

import type { SourceFetch } from "@habitat-network/connector-sdk";

export const FAKE_API = "/services/data/v64.0";

export interface FakeUser {
  id: string;
  name: string;
  email: string;
}

export interface FakeField {
  name: string;
  type: string;
  label?: string;
  calculated?: boolean;
  [k: string]: unknown;
}

export interface FakeObject {
  name: string;
  label: string;
  custom: boolean;
  keyPrefix: string;
  fields: FakeField[];
}

export interface FakeRecord {
  id: string;
  object: string;
  fields: Record<string, unknown>;
  /** The ids of the users it is shared with. */
  readers: Set<string>;
}

/** A request the fake was sent, its queries decoded. */
export interface FakeRequest {
  /** The caller's id. */
  user: string;
  method: string;
  path: string;
  body?: unknown;
  soql: string[];
}

interface Fault {
  user: string;
  match: string | RegExp;
  status: number;
  body: unknown;
}

interface Answer {
  status: number;
  body: unknown;
}

const SYSTEM = `Id:id IsDeleted:boolean CreatedDate:datetime CreatedById:reference
  LastModifiedDate:datetime LastModifiedById:reference SystemModstamp:datetime`;
const VIEWED = "LastViewedDate:datetime LastReferencedDate:datetime";

/** The standard objects: key prefix, and fields beside the system's own. */
const STANDARD: Record<string, [string, string]> = {
  Account: [
    "001",
    `Name:string OwnerId:reference Type:picklist Industry:picklist AnnualRevenue:currency
     NumberOfEmployees:int BillingAddress:address Website:url Description:textarea ${VIEWED}`,
  ],
  Contact: [
    "003",
    `Name:string FirstName:string LastName:string Email:email Phone:phone AccountId:reference
     OwnerId:reference MailingAddress:address ${VIEWED}`,
  ],
  Lead: [
    "00Q",
    `Name:string Company:string Email:email Status:picklist OwnerId:reference
     Address:address ${VIEWED}`,
  ],
  Opportunity: [
    "006",
    `Name:string Amount:currency StageName:picklist CloseDate:date Probability:percent
     AccountId:reference OwnerId:reference Description:textarea IsClosed:boolean ${VIEWED}`,
  ],
  OpportunityLineItem: [
    "00k",
    "Name:string OpportunityId:reference Product2Id:reference Quantity:double UnitPrice:currency",
  ],
  OpportunityContactRole: [
    "00K",
    "OpportunityId:reference ContactId:reference Role:picklist IsPrimary:boolean",
  ],
  Case: [
    "500",
    `CaseNumber:string Subject:string Description:textarea Status:picklist AccountId:reference
     OwnerId:reference ${VIEWED}`,
  ],
  CaseComment: ["00a", "ParentId:reference CommentBody:textarea IsPublished:boolean"],
  Task: [
    "00T",
    `Subject:combobox Description:textarea ActivityDate:date Status:picklist OwnerId:reference
     WhatId:reference WhoId:reference`,
  ],
  Event: [
    "00U",
    `Subject:combobox Description:textarea StartDateTime:datetime EndDateTime:datetime
     OwnerId:reference WhatId:reference WhoId:reference IsPrivate:boolean`,
  ],
  Campaign: [
    "701",
    `Name:string Status:picklist BudgetedCost:currency OwnerId:reference ${VIEWED}`,
  ],
  CampaignMember: [
    "00v",
    "CampaignId:reference ContactId:reference LeadId:reference Status:picklist",
  ],
  Product2: [
    "01t",
    `Name:string ProductCode:string Description:textarea IsActive:boolean ${VIEWED}`,
  ],
  Contract: [
    "800",
    `ContractNumber:string AccountId:reference Status:picklist StartDate:date
     OwnerId:reference ${VIEWED}`,
  ],
  Quote: ["0Q0", `Name:string OpportunityId:reference Status:picklist OwnerId:reference ${VIEWED}`],
  Order: [
    "801",
    `OrderNumber:string AccountId:reference Status:picklist TotalAmount:currency
     OwnerId:reference ${VIEWED}`,
  ],
  User: ["005", `Name:string Username:string Email:email IsActive:boolean Title:string ${VIEWED}`],
};

const fieldsOf = (spec: string): FakeField[] =>
  spec
    .trim()
    .split(/\s+/)
    .map((s) => s.split(":"))
    .map(([name, type]) => ({ name: name!, type: type! }));

const DIGITS = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz";

function base62(n: number, width: number): string {
  let out = "";
  for (let i = 0; i < width; i++, n = Math.floor(n / 62)) out = DIGITS[n % 62] + out;
  return out;
}

/** An 18-character id: 15, and three that tell which of those are upper case. */
function idOf(prefix: string, n: number): string {
  const id = prefix + base62(n, 12);
  let suffix = "";
  for (let part = 0; part < 3; part++) {
    let caps = 0;
    for (let i = 0; i < 5; i++) if (/[A-Z]/.test(id[part * 5 + i]!)) caps |= 1 << i;
    suffix += "ABCDEFGHIJKLMNOPQRSTUVWXYZ012345"[caps];
  }
  return id + suffix;
}

const refused = (status: number, errorCode: string, message: string): Answer => ({
  status,
  body: [{ message, errorCode }],
});

const DATETIME = String.raw`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{3})?(?:Z|[+-]\d\d:\d\d)`;
/** The shapes of query the connector sends; `rest` is what follows the filter. */
const ROWS = new RegExp(
  "^SELECT Id, SystemModstamp FROM (\\w+)(?: WHERE (.+?))?" +
    "(?: ORDER BY (Id|SystemModstamp, Id) LIMIT (\\d+))?$",
);
const COUNT = /^SELECT COUNT\(\) FROM (\w+)(?: WHERE (.+))?$/;
const ORG = "SELECT Name, IsSandbox FROM Organization";
const LAST_DAYS = /^CreatedDate = LAST_N_DAYS:(\d+)$/;
const NOT_PRIVATE = "IsPrivate = false";
const AFTER = /^Id > '(\w{18})'$/;
const SINCE = new RegExp(
  `^\\(SystemModstamp > (${DATETIME}) ` +
    `OR \\(SystemModstamp = (${DATETIME}) AND Id > '(\\w{18})'\\)\\)$`,
);
const AMONG = /^Id IN \(('\w{18}'(?:,'\w{18}')*)\)$/;

const DAY_MS = 24 * 60 * 60 * 1000;

export class FakeSalesforce {
  readonly org: { id: string; name: string; sandbox: boolean };
  readonly users = new Map<string, FakeUser>();
  readonly objects = new Map<string, FakeObject>();
  readonly records = new Map<string, FakeRecord>();
  /** Every request, in order; clear it with `requests.length = 0`. */
  readonly requests: FakeRequest[] = [];
  /** The org's calls in the last 24 hours; each request adds one. */
  usage = { used: 0, limit: 100_000 };
  /** Rows in one answer: 2,000, as Salesforce's, or fewer for tests of paging. */
  pageSize: number;
  private readonly hidden = new Set<string>();
  private readonly faults: Fault[] = [];
  private readonly nowFn?: () => number;
  private readonly sameSecond: boolean;
  private clock = Date.UTC(2026, 11, 1);
  private seq = 0;
  private customs = 0;

  /**
   * Without `now`, the clock starts on 2026-12-01 and moves a second with each change. With
   * `sameSecond`, changes within a second have one stamp, as Salesforce's do.
   */
  constructor(
    opts: {
      org?: { id?: string; name?: string; sandbox?: boolean };
      now?: () => number;
      sameSecond?: boolean;
      pageSize?: number;
    } = {},
  ) {
    this.org = { id: idOf("00D", 1), name: "Fake Org", sandbox: false, ...opts.org };
    this.nowFn = opts.now;
    this.sameSecond = opts.sameSecond ?? false;
    this.pageSize = opts.pageSize ?? 2000;
    for (const [name, [keyPrefix, fields]] of Object.entries(STANDARD)) {
      this.objects.set(name, {
        name,
        label: name,
        custom: false,
        keyPrefix,
        fields: [...fieldsOf(SYSTEM), ...fieldsOf(fields)],
      });
    }
  }

  // ---- changing the org ------------------------------------------------

  /** A user, and their User record, which everyone sees; returns their id. */
  addUser(u: { name: string; email: string }): string {
    const email = u.email.toLowerCase();
    if (this.userByEmail(email)) throw new Error(`user ${email} exists`);
    const id = this.addRecord("User", {
      Name: u.name,
      Username: email,
      Email: email,
      IsActive: true,
    });
    this.users.set(id, { id, name: u.name, email });
    return id;
  }

  /** An object beside the standard ones; its system fields are added. */
  addObject(o: { name: string; label?: string; fields: FakeField[] }): void {
    if (this.objects.has(o.name)) throw new Error(`object ${o.name} exists`);
    this.objects.set(o.name, {
      name: o.name,
      label: o.label ?? o.name,
      custom: o.name.endsWith("__c"),
      keyPrefix: `a${base62(this.customs++, 2)}`,
      fields: [...fieldsOf(SYSTEM), ...o.fields],
    });
  }

  /** A record nobody sees until it is shared; returns its id. */
  addRecord(object: string, fields: Record<string, unknown> = {}): string {
    return this.addRecords(object, [fields])[0]!;
  }

  /** Records made at once, as a bulk load does: all with one SystemModstamp. */
  addRecords(object: string, all: Record<string, unknown>[]): string[] {
    const o = this.object(object);
    const at = this.tick();
    return all.map((fields) => {
      this.checkFields(o, fields);
      const id = idOf(o.keyPrefix, ++this.seq);
      this.records.set(id, {
        id,
        object,
        fields: {
          Id: id,
          IsDeleted: false,
          CreatedDate: at,
          LastModifiedDate: at,
          SystemModstamp: at,
          ...(object === "Event" ? { IsPrivate: false } : {}),
          ...fields,
        },
        readers: new Set(),
      });
      return id;
    });
  }

  /** Whether the user (by id or email) sees the record. Its SystemModstamp stays. */
  share(record: string, user: string, on = true): void {
    const { readers } = this.record(record);
    if (on) readers.add(this.user(user).id);
    else readers.delete(this.user(user).id);
  }

  hideField(object: string, field: string, user: string, on = true): void {
    if (!this.object(object).fields.some((f) => f.name === field)) {
      throw new Error(`no field ${object}.${field}`);
    }
    this.hide(`${this.user(user).id} ${object}.${field}`, on);
  }

  hideObject(object: string, user: string, on = true): void {
    this.hide(`${this.user(user).id} ${this.object(object).name}`, on);
  }

  /** Changes the record's fields, and moves its SystemModstamp. */
  edit(id: string, fields: Record<string, unknown>): void {
    const record = this.record(id);
    this.checkFields(this.object(record.object), fields);
    const at = this.tick();
    Object.assign(record.fields, { LastModifiedDate: at, SystemModstamp: at }, fields);
  }

  remove(id: string): void {
    this.record(id);
    this.records.delete(id);
  }

  /** The record's SystemModstamp. */
  stampOf(id: string): string {
    return this.record(id).fields.SystemModstamp as string;
  }

  /**
   * Answers the user's next matching request with `status` and `body`. A
   * string matches text that holds it. What is matched is "POST /path", and
   * then the whole request fails, or a part of a Composite request, its
   * query decoded ("GET /path?q=SELECT …") or its body as JSON after it, and
   * then only that part does.
   */
  failNext(user: string, match: string | RegExp, status: number, body?: unknown): void {
    this.faults.push({
      user: this.user(user).id,
      match,
      status,
      body: body ?? [{ message: "a fault", errorCode: "UNKNOWN_EXCEPTION" }],
    });
  }

  userByEmail(email: string): FakeUser | undefined {
    const e = email.toLowerCase();
    return [...this.users.values()].find((u) => u.email === e);
  }

  /** The access token the user's sign-in gives (user by id or email). */
  tokenFor(user: string): string {
    return `${this.org.id}!${this.user(user).id}`;
  }

  /** Requests as this user, in process. */
  source(user: string): SourceFetch {
    const authorization = `Bearer ${this.tokenFor(user)}`;
    return (path, init = {}) =>
      this.handle(
        new Request(`https://fake.my.salesforce.com${path}`, {
          method: init.method ?? "GET",
          headers: { ...init.headers, authorization },
          body: init.body,
        }),
      );
  }

  // ---- the API ---------------------------------------------------------

  handle = async (req: Request): Promise<Response> => {
    const { pathname, search } = new URL(req.url);
    const token = (req.headers.get("authorization") ?? "").replace(/^Bearer /, "");
    const user = [...this.users.values()].find((u) => this.tokenFor(u.id) === token);
    if (!user) {
      if (pathname === "/services/oauth2/userinfo") {
        return new Response("Bad_OAuth_Token", { status: 403 });
      }
      return this.respond(refused(401, "INVALID_SESSION_ID", "Session expired or invalid"));
    }
    const text = req.method === "GET" ? "" : await req.text();
    let body: unknown;
    try {
      body = text ? JSON.parse(text) : undefined;
    } catch {
      return this.respond(refused(400, "JSON_PARSER_ERROR", "Unexpected character"));
    }
    this.usage.used++;
    const request: FakeRequest = {
      user: user.id,
      method: req.method,
      path: pathname,
      body,
      soql: [],
    };
    this.requests.push(request);
    const fault = this.fault(user, `${req.method} ${pathname}`);
    return this.respond(
      fault ??
        (req.method === "POST" && pathname === `${FAKE_API}/composite`
          ? this.composite(user, body, request)
          : this.answer(user, req.method, pathname + search, body, request)),
    );
  };

  private respond(a: Answer): Response {
    return new Response(typeof a.body === "string" ? a.body : JSON.stringify(a.body), {
      status: a.status,
      headers: {
        "content-type": "application/json;charset=UTF-8",
        "sforce-limit-info": `api-usage=${this.usage.used}/${this.usage.limit}`,
      },
    });
  }

  private composite(user: FakeUser, body: unknown, log: FakeRequest): Answer {
    const input = body as {
      allOrNone?: unknown;
      compositeRequest?: { method: string; url: string; referenceId: string; body?: unknown }[];
    };
    const parts = input?.compositeRequest;
    if (!Array.isArray(parts) || parts.length === 0 || input.allOrNone !== false) {
      const message = "This fake takes compositeRequest with allOrNone false.";
      return refused(400, "JSON_PARSER_ERROR", message);
    }
    const queries = parts.filter((p) => /\/(query\?|composite\/sobjects\/)/.test(p.url));
    if (parts.length > 25 || queries.length > 5) {
      return refused(400, "LIMIT_EXCEEDED", "Too many subrequests.");
    }
    if (new Set(parts.map((p) => p.referenceId)).size !== parts.length) {
      return refused(400, "INVALID_INPUT", "Duplicate referenceId.");
    }
    const compositeResponse = parts.map((p) => {
      const sent = p.body ? JSON.stringify(p.body) : "";
      const what = `${p.method} ${decodeURIComponent(p.url)}${sent}`;
      const out = this.fault(user, what) ?? this.answer(user, p.method, p.url, p.body, log);
      return {
        body: out.body,
        httpHeaders: {},
        httpStatusCode: out.status,
        referenceId: p.referenceId,
      };
    });
    return { status: 200, body: { compositeResponse } };
  }

  private answer(
    user: FakeUser,
    method: string,
    url: string,
    body: unknown,
    log: FakeRequest,
  ): Answer {
    if (url.length > 16_384) return refused(414, "URI_TOO_LONG", "URI too long");
    const [path, search = ""] = url.split("?") as [string, string?];
    if (method === "GET" && path === "/services/oauth2/userinfo") {
      return { status: 200, body: this.userinfo(user) };
    }
    if (method === "GET" && path === `${FAKE_API}/sobjects`) {
      const sobjects = [...this.objects.values()]
        .filter((o) => this.seesObject(user, o.name))
        .map((o) => this.summary(o));
      return { status: 200, body: { encoding: "UTF-8", maxBatchSize: 200, sobjects } };
    }
    if (method === "GET" && path === `${FAKE_API}/query`) {
      const soql = new URLSearchParams(search).get("q") ?? "";
      log.soql.push(soql);
      return this.query(user, soql);
    }
    const [, describe] = new RegExp(`^${FAKE_API}/sobjects/(\\w+)/describe$`).exec(path) ?? [];
    if (method === "GET" && describe) {
      if (!this.seesObject(user, describe)) {
        return refused(404, "NOT_FOUND", "The requested resource does not exist");
      }
      return { status: 200, body: this.describe(user, this.object(describe)) };
    }
    const [, fetched] = new RegExp(`^${FAKE_API}/composite/sobjects/(\\w+)$`).exec(path) ?? [];
    if (method === "POST" && fetched) {
      return this.fetch(user, fetched, body as { ids: string[]; fields: string[] });
    }
    return refused(404, "NOT_FOUND", "The requested resource does not exist");
  }

  /** What userinfo says of the user. */
  private userinfo(u: FakeUser) {
    return {
      sub: `https://login.salesforce.com/id/${this.org.id}/${u.id}`,
      user_id: u.id,
      organization_id: this.org.id,
      preferred_username: u.email,
      name: u.name,
      email: u.email,
      email_verified: true,
    };
  }

  private summary(o: FakeObject) {
    return {
      name: o.name,
      label: o.label,
      labelPlural: `${o.label}s`,
      keyPrefix: o.keyPrefix,
      custom: o.custom,
      customSetting: false,
      deprecatedAndHidden: false,
      queryable: true,
      replicateable: true,
      retrieveable: true,
      searchable: true,
      associateEntityType: null,
      associateParentEntity: null,
    };
  }

  private describe(user: FakeUser, o: FakeObject) {
    return {
      ...this.summary(o),
      fields: o.fields
        .filter((f) => this.seesField(user, o.name, f.name))
        .map((f) => ({
          label: f.name,
          custom: f.name.endsWith("__c"),
          calculated: false,
          calculatedFormula: null,
          inlineHelpText: null,
          length: 0,
          precision: 0,
          scale: 0,
          nameField: f.name === "Name",
          nillable: f.name !== "Id",
          relationshipName: null,
          referenceTo: [],
          picklistValues: [],
          ...f,
        })),
      recordTypeInfos: [],
      childRelationships: [],
    };
  }

  private query(user: FakeUser, soql: string): Answer {
    if (soql === ORG) {
      const url = `${FAKE_API}/sobjects/Organization/${this.org.id}`;
      const attributes = { type: "Organization", url };
      const records = [{ attributes, Name: this.org.name, IsSandbox: this.org.sandbox }];
      return { status: 200, body: { totalSize: 1, done: true, records } };
    }
    const malformed = refused(400, "MALFORMED_QUERY", `this fake does not know: ${soql}`);
    const count = COUNT.exec(soql);
    const [, object, where, order, limit] = count ?? ROWS.exec(soql) ?? [];
    if (!object) return malformed;
    if (!this.seesObject(user, object)) {
      return refused(400, "INVALID_TYPE", `sObject type '${object}' is not supported.`);
    }
    if (where?.includes(NOT_PRIVATE) && !this.seesField(user, object, "IsPrivate")) {
      return refused(400, "INVALID_FIELD", `No such column 'IsPrivate' on entity '${object}'.`);
    }
    const matches = this.condition(where);
    if (!matches) return malformed;
    const found = [...this.records.values()].filter(
      (r) => r.object === object && this.seesRecord(user, r) && matches(r),
    );
    if (count) return { status: 200, body: { totalSize: found.length, done: true, records: [] } };
    const key = (r: FakeRecord) => (order === "Id" ? "" : String(r.fields.SystemModstamp)) + r.id;
    found.sort((a, b) => (key(a) < key(b) ? -1 : 1));
    const all = found.slice(0, limit === undefined ? undefined : Number(limit));
    // Only listings are of any length.
    const page = limit === undefined ? all : all.slice(0, this.pageSize);
    const more = page.length < all.length;
    return {
      status: 200,
      body: {
        totalSize: all.length,
        done: !more,
        ...(more ? { nextRecordsUrl: `${FAKE_API}/query/01gFAKE-${page.length}` } : {}),
        records: page.map((r) => this.view(r, ["Id", "SystemModstamp"])),
      },
    };
  }

  /** A WHERE clause, if it is one of the connector's. */
  private condition(where: string | undefined): ((r: FakeRecord) => boolean) | undefined {
    if (where === undefined) return () => true;
    const both = /^(CreatedDate = LAST_N_DAYS:\d+|IsPrivate = false) AND (.+)$/.exec(where);
    if (both) {
      const [first, second] = [this.condition(both[1]), this.condition(both[2])];
      return first && second && ((r) => first(r) && second(r));
    }
    if (where === NOT_PRIVATE) return (r) => r.fields.IsPrivate === false;
    let m = LAST_DAYS.exec(where);
    if (m) {
      const today = Math.floor(this.now() / DAY_MS) * DAY_MS;
      const from = today - Number(m[1]) * DAY_MS;
      return (r) => Date.parse(String(r.fields.CreatedDate).replace("+0000", "Z")) >= from;
    }
    m = AFTER.exec(where);
    if (m) return (r) => r.id > m![1]!;
    m = SINCE.exec(where);
    if (m && m[1] === m[2]) {
      const at = Date.parse(m[1]!);
      const stamp = (r: FakeRecord) => Date.parse(this.stampOf(r.id).replace("+0000", "Z"));
      return (r) => stamp(r) > at || (stamp(r) === at && r.id > m![3]!);
    }
    m = AMONG.exec(where);
    if (m) {
      const ids = new Set(m[1]!.split(",").map((s) => s.slice(1, -1)));
      return (r) => ids.has(r.id);
    }
    return undefined;
  }

  private fetch(user: FakeUser, object: string, body: { ids: string[]; fields: string[] }): Answer {
    if (!this.seesObject(user, object)) {
      return refused(404, "NOT_FOUND", "The requested resource does not exist");
    }
    if (!Array.isArray(body?.ids) || !Array.isArray(body.fields) || body.ids.length > 2000) {
      return refused(400, "INVALID_INPUT", "ids and fields are required.");
    }
    const unknown = body.fields.find((f) => !this.seesField(user, object, f));
    if (unknown !== undefined) {
      return refused(400, "INVALID_FIELD", `No such column '${unknown}' on entity '${object}'.`);
    }
    return {
      status: 200,
      body: body.ids.map((id) => {
        const r = this.records.get(id);
        return r?.object === object && this.seesRecord(user, r) ? this.view(r, body.fields) : null;
      }),
    };
  }

  private view(r: FakeRecord, fields: string[]): Record<string, unknown> {
    return {
      attributes: { type: r.object, url: `${FAKE_API}/sobjects/${r.object}/${r.id}` },
      Id: r.id,
      ...Object.fromEntries(fields.map((f) => [f, r.fields[f] ?? null])),
    };
  }

  // ---- who sees what ---------------------------------------------------

  private seesObject(user: FakeUser, object: string): boolean {
    return this.objects.has(object) && !this.hidden.has(`${user.id} ${object}`);
  }

  private seesField(user: FakeUser, object: string, field: string): boolean {
    return (
      this.object(object).fields.some((f) => f.name === field) &&
      !this.hidden.has(`${user.id} ${object}.${field}`)
    );
  }

  private seesRecord(user: FakeUser, r: FakeRecord): boolean {
    return r.object === "User" || r.readers.has(user.id);
  }

  // ---- internals -------------------------------------------------------

  private hide(key: string, on: boolean): void {
    if (on) this.hidden.add(key);
    else this.hidden.delete(key);
  }

  /** The answer a failNext asked for, once. */
  private fault(user: FakeUser, what: string): Answer | undefined {
    const at = this.faults.findIndex(
      (f) =>
        f.user === user.id &&
        (typeof f.match === "string" ? what.includes(f.match) : f.match.test(what)),
    );
    return at < 0 ? undefined : this.faults.splice(at, 1)[0];
  }

  private checkFields(o: FakeObject, fields: Record<string, unknown>): void {
    const unknown = Object.keys(fields).find((n) => !o.fields.some((f) => f.name === n));
    if (unknown) throw new Error(`no field ${o.name}.${unknown}`);
  }

  private user(idOrEmail: string): FakeUser {
    const u = this.users.get(idOrEmail) ?? this.userByEmail(idOrEmail);
    if (!u) throw new Error(`no user ${idOrEmail}`);
    return u;
  }

  private object(name: string): FakeObject {
    const o = this.objects.get(name);
    if (!o) throw new Error(`no object ${name}`);
    return o;
  }

  private record(id: string): FakeRecord {
    const r = this.records.get(id);
    if (!r) throw new Error(`no record ${id}`);
    return r;
  }

  private now(): number {
    return this.nowFn?.() ?? this.clock;
  }

  /** The time of a change, a second after the last at least if so wished, as Salesforce writes it. */
  private tick(): string {
    const now = Math.floor((this.nowFn?.() ?? 0) / 1000) * 1000;
    const least = this.clock + (this.sameSecond ? 0 : 1000);
    this.clock = this.nowFn && now > this.clock ? now : least;
    return new Date(this.clock).toISOString().replace("Z", "+0000");
  }
}
