import { SpaceRef, type DidString, type NsidString } from "@atproto/syntax";
import { com } from "api";
import { Context, Effect } from "effect";
import type { AppSessionData } from "@/server/session";
import { NotAMember, NotSignedIn } from "./errors";
import {
  connectedOrgNames,
  deleteMembership,
  isMemberOf,
  orgsOf,
  reconcileMemberships,
  upsertMembership,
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
  const roles = (value as { roles?: unknown }).roles;
  return {
    orgDid: org,
    space,
    roles: Array.isArray(roles)
      ? roles.filter((x): x is string => typeof x === "string")
      : [],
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
// belongs to and makes their rows in the memberships table match. Every
// later change (a member removed, a role changed) to a connected group's
// roster arrives through the group's stream instead of being re-asked, so
// this also makes sure each connected group's stream is running.
export const refreshMemberships = Effect.fn("refreshMemberships")(function* () {
  const did = yield* currentMember;
  const db = yield* Database;
  const streams = yield* OrgStreams;
  const found = yield* confirmedMemberships(did);
  yield* Effect.promise(() => reconcileMemberships(db, did, found));
  yield* Effect.tryPromise(() =>
    connectedOrgNames(
      db,
      found.map((f) => f.orgDid),
    ),
  ).pipe(
    Effect.flatMap((connected) =>
      Effect.forEach([...connected.keys()], (org) => streams.follow(org), {
        concurrency: "unbounded",
        discard: true,
      }),
    ),
    Effect.catch((e) => Effect.logWarning("following groups failed", e)),
  );
  return found.map((f) => f.orgDid as DidString);
});

// myOrgs lists the groups the member belongs to, as last synced; a member
// with none yet (just signed in, or just joined) is bootstrapped from pear.
// A group this deployment isn't connected to has no stream keeping its
// rows current (a removal would never reach them), so while the member
// holds any such group pear is asked again.
export const myOrgs = Effect.fn("myOrgs")(function* () {
  const did = yield* currentMember;
  const db = yield* Database;
  const orgs = yield* Effect.promise(() => orgsOf(db, did));
  if (orgs.length === 0) return yield* refreshMemberships();
  const connected = yield* Effect.promise(() => connectedOrgNames(db, orgs));
  if (orgs.some((org) => !connected.has(org)))
    return yield* refreshMemberships();
  return orgs as DidString[];
});

// requireOrg checks the signed-in member belongs to org, the gate every
// group-scoped server function starts with.
//
// It's also the request made "against" org that starts the org's event
// stream if it isn't running (see ../stream/orgStream.ts), and the stream
// runs first: the synced memberships table only answers once it's caught
// up, so a member removed while the stream was idle is refused. D1 is
// trusted only when the stream is "live". When it may be behind (the
// catch-up failed or is slow), the group isn't connected (no stream keeps
// its rows current, so a removed member would stay in them forever), or the
// member isn't in it (joined since the last sync), the member's membership
// record in this one group is read instead, and its row brought in line.
// That read is in the group's members space, so the space credential it
// mints is the one the function's own roster and role reads reuse.
export const requireOrg = Effect.fn("requireOrg")(function* (org: string) {
  const did = yield* currentMember;
  const db = yield* Database;
  const streams = yield* OrgStreams;
  const state = yield* streams
    .follow(org)
    .pipe(
      Effect.catch((e) =>
        Effect.logWarning("following group failed", e).pipe(
          Effect.as("behind" as const),
        ),
      ),
    );
  const synced =
    state === "live" && (yield* Effect.promise(() => isMemberOf(db, org, did)));
  if (!synced) {
    const found = yield* membershipIn(did, org);
    yield* Effect.promise(() =>
      found
        ? upsertMembership(db, {
            orgDid: org,
            memberDid: did,
            roles: found.roles,
          })
        : deleteMembership(db, org, did),
    );
    if (!found) return yield* new NotAMember({ org });
  }
  return { did, org: org as DidString };
});
