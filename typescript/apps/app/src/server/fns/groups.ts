import { createServerFn } from "@tanstack/react-start";
import type { DidString } from "@atproto/syntax";
import { org as atgrpLex } from "api";
import { Effect, Schema } from "effect";
import { deleteConnectedOrg, isConnectedOrg, orgConnectedBy } from "@/db";
import { BadRequest, Forbidden } from "@/server/effect/errors";
import {
  currentMember,
  myOrgs,
  refreshMemberships,
} from "@/server/effect/member";
import { Did, orgFn, orgInput } from "@/server/effect/orgFn";
import { runEffect } from "@/server/effect/run";
import { asManager, Database, Habitat, OAuth } from "@/server/effect/services";
import * as atgrp from "internal/atgrp";
import {
  listRepoRecords,
  listSpaceWriters,
  readRepoRecordIfReadable,
} from "@/server/spaceReads";
import {
  ensureInbox,
  joinAtgrp,
  leaveAtgrp,
  putGroupRecord,
} from "@/server/groupWrites";
import { groupSnapshot } from "@/server/groupSnapshot";
import {
  getProfiles,
  groupCapabilities,
  type GroupCapabilities,
  groupNames,
  readGroupProfile,
  requireConnected,
  roster,
  type GroupProfile,
} from "@/server/groups";

// Groups as the signed-in member sees them: the ones they belong to, the
// one they're in, creating one, and joining one they were invited to.

export interface GroupSummary {
  did: string;
  name: string | null;
  // Whether an admin has connected the group to this app and the group's
  // own session still restores, which docs and files need.
  connected: boolean;
  // Whether the group was connected but its session no longer restores
  // (revoked, refused its refresh, or issued to a client the app no longer
  // is), so it must be connected again.
  needsReconnect: boolean;
  // Whether the signed-in member is the one who connected it, and so the one
  // who may disconnect it (the connection serves every member).
  connectedByMe: boolean;
}

export const listMyGroups = createServerFn({ method: "GET" }).handler(() =>
  runEffect(
    "groups.listMine",
    Effect.gen(function* () {
      const did = yield* currentMember;
      const orgs = yield* myOrgs();
      const db = yield* Database;
      const names = yield* groupNames(did, orgs);
      const habitat = yield* Habitat;
      const connectors = yield* Effect.promise(() =>
        Promise.all(orgs.map((org) => orgConnectedBy(db, org))),
      );
      // A connected group counts only while its session restores: the row
      // outlives a session pear stops refreshing, and every group page needs
      // the session (see asManager, which getGroup's "managing" relies on).
      const live = yield* Effect.forEach(
        orgs,
        (org, n) =>
          connectors[n] === undefined
            ? Effect.succeed(false)
            : habitat.status(org).pipe(
                Effect.as(true),
                Effect.catch((e) =>
                  Effect.logWarning("group session doesn't restore", {
                    org,
                    error: e.message,
                  }).pipe(Effect.as(false)),
                ),
              ),
        { concurrency: 8 },
      );
      return orgs.map((org, n): GroupSummary => ({
        did: org,
        name: names.get(org)?.name ?? null,
        connected: live[n],
        needsReconnect: connectors[n] !== undefined && !live[n],
        connectedByMe: connectors[n] === did,
      }));
    }),
  ),
);

// disconnectOrg takes the group out of this app: it revokes the group's own
// session (the one a member connected, which docs and files use), forgets
// the group as connected, and revokes the session the member authorized to
// manage it with, if any. Only the member who connected the group may, since
// the connection serves every member. Other members' manage sessions are
// theirs to revoke and are left alone.
export const disconnectOrg = createServerFn({ method: "POST" })
  .validator(orgInput())
  .handler(
    orgFn("groups.disconnect", ({ did, org }) =>
      Effect.gen(function* () {
        const oauth = yield* OAuth;
        const db = yield* Database;
        const connector = yield* Effect.promise(() => orgConnectedBy(db, org));
        if (connector !== undefined && connector !== did) {
          return yield* new Forbidden({
            message:
              "Only the member who connected this group can disconnect it.",
          });
        }
        const revoke = (manager?: string) =>
          Effect.tryPromise(() =>
            (manager ? oauth.forManager(manager) : oauth).revoke(org),
          ).pipe(
            // A session that's already gone is what was asked for.
            Effect.catch((e) =>
              Effect.logWarning("revoking group session failed", e),
            ),
          );
        yield* revoke(did);
        if (connector !== undefined) {
          yield* revoke();
          yield* Effect.promise(() => deleteConnectedOrg(db, org));
        }
        yield* Effect.logInfo("group disconnected", { org, by: did });
      }),
    ),
  );

