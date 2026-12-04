import { createServerFn } from "@tanstack/react-start";
import type { DidString, SpaceRefString } from "@atproto/syntax";
import { org as atgrpLex } from "api";
import { Effect, Schema } from "effect";
import { BadRequest } from "@/server/effect/errors";
import { Did, enterOrgFn, orgFn, orgInput } from "@/server/effect/orgFn";
import { runEffect } from "@/server/effect/run";
import { currentMember } from "@/server/effect/services";
import * as atgrp from "internal/atgrp";
import { Xrpc } from "@/server/xrpc/client";
import { SpaceCredentials } from "@/server/xrpc/credential";
import {
  groupAccess,
  groupCapabilities,
  type GroupCapabilities,
  isAdminOf,
  requireCan,
} from "@/server/group/access";
import { disconnectGroup } from "@/server/group/connection";
import { myOrgs, refreshMemberships } from "@/server/group/gate";
import {
  getProfiles,
  groupNames,
  readAboutRecord,
  readGroupProfile,
  roster,
  type GroupProfile,
} from "@/server/group/profile";
import {
  ensureInbox,
  joinGroup,
  leaveGroup as leaveGroupAs,
  putGroupRecord,
} from "@/server/group/writes";

// Groups as the signed-in member sees them: the ones they belong to, the
// one they're in, creating one, and joining one they were invited to.

export interface GroupSummary {
  did: string;
  name: string | null;
  avatarUrl: string | null;
  // Whether an admin has connected the group to this app (it holds the
  // group's own session), which docs and files need.
  connected: boolean;
  // Whether the signed-in member is an admin of the group, and so may
  // connect or disconnect it (the connection serves every member).
  admin: boolean;
}

// refreshMyGroups asks the member's PDS again which groups they belong to,
// updating the memberships index: the Organizations page runs it as it
// loads, since a group that isn't connected has no stream keeping the index
// current.
export const refreshMyGroups = createServerFn({ method: "POST" }).handler(() =>
  runEffect("groups.refreshMine", refreshMemberships().pipe(Effect.asVoid)),
);

export const listMyGroups = createServerFn({ method: "GET" }).handler(() =>
  runEffect(
    "groups.listMine",
    Effect.gen(function* () {
      const did = yield* currentMember;
      const orgs = yield* myOrgs();
      const names = yield* groupNames(did, orgs);
      const admin = yield* Effect.forEach(
        orgs,
        (org) =>
          isAdminOf(did, org).pipe(
            // A roster the group's host won't give shows no controls; the
            // server functions check again anyway.
            Effect.catchTag("HabitatError", (e) =>
              Effect.logWarning("reading a member's roles failed", e).pipe(
                Effect.as(false),
              ),
            ),
          ),
        { concurrency: 8 },
      );
      return orgs.map((org, n): GroupSummary => ({
        did: org,
        name: names.get(org)?.name ?? null,
        avatarUrl: names.get(org)?.avatarUrl ?? null,
        connected: names.get(org)?.connected ?? false,
        admin: admin[n],
      }));
    }),
  ),
);

// disconnectOrg takes the group out of this app (see disconnectGroup).
export const disconnectOrg = createServerFn({ method: "POST" })
  .validator(orgInput())
  .handler(
    orgFn("groups.disconnect", ({ did, org }) => disconnectGroup(did, org)),
  );

export interface GroupView extends GroupProfile {
  did: string;
  connected: boolean;
  // The signed-in member's roles in the group.
  myRoles: string[];
  // What the member's roles let them manage, so pages can hide controls the
  // member can't use. pear checks every write again on its own.
  can: GroupCapabilities;
}

