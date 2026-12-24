import { afterEach, describe, expect, it, vi } from "vitest";

import {
  ConnectionUnavailable,
  PearError,
  RateLimited,
  type SourceFetch,
} from "@habitat-network/connector-sdk";

import {
  SalesforceClient,
  SalesforceRefused,
  SessionRefused,
  noAccess,
  type Listed,
  type Part,
  type PartResult,
  type Usage,
} from "../src/source.ts";
import { FakeSalesforce } from "../src/testing/fake-salesforce.ts";

afterEach(() => void vi.restoreAllMocks());

const STAMP = "2026-12-01T00:00:00.000+0000";
const id = (n: number) => `001${String(n).padStart(12, "0")}AAA`;
const row = (n: number, stamp = STAMP) => ({ Id: id(n), SystemModstamp: stamp });
const page = (records: unknown[], more: object = {}) => ({
  totalSize: records.length,
  done: true,
  records,
  ...more,
});

/** Alice sees Amount and Bob does not. */
function org(opts: ConstructorParameters<typeof FakeSalesforce>[0] = {}) {
  const sf = new FakeSalesforce(opts);
  const alice = sf.addUser({ name: "Alice", email: "alice@example.com" });
  const bob = sf.addUser({ name: "Bob", email: "bob@example.com" });
  sf.hideField("Opportunity", "Amount", bob);
  return { sf, alice, bob, client: new SalesforceClient(sf.source(alice)) };
}

function opportunities(sf: FakeSalesforce, n: number, ...users: string[]): string[] {
  const ids = sf.addRecords(
    "Opportunity",
    Array.from({ length: n }, (_, i) => ({ Name: `Deal ${i}`, Amount: i })),
  );
  for (const r of ids) for (const u of users) sf.share(r, u);
  return ids;
}

/** A Salesforce whose Composite answers each part with the next of `answers`. */
function answering(...answers: { status?: number; body: unknown }[]): SourceFetch {
  return async (_path, init = {}) => {
    const { compositeRequest } = JSON.parse(init.body!) as {
      compositeRequest: { referenceId: string }[];
    };
    return new Response(
      JSON.stringify({
        compositeResponse: compositeRequest.map((r, i) => ({
          body: answers[i]!.body,
          httpHeaders: {},
          httpStatusCode: answers[i]!.status ?? 200,
          referenceId: r.referenceId,
        })),
      }),
    );
  };
}

const reply =
  (status: number, body: unknown, headers: Record<string, string> = {}): SourceFetch =>
  async () =>
    new Response(typeof body === "string" ? body : JSON.stringify(body), { status, headers });

const sfError = (errorCode: string, message = "no") => [{ message, errorCode }];

/** Pear's refusal to return a response over `limit` characters. */
function limited(source: SourceFetch, limit: number): SourceFetch {
  return async (path, init) => {
    const res = await source(path, init);
    const text = await res.text();
    if (text.length > limit) {
      throw new PearError(502, "UpstreamFailure", "the source's response is too large");
    }
    return new Response(text, { status: res.status, headers: res.headers });
  };
}

const LIST: Part = { kind: "list", object: "Account" };
const errorOf = (r: PartResult | undefined) => {
  if (!r || !("error" in r)) throw new Error(`not an error: ${JSON.stringify(r)}`);
  return r.error;
};
const rowsOf = (r: PartResult | undefined) => {
  if (!r || !("rows" in r)) throw new Error(`no rows: ${JSON.stringify(r)}`);
  return r;
};
const recordsOf = (r: PartResult | undefined) => {
  if (!r || !("records" in r)) throw new Error(`no records: ${JSON.stringify(r)}`);
  return r.records;
};

describe("who a connection is", () => {
  it("names the user and their org", async () => {
    const { sf, alice, client } = org({ org: { name: "Acme", sandbox: true } });
    expect(await client.me()).toEqual({
      org: sf.org.id,
      user: alice,
      email: "alice@example.com",
      name: "Alice",
    });
    expect(await client.orgName()).toEqual({ name: "Acme", sandbox: true });
  });

  it("does not guess at an answer without ids", async () => {
    const client = (body: unknown) => new SalesforceClient(reply(200, body));
    await expect(client({ user_id: "x" }).me()).rejects.toThrow(/userinfo/);
    await expect(client(page([])).orgName()).rejects.toThrow(/Organization/);
    await expect(client({}).objects()).rejects.toThrow(/sobjects/);
  });
});

