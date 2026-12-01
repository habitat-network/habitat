import type { DidString } from "@atproto/syntax";
import { Effect } from "effect";
import { createSpaceReader } from "internal/spaceSync";
import { AppEnv, Habitat } from "./effect/services";
import { HabitatError, messageOf, SessionExpired } from "./effect/errors";
import { createOAuthClient } from "./oauth";

// Reads of space records at the host of the repo that holds them, which for a
// member on another PDS is that PDS rather than the group's Habitat instance:
// a member's own records (their confirmation of a membership) live in their
// own repo, and an invite a group wrote into someone's inbox lives in the
// group's. Each read carries a space credential the space's authority issues
// against a delegation token from the signed-in member's PDS, so it reads
// what that member may read.

const CREDENTIAL_STATUS: Record<string, number> = {
  SpaceNotFound: 404,
  SpaceDeleted: 410,
  NotAuthorized: 403,
  NoDelegation: 401,
};

// toSpaceReadError turns what a space reader threw into the app's own typed
// failures. The reader runs on its own runtime, so the failure arrives
// wrapped: it may be the app's SessionExpired or HabitatError from minting
// the delegation token, or the reader's CredentialError (the authority
// refused or doesn't know the space) or XrpcError (the repo's host answered
// with an error). A record that isn't there or can't be read by the caller
// comes out as a 4xx HabitatError, like the instance's own answer.
export const toSpaceReadError = (
  error: unknown,
): HabitatError | SessionExpired => {
  const found = (
    e: unknown,
    depth = 0,
  ): HabitatError | SessionExpired | undefined => {
    if (typeof e !== "object" || e === null || depth > 6) return undefined;
    const o = e as Record<string, unknown>;
    if (e instanceof SessionExpired || e instanceof HabitatError) return e;
    if (o._tag === "CredentialError") {
      return new HabitatError({
        nsid: "com.atproto.space.getSpaceCredential",
        status:
          typeof o.reason === "string"
            ? (CREDENTIAL_STATUS[o.reason] ?? 502)
            : 502,
        error: typeof o.reason === "string" ? o.reason : undefined,
        message: String(o.message ?? "space credential refused"),
      });
    }
    if (o._tag === "XrpcError") {
      return new HabitatError({
        nsid: String(o.method ?? "com.atproto.space"),
        status: typeof o.status === "number" ? o.status : 502,
        error: typeof o.error === "string" ? o.error : undefined,
        message: String(o.message ?? "request failed"),
      });
    }
    for (const c of [o.cause, o.error, o.failure]) {
      const f = found(c, depth + 1);
      if (f) return f;
    }
    return undefined;
  };
  return (
    found(error) ??
    new HabitatError({
      nsid: "com.atproto.space",
      status: 502,
      message: messageOf(error),
    })
  );
};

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
      (reader) =>
        Effect.tryPromise({
          try: () => f(reader),
          catch: toSpaceReadError,
        }),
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

// readRepoRecordIfReadable is readRepoRecord, but a record that isn't there
// or can't be read by did comes back undefined instead of failing.
export const readRepoRecordIfReadable = (
  did: string,
  space: string,
  repo: string,
  collection: string,
  rkey: string,
) =>
  readRepoRecord(did, space, repo, collection, rkey).pipe(
    Effect.catchTag("HabitatError", (e) =>
      e.status >= 400 && e.status < 500
        ? Effect.succeed(undefined)
        : Effect.fail(e),
    ),
  );

// listRepoRecords lists all of a repo's records in a collection from the
// repo's own host, as did.
export const listRepoRecords = (
  did: string,
  space: string,
  repo: string,
  collection: string,
) =>
  withSpaceReader(did, (reader) =>
    reader.listRecords(space, repo as DidString, collection),
  );
