import type { DidString } from "@atproto/syntax";
import { Effect } from "effect";
import { createSpaceReader } from "internal/spaceSync";
import { AppEnv, Habitat } from "./effect/services";
import { createOAuthClient } from "./oauth";

// Reads of space records at the host of the repo that holds them, which for a
// member on another PDS is that PDS rather than the group's Habitat instance:
// a member's own records (their confirmation of a membership) live in their
// own repo, and an invite a group wrote into someone's inbox lives in the
// group's. Each read carries a space credential the space's authority issues
// against a delegation token from the signed-in member's PDS, so it reads
// what that member may read.

// withSpaceReader runs f with a reader acting for did, and disposes of it after.
export const withSpaceReader = <A>(
  did: string,
  f: (reader: ReturnType<typeof createSpaceReader>) => Promise<A>,
) =>
  Effect.gen(function* () {
    const env = yield* AppEnv;
    const habitat = yield* Habitat;
    const issue = (space: string) =>
      Effect.runPromise(
        habitat.call<{ token: string }>(
          did,
          "com.atproto.space.getDelegationToken",
          "GET",
          { space },
        ),
      ).then((r) => r.token);
    return yield* Effect.acquireUseRelease(
      Effect.sync(() =>
        createSpaceReader({
          // The resolver sign-in uses, so the test bed's direct resolution
          // (APP_HANDLE_RESOLVER) applies here too.
          identityResolver: createOAuthClient(env).identityResolver,
          delegation: { issue },
          requestRetries: 0,
        }),
      ),
      (reader) => Effect.tryPromise(() => f(reader)),
      (reader) => Effect.promise(() => reader.dispose()),
    );
  });

// readRepoRecord reads one record from repo's own host as did, or undefined
// if the repo has no such record.
export const readRepoRecord = (
  did: string,
  space: string,
  repo: string,
  collection: string,
  rkey: string,
) =>
  withSpaceReader(did, (reader) =>
    reader.getRecord(space, repo as DidString, collection, rkey),
  ).pipe(Effect.map((r) => r?.value as Record<string, unknown> | undefined));
