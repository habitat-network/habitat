import { DateTime, Effect } from "effect";
import { type Agent, type LexValue, xrpc } from "@atproto/lex";
import type { DidString, SpaceRefString } from "@atproto/syntax";
import { com } from "api";
import { deleteRecordIndexed, putRecordIndexed } from "../index/writes";
import { Xrpc } from "../xrpc/client";
import { FILE_COLLECTION } from "./sink";

// Calls Drop made, and the app now makes, against the Habitat instance, each as a specific OAuth
// subject (an OAuthSession is an @atproto/lex Agent).

// FILE_SPACE_TYPE is the type of the space each uploaded file lives in.
export const FILE_SPACE_TYPE = "network.habitat.drop";

// listOrgFileSpaces lists every Drop file space an org owns, so connecting
// an org can start syncing files uploaded before this deployment had its
// session (e.g. by another Drop deployment).
export async function listOrgFileSpaces(
  orgAgent: Agent,
  orgDid: DidString,
): Promise<SpaceRefString[]> {
  const { body } = await xrpc(orgAgent, com.atproto.space.listSpaces.main, {
    params: { spaceDid: orgDid, spaceType: FILE_SPACE_TYPE },
  });
  return body.spaces.map((s) => s.space as SpaceRefString);
}

// putFileRecord writes the network.habitat.drop.file record that names the
// file and references its blob, into the org's own repo in the file's space,
// and returns once the group's stream has indexed it into the files table.
export const putFileRecord = Effect.fn("putFileRecord")(function* (
  orgDid: DidString,
  space: SpaceRefString,
  file: { name: string; blob: LexValue; uploadedBy: DidString },
) {
  const xrpc = yield* Xrpc;
  const now = yield* DateTime.now;
  return yield* putRecordIndexed(orgDid, xrpc.asGroup(orgDid), {
    space,
    repo: orgDid,
    collection: FILE_COLLECTION,
    rkey: "self",
    record: {
      $type: FILE_COLLECTION,
      name: file.name,
      file: file.blob,
      uploadedBy: file.uploadedBy,
      createdAt: DateTime.formatIso(now),
    },
  });
});

// deleteFileRecord removes a file's record from the org's repo in its space,
// and returns once the files table no longer lists it. The blob it
// referenced is left for pear to garbage collect once nothing references
// it; there's no direct blob deletion. Succeeds whether or not the record
// was still there.
export function deleteFileRecord(orgDid: DidString, space: SpaceRefString) {
  return Xrpc.use((xrpc) =>
    deleteRecordIndexed(orgDid, xrpc.asGroup(orgDid), {
      space,
      repo: orgDid,
      collection: FILE_COLLECTION,
      rkey: "self",
    }),
  );
}
