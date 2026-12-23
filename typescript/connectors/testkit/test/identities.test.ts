// The SDK's identities module against the fake pear. Lives here, not in the
// SDK, because the testkit depends on the SDK.

import { describe, expect, it } from "vitest";

import {
  IDENTITIES_ACCESS_KEY,
  MEMBER_EMAIL_COLLECTION,
  MEMBERSHIP_COLLECTION,
  MEMBERS_SPACE_TYPE,
  METADATA_SPACE_TYPE,
  createIdentities,
  recordKey,
  type Connector,
  type Did,
  type GroupContext,
  type SourceUser,
} from "@habitat-network/connector-sdk";

import { Harness } from "../src/index.ts";

const GROUP: Did = "did:plc:testgroup";
const ALICE: Did = "did:plc:alice";
const BOB: Did = "did:plc:bob";
const CAROL: Did = "did:plc:carol";
const SPACE_TYPE = "network.habitat.connector.toy.identities";
const COLLECTION = "network.habitat.connector.toy.identity";

type Body = { t: string; [k: string]: unknown };

/** A connector that is only its identities, with its source users and restage calls in view. */
function toy(opts: { users?: SourceUser[] } = {}) {
  const restaged: string[][] = [];
  let userReads = 0;
  const identities = createIdentities({
    spaceType: SPACE_TYPE,
    collection: COLLECTION,
    users: opts.users
      ? async () => {
          userReads++;
          return opts.users!;
        }
      : undefined,
    restage: async (_ctx: GroupContext<"access">, changed: string[]) => {
      restaged.push([...changed].sort());
    },
  });
  const connector: Connector<Body> = {
    async handleContent(ctx, body) {
      if (!(await identities.handleContent(ctx, body))) throw new Error(`no handler for ${body.t}`);
    },
    async handleAccess(ctx, body) {
      if (!(await identities.handleAccess(ctx, body))) throw new Error(`no handler for ${body.t}`);
    },
  };
  const h = new Harness<Body>(connector, {
    group: GROUP,
    allowedReaders: () => [ALICE, BOB, CAROL],
  });
  return { h, identities, restaged, userReads: () => userReads };
}

/** Links made earlier, and restaged then: nothing is owed for them. */
function seedLinks(h: Harness<Body>, map: Record<string, Did>) {
  h.state.clearRestage(h.state.setIdentities(map));
}

async function seedMembers(h: Harness<Body>, members: Did[]) {
  const space = await h.pear.createClosedSpace(MEMBERS_SPACE_TYPE, "self");
  await h.pear.putRecords(
    space,
    members.map((did) => ({ collection: MEMBERSHIP_COLLECTION, rkey: did, value: { role: "member" } })),
  );
}

async function seedEmails(h: Harness<Body>, emails: Record<Did, string>) {
  const meta = await h.pear.createClosedSpace(METADATA_SPACE_TYPE, "self");
  await h.pear.putRecords(
    meta,
    Object.entries(emails).map(([did, email]) => ({
      collection: MEMBER_EMAIL_COLLECTION,
      rkey: did,
      value: { $type: MEMBER_EMAIL_COLLECTION, email },
    })),
  );
}

