import type { l } from "@atproto/lex";
import type { DidString, SpaceRefString } from "@atproto/syntax";
import { com } from "api";
import { Effect } from "effect";
import { isConnectedOrg } from "@/db";
import { Database } from "@/server/effect/services";
import { Xrpc, type XrpcClient } from "@/server/xrpc/client";
import {
  type CredentialReads,
  SpaceCredentials,
} from "@/server/xrpc/credential";
import type { CallError } from "@/server/xrpc/errors";
import { type RecordAt, spaceRecords } from "@/server/xrpc/records";

// fromGroup is the one place that chooses how a group's own repo is read,
// in a space the group is the authority of, on reader's behalf:
//
// - a connected group: as the group, with its one session;
// - otherwise, or when that session has lapsed: with reader's space
//   credential (membership bootstrap, names on the Organizations page, the
//   admin check before connecting).
//
// Not for spaces the group writes into but doesn't own (a member's inbox):
// pear refuses the group there.
const fromGroup = Effect.fn("fromGroup")(function* <A>(
  org: DidString,
  reader: DidString,
  asGroup: (group: XrpcClient) => Effect.Effect<A, CallError>,
  withCredential: (credential: CredentialReads) => Effect.Effect<A, CallError>,
) {
  const db = yield* Database;
  const xrpc = yield* Xrpc;
  const credentials = yield* SpaceCredentials;
  const fallback = Effect.suspend(() =>
    withCredential(credentials.as(xrpc.asUser(reader))),
  );
  const connected = yield* Effect.promise(() => isConnectedOrg(db, org));
  if (!connected) return yield* fallback;
  return yield* asGroup(xrpc.asGroup(org)).pipe(
    Effect.catchTag("SessionExpired", (e) =>
      e.did === org ? fallback : Effect.fail(e),
    ),
  );
});

// groupRecords reads records from the group's own repo on reader's behalf.
export const groupRecords = (org: DidString, reader: DidString) => ({
  get: <R extends l.RecordSchema>(schema: R, at: RecordAt) =>
    fromGroup(
      org,
      reader,
      (group) => spaceRecords(group).get(schema, at),
      (credential) => credential.records(org).get(schema, at),
    ),
  list: <R extends l.RecordSchema>(schema: R, space: SpaceRefString) =>
    fromGroup(
      org,
      reader,
      (group) => spaceRecords(group).list(schema, space),
      (credential) => credential.records(org).list(schema, space),
    ),
});

// groupBlob reads a blob from the group's own repo in space, on reader's
// behalf.
export const groupBlob = (
  org: DidString,
  reader: DidString,
  space: SpaceRefString,
  cid: string,
) =>
  fromGroup(
    org,
    reader,
    (group) =>
      group.call(com.atproto.space.getBlob.main, {
        params: { space, repo: org, cid },
      }),
    (credential) => credential.getBlob(space, org, cid),
  );
