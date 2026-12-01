import type { DidString, SpaceRef } from "@atproto/syntax";
import type { com } from "api";
import { Context, Duration, Effect, Layer, LayerMap } from "effect";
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
import { HabitatError, SessionExpired } from "./effect/errors";
import { Habitat, OAuth } from "./effect/services";

// Reads of space records at the host of the repo that holds them, which for a
// member on another PDS is that PDS rather than the group's Habitat instance:
// a member's own records (their confirmation of a membership) live in their
// own repo, and an invite a group wrote into someone's inbox lives in the
// group's. Each read carries a space credential the space's authority issues
// against a delegation token from the reading DID's PDS, so it reads what
// that DID may read.
//
// The reads go through internal/spaceSync's SpaceClient, built once per
// (request, DID): the DIDs' documents are resolved once per request, and a
// space's credential (and the delegation token behind it) is minted once per
// reader, however many records it reads there.

// SpaceReadError is how a space read fails: SessionExpired when the reader's
// own session has lapsed (minting the delegation token needs it), otherwise
// a HabitatError like the instance's own answer. A record that isn't there or
// can't be read by the caller is a 4xx (see readRepoRecordIfReadable).
export type SpaceReadError = HabitatError | SessionExpired;

type ListedRecord =
  com.atproto.space.listRecords.$OutputBody["records"][number];
type Writer = com.atproto.space.listWriters.$OutputBody["repos"][number];

export interface SpaceReadsService {
  // getRecord reads one record from repo's own host as did, or undefined if
  // the repo has no such record.
  readonly getRecord: (
    did: string,
    space: string,
    repo: string,
    collection: string,
    rkey: string,
  ) => Effect.Effect<Record<string, unknown> | undefined, SpaceReadError>;
  // listRecords lists all of a repo's records in a collection from the
  // repo's own host, as did.
  readonly listRecords: (
    did: string,
    space: string,
    repo: string,
    collection: string,
  ) => Effect.Effect<ReadonlyArray<ListedRecord>, SpaceReadError>;
  // listWriters lists the space's writers, from the authority's host, as did.
  readonly listWriters: (
    did: string,
    space: string,
  ) => Effect.Effect<ReadonlyArray<Writer>, SpaceReadError>;
  // getBlob reads a blob from repo's own host as did, checked against cid.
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
  // layer keeps one SpaceClient per reading DID for as long as the layer
  // lives (a request; see RequestLayer in ./effect/layers.ts).
  static readonly layer = Layer.effect(
    SpaceReads,
    Effect.gen(function* () {
      const readers = yield* LayerMap.make(readerLayer, {
        idleTimeToLive: Duration.infinity,
      });
      // read runs f with the SpaceClient that reads as did, and the space
      // parsed, in a span named for the read.
      const read = <A>(
        name: string,
        did: string,
        space: string,
        attributes: Record<string, string>,
        f: (
          client: SpaceClient["Service"],
          ref: SpaceRef,
        ) => Effect.Effect<A, SpaceCallError>,
      ) =>
        Effect.gen(function* () {
          const ref = yield* parseSpaceRef(space);
          return yield* f(yield* SpaceClient, ref);
        }).pipe(
          Effect.provide(readers.get(did)),
          Effect.mapError(spaceReadFailure),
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
            { repo, collection, rkey },
            (client, ref) =>
              client
                .getRecord(ref, repo as DidString, collection, rkey)
                .pipe(
                  Effect.map(
                    (res) =>
                      res?.body.value as Record<string, unknown> | undefined,
                  ),
                ),
          ),
        listRecords: (did, space, repo, collection) =>
          read("listRecords", did, space, { repo, collection }, (client, ref) =>
            allPages((cursor) =>
              client
                .listRecords(ref, repo as DidString, collection, cursor)
                .pipe(Effect.map((page) => [page.records, page.cursor])),
            ),
          ),
        listWriters: (did, space) =>
          read("listWriters", did, space, {}, (client, ref) =>
            allPages((cursor) =>
              client
                .listWriters(ref, cursor)
                .pipe(Effect.map((page) => [page.repos, page.cursor])),
            ),
          ),
        getBlob: (did, space, repo, cid) =>
          read("getBlob", did, space, { repo, cid }, (client, ref) =>
            client.getBlob(ref, repo as DidString, cid),
          ),
      });
    }),
  ).pipe(Layer.provide(sharedLayer()));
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
