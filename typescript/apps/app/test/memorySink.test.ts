import { env } from "cloudflare:test";
import type { DidString, SpaceRefString } from "@atproto/syntax";
import { beforeEach, describe, expect, it } from "vitest";
import { getDb } from "@/db";
import { memories, memoryAccess } from "@/db/schema";
import {
  MEMORY_NOTE_COLLECTION,
  MEMORY_SPACE_TYPE,
} from "@/server/memories/sink";
import { delEvent, indexEvents, putEvent, spaceDeletedEvent } from "./events";

const ORG = "did:web:org.example" as DidString;
const ALICE = "did:web:alice.example" as DidString;
const BOB = "did:web:bob.example" as DidString;
const SPACE = `at:space/${ORG}/${MEMORY_SPACE_TYPE}/3kmem` as SpaceRefString;
const OTHER_SPACE =
  `at:space/${ORG}/${MEMORY_SPACE_TYPE}/3kother` as SpaceRefString;
const RELATION = "network.habitat.relationship.userRelation";

const note = (fields: Record<string, unknown> = {}) => ({
  $type: MEMORY_NOTE_COLLECTION,
  content: "The deploy key rotates on Fridays.",
  title: "Deploys",
  createdBy: ALICE,
  createdAt: "2026-12-10T12:00:00.000Z",
  client: "Claude",
  ...fields,
});

const putNote = (
  space: string,
  repo: string,
  rkey: string,
  fields?: Record<string, unknown>,
) => putEvent(space, repo, MEMORY_NOTE_COLLECTION, rkey, note(fields));

const grant = (
  space: string,
  repo: string,
  subject: string,
  relation: string,
) =>
  putEvent(space, repo, RELATION, subject.replaceAll(":", "-"), {
    $type: RELATION,
    subject,
    relation,
  });

describe("memories indexing", () => {
  const db = getDb(env);

  beforeEach(async () => {
    await env.DB.exec("DELETE FROM memories");
    await env.DB.exec("DELETE FROM memory_access");
    await env.DB.exec("DELETE FROM docs");
    await env.DB.exec("DELETE FROM doc_access");
  });

  it("indexes a note with the space authority as its org", async () => {
    await indexEvents(putNote(SPACE, ALICE, "3kn1"));

    expect(await db.select().from(memories)).toEqual([
      {
        uri: `${SPACE}/${ALICE}/${MEMORY_NOTE_COLLECTION}/3kn1`,
        spaceUri: SPACE,
        orgDid: ORG,
        authorDid: ALICE,
        title: "Deploys",
        content: "The deploy key rotates on Fridays.",
        client: "Claude",
        createdAt: Date.parse("2026-12-10T12:00:00.000Z"),
      },
    ]);
  });

  it("replays a note idempotently", async () => {
    await indexEvents(
      putNote(SPACE, ALICE, "3kn1"),
      putNote(SPACE, ALICE, "3kn1"),
    );
    expect(await db.select().from(memories)).toHaveLength(1);
  });

  it("removes a deleted note", async () => {
    await indexEvents(putNote(SPACE, ALICE, "3kn1"));
    await indexEvents(delEvent(SPACE, ALICE, MEMORY_NOTE_COLLECTION, "3kn1"));
    expect(await db.select().from(memories)).toEqual([]);
  });

  it("takes the author from the repo, not createdBy", async () => {
    await indexEvents(putNote(SPACE, BOB, "3kn1", { createdBy: ALICE }));

    const [row] = await db.select().from(memories);
    expect(row?.authorDid).toBe(BOB);
  });

  it("skips a note that doesn't parse", async () => {
    await indexEvents(
      putNote(SPACE, ALICE, "3kn1", { content: 42 }),
      putNote(SPACE, ALICE, "3kn2", { createdBy: "not a did" }),
    );
    expect(await db.select().from(memories)).toEqual([]);
  });

  it("mirrors a userRelation in the authority's repo into memory_access", async () => {
    const put = grant(SPACE, ORG, BOB, "reader");
    await indexEvents(put);

    expect(await db.select().from(memoryAccess)).toEqual([
      {
        subjectDid: BOB,
        spaceUri: SPACE,
        uri: put.kind === "put" ? put.uri : "",
        relation: "reader",
        updatedAt: expect.any(Number),
      },
    ]);

    await indexEvents(delEvent(SPACE, ORG, RELATION, BOB.replaceAll(":", "-")));
    expect(await db.select().from(memoryAccess)).toEqual([]);
  });

  it("ignores a userRelation outside the authority's repo", async () => {
    await indexEvents(grant(SPACE, ALICE, ALICE, "reader"));
    expect(await db.select().from(memoryAccess)).toEqual([]);
  });

  it("skips a userRelation without a subject or relation", async () => {
    await indexEvents(
      putEvent(SPACE, ORG, RELATION, "x", { $type: RELATION, subject: BOB }),
    );
    expect(await db.select().from(memoryAccess)).toEqual([]);
  });

  it("clears a deleted space's notes and grants, and only that space's", async () => {
    await indexEvents(
      putNote(SPACE, ALICE, "3kn1"),
      grant(SPACE, ORG, ALICE, "manager"),
      putNote(OTHER_SPACE, ALICE, "3kn2"),
      grant(OTHER_SPACE, ORG, ALICE, "manager"),
    );

    await indexEvents(spaceDeletedEvent(SPACE));

    const spaces = (rows: { spaceUri: string }[]) =>
      rows.map((r) => r.spaceUri);
    expect(spaces(await db.select().from(memories))).toEqual([OTHER_SPACE]);
    expect(spaces(await db.select().from(memoryAccess))).toEqual([OTHER_SPACE]);
  });

  it("leaves the docs mirror alone for memory spaces", async () => {
    await indexEvents(
      putNote(SPACE, ALICE, "3kn1"),
      grant(SPACE, ORG, ALICE, "manager"),
    );

    expect(
      (
        await env.DB.prepare("SELECT count(*) AS n FROM docs").first<{
          n: number;
        }>()
      )?.n,
    ).toBe(0);
    expect(
      (
        await env.DB.prepare("SELECT count(*) AS n FROM doc_access").first<{
          n: number;
        }>()
      )?.n,
    ).toBe(0);
  });
});
