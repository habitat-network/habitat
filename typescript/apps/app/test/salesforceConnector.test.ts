import type { DidString } from "@atproto/syntax";
import {
  DEFAULT_OBJECTS,
  type SalesforceStatus,
} from "@habitat-network/connector-salesforce";
import { FakeSalesforce } from "@habitat-network/connector-salesforce/testing";
import { env } from "cloudflare:workers";
import { Cause, Effect, Exit, Layer } from "effect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { returnFrom } from "@/lib/connectReturn";
import {
  memberLabel,
  orgLabel,
  ownConnection,
  ownLine,
  PICK_ORG,
  refusalLine,
  salesforceProgress,
  sortObjects,
  syncWaits,
  takesLine,
} from "@/lib/salesforceConnector";
import {
  chooseSalesforceObjects,
  chooseSalesforceOrg,
  salesforce,
  salesforceStore,
  salesforceView,
  shareMySalesforce,
  syncSalesforce,
} from "@/server/connectors/salesforce";
import { BadRequest, Forbidden } from "@/server/effect/errors";
import { AppEnv } from "@/server/effect/services";
import { ADMIN_ROLE, fakeGroupAccess, MEMBER_ROLE } from "./fakeGroup";
import { fakeXrpc, type FakeRequest } from "./fakeXrpc";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;
const NOW = Date.parse("2026-12-20T12:00:00Z");

const status = (over: Partial<SalesforceStatus> = {}): SalesforceStatus => ({
  orgs: [{ id: "00D1", name: "Acme", sandbox: false, members: 2 }],
  org: "00D1",
  objects: [],
  connections: [],
  round: {
    number: 5,
    startedAt: NOW - 50 * MINUTE,
    finishedAt: NOW - 20 * MINUTE,
    tookMs: 30 * MINUTE,
  },
  polledAt: NOW - 5 * MINUTE,
  calls: { today: 1234, allowed: 20_000 },
  ...over,
});
const progress = (over: Partial<SalesforceStatus> = {}) =>
  salesforceProgress(status(over), NOW);

const LOOKED = "Changes were last looked for 5 minutes ago.";
const CALLS =
  "Habitat made 1,234 of the 20,000 Salesforce API calls it may make in 24 hours.";
const FIRST_LOAD =
  "The first load is under way. It may take a few days, and people see records as they arrive.";

