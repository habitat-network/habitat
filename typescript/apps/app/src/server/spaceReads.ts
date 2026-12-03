import type {
  DidString,
  NsidString,
  RecordKeyString,
  SpaceRef,
} from "@atproto/syntax";
import { com } from "api";
import { Cache, Context, Duration, Effect, Layer, LayerMap } from "effect";
import {
  CredentialError,
  Credentials,
  DelegationSource,
  Identity,
  type InvalidSpaceRefError,
  NotifyToken,
  SpaceClient,
  type SpaceCallError,
  type SpaceSyncOptions,
  parseSpaceRef,
  spaceSyncConfigLayer,
} from "internal/spaceSync";
import { isConnectedOrg } from "@/db";
import { HabitatError, SessionExpired } from "./effect/errors";
import { AppEnv, Database, Habitat, OAuth } from "./effect/services";

// Reads of space records, made with an OAuth session wherever one can make
// them. Every space the app reads is hosted by a group or by the member
// themselves, and pear accepts an OAuth token for its space reads, so a read
// of a repo at the space authority's own host is made as the authority: the
// group's one session (once an admin has connected it), or the member's own
// for their own spaces. The app checks what each member may see before it
// reads on their behalf (./groupAuthz.ts); pear checks the session's own
// access again.
//
// A space credential is minted only where no session can read:
// listWriters, which takes nothing else; a repo on a host other than the
// authority's (a member on an outside PDS, whose PDS accepts an OAuth token
// only from its own account for its own repo); and a group the app holds no
// session for. The credential is issued by the space's authority against a
// delegation token from the reading DID's PDS, and goes through
// internal/spaceSync's SpaceClient, built once per (request, DID), so a
// space's credential is minted once per reader however many reads use it.

// SpaceReadError is how a space read fails: SessionExpired when the reader's
// own session has lapsed, otherwise a HabitatError like the host's own
// answer. A record that isn't there or can't be read by the caller is a 4xx
// (see readRepoRecordIfReadable).
export type SpaceReadError = HabitatError | SessionExpired;

type ListedRecord =
  com.atproto.space.listRecords.$OutputBody["records"][number];
type Writer = com.atproto.space.listWriters.$OutputBody["repos"][number];

export interface SpaceReadsService {
  // getRecord reads one record from repo as did, or undefined if the repo
  // has no such record.
  readonly getRecord: (
    did: string,
    space: string,
    repo: string,
    collection: string,
    rkey: string,
  ) => Effect.Effect<Record<string, unknown> | undefined, SpaceReadError>;
  // listRecords lists all of a repo's records in a collection, as did.
  readonly listRecords: (
    did: string,
    space: string,
    repo: string,
    collection: string,
  ) => Effect.Effect<ReadonlyArray<ListedRecord>, SpaceReadError>;
  // listWriters lists the space's writers, from the authority's host, as did.
  // It always takes a space credential.
  readonly listWriters: (
    did: string,
    space: string,
  ) => Effect.Effect<ReadonlyArray<Writer>, SpaceReadError>;
  // getBlob reads a blob from repo as did, checked against cid.
  readonly getBlob: (
    did: string,
    space: string,
    repo: string,
    cid: string,
  ) => Effect.Effect<Uint8Array, SpaceReadError>;
}

export class SpaceReads extends Context.Service<
  SpaceReads,
  SpaceReadsService