export interface GroupView extends GroupProfile {
  did: string;
  connected: boolean;
  // Whether the member has connected a group session to manage it with (see
  // asManager). Management controls need one.
  managing: boolean;
  // The signed-in member's roles in the group.
  myRoles: string[];
  // What the member's roles let them manage, so pages can hide controls the
  // member can't use. pear checks every write again on its own.
  can: GroupCapabilities;
}

// getGroup is what the group's layout needs: its profile, whether it's
// connected, and what the member can do in it. It reads no other member's
// data: the roster, its profiles and the member count have their own
// functions (listGroupMembers, getGroupMemberCount).
export const getGroup = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("groups.get", ({ did, org }) =>
      Effect.gen(function* () {
        // Nothing about a group is shown until the app holds its credential.
        yield* requireConnected(org);
        const db = yield* Database;
        const snapshot = yield* groupSnapshot(did, org);
        // What the member may do comes from their membership, confirmed or
        // not, and the roles it names, so no confirmation is read.
        const [profile, connected, memberships, roles, managing] =
          yield* Effect.all(
            [
              readGroupProfile(did, org),
              Effect.promise(() => isConnectedOrg(db, org)),
              snapshot.memberships,
              snapshot.roles,
              asManager(did, org).pipe(
                Effect.as(true),
                Effect.catchTag("NotManaging", () => Effect.succeed(false)),
              ),
            ],
            { concurrency: "unbounded" },
          );
        const access = atgrp.access(org, did, memberships, roles);
        return {
          did: org,
          ...profile,
          connected,
          managing,
          myRoles: access.roles,
          can: groupCapabilities(org, access),
        } satisfies GroupView;
      }),
    ),
  );

// getGroupMemberCount counts the group's members for the sidebar badge. It's
// its own function because the count needs every member's confirmation read
// from their PDS.
export const getGroupMemberCount = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("groups.memberCount", ({ did, org }) =>
      roster(did, org).pipe(Effect.map((members) => members.length)),
    ),
  );

export interface InviteView {
  id: string;
  org: string;
  orgName: string | null;
  createdAt: string;
  // The invite record's key in the member's inbox, which joining redeems.
  // It admits the member with the group's default roles.
  invite: string;
}

// listMyInvites lists the invites groups wrote into the member's inbox.
export const listMyInvites = createServerFn({ method: "GET" }).handler(() =>
  runEffect(
    "groups.listMyInvites",
    Effect.gen(function* () {
      const did = yield* currentMember;
      const invites = yield* listInboxInvites(did).pipe(
        Effect.catch((e) =>
          Effect.logWarning("listing inbox invites failed", e).pipe(
            Effect.as([]),
          ),
        ),
      );
      const names = yield* Effect.forEach(
        invites,
        (i) => readGroupProfile(did, i.org).pipe(Effect.map((p) => p.name)),
        { concurrency: 8 },
      );
      return invites.map((i, n): InviteView => ({
        ...i,
        orgName: names[n] ?? null,
      }));
    }),
  ),
);

// listInboxInvites reads the invites in the member's org.atgrp inbox: each
// group that wrote one has a repo there. It creates the inbox first if the
// member has none yet, so groups can invite them from then on.
//
// The inbox lives on the member's own PDS (pear, for a member it hosts), and
// each group's repo in it at the group's host, so this reads both directly
// with a space credential for the inbox: the writers from the PDS, then each
// group's ops from its host.
const listInboxInvites = Effect.fn("listInboxInvites")(function* (
  did: DidString,
) {
  yield* ensureInbox(did);
  const space = atgrp.inboxSpace(did);
  const now = Date.now();
  const invites = yield* listInboxRecords(did, space);
  return invites
    .filter(({ value }) => {
      const expires = value.expiresAt;
      return typeof expires !== "string" || Date.parse(expires) > now;
    })
    .map(({ org, rkey, value }): Omit<InviteView, "orgName"> => ({
      id: `${space}/${org}/${atgrp.INVITE_COLLECTION}/${rkey}`,
      org,
      createdAt: typeof value.createdAt === "string" ? value.createdAt : "",
      invite: rkey,
    }));
});