describe("salesforceProgress", () => {
  it("says when changes were looked for, how long a round took, and the calls", () => {
    expect(progress()).toEqual([
      LOOKED,
      "Checking who can see what took 30 minutes last time.",
      CALLS,
    ]);
  });

  it("says nothing before an org is picked", () => {
    expect(progress({ org: undefined, round: undefined })).toEqual([]);
    expect(PICK_ORG).toBe("Pick which Salesforce organization to mirror.");
  });

  it("says that the first load takes long, and never advises then", () => {
    const calls = { today: 0, allowed: 0 };
    expect(progress({ calls, round: undefined })).toEqual([
      "The first load starts within a few minutes.",
    ]);
    const round = { number: 1, startedAt: NOW - 2 * DAY };
    expect(progress({ calls, round })).toEqual([FIRST_LOAD]);
  });

  it("does not take the first load for how long a round takes", () => {
    const tookMs = 60 * HOUR;
    const done = { number: 1, startedAt: NOW - tookMs, finishedAt: NOW };
    expect(progress({ round: { ...done, tookMs } })).toEqual([LOOKED, CALLS]);
    // The second one runs, and the time is still the first one's.
    const second = { number: 2, startedAt: NOW - HOUR, tookMs };
    expect(progress({ round: second })).toEqual([LOOKED, CALLS]);
  });

  it("advises fewer objects when the last round took over 12 hours", () => {
    const round = (tookMs: number) => ({
      number: 3,
      startedAt: NOW - tookMs,
      finishedAt: NOW,
      tookMs,
    });
    const line =
      "Checking who can see what took 15 hours last time, and should take 12 at most. Pick fewer objects.";
    expect(progress({ round: round(14.5 * HOUR) })).toContain(line);
    expect(progress({ round: round(12 * HOUR) }).join()).not.toMatch(/fewer/);
    // Also while the next one runs.
    const next = { number: 4, startedAt: NOW - HOUR, tookMs: 14.5 * HOUR };
    expect(progress({ round: next })).toContain(line);
  });

  it("advises it too when a round has been under way for longer than that", () => {
    const round = {
      number: 4,
      startedAt: NOW - 30 * HOUR,
      tookMs: 14 * HOUR,
    };
    expect(progress({ round }).filter((l) => /fewer/.test(l))).toEqual([
      "Checking who can see what has been under way for 30 hours, and should take 12 at most. Pick fewer objects.",
    ]);
    const short = { ...round, startedAt: NOW - 12 * HOUR, tookMs: HOUR };
    expect(progress({ round: short }).join()).not.toMatch(/fewer/);
  });

  it("says why it waits", () => {
    expect(progress({ paused: "notAuthorized" })).toContain(
      "An admin needs to authorize the connectors again. Nothing has been removed.",
    );
    expect(progress({ paused: "budget" })).toContain(
      "Waiting: Habitat's share of Salesforce API calls is used up for now.",
    );
    expect(progress({ paused: "salesforceLimit" })).toContain(
      "Waiting: your organization has used most of its daily Salesforce API calls, and Habitat leaves the rest to other tools. Access that can't be checked for a day or two is taken away until it can be.",
    );
    // Also during the first load, which waits for its share again and again.
    const round = { number: 1, startedAt: NOW - HOUR };
    expect(progress({ paused: "budget", round })[0]).toBe(FIRST_LOAD);
    expect(progress({ paused: "budget", round })).toHaveLength(3);
  });

  it("names the objects that had errors, but not hundreds of them", () => {
    const objects = Array.from({ length: 7 }, (_, i) => ({
      name: `O${i}__c`,
      label: `Thing ${i}`,
      custom: true,
      chosen: true,
      ...(i > 0 ? { error: `HTTP 50${i}` } : {}),
    }));
    expect(progress({ objects: objects.slice(0, 3) })).toContain(
      "Some objects had errors and are tried again: Thing 1 (HTTP 501), Thing 2 (HTTP 502).",
    );
    expect(progress({ objects })).toContain(
      "Some objects had errors and are tried again: Thing 1 (HTTP 501), Thing 2 (HTTP 502), Thing 3 (HTTP 503), Thing 4 (HTTP 504), Thing 5 (HTTP 505) and 1 more.",
    );
  });
});

describe("a member's own connection", () => {
  const ANN = "did:plc:ann";
  const own = (...all: Partial<SalesforceStatus["connections"][number]>[]) =>
    ownConnection(
      all.map((c) => ({ member: ANN, state: "waiting" as const, ...c })),
      ANN,
    );

  it("is theirs alone", () => {
    expect(own({ member: "did:plc:bo", state: "reading" })).toBeNull();
    expect(own({ state: "reading", user: "Ann" })).toEqual({
      state: "reading",
    });
  });

  it("is the best of several", () => {
    const other = { state: "otherOrg" } as const;
    const failed = { state: "failed", error: "HTTP 500" } as const;
    expect(own(other, failed, { state: "reading" })?.state).toBe("reading");
    // The older one ended, and the new one takes over.
    expect(own(failed, {})?.state).toBe("waiting");
    expect(own(other, failed)).toEqual(failed);
  });

  it("is told what to do about it", () => {
    expect(ownLine({ state: "otherOrg" })).toBe(
      "Your Salesforce is a different organization from the one mirrored here, so it is not read.",
    );
    const api =
      "Your Salesforce profile does not allow API access. Ask your Salesforce admin for the “API Enabled” permission.";
    expect(ownLine({ state: "failed", error: "API_DISABLED_FOR_ORG" })).toBe(
      api,
    );
    // Salesforce's own trouble, or a session that ended, are something else.
    for (const error of [
      "API_CURRENTLY_DISABLED",
      "INVALID_SESSION_ID",
      "HTTP 500",
    ]) {
      expect(ownLine({ state: "failed", error })).toBe(
        `Habitat could not read with your Salesforce (${error}). It tries again by itself. If this stays so, connect your Salesforce again.`,
      );
    }
    expect(ownLine({ state: "failed", error: "Unknown" })).toMatch(
      /^Habitat could not read with your Salesforce\. /,
    );
  });

  it("is named for the admin", () => {
    expect(memberLabel({ state: "reading" })).toBe("Reading");
    expect(memberLabel({ state: "waiting" })).toBe("Waiting");
    expect(memberLabel({ state: "otherOrg" })).toBe("Another organization");
    expect(
      memberLabel({ state: "failed", error: "API_DISABLED_FOR_ORG" }),
    ).toBe("No API access");
    expect(memberLabel({ state: "failed", error: "HTTP 500" })).toBe(
      "Not working (HTTP 500)",
    );
  });
});

