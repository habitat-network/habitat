import { env } from "cloudflare:workers";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setupServer } from "msw/node";
import { http, HttpResponse } from "msw";
import {
  commentsSpaceUri,
  docSpaceUriForComments,
  ensureCommentsSpace,
  parseCommentRecordUri,
  parseCommentsRecordUri,
  removeComment,
  removeReply,
  writeComment,
  writeReply,
  COMMENT_REPLY_COLLECTION,
} from "../src/server/docs/comments.server";
import { Effect, Layer } from "effect";
import { AppEnv, Database } from "../src/server/effect/services";
import type { AtgrpHosts } from "../src/server/xrpc/atgrpHosts";
import { Xrpc } from "../src/server/xrpc/client";
import { fakeHosts } from "./fakeHosts";

vi.mock("../src/server/oauth", () => import("./fakeOAuth"));

import { env as cfEnv } from "cloudflare:test";
import { commentsForDoc, getDb, repliesForDoc, upsertComment } from "../src/db";

const DOC = "at:space/did:web:alice.example/network.habitat.docs/abc";
const COMMENTS_SPACE =
  "at:space/did:web:alice.example/network.habitat.docs.comments/abc";
const ALICE = "did:web:alice.example";
// Stand-ins for encoded Yjs relative positions — any bytes do.
const ANCHOR_START = new TextEncoder().encode("start-rel-pos");
const ANCHOR_END = new TextEncoder().encode("end-rel-pos");
const BOB = "did:web:bob.example";
const CID = "bafyreie5737gdxlw5i64vzichcalba3z2v5n6icifvx5xytvske7mr3hpm";

// run runs a comment helper against the fake pear, with the test database.
const run = <A, E>(
  effect: Effect.Effect<A, E, Xrpc | AtgrpHosts | AppEnv | Database>,
) =>
  Effect.runPromise(
    effect.pipe(
      Effect.provide(
        Layer.mergeAll(
          Layer.succeed(Database, getDb(cfEnv)),
          Xrpc.layer,
          fakeHosts,
        ).pipe(Layer.provideMerge(Layer.succeed(AppEnv, env))),
      ),
    ),
  );

describe("commentsSpaceUri", () => {
  it("derives the comments space from the doc space: same owner and key, different type", () => {
    expect(commentsSpaceUri(DOC)).toBe(COMMENTS_SPACE);
  });

  it("returns undefined for a malformed docId", () => {
    expect(commentsSpaceUri("not-a-uri")).toBeUndefined();
  });
});

describe("docSpaceUriForComments", () => {
  it("inverts commentsSpaceUri", () => {
    expect(docSpaceUriForComments(COMMENTS_SPACE)).toBe(DOC);
  });

  it("returns undefined for a space that isn't a comments space", () => {
    expect(docSpaceUriForComments(DOC)).toBeUndefined();
  });
});

describe("parseCommentRecordUri / parseCommentsRecordUri", () => {
  it("parses a well-formed root comment record URI", () => {
    expect(
      parseCommentRecordUri(
        `${COMMENTS_SPACE}/${BOB}/network.habitat.docs.comment/3jzfcijpj2z2a`,
      ),
    ).toEqual({
      spaceUri: COMMENTS_SPACE,
      docSpaceUri: DOC,
      repo: BOB,
      rkey: "3jzfcijpj2z2a",
    });
  });

  it("rejects a record in the wrong collection", () => {
    expect(
      parseCommentRecordUri(
        `${COMMENTS_SPACE}/${BOB}/network.habitat.docs.crdt/self`,
      ),
    ).toBeUndefined();
  });

  it("rejects a record whose space isn't a comments space", () => {
    expect(
      parseCommentRecordUri(`${DOC}/${BOB}/network.habitat.docs.comment/1`),
    ).toBeUndefined();
  });

  it("rejects a malformed URI", () => {
    expect(parseCommentRecordUri("not-a-uri")).toBeUndefined();
  });

  it("parseCommentsRecordUri parses a reply record given the reply collection", () => {
    expect(
      parseCommentsRecordUri(
        `${COMMENTS_SPACE}/${BOB}/${COMMENT_REPLY_COLLECTION}/xyz`,
        COMMENT_REPLY_COLLECTION,
      ),
    ).toEqual({
      spaceUri: COMMENTS_SPACE,
      docSpaceUri: DOC,
      repo: BOB,
      rkey: "xyz",
    });
  });

  it("parseCommentsRecordUri rejects a comment record when asked for the reply collection", () => {
    expect(
      parseCommentsRecordUri(
        `${COMMENTS_SPACE}/${BOB}/network.habitat.docs.comment/1`,
        COMMENT_REPLY_COLLECTION,
      ),
    ).toBeUndefined();
  });
});