interface InboxInvite {
  org: string;
  rkey: string;
  value: Record<string, unknown>;
}

// listInboxRecords lists the invites in the member's inbox: the writers from
// the PDS, then each group's current invite records from its host.
const listInboxRecords = Effect.fn("listInboxRecords")(function* (
  did: string,
  space: string,
) {
  const writers = yield* listSpaceWriters(did, space);
  const groups = writers.flatMap((r) =>
    "data" in r && r.repo !== did ? [r.repo] : [],
  );
  const perGroup = yield* Effect.forEach(
    groups,
    (org) =>
      listRepoRecords(did, space, org, atgrp.INVITE_COLLECTION).pipe(
        Effect.map((records) =>
          records.map((r): InboxInvite => ({
            org,
            rkey: r.rkey,
            value: (r.value ?? {}) as Record<string, unknown>,
          })),
        ),
      ),
    { concurrency: "unbounded" },
  );
  return perGroup.flat();
});

export const acceptInvite = createServerFn({ method: "POST" })
  .validator(
    Schema.decodeUnknownSync(
      Schema.Struct({ org: Did, invite: Schema.String }),
    ),
  )
  .handler(({ data }) =>
    runEffect(
      "groups.acceptInvite",
      Effect.gen(function* () {
        const did = yield* currentMember;
        yield* joinAtgrp(did, data.org, data.invite).pipe(
          Effect.mapError((e) =>
            e._tag === "HabitatError" && e.error === "InvalidInvite"
              ? new BadRequest({
                  message:
                    "This invite was revoked or has expired. Ask the group for a new one.",
                })
              : e,
          ),
        );
        yield* refreshMemberships();
        yield* Effect.logInfo("joined group", { org: data.org });
      }),
    ),
  );

// updateGroupProfile replaces the group's name and description: it rewrites
// the about record as the group, keeping its other fields.
export const updateGroupProfile = createServerFn({ method: "POST" })
  .validator(orgInput({ name: Schema.String, description: Schema.String }))
  .handler(
    orgFn("groups.updateProfile", ({ did, org }, data) =>
      Effect.gen(function* () {
        const current =
          (yield* readRepoRecordIfReadable(
            did,
            atgrp.metaSpace(org),
            org,
            atgrp.ABOUT_COLLECTION,
            "self",
          )) ?? {};
        const { $type: _, ...rest } = current as Record<string, unknown>;
        yield* putGroupRecord(
          did,
          org,
          atgrp.metaSpace(org),
          atgrpLex.atgrp.about.main,
          "self",
          {
            ...rest,
            displayName: data.name.trim(),
            description: data.description.trim() || undefined,
          },
        );
      }),
    ),
  );

// getMyGroupProfile is how the member appears in the group: their profile
// (display name, handle, avatar), for the sidebar and a doc's cursors.
export const getMyGroupProfile = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("groups.getMyProfile", ({ did }) =>
      Effect.gen(function* () {
        const p = (yield* getProfiles([did])).get(did);
        return {
          displayName: p?.displayName ?? "",
          bio: p?.bio ?? "",
          handle: p?.handle ?? null,
          avatarUrl: p?.avatarUrl ?? null,
        };
      }),
    ),
  );

// leaveGroup removes the member from the group.
export const leaveGroup = createServerFn({ method: "POST" })
  .validator(orgInput())
  .handler(
    orgFn("groups.leave", ({ did, org }) =>
      Effect.gen(function* () {
        yield* leaveAtgrp(did, org).pipe(
          Effect.mapError((e) =>
            e._tag === "HabitatError" &&
            e.status === 400 &&
            e.detail?.includes("last administrator")
              ? new BadRequest({
                  message:
                    "You're the group's last admin. Make someone else an admin before you leave.",
                })
              : e,
          ),
        );
        yield* refreshMemberships();
      }),
    ),
  );
