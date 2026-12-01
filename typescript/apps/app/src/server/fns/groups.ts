import { createServerFn } from "@tanstack/react-start";
import type { DidString, NsidString, SpaceRefString } from "@atproto/syntax";
import { com, community } from "api";
import { Effect, Schema } from "effect";
import { deleteConnectedOrg, isConnectedOrg, orgConnectedBy } from "@/db";
import { BadRequest, Forbidden } from "@/server/effect/errors";
import {
  currentMember,
  myOrgs,
  refreshMemberships,
  requireOrg,
} from "@/server/effect/member";
import { runEffect } from "@/server/effect/run";
import { createOAuthClient } from "@/server/oauth";
import { AppEnv, asManager, Database, Habitat } from "@/server/effect/services";
import * as atgrp from "internal/atgrp";
import { readRepoRecordIfReadable, withSpaceReader } from "@/server/spaceReads";
import {
  ensureInbox,
  joinAtgrp,
  leaveAtgrp,
  putGroupRecord,
} from "@/server/groupWrites";
import {
  atgrpActions,
  getProfiles,
  groupKind,
  groupNames,
  listAtgrpMembershipRecords,
  listAtgrpMemberships,
  listGroupRecords,
  listAtgrpRoles,
  membersSpace,
  readGroupProfile,
  readPermissions,
  requireConnected,
  viaGroup,
  viaInstance,
  type GroupKind,
  type GroupProfile,
} from "@/server/groups";

// Groups as the signed-in member sees them: the ones they belong to, the
// one they're in, creating one, and joining one they were invited to.

const OrgInput = Schema.Struct({ org: Schema.String });

