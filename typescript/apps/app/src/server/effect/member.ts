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
import { AppEnv, Database, Habitat } from "./services";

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

// LEGACY_MEMBERS_SPACE_TYPE is the members space of the community.opensocial
// groups pear migrated to org.atgrp. Members on another PDS never wrote into
// their group's new members space, so pear can only point to their groups
// through the legacy one; confirmedMemberships confirms each such membership
// so it is found the usual way from then on. Remove it with the legacy spaces.
const LEGACY_MEMBERS_SPACE_TYPE = "community.opensocial.members";

// confirmedMemberships asks pear which groups did belongs to, with the
// roles it holds in each. pear's listSpaces returns every members space the
// member ever wrote into, which includes groups they've left or been removed
// from, so each candidate is confirmed by reading the member's own
// membership record in the group's org.atgrp members space.
const confirmedMemberships = Effect.fn("confirmedMemberships")(function* (
  did: string,
) {
  const habitat = yield* Habitat;
  const listOrgs = (spaceType: string) =>
    habitat
      .xrpc(did, com.atproto.space.listSpaces.main, {
        params: { spaceType: spaceType as NsidString },
      })
      .pipe(
        Effect.map((body) =>
          body.spaces.map((s) => SpaceRef.parse(s.space).spaceDid as string),
        ),
      );
  const [current, legacy] = yield* Effect.all(
    [listOrgs(atgrp.MEMBERS_SPACE_TYPE), listOrgs(LEGACY_MEMBERS_SPACE_TYPE)],
    { concurrency: "unbounded" },
  );
  const confirmed = new Set(current);
  const candidates = [...new Set([...current, ...legacy])];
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
        Effect.tap((membership) =>
          membership === null || confirmed.has(org)
            ? Effect.void
            : habitat
                .call(did, "com.atproto.space.putRecord", "POST", {
                  space: atgrp.membersSpace(org),
                  repo: did,
                  collection: atgrp.CONFIRMATION_COLLECTION,
                  rkey: "self",
                  record: {
                    $type: atgrp.CONFIRMATION_COLLECTION,
                    createdAt: new Date().toISOString(),
                  },
                })
                .pipe(
                  Effect.catch((e) =>
                    Effect.logWarning("confirming migrated membership failed", {
                      org,
                      error: e,
                    }),
                  ),
                ),
        ),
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
  const env = yield* AppEnv;
  const found = yield* confirmedMemberships(did);
  yield* Effect.promise(() => reconcileMemberships(db, did, found));
  // Imported lazily: the stream pulls in the sinks, which reach back into
  // the modules that import this one.
  yield* Effect.tryPromise(async () => {
    const { followOrg } = await import("@/server/stream");
    const connected = await connectedOrgNames(
      db,
      found.map((f) => f.orgDid),
    );
    await Promise.all([...connected.keys()].map((org) => followOrg(env, org)));
  }).pipe(Effect.catch((e) => Effect.logWarning("following groups failed", e)));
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
// member isn't in it (joined since the last sync), pear is asked instead.
export const requireOrg = Effect.fn("requireOrg")(function* (org: string) {
  const did = yield* currentMember;
  const db = yield* Database;
  const env = yield* AppEnv;
  // Imported lazily: the stream pulls in the sinks, which reach back into
  // the modules that import this one.
  const state = yield* Effect.tryPromise(async () => {
    const { followOrg } = await import("@/server/stream");
    return followOrg(env, org);
  }).pipe(
    Effect.catch((e) =>
      Effect.logWarning("following group failed", e).pipe(
        Effect.as("behind" as const),
      ),
    ),
  );
  const synced =
    state === "live" && (yield* Effect.promise(() => isMemberOf(db, org, did)));
  if (!synced) {
    const orgs = yield* refreshMemberships();
    if (!orgs.includes(org as DidString)) {
      return yield* new NotAMember({ org });
    }
  }
  return { did, org: org as DidString };
});
