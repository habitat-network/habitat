import { createServerFn } from "@tanstack/react-start";
import { SpaceRef, type DidString, type NsidString } from "@atproto/syntax";
import { community } from "api";
import { Effect, Schema } from "effect";
import * as atgrp from "internal/atgrp";
import { BadRequest, Forbidden } from "@/server/effect/errors";
import { requireOrg } from "@/server/effect/member";
import { runEffect } from "@/server/effect/run";
import { resolveIdentity } from "@/server/oauth";
import { asManager, AppEnv, Habitat } from "@/server/effect/services";
import {
  clearGroupRecords,
  createGroupRecord,
  deleteGroupRecord,
  putGroupRecord,
} from "@/server/groupWrites";
import { LEGACY_MEMBERSHIP_COLLECTION as MEMBERSHIP_COLLECTION } from "@/server/members/sink";
import { awaitIndexed } from "@/server/stream";
import {
  assignableWith,
  getProfiles,
  groupKind,
  listAtgrpMemberships,
  listAtgrpRoles,
  listMembers,
  listRoles,
  membersSpace,
  readPermissions,
  viaGroup,
  type ActionBinding,
  type AssignableBinding,
  type GroupKind,
  type MemberView,
  type PermissionsView,
  type RoleView,
} from "@/server/groups";

// Managing a group: its roster and invites, its roles and what they're
// allowed to do. An org.atgrp group's records are written as the group
// through the member's own group session (groupWrites.ts), which pear
// narrows to their roles. A legacy group's writes are opensocial calls made
// as the signed-in member, so pear decides whether they hold the action it
// needs (invite, eject, role.assign, community.configure).

export type {
  ActionBinding,
  AssignableBinding,
  MemberView,
  PermissionsView,
  RoleView,
};

const OrgInput = Schema.Struct({ org: Schema.String });

export const listGroupMembers = createServerFn({ method: "GET" })
  .validator(Schema.decodeUnknownSync(OrgInput))
  .handler(({ data }) =>
    runEffect(
      "members.list",
      Effect.gen(function* () {
        const { did, org } = yield* requireOrg(data.org);
        return yield* listMembers(did, org);
      }),
    ),
  );

export interface PendingInviteView {
  id: string;
  invitee: string;
  inviteeHandle: string | null;
  inviteeName: string | null;
  roles: string[];
  // The legacy invite's creation time; an org.atgrp invite has none, as the
  // group can only list the inboxes it wrote to.
  createdAt: string | null;
}

// listGroupInvites lists the group's outstanding invites. pear requires the
// invite action; a member without it gets an empty list.
export const listGroupInvites = createServerFn({ method: "GET" })
  .validator(Schema.decodeUnknownSync(OrgInput))
  .handler(({ data }) =>
    runEffect(
      "members.listInvites",
      Effect.gen(function* () {
        const { did, org } = yield* requireOrg(data.org);
        if ((yield* groupKind(did, org)) === "atgrp") {
          return yield* listAtgrpInvites(did, org);
        }
        const habitat = yield* Habitat;
        const result = yield* habitat
          .xrpc(
            did,
            community.opensocial.listPendingInvites.main,
            { params: { org } },
            viaGroup(org),
          )
          .pipe(
            Effect.catchTag("HabitatError", (e) =>
              e.status === 403
                ? Effect.succeed({ invites: [] })
                : Effect.fail(e),
            ),
          );
        const profiles = yield* getProfiles(
          did,
          org,
          result.invites.map((i) => i.invitee),
        );
        return result.invites.map((i): PendingInviteView => {
          const p = profiles.get(i.invitee);
          return {
            id: i.id,
            invitee: i.invitee,
            inviteeHandle: p?.handle ?? null,
            inviteeName: p?.displayName ?? null,
            roles: i.roles,
            createdAt: i.createdAt,
          };
        });
      }),
    ),
  );

