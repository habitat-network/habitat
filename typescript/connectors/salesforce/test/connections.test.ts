import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  MEMBER_EMAIL_COLLECTION,
  METADATA_SPACE_TYPE,
  PearError,
} from "@habitat-network/connector-sdk";

import { refreshConnections } from "../src/connections.ts";
import { identitiesSet } from "../src/handlers.ts";
import { FakeSalesforce } from "../src/testing/fake-salesforce.ts";
import { Bed, Crash, did, GROUP } from "./bed.ts";

const OPP = "Opportunity";
const NS = "network.habitat.connector.salesforce";
const MINUTE = 60_000;

beforeEach(() => void vi.spyOn(console, "warn").mockImplementation(() => {}));
afterEach(() => void vi.restoreAllMocks());

function setup(...shared: string[]) {
  const bed = new Bed();
  bed.users("anna", "ben", "cat");
  bed.store.setObjects([OPP]);
  bed.shared(...shared);
  return bed;
}

const refresh = (bed: Bed, more = {}) => refreshConnections(bed.run(more), bed.sources);
/** What was asked of Salesforce since this was last called. */
function asked(bed: Bed): string[] {
  const all = bed.sf.requests.map((r) => r.soql[0] ?? r.path.split("/").at(-1)!);
  bed.sf.requests.length = 0;
  return all;
}
const ORG_NAME = "SELECT Name, IsSandbox FROM Organization";
describe("whose a connection is", () => {
  it("is asked once, and nothing when nothing changed", async () => {
    const bed = setup("anna", "ben");
    await refresh(bed);
    expect(asked(bed)).toEqual(["userinfo", ORG_NAME, "userinfo", ORG_NAME]);
    expect(bed.store.connections()).toMatchObject([
      { member: did("anna"), user: bed.user("anna"), org: bed.sf.org.id, counts: true },
      { member: did("ben"), user: bed.user("ben"), counts: true },
    ]);
    expect(bed.store.progress.orgNames()).toEqual([bed.sf.org]);
    await refresh(bed);
    expect(asked(bed)).toEqual([]);
    bed.shared("anna", "ben", "cat");
    await refresh(bed);
    expect(asked(bed)).toEqual(["userinfo", ORG_NAME]);
  });

  it("is asked again when its account is another, and what it listed counts no more", async () => {
    const bed = setup("anna", "ben");
    const id = bed.record(OPP, { Amount: 1 }, "anna");
    await bed.round();
    expect(bed.reads("anna", id)).toHaveLength(1);
    bed.signedInAs.set("anna", "cat");
    asked(bed);
    await refresh(bed);
    await bed.drain();
    expect(asked(bed)).toEqual(["userinfo", ORG_NAME]);
    expect(bed.reads("anna", id)).toEqual([]);
    expect(bed.slotOf("anna")).toBe(2);
    await bed.settle();
    expect(bed.reads("anna", id)).toEqual([]);
  });

  it("reads nothing under another account though Salesforce cannot say whose it is", async () => {
    const bed = setup("anna");
    const id = bed.record(OPP, { Amount: 1 }, "anna");
    await bed.round();
    bed.signedInAs.set("anna", "cat");
    bed.sf.failNext(bed.user("cat"), "userinfo", 500);
    await refresh(bed);
    await bed.drain();
    expect(bed.reads("anna", id)).toEqual([]);
    expect(bed.store.connections()[0]!.error).toBe("salesforce: HTTP 500 UNKNOWN_EXCEPTION: a fault");
    bed.clock += 15 * MINUTE;
    await refresh(bed);
    expect(bed.store.connections()[0]).toMatchObject({ user: bed.user("cat") });
    expect(bed.store.connections()[0]!.error).toBeUndefined();
  });

  it("does not keep the others from being asked when it cannot be used", async () => {
    const bed = setup("anna", "ben");
    bed.signedOut.add("anna");
    await refresh(bed);
    expect(bed.store.connections()).toMatchObject([
      { member: did("anna"), error: "not active", counts: false },
      { member: did("ben"), counts: true },
    ]);
  });

  it("is asked only while there are calls and time", async () => {
    const bed = setup("anna", "ben");
    let calls = 2;
    await refresh(bed, { more: () => calls-- > 0 });
    expect(asked(bed)).toEqual(["userinfo", ORG_NAME]);
    await refresh(bed, { until: bed.clock });
    expect(asked(bed)).toEqual([]);
    await refresh(bed);
    expect(asked(bed)).toEqual(["userinfo", ORG_NAME]);
  });

  it("is known though the org's name is not, which is asked again until it is", async () => {
    const bed = setup("anna");
    bed.sf.failNext(bed.user("anna"), "/query", 500);
    await refresh(bed);
    expect(bed.store.connections()).toMatchObject([{ counts: true }]);
    asked(bed);
    await refresh(bed);
    expect(asked(bed)).toEqual([ORG_NAME]);
    expect(bed.store.progress.orgNames()).toHaveLength(1);
  });
});

