import { SpaceRef, type DidString } from "@atproto/syntax";
import { Effect } from "effect";
import { HabitatError, messageOf } from "./effect/errors";
import { provideRequestServices } from "./effect/layers";
import { getDb } from "@/db";
import { ActingMember, AppEnv, Database, Habitat } from "./effect/services";
import { readRepoBlob } from "./spaceReads";

// readSpaceBlob reads a blob (a doc's crdt state, an uploaded file, an app's
// code) out of a space as the space's authority: the group, through the
// session the acting member approved. The group can read every space it
// owns, so no space grant to the member is needed. The app keeps no copy of
// the bytes.
//
// A blob a member on another PDS wrote lives on that PDS, which serves it
// to a space credential; pear only has the blobs of repos it hosts. So pear
// is asked first, and when it doesn't have the blob the repo's own host is.
export const readSpaceBlob = Effect.fn("readSpaceBlob")(function* (
  space: string,
  repo: DidString,
  cid: string,
) {
  const authority = yield* Effect.try({
    try: () => SpaceRef.parse(space).spaceDid as string,
    catch: (cause) =>
      new HabitatError({
        nsid: "com.atproto.space.getBlob",
        status: 400,
        message: messageOf(cause),
      }),
  });
  const habitat = yield* Habitat;
  return yield* habitat
    .getBlob(authority, space, repo, cid)
    .pipe(
      Effect.catchTag("HabitatError", (e) =>
        e.status === 404 && repo !== authority
          ? readRepoBlob(authority, space, repo, cid)
          : Effect.fail(e),
      ),
    );
});

// getSpaceBlob is readSpaceBlob for code outside a request's Effect runtime
// (the Durable Objects, the app runner), with services of its own, acting
// for member: the group is read through the session they approved.
export function getSpaceBlob(
  env: Env,
  member: string,
  space: string,
  repo: DidString,
  cid: string,
): Promise<Uint8Array> {
  return Effect.runPromise(
    readSpaceBlob(space, repo, cid).pipe(
      provideRequestServices,
      Effect.provide(ActingMember.as(member)),
      Effect.provideService(Database, getDb(env)),
      Effect.provideService(AppEnv, env),
    ),
  );
}