describe("what a connection sees of objects", () => {
  it("lists and describes them as its user", async () => {
    const { sf, alice, bob, client } = org();
    sf.addObject({ name: "Invoice__c", fields: [{ name: "Total__c", type: "currency" }] });
    sf.hideObject("Invoice__c", bob);
    const bobs = new SalesforceClient(sf.source(bob));
    expect((await client.objects()).map((o) => o.name)).toContain("Invoice__c");
    expect((await bobs.objects()).map((o) => o.name)).not.toContain("Invoice__c");
    const mine = await client.describe(["Opportunity", "Invoice__c"]);
    const theirs = await bobs.describe(["Opportunity", "Invoice__c"]);
    const names = (d: unknown) => (d as { fields: { name: string }[] }).fields.map((f) => f.name);
    expect(names(mine.Opportunity)).toContain("Amount");
    expect(names(theirs.Opportunity)).not.toContain("Amount");
    expect(names(mine.Invoice__c)).toContain("Total__c");
    expect(theirs.Invoice__c).toBeInstanceOf(SalesforceRefused);
    expect(theirs.Invoice__c).toMatchObject({ code: "NOT_FOUND" });
    expect(sf.requests.filter((r) => r.user === alice)).toHaveLength(2);
  });

  it("describes five a call", async () => {
    const { sf, client } = org();
    const names = ["Account", "Contact", "Lead", "Opportunity", "Case", "Task", "Event"];
    expect(Object.keys(await client.describe(names))).toEqual(names);
    expect(sf.requests).toHaveLength(2);
  });

  it("splits a describe that is too large", async () => {
    const { sf, alice } = org();
    sf.addObject({
      name: "Wide__c",
      fields: Array.from({ length: 800 }, (_, i) => ({ name: `Field_${i}__c`, type: "string" })),
    });
    const calls = vi.fn();
    const client = new SalesforceClient(limited(sf.source(alice), 60_000), calls);
    const out = await client.describe(["Account", "Contact", "Wide__c", "Lead"]);
    expect(out.Account).toMatchObject({ name: "Account" });
    expect(out.Contact).toMatchObject({ name: "Contact" });
    expect(out.Lead).toMatchObject({ name: "Lead" });
    // Too large by itself: an error, never an object without fields.
    expect(out.Wide__c).toBeInstanceOf(PearError);
    // The calls whose answers were too large to pass on count too.
    expect(calls).toHaveBeenCalledTimes(5);
  });

  it("reports a describe that is not one as an error", async () => {
    const client = new SalesforceClient(
      answering({ body: { name: "Lead", fields: [] } }, { body: { name: "Contact" } }),
    );
    const out = await client.describe(["Account", "Contact"]);
    expect(out.Account).toBeInstanceOf(Error);
    expect(out.Contact).toBeInstanceOf(Error);
  });
});

