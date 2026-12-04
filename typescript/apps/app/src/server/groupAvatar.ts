import type { DidString } from "@atproto/syntax";
import { org as atgrpLex } from "api";
import { Effect } from "effect";
import * as atgrp from "internal/atgrp";
import { AVATAR_MAX_BYTES, imageType } from "@/lib/groupAvatar";
import { BadRequest, HabitatError } from "./effect/errors";
import { Habitat } from "./effect/services";
import { requireCan } from "./group/access";
import { putGroupRecord } from "./group/writes";
import { readRepoRecordIfReadable, SpaceReads } from "./spaceReads";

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
  const current =
    (yield* readRepoRecordIfReadable(
      did,
      atgrp.metaSpace(org),
      org,
      atgrp.ABOUT_COLLECTION,
      "self",
    )) ?? {};
  const { $type: _, ...rest } = current;
  return rest;
});

// putAbout writes the group's about record. Its displayName is required, so
// a record that somehow has none gets the group's DID rather than failing
// the write.
const putAbout = (org: DidString, value: Record<string, unknown>) =>
  putGroupRecord(org, atgrp.metaSpace(org), atgrpLex.atgrp.about.main, "self", {
    ...value,
    displayName:
      typeof value.displayName === "string" ? value.displayName : org,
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
  const habitat = yield* Habitat;
  // Like any blob, it must be referenced by a record soon or pear collects
  // it, so the about record is written right after.
  const { blob } = yield* habitat.uploadBlob(org, bytes, mimeType);
  const cid = cidOf(blob);
  if (!cid) {
    return yield* new HabitatError({
      nsid: "com.atproto.repo.uploadBlob",
      status: 502,
      message: "The group's host answered the upload without a blob.",
    });
  }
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
  const reads = yield* SpaceReads;
  const bytes = yield* reads.getBlob(did, atgrp.metaSpace(org), org, cid);
  const mimeType = imageType(bytes);
  if (!mimeType) {
    return yield* new BadRequest({ message: "That blob isn't an image." });
  }
  return { bytes, mimeType };
});

// cidOf reads the CID from a blob ref in its JSON form.
function cidOf(blob: unknown): string | undefined {
  const link = (blob as { ref?: { $link?: unknown } } | undefined)?.ref?.$link;
  return typeof link === "string" ? link : undefined;
}