// listAtgrpInvites lists the invites an org.atgrp group has sent that
// haven't been redeemed. The group can't read invitees' inboxes, but pear's
// listSpaces returns every space the group holds a repo in, and the group
// holds one in an invitee's inbox for as long as its invite is there (a
// redeemed or revoked invite is deleted). An invitee who has since joined is
// dropped. id is the invitee's DID, which revokeInvite takes.
const listAtgrpInvites = Effect.fn("listAtgrpInvites")(function* (
  did: string,
  org: string,
) {
  const [invitees, memberships] = yield* Effect.all(
    [
      // A member who isn't managing the group, or whose roles can't invite,
      // has no group session to list with, and sees no pending invites.
      listInvitedInboxes(did, org).pipe(
        Effect.catchTag("NotManaging", () => Effect.succeed([] as string[])),
        Effect.catchTag("HabitatError", (e) =>
          e.status === 403 ? Effect.succeed([] as string[]) : Effect.fail(e),
        ),
      ),
      listAtgrpMemberships(did, org),
    ],
    { concurrency: "unbounded" },
  );
  const members = new Set(memberships.map((m) => m.did));
  const pending = invitees.filter((invitee) => !members.has(invitee));
  const profiles = yield* getProfiles(did, org, pending);
  return pending.map((invitee): PendingInviteView => {
    const p = profiles.get(invitee);
    return {
      id: invitee,
      invitee,
      inviteeHandle: p?.handle ?? null,
      inviteeName: p?.displayName ?? null,
      roles: [],
      createdAt: null,
    };
  });
});

// listInvitedInboxes returns the owners of the inbox spaces the group has
// written an invite into, as the group.
const listInvitedInboxes = Effect.fn("listInvitedInboxes")(function* (
  member: string,
  org: string,
) {
  const habitat = yield* asManager(member, org);
  const { spaces } = yield* habitat.call<{ spaces: { space: string }[] }>(
    org,
    "com.atproto.space.listSpaces",
    "GET",
    { spaceType: atgrp.INBOX_SPACE_TYPE as NsidString },
  );
  return spaces.map((s) => SpaceRef.parse(s.space).spaceDid as string);
});

// inviteMember invites someone, by handle or DID, to join with the given
// roles once they accept. An org.atgrp invite carries no roles: the group
// admits with its default roles, and managers assign others after.
export const inviteMember = createServerFn({ method: "POST" })
  .validator(
    Schema.decodeUnknownSync(
      Schema.Struct({
        org: Schema.String,
        invitee: Schema.String,
        roles: Schema.Array(Schema.String),
      }),
    ),
  )
  .handler(({ data }) =>
    runEffect(
      "members.invite",
      Effect.gen(function* () {
        const { did, org } = yield* requireOrg(data.org);
        const habitat = yield* Habitat;
        const env = yield* AppEnv;
        const who = data.invitee.trim().replace(/^@/, "");
        const identity = yield* Effect.tryPromise({
          try: () => resolveIdentity(env, who),
          catch: () => new BadRequest({ message: `Couldn't find ${who}` }),
        });
        if ((yield* groupKind(did, org)) === "atgrp") {
          return yield* inviteToAtgrp(did, org, identity.did);
        }
        const { invite } = yield* habitat.xrpc(
          did,
          community.opensocial.createInvite.main,
          {
            body: {
              org,
              invitee: identity.did,
              roles: data.roles.length > 0 ? [...data.roles] : ["member"],
            },
          },
          viaGroup(org),
        );
        yield* Effect.logInfo("invited member", { org, invitee: identity.did });
        return invite;
      }),
    ),
  );

// inviteToAtgrp writes an org.atgrp.invite into the invitee's inbox as the
// group. Inviting someone with a pending invite leaves that one as it is.
const inviteToAtgrp = Effect.fn("inviteToAtgrp")(function* (
  did: string,
  org: string,
  invitee: string,
) {
  const [memberships, invited] = yield* Effect.all(
    [listAtgrpMemberships(did, org), listInvitedInboxes(did, org)],
    { concurrency: "unbounded" },
  );
  if (memberships.some((m) => m.did === invitee)) {
    return yield* new BadRequest({ message: "They're already in the group" });
  }
  if (invited.includes(invitee)) return { id: invitee };
  yield* createGroupRecord(
    did,
    org,
    atgrp.inboxSpace(invitee),
    atgrp.INVITE_COLLECTION,
    { createdAt: new Date().toISOString() },
  ).pipe(
    Effect.mapError((e) =>
      e._tag === "HabitatError" && e.error === "SpaceNotFound"
        ? new BadRequest({
            message:
              "They can't get group invites yet. Ask them to sign in to Habitat once, then invite them again.",
          })
        : e,
    ),
  );
  yield* Effect.logInfo("invited member", { org, invitee });
  return { id: invitee };
});