describe("which connections count", () => {
  it("ignores a connection to another org", async () => {
    const bed = setup("anna", "ben");
    const other = new FakeSalesforce({ org: { id: "00D000000000009AAA", name: "Other" } });
    other.addUser({ name: "ben", email: "ben@example.com" });
    bed.elsewhere.set("ben", other);
    const id = bed.record(OPP, { Amount: 1 }, "anna", "ben");
    await bed.round();
    expect([bed.reads("anna", id).length, bed.reads("ben", id).length]).toEqual([1, 0]);
    expect(other.requests.map((r) => r.path.split("/").at(-1))).toEqual(["userinfo", "query"]);
    expect(bed.store.connections().map((c) => c.counts)).toEqual([true, false]);
    expect(bed.store.progress.orgNames().map((o) => o.name).sort()).toEqual(["Fake Org", "Other"]);
  });

  it("syncs nothing until an org is chosen", async () => {
    const bed = setup("anna");
    const id = bed.record(OPP, { Amount: 1 }, "anna");
    bed.store.setOrg(null);
    await bed.round();
    expect(asked(bed)).toEqual(["userinfo", ORG_NAME]);
    expect(bed.h.pear.spaces.size).toBe(0);
    bed.store.setOrg(bed.sf.org.id);
    bed.store.setObjects([OPP]);
    await bed.settle();
    expect(bed.reads("anna", id)).toHaveLength(1);
  });

  it("leaves out those that are no member's, or that may not be used", async () => {
    const bed = setup("anna");
    const [own] = await bed.sources.connections();
    const member = undefined;
    bed.sources.connections = async () => [
      { ...own!, id: "org", member },
      { ...own!, id: "verify", actions: ["verify"] },
      { ...own!, id: "out", status: "expired" },
      { ...own!, id: "other", provider: "notion.com" },
      own!,
    ];
    await refresh(bed);
    expect(bed.store.connections().map((c) => c.id)).toEqual(["c-anna"]);
  });

  it("changes nothing when pear says NotAuthorized, and stops the clock", async () => {
    const bed = setup("anna");
    const id = bed.record(OPP, { Amount: 1 }, "anna");
    await bed.round();
    bed.refusal = new PearError(403, "NotAuthorized");
    await expect(refresh(bed)).rejects.toThrow("NotAuthorized");
    expect(bed.store.progress.paused()).toEqual(["notAuthorized"]);
    expect(bed.reads("anna", id)).toHaveLength(1);
    bed.refusal = undefined;
    await refresh(bed);
    expect(bed.store.progress.paused()).toEqual([]);
  });
});

describe("links of users to members", () => {
  const uri = `at:space/${GROUP}/${NS}.identities/self`;
  /** By Salesforce user name. */
  const links = (bed: Bed) => {
    const all = bed.h.state.identities();
    return Object.fromEntries(
      [...bed.sf.users.values()].flatMap((u) => (all[u.id] ? [[u.name, all[u.id]]] : [])),
    );
  };
  /** These are members of the group, with an email. */
  const members = async (bed: Bed, ...names: string[]) => {
    const emails = await bed.h.pear.createClosedSpace(METADATA_SPACE_TYPE, "self");
    const records = names.map((name) => ({
      collection: MEMBER_EMAIL_COLLECTION,
      rkey: did(name),
      value: { email: `${name}@example.com` },
    }));
    await bed.h.pear.putRecords(emails, records);
  };

  it("links each connection's Salesforce user to its member, and others by email", async () => {
    const bed = setup("anna");
    // Anna signed in to Salesforce with another email.
    bed.signedInAs.set("anna", "cat");
    bed.store.setObjects([OPP, "User"]);
    await members(bed, "ben");
    await bed.round();
    expect(links(bed)).toEqual({ cat: did("anna"), ben: did("ben") });
    expect(bed.h.pear.records(uri, `${NS}.identity`).size).toBe(2);
    expect(bed.h.failures).toEqual([]);
  });

  it("lets an admin's link win over both", async () => {
    const bed = setup("anna");
    bed.store.setObjects([OPP, "User"]);
    await members(bed, "ben");
    const map = { [bed.user("anna")]: did("cat"), [bed.user("ben")]: did("cat") };
    for (const { lane, body } of identitiesSet(map)) bed.h.enqueue(lane, body);
    await bed.h.drain();
    await bed.round();
    expect(links(bed)).toEqual({ anna: did("cat"), ben: did("cat") });
  });

  it("is made for a member who shares later, and published after a crash too", async () => {
    const bed = setup("anna");
    await refresh(bed);
    await bed.drain();
    bed.shared("anna", "ben");
    // The link is stored, and its message is lost.
    const run = bed.run();
    const enqueue = async () => Promise.reject(new Crash("lost"));
    await expect(
      refreshConnections({ ...run, ctx: { ...run.ctx, enqueue } }, bed.sources),
    ).rejects.toThrow(Crash);
    await refresh(bed);
    await bed.drain();
    expect(bed.h.pear.records(uri, `${NS}.identity`).size).toBe(2);
    bed.h.sent.length = 0;
    await refresh(bed);
    expect(bed.h.sent).toEqual([]);
  });

  it("reads each user's email once, and again when they are edited", async () => {
    const bed = setup("anna");
    bed.store.setObjects(["User"]);
    await bed.round();
    const fetches = () =>
      bed.sf.requests
        .splice(0)
        .filter((r) => JSON.stringify(r.body ?? "").includes('"IsActive"') && !r.soql.length)
        .map((r) => JSON.stringify(r.body).match(/"ids":\[(.*?)\]/)![1]!.split(",").length);
    expect(bed.store.progress.people()).toHaveLength(3);
    fetches();
    await bed.round();
    expect(fetches()).toEqual([]);
    bed.sf.edit(bed.user("ben"), { Email: "new@example.com", IsActive: false });
    await bed.round();
    await bed.ask("User");
    await bed.settle();
    await bed.round();
    expect(bed.store.progress.people().map((p) => p.email)).toEqual([
      "anna@example.com",
      "cat@example.com",
    ]);
  });
});