export interface GroupSummary {
  did: string;
  name: string | null;
  // Whether an admin has connected the group to this app (it holds the
  // group's own session), which docs and files need.
  connected: boolean;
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
      const connectors = yield* Effect.promise(() =>
        Promise.all(orgs.map((org) => orgConnectedBy(db, org))),
      );
      return orgs.map((org, n): GroupSummary => ({
        did: org,
        name: names.get(org)?.name ?? null,
        connected: names.get(org)?.connected ?? false,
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
  .validator(Schema.decodeUnknownSync(OrgInput))
  .handler(({ data }) =>
    runEffect(
      "groups.disconnect",
      Effect.gen(function* () {
        const { did, org } = yield* requireOrg(data.org);
        const env = yield* AppEnv;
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
            createOAuthClient(env, manager).revoke(org),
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
  kind: GroupKind;
  connected: boolean;
  // For an org.atgrp group, whether the member has connected a group
  // session to manage it with (see asManager). Management controls need one.
  managing: boolean;
  // The signed-in member's roles in the group.
  myRoles: string[];
  // The actions the member's roles grant (community.opensocial.permissions
  // bindings, or for an org.atgrp group its role permissions), so pages can
  // hide controls the member can't use. pear checks every action again on
  // its own.
  myActions: string[];
}

// getGroup is what the group's layout needs: its profile, whether it's
// connected, and what the member can do in it. It reads no other member's
// data: the roster, its profiles and the member count have their own
// functions (listGroupMembers, getGroupMemberCount).
export const getGroup = createServerFn({ method: "GET" })
  .validator(Schema.decodeUnknownSync(OrgInput))
  .handler(({ data }) =>
    runEffect(
      "groups.get",
      Effect.gen(function* () {
        const { did, org } = yield* requireOrg(data.org);
        // Nothing about a group is shown until the app holds its credential.
        yield* requireConnected(org);
        const db = yield* Database;
        const kind = yield* groupKind(did, org);
        const [profile, permissions, connected] = yield* Effect.all(
          [
            readGroupProfile(did, org),
            kind === "legacy"
              ? readPermissions(did, org).pipe(
                  Effect.catch(() =>
                    Effect.succeed({
                      exists: false,
                      bindings: [],
                      assignable: [],
                    }),
                  ),
                )
              : Effect.succeed({ exists: false, bindings: [], assignable: [] }),
            Effect.promise(() => isConnectedOrg(db, org)),
          ],
          { concurrency: "unbounded" },
        );
        if (kind === "atgrp") {
          // What the member may do comes from their membership, confirmed
          // or not, and the roles it names, so no confirmation is read.
          const [memberships, roles] = yield* Effect.all(
            [listAtgrpMembershipRecords(did, org), listAtgrpRoles(did, org)],
            { concurrency: "unbounded" },
          );
          const access = atgrp.access(org, did, memberships, roles);
          const managing = yield* asManager(did, org).pipe(
            Effect.as(true),
            Effect.catchTag("NotManaging", () => Effect.succeed(false)),
          );
          return {
            did: org,
            kind,
            ...profile,
            connected,
            managing,
            myRoles: access.roles,
            myActions: atgrpActions(org, access),
          } satisfies GroupView;
        }
        const records = yield* listGroupRecords(
          did,
          org,
          "community.opensocial.membership",
        ).pipe(
          Effect.catch((e) =>
            Effect.logWarning("listing members failed", e).pipe(Effect.as([])),
          ),
        );
        const mine = records.find((r) => r.rkey === did);
        const myRoles = Array.isArray(mine?.value.roles)
          ? (mine.value.roles as string[])
          : [];
        // A group with no permissions record lets admins do everything (as
        // pear's CheckAction does); otherwise the bindings decide.
        const isAdmin = !permissions.exists && myRoles.includes("admin");
        const myActions = permissions.bindings
          .filter((b) => b.roles.some((r) => myRoles.includes(r)))
          .map((b) => b.action);
        return {
          did: org,
          kind,
          ...profile,
          connected,
          managing: false,
          myRoles,
          myActions: isAdmin
            ? [...new Set([...myActions, ...ALL_ACTIONS])]
            : myActions,
        } satisfies GroupView;
      }),
    ),
  );

// getGroupMemberCount counts the group's members for the sidebar badge. It's
// its own function because an org.atgrp group's count needs every member's
// confirmation read from their PDS.
export const getGroupMemberCount = createServerFn({ method: "GET" })
  .validator(Schema.decodeUnknownSync(OrgInput))
  .handler(({ data }) =>
    runEffect(
      "groups.memberCount",
      Effect.gen(function* () {
        const { did, org } = yield* requireOrg(data.org);
        if ((yield* groupKind(did, org)) === "atgrp") {
          const memberships = yield* listAtgrpMemberships(did, org);
          return memberships.filter((m) => m.confirmed).length;
        }
        const records = yield* listGroupRecords(
          did,
          org,
          "community.opensocial.membership",
        );
        return records.length;
      }),
    ),
  );

export const ALL_ACTIONS = [
  "invite",
  "eject",
  "role.assign",
  "space.create",
  "space.configure",
  "space.delete",
  "community.configure",
  "mcp.configure",
];

// accept redeems the member's invite to a legacy group (requestJoin) and
// writes their own acceptance record into the group's members space:
// joining is the member's own act, so it's authored under their credentials.
const accept = Effect.fn("groups.accept")(function* (did: string, org: string) {
  const habitat = yield* Habitat;
  const { roles } = yield* habitat.xrpc(
    did,
    community.opensocial.requestJoin.main,
    { body: { org: org as DidString } },
    viaGroup(org),
  );
  yield* habitat.xrpc(did, com.atproto.space.putRecord.main, {
    body: {
      space: membersSpace(org) as SpaceRefString,
      repo: did as DidString,
      collection: "community.opensocial.acceptance" as NsidString,
      rkey: "self",
      record: {
        $type: "community.opensocial.acceptance",
        updatedAt: new Date().toISOString(),
      },
    },
  });
  return roles;
});

export interface InviteView {
  id: string;
  org: string;
  orgName: string | null;
  roles: string[];
  createdAt: string;
  // For an org.atgrp group, the invite record's key in the member's inbox,
  // which joining redeems. Its roles are the group's default ones.
  invite: string | null;
}

// listMyInvites lists the member's pending invites: those org.atgrp groups
// wrote into their inbox, and legacy groups' invites on this instance.
export const listMyInvites = createServerFn({ method: "GET" }).handler(() =>
  runEffect(
    "groups.listMyInvites",
    Effect.gen(function* () {
      const did = yield* currentMember;
      const [atgrpInvites, legacy] = yield* Effect.all(
        [
          // A member whose inbox can't be read still sees their legacy
          // invites, as one whose legacy invites can't be listed still sees
          // the rest.
          listInboxInvites(did).pipe(
            Effect.catch((e) =>
              Effect.logWarning("listing inbox invites failed", e).pipe(
                Effect.as([]),
              ),
            ),
          ),
          listLegacyInvites(did),
        ],
        { concurrency: "unbounded" },
      );
      const invites = [...atgrpInvites, ...legacy];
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
const listInboxInvites = Effect.fn("listInboxInvites")(function* (did: string) {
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
      roles: [],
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
const listInboxRecords = (did: string, space: string) =>
  withSpaceReader(did, async (reader) => {
    const { repos } = await reader.listWriters(space);
    const groups = repos.flatMap((r) =>
      "data" in r && r.repo !== did ? [r.repo] : [],
    );
    const perGroup = await Promise.all(
      groups.map(async (org) => {
        const records = await reader.listRecords(
          space,
          org,
          atgrp.INVITE_COLLECTION,
        );
        return records.map((r): InboxInvite => ({
          org,
          rkey: r.rkey,
          value: (r.value ?? {}) as Record<string, unknown>,
        }));
      }),
    );
    return perGroup.flat();
  });

// listLegacyInvites lists the member's invites to legacy groups. Once those
// are gone (the data migration), the instance may not answer at all.
const listLegacyInvites = Effect.fn("listLegacyInvites")(function* (
  did: string,
) {
  const habitat = yield* Habitat;
  const result = yield* habitat
    .xrpc(
      did,
      community.opensocial.listInvites.main,
      { params: {} },
      yield* viaInstance,
    )
    .pipe(
      Effect.catchTag("HabitatError", (e) =>
        Effect.logWarning("listing legacy invites failed", e).pipe(
          Effect.as({ invites: [] }),
        ),
      ),
    );
  return result.invites.map((i): Omit<InviteView, "orgName"> => ({
    id: i.id,
    org: i.org,
    roles: i.roles,
    createdAt: i.createdAt,
    invite: null,
  }));
});

export const acceptInvite = createServerFn({ method: "POST" })
  .validator(
    Schema.decodeUnknownSync(
      Schema.Struct({
        org: Schema.String,
        invite: Schema.optional(Schema.NullOr(Schema.String)),
      }),
    ),
  )
  .handler(({ data }) =>
    runEffect(
      "groups.acceptInvite",
      Effect.gen(function* () {
        const did = yield* currentMember;
        if (data.invite) {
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
          return { roles: [] as string[] };
        }
        const roles = yield* accept(did, data.org);
        yield* refreshMemberships();
        yield* Effect.logInfo("joined group", { org: data.org, roles });
        return { roles };
      }),
    ),
  );

// updateGroupProfile replaces the group's name and description. For an
// org.atgrp group it rewrites the about record as the group (keeping its
// other fields); for a legacy one pear requires community.configure.
export const updateGroupProfile = createServerFn({ method: "POST" })
  .validator(
    Schema.decodeUnknownSync(
      Schema.Struct({
        org: Schema.String,
        name: Schema.String,
        description: Schema.String,
      }),
    ),
  )
  .handler(({ data }) =>
    runEffect(
      "groups.updateProfile",
      Effect.gen(function* () {
        const { did, org } = yield* requireOrg(data.org);
        const habitat = yield* Habitat;
        if ((yield* groupKind(did, org)) === "atgrp") {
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
            atgrp.ABOUT_COLLECTION,
            "self",
            {
              ...rest,
              displayName: data.name.trim(),
              description: data.description.trim() || undefined,
            },
          );
          return;
        }
        yield* habitat.xrpc(
          did,
          community.opensocial.updateProfile.main,
          {
            body: {
              org,
              name: data.name,
              description: data.description || undefined,
            },
          },
          viaGroup(org),
        );
      }),
    ),
  );

// putMyGroupProfile writes the member's own profile within the group (a
// community.opensocial.memberProfile record in the members space, keyed by
// their DID), which is what other members see.
export const putMyGroupProfile = createServerFn({ method: "POST" })
  .validator(
    Schema.decodeUnknownSync(
      Schema.Struct({
        org: Schema.String,
        displayName: Schema.String,
        bio: Schema.String,
      }),
    ),
  )
  .handler(({ data }) =>
    runEffect(
      "groups.putMyProfile",
      Effect.gen(function* () {
        const { did, org } = yield* requireOrg(data.org);
        const habitat = yield* Habitat;
        const existing = (yield* getProfiles(did, org, [did])).get(did);
        yield* habitat.xrpc(did, com.atproto.space.putRecord.main, {
          body: {
            space: membersSpace(org) as SpaceRefString,
            repo: did,
            collection: "community.opensocial.memberProfile" as NsidString,
            rkey: did,
            record: {
              $type: "community.opensocial.memberProfile",
              displayName: data.displayName.trim() || undefined,
              bio: data.bio.trim() || undefined,
              avatarUrl: existing?.avatarUrl || undefined,
              updatedAt: new Date().toISOString(),
            },
          },
        });
      }),
    ),
  );

export const getMyGroupProfile = createServerFn({ method: "GET" })
  .validator(Schema.decodeUnknownSync(OrgInput))
  .handler(({ data }) =>
    runEffect(
      "groups.getMyProfile",
      Effect.gen(function* () {
        const { did, org } = yield* requireOrg(data.org);
        const p = (yield* getProfiles(did, org, [did])).get(did);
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
  .validator(Schema.decodeUnknownSync(OrgInput))
  .handler(({ data }) =>
    runEffect(
      "groups.leave",
      Effect.gen(function* () {
        const { did, org } = yield* requireOrg(data.org);
        if ((yield* groupKind(did, org)) === "atgrp") {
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
          return;
        }
        const habitat = yield* Habitat;
        yield* habitat.xrpc(
          did,
          community.opensocial.ejectMember.main,
          { body: { org, member: did as DidString } },
          viaGroup(org),
        );
        yield* refreshMemberships();
      }),
    ),
  );