// revokeInvite revokes a pending invite: for an org.atgrp group id is the
// invitee's DID, and the group's invite is cleared from their inbox.
export const revokeInvite = createServerFn({ method: "POST" })
  .validator(
    Schema.decodeUnknownSync(
      Schema.Struct({ org: Schema.String, id: Schema.String }),
    ),
  )
  .handler(({ data }) =>
    runEffect(
      "members.revokeInvite",
      Effect.gen(function* () {
        const { did, org } = yield* requireOrg(data.org);
        if ((yield* groupKind(did, org)) === "atgrp") {
          yield* clearGroupRecords(did, org, atgrp.inboxSpace(data.id));
          return;
        }
        const habitat = yield* Habitat;
        yield* habitat.xrpc(
          did,
          community.opensocial.revokeInvite.main,
          { body: { org, id: data.id } },
          viaGroup(org),
        );
      }),
    ),
  );

// assignRoles sets a member's full role set. pear bounds it by the roles
// the caller may assign.
export const assignRoles = createServerFn({ method: "POST" })
  .validator(
    Schema.decodeUnknownSync(
      Schema.Struct({
        org: Schema.String,
        member: Schema.String,
        roles: Schema.Array(Schema.String),
      }),
    ),
  )
  .handler(({ data }) =>
    runEffect(
      "members.assignRoles",
      Effect.gen(function* () {
        const { did, org } = yield* requireOrg(data.org);
        if ((yield* groupKind(did, org)) === "atgrp") {
          yield* assignAtgrpRoles(did, org, data.member, data.roles);
          return;
        }
        const habitat = yield* Habitat;
        yield* habitat.xrpc(
          did,
          community.opensocial.assignRoles.main,
          {
            body: {
              org,
              member: data.member as DidString,
              roles: [...data.roles],
            },
          },
          viaGroup(org),
        );
        yield* Effect.logInfo("assigned roles", {
          org,
          member: data.member,
          roles: data.roles,
        });
      }),
    ),
  );

// assignAtgrpRoles rewrites the member's membership record as the group,
// keeping when they joined. pear checks the change against the roles the
// manager's own roles may assign.
const assignAtgrpRoles = Effect.fn("assignAtgrpRoles")(function* (
  did: string,
  org: string,
  member: string,
  roles: readonly string[],
) {
  const memberships = yield* listAtgrpMemberships(did, org);
  const current = memberships.find((m) => m.did === member);
  if (!current) {
    return yield* new BadRequest({ message: "They aren't in the group" });
  }
  if (roles.length === 0) {
    return yield* new BadRequest({ message: "Give them at least one role" });
  }
  yield* putGroupRecord(
    did,
    org,
    atgrp.membersSpace(org),
    atgrp.MEMBERSHIP_COLLECTION,
    member,
    {
      roles: [...roles],
      createdAt: current.createdAt ?? new Date().toISOString(),
    },
  );
  yield* Effect.logInfo("assigned roles", { org, member, roles });
});

