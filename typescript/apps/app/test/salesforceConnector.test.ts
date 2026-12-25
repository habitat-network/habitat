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
  defaultsLine,
  defaultsRefused,
  objectsChange,
  orgChange,
  ownLine,
  failingLine,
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
import { storeConnectorSession } from "./connectorSession";
import { ADMIN_ROLE, fakeGroupAccess, MEMBER_ROLE } from "./fakeGroup";
import { fakeXrpc, type FakeRequest } from "./fakeXrpc";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;
const NOW = Date.parse("2026-12-20T12:00:00Z");

const status = (over: Partial<SalesforceStatus> = {}): SalesforceStatus => ({
  orgs: [{ id: "00D1", name: "Acme", sandbox: false, members: 2 }],
  org: "00D1",
  objects: [{ name: "Case", label: "Case", custom: false, chosen: true }],
  connections: [],
  isLoading: false,
  round: {
    loads: false,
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
const LOADING =
  "Records are still being loaded. It may take a few days, and people see them as they arrive.";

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

  it("says that nothing is mirrored before objects are chosen", () => {
    const objects = [
      { name: "Case", label: "Case", custom: false, chosen: false },
    ];
    const calls = { today: 0, allowed: 0 };
    expect(progress({ calls, objects, round: undefined })).toEqual([
      "Nothing is mirrored until you choose objects and save them.",
    ]);
  });

  it("says that a load takes long, and never advises then", () => {
    const calls = { today: 0, allowed: 0 };
    expect(progress({ calls, round: undefined, isLoading: true })).toEqual([
      "The first load starts within a few minutes.",
    ]);
    // Of the org, or of an object that was added when all else was there.
    const round = { loads: true, startedAt: NOW - 2 * DAY };
    expect(progress({ calls, round, isLoading: true })).toEqual([LOADING]);
    const ended = { ...round, finishedAt: NOW - DAY };
    expect(progress({ calls, round: ended, isLoading: true })).toEqual([
      LOADING,
    ]);
  });

  it("does not advise for a round in which some records were loaded", () => {
    const round = { loads: true, startedAt: NOW - 20 * HOUR };
    expect(progress({ round })).toEqual([LOOKED, CALLS]);
    // The connector gives no time of such a round once it ended.
    expect(progress({ round: { ...round, finishedAt: NOW } })).toEqual([
      LOOKED,
      CALLS,
    ]);
  });

  it("advises fewer objects when the last round took over 12 hours", () => {
    const round = (tookMs: number) => ({
      loads: false,
      startedAt: NOW - tookMs,
      finishedAt: NOW,
      tookMs,
    });
    const line =
      "Checking who can see what took 15 hours last time, and should take 12 at most. Pick fewer objects.";
    expect(progress({ round: round(14.5 * HOUR) })).toContain(line);
    expect(progress({ round: round(12 * HOUR) }).join()).not.toMatch(/fewer/);
    // Also while the next one runs.
    const next = {
      loads: false,
      startedAt: NOW - HOUR,
      tookMs: 14.5 * HOUR,
    };
    expect(progress({ round: next })).toContain(line);
  });

  it("advises it too when a round has been under way for longer than that", () => {
    const round = {
      loads: false,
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
      "An admin needs to authorize Salesforce again. Nothing has been removed.",
    );
    expect(progress({ paused: "budget" })).toContain(
      "Waiting: Habitat's share of Salesforce API calls is used up for now.",
    );
    expect(progress({ paused: "salesforceLimit" })).toContain(
      "Waiting: your organization has used most of its daily Salesforce API calls, and Habitat leaves the rest to other tools. Access that can't be checked for a day or two is taken away until it can be.",
    );
    // Not that the calls are used up: nobody knows that.
    expect(progress({ paused: "salesforceBusy" })).toContain(
      "Waiting: Salesforce asks Habitat to wait. It goes on by itself.",
    );
    // Also during a load, which waits for its share again and again.
    const loading = {
      paused: "budget",
      isLoading: true,
      round: { loads: true, startedAt: NOW - HOUR },
    } as const;
    expect(progress(loading)[0]).toBe(LOADING);
    expect(progress(loading)).toHaveLength(3);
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

  it("does not promise them records that have yet to arrive", () => {
    const reading = { state: "reading" } as const;
    expect(ownLine(reading, false)).toBe(
      "Habitat reads with your Salesforce. You see the records and fields that Salesforce shows you.",
    );
    expect(ownLine(reading, true)).toBe(
      "Habitat reads with your Salesforce. Records are still arriving: once they are here, you see those that Salesforce shows you.",
    );
  });

  const event = { label: "Event", error: "INVALID_FIELD", known: true };
  const secret = { label: "Secret", error: "HTTP 503", known: false };

  it("is told which objects cannot be read with it, and no more of them", () => {
    const failing = [event, { ...event, label: "Case" }];
    const line =
      "Habitat can't read these with your Salesforce now: Event, Case.";
    const reading = own({ state: "reading", user: "Ann", failing })!;
    expect(reading).toEqual({ state: "reading", failing: ["Event", "Case"] });
    expect(own({ member: "did:plc:bo", failing })).toBeNull();
    expect(ownLine(reading)).toBe(
      `Habitat reads with your Salesforce. ${line} Of the others, you see the records and fields that Salesforce shows you.`,
    );
    expect(ownLine(reading, true)).toBe(
      `Habitat reads with your Salesforce. ${line} Records of the others are still arriving: once they are here, you see those that Salesforce shows you.`,
    );
    // Nothing else is mirrored, say.
    expect(ownLine(own({ failing })!)).toBe(
      `Habitat is waiting to read with your Salesforce. ${line}`,
    );
  });

  it("is told only that there are some of which Salesforce may not tell them", () => {
    const alone = own({ state: "reading", failing: [secret, secret] })!;
    expect(alone).toEqual({ state: "reading", failsOthers: true });
    expect(ownLine(alone)).toBe(
      "Habitat reads with your Salesforce. Habitat can't read some objects with your Salesforce now. Of the others, you see the records and fields that Salesforce shows you.",
    );
    const both = own({ failing: [secret, event] })!;
    expect(both).toEqual({
      state: "waiting",
      failing: ["Event"],
      failsOthers: true,
    });
    expect(ownLine(both)).toBe(
      "Habitat is waiting to read with your Salesforce. Habitat can't read these with your Salesforce now: Event, and some other objects.",
    );
    // The admin is told of all.
    expect(failingLine([secret, event])).toBe(
      "Can't be read with it now: Secret (HTTP 503), Event (INVALID_FIELD).",
    );
  });

  it("has the objects that cannot be read with it named for the admin", () => {
    expect(failingLine(undefined)).toBeNull();
    const bare = { label: "Bare", error: "SHOWS_TOO_LITTLE", known: true };
    expect(failingLine([event, bare])).toBe(
      "Can't be read with it now: Event (INVALID_FIELD), Bare (Salesforce does not show the fields that Habitat needs, such as SystemModstamp).",
    );
    const many = Array.from({ length: 7 }, (_, i) => ({
      label: `Thing ${i}`,
      error: "HTTP 500",
      known: true,
    }));
    expect(failingLine(many)).toMatch(/Thing 4 \(HTTP 500\) and 2 more\.$/);
    // For the member too.
    expect(ownLine(own({ failing: many })!)).toMatch(/Thing 4 and 2 more\.$/);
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
    const line = (hours: number | null) =>
      takesLine({ org: "00D1", hours }, "00D1");
    expect(line(3.2)).toBe(
      "Checking who can see what takes about 3 hours with these objects.",
    );
    expect(line(1.2)).toBe(
      "Checking who can see what takes about 1 hour with these objects.",
    );
    expect(line(0.2)).toBe(
      "Checking who can see what takes less than an hour with these objects.",
    );
    expect(line(null)).toBeUndefined();
    // Of no objects.
    expect(line(0)).toBeUndefined();
  });

  it("says it only of the org it was saved for", () => {
    const saved = { org: "00D1", hours: 3.2 };
    expect(takesLine(saved, "00D1")).toBeDefined();
    expect(takesLine(saved, "00D2")).toBeUndefined();
    expect(takesLine(undefined, "00D1")).toBeUndefined();
  });

  it("says why the usual objects were not chosen until some are, and of that org", () => {
    const refused = { org: "00D1", refused: "Too many." };
    const view = (org: string, chosen: boolean) => ({
      org,
      objects: [{ chosen: false }, { chosen }],
    });
    expect(defaultsRefused(refused, view("00D1", false))).toBe("Too many.");
    expect(defaultsRefused(refused, view("00D1", true))).toBeUndefined();
    expect(defaultsRefused(refused, view("00D2", false))).toBeUndefined();
    expect(defaultsRefused(undefined, view("00D1", false))).toBeUndefined();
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
    expect(refusalLine("changed", [])).toBe(
      "Someone else changed what is mirrored meanwhile. Check it as it is now, and save again.",
    );
    expect(defaultsLine(refusalLine("tooLong", [], 15))).toBe(
      "The usual objects were not chosen for you, so nothing is mirrored yet. These objects would take about 15 hours to check each time. Pick fewer: the limit is 12.",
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

// What the card asks before it sends a choice, and what it sends.
describe("a change of the choice", () => {
  const acme = { id: "00D1", name: "Acme", sandbox: false, members: 2 };
  const copy = { id: "00D2", name: "Acme", sandbox: true, members: 1 };
  const orgs = [acme, copy];

  it("of the org asks before another's records go, and not for the first", () => {
    expect(orgChange({ org: null, orgs }, undefined)).toBeUndefined();
    expect(orgChange({ org: "00D1", orgs }, "00D1")).toBeUndefined();
    expect(orgChange({ org: null, orgs }, "00D2")).toEqual({
      next: copy,
      asks: false,
      send: { id: "00D2", replaces: null },
    });
    expect(orgChange({ org: "00D1", orgs }, "00D2")).toEqual({
      next: copy,
      asks: true,
      send: { id: "00D2", replaces: "00D1" },
    });
    // Its last connection went since.
    expect(orgChange({ org: "00D1", orgs: [acme] }, "00D2")).toBeUndefined();
  });

  const object = (name: string, chosen: boolean) => ({
    ...{ name, label: `The ${name}`, custom: false, standard: false },
    chosen,
  });
  const view = {
    org: "00D1",
    objects: [
      object("Case", true),
      object("Lead", true),
      object("Asset", false),
    ],
  };

  it("of objects asks when some go, and names the org and all that go", () => {
    const { asks, removed, isChanged, send } = objectsChange(view, {
      org: "00D1",
      on: { Lead: false, Asset: true },
    });
    expect(asks).toBe(true);
    expect(isChanged).toBe(true);
    expect(removed.map((o) => o.label)).toEqual(["The Lead"]);
    expect(send).toEqual({
      mirrored: "00D1",
      objects: ["Case", "Asset"],
      removes: ["Lead"],
    });
  });

  it("of objects does not ask when some are only added", () => {
    const change = objectsChange(view, { org: "00D1", on: { Asset: true } });
    expect(change).toMatchObject({ asks: false, isChanged: true });
    expect(change.send).toEqual({
      mirrored: "00D1",
      objects: ["Case", "Lead", "Asset"],
      removes: [],
    });
  });

  it("of objects is none when a box is ticked back, or was for another org", () => {
    for (const begun of [
      undefined,
      { org: "00D1", on: { Lead: true, Asset: false } },
      { org: "00D2", on: { Lead: false, Asset: true } },
    ]) {
      expect(objectsChange(view, begun)).toMatchObject({
        asks: false,
        isChanged: false,
        send: { objects: ["Case", "Lead"], removes: [] },
      });
    }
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
// Acme's, and the org's that the member's own connection is to.
const ORG_ID = "00D000000000001EAA";
const ELSEWHERE = "00D000000000009AAA";

// The server functions' bodies, over the connector's own Durable Objects.
// Only requests to Salesforce are answered here, by the package's fake.
describe("the Salesforce connector's server functions", () => {
  beforeEach(() => void vi.spyOn(console, "error").mockReturnValue());
  afterEach(() => void vi.restoreAllMocks());

  let groups = 0;
  async function setup({
    running = true,
    session = true,
    mine = [] as object[],
    broken = undefined as string | undefined,
  } = {}) {
    const org = `did:plc:salesforce${++groups}` as DidString;
    if (running) {
      if (session) await storeConnectorSession("salesforce", org);
      await salesforce.registryOf(env as Env).addGroup(org);
    }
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
        ...(broken && {
          [broken]: {
            idFromName: () => {
              throw new Error("secret of the object's storage");
            },
          },
        }),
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
    const elsewhere = ELSEWHERE;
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
  async function chosen(
    opts?: Parameters<typeof setup>[0],
    more: string[] = [],
  ) {
    const s = await setup(opts);
    await s.store.setOrg(s.sf.org.id);
    await s.store.setObjects(["Account", "Case", ...more]);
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
      { did: ADMIN, user: "Ada Admin", label: "Waiting", failing: null },
      {
        did: MEMBER,
        user: "Mel Member",
        label: "Another organization",
        failing: null,
      },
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
    expect(view.isLoading).toBe(true);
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

  it("show an admin whose connection can't read an object, and each member their own", async () => {
    const { org, sf, store, value } = await chosen({}, ["Invoice__c"]);
    const links = [ADMIN, MEMBER].map((member) => ({
      id: `acme-${member}`,
      member,
      account: member,
    }));
    await store.syncLinks(links);
    const slots = (await store.connections()).map((c) => c.slot);
    for (const [i, slot] of slots.entries()) {
      await store.learned(slot, {
        org: sf.org.id,
        user: `00500000000000${i}AAA`,
      });
    }
    const [admins, members] = slots as [number, number];
    await store.startRound();
    await store.failListing(admins, "Account", "QUERY_TIMEOUT");
    // Salesforce shows each of them one object, as far as we know.
    const view = { hash: "h", fields: ["Id"], dropped: [] };
    await store.setView(admins, "Account", view, {
      name: "Account",
      fields: [],
    } as never);
    await store.setView(members, "Case", view, {
      name: "Case",
      fields: [],
    } as never);
    await store.failListing(members, "Case", "INVALID_FIELD");
    await store.failListing(members, "Invoice__c", "salesforce: HTTP 503 x");
    const { admin, own } = await value(salesforceView(ADMIN, org));
    expect(admin?.members.map((m) => m.failing)).toEqual([
      "Can't be read with it now: Account (QUERY_TIMEOUT).",
      "Can't be read with it now: Case (INVALID_FIELD), Invoice (HTTP 503).",
    ]);
    expect(own).toEqual({ state: "waiting", failing: ["Account"] });
    const mine = await value(salesforceView(MEMBER, org));
    expect(mine.own).toEqual({
      state: "waiting",
      failing: ["Case"],
      failsOthers: true,
    });
    // One whose object Salesforce may hide from them has no name here.
    for (const secret of ["Account", "Invoice", "503", "INVALID_FIELD"]) {
      expect(JSON.stringify(mine)).not.toContain(secret);
    }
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

  it("show it as not running without its session, though it once started", async () => {
    const { org, value } = await setup({ session: false });
    const view = await value(salesforceView(ADMIN, org));
    expect(view).toMatchObject({
      connected: false,
      own: null,
      admin: null,
      error: null,
    });
  });

  it("refuse who may not configure connectors, changing nothing", async () => {
    const { org, sf, store, elsewhere, sent, failure } = await chosen();
    for (const effect of [
      chooseSalesforceOrg(MEMBER, org, elsewhere, sf.org.id),
      chooseSalesforceObjects(MEMBER, org, ORG_ID, [], ["Account", "Case"]),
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
      chooseSalesforceObjects(ADMIN, org, ORG_ID, [], [...DEFAULT_OBJECTS]),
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
    // At once, as the last org's readers are to go, and for the objects.
    expect(sent).toEqual([{ t: "tick" }, { t: "tick" }]);
  });

  it("start with the default objects, once they are counted", async () => {
    const { org, sf, store, value, requests } = await setup();
    expect(sf.org.id).toBe(ORG_ID);
    expect(
      await value(chooseSalesforceOrg(ADMIN, org, sf.org.id, null)),
    ).toEqual({ refused: null });
    expect(requests()).toBeGreaterThan(0);
    expect(await store.objects()).toEqual([...DEFAULT_OBJECTS]);
  });

  it("mirror nothing while the default objects take too long, and say why", async () => {
    const { org, sf, store, value } = await setup();
    sf.usage.limit = 10;
    const { refused } = await value(
      chooseSalesforceOrg(ADMIN, org, sf.org.id, null),
    );
    expect(refused).toMatch(
      /^The usual objects were not chosen for you, so nothing is mirrored yet\. These objects would take about \d+ hours/,
    );
    expect(await store.org()).toBe(sf.org.id);
    expect(await store.objects()).toEqual([]);
    // They are offered, and not ticked; and some of them can be saved.
    const { admin } = await value(salesforceView(ADMIN, org));
    expect(admin?.objects.map((o) => o.name).sort()).toEqual(
      [...DEFAULT_OBJECTS].sort(),
    );
    expect(admin?.objects.filter((o) => o.chosen)).toEqual([]);
    expect(admin?.progress[0]).toMatch(/^Nothing is mirrored until/);
    sf.usage.limit = 100_000;
    await value(chooseSalesforceObjects(ADMIN, org, ORG_ID, ["Account"], []));
    expect(await store.objects()).toEqual(["Account"]);
  });

  it("mirror nothing when the default objects cannot be counted, or the request dies", async () => {
    const { org, sf, store, value } = await setup();
    sf.failNext("admin@acme.example", /composite/, 500, "SECRET");
    const { refused } = await value(
      chooseSalesforceOrg(ADMIN, org, sf.org.id, null),
    );
    expect(refused).toBe(
      "The usual objects were not chosen for you, so nothing is mirrored yet. The records could not be counted now. Try again later.",
    );
    expect(await store.objects()).toEqual([]);
    // As after a request that died: the org is picked, and the admin goes on.
    await value(chooseSalesforceObjects(ADMIN, org, ORG_ID, ["Account"], []));
    expect(await store.objects()).toEqual(["Account"]);
  });

  it("pick one org when two admins pick at once", async () => {
    const { org, sf, store, elsewhere, value } = await setup();
    const results = await Promise.allSettled(
      [sf.org.id, elsewhere].map((id) =>
        value(chooseSalesforceOrg(ADMIN, org, id, null)),
      ),
    );
    const saved = results.flatMap((r, i) =>
      r.status === "fulfilled" ? [[sf.org.id, elsewhere][i]] : [],
    );
    expect(saved).toEqual([await store.org()]);
  });

  /** Runs once, while the first records are counted. */
  function whileCounting(sf: FakeSalesforce, run: () => Promise<unknown>) {
    const source = sf.source.bind(sf);
    let isDone = false;
    vi.spyOn(sf, "source").mockImplementation((who) => {
      const send = source(who);
      return async (path, init) => {
        if (!isDone && /composite/.test(path)) {
          isDone = true;
          await run();
        }
        return send(path, init);
      };
    });
  }
  const CHANGED = refusalLine("changed", []);

  it("do not undo what another admin saves while records are counted", async () => {
    const { org, sf, store, value, failure } = await chosen();
    whileCounting(sf, () =>
      value(
        chooseSalesforceObjects(
          ADMIN,
          org,
          ORG_ID,
          ["Account", "Case", "Asset"],
          [],
        ),
      ),
    );
    const err = await failure(
      chooseSalesforceObjects(
        ADMIN,
        org,
        ORG_ID,
        ["Account", "Case", "Lead"],
        [],
      ),
    );
    expect(err?.message).toBe(CHANGED);
    expect(await store.objects()).toEqual(["Account", "Case", "Asset"]);
  });

  it("do not save a choice for an org picked while records are counted", async () => {
    const { org, sf, store, elsewhere, value, failure } = await chosen();
    whileCounting(sf, () =>
      value(chooseSalesforceOrg(ADMIN, org, elsewhere, sf.org.id)),
    );
    const err = await failure(
      chooseSalesforceObjects(
        ADMIN,
        org,
        ORG_ID,
        ["Account", "Lead"],
        ["Case"],
      ),
    );
    expect(err).toBeInstanceOf(BadRequest);
    expect(await store.org()).toBe(elsewhere);
    // What the new org starts with.
    expect(await store.objects()).toEqual([...DEFAULT_OBJECTS]);
  });

  it("do not take objects from an org that the page does not show", async () => {
    const { org, store, elsewhere, failure } = await chosen();
    await store.setOrg(elsewhere);
    await store.setObjects(["Account", "Case"]);
    const err = await failure(
      chooseSalesforceObjects(ADMIN, org, ORG_ID, ["Account"], ["Case"]),
    );
    expect(err?.message).toBe(CHANGED);
    expect(await store.objects()).toEqual(["Account", "Case"]);
  });

  it.each(["SALESFORCE_CONNECTOR", "SALESFORCE_CONNECTOR_REGISTRY"])(
    "show the page though the connector's %s fails, and not why",
    async (broken) => {
      const { org, value } = await setup({ broken });
      for (const did of [MEMBER, ADMIN]) {
        const view = await value(salesforceView(did, org));
        expect(view.error).toBe(
          "Habitat can't tell now how the Salesforce connector is doing. Reload the page in a while.",
        );
        expect(view.available).toBe(true);
        expect(JSON.stringify(view)).not.toContain("secret");
      }
    },
  );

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
      chooseSalesforceObjects(
        ADMIN,
        org,
        ORG_ID,
        ["Account", "Case", "Lead"],
        [],
      ),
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
      chooseSalesforceObjects(
        ADMIN,
        org,
        ORG_ID,
        ["Account", "Case", "Lead"],
        [],
      ),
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
        chooseSalesforceObjects(
          ADMIN,
          org,
          ORG_ID,
          ["Account", "Case", name],
          [],
        ),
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
      chooseSalesforceObjects(
        ADMIN,
        org,
        ORG_ID,
        ["Account", "Case", "Lead"],
        [],
      ),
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
      chooseSalesforceObjects(ADMIN, org, ORG_ID, ["Account"], []),
    );
    expect(err).toBeInstanceOf(BadRequest);
    expect(await store.objects()).toEqual(["Account", "Case"]);
    // Nothing was counted.
    expect(
      await value(
        chooseSalesforceObjects(ADMIN, org, ORG_ID, ["Account"], ["Case"]),
      ),
    ).toEqual({ hours: null });
    expect(await store.objects()).toEqual(["Account"]);
    expect(requests()).toBe(0);
  });

  it("need an org before objects are chosen", async () => {
    const { org, failure } = await setup();
    const err = await failure(
      chooseSalesforceObjects(ADMIN, org, ORG_ID, [...DEFAULT_OBJECTS], []),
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
    expect(waits).toContain("authorize Salesforce again");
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