describe("ensureCommentsSpace", () => {
  const server = setupServer();
  beforeEach(() => server.listen({ onUnhandledRequest: "error" }));
  afterEach(() => {
    server.resetHandlers();
    server.close();
  });

  it("creates the doc's comments space as its owner and wires up the inheritance both ways", async () => {
    const setRelationBodies: unknown[] = [];
    let createBody: unknown;
    server.use(
      http.post(
        "http://pds.test/xrpc/com.atproto.space.createSpace",
        async ({ request }) => {
          createBody = await request.json();
          return HttpResponse.json({ space: COMMENTS_SPACE });
        },
      ),
      http.post(
        "http://pds.test/xrpc/network.habitat.relationship.setSpaceRelation",
        async ({ request }) => {
          setRelationBodies.push(await request.json());
          return HttpResponse.json({ uri: `${COMMENTS_SPACE}/rel` });
        },
      ),
    );
    const result = await run(ensureCommentsSpace(DOC, ALICE));
    expect(result).toBe(COMMENTS_SPACE);
    expect(createBody).toEqual({
      spaceType: "network.habitat.docs.comments",
      skey: "abc",
      policy: { $type: "network.habitat.relationspace.policy" },
    });
    expect(setRelationBodies).toEqual([
      // The doc's readers and writers can read and write its comments...
      {
        subject: DOC,
        subjectAccess: "read",
        access: ["read"],
        space: COMMENTS_SPACE,
      },
      {
        subject: DOC,
        subjectAccess: "create",
        access: ["read", "create", "update", "delete"],
        space: COMMENTS_SPACE,
      },
      // ...and, the other way round, a writer of the comments space (a
      // commenter) can read the doc, without a second grant on it.
      {
        subject: COMMENTS_SPACE,
        subjectAccess: "create",
        access: ["read"],
        space: DOC,
      },
      // Doc managers manage the comments space, so any editor — not only
      // the owner who created it — can add a commenter.
      {
        subject: DOC,
        subjectAccess: "manage:update",
        access: ["read", "create", "update", "delete", "manage:update"],
        space: COMMENTS_SPACE,
      },
    ]);
  });

  it("is safe to call again once the space and relations already exist", async () => {
    server.use(
      http.post("http://pds.test/xrpc/com.atproto.space.createSpace", () =>
        HttpResponse.json({ error: "SpaceAlreadyExists" }, { status: 400 }),
      ),
      http.post(
        "http://pds.test/xrpc/network.habitat.relationship.setSpaceRelation",
        () => HttpResponse.json({ uri: `${COMMENTS_SPACE}/rel` }),
      ),
    );
    const result = await run(ensureCommentsSpace(DOC, ALICE));
    expect(result).toBe(COMMENTS_SPACE);
  });

  it("returns undefined for a malformed docId without making any calls", async () => {
    server.use(
      http.post("http://pds.test/xrpc/*", () => {
        throw new Error("should not be called");
      }),
    );
    expect(await run(ensureCommentsSpace("not-a-uri", ALICE))).toBeUndefined();
  });
});