export const removeMember = createServerFn({ method: "POST" })
  .validator(
    Schema.decodeUnknownSync(
      Schema.Struct({ org: Schema.String, member: Schema.String }),
    ),
  )
  .handler(({ data }) =>
    runEffect(
      "members.remove",
      Effect.gen(function* () {
        const { did, org } = yield* requireOrg(data.org);
        if ((yield* groupKind(did, org)) === "atgrp") {
          // A group session may change a membership's roles but not delete
          // it: memberships end through the member's own leaveGroup.
          return yield* new Forbidden({
            message:
              "Removing members isn't available for this group yet. Ask them to leave instead.",
          });
        }
        const habitat = yield* Habitat;
        // A member who is already gone (an earlier attempt got through but
        // its answer was lost, or someone else removed them) is the outcome
        // asked for, not a failure.
        const gone = yield* habitat
          .xrpc(
            did,
            community.opensocial.ejectMember.main,
            { body: { org, member: data.member as DidString } },
            viaGroup(org),
          )
          .pipe(
            Effect.as(false),
            Effect.catchTag("HabitatError", (e) =>
              e.error === "MemberNotFound"
                ? Effect.succeed(true)
                : Effect.fail(e),
            ),
          );
        if (gone) return;
        // pear deletes the member's membership record from the roster;
        // wait for the group's stream to index that, so they lose access
        // here at once.
        const membership = `${membersSpace(org)}/${org}/${MEMBERSHIP_COLLECTION}/${data.member}`;
        yield* awaitIndexed(org, membership, null);
        yield* Effect.logInfo("removed member", { org, member: data.member });
      }),
    ),
  );

// --- Roles & access ---------------------------------------------------------

export interface RolesPayload {
  kind: GroupKind;
  roles: (RoleView & { memberCount: number })[];
  // A legacy group's permissions record. An org.atgrp group's permissions
  // are on its roles.
  permissions: PermissionsView;
}

export const getRolesAndPermissions = createServerFn({ method: "GET" })
  .validator(Schema.decodeUnknownSync(OrgInput))
  .handler(({ data }) =>
    runEffect(
      "roles.get",
      Effect.gen(function* () {
        const { did, org } = yield* requireOrg(data.org);
        const kind = yield* groupKind(did, org);
        const [roles, permissions, members] = yield* Effect.all(
          [
            listRoles(did, org, kind),
            kind === "legacy"
              ? readPermissions(did, org)
              : Effect.succeed<PermissionsView>({
                  exists: false,
                  bindings: [],
                  assignable: [],
                }),
            listMembers(did, org, kind),
          ],
          { concurrency: "unbounded" },
        );
        return {
          kind,
          roles: roles.map((r) => ({
            ...r,
            memberCount: members.filter((m) => m.roles.includes(r.id)).length,
          })),
          permissions,
        } satisfies RolesPayload;
      }),
    ),
  );

// putRole creates or renames a role. For an org.atgrp group it also sets the
// role's permissions and the roles it may assign, when given, and pear only
// lets a manager grant what their own roles hold. For a legacy group pear
// requires community.configure.
export const putRole = createServerFn({ method: "POST" })
  .validator(
    Schema.decodeUnknownSync(
      Schema.Struct({
        org: Schema.String,
        role: Schema.String,
        name: Schema.String,
        description: Schema.optional(Schema.String),
        permissions: Schema.optional(Schema.Array(Schema.String)),
        canAssign: Schema.optional(Schema.Array(Schema.String)),
      }),
    ),
  )
  .handler(({ data }) =>
    runEffect(
      "roles.put",
      Effect.gen(function* () {
        const { did, org } = yield* requireOrg(data.org);
        if ((yield* groupKind(did, org)) === "atgrp") {
          yield* putAtgrpRole(did, org, data);
          return;
        }
        const role = data.role.trim();
        if (!/^[a-z0-9][a-z0-9-]{0,62}$/.test(role)) {
          return yield* new BadRequest({
            message: "Role ids are lowercase letters, digits and dashes",
          });
        }
        const habitat = yield* Habitat;
        const existing = yield* listRoles(did, org);
        yield* habitat.xrpc(
          did,
          community.opensocial.putRole.main,
          {
            body: {
              org,
              role,
              name: data.name.trim() || role,
              description: data.description?.trim() || undefined,
            },
          },
          viaGroup(org),
        );
        if (!existing.some((r) => r.id === role)) {
          yield* makeAssignable(did, org, role);
        }
      }),
    ),
  );

