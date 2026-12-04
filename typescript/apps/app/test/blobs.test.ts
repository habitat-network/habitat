import type { DidString, SpaceRefString } from "@atproto/syntax";
import { assert, describe, it } from "@effect/vitest";
import { Effect, Layer } from "effect";
import { readSpaceBlob } from "@/server/blobs";
import { Xrpc } from "@/server/xrpc/client";
import { SpaceCredentials } from "@/server/xrpc/credential";
import { FakePear, nsidOf } from "./fakeGroup";
import { fakeTransport } from "./fakeTransport";

// Reading a blob out of a space: as the space's group, falling back to the
// group's space credential only when pear lacks a blob another repo wrote.

const ORG = "did:web:org.example" as DidString;
const MEMBER = "did:web:alice.example" as DidString;
const SPACE = `at:space/${ORG}/network.habitat.docs/abc` as SpaceRefString;
const CID = "bafkreihdwdcefgh4dqkjv67uzcmw7ojee6xedzdetojuzjevtenxquvyku";

// credentialReads records each credential blob read: who read which repo.
let credentialReads: string[] = [];

const layer = (pear: FakePear) =>
  Layer.mergeAll(
    Xrpc.layer.pipe(Layer.provide(fakeTransport(pear.handle))),
    Layer.succeed(
      SpaceCredentials,
      SpaceCredentials.of({
        asUser: () => {
          throw new Error("unused");
        },
        asGroup: (org) => ({
          records: () => {
            throw new Error("unused");
          },
          listWriters: () => Effect.die("unused"),
          getBlob: (_space, repo) =>
            Effect.sync(() => {
              credentialReads.push(`${org} ${repo}`);
              return new Uint8Array([9]);
            }),
        }),
      }),
    ),
  );

const answering = (getBlob: () => Response) => {
  credentialReads = [];
  const pear = new FakePear();
  pear.other = (_req, nsid) =>
    nsid === "com.atproto.space.getBlob" ? getBlob() : undefined;
  return pear;
};

const notFound = () =>
  Response.json({ error: "BlobNotFound" }, { status: 404 });

describe("readSpaceBlob", () => {
  it.effect("reads as the space's group, with no credential", () =>
    Effect.gen(function* () {
      const pear = answering(
        () =>
          new Response(new Uint8Array([1, 2, 3]) as Uint8Array<ArrayBuffer>),
      );
      // MEMBER wrote the blob, but the group reads it.
      const bytes = yield* readSpaceBlob(SPACE, MEMBER, CID).pipe(
        Effect.provide(layer(pear)),
      );
      assert.deepStrictEqual(bytes, new Uint8Array([1, 2, 3]));
      const [req] = pear.requests;
      assert.strictEqual(nsidOf(req), "com.atproto.space.getBlob");
      assert.deepStrictEqual([req.as, req.did], ["group", ORG]);
      const q = new URL(req.path, "https://pear.test").searchParams;
      assert.deepStrictEqual(
        [q.get("space"), q.get("repo"), q.get("cid")],
        [SPACE, MEMBER, CID],
      );
      assert.deepStrictEqual(credentialReads, []);
    }),
  );

  it.effect(
    "falls back to the group's credential when pear lacks another repo's blob",
    () =>
      Effect.gen(function* () {
        const bytes = yield* readSpaceBlob(SPACE, MEMBER, CID).pipe(
          Effect.provide(layer(answering(notFound))),
        );
        assert.deepStrictEqual(bytes, new Uint8Array([9]));
        assert.deepStrictEqual(credentialReads, [`${ORG} ${MEMBER}`]);
      }),
  );

  it.effect("doesn't fall back for the group's own repo", () =>
    Effect.gen(function* () {
      const error = yield* readSpaceBlob(SPACE, ORG, CID).pipe(
        Effect.provide(layer(answering(notFound))),
        Effect.flip,
      );
      assert.strictEqual(error._tag, "HabitatError");
      assert.deepStrictEqual(credentialReads, []);
    }),
  );

  it.effect("doesn't fall back when pear fails another way", () =>
    Effect.gen(function* () {
      const error = yield* readSpaceBlob(SPACE, MEMBER, CID).pipe(
        Effect.provide(
          layer(
            answering(() =>
              Response.json({ error: "InternalServerError" }, { status: 500 }),
            ),
          ),
        ),
        Effect.flip,
      );
      assert.strictEqual(error._tag, "HabitatError");
      assert.deepStrictEqual(credentialReads, []);
    }),
  );
});
