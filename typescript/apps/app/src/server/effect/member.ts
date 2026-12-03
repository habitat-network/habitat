import { SpaceRef, type DidString, type NsidString } from "@atproto/syntax";
import { com } from "api";
import { Context, Effect } from "effect";
import type { AppSessionData } from "@/server/session";
import { NotAMember, NotSignedIn } from "./errors";
import {
  connectedOrgNames,
  isMemberOf,
  orgsOf,
  reconcileMemberships,
} from "@/db";
import * as atgrp from "internal/atgrp";
import { readRepoRecordIfReadable } from "@/server/spaceReads";
import { OrgStreams } from "@/server/stream";
import { Database, Habitat } from "./services";

// Request-scoped services: what runEffect (./run.ts) reads off the request
// before running a server function's Effect.

// CurrentSession is the request's session cookie.
export class CurrentSession extends Context.Service<
  CurrentSession,
  {
    readonly data: AppSessionData;
    readonly update: (patch: Partial<AppSessionData>) => Effect.Effect<void>;
    readonly clear: Effect.Effect<void>;
  }
>()("app/CurrentSession") {}

// currentMember is the signed-in member's DID, failing with NotSignedIn when
// the request has no session.
export const currentMember = Effect.gen(function* () {
  const session = yield* CurrentSession;
  if (!session.data.did) return yield* new NotSignedIn();
  return session.data.did as DidString;
});

// membershipIn reads did's own membership record in org's org.atgrp members
// space, which the group writes and is the authority on whether did belongs
// to it: null when there is none (never a member, left, or removed) or did
// may not read it. Any other failure (the group's host down) must not read
// as "not a member", so it fails.
const membershipIn = Effect.fn("membershipIn")(function* (
  did: DidString,
  org: string,
) {
  const space = atgrp.membersSpace(org);
  const value = yield* readRepoRecordIfReadable(
    did,
    space,
    org,
    atgrp.MEMBERSHIP_COLLECTION,
    did,
  );
  if (value === undefined) return null;
  const { roles, createdAt } = value as {
    roles?: unknown;
    createdAt?: unknown;
  };
  return {
    orgDid: org,
    space,
    roles: Array.isArray(roles)
      ? roles.filter((x): x is string => typeof x === "string")
      : [],
    createdAt: typeof createdAt === "string" ? createdAt : null,
  };
});

// confirmedMemberships asks pear which groups did belongs to, with the
// roles it holds in each. pear's listSpaces returns every members space the
// member ever wrote into, which includes groups they've left or been removed
// from, so each candidate is confirmed by its membership record
// (membershipIn).
const confirmedMemberships = Effect.fn("confirmedMemberships")(function* (
  did: DidString,
) {
  const habitat = yield* Habitat;
  const body = yield* habitat.xrpc(did, com.atproto.space.listSpaces.main, {
    params: { spaceType: atgrp.MEMBERS_SPACE_TYPE as NsidString },
  });
  const candidates = [
    ...new Set(
      body.spaces.map((s) => SpaceRef.parse(s.space).spaceDid as string),
    ),
  ];
  const found = yield* Effect.forEach(
    candidates,
    (org) => membershipIn(did, org),
    { concurrency: 8 },
  );
  return found.filter((f) => f !== null);
});

// refreshMemberships is the bootstrap: it asks pear which groups the member
// belongs to and makes their rows in the memberships table match. It runs
// when the member signs in, joins or creates a group. Every later change (a
// member removed, a role changed) to a connected group's roster arrives
// through the group's stream instead of being re-asked, so this also wakes
// each connected group's stream.
export const refreshMemberships = Effect.fn("refreshMemberships")(function* () {
  const did = yield* currentMember;
  const db = yield* Database;
  const found = yield* confirmedMemberships(did);
  yield* Effect.promise(() => reconcileMemberships(db, did, found));
  yield* wakeConnected(found.map((f) => f.orgDid));
  return found.map((f) => f.orgDid as DidString);
});

// wakeConnected wakes the streams of those of orgs this deployment is
// connected to, without waiting for them.
const wakeConnected = Effect.fn("wakeConnected")(function* (
  orgs: readonly string[],
) {
  const db = yield* Database;
  const streams = yield* OrgStreams;
  const connected = yield* Effect.promise(() =>
    connectedOrgNames(db, [...orgs]),
  );
  yield* Effect.forEach([...connected.keys()], (org) => streams.wake(org), {
    discard: true,
  });
});

// myOrgs lists the groups the member belongs to, as last synced (see
// refreshMemberships for how the list starts). Opening the app wakes each
// connected group's stream, which brings the rows up to date behind the
// answer.
export const myOrgs = Effect.fn("myOrgs")(function* () {
  const did = yield* currentMember;
  const db = yield* Database;
  const orgs = yield* Effect.promise(() => orgsOf(db, did));
  yield* wakeConnected(orgs);
  return orgs as DidString[];
});

// requireOrg checks the signed-in member belongs to org, the gate every
// group-scoped server function starts with. It reads the memberships table
// alone, as last synced, so the app is eventually consistent: a member
// removed is refused once the group's stream has delivered the removal. It
// never waits on the stream: it wakes it, and the stream catches D1 up in
// the background. A stream that can't start because pear refuses the
// group's session disconnects the group (see SessionHost), and the
// member's next request is sent to reconnect it.
export const requireOrg = Effect.fn("requireOrg")(function* (org: string) {
  const did = yield* currentMember;
  const db = yield* Database;
  const streams = yield* OrgStreams;
  yield* streams.wake(org);
  if (!(yield* Effect.promise(() => isMemberOf(db, org, did)))) {
    return yield* new NotAMember({ org });
  }
  return { did, org: org as DidString };
});
