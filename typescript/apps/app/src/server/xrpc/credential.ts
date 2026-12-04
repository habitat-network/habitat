import type { l } from "@atproto/lex";
import type { DidString, SpaceRef, SpaceRefString } from "@atproto/syntax";
import { com } from "api";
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
import { OAuth } from "@/server/effect/services";
import type { XrpcClient } from "./client";
import { type CallError, HabitatError, SessionExpired } from "./errors";
import { allPages, type ListedRecord, type SpaceRecords } from "./records";

// The space-credential route: reads made with a space credential the
// space's authority issues against a delegation token from the reader's
// own PDS. It is the narrow exception to reading with an OAuth session
// (./records.ts), used in exactly four places:
//
// - listWriters, which takes nothing else, on every host;
// - the inviting groups' invite records in a member's own inbox, read as
//   the member;
// - a blob in a repo the space's authority doesn't host (a member on an
//   outside PDS);
// - reads of a group the app holds no session for (membership bootstrap,
//   names on the Organizations page, the admin check before connecting).
//
// It goes through internal/spaceSync's SpaceClient, one per reader for the
// layer's lifetime (a request), so a space's credential is minted once per
// reader however many reads use it.

export type Writer = com.atproto.space.listWriters.$OutputBody["repos"][number];

export interface CredentialReads {
  // records reads repo's records with the reader's credential.
  readonly records: (repo: DidString) => Pick<SpaceRecords, "get" | "list">;
  // listWriters lists the space's writers, from the authority's host.
  readonly listWriters: (
    space: SpaceRefString,
  ) => Effect.Effect<ReadonlyArray<Writer>, CallError>;
  // getBlob reads a blob from repo's own host, checked against cid.
  readonly getBlob: (
    space: SpaceRefString,
    repo: DidString,
    cid: string,
  ) => Effect.Effect<Uint8Array, CallError>;
}

export class SpaceCredentials extends Context.Service<
  SpaceCredentials,
  {
    // as reads with reader's credential, its delegation token minted with
    // reader.
    readonly as: (reader: XrpcClient) => CredentialReads;
  }
>()("app/SpaceCredentials") {
  static readonly layer = Layer.effect(
    SpaceCredentials,
    Effect.gen(function* () {
      // The client each reader's delegations are minted with: the latest
      // one asked for, by DID.
      const clients = new Map<string, XrpcClient>();
      const readers = yield* LayerMap.make(
        (did: string) => readerLayer(() => clients.get(did)!),
        { idleTimeToLive: Duration.infinity },
      );

      const as = (reader: XrpcClient): CredentialReads => {
        clients.set(reader.did, reader);
        // read makes one read with reader's SpaceClient.
        const read = <A>(
          name: string,
          space: SpaceRefString,
          attributes: Record<string, string>,
          f: (
            client: SpaceClient["Service"],
            ref: SpaceRef,
          ) => Effect.Effect<A, SpaceCallError>,
        ): Effect.Effect<A, CallError> =>
          Effect.gen(function* () {
            const ref = yield* parseSpaceRef(space);
            return yield* f(yield* SpaceClient, ref);
          }).pipe(
            Effect.provide(readers.get(reader.did)),
            Effect.mapError(spaceReadFailure),
            Effect.withSpan(`SpaceCredentials.${name}`, {
              attributes: { did: reader.did, space, ...attributes },
            }),
          );

        return {
          records: (repo) => ({
            get: <R extends l.RecordSchema>(
              schema: R,
              at: { space: SpaceRefString; rkey: string },
            ) =>
              read(
                "getRecord",
                at.space,
                { repo, collection: schema.$type, rkey: at.rkey },
                (client, ref) =>
                  client.getRecord(ref, repo, schema.$type, at.rkey),
              ).pipe(
                Effect.flatMap((res) => {
                  if (!res) return Effect.succeed(undefined);
                  const parsed = schema.safeParse(res.body.value);
                  return parsed.success
                    ? Effect.succeed(parsed.value as l.InferOutput<R>)
                    : Effect.fail(
                        new HabitatError({
                          nsid: "com.atproto.space.getRecord",
                          status: 502,
                          error: "InvalidRecord",
                          message: `${res.body.uri} is not a valid ${schema.$type}: ${parsed.reason.message}`,
                        }),
                      );
                }),
              ),
            list: <R extends l.RecordSchema>(
              schema: R,
              space: SpaceRefString,
            ) =>
              read(
                "listRecords",
                space,
                { repo, collection: schema.$type },
                (client, ref) =>
                  allPages((cursor) =>
                    client
                      .listRecords(ref, repo, schema.$type, cursor)
                      .pipe(
                        Effect.map(
                          (page) => [page.records, page.cursor] as const,
                        ),
                      ),
                  ),
              ).pipe(
                Effect.map((records) => {
                  const out: ListedRecord<l.InferOutput<R>>[] = [];
                  for (const record of records) {
                    const parsed = schema.safeParse(record.value);
                    if (parsed.success) {
                      out.push({
                        rkey: record.rkey,
                        cid: record.cid,
                        value: parsed.value as l.InferOutput<R>,
                      });
                    }
                  }
                  return out;
                }),
              ),
          }),
          listWriters: (space) =>
            read("listWriters", space, {}, (client, ref) =>
              allPages((cursor) =>
                client
                  .listWriters(ref, cursor)
                  .pipe(
                    Effect.map((page) => [page.repos, page.cursor] as const),
                  ),
              ),
            ),
          getBlob: (space, repo, cid) =>
            read("getBlob", space, { repo, cid }, (client, ref) =>
              client.getBlob(ref, repo, cid),
            ),
        };
      };

      return SpaceCredentials.of({ as });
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

// readerLayer is the SpaceClient that reads as one reader. It is built
// fresh, so its credential cache and delegation source are the reader's
// alone, while the DID documents it resolves come from the shared Identity.
function readerLayer(reader: () => XrpcClient) {
  return Layer.fresh(
    SpaceClient.layer.pipe(
      Layer.provide(Credentials.layer),
      Layer.provide(delegationAs(reader)),
    ),
  );
}

// delegationAs mints delegation tokens with the reader's own session. A
// failure keeps the call's error as its cause, so spaceReadFailure can hand
// it back: an expired session still signs the member out.
function delegationAs(reader: () => XrpcClient) {
  return Layer.succeed(
    DelegationSource,
    DelegationSource.of({
      issue: (space) =>
        reader()
          .call(com.atproto.space.getDelegationToken.main, {
            params: { space: space as SpaceRefString },
          })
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
    }),
  );
}

const CREDENTIAL_STATUS: Record<CredentialError["reason"], number> = {
  SpaceNotFound: 404,
  SpaceDeleted: 410,
  NotAuthorized: 403,
  NoDelegation: 401,
  Transport: 502,
};

// spaceReadFailure turns a credential read's failure into the app's own:
// the delegation's own failure when that is what went wrong, a credential
// the authority refused (or a space it doesn't know) as the status it
// means, and the repo host's answer as itself.
function spaceReadFailure(
  error: SpaceCallError | InvalidSpaceRefError,
): CallError {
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
