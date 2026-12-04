import type { l } from "@atproto/lex";
import type { DidString, SpaceRefString } from "@atproto/syntax";
import { com } from "api";
import { Effect } from "effect";
import { isConnectedOrg } from "@/db";
import { Database } from "@/server/effect/services";
import { Xrpc } from "@/server/xrpc/client";
import { SpaceCredentials } from "@/server/xrpc/credential";
import type { CallError } from "@/server/xrpc/errors";
import {
  type RecordAt,
  type SpaceRecords,
  spaceRecords,
} from "@/server/xrpc/records";

// groupRecords is the one place that chooses how a group's own repo is read,
// in a space the group is the authority of, on reader's behalf:
//
// - a connected group: as the group, with its one session;
// - otherwise, or when that session has lapsed: with reader's space
//   credential (the credential route's fourth use: membership bootstrap,
//   names on the Organizations page, the admin check before connecting).
//
// Not for spaces the group writes into but doesn't own (a member's inbox):
// pear refuses the group there.
export const groupRecords = Effect.fn("groupRecords")(function* (
  org: DidString,
  reader: DidString,
) {
  const db = yield* Database;
  const xrpc = yield* Xrpc;
  const credentials = yield* SpaceCredentials;
  const viaCredential = () => credentials.as(xrpc.asUser(reader)).records(org);
  const connected = yield* Effect.promise(() => isConnectedOrg(db, org));
  if (!connected) return viaCredential();
  const asGroup = spaceRecords(xrpc.asGroup(org));
  // A lapsed group session falls back to the credential, so a broken
  // connection doesn't fail a member's read.
  const orCredential = <A>(
    read: Effect.Effect<A, CallError>,
    fallback: () => Effect.Effect<A, CallError>,
  ) =>
    read.pipe(
      Effect.catchTag("SessionExpired", (e) =>
        e.did === org ? fallback() : Effect.fail(e),
      ),
    );
  const records: Pick<SpaceRecords, "get" | "list"> = {
    get: <R extends l.RecordSchema>(schema: R, at: RecordAt) =>
      orCredential(asGroup.get(schema, at), () =>
        viaCredential().get(schema, at),
      ),
    list: <R extends l.RecordSchema>(schema: R, space: SpaceRefString) =>
      orCredential(asGroup.list(schema, space), () =>
        viaCredential().list(schema, space),
      ),
  };
  return records;
});

// groupBlob reads a blob from the group's own repo in space, on reader's
// behalf, choosing the route as groupRecords does.
export const groupBlob = Effect.fn("groupBlob")(function* (
  org: DidString,
  reader: DidString,
  space: SpaceRefString,
  cid: string,
) {
  const db = yield* Database;
  const xrpc = yield* Xrpc;
  const credentials = yield* SpaceCredentials;
  const viaCredential = () =>
    credentials.as(xrpc.asUser(reader)).getBlob(space, org, cid);
  const connected = yield* Effect.promise(() => isConnectedOrg(db, org));
  if (!connected) return yield* viaCredential();
  return yield* xrpc
    .asGroup(org)
    .call(com.atproto.space.getBlob.main, {
      params: { space, repo: org, cid },
    })
    .pipe(
      Effect.catchTag("SessionExpired", (e) =>
        e.did === org ? viaCredential() : Effect.fail(e),
      ),
    );
});