describe("the choice of objects", () => {
  it("says how long a round takes with them, once that is known", () => {
    expect(takesLine(3.2)).toBe(
      "Checking who can see what takes about 3 hours with these objects.",
    );
    expect(takesLine(1.2)).toBe(
      "Checking who can see what takes about 1 hour with these objects.",
    );
    expect(takesLine(0.2)).toBe(
      "Checking who can see what takes less than an hour with these objects.",
    );
    expect(takesLine(0)).toBeUndefined();
  });

  it("says why it was refused", () => {
    expect(refusalLine("tooLong", [], 15.1)).toBe(
      "These objects would take about 15 hours to check each time. Pick fewer: the limit is 12.",
    );
    // Not "about 12 hours, and the limit is 12".
    expect(refusalLine("tooLong", [], 12.1)).toContain("about 13 hours");
    expect(refusalLine("tooLarge", ["Case", "Lead"])).toBe(
      "Salesforce could not count the records of Case, Lead. Leave them out, or try again later.",
    );
    expect(refusalLine("notOffered", ["FeedItem"])).toBe(
      "These can't be mirrored: FeedItem.",
    );
  });

  it("tells a sandbox from the org it is a copy of, which has the same name", () => {
    expect(orgLabel({ name: "Acme", sandbox: false })).toBe("Acme");
    expect(orgLabel({ name: "Acme", sandbox: true })).toBe(
      "Acme (the sandbox)",
    );
  });

  it("lists the defaults first, then what is chosen, then the rest", () => {
    const object = (label: string, over = {}) => ({
      name: label,
      label,
      custom: false,
      chosen: false,
      standard: false,
      ...over,
    });
    const all = [
      object("Asset"),
      object("Zebra", { chosen: true }),
      object("Lead", { standard: true }),
      object("Account", { standard: true, chosen: true }),
      object("Badge"),
    ];
    expect(sortObjects(all).map((o) => o.label)).toEqual([
      "Account",
      "Lead",
      "Zebra",
      "Asset",
      "Badge",
    ]);
  });
});

describe("returnFrom", () => {
  it("is for the connector whose provider the answer names", () => {
    const made = { connection: "c1", provider: "salesforce.com" };
    expect(returnFrom(made, "salesforce.com")).toEqual({ error: undefined });
    expect(returnFrom(made, "notion.com")).toBeUndefined();
  });

  it("is Notion's when it names none, as pear's errors do not", () => {
    const failed = { error: "cancelled" };
    expect(returnFrom(failed, "notion.com")).toEqual(failed);
    expect(returnFrom(failed, "salesforce.com")).toBeUndefined();
    const own = { ...failed, provider: "salesforce.com" };
    expect(returnFrom(own, "salesforce.com")).toEqual(failed);
    expect(returnFrom(own, "notion.com")).toBeUndefined();
  });

  it("is nothing when nobody comes back", () => {
    expect(returnFrom(undefined, "notion.com")).toBeUndefined();
    expect(
      returnFrom({ provider: "salesforce.com" }, "salesforce.com"),
    ).toBeUndefined();
  });
});

