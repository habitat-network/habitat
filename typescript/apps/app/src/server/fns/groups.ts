import { createServerFn } from "@tanstack/react-start";
import type { DidString } from "@atproto/syntax";
import { org as atgrpLex } from "api";
import { errorNamed } from "@/server/xrpc/errors";
import { Effect, Schema } from "effect";
import { BadRequest } from "@/server/effect/errors";
import { Did, orgFn, orgInput } from "@/server/effect/orgFn";
import { runEffect } from "@/server/effect/run";
import { currentMember, query } from "@/server/effect/services";
import * as atgrp from "internal/atgrp";
import { listInboxInvites } from "@/server/group/invites";
import {
  groupAccess,
  groupCapabilities,
  type GroupCapabilities,
  isAdminOf,
  requireCan,
} from "@/server/group/access";
import { disconnectGroup } from "@/server/group/connection";
import { GroupHosts } from "@/server/hosts/groupHosts";
import { anyDocFor, anyFileForOrg, deleteOrgIndex, orgsOf } from "@/db";
import { enterOrg, myOrgs, refreshMemberships } from "@/server/group/gate";
import {
  getProfiles,
  groupNames,
  readAboutRecord,
  readGroupProfile,
  roster,
  type GroupProfile,
} from "@/server/group/profile";
import {
  joinGroup,
  leaveGroup as leaveGroupAs,
  groupRepo,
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
    orgFn("groups.disconnect", function* ({ did, org }) {
      return yield* disconnectGroup(did, org);
    }),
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
    orgFn(
      "groups.get",
      function* ({ did, org }) {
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
      },
      enterOrg,
    ),
  );

// getGroupMemberCount counts the group's members for the sidebar badge. It's
// its own function because the count needs every member's confirmation read
// from their PDS.
export const getGroupMemberCount = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("groups.memberCount", function* ({ did, org }) {
      return yield* roster(did, org).pipe(
        Effect.map((members) => members.length),
      );
    }),
  );

// hasGroupContent says whether the group has anything of its own to
// search: a doc the member can reach, or an upload. Home uses it to say
// when there's nothing; it reads at most one row of each, without the
// profiles listDocs and listFiles look up.
export const hasGroupContent = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("groups.hasContent", function* ({ did, org }) {
      const [doc, file] = yield* Effect.all(
        [
          query((db) => anyDocFor(db, did, org)),
          query((db) => anyFileForOrg(db, org)),
        ],
        { concurrency: "unbounded" },
      );
      return doc || file;
    }),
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
            e._tag === "HabitatError" && errorNamed("InvalidInvite")(e)
              ? new BadRequest({
                  message:
                    "This invite was revoked or has expired. Ask the group for a new one.",
                })
              : e,
          ),
        );
        // The join or leave already took effect; a refresh that fails
        // shouldn't report it as failed.
        yield* refreshMemberships().pipe(
          Effect.catch((e) => Effect.logWarning("listing groups failed", e)),
        );
        yield* Effect.logInfo("joined group", { org: data.org });
      }),
    ),
  );

// updateGroupProfile replaces the group's name and description: it rewrites
// the about record as the group, keeping its other fields.
export const updateGroupProfile = createServerFn({ method: "POST" })
  .validator(orgInput({ name: Schema.String, description: Schema.String }))
  .handler(
    orgFn("groups.updateProfile", function* ({ did, org }, data) {
      yield* requireCan(did, org, "editAbout");
      const current = yield* readAboutRecord(did, org);
      const { $type: _, ...rest } = current ?? {};
      const group = yield* groupRepo(org);
      yield* group.put(
        atgrpLex.atgrp.about.main,
        { space: atgrp.metaSpace(org), rkey: "self" },
        {
          ...rest,
          displayName: data.name.trim(),
          description: data.description.trim() || undefined,
        },
      );
    }),
  );

// resetGroupIndex throws away what the app has mirrored from the group's
// spaces (docs, their sharing and comments, files, apps) and replays the
// group's stream from the start to rebuild it. It's for an index that went
// wrong, such as rows left in an old URI form. Members, the connection and
// the group's own data on its PDS are untouched.
//
// The rows go first and the stream's cursor second: a stream still running
// in between can only write rows the replay writes again, whereas the other
// order could let a restarted stream index records and move the cursor
// past them just before the rows were deleted.
export const resetGroupIndex = createServerFn({ method: "POST" })
  .validator(orgInput())
  .handler(
    orgFn("groups.resetIndex", function* ({ did, org }) {
      yield* requireCan(did, org, "editConfig");
      yield* query((db) => deleteOrgIndex(db, org));
      const hosts = yield* GroupHosts;
      yield* hosts.reset(org).pipe(Effect.orDie);
      yield* hosts.touch(org);
      yield* Effect.logInfo("reset group index", { org });
    }),
  );

// getMyGroupProfile is how the member appears: their profile (display
// name, handle, avatar), for the sidebar and a doc's cursors. With a group
// it checks they belong to it first; with an empty org (no group open) it
// is read from the host of one of their groups. A member of none has no host
// to ask, and is shown by the handle they signed in with.
export const getMyGroupProfile = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(({ data }) =>
    data.org
      ? orgFn("groups.getMyProfile", function* ({ did, org }) {
          return yield* myProfile(did, org);
        })({
          data,
        })
      : runEffect(
          "groups.getMyProfile",
          Effect.gen(function* () {
            const did = yield* currentMember;
            const [org] = yield* query((db) => orgsOf(db, did));
            return yield* myProfile(did, org as DidString | undefined);
          }),
        ),
  );

const myProfile = Effect.fn("myProfile")(function* (
  did: DidString,
  org?: DidString,
) {
  const p = org ? (yield* getProfiles(did, [did], org)).get(did) : undefined;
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
    orgFn("groups.leave", function* ({ did, org }) {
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
      // The join or leave already took effect; a refresh that fails
      // shouldn't report it as failed.
      yield* refreshMemberships().pipe(
        Effect.catch((e) => Effect.logWarning("listing groups failed", e)),
      );
    }),
  );
