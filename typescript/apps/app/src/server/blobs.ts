import type { DidString, SpaceRefString } from "@atproto/syntax";
import { SpaceRef } from "@atproto/syntax";
import { com } from "api";
import { Effect } from "effect";
import { HabitatError, messageOf } from "./effect/errors";
import { catchWhen, isNotFound } from "./xrpc/errors";
import { Xrpc } from "./xrpc/client";
import { SpaceCredentials } from "./xrpc/credential";

// readSpaceBlob reads a blob (a doc's crdt state, an uploaded file, an app's
// code) out of a space as the space's authority: the group, whose OAuth
// session the app holds once an admin has connected it. The group can read
// every space it owns, so no member's access is needed. The app keeps no
// copy of the bytes.
//
// A blob a member on another PDS wrote (their crdt state) lives on that PDS,
// which serves it only to a space credential; pear only has the blobs of
// repos it hosts. So pear is asked first, and when it doesn't have the blob
// the repo's own host is, with the group's credential (the credential
// route's third use, see ./xrpc/credential.ts).
export const readSpaceBlob = Effect.fn("readSpaceBlob")(function* (
  space: SpaceRefString,
  repo: DidString,
  cid: string,
) {
  const authority = yield* Effect.try({
    try: () => SpaceRef.parse(space).spaceDid as DidString,
    catch: (cause) =>
      new HabitatError({
        nsid: "com.atproto.space.getBlob",
        status: 400,
        message: messageOf(cause),
      }),
  });
  const xrpc = yield* Xrpc;
  const group = xrpc.asGroup(authority);
  return yield* group
    .call(com.atproto.space.getBlob.main, { params: { space, repo, cid } })
    .pipe(
      catchWhen(
        (e) => isNotFound(e) && repo !== authority,
        () =>
          SpaceCredentials.use((c) =>
            c.asGroup(authority).getBlob(space, repo, cid),
          ),
      ),
    );
});
