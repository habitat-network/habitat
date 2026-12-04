import {
  isValidDid,
  SpaceRef,
  type DidString,
  type NsidString,
} from "@atproto/syntax";
import { com, org as lex } from "api";
import { Effect } from "effect";
import * as atgrp from "internal/atgrp";
import {
  connectedOrgNames,
  deleteMembership,
  isMemberOf,
  orgsOf,
  reconcileMemberships,
  upsertMembership,
} from "@/db";
import { NotAMember, OrgNotConnected } from "@/server/effect/errors";
import { currentMember, Database } from "@/server/effect/services";
import { GroupHosts } from "@/server/hosts/groupHosts";
import { Xrpc } from "@/server/xrpc/client";
import { spaceRecords } from "@/server/xrpc/records";
import { requireConnected } from "./connection";
import { groupRecords } from "./reader";

// The gate on group-scoped calls. Membership is checked with the group's
// host when the member enters a group (enterOrg: the g.$org layout's
// getGroup), and every other group-scoped call is admitted from the
// memberships index (requireOrg), which the group's stream keeps current.
// Both touch the group's stream and never wait on it.
//
// Accepted consequence: a member removed while the stream is down keeps
// access until the stream catches up or they next enter the group.

// OrgContext is who is asking and the group they're asking about.
export interface OrgContext {
  readonly did: DidString;
  readonly org: DidString;
}

// validOrg is org as a DID; anything else names no group the member is in.
const validOrg = (org: string) =>
  isValidDid(org)
    ? Effect.succeed(org as DidString)
    : Effect.fail(new NotAMember({ org }));

// enterOrg is the authoritative check, made when the member switches to a
// group: one getRecord of their membership record, as the group. It makes
// their memberships row match: upserted with its roles, or deleted when the
// record is gone (and the member refused). Any other failure (pear down, a
// refused read, a 5xx) fails the call and leaves the row alone: pear
// reports a refused read as SpaceNotFound, so reading it as "not a member"
// would evict every member when the connecting admin loses their roles.
export const enterOrg = Effect.fn("enterOrg")(function* (org: string) {
  const did = yield* currentMember;
  const group = yield* validOrg(org);
  yield* requireConnected(group);
  const hosts = yield* GroupHosts;
  yield* hosts.touch(group);
  const xrpc = yield* Xrpc;
  const db = yield* Database;
  const record = yield* spaceRecords(xrpc.asGroup(group))
    .get(lex.atgrp.membership.main, {
      space: atgrp.membersSpace(group),
      rkey: did,
    })
    .pipe(
      // The group's session lapsed: it needs connecting again, which has
      // nothing to do with the member's own sign-in.
      Effect.mapError((e) =>
        e._tag === "SessionExpired" && e.did === group
          ? new OrgNotConnected({ org: group })
          : e,
      ),
    );
  if (!record) {
    yield* Effect.promise(() => deleteMembership(db, group, did));
    return yield* new NotAMember({ org: group });
  }
  yield* Effect.promise(() =>
    upsertMembership(db, {
      orgDid: group,
      memberDid: did,
      roles: record.roles,
    }),
  );
  return { did, org: group } satisfies OrgContext;
});

// requireOrg is the gate every other group-scoped call starts with: the
// member's memberships row admits them with no call to pear. With no row
// (they joined a moment ago, or the index lags) the enterOrg check runs
// once before refusing. It doesn't check the group is connected: a call
// made as the group fails OrgNotConnected on its own.
export const requireOrg = Effect.fn("requireOrg")(function* (org: string) {
  const did = yield* currentMember;
  const group = yield* validOrg(org);
  const hosts = yield* GroupHosts;
  yield* hosts.touch(group);
  const db = yield* Database;
  if (yield* Effect.promise(() => isMemberOf(db, group, did))) {
    return { did, org: group } satisfies OrgContext;
  }
  return yield* enterOrg(group);
});

// refreshMemberships is the bootstrap: it asks the member's PDS which
// groups' members spaces they write in, confirms each by reading their
// membership record, and makes their rows in the memberships table match.
// Every later change to a connected group's roster arrives through the
// group's stream, so this also touches each connected group's stream.
export const refreshMemberships = Effect.fn("refreshMemberships")(function* () {
  const did = yield* currentMember;
  const db = yield* Database;
  const xrpc = yield* Xrpc;
  const hosts = yield* GroupHosts;
  const body = yield* xrpc.asUser(did).call(com.atproto.space.listSpaces.main, {
    params: { spaceType: atgrp.MEMBERS_SPACE_TYPE as NsidString },
  });
  const candidates = [
    ...new Set(
      body.spaces.map((s) => SpaceRef.parse(s.space).spaceDid as DidString),
    ),
  ];
  const found = yield* Effect.forEach(
    candidates,
    (org) =>
      Effect.gen(function* () {
        const records = yield* groupRecords(org, did);
        const record = yield* records
          .get(lex.atgrp.membership.main, {
            space: atgrp.membersSpace(org),
            rkey: did,
          })
          .pipe(
            // A credential the group refuses, or a space that's gone:
            // they're no longer a member. Any other failure (the group's
            // host down) must not read as "left every group", so it fails.
            Effect.catchTag("HabitatError", (e) =>
              [403, 404, 410].includes(e.status)
                ? Effect.succeed(undefined)
                : Effect.fail(e),
            ),
          );
        return record
          ? {
              orgDid: org,
              space: atgrp.membersSpace(org),
              roles: record.roles,
            }
          : null;
      }),
    { concurrency: 8 },
  );
  const confirmed = found.filter((f) => f !== null);
  yield* Effect.promise(() => reconcileMemberships(db, did, confirmed));
  const connected = yield* Effect.promise(() =>
    connectedOrgNames(
      db,
      confirmed.map((f) => f.orgDid),
    ),
  );
  yield* Effect.forEach(
    [...connected.keys()],
    (org) => hosts.touch(org as DidString),
    { concurrency: "unbounded", discard: true },
  );
  return confirmed.map((f) => f.orgDid);
});

// myOrgs lists the groups the member belongs to, from the memberships
// index; a member with none yet (just signed in, or just joined) is
// bootstrapped from their PDS. The OAuth callback and the Organizations
// page refresh it.
export const myOrgs = Effect.fn("myOrgs")(function* () {
  const did = yield* currentMember;
  const db = yield* Database;
  const orgs = yield* Effect.promise(() => orgsOf(db, did));
  if (orgs.length === 0) return yield* refreshMemberships();
  return orgs as DidString[];
});
