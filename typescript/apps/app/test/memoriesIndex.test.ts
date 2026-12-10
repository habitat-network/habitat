import { env } from "cloudflare:test";
import { beforeEach, describe, expect, it } from "vitest";
import {
  deleteOrgIndex,
  getDb,
  memoriesFor,
  memoryAudiences,
  selfSpaceUri,
  upsertMemory,
  upsertMemoryAccess,
} from "@/db";

const ORG = "did:web:org.example";
const OTHER_ORG = "did:web:other.example";
const ALICE = "did:web:alice.example";
const BOB = "did:web:bob.example";
const CAROL = "did:web:carol.example";
const TYPE = "network.habitat.memory.space";
const NOTE = "network.habitat.memory.note";
const RELATION = "network.habitat.relationship.userRelation";

const spaceOf = (org: string, key: string) => `at:space/${org}/${TYPE}/${key}`;

async function addMemory(
  org: string,
  spaceUri: string,
  rkey: string,
  createdAt: number,
) {
  const uri = `${spaceUri}/${ALICE}/${NOTE}/${rkey}`;
  await upsertMemory(getDb(env), {
    uri,
    spaceUri,
    orgDid: org,
    authorDid: ALICE,
    title: null,
    content: `memory ${rkey}`,
    client: null,
    createdAt,
  });
  return uri;
}

async function addAccess(
  spaceUri: string,
  subjectDid: string,
  relation: string,
) {
  await upsertMemoryAccess(getDb(env), {
    uri: `${spaceUri}/${ORG}/${RELATION}/${subjectDid}`,
    spaceUri,
    subjectDid,
    relation,
  });
}

const uris = (rows: { uri: string }[]) => rows.map((r) => r.uri);

beforeEach(async () => {
  await env.DB.exec("DELETE FROM memories");
  await env.DB.exec("DELETE FROM memory_access");
});

describe("memoriesFor", () => {
  const db = getDb(env);

  it("lists the org's self-space memories to any viewer, newest first", async () => {
    const older = await addMemory(ORG, selfSpaceUri(ORG), "3ka", 1);
    const newer = await addMemory(ORG, selfSpaceUri(ORG), "3kb", 2);

    expect(uris(await memoriesFor(db, BOB, ORG))).toEqual([newer, older]);
  });

  it("lists a private memory to a viewer with an access row only", async () => {
    const space = spaceOf(ORG, "3kpriv");
    const uri = await addMemory(ORG, space, "3kc", 1);
    await addAccess(space, ALICE, "manager");
    await addAccess(space, BOB, "reader");

    expect(uris(await memoriesFor(db, ALICE, ORG))).toEqual([uri]);
    expect(uris(await memoriesFor(db, BOB, ORG))).toEqual([uri]);
    expect(await memoriesFor(db, CAROL, ORG)).toEqual([]);
  });

  it("never lists another org's memories", async () => {
    await addMemory(OTHER_ORG, selfSpaceUri(OTHER_ORG), "3kd", 1);
    const space = spaceOf(OTHER_ORG, "3kpriv");
    await addMemory(OTHER_ORG, space, "3ke", 2);
    await addAccess(space, BOB, "reader");

    expect(await memoriesFor(db, BOB, ORG)).toEqual([]);
  });

  it("returns the memory's fields", async () => {
    const uri = await addMemory(ORG, selfSpaceUri(ORG), "3kf", 5);

    expect(await memoriesFor(db, BOB, ORG)).toEqual([
      {
        uri,
        spaceUri: selfSpaceUri(ORG),
        orgDid: ORG,
        authorDid: ALICE,
        title: null,
        content: "memory 3kf",
        client: null,
        createdAt: 5,
      },
    ]);
  });
});

describe("memoryAudiences", () => {
  it("names each space's audience", async () => {
    const priv = spaceOf(ORG, "3kpriv");
    const shared = spaceOf(ORG, "3kshared");
    await addAccess(priv, ALICE, "manager");
    await addAccess(shared, ALICE, "manager");
    await addAccess(shared, BOB, "reader");

    const audiences = await memoryAudiences(getDb(env), [
      selfSpaceUri(ORG),
      priv,
      shared,
    ]);

    expect(audiences).toEqual(
      new Map([
        [selfSpaceUri(ORG), { kind: "everyone" }],
        [priv, { kind: "private" }],
        [shared, { kind: "members", count: 2 }],
      ]),
    );
  });

  it("answers for more spaces than D1 binds in one query", async () => {
    const spaces = Array.from({ length: 150 }, (_, i) => spaceOf(ORG, `k${i}`));
    const last = spaces[149] ?? "";
    await addAccess(last, ALICE, "manager");
    await addAccess(last, BOB, "reader");

    const audiences = await memoryAudiences(getDb(env), spaces);

    expect(audiences.size).toBe(150);
    expect(audiences.get(last)).toEqual({ kind: "members", count: 2 });
  });

  it("returns an empty map for no spaces", async () => {
    expect(await memoryAudiences(getDb(env), [])).toEqual(new Map());
  });
});

describe("deleteOrgIndex", () => {
  it("clears the org's memories and grants and leaves other orgs'", async () => {
    const space = spaceOf(ORG, "3kpriv");
    const otherSpace = spaceOf(OTHER_ORG, "3kpriv");
    await addMemory(ORG, space, "3kg", 1);
    await addAccess(space, BOB, "reader");
    await addMemory(OTHER_ORG, otherSpace, "3kh", 1);
    await addAccess(otherSpace, BOB, "reader");

    await deleteOrgIndex(getDb(env), ORG);

    const spaces = async (table: string) =>
      (
        await env.DB.prepare(`SELECT space_uri FROM ${table}`).all<{
          space_uri: string;
        }>()
      ).results.map((r) => r.space_uri);
    expect(await spaces("memories")).toEqual([otherSpace]);
    expect(await spaces("memory_access")).toEqual([otherSpace]);
  });
});