// putAtgrpRole writes an org.atgrp.role record as the group, keeping what
// the input leaves out (whether it's a default role, its permissions and
// canAssign).
const putAtgrpRole = Effect.fn("putAtgrpRole")(function* (
  did: string,
  org: string,
  input: {
    role: string;
    name: string;
    description?: string;
    permissions?: readonly string[];
    canAssign?: readonly string[];
  },
) {
  const role = input.role.trim();
  if (!atgrp.isValidRoleId(role)) {
    return yield* new BadRequest({
      message: "Role ids are at least 3 lowercase letters or dashes",
    });
  }
  const existing = (yield* listAtgrpRoles(did, org)).find((r) => r.id === role);
  yield* putGroupRecord(
    did,
    org,
    atgrp.membersSpace(org),
    atgrp.ROLE_COLLECTION,
    role,
    {
      displayName: input.name.trim() || role,
      description: input.description?.trim() || undefined,
      default: existing?.default || undefined,
      permissions: [...(input.permissions ?? existing?.permissions ?? [])],
      canAssign: [...(input.canAssign ?? existing?.canAssign ?? [])],
    },
  );
});

// makeAssignable lets every role that holds role.assign assign a role just
// created. pear only lets a member grant the roles their roles are listed as
// able to assign, and a new role is in nobody's list, so without this it
// couldn't be given to anyone (a 403) until someone edited the permissions.
// A group with no permissions record needs nothing: its admins may assign
// any declared role.
const makeAssignable = Effect.fn("makeAssignable")(function* (
  did: string,
  org: string,
  role: string,
) {
  const permissions = yield* readPermissions(did, org);
  if (!permissions.exists) return;
  const assignable = assignableWith(
    permissions.bindings,
    permissions.assignable,
    role,
  );
  if (!assignable) return;
  const habitat = yield* Habitat;
  yield* habitat.xrpc(
    did,
    community.opensocial.updatePermissions.main,
    {
      body: {
        org: org as DidString,
        bindings: permissions.bindings.map((b) => ({
          action: b.action,
          roles: [...b.roles],
        })),
        assignable,
      },
    },
    viaGroup(org),
  );
});

export const deleteRole = createServerFn({ method: "POST" })
  .validator(
    Schema.decodeUnknownSync(
      Schema.Struct({ org: Schema.String, role: Schema.String }),
    ),
  )
  .handler(({ data }) =>
    runEffect(
      "roles.delete",
      Effect.gen(function* () {
        const { did, org } = yield* requireOrg(data.org);
        if ((yield* groupKind(did, org)) === "atgrp") {
          yield* deleteGroupRecord(
            did,
            org,
            atgrp.membersSpace(org),
            atgrp.ROLE_COLLECTION,
            data.role,
          );
          return;
        }
        const habitat = yield* Habitat;
        yield* habitat.xrpc(
          did,
          community.opensocial.deleteRole.main,
          { body: { org, role: data.role } },
          viaGroup(org),
        );
      }),
    ),
  );

const Binding = Schema.Struct({
  action: Schema.String,
  roles: Schema.Array(Schema.String),
});
const Assignable = Schema.Struct({
  role: Schema.String,
  roles: Schema.Array(Schema.String),
});

// updatePermissions replaces which roles hold which actions and which roles
// each role may assign. pear requires community.configure.
export const updatePermissions = createServerFn({ method: "POST" })
  .validator(
    Schema.decodeUnknownSync(
      Schema.Struct({
        org: Schema.String,
        bindings: Schema.Array(Binding),
        assignable: Schema.Array(Assignable),
      }),
    ),
  )
  .handler(({ data }) =>
    runEffect(
      "roles.updatePermissions",
      Effect.gen(function* () {
        const { did, org } = yield* requireOrg(data.org);
        const habitat = yield* Habitat;
        yield* habitat.xrpc(
          did,
          community.opensocial.updatePermissions.main,
          {
            body: {
              org,
              bindings: data.bindings.map((b) => ({
                action: b.action,
                roles: [...b.roles],
              })),
              assignable: data.assignable.map((a) => ({
                role: a.role,
                roles: [...a.roles],
              })),
            },
          },
          viaGroup(org),
        );
        yield* Effect.logInfo("updated permissions", { org });
      }),
    ),
  );