describe("run", () => {
  it("sends five queries as one call", async () => {
    const { sf, alice, client } = org();
    const [first, second] = opportunities(sf, 2, alice);
    const since: Listed = { id: first!, stamp: sf.stampOf(first!) };
    const out = await client.run([
      { kind: "list", object: "Opportunity", after: first },
      { kind: "changed", object: "Opportunity", since },
      { kind: "among", object: "Opportunity", ids: [first!, id(9)] },
      { kind: "count", object: "Opportunity" },
      { kind: "fetch", object: "Opportunity", fields: ["Id", "Name"], ids: [second!] },
    ]);
    expect(out).toEqual([
      { rows: [{ id: second, stamp: sf.stampOf(second!) }], done: true },
      { rows: [{ id: second, stamp: sf.stampOf(second!) }], done: true },
      { rows: [since], done: true },
      { count: 2 },
      { records: [expect.objectContaining({ Id: second, Name: "Deal 1" })], tooLarge: [] },
    ]);
    expect(sf.requests).toHaveLength(1);
    expect(sf.requests[0]).toMatchObject({
      method: "POST",
      path: "/services/data/v64.0/composite",
      body: { allOrNone: false },
    });
    expect(sf.requests[0]!.soql).toEqual([
      `SELECT Id, SystemModstamp FROM Opportunity WHERE Id > '${first}' ORDER BY Id LIMIT 2000`,
      "SELECT Id, SystemModstamp FROM Opportunity WHERE (SystemModstamp > 2026-12-01T00:00:03Z " +
        `OR (SystemModstamp = 2026-12-01T00:00:03Z AND Id > '${first}')) ` +
        "ORDER BY SystemModstamp, Id LIMIT 2000",
      `SELECT Id, SystemModstamp FROM Opportunity WHERE Id IN ('${first}','${id(9)}')`,
      "SELECT COUNT() FROM Opportunity",
    ]);
  });

  it("pages through a listing, and through many records with one stamp", async () => {
    const { sf, alice, client } = org({ pageSize: 3 });
    const ids = opportunities(sf, 8, alice);
    const listed: string[] = [];
    for (let done = false, after: string | undefined; !done; after = listed.at(-1)) {
      const r = rowsOf((await client.run([{ kind: "list", object: "Opportunity", after }]))[0]);
      listed.push(...r.rows.map((x) => x.id));
      done = r.done;
    }
    expect(listed).toEqual(ids);
    const changed: string[] = [];
    let since: Listed = { id: id(0), stamp: STAMP };
    for (let done = false; !done; ) {
      const r = rowsOf((await client.run([{ kind: "changed", object: "Opportunity", since }]))[0]);
      changed.push(...r.rows.map((x) => x.id));
      since = r.rows.at(-1)!;
      done = r.done;
    }
    expect(changed).toEqual(ids);
  });

  it("is not done at 2,000 rows, whatever Salesforce says", async () => {
    const full = Array.from({ length: 2000 }, (_, i) => row(i + 1));
    const [r] = await new SalesforceClient(answering({ body: page(full) })).run([LIST]);
    expect(rowsOf(r).done).toBe(false);
  });

  it("asks for tasks of the last year only, however it asks", async () => {
    const now = Date.UTC(2026, 11, 22);
    const { sf, alice, client } = org({ now: () => now });
    const long = "2025-06-01T00:00:00.000+0000";
    const old = sf.addRecord("Task", { Subject: "old", CreatedDate: long });
    const recent = sf.addRecord("Task", { Subject: "new" });
    for (const t of [old, recent]) sf.share(t, alice);
    const out = await client.run([
      { kind: "list", object: "Task" },
      { kind: "changed", object: "Task", since: { id: id(0), stamp: STAMP } },
      { kind: "among", object: "Task", ids: [old, recent] },
      { kind: "count", object: "Task" },
    ]);
    for (const r of out.slice(0, 3)) expect(rowsOf(r).rows.map((x) => x.id)).toEqual([recent]);
    expect(out[3]).toEqual({ count: 1 });
  });

  it("mirrors no private event, also one made private later", async () => {
    const { sf, alice, client } = org();
    const open = sf.addRecord("Event", { Subject: "Review" });
    const secret = sf.addRecord("Event", { Subject: "Interview", IsPrivate: true });
    const old = sf.addRecord("Event", { CreatedDate: "2025-06-01T00:00:00.000+0000" });
    for (const e of [open, secret, old]) sf.share(e, alice);
    const ask = () =>
      client.run([
        { kind: "list", object: "Event" },
        { kind: "list", object: "Event", after: id(0) },
        { kind: "changed", object: "Event", since: { id: id(0), stamp: STAMP } },
        { kind: "among", object: "Event", ids: [open, secret, old] },
        { kind: "count", object: "Event" },
      ]);
    const before = await ask();
    for (const r of before.slice(0, 4)) expect(rowsOf(r).rows.map((x) => x.id)).toEqual([open]);
    expect(before[4]).toEqual({ count: 1 });
    sf.edit(open, { IsPrivate: true });
    const after = await ask();
    for (const r of after.slice(0, 4)) expect(rowsOf(r)).toEqual({ rows: [], done: true });
    expect(after[4]).toEqual({ count: 0 });
  });

  it("reports the usage header", async () => {
    const seen: (Usage | undefined)[] = [];
    const { sf, alice } = org();
    sf.usage = { used: 17, limit: 100_000 };
    await new SalesforceClient(sf.source(alice), (u) => void seen.push(u)).run([LIST]);
    expect(seen).toEqual([{ used: 18, limit: 100_000 }]);
    const header = "per-app-api-usage=7/250(appName=x); api-usage=19/100000; api-bursts=1/750";
    const other = reply(401, sfError("INVALID_SESSION_ID"), { "sforce-limit-info": header });
    const failing = new SalesforceClient(other, (u) => void seen.push(u));
    await expect(failing.run([LIST])).rejects.toThrow();
    expect(seen[1]).toEqual({ used: 19, limit: 100_000 });
  });

  // The controller's ruling: the listing fails, and the other parts of the call stand.
  it("fails a page whose ids are out of order, and no other part", async () => {
    const run = (...rows: unknown[]) =>
      new SalesforceClient(answering({ body: page(rows) }, { body: page([row(9)]) })).run([
        { kind: "list", object: "Account", after: id(2) },
        { kind: "list", object: "Contact" },
      ]);
    for (const rows of [
      [row(4), row(3)], // out of order
      [row(3), row(3)], // twice
      [row(2)], // the last page's own last
      [row(1), row(3)], // before the last page's
    ]) {
      const [bad, good] = await run(...rows);
      expect(errorOf(bad).message).toMatch(/order/);
      expect(errorOf(bad)).not.toBeInstanceOf(SalesforceRefused);
      expect(rowsOf(good).rows).toEqual([{ id: id(9), stamp: STAMP }]);
    }
    expect(rowsOf((await run(row(3), row(4)))[0]).rows).toHaveLength(2);
  });

  it("fails a page of changes that goes back, or stands still", async () => {
    const at = (s: number) => `2026-12-01T00:00:0${s}.000+0000`;
    const run = async (...rows: unknown[]) =>
      (
        await new SalesforceClient(answering({ body: page(rows) })).run([
          { kind: "changed", object: "Account", since: { id: id(5), stamp: at(2) } },
        ])
      )[0];
    for (const rows of [
      [row(9, at(1))], // before `since`
      [row(5, at(2))], // `since` itself
      [row(4, at(2))], // its stamp, and an id before its own
      [row(6, at(4)), row(7, at(3))],
      [row(7, at(3)), row(6, at(3))],
      [row(6, at(3)), row(6, at(3))],
    ]) {
      expect(errorOf(await run(...rows)).message, JSON.stringify(rows)).toMatch(/order/);
    }
    const good = [row(6, at(2)), row(1, at(3)), row(2, at(3)), row(1, at(4))];
    expect(rowsOf(await run(...good)).rows).toHaveLength(4);
    // The same time, written another way, is the same time.
    const zulu: Part = {
      kind: "changed",
      object: "Account",
      since: { id: id(5), stamp: "2026-12-01T00:00:02Z" },
    };
    const same = new SalesforceClient(answering({ body: page([row(6, at(2))]) }));
    expect(rowsOf((await same.run([zulu]))[0]).rows).toHaveLength(1);
    const back = new SalesforceClient(answering({ body: page([row(4, at(2))]) }));
    expect(errorOf((await back.run([zulu]))[0]).message).toMatch(/order/);
  });

  it("orders ids by code unit: digits, upper case, lower case", async () => {
    const ids = ["001000000000009AAA", "00100000000000AAAA", "00100000000000aAAA"];
    const rows = ids.map((Id) => ({ Id, SystemModstamp: STAMP }));
    const [r] = await new SalesforceClient(answering({ body: page(rows) })).run([LIST]);
    expect(rowsOf(r).rows.map((x) => x.id)).toEqual(ids);
  });

  it("keeps the other parts when one is refused", async () => {
    const { sf, alice, bob } = org();
    const [first] = opportunities(sf, 1, alice, bob);
    const [refused, listed] = await new SalesforceClient(sf.source(bob)).run([
      { kind: "fetch", object: "Opportunity", fields: ["Id", "Amount"], ids: [first!] },
      { kind: "list", object: "Opportunity" },
    ]);
    expect(errorOf(refused)).toBeInstanceOf(SalesforceRefused);
    expect(errorOf(refused)).toMatchObject({ code: "INVALID_FIELD" });
    expect(rowsOf(listed).rows).toHaveLength(1);
  });

  it("finds an answer that is not clearly complete an error, never an empty result", async () => {
    const among: Part = { kind: "among", object: "Account", ids: [id(1), id(2)] };
    const fetch: Part = { kind: "fetch", object: "Account", fields: ["Id"], ids: [id(1), id(2)] };
    const bad: [Part, { status?: number; body: unknown }][] = [
      [LIST, { body: null }],
      [LIST, { body: {} }],
      [LIST, { body: { records: [] } }],
      [LIST, { body: page([], { done: false }) }], // more to come, and nothing to go on from
      [LIST, { body: page([row(1)], { totalSize: 2 }) }], // one left out
      [LIST, { body: page([{ Id: id(1) }]) }],
      [LIST, { body: page([row(1, "yesterday")]) }],
      [LIST, { body: page([{ ...row(1), Id: "001" }]) }],
      [LIST, { status: 500, body: page([]) }],
      [LIST, { status: 503, body: sfError("SERVER_UNAVAILABLE") }],
      [LIST, { status: 400, body: "what" }],
      [{ kind: "changed", object: "Account", since: { id: id(1), stamp: STAMP } }, { body: {} }],
      // A question about given records is not answered by a first page, or by other records.
      [among, { body: page([row(1)], { done: false }) }],
      [among, { body: page([row(3)]) }],
      [among, { body: page([row(1), row(1)]) }],
      [{ kind: "count", object: "Account" }, { body: { done: true, records: [] } }],
      [fetch, { body: {} }],
      [fetch, { body: [{ Id: id(1) }] }],
      [fetch, { body: [{ Id: id(1) }, { Id: id(3) }] }],
      [fetch, { body: [{ Id: id(1) }, { Id: id(1) }] }], // one twice, for one left out
      [fetch, { body: [{ Id: id(1) }, "x"] }],
    ];
    for (const [part, answer] of bad) {
      const client = new SalesforceClient(answering(answer, { body: page([]) }));
      const out = await client.run([part, LIST]);
      expect(errorOf(out[0]), JSON.stringify([part, answer])).toBeInstanceOf(Error);
      expect(errorOf(out[0])).not.toBeInstanceOf(SalesforceRefused);
      expect(out[1]).toEqual({ rows: [], done: true });
    }
    const none = await new SalesforceClient(reply(200, { compositeResponse: [] })).run([LIST]);
    expect(errorOf(none[0]).message).toMatch(/no answer/);
  });

  it("splits fetches that are too large, down to one record", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    const { sf, alice } = org();
    const ids = opportunities(sf, 6, alice);
    sf.edit(ids[4]!, { Description: "x".repeat(5000) });
    const client = new SalesforceClient(limited(sf.source(alice), 2500));
    const fields = ["Id", "Name", "Description"];
    const [fetched, listed] = await client.run([
      { kind: "fetch", object: "Opportunity", fields, ids },
      { kind: "list", object: "Opportunity" },
    ]);
    // The one too large by itself is named as such, not just missing, and logged by id only.
    expect(fetched).toMatchObject({ tooLarge: [ids[4]] });
    expect(recordsOf(fetched).map((r) => r.Id)).toEqual(ids.filter((x) => x !== ids[4]));
    expect(rowsOf(listed).rows).toHaveLength(6);
    expect(warn).toHaveBeenCalledTimes(1);
    expect(String(warn.mock.calls[0])).toContain(ids[4]);
    expect(String(warn.mock.calls[0])).not.toContain("xxx");
  });

  it("takes fetched records in any order, each once", async () => {
    const [a, b] = [{ Id: id(1) }, { Id: id(2) }];
    const fetch = async (...body: unknown[]) =>
      (
        await new SalesforceClient(answering({ body })).run([
          { kind: "fetch", object: "Account", fields: ["Id"], ids: [a.Id, b.Id] },
        ])
      )[0];
    expect(await fetch(b, a)).toEqual({ records: [b, a], tooLarge: [] });
    // b is the missing one, wherever the null is.
    expect(await fetch(null, a)).toEqual({ records: [a], tooLarge: [] });
    expect(errorOf(await fetch(a, a)).message).toMatch(/something else/);
  });

  it("keeps nothing of a record that was not asked for", async () => {
    const record = {
      attributes: { type: "Account", url: "/x" },
      Id: id(1),
      Name: "Acme",
      Amount__c: 7,
    };
    const [r] = await new SalesforceClient(answering({ body: [record] })).run([
      { kind: "fetch", object: "Account", fields: ["Name"], ids: [id(1)] },
    ]);
    const { Amount__c: _, ...asked } = record;
    expect(r).toEqual({ records: [asked], tooLarge: [] });
  });

  it("fails a whole fetch when one of its halves is refused", async () => {
    const { sf, alice } = org();
    const ids = opportunities(sf, 4, alice);
    sf.failNext(alice, `"${ids[3]}"]`, 400, sfError("QUERY_TIMEOUT"));
    // The first try is too large, and the fault hits the part holding the last record.
    let first = true;
    const source: SourceFetch = async (path, init) => {
      if (!first) return sf.source(alice)(path, init);
      first = false;
      throw new PearError(502, "UpstreamFailure", "the source's response is too large");
    };
    const [r] = await new SalesforceClient(source).run([
      { kind: "fetch", object: "Opportunity", fields: ["Id"], ids },
    ]);
    expect(errorOf(r)).toMatchObject({ code: "QUERY_TIMEOUT" });
  });

  it("keeps a query's URL under 16,000 characters", async () => {
    const { sf, alice, client } = org();
    const ids = Array.from({ length: 400 }, (_, i) => id(i));
    const [r] = await client.run([{ kind: "among", object: "Task", ids }]);
    expect(rowsOf(r).rows).toEqual([]);
    const request = sf.requests.find((q) => q.user === alice)!;
    const { compositeRequest } = request.body as { compositeRequest: { url: string }[] };
    const url = compositeRequest[0]!.url;
    // However strictly it is encoded on the way.
    expect(url.replace(/'/g, "%27").length).toBeLessThan(16_000);
  });

  it("leaves out a record the caller can no longer read from a fetch", async () => {
    const { sf, alice, client } = org();
    const ids = opportunities(sf, 3, alice);
    sf.share(ids[1]!, alice, false);
    const [r] = await client.run([{ kind: "fetch", object: "Opportunity", fields: ["Id"], ids }]);
    expect(recordsOf(r).map((x) => x.Id)).toEqual([ids[0], ids[2]]);
  });

  it("puts only ids and names it recognizes into a query", async () => {
    const { sf, client } = org();
    const since = { id: id(1), stamp: STAMP };
    const many = (n: number) => Array.from({ length: n }, (_, i) => id(i));
    const bad: Part[] = [
      { kind: "list", object: "Account WHERE" },
      { kind: "count", object: "" },
      { kind: "list", object: "Account", after: "x' OR Id != '" },
      { kind: "changed", object: "Account", since: { ...since, id: "001" } },
      { kind: "changed", object: "Account", since: { ...since, stamp: "TODAY" } },
      { kind: "among", object: "Account", ids: [`${id(1)}\n`] },
      { kind: "among", object: "Account", ids: [] },
      { kind: "among", object: "Account", ids: many(401) },
      { kind: "fetch", object: "Account", fields: ["Owner.Name"], ids: [id(1)] },
      { kind: "fetch", object: "Account", fields: [], ids: [id(1)] },
      { kind: "fetch", object: "Account", fields: ["Id"], ids: many(201) },
    ];
    for (const part of bad) await expect(client.run([LIST, part])).rejects.toThrow();
    await expect(client.run(Array.from({ length: 6 }, () => LIST))).rejects.toThrow(/5/);
    await expect(client.describe(["../query"])).rejects.toThrow();
    expect(await client.run([])).toEqual([]);
    expect(sf.requests).toEqual([]);
  });
});

describe("a describe among questions", () => {
  it("is of the same call, and none of the five", async () => {
    const sf = new FakeSalesforce();
    const ann = sf.addUser({ name: "ann", email: "ann@example.com" });
    const [id] = sf.addRecords("Account", [{ Name: "one" }]);
    sf.share(id!, ann);
    sf.hideObject("Lead", ann);
    const client = new SalesforceClient(sf.source(ann));
    const objects = ["Account", "Contact", "Lead", "Task", "Event"];
    const got = await client.run(
      objects.flatMap((object) => [
        { kind: "describe" as const, object },
        { kind: "among" as const, object, ids: [id!] },
      ]),
    );
    expect(sf.requests).toHaveLength(1);
    expect(got[0]).toEqual({ describe: (await client.describe(["Account"])).Account });
    expect(got[1]).toMatchObject({ rows: [{ id }], done: true });
    // One that fails says so by itself.
    expect(noAccess((got[4] as { error: unknown }).error)).toBe(true);
    expect(got[6]).toMatchObject({ describe: { name: "Task" } });
    const six = Array.from({ length: 6 }, () => ({ kind: "count" as const, object: "Task" }));
    await expect(client.run(six)).rejects.toThrow("6 parts");
  });
});

describe("failures of a whole call", () => {
  const run = (source: SourceFetch) => new SalesforceClient(source).run([LIST]);

  it("throws RateLimited on 403 REQUEST_LIMIT_EXCEEDED and on 503", async () => {
    const limit = sfError("REQUEST_LIMIT_EXCEEDED");
    await expect(run(reply(403, limit))).rejects.toBeInstanceOf(RateLimited);
    const busy = run(reply(503, "down", { "retry-after": "7" }));
    await expect(busy).rejects.toBeInstanceOf(RateLimited);
    await expect(busy).rejects.toMatchObject({ retryAfterSeconds: 7 });
    // The limit is the org's, so a part that meets it speaks for the call.
    const part = run(answering({ status: 403, body: limit }));
    await expect(part).rejects.toBeInstanceOf(RateLimited);
  });

  it("throws SessionRefused on 401 and when the API is disabled for the user", async () => {
    const refused: SourceFetch[] = [
      reply(401, sfError("INVALID_SESSION_ID")),
      reply(401, ""),
      reply(403, sfError("API_DISABLED_FOR_ORG")),
      reply(403, sfError("API_CURRENTLY_DISABLED")),
      reply(403, "Bad_OAuth_Token"),
      answering({ status: 401, body: sfError("INVALID_SESSION_ID") }),
    ];
    for (const source of refused) {
      await expect(run(source)).rejects.toBeInstanceOf(SessionRefused);
      await expect(run(source)).rejects.toBeInstanceOf(ConnectionUnavailable);
    }
  });

  it("throws on any other failure", async () => {
    await expect(run(reply(500, sfError("UNKNOWN_EXCEPTION")))).rejects.toThrow(/500/);
    await expect(run(reply(403, sfError("INSUFFICIENT_ACCESS")))).rejects.toMatchObject({
      code: "INSUFFICIENT_ACCESS",
    });
    await expect(run(reply(200, "<html>"))).rejects.toThrow(/JSON/);
    await expect(run(reply(200, {}))).rejects.toThrow();
    // Pear's own: no call reached Salesforce, so none is counted.
    const calls = vi.fn();
    const lost: SourceFetch = async () => {
      throw new PearError(403, "NotAuthorized");
    };
    await expect(new SalesforceClient(lost, calls).run([LIST])).rejects.toMatchObject({
      error: "NotAuthorized",
    });
    expect(calls).not.toHaveBeenCalled();
    const cut: SourceFetch = async () => {
      throw new PearError(502, "UpstreamFailure", "proxy: connection reset");
    };
    await expect(new SalesforceClient(cut, calls).run([LIST])).rejects.toBeInstanceOf(PearError);
    expect(calls).toHaveBeenCalledTimes(1);
  });
});
