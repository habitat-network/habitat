import type { DidString } from "@atproto/syntax";
import { org as atgrpLex } from "api";
import { Effect } from "effect";
import * as atgrp from "internal/atgrp";
import { AVATAR_MAX_BYTES, imageType } from "@/lib/groupAvatar";
import { getBlobCidString } from "@atproto/lex";
import { BadRequest, HabitatError } from "./effect/errors";
import { requireCan } from "./group/access";
import { readAboutRecord as readAbout } from "./group/profile";
import { groupBlob } from "./group/reader";
import { groupRepo } from "./group/writes";
import { Xrpc } from "./xrpc/client";

// A group's avatar is the image blob in its org.atgrp.about record, in the
// group's meta space, which anyone may read. Setting or clearing it rewrites
// that record as the group, through its one session in this app, so the
// member asking must be one whose roles let them edit the group's profile
// (requireCan "editAbout"), as for its name and description.

// readAboutRecord reads the group's about record as it is, less its $type,
// so a rewrite keeps the fields it doesn't change.
const readAboutRecord = Effect.fn("readAboutRecord")(function* (
  did: string,
  org: DidString,
) {
  const current = yield* readAbout(did as DidString, org);
  if (!current) return {} as Record<string, unknown>;
  const { $type: _, ...rest } = current;
  return rest as Record<string, unknown>;
});

// putAbout writes the group's about record. Its displayName is required, so
// a record that somehow has none gets the group's DID rather than failing
// the write.
const putAbout = Effect.fn("putAbout")(function* (
  org: DidString,
  value: Record<string, unknown>,
) {
  const group = yield* groupRepo(org);
  yield* group.put(
    atgrpLex.atgrp.about.main,
    { space: atgrp.metaSpace(org), rkey: "self" },
    {
      ...value,
      displayName:
        typeof value.displayName === "string" ? value.displayName : org,
    },
  );
});

// setGroupAvatar makes bytes the group's avatar: it checks the image is one
// the about lexicon accepts, uploads it to the group's repo, and points the
// about record at it. It answers with the new blob's CID.
export const setGroupAvatar = Effect.fn("setGroupAvatar")(function* (
  did: string,
  org: DidString,
  bytes: Uint8Array,
) {
  yield* requireCan(did as DidString, org, "editAbout");
  if (bytes.byteLength === 0) {
    return yield* new BadRequest({ message: "The image is empty." });
  }
  if (bytes.byteLength > AVATAR_MAX_BYTES) {
    return yield* new HabitatError({
      nsid: "com.atproto.repo.uploadBlob",
      status: 413,
      message: "Group avatars can be at most 2 MB.",
    });
  }
  const mimeType = imageType(bytes);
  if (!mimeType) {
    return yield* new BadRequest({
      message: "A group avatar must be a PNG, JPEG or WebP image.",
    });
  }
  const xrpc = yield* Xrpc;
  // Like any blob, it must be referenced by a record soon or pear collects
  // it, so the about record is written right after.
  const blob = yield* xrpc.asGroup(org).uploadBlob(bytes, mimeType);
  const cid = getBlobCidString(blob);
  const current = yield* readAboutRecord(did, org);
  yield* putAbout(org, { ...current, avatar: blob });
  yield* Effect.logInfo("set group avatar", {
    org,
    by: did,
    bytes: bytes.byteLength,
    mimeType,
  });
  return { cid };
});

// clearGroupAvatar takes the avatar out of the group's about record, so the
// group shows its generated one again.
export const clearGroupAvatar = Effect.fn("clearGroupAvatar")(function* (
  did: string,
  org: DidString,
) {
  yield* requireCan(did as DidString, org, "editAbout");
  const { avatar, ...rest } = yield* readAboutRecord(did, org);
  if (avatar === undefined) return;
  yield* putAbout(org, rest);
  yield* Effect.logInfo("cleared group avatar", { org, by: did });
});

// readGroupAvatar reads the group's avatar blob with this CID as did. The
// meta space is readable by anyone, so did need not be a member (an invitee
// sees the avatar of the group that invited them). It answers with the
// bytes and the image type they are, or fails with BadRequest for a blob
// that isn't an image an avatar may be.
export const readGroupAvatar = Effect.fn("readGroupAvatar")(function* (
  did: string,
  org: DidString,
  cid: string,
) {
  const bytes = yield* groupBlob(
    org,
    did as DidString,
    atgrp.metaSpace(org),
    cid,
  );
  const mimeType = imageType(bytes);
  if (!mimeType) {
    return yield* new BadRequest({ message: "That blob isn't an image." });
  }
  return { bytes, mimeType };
});
