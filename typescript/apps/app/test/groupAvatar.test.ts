import { env } from "cloudflare:workers";
import { Cause, Effect, Exit, Layer } from "effect";
import { beforeEach, describe, expect, it } from "vitest";
import * as atgrp from "internal/atgrp";
import { getDb, upsertConnectedOrg } from "@/db";
import { connectedOrgs } from "@/db/schema";
import { avatarProblem, imageType } from "@/lib/groupAvatar";
import { BadRequest, Forbidden } from "@/server/effect/errors";
import { Database } from "@/server/effect/services";
import {
  clearGroupAvatar,
  readGroupAvatar,
  setGroupAvatar,
} from "@/server/groupAvatar";
import { Xrpc } from "@/server/xrpc/client";
import { SpaceCredentials } from "@/server/xrpc/credential";
import { bodyOf, FakePear, fakeGroupAccess, nsidOf } from "./fakeGroup";
import { fakeTransport } from "./fakeTransport";

// Setting and clearing a group's avatar: an image blob in its about record,
// written as the group for a member whose roles may edit its profile.

const ORG = "did:web:org.example";
const ADMIN = "did:plc:admin";
const MEMBER = "did:plc:member";
const db = getDb(env);
const GROUP_CID = "bafyreie5737gdxlw5i64vzichcalba3z2v5n6icifvx5xytvske7mr3hpm";
const CID = "bafkreie5737gdxlw5i64vzichcalba3z2v5n6icifvx5xytvske7mr3hpm";
const OLD_CID = "bafkreihdwdcefgh4dqkjv67uzcmw7ojee6xedzdetojuzjevtenxquvyku";

const PNG = new Uint8Array([
  0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 0x0d,
]);
const JPEG = new Uint8Array([0xff, 0xd8, 0xff, 0xe0, 0, 0x10]);
const WEBP = new Uint8Array([
  0x52, 0x49, 0x46, 0x46, 0, 0, 0, 0, 0x57, 0x45, 0x42, 0x50,
]);
const GIF = new TextEncoder().encode("GIF89a....");

const blobRef = (cid: string, mimeType = "image/png", size = 12) => ({
  $type: "blob",
  ref: { $link: cid },
  mimeType,
  size,
});

const ROLES = [
  {
    rkey: "admin",
    value: {
      displayName: "Admin",
      canAssign: ["*"],
      permissions: [
        "space:*?collection=*&manage=create&manage=update&manage=delete",
        "include:org.atgrp.authManageAdmin",
      ],
    },
  },
  { rkey: "member", value: { displayName: "Member", default: true } },
];
const MEMBERSHIPS = [
  { rkey: ADMIN, value: { roles: ["admin", "member"] } },
  { rkey: MEMBER, value: { roles: ["member"] } },
];

// What the group's host holds and was asked to do, per test.
let about: Record<string, unknown> | undefined;
let blobs: Map<string, Uint8Array>;
let pear: FakePear;

// uploads are the blobs uploaded through pear: as whom, their type and size.
const uploads = () =>
  pear.requests
    .filter((r) => nsidOf(r) === "com.atproto.repo.uploadBlob")
    .map((r) => ({
      did: r.did,
      mimeType: new Headers(r.init.headers).get("content-type"),
      bytes: (r.init.body as Uint8Array).byteLength,
    }));

// writes are the records written through pear: as whom, and the body.
const writes = () =>
  pear.requests
    .filter((r) => nsidOf(r) === "com.atproto.space.putRecord")
    .map((r) => ({ did: r.did, body: bodyOf(r) }));

beforeEach(async () => {
  about = {
    $type: atgrp.ABOUT_COLLECTION,
    displayName: "Gardeners",
    description: "We grow things",
  };
  blobs = new Map();
  pear = new FakePear();
  pear.other = (req, nsid) => {
    const q = new URL(req.path, "https://pear.test").searchParams;
    switch (nsid) {
      case "com.atproto.repo.uploadBlob": {
        const body = req.init.body as Uint8Array;
        const type = new Headers(req.init.headers).get("content-type")!;
        return Response.json({ blob: blobRef(CID, type, body.byteLength) });
      }
      case "com.atproto.space.getRecord":
        return about && q.get("collection") === atgrp.ABOUT_COLLECTION
          ? Response.json({
              uri: `${atgrp.metaSpace(ORG)}/${ORG}/${atgrp.ABOUT_COLLECTION}/self`,
              cid: GROUP_CID,
              value: about,
            })
          : undefined;
      case "com.atproto.space.getBlob": {
        const bytes = blobs.get(q.get("cid") ?? "");
        return q.get("space") === atgrp.metaSpace(ORG) &&
          q.get("repo") === ORG &&
          bytes
          ? new Response(bytes as Uint8Array<ArrayBuffer>, {
              headers: { "content-type": "application/octet-stream" },
            })
          : Response.json({ error: "BlobNotFound" }, { status: 400 });
      }
    }
  };
  await db.delete(connectedOrgs);
  await upsertConnectedOrg(db, {
    orgDid: ORG,
    name: "Org",
    connectedBy: ADMIN,
  });
});

