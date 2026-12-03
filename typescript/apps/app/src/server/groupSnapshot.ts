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
// each role are all derived from it (./groups.ts, ./fns). The group's own
// membership records are the roster: a member's confirmation in their own
// repo isn't read. pear stays the authority: every write is checked there
// again.
export interface GroupSnapshot {
  // The group's role records.
  readonly roles: Effect.Effect<ReadonlyArray<atgrp.Role>, SpaceReadError>;
  // The group's membership records: who holds which roles.
  readonly memberships: Effect.Effect<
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
  const memberships = yield* Effect.cached(
    list(atgrp.MEMBERSHIP_COLLECTION).pipe(
      Effect.map((ms) => atgrp.readMemberships(ms, [])),
    ),
  );
  return { roles, memberships } satisfies GroupSnapshot;
});
