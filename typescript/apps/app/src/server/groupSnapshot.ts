import { Cache, Context, Effect, Layer } from "effect";
import * as atgrp from "internal/atgrp";
import {
  SpaceReads,
  type SpaceReadError,
  type SpaceReadsService,
} from "./spaceReads";

// A group's roles and roster as one member sees them, read from the group's
// members space once per request however many times the request asks. The
// roster, the member count, what the member may do and how many members hold
// each role are all derived from it (./groups.ts, ./fns). pear stays the
// authority: every write is checked there again.
//
// Each part is read when first asked for. A member's confirmation lives in
// their own repo, on their own PDS, so confirming the roster is a read per
// member, which what needs only who holds which roles (access, assigning
// roles, inviting) skips.
export interface GroupSnapshot {
  // The group's role records.
  readonly roles: Effect.Effect<ReadonlyArray<atgrp.Role>, SpaceReadError>;
  // The group's membership records: who holds which roles. confirmed is
  // false on every one; see confirmedMemberships.
  readonly memberships: Effect.Effect<
    ReadonlyArray<atgrp.Membership>,
    SpaceReadError
  >;
  // memberships, each with whether the member confirmed it.
  readonly confirmedMemberships: Effect.Effect<
    ReadonlyArray<atgrp.Membership>,
    SpaceReadError
  >;
}

export class GroupSnapshots extends Context.Service<
  GroupSnapshots,
  {
    // get is org's snapshot as read by did.
    readonly get: (did: string, org: string) => Effect.Effect<GroupSnapshot>;
  }
>()("app/GroupSnapshots") {
  // layer keeps each snapshot for as long as the layer lives (a request;
  // see RequestLayer in ./effect/layers.ts).
  static readonly layer = Layer.effect(
    GroupSnapshots,
    Effect.gen(function* () {
      const reads = yield* SpaceReads;
      const snapshots = yield* Cache.make({
        capacity: 64,
        lookup: (key: string) => {
          const [did, org] = key.split(" ");
          return snapshotOf(reads, did, org);
        },
      });
      return GroupSnapshots.of({
        get: (did, org) => Cache.get(snapshots, `${did} ${org}`),
      });
    }),
  );
}

// groupSnapshot is org's snapshot as read by did.
export const groupSnapshot = (did: string, org: string) =>
  GroupSnapshots.use((s) => s.get(did, org));

const snapshotOf = Effect.fnUntraced(function* (
  reads: SpaceReadsService,
  did: string,
  org: string,
) {
  const space = atgrp.membersSpace(org);
  // The group's own records in its members space, which members may read.
  const list = (collection: string) =>
    reads.listRecords(did, space, org, collection).pipe(
      Effect.map((records) =>
        records.map((r) => ({
          rkey: r.rkey,
          value: (r.value ?? {}) as Record<string, unknown>,
        })),
      ),
    );
  const roles = yield* Effect.cached(
    list(atgrp.ROLE_COLLECTION).pipe(
      Effect.map((records) => records.map(atgrp.readRole)),
    ),
  );
  const records = yield* Effect.cached(list(atgrp.MEMBERSHIP_COLLECTION));
  const confirmedMemberships = yield* Effect.cached(
    records.pipe(
      Effect.flatMap((ms) =>
        Effect.forEach(ms, (m) => confirmationOf(reads, did, space, m.rkey), {
          concurrency: 8,
        }).pipe(Effect.map((cs) => atgrp.readMemberships(ms, cs.flat()))),
      ),
    ),
  );
  return {
    roles,
    memberships: records.pipe(
      Effect.map((ms) => atgrp.readMemberships(ms, [])),
    ),
    confirmedMemberships,
  } satisfies GroupSnapshot;
});

// confirmationOf reads member's confirmation, which is their own record, so
// from their repo's host (their PDS) rather than the group's instance. One
// that can't be read leaves the member unconfirmed.
const confirmationOf = (
  reads: SpaceReadsService,
  did: string,
  space: string,
  member: string,
) =>
  reads
    .getRecord(did, space, member, atgrp.CONFIRMATION_COLLECTION, "self")
    .pipe(
      Effect.map((value) =>
        value === undefined ? [] : [{ rkey: "self", repo: member, value }],
      ),
      Effect.catch((e) =>
        Effect.logWarning("reading a confirmation failed", {
          member,
          error: String(e),
        }).pipe(Effect.as([])),
      ),
    );