function run<A, E>(effect: Effect.Effect<A, E, any>) {
  const layer = Layer.mergeAll(
    fakeGroupAccess({ roles: ROLES, memberships: MEMBERSHIPS }),
    Xrpc.layer.pipe(Layer.provide(fakeTransport((req) => pear.handle(req)))),
    Layer.succeed(
      SpaceCredentials,
      SpaceCredentials.of({
        asUser: () => {
          throw new Error("the group is connected");
        },
        asGroup: () => {
          throw new Error("the group is connected");
        },
      }),
    ),
    Layer.succeed(Database, db),
  );
  return Effect.runPromiseExit(
    effect.pipe(Effect.provide(layer)) as Effect.Effect<A, E, never>,
  );
}

const failure = (exit: Exit.Exit<unknown, unknown>) =>
  Exit.isFailure(exit) ? Cause.squash(exit.cause) : undefined;

describe("imageType", () => {
  it("reads PNG, JPEG and WebP from their first bytes", () => {
    expect(imageType(PNG)).toBe("image/png");
    expect(imageType(JPEG)).toBe("image/jpeg");
    expect(imageType(WEBP)).toBe("image/webp");
  });

  it("knows no other type, whatever the file claims", () => {
    expect(imageType(GIF)).toBeUndefined();
    expect(imageType(new Uint8Array())).toBeUndefined();
  });
});

describe("avatarProblem", () => {
  it("accepts the types and size the about lexicon allows", () => {
    expect(avatarProblem({ type: "image/webp", size: 2_000_000 })).toBe(
      undefined,
    );
  });

  it("refuses other types and larger files", () => {
    expect(avatarProblem({ type: "image/gif", size: 10 })).toMatch(/PNG/);
    expect(avatarProblem({ type: "image/png", size: 2_000_001 })).toMatch(
      /2 MB/,
    );
  });
});

describe("setGroupAvatar", () => {
  it("uploads the image as the group and points the about record at it", async () => {
    const exit = await run(setGroupAvatar(ADMIN, ORG, PNG));
    expect(exit).toMatchObject({ _tag: "Success", value: { cid: CID } });
    expect(uploads()).toEqual([
      { did: ORG, mimeType: "image/png", bytes: PNG.byteLength },
    ]);
    expect(writes()).toEqual([
      {
        did: ORG,
        body: {
          space: atgrp.metaSpace(ORG),
          repo: ORG,
          collection: atgrp.ABOUT_COLLECTION,
          rkey: "self",
          record: {
            $type: atgrp.ABOUT_COLLECTION,
            displayName: "Gardeners",
            description: "We grow things",
            avatar: blobRef(CID, "image/png", PNG.byteLength),
          },
        },
      },
    ]);
  });

  it("uses the type the bytes are, not the one claimed", async () => {
    await run(setGroupAvatar(ADMIN, ORG, JPEG));
    expect(uploads()[0].mimeType).toBe("image/jpeg");
  });

  it("refuses a member whose roles can't edit the profile", async () => {
    const exit = await run(setGroupAvatar(MEMBER, ORG, PNG));
    expect(failure(exit)).toBeInstanceOf(Forbidden);
    expect(uploads()).toEqual([]);
    expect(writes()).toEqual([]);
  });

  it("refuses a file that isn't a PNG, JPEG or WebP image", async () => {
    const exit = await run(setGroupAvatar(ADMIN, ORG, GIF));
    expect(failure(exit)).toBeInstanceOf(BadRequest);
    expect(uploads()).toEqual([]);
  });

  it("refuses an image over 2 MB", async () => {
    const big = new Uint8Array(2_000_001);
    big.set(PNG);
    const exit = await run(setGroupAvatar(ADMIN, ORG, big));
    expect(failure(exit)).toMatchObject({ _tag: "HabitatError", status: 413 });
    expect(uploads()).toEqual([]);
  });
});

describe("clearGroupAvatar", () => {
  it("takes the avatar out of the about record, keeping the rest", async () => {
    about = { ...about, avatar: blobRef(OLD_CID) };
    const exit = await run(clearGroupAvatar(ADMIN, ORG));
    expect(Exit.isSuccess(exit)).toBe(true);
    expect(writes().map((w) => w.body.record)).toEqual([
      {
        $type: atgrp.ABOUT_COLLECTION,
        displayName: "Gardeners",
        description: "We grow things",
      },
    ]);
  });

  it("writes nothing when there's no avatar", async () => {
    expect(Exit.isSuccess(await run(clearGroupAvatar(ADMIN, ORG)))).toBe(true);
    expect(writes()).toEqual([]);
  });

  it("refuses a member whose roles can't edit the profile", async () => {
    about = { ...about, avatar: blobRef(OLD_CID) };
    const exit = await run(clearGroupAvatar(MEMBER, ORG));
    expect(failure(exit)).toBeInstanceOf(Forbidden);
    expect(writes()).toEqual([]);
  });
});

describe("readGroupAvatar", () => {
  it("reads the blob from the group's meta space with its image type", async () => {
    blobs.set(CID, WEBP);
    const exit = await run(readGroupAvatar(MEMBER, ORG, CID));
    expect(exit).toMatchObject({
      _tag: "Success",
      value: { bytes: WEBP, mimeType: "image/webp" },
    });
  });

  it("won't serve a blob that isn't an avatar image", async () => {
    blobs.set(CID, GIF);
    const exit = await run(readGroupAvatar(MEMBER, ORG, CID));
    expect(failure(exit)).toBeInstanceOf(BadRequest);
  });
});