describe("createIdentities", () => {
  it("lives in the group's self space of its type", () => {
    const { identities } = toy();
    expect(identities.space(GROUP)).toBe(`at:space/${GROUP}/${SPACE_TYPE}/self`);
  });

  it("returns false for a body that is not its own", async () => {
    const { h, identities } = toy();
    expect(await identities.handleContent(h.context("content"), { t: "crawl.channels" })).toBe(false);
    expect(await identities.handleAccess(h.context("access"), { t: "channel.apply" })).toBe(false);
    expect(await identities.handleContent(h.context("content"), { t: "identities.set" })).toBe(false);
    expect(await identities.handleAccess(h.context("access"), { t: "identities.publish" })).toBe(false);
    expect(h.pending()).toBe(0);
  });

  it("publish writes one record per mapping, under its record key, and drops the rest", async () => {
    const { h, identities } = toy();
    await h.state.setIdentities({ U1: ALICE, "bob@example.com": BOB });
    await identities.handleContent(h.context("content"), { t: "identities.publish" });
    const space = identities.space(GROUP);
    expect(Object.fromEntries(h.pear.records(space, COLLECTION))).toEqual({
      U1: { $type: COLLECTION, sourceId: "U1", did: ALICE },
      [recordKey("bob@example.com")]: { $type: COLLECTION, sourceId: "bob@example.com", did: BOB },
    });
    expect(h.queues.access.map((m) => m.body)).toEqual([{ t: "identities.access" }]);

    // An escaped key whose mapping stays is kept; one whose mapping went is deleted.
    h.queues.access.length = 0;
    await h.state.setIdentities({ "bob@example.com": BOB });
    await identities.handleContent(h.context("content"), { t: "identities.publish" });
    expect([...h.pear.records(space, COLLECTION).keys()]).toEqual([recordKey("bob@example.com")]);
    expect(h.queues.access.map((m) => m.body)).toEqual([{ t: "identities.access" }]);
    expect(h.violations).toEqual([]);
  });

  it("set restages the changed source IDs and publishes", async () => {
    const { h, identities, restaged } = toy();
    seedLinks(h, { U1: ALICE, U2: BOB });
    const body: Body = { t: "identities.set", map: { U1: ALICE, U2: CAROL, U3: BOB } };
    await identities.handleAccess(h.context("access"), body);
    expect(await h.state.identities()).toEqual({ U1: ALICE, U2: CAROL, U3: BOB });
    expect(restaged).toEqual([["U2", "U3"]]);
    expect(h.queues.content.map((m) => m.body)).toEqual([{ t: "identities.publish" }]);
  });

  it("match links users by email and never replaces an existing link", async () => {
    const { h, identities, restaged } = toy({
      users: [
        { id: "U1", email: "alice@example.com" },
        { id: "U2", email: "Bob@Example.com" },
        { id: "U3", email: "carol@example.com" },
      ],
    });
    seedLinks(h, { U1: CAROL });
    await seedEmails(h, { [ALICE]: "alice@example.com", [BOB]: "bob@example.com" });
    await identities.handleAccess(h.context("access"), { t: "identities.match" });
    expect(await h.state.identities()).toEqual({ U1: CAROL, U2: BOB });
    expect(restaged).toEqual([["U2"]]);
    expect(h.queues.content.map((m) => m.body)).toEqual([{ t: "identities.publish" }]);
  });

  it("match changes nothing when every match is already linked", async () => {
    const { h, identities, restaged } = toy({ users: [{ id: "U1", email: "alice@example.com" }] });
    seedLinks(h, { U1: ALICE });
    await seedEmails(h, { [ALICE]: "alice@example.com" });
    await identities.handleAccess(h.context("access"), { t: "identities.match" });
    expect(restaged).toEqual([]);
    expect(h.pending()).toBe(0);
  });

  it("match does nothing, and reads no source users, when no member has an email", async () => {
    const { h, identities, userReads } = toy({ users: [{ id: "U1", email: "alice@example.com" }] });
    // No metadata space at all.
    expect(await identities.handleAccess(h.context("access"), { t: "identities.match" })).toBe(true);
    // A metadata space whose records have no email.
    const meta = await h.pear.createClosedSpace(METADATA_SPACE_TYPE, "self");
    await h.pear.putRecords(meta, [{ collection: MEMBER_EMAIL_COLLECTION, rkey: ALICE, value: {} }]);
    await identities.handleAccess(h.context("access"), { t: "identities.match" });
    expect(userReads()).toBe(0);
    expect(await h.state.identities()).toEqual({});
    expect(h.pending()).toBe(0);
  });

  it("without users, match is not its own", async () => {
    const { h, identities } = toy();
    expect(await identities.handleAccess(h.context("access"), { t: "identities.match" })).toBe(false);
  });

  it("access gives the identity space every member as reader, guarded by the generation", async () => {
    const { h, identities } = toy();
    await seedMembers(h, [BOB, ALICE]);
    // Before content work made the space: nothing to give readers to.
    await identities.handleAccess(h.context("access"), { t: "identities.access" });
    await identities.handleContent(h.context("content"), { t: "identities.publish" });
    await identities.handleAccess(h.context("access"), { t: "identities.access" });
    const space = identities.space(GROUP);
    expect(h.pear.readers(space)).toEqual([ALICE, BOB]);

    // Members change: the readers follow, under a generation taken for the identities key.
    await seedMembers(h, [CAROL]);
    const ctx = h.context("access");
    const guards: unknown[] = [];
    const setMembers = ctx.pear.setMembers;
    ctx.pear = { ...ctx.pear, setMembers: (s, r, g) => (guards.push(g), setMembers(s, r, g)) };
    await identities.handleAccess(ctx, { t: "identities.access" });
    expect(h.pear.readers(space)).toEqual([ALICE, BOB, CAROL]);
    const gen = await h.state.nextGeneration(IDENTITIES_ACCESS_KEY);
    expect(guards).toEqual([{ key: IDENTITIES_ACCESS_KEY, gen: gen - 1 }]);
    expect(h.violations).toEqual([]);
  });
});