>()("app/SpaceReads") {
  // layer keeps one SpaceClient per reading DID, and which groups are
  // connected, for as long as the layer lives (a request; see RequestLayer
  // in ./effect/layers.ts).
  static readonly layer = Layer.effect(
    SpaceReads,
    Effect.gen(function* () {
      const env = yield* AppEnv;
      const db = yield* Database;
      const habitat = yield* Habitat;
      const identity = yield* Identity;
      const readers = yield* LayerMap.make(readerLayer, {
        idleTimeToLive: Duration.infinity,
      });
      const connected = yield* Cache.make({
        capacity: 64,
        lookup: (org: string) => Effect.promise(() => isConnectedOrg(db, org)),
      });
      const instance = originOf(env.APP_HABITAT_URL);

      // sessionFor is the DID whose OAuth session reads repo in ref for did,
      // or undefined when only a space credential can: the space's
      // authority, when the app holds its session (it is did, or a group an
      // admin connected) and repo lives at the authority's host, which is
      // this Habitat instance (an outside PDS serves an OAuth token only its
      // own account's repo).
      const sessionFor = (did: string, ref: SpaceRef, repo: string) =>
        Effect.gen(function* () {
          const authority = ref.spaceDid as string;
          if (authority !== did && !(yield* Cache.get(connected, authority))) {
            return undefined;
          }
          const host = (d: string) =>
            identity
              .resolve(d as DidString)
              .pipe(Effect.map((r) => originOf(r.pds)));
          const [authorityHost, repoHost] = yield* Effect.all(
            [
              host(authority),
              repo === authority ? host(authority) : host(repo),
            ],
            { concurrency: "unbounded" },
          );
          const atInstance =
            instance !== undefined && authorityHost === instance;
          return atInstance && repoHost === authorityHost
            ? authority
            : undefined;
        }).pipe(
          // A DID that doesn't resolve is left to the credential read, which
          // reports it.
          Effect.catchTag("IdentityError", () => Effect.succeed(undefined)),
        );

      // read makes a read with an OAuth session where sessionFor finds one,
      // and with did's space credential otherwise, in a span named for the
      // read. A group session that has lapsed falls back to the credential
      // too, so a broken group connection doesn't fail a member's read.
      const read = <A>(
        name: string,
        did: string,
        space: string,
        repo: string | undefined,
        attributes: Record<string, string>,
        f: {
          session?: (
            as: string,
            ref: SpaceRef,
          ) => Effect.Effect<A, HabitatError | SessionExpired>;
          credential: (
            client: SpaceClient["Service"],
            ref: SpaceRef,
          ) => Effect.Effect<A, SpaceCallError>;
        },
      ) =>
        Effect.gen(function* () {
          const ref = yield* parseSpaceRef(space).pipe(
            Effect.mapError(spaceReadFailure),
          );
          const viaCredential = Effect.gen(function* () {
            return yield* f.credential(yield* SpaceClient, ref);
          }).pipe(
            Effect.provide(readers.get(did)),
            Effect.mapError(spaceReadFailure),
          );
          const as =
            f.session && repo !== undefined
              ? yield* sessionFor(did, ref, repo)
              : undefined;
          if (as === undefined || !f.session) {
            yield* Effect.annotateCurrentSpan("via", "credential");
            return yield* viaCredential;
          }
          yield* Effect.annotateCurrentSpan("via", "session");
          return yield* f
            .session(as, ref)
            .pipe(
              Effect.catchTag("SessionExpired", (e) =>
                e.did === did ? Effect.fail(e) : viaCredential,
              ),
            );
        }).pipe(
          Effect.withSpan(`SpaceReads.${name}`, {
            attributes: { did, space, ...attributes },
          }),
        );

      return SpaceReads.of({
        getRecord: (did, space, repo, collection, rkey) =>
          read(
            "getRecord",
            did,
            space,
            repo,
            { repo, collection, rkey },
            {
              session: (as, ref) =>
                habitat
                  .xrpc(as, com.atproto.space.getRecord.main, {
                    params: {
                      space: ref.toString(),
                      repo: repo as DidString,
                      collection: collection as NsidString,
                      rkey: rkey as RecordKeyString,
                    },
                  })
                  .pipe(
                    Effect.map(
                      (body) =>
                        body.value as Record<string, unknown> | undefined,
                    ),
                    Effect.catchTag("HabitatError", (e) =>
                      e.error === "RecordNotFound"
                        ? Effect.succeed(undefined)
                        : Effect.fail(e),
                    ),
                  ),
              credential: (client, ref) =>
                client
                  .getRecord(ref, repo as DidString, collection, rkey)
                  .pipe(
                    Effect.map(
                      (res) =>
                        res?.body.value as Record<string, unknown> | undefined,
                    ),
                  ),
            },
          ),
        listRecords: (did, space, repo, collection) =>
          read(
            "listRecords",
            did,
            space,
            repo,
            { repo, collection },
            {
              session: (as, ref) =>
                allPages((cursor) =>
                  habitat
                    .xrpc(as, com.atproto.space.listRecords.main, {
                      params: {
                        space: ref.toString(),
                        repo: repo as DidString,
                        collection: collection as NsidString,
                        limit: 1000,
                        cursor,
                      },
                    })
                    .pipe(Effect.map((page) => [page.records, page.cursor])),
                ),
              credential: (client, ref) =>
                allPages((cursor) =>
                  client
                    .listRecords(ref, repo as DidString, collection, cursor)
                    .pipe(Effect.map((page) => [page.records, page.cursor])),
                ),
            },
          ),
        listWriters: (did, space) =>
          read(
            "listWriters",
            did,
            space,
            undefined,
            {},
            {
              credential: (client, ref) =>
                allPages((cursor) =>
                  client
                    .listWriters(ref, cursor)
                    .pipe(Effect.map((page) => [page.repos, page.cursor])),
                ),
            },
          ),
        getBlob: (did, space, repo, cid) =>
          read(
            "getBlob",
            did,
            space,
            repo,
            { repo, cid },
            {
              session: (as, ref) =>
                habitat.getBlob(as, ref.toString(), repo, cid),
              credential: (client, ref) =>
                client.getBlob(ref, repo as DidString, cid),
            },
          ),
      });
    }),
  ).pipe(Layer.provide(sharedLayer()));
}

// originOf is url's origin, or undefined for none or one that doesn't
// parse.
function originOf(url: string | undefined): string | undefined {
  if (!url) return undefined;
  try {
    return new URL(url).origin;
  } catch {
    return undefined;
  }
}

