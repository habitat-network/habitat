import { SpaceRef, type DidString, type NsidString } from "@atproto/syntax";
import { com } from "api";
import { Context, Effect } from "effect";
import type { AppSessionData } from "@/server/session";
import { NotAMember, NotSignedIn } from "./errors";
import { connectedOrgNames, orgsOf, reconcileMemberships } from "@/db";
import * as atgrp from "internal/atgrp";
import { readRepoRecordIfReadable } from "@/server/spaceReads";
import { GroupHosts } from "@/server/hosts/groupHosts";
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

// confirmedMemberships asks pear which groups did belongs to, with the
// roles it holds in each. pear's listSpaces returns every members space the
// member ever wrote into, which includes groups they've left or been removed
// from, so each candidate is confirmed by reading the member's own
// membership record in the group's org.atgrp members space.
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
    (org) =>
      readRepoRecordIfReadable(
        did,
        atgrp.membersSpace(org),
        org,
        atgrp.MEMBERSHIP_COLLECTION,
        did,
      ).pipe(
        // No record for them, or no access: not a member. Any other
        // failure (the group's host down) must not read as "left every
        // group", so it fails.
        Effect.map((value) => {
          const roles = (value as { roles?: unknown } | undefined)?.roles;
          return value === undefined
            ? null
            : {
                orgDid: org,
                space: atgrp.membersSpace(org),
                roles: Array.isArray(roles)
                  ? roles.filter((x): x is string => typeof x === "string")
                  : [],
              };
        }),
      ),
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
  const hosts = yield* GroupHosts;
  const found = yield* confirmedMemberships(did);
  yield* Effect.promise(() => reconcileMemberships(db, did, found));
  yield* Effect.tryPromise(() =>
    connectedOrgNames(
      db,
      found.map((f) => f.orgDid),
    ),
  ).pipe(
    Effect.flatMap((connected) =>
      Effect.forEach(
        [...connected.keys()],
        (org) => hosts.touch(org as DidString),
        { concurrency: "unbounded", discard: true },
      ),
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
// group-scoped server function starts with. It touches the group's stream
// (best effort, never waited on), then asks pear: the stream is not trusted
// to have caught the memberships table up. (The membership index takes over
// in the group gate.)
export const requireOrg = Effect.fn("requireOrg")(function* (org: string) {
  const did = yield* currentMember;
  const hosts = yield* GroupHosts;
  yield* hosts.touch(org as DidString);
  const orgs = yield* refreshMemberships();
  if (!orgs.includes(org as DidString)) {
    return yield* new NotAMember({ org });
  }
  return { did, org: org as DidString };
});
