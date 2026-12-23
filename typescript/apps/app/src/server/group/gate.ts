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
import { currentMember, query } from "@/server/effect/services";
import { GroupHosts } from "@/server/hosts/groupHosts";
import { Xrpc } from "@/server/xrpc/client";
import {
  catchWhen,
  isCredentialRefused,
  isNotFound,
} from "@/server/xrpc/errors";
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
// refused read, a 5xx) fails the call and leaves the row alone: the read is
// made as the group, so a refusal (403 NotAuthorized) is of the group's
// session, and reading it as "not a member" would evict every member when the
// connecting admin loses their roles.
export const enterOrg = Effect.fn("enterOrg")(function* (org: string) {
  const did = yield* currentMember;
  const group = yield* validOrg(org);
  yield* requireConnected(group);
  const hosts = yield* GroupHosts;
  yield* hosts.touch(group);
  const xrpc = yield* Xrpc;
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
    yield* query((db) => deleteMembership(db, group, did));
    return yield* new NotAMember({ org: group });
  }
  yield* query((db) =>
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
  if (yield* query((db) => isMemberOf(db, group, did))) {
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
  // Each group is checked on its own, so one group that can't answer (its
  // host down, a refused read, a deleted space) keeps its row as it was and
  // doesn't stop the rest from refreshing.
  const found = yield* Effect.forEach(
    candidates,
    (org) =>
      Effect.gen(function* () {
        const record = yield* groupRecords(org, did)
          .get(lex.atgrp.membership.main, {
            space: atgrp.membersSpace(org),
            rkey: did,
          })
          .pipe(
            // A credential the group refuses this member, or a record or
            // space that's gone: they're no longer a member. Any other 403
            // is the group's own session refused, which keeps the row.
            catchWhen(
              (e) => isNotFound(e) || isCredentialRefused(e),
              () => Effect.succeed(undefined),
            ),
          );
        return record
          ? ({ kind: "member", roles: record.roles } as const)
          : ({ kind: "gone" } as const);
      }).pipe(
        Effect.catch((e) =>
          Effect.logWarning("checking a membership failed", { org }, e).pipe(
            Effect.as({ kind: "unknown" } as const),
          ),
        ),
        Effect.map((result) => ({ org, result })),
      ),
    { concurrency: 8 },
  );
  const confirmed = found.flatMap(({ org, result }) =>
    result.kind === "member"
      ? [{ orgDid: org, space: atgrp.membersSpace(org), roles: result.roles }]
      : [],
  );
  const unknown = found.flatMap(({ org, result }) =>
    result.kind === "unknown" ? [org] : [],
  );
  yield* query((db) => reconcileMemberships(db, did, confirmed, unknown));
  const orgs = (yield* query((db) => orgsOf(db, did))) as DidString[];
  const connected = yield* query((db) => connectedOrgNames(db, orgs));
  yield* Effect.forEach(
    [...connected.keys()],
    (org) => hosts.touch(org as DidString),
    { concurrency: "unbounded", discard: true },
  );
  return orgs;
});

// myOrgs lists the groups the member belongs to, from the memberships
// index; a member with none yet (just signed in, or just joined) is
// bootstrapped from their PDS. The OAuth callback and the Organizations
// page refresh it.
export const myOrgs = Effect.fn("myOrgs")(function* () {
  const did = yield* currentMember;
  const orgs = yield* query((db) => orgsOf(db, did));
  if (orgs.length === 0) return yield* refreshMemberships();
  return orgs as DidString[];
});