const ADMIN = "did:plc:admin" as DidString;
const MEMBER = "did:plc:member" as DidString;
const OTHER = "did:plc:other" as DidString;

// The server functions' bodies, over the connector's own Durable Objects.
// Only requests to Salesforce are answered here, by the package's fake.
describe("the Salesforce connector's server functions", () => {
  beforeEach(() => void vi.spyOn(console, "error").mockReturnValue());
  afterEach(() => void vi.restoreAllMocks());

  let groups = 0;
  async function setup({ running = true, mine = [] as object[] } = {}) {
    const org = `did:plc:salesforce${++groups}` as DidString;
    if (running) await salesforce.registryOf(env as Env).addGroup(org);
    const sf = new FakeSalesforce({ org: { name: "Acme" } });
    sf.addUser({ name: "admin", email: "admin@acme.example" });
    sf.usage.limit = 100_000;
    let asked = 0;
    const real = (env as Env).SALESFORCE_CONNECTOR;
    const namespace = {
      idFromName: (name: string) => real.idFromName(name),
      get: (id: DurableObjectId) =>
        new Proxy(real.get(id), {
          get: (stub, name) => {
            if (name !== "sharedRequest") {
              return (...args: unknown[]) =>
                (stub as unknown as Record<string, any>)[name as string](
                  ...args,
                );
            }
            return async (_id: string, req: { path: string }) => {
              asked++;
              const res = await sf.source("admin@acme.example")(req.path, req);
              return {
                ok: true,
                response: {
                  status: res.status,
                  headers: [...res.headers],
                  body: await res.text(),
                },
              };
            };
          },
        }),
    };
    const access = fakeGroupAccess({
      roles: [ADMIN_ROLE, MEMBER_ROLE],
      memberships: [
        { rkey: ADMIN, value: { roles: ["admin", "member"] } },
        { rkey: MEMBER, value: { roles: ["member"] } },
        { rkey: OTHER, value: { roles: ["member"] } },
      ],
    });
    const asPear: string[] = [];
    const pear = fakeXrpc((req: FakeRequest) => {
      asPear.push(`${req.did} ${req.path} ${String(req.init.body ?? "")}`);
      if (req.path.includes("listConnections")) {
        return Response.json({ connections: mine });
      }
      if (req.path.includes("setShared")) return Response.json({});
      return Response.json({
        providers: [
          {
            id: "salesforce.com",
            name: "Salesforce",
            connect: "redirect",
            mcp: false,
            available: true,
            orgConnect: "redirect",
            orgAvailable: false,
          },
        ],
      });
    });
    const sent: { t: string; due?: true }[] = [];
    // Nothing consumes the work here.
    const queue = {
      sendBatch: async (messages: { body: { body: { t: string } } }[]) =>
        void sent.push(...messages.map((m) => m.body.body)),
    };
    const layer = Layer.mergeAll(
      access,
      pear,
      Layer.succeed(AppEnv, {
        ...env,
        APP_CONNECTORS: "salesforce",
        APP_HABITAT_URL: "https://pear.example",
        APP_BASE_URL: "https://app.example",
        SALESFORCE_CONNECTOR: namespace,
        SALESFORCE_CONNECTOR_ACCESS: queue,
        SALESFORCE_CONNECTOR_CONTENT: queue,
      } as unknown as Env),
    );
    const run = <A, E, R>(effect: Effect.Effect<A, E, R>) =>
      Effect.runPromiseExit(
        effect.pipe(Effect.provide(layer)) as Effect.Effect<A, E, never>,
      );
    const failure = async (effect: Effect.Effect<unknown, unknown, any>) => {
      const exit = await run(effect);
      return Exit.isFailure(exit)
        ? (Cause.squash(exit.cause) as Error)
        : undefined;
    };
    const value = async <A, E, R>(effect: Effect.Effect<A, E, R>) => {
      const exit = await run(effect);
      if (Exit.isFailure(exit)) throw Cause.squash(exit.cause);
      return exit.value;
    };
    const store = salesforceStore(env as Env, org);
    // The admin's connection is to Acme, and the member's to another org.
    const elsewhere = "00D000000000009AAA";
    await store.syncLinks([
      { id: "c-admin", member: ADMIN, account: "admin@acme.example" },
      { id: "c-member", member: MEMBER, account: "member@else.example" },
    ]);
    await store.learned(0, {
      org: sf.org.id,
      user: "005000000000001AAA",
      name: "Ada Admin",
    });
    await store.learned(1, {
      org: elsewhere,
      user: "005000000000002AAA",
      name: "Mel Member",
    });
    await store.setOrgName(sf.org.id, { name: "Acme", sandbox: false });
    await store.setOrgName(elsewhere, { name: "Elsewhere", sandbox: true });
    const requests = () => asked;
    return {
      ...{ org, sf, store, elsewhere, sent, asPear, failure, value, requests },
    };
  }

  /** Acme is mirrored, and its objects are known. */
  async function chosen(opts?: Parameters<typeof setup>[0]) {
    const s = await setup(opts);
    await s.store.setOrg(s.sf.org.id);
    await s.store.setObjects(["Account", "Case"]);
    s.sf.addObject({
      name: "Invoice__c",
      label: "Invoice",
      fields: [{ name: "Name", type: "string" }],
    });
    const object = (name: string, custom = false) => ({
      name,
      label: name.replace("__c", ""),
      custom,
      queryable: true,
    });
    await s.store.saveList([
      ...["Account", "Case", "Lead", "Asset", "AccountHistory"].map((n) =>
        object(n),
      ),
      object("Invoice__c", true),
    ]);
    return s;
  }

  it("show an admin the orgs, objects and members, without asking Salesforce", async () => {
    const { org, sf, elsewhere, value, requests } = await chosen();
    const view = await value(salesforceView(ADMIN, org));
    expect(view).toMatchObject({
      enabled: true,
      available: true,
      connected: true,
      canConfigure: true,
    });
    const { admin } = view;
    expect(admin?.org).toBe(sf.org.id);
    expect(admin?.orgs).toEqual([
      { id: sf.org.id, name: "Acme", sandbox: false, members: 1 },
      { id: elsewhere, name: "Elsewhere", sandbox: true, members: 1 },
    ]);
    expect(admin?.objects.map((o) => o.name)).toEqual([
      ...["Account", "Case", "Lead", "Asset", "Invoice__c"],
    ]);
    expect(admin?.objects.find((o) => o.name === "Invoice__c")).toMatchObject({
      custom: true,
      chosen: false,
      standard: false,
    });
    expect(admin?.members).toEqual([
      { did: ADMIN, user: "Ada Admin", label: "Waiting" },
      { did: MEMBER, user: "Mel Member", label: "Another organization" },
    ]);
    expect(admin?.progress).toHaveLength(1);
    expect(requests()).toBe(0);
  });

  it("show a member no list of orgs, objects or members", async () => {
    const { org, value, elsewhere } = await chosen();
    const view = await value(salesforceView(MEMBER, org));
    expect(view.canConfigure).toBe(false);
    expect(view.admin).toBeNull();
    expect(view.own).toEqual({ state: "otherOrg" });
    const text = JSON.stringify(view);
    for (const secret of [
      ...["Acme", "Elsewhere", elsewhere, "Invoice", "Account"],
      ...["Ada", ADMIN, "Mel"],
    ]) {
      expect(text).not.toContain(secret);
    }
    // One with no connection learns nothing of others'.
    expect((await value(salesforceView(OTHER, org))).own).toBeNull();
  });

  it("show the member's own connections alone, and two ways to connect", async () => {
    const connection = {
      id: "c-member",
      provider: "salesforce.com",
      name: "salesforce.com",
      account: "member@else.example",
      owner: "member",
      status: "active",
      ownClient: false,
      shared: true,
    };
    const mine = [
      connection,
      { ...connection, id: "n", provider: "notion.com" },
      { ...connection, id: "o", owner: "org" },
    ];
    const { org, value } = await setup({ mine });
    const view = await value(salesforceView(MEMBER, org));
    expect(view.myConnections).toEqual([
      {
        id: "c-member",
        account: "member@else.example",
        status: "active",
        shared: true,
      },
    ]);
    const usual = new URL(view.connectUrl);
    const sandbox = new URL(view.connectSandboxUrl);
    expect(Object.fromEntries(usual.searchParams)).toEqual({
      provider: "salesforce.com",
      org,
      owner: "member",
      share: "1",
      client_id: expect.stringContaining("https://app.example/"),
      // Pear adds only the error to it, and not whose that is.
      return_to: `https://app.example/g/${org}/connectors?provider=salesforce.com`,
      login_hint: MEMBER,
    });
    expect(sandbox.searchParams.get("login_host")).toBe("test.salesforce.com");
    sandbox.searchParams.delete("login_host");
    expect(sandbox.href).toBe(usual.href);
  });

  it("show no lists before the connector runs", async () => {
    const { org, value } = await setup({ running: false });
    const view = await value(salesforceView(ADMIN, org));
    expect(view).toMatchObject({ connected: false, own: null, admin: null });
  });

  it("refuse who may not configure connectors, changing nothing", async () => {
    const { org, sf, store, elsewhere, sent, failure } = await chosen();
    for (const effect of [
      chooseSalesforceOrg(MEMBER, org, elsewhere, sf.org.id),
      chooseSalesforceObjects(MEMBER, org, [], ["Account", "Case"]),
      syncSalesforce(MEMBER, org),
    ]) {
      expect(await failure(effect)).toBeInstanceOf(Forbidden);
    }
    expect(await store.org()).toBe(sf.org.id);
    expect(await store.objects()).toEqual(["Account", "Case"]);
    expect(sent).toEqual([]);
  });

  it("need a running connector", async () => {
    const { org, sf, store, failure } = await setup({ running: false });
    for (const effect of [
      chooseSalesforceOrg(ADMIN, org, sf.org.id, null),
      chooseSalesforceObjects(ADMIN, org, [], [...DEFAULT_OBJECTS]),
      syncSalesforce(ADMIN, org),
    ]) {
      expect(await failure(effect)).toBeInstanceOf(BadRequest);
    }
    expect(await store.org()).toBeUndefined();
  });

  it("pick an org that a shared connection belongs to, and no other", async () => {
    const { org, sf, store, sent, failure, value } = await setup();
    const err = await failure(
      chooseSalesforceOrg(ADMIN, org, "00D000000000008AAA", null),
    );
    expect(err).toBeInstanceOf(BadRequest);
    expect(await store.org()).toBeUndefined();
    expect(sent).toEqual([]);
    await value(chooseSalesforceOrg(ADMIN, org, sf.org.id, null));
    expect(await store.org()).toBe(sf.org.id);
    expect(sent).toEqual([{ t: "tick" }]);
  });

  it("replace only the org that the admin was asked about", async () => {
    const { org, sf, store, elsewhere, failure, value } = await chosen();
    // Picked on a page from before another admin had picked one.
    expect(
      await failure(chooseSalesforceOrg(ADMIN, org, elsewhere, null)),
    ).toBeInstanceOf(BadRequest);
    expect(await store.org()).toBe(sf.org.id);
    await value(chooseSalesforceOrg(ADMIN, org, elsewhere, sf.org.id));
    expect(await store.org()).toBe(elsewhere);
  });

  it("choose objects, and say how long a round takes with them", async () => {
    const { org, sf, store, sent, value, requests } = await chosen();
    sf.addRecords(
      "Lead",
      Array.from({ length: 3 }, (_, i) => ({ Name: `lead ${i}` })),
    );
    const { hours } = await value(
      chooseSalesforceObjects(ADMIN, org, ["Account", "Case", "Lead"], []),
    );
    expect(hours).toBeGreaterThan(0);
    expect(hours).toBeLessThan(1);
    expect(await store.objects()).toEqual(["Account", "Case", "Lead"]);
    expect(requests()).toBeGreaterThan(0);
    expect(sent).toEqual([{ t: "tick" }]);
  });

  it("refuse objects that take too long, and keep the choice from before", async () => {
    const { org, sf, store, sent, failure } = await chosen();
    // A round takes a call, and at so few a day there is one in 16 hours.
    sf.usage.limit = 10;
    sf.usage.used = 0;
    const err = await failure(
      chooseSalesforceObjects(ADMIN, org, ["Account", "Case", "Lead"], []),
    );
    expect(err).toBeInstanceOf(BadRequest);
    expect(err?.message).toMatch(
      /^These objects would take about \d+ hours to check each time\. Pick fewer: the limit is 12\.$/,
    );
    expect(await store.objects()).toEqual(["Account", "Case"]);
    expect(sent).toEqual([]);
  });

  it("refuse objects that are not offered", async () => {
    const { org, store, failure, requests } = await chosen();
    for (const name of ["AccountHistory", "Nope__c", "x' OR"]) {
      const err = await failure(
        chooseSalesforceObjects(ADMIN, org, ["Account", "Case", name], []),
      );
      expect(err).toBeInstanceOf(BadRequest);
      expect(err?.message).toBe(`These can't be mirrored: ${name}.`);
    }
    expect(await store.objects()).toEqual(["Account", "Case"]);
    expect(requests()).toBe(0);
  });

  it("say that the records could not be counted, and not what Salesforce said", async () => {
    const { org, sf, store, failure } = await chosen();
    const secret = "00Dxx!TOKEN at https://acme.my.salesforce.com";
    sf.failNext("admin@acme.example", /composite/, 500, secret);
    const err = await failure(
      chooseSalesforceObjects(ADMIN, org, ["Account", "Case", "Lead"], []),
    );
    expect(err?.message).toBe(
      "The records could not be counted now. Try again later.",
    );
    expect(await store.objects()).toEqual(["Account", "Case"]);
  });

  it("remove only the objects that the admin was asked about", async () => {
    const { org, store, value, failure, requests } = await chosen();
    // Case was added since this page was read.
    const err = await failure(
      chooseSalesforceObjects(ADMIN, org, ["Account"], []),
    );
    expect(err).toBeInstanceOf(BadRequest);
    expect(await store.objects()).toEqual(["Account", "Case"]);
    // The limit is not known yet.
    expect(
      await value(chooseSalesforceObjects(ADMIN, org, ["Account"], ["Case"])),
    ).toEqual({ hours: 0 });
    expect(await store.objects()).toEqual(["Account"]);
    expect(requests()).toBe(0);
  });

  it("need an org before objects are chosen", async () => {
    const { org, failure } = await setup();
    const err = await failure(
      chooseSalesforceObjects(ADMIN, org, [...DEFAULT_OBJECTS], []),
    );
    expect(err).toBeInstanceOf(BadRequest);
    expect(err?.message).toBe(PICK_ORG);
  });

  it("sync, and say so if that has to wait", async () => {
    const { org, store, sent, value } = await chosen();
    expect(await value(syncSalesforce(ADMIN, org))).toEqual({ waits: null });
    expect(sent).toEqual([{ t: "tick", due: true }]);
    await store.pause("notAuthorized");
    const { waits } = await value(syncSalesforce(ADMIN, org));
    expect(waits).toBe(syncWaits({ ...status(), paused: "notAuthorized" }));
    expect(waits).toContain("authorize the connectors again");
  });

  it("let any member share their connection, or stop", async () => {
    const { org, sent, asPear, value } = await chosen();
    expect(
      await value(shareMySalesforce(MEMBER, org, "c-member", false)),
    ).toEqual({ shared: false });
    expect(asPear).toEqual([
      expect.stringMatching(/^did:plc:member .*setShared .*"shared":false/),
    ]);
    // Which takes from them at once what they read.
    expect(sent).toEqual([{ t: "tick" }]);
  });
});
