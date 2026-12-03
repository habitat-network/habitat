import { env } from "cloudflare:workers";
import { Cause, Effect, Exit, Layer } from "effect";
import { beforeEach, describe, expect, it } from "vitest";
import * as atgrp from "internal/atgrp";
import { getDb } from "@/db";
import { avatarProblem, groupAvatarUrl, imageType } from "@/lib/groupAvatar";
import { BadRequest, Forbidden, HabitatError } from "@/server/effect/errors";
import {
  Database,
  Habitat,
  type HabitatService,
} from "@/server/effect/services";
import {
  clearGroupAvatar,
  readGroupAvatar,
  setGroupAvatar,
} from "@/server/groupAvatar";
import { readGroupProfile } from "@/server/groups";
import { GroupSnapshots } from "@/server/groupSnapshot";
import { fakeSpaceReads } from "./fakeSpaceReads";
import { seedMemberships } from "./seedMemberships";

// Setting and clearing a group's avatar: an image blob in its about record,
// written as the group for a member whose roles may edit its profile.

const ORG = "did:web:org.example";
const ADMIN = "did:plc:admin";
const MEMBER = "did:plc:member";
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

// The roster comes from D1, where the group's stream syncs it.
beforeEach(() => seedMemberships(ORG, MEMBERSHIPS));

// What the group's host holds and was asked to do, per test.
let about: Record<string, unknown> | undefined;
let uploads: { did: string; mimeType: string; bytes: number }[];
let writes: { did: string; body: Record<string, unknown> }[];
let blobs: Map<string, Uint8Array>;

beforeEach(() => {
  about = {
    $type: atgrp.ABOUT_COLLECTION,
    displayName: "Gardeners",
    description: "We grow things",
  };
  uploads = [];
  writes = [];
  blobs = new Map();
});

const habitat = {
  uploadBlob: (did: string, bytes: Uint8Array, mimeType: string) => {
    uploads.push({ did, mimeType, bytes: bytes.byteLength });
    return Effect.succeed({
      blob: blobRef(CID, mimeType, bytes.byteLength),
      cid: CID,
    });
  },
  xrpc: (did: string, _method: unknown, options?: { body?: unknown }) => {
    writes.push({ did, body: options?.body as Record<string, unknown> });
    return Effect.succeed({ uri: "at://x", cid: CID });
  },
} as unknown as HabitatService;

const reads = fakeSpaceReads({
  getRecord: (_did, _space, _repo, collection) =>
    Effect.succeed(collection === atgrp.ABOUT_COLLECTION ? about : undefined),
  listRecords: (_did, _space, _repo, collection) =>
    Effect.succeed(
      collection === atgrp.ROLE_COLLECTION
        ? ROLES
        : collection === atgrp.MEMBERSHIP_COLLECTION
          ? MEMBERSHIPS
          : [],
    ),
  getBlob: (_did, space, repo, cid) =>
    space === atgrp.metaSpace(ORG) && repo === ORG && blobs.has(cid)
      ? Effect.succeed(blobs.get(cid)!)
      : Effect.fail(
          new HabitatError({
            nsid: "com.atproto.space.getBlob",
            status: 404,
            message: "no such blob",
          }),
        ),
});

function run<A, E>(effect: Effect.Effect<A, E, any>) {
  const layer = Layer.mergeAll(
    GroupSnapshots.layer.pipe(Layer.provide(reads)),
    reads,
    Layer.succeed(Habitat, habitat),
  );
  return Effect.runPromiseExit(
    effect.pipe(
      Effect.provide(layer),
      Effect.provideService(Database, getDb(env)),
    ) as Effect.Effect<A, E, never>,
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
    expect(uploads).toEqual([
      { did: ORG, mimeType: "image/png", bytes: PNG.byteLength },
    ]);
    expect(writes).toEqual([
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
    expect(uploads[0].mimeType).toBe("image/jpeg");
  });

  it("refuses a member whose roles can't edit the profile", async () => {
    const exit = await run(setGroupAvatar(MEMBER, ORG, PNG));
    expect(failure(exit)).toBeInstanceOf(Forbidden);
    expect(uploads).toEqual([]);
    expect(writes).toEqual([]);
  });

  it("refuses a file that isn't a PNG, JPEG or WebP image", async () => {
    const exit = await run(setGroupAvatar(ADMIN, ORG, GIF));
    expect(failure(exit)).toBeInstanceOf(BadRequest);
    expect(uploads).toEqual([]);
  });

  it("refuses an image over 2 MB", async () => {
    const big = new Uint8Array(2_000_001);
    big.set(PNG);
    const exit = await run(setGroupAvatar(ADMIN, ORG, big));
    expect(failure(exit)).toMatchObject({ _tag: "HabitatError", status: 413 });
    expect(uploads).toEqual([]);
  });
});

describe("clearGroupAvatar", () => {
  it("takes the avatar out of the about record, keeping the rest", async () => {
    about = { ...about, avatar: blobRef(OLD_CID) };
    const exit = await run(clearGroupAvatar(ADMIN, ORG));
    expect(Exit.isSuccess(exit)).toBe(true);
    expect(writes.map((w) => w.body.record)).toEqual([
      {
        $type: atgrp.ABOUT_COLLECTION,
        displayName: "Gardeners",
        description: "We grow things",
      },
    ]);
  });

  it("writes nothing when there's no avatar", async () => {
    expect(Exit.isSuccess(await run(clearGroupAvatar(ADMIN, ORG)))).toBe(true);
    expect(writes).toEqual([]);
  });

  it("refuses a member whose roles can't edit the profile", async () => {
    about = { ...about, avatar: blobRef(OLD_CID) };
    const exit = await run(clearGroupAvatar(MEMBER, ORG));
    expect(failure(exit)).toBeInstanceOf(Forbidden);
    expect(writes).toEqual([]);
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

describe("readGroupProfile", () => {
  it("links the avatar the about record names", async () => {
    about = { ...about, avatar: blobRef(OLD_CID) };
    const exit = await run(readGroupProfile(MEMBER, ORG));
    expect(exit).toMatchObject({
      _tag: "Success",
      value: { avatarUrl: groupAvatarUrl(ORG, OLD_CID) },
    });
  });

  it("has no avatar when the record names none", async () => {
    const exit = await run(readGroupProfile(MEMBER, ORG));
    expect(exit).toMatchObject({
      _tag: "Success",
      value: { avatarUrl: null },
    });
  });
});