// getGroup is what the group's layout needs: its profile, and what the
// member can do in it. It's the one function gated by enterOrg, the
// authoritative membership check made as the member switches to the group
// (which also notices a group session that no longer refreshes: the member
// is sent to connect the group again). It reads no other member's data: the
// roster, its profiles and the member count have their own functions
// (listGroupMembers, getGroupMemberCount).
export const getGroup = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    enterOrgFn("groups.get", ({ did, org }) =>
      Effect.gen(function* () {
        // What the member may do comes from their membership, confirmed or
        // not, and the roles it names, so no confirmation is read.
        const [profile, access] = yield* Effect.all(
          [readGroupProfile(did, org), groupAccess(did, org)],
          { concurrency: "unbounded" },
        );
        return {
          did: org,
          ...profile,
          // enterOrg admits only a connected group.
          connected: true,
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
  orgAvatarUrl: string | null;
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
      const profiles = yield* Effect.forEach(
        invites,
        (i) => readGroupProfile(did, i.org as DidString),
        { concurrency: 8 },
      );
      return invites.map((i, n): InviteView => ({
        ...i,
        orgName: profiles[n].name,
        orgAvatarUrl: profiles[n].avatarUrl,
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
export const listInboxInvites = Effect.fn("listInboxInvites")(function* (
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
    .map(
      ({ org, rkey, value }): Omit<InviteView, "orgName" | "orgAvatarUrl"> => ({
        id: `${space}/${org}/${atgrp.INVITE_COLLECTION}/${rkey}`,
        org,
        createdAt: typeof value.createdAt === "string" ? value.createdAt : "",
        invite: rkey,
      }),
    );
});

interface InboxInvite {
  org: string;
  rkey: string;
  value: Record<string, unknown>;
}

// listInboxRecords lists the invites in the member's inbox: the writers from
// the PDS, then each group's current invite records from its host.
const listInboxRecords = Effect.fn("listInboxRecords")(function* (
  did: DidString,
  space: SpaceRefString,
) {
  // The group can't read the member's inbox, so both reads are the
  // member's, with their space credential.
  const xrpc = yield* Xrpc;
  const reads = (yield* SpaceCredentials).as(xrpc.asUser(did));
  const writers = yield* reads.listWriters(space);
  const groups = writers.flatMap((r) =>
    "data" in r && r.repo !== did ? [r.repo as DidString] : [],
  );
  const perGroup = yield* Effect.forEach(
    groups,
    (org) =>
      reads
        .records(org)
        .list(atgrpLex.atgrp.invite.main, space)
        .pipe(
          Effect.map((records) =>
            records.map((r): InboxInvite => ({
              org,
              rkey: r.rkey,
              value: r.value as Record<string, unknown>,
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
        yield* joinGroup(did, data.org, data.invite).pipe(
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
        yield* requireCan(did, org, "editAbout");
        const current = yield* readAboutRecord(did, org);
        const { $type: _, ...rest } = current ?? {};
        yield* putGroupRecord(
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

// getMyGroupProfile is how the member appears: their profile (display
// name, handle, avatar), for the sidebar and a doc's cursors. With a group
// it checks they belong to it first; with an empty org (no group open) it
// just returns their own Bluesky profile.
export const getMyGroupProfile = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(({ data }) =>
    data.org
      ? orgFn("groups.getMyProfile", ({ did, org }) => myProfile(did, org))({
          data,
        })
      : runEffect(
          "groups.getMyProfile",
          Effect.flatMap(currentMember, (did) => myProfile(did)),
        ),
  );

const myProfile = Effect.fn("myProfile")(function* (
  did: DidString,
  org?: DidString,
) {
  const p = (yield* getProfiles(did, [did], org)).get(did);
  return {
    displayName: p?.displayName ?? "",
    bio: p?.bio ?? "",
    handle: p?.handle ?? null,
    avatarUrl: p?.avatarUrl ?? null,
  };
});

// leaveGroup removes the member from the group.
export const leaveGroup = createServerFn({ method: "POST" })
  .validator(orgInput())
  .handler(
    orgFn("groups.leave", ({ did, org }) =>
      Effect.gen(function* () {
        yield* leaveGroupAs(did, org).pipe(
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