describe("writeComment / writeReply / removeComment / removeReply", () => {
  const server = setupServer();
  beforeEach(async () => {
    server.listen({ onUnhandledRequest: "error" });
    await cfEnv.DB.exec("DELETE FROM comments");
    await cfEnv.DB.exec("DELETE FROM comment_replies");
  });
  afterEach(() => {
    server.resetHandlers();
    server.close();
  });

  function db() {
    return getDb(cfEnv);
  }

  it("writeComment creates the comments space, writes the record with its CRDT anchor, and mirrors it (with cid) into D1", async () => {
    server.use(
      http.post("http://pds.test/xrpc/com.atproto.space.createSpace", () =>
        HttpResponse.json({ space: COMMENTS_SPACE }),
      ),
      http.post(
        "http://pds.test/xrpc/network.habitat.relationship.setSpaceRelation",
        () => HttpResponse.json({ uri: `${COMMENTS_SPACE}/rel` }),
      ),
      http.post(
        "http://pds.test/xrpc/com.atproto.space.createRecord",
        async ({ request }) => {
          const body = (await request.json()) as { record: unknown };
          expect(body.record).toMatchObject({
            anchorStart: { $bytes: "c3RhcnQtcmVsLXBvcw" },
            anchorEnd: { $bytes: "ZW5kLXJlbC1wb3M" },
          });
          return HttpResponse.json({
            uri: `${COMMENTS_SPACE}/${ALICE}/network.habitat.docs.comment/1`,
            cid: CID,
          });
        },
      ),
    );
    const view = await run(
      writeComment(ALICE, DOC, {
        body: "great point",
        anchorStart: ANCHOR_START,
        anchorEnd: ANCHOR_END,
        ownerDid: ALICE,
      }),
    );
    expect(view).toMatchObject({
      authorDid: ALICE,
      body: "great point",
      anchorStart: ANCHOR_START,
      anchorEnd: ANCHOR_END,
      cid: CID,
    });
    const rows = await commentsForDoc(db(), DOC);
    expect(rows).toHaveLength(1);
    // Read back out of the blob columns as the same bytes.
    expect(rows[0]).toMatchObject({
      uri: view.uri,
      cid: CID,
      anchorStart: ANCHOR_START,
      anchorEnd: ANCHOR_END,
    });
  });

  it("writeReply writes a commentReply record referencing the root by strongRef, and mirrors it into D1", async () => {
    let putBody: unknown;
    server.use(
      http.post(
        "http://pds.test/xrpc/com.atproto.space.createRecord",
        async ({ request }) => {
          putBody = await request.json();
          return HttpResponse.json({
            uri: `${COMMENTS_SPACE}/${BOB}/network.habitat.docs.commentReply/1`,
            cid: CID,
          });
        },
      ),
    );
    const root = {
      uri: `${COMMENTS_SPACE}/${ALICE}/network.habitat.docs.comment/1`,
      cid: CID,
    };
    const reply = await run(
      writeReply(BOB, DOC, { comment: root, body: "I agree" }),
    );
    expect(putBody).toMatchObject({
      space: COMMENTS_SPACE,
      collection: "network.habitat.docs.commentReply",
      record: expect.objectContaining({ comment: root, body: "I agree" }),
    });
    expect(reply).toMatchObject({
      commentUri: root.uri,
      authorDid: BOB,
      body: "I agree",
    });
    const rows = await repliesForDoc(db(), DOC);
    expect(rows).toHaveLength(1);
    expect(rows[0].commentUri).toBe(root.uri);
  });

  it("removeComment deletes the caller's own record and its local mirror row", async () => {
    const uri = `${COMMENTS_SPACE}/${ALICE}/network.habitat.docs.comment/1`;
    await upsertComment(db(), {
      uri,
      cid: "cid1",
      docSpaceUri: DOC,
      authorDid: ALICE,
      body: "oops",
      anchorStart: new Uint8Array([1]),
      anchorEnd: new Uint8Array([2]),
    });
    let deleteBody: unknown;
    server.use(
      http.post(
        "http://pds.test/xrpc/com.atproto.space.deleteRecord",
        async ({ request }) => {
          deleteBody = await request.json();
          return HttpResponse.json({});
        },
      ),
    );
    await run(removeComment(ALICE, uri));
    expect(deleteBody).toEqual({
      space: COMMENTS_SPACE,
      repo: ALICE,
      collection: "network.habitat.docs.comment",
      rkey: "1",
    });
    expect(await commentsForDoc(db(), DOC)).toEqual([]);
  });

  it("removeComment refuses to delete another author's comment", async () => {
    const uri = `${COMMENTS_SPACE}/${BOB}/network.habitat.docs.comment/1`;
    await expect(run(removeComment(ALICE, uri))).rejects.toThrow("forbidden");
  });

  it("removeReply refuses to delete another author's reply", async () => {
    const uri = `${COMMENTS_SPACE}/${BOB}/${COMMENT_REPLY_COLLECTION}/1`;
    await expect(run(removeReply(ALICE, uri))).rejects.toThrow("forbidden");
  });
});
