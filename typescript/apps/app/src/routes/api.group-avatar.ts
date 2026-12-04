import { createFileRoute } from "@tanstack/react-router";
import { isValidDid, type DidString } from "@atproto/syntax";
import { Effect } from "effect";
import { AVATAR_MAX_BYTES, groupAvatarUrl } from "@/lib/groupAvatar";
import { BadRequest, HabitatError } from "@/server/effect/errors";
import { currentMember } from "@/server/effect/services";
import { requireOrg } from "@/server/group/gate";
import { runHandler } from "@/server/effect/run";
import {
  clearGroupAvatar,
  readGroupAvatar,
  setGroupAvatar,
} from "@/server/groupAvatar";
import { requireConnected } from "@/server/group/connection";

// A group's avatar (see ../server/groupAvatar.ts).
//
//   GET    /api/group-avatar?org=<group DID>&cid=<blob CID>  the image
//   POST   /api/group-avatar?org=<group DID>                 set it, from
//          the image's bytes as the body; answers { avatarUrl }
//   DELETE /api/group-avatar?org=<group DID>                 clear it
//
// A plain route rather than server functions so the image goes up as its
// own bytes and comes down as an <img> source.
export const Route = createFileRoute("/api/group-avatar")({
  server: {
    handlers: {
      GET: ({ request }) =>
        runHandler(
          "groups.avatar.get",
          Effect.gen(function* () {
            const params = new URL(request.url).searchParams;
            const org = params.get("org") ?? "";
            const cid = params.get("cid") ?? "";
            if (!isValidDid(org) || !/^[a-z0-9]+$/i.test(cid)) {
              return yield* new BadRequest({ message: "Missing org or cid" });
            }
            // Any signed-in member: the group's meta space is public, and
            // an invitee is shown the avatar of the group that invited them.
            const did = yield* currentMember;
            const { bytes, mimeType } = yield* readGroupAvatar(
              did,
              org as DidString,
              cid,
            );
            const headers = new Headers({
              "content-type": mimeType,
              "content-length": String(bytes.byteLength),
              // A CID names its bytes, so they never change.
              "cache-control": "private, max-age=31536000, immutable",
              "x-content-type-options": "nosniff",
              "content-security-policy": "default-src 'none'; sandbox",
            });
            return new Response(bytes as Uint8Array<ArrayBuffer>, { headers });
          }),
        ),
      POST: ({ request }) =>
        runHandler(
          "groups.avatar.set",
          Effect.gen(function* () {
            const params = new URL(request.url).searchParams;
            const { did, org } = yield* requireOrg(params.get("org") ?? "");
            yield* requireConnected(org);
            // Refuse an oversized body before reading it, when it says.
            const length = Number(request.headers.get("content-length"));
            if (length > AVATAR_MAX_BYTES) {
              return yield* new HabitatError({
                nsid: "com.atproto.repo.uploadBlob",
                status: 413,
                message: "Group avatars can be at most 2 MB.",
              });
            }
            const bytes = new Uint8Array(
              yield* Effect.promise(() => request.arrayBuffer()),
            );
            const { cid } = yield* setGroupAvatar(did, org, bytes);
            return Response.json({ avatarUrl: groupAvatarUrl(org, cid) });
          }),
        ),
      DELETE: ({ request }) =>
        runHandler(
          "groups.avatar.clear",
          Effect.gen(function* () {
            const params = new URL(request.url).searchParams;
            const { did, org } = yield* requireOrg(params.get("org") ?? "");
            yield* requireConnected(org);
            yield* clearGroupAvatar(did, org);
            return new Response(null, { status: 204 });
          }),
        ),
    },
  },
});
