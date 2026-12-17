import { env } from "cloudflare:test";
import { runInDurableObject } from "cloudflare:test";
import { beforeEach, describe, expect, it } from "vitest";
import {
  deleteOrgIndex,
  getDb,
  upsertDoc,
  upsertDocAccess,
  upsertDocOrgAccess,
} from "../src/db";

const ORG = "did:web:a_b.example";
// Would match ORG's prefix if _ were read as a LIKE wildcard.
const LOOKALIKE = "did:web:aXb.example";

const space = (org: string, key: string) =>
  `at:space/${org}/network.habitat.docs/${key}`;
const legacySpace = (org: string, key: string) =>
  `at://${org}/space/network.habitat.docs/${key}`;

async function addDoc(spaceUri: string, ownerDid: string) {
  const db = getDb(env);
  await upsertDoc(db, { spaceUri, docId: spaceUri, ownerDid, title: "T" });
  await upsertDocAccess(db, {
    uri: `${spaceUri}/${ownerDid}/network.habitat.relationship.userRelation/x`,
    spaceUri,
    subjectDid: "did:web:alice.example",
    access: ["read", "create", "update", "delete", "manage:update"],
  });
  await upsertDocOrgAccess(db, {
    uri: `${spaceUri}/${ownerDid}/network.habitat.relationship.spaceRelation/x`,
    spaceUri,
    orgDid: ownerDid,
    access: ["read"],
  });
}

const spaceUris = async (table: string) =>
  (
    await env.DB.prepare(`SELECT space_uri FROM ${table} ORDER BY 1`).all<{
      space_uri: string;
    }>()
  ).results.map((r) => r.space_uri);

beforeEach(async () => {
  await env.DB.exec("DELETE FROM docs");
  await env.DB.exec("DELETE FROM doc_access");
  await env.DB.exec("DELETE FROM doc_org_access");
});

describe("deleteOrgIndex", () => {
  it("deletes the org's rows in either URI form and leaves other orgs'", async () => {
    await addDoc(space(ORG, "one"), ORG);
    await addDoc(legacySpace(ORG, "two"), ORG);
    await addDoc(space(LOOKALIKE, "three"), LOOKALIKE);

    await deleteOrgIndex(getDb(env), ORG);

    const kept = [space(LOOKALIKE, "three")];
    expect(await spaceUris("docs")).toEqual(kept);
    expect(await spaceUris("doc_access")).toEqual(kept);
    expect(await spaceUris("doc_org_access")).toEqual(kept);
  });
});

describe("GroupHost.reset", () => {
  it("clears the saved cursor, so the stream replays from 0", async () => {
    const stub = env.GROUP_HOST.get(env.GROUP_HOST.idFromName(ORG));
    await runInDurableObject(stub, (_host, state) =>
      state.storage.put("cursor", 42),
    );
    expect(await stub.cursor()).toBe(42);

    await stub.reset();

    expect(await stub.cursor()).toBeUndefined();
    expect(await stub.isRunning()).toBe(false);
  });
});