// sharedLayer is what every reader in a request shares: the config, the
// cache of resolved DID documents, and the notification token key.
function sharedLayer() {
  const config = Layer.unwrap(
    Effect.gen(function* () {
      const oauth = yield* OAuth;
      // The resolver sign-in uses, so the test bed's direct resolution
      // (APP_HANDLE_RESOLVER) applies here too. Read off the OAuth service
      // only when a DID is resolved, so a request that reads nothing doesn't
      // build an OAuth client for it.
      const identityResolver: NonNullable<
        SpaceSyncOptions["identityResolver"]
      > = {
        resolve: (input, options) =>
          oauth.identityResolver.resolve(input, options),
      };
      return spaceSyncConfigLayer({ identityResolver, requestRetries: 0 });
    }),
  );
  return Layer.mergeAll(Identity.layer, NotifyToken.layer).pipe(
    Layer.provideMerge(config),
  );
}

// readerLayer is the SpaceClient that reads as did. It is built fresh, so
// its credential cache and delegation source are did's alone, while the
// DID documents it resolves come from the request's shared Identity.
function readerLayer(did: string) {
  return Layer.fresh(
    SpaceClient.layer.pipe(
      Layer.provide(Credentials.layer),
      Layer.provide(delegationAs(did)),
    ),
  );
}

// delegationAs mints delegation tokens with did's own session. A failure
// keeps the Habitat error it came from as its cause, so spaceReadFailure can
// hand it back: an expired session still signs the member out.
function delegationAs(did: string) {
  return Layer.effect(
    DelegationSource,
    Effect.gen(function* () {
      const habitat = yield* Habitat;
      return DelegationSource.of({
        issue: (space) =>
          habitat
            .call<{
              token: string;
            }>(did, "com.atproto.space.getDelegationToken", "GET", { space })
            .pipe(
              Effect.map((r) => r.token),
              Effect.mapError(
                (cause) =>
                  new CredentialError({
                    space,
                    reason:
                      cause._tag === "HabitatError" &&
                      (cause.status === 0 || cause.status >= 500)
                        ? "Transport"
                        : "NoDelegation",
                    message: cause.message,
                    cause,
                  }),
              ),
            ),
      });
    }),
  );
}

// allPages follows a listing's cursor to its end, stopping if a host
// repeats one.
const allPages = <A, E>(
  page: (
    cursor: string | undefined,
  ) => Effect.Effect<readonly [ReadonlyArray<A>, string | undefined], E>,
) =>
  Effect.gen(function* () {
    const items: A[] = [];
    const seen = new Set<string>();
    let cursor: string | undefined;
    do {
      const [batch, next] = yield* page(cursor);
      items.push(...batch);
      cursor = next;
      if (cursor !== undefined && seen.has(cursor)) break;
      if (cursor !== undefined) seen.add(cursor);
    } while (cursor);
    return items;
  });

const CREDENTIAL_STATUS: Record<CredentialError["reason"], number> = {
  SpaceNotFound: 404,
  SpaceDeleted: 410,
  NotAuthorized: 403,
  NoDelegation: 401,
  Transport: 502,
};

// spaceReadFailure turns a space read's failure into the app's own: the
// delegation's own failure when that is what went wrong, a credential the
// authority refused (or a space it doesn't know) as the status it means,
// and the repo host's answer as itself.
function spaceReadFailure(
  error: SpaceCallError | InvalidSpaceRefError,
): SpaceReadError {
  switch (error._tag) {
    case "CredentialError":
      if (
        error.cause instanceof SessionExpired ||
        error.cause instanceof HabitatError
      ) {
        return error.cause;
      }
      return new HabitatError({
        nsid: "com.atproto.space.authorizeSpaceSync",
        status: CREDENTIAL_STATUS[error.reason],
        error: error.reason,
        message: error.message,
      });
    case "XrpcError":
      return new HabitatError({
        nsid: error.method,
        status: error.status,
        error: error.error,
        message: error.message,
      });
    case "InvalidSpaceRefError":
      return new HabitatError({
        nsid: "com.atproto.space",
        status: 502,
        message: `invalid space ${error.space}`,
      });
  }
}

// readRepoRecord reads one record from repo's own host as did, or undefined
// if the repo has no such record.
export const readRepoRecord = (
  did: string,
  space: string,
  repo: string,
  collection: string,
  rkey: string,
) => SpaceReads.use((r) => r.getRecord(did, space, repo, collection, rkey));

// readRepoRecordIfReadable is readRepoRecord, but a record that isn't there
// or can't be read by did (a 4xx) comes back undefined instead of failing.
// An expired session, or a host failing, still fails.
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
) => SpaceReads.use((r) => r.listRecords(did, space, repo, collection));

// listSpaceWriters lists the space's writers from the authority's host, as
// did.
export const listSpaceWriters = (did: string, space: string) =>
  SpaceReads.use((r) => r.listWriters(did, space));

// readRepoBlob reads a blob from repo's own host, as did.
export const readRepoBlob = (
  did: string,
  space: string,
  repo: string,
  cid: string,
) => SpaceReads.use((r) => r.getBlob(did, space, repo, cid));
