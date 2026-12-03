import { createServerFn } from "@tanstack/react-start";
import {
  currentDatetimeString,
  ifDatetimeString,
  SpaceRef,
} from "@atproto/syntax";
import { com, org as atgrpLex } from "api";
import { Effect, Schema } from "effect";
import * as atgrp from "internal/atgrp";
import { BadRequest } from "@/server/effect/errors";
import { orgFn, orgInput } from "@/server/effect/orgFn";
import { Habitat, OAuth } from "@/server/effect/services";
import {
  groupAccess,
  requireAssignable,
  requireCan,
  requireCanAssignEntries,
} from "@/server/groupAuthz";
import { groupCapabilities } from "@/server/groups";
import {
  clearGroupRecords,
  deleteGroupRecord,
  putGroupRecord,
  writeInvite,
} from "@/server/groupWrites";
import { groupSnapshot } from "@/server/groupSnapshot";
import {
  getProfiles,
  listMembers,
  roleView,
  roster,
  type MemberView,
  type RoleView,
} from "@/server/groups";

// Managing a group: its roster and invites, its roles and what they're
// allowed to do. The group's records are written as the group through the
// member's own group session (groupWrites.ts), which pear narrows to their
// roles. Reads of the roster and roles come from the request's
// GroupSnapshot, so each is read once however often a function asks.

export type { MemberView, RoleView };

export const listGroupMembers = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(orgFn("members.list", ({ did, org }) => listMembers(did, org)));

export interface PendingInviteView {
  id: string;
  invitee: string;
  inviteeHandle: string | null;
  inviteeName: string | null;
  inviteeAvatarUrl: string | null;
}

// listGroupInvites lists the invites the group has sent that haven't been
// redeemed. The group can't read invitees' inboxes, but pear's listSpaces
// returns every space the group holds a repo in, and the group holds one in
// an invitee's inbox for as long as its invite is there (a redeemed or
// revoked invite is deleted). An invitee who has since joined is dropped.
// id is the invitee's DID, which revokeInvite takes.
export const listGroupInvites = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("members.listInvites", ({ did, org }) =>
      Effect.gen(function* () {
        // Pending invites are for members whose roles may invite.
        const access = yield* groupAccess(did, org);
        if (!groupCapabilities(org, access).invite) return [];
        const snapshot = yield* groupSnapshot(did, org);
        const [invitees, memberships] = yield* Effect.all(
          [listInvitedInboxes(org), snapshot.memberships],
          { concurrency: "unbounded" },
        );
        const members = new Set(memberships.map((m) => m.did));
        const pending = invitees.filter((invitee) => !members.has(invitee));
        const profiles = yield* getProfiles(did, pending, org);
        return pending.map((invitee): PendingInviteView => {
          const p = profiles.get(invitee);
          return {
            id: invitee,
            invitee,
            inviteeHandle: p?.handle ?? null,
            inviteeName: p?.displayName ?? null,
            inviteeAvatarUrl: p?.avatarUrl ?? null,
          };
        });
      }),
    ),
  );

// listInvitedInboxes returns the owners of the inbox spaces the group has
// written an invite into, as the group.
const listInvitedInboxes = Effect.fn("listInvitedInboxes")(function* (
  org: string,
) {
  const habitat = yield* Habitat;
  const { spaces } = yield* habitat.xrpc(
    org,
    com.atproto.space.listSpaces.main,
    {
      params: { spaceType: atgrp.INBOX_SPACE_TYPE },
    },
  );
  return spaces.map((s): string => SpaceRef.parse(s.space).spaceDid);
});

// inviteMember invites someone, by handle or DID: it writes an
// org.atgrp.invite into the invitee's inbox as the group. An invite carries
// no roles: the group admits with its default roles, and managers assign
// others after. Inviting someone with a pending invite leaves that one as
// it is.
export const inviteMember = createServerFn({ method: "POST" })
  .validator(orgInput({ invitee: Schema.String }))
  .handler(
    orgFn("members.invite", ({ did, org }, input) =>
      Effect.gen(function* () {
        yield* requireCan(did, org, "invite");
        const oauth = yield* OAuth;
        const who = input.invitee.trim().replace(/^@/, "");
        const { did: invitee } = yield* Effect.tryPromise({
          try: () => oauth.identityResolver.resolve(who),
          catch: () => new BadRequest({ message: `Couldn't find ${who}` }),
        });
        const snapshot = yield* groupSnapshot(did, org);
        const [memberships, invited] = yield* Effect.all(
          [snapshot.memberships, listInvitedInboxes(org)],
          { concurrency: "unbounded" },
        );
        if (memberships.some((m) => m.did === invitee)) {
          return yield* new BadRequest({
            message: "They're already in the group",
          });
        }
        if (invited.includes(invitee)) return { id: invitee };
        yield* writeInvite(org, invitee).pipe(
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
      }),
    ),
  );

// revokeInvite revokes a pending invite: id is the invitee's DID, and the
// group's invite is cleared from their inbox.
export const revokeInvite = createServerFn({ method: "POST" })
  .validator(orgInput({ id: Schema.String }))
  .handler(
    orgFn("members.revokeInvite", ({ did, org }, { id }) =>
      Effect.gen(function* () {
        yield* requireCan(did, org, "invite");
        yield* clearGroupRecords(org, atgrp.inboxSpace(id));
      }),
    ),
  );

// assignRoles sets a member's full role set: it rewrites their membership
// record as the group, keeping when they joined. Each role they gain or
// lose must be one the member's own roles may assign.
export const assignRoles = createServerFn({ method: "POST" })
  .validator(
    orgInput({ member: Schema.String, roles: Schema.Array(Schema.String) }),
  )
  .handler(
    orgFn("members.assignRoles", ({ did, org }, { member, roles }) =>
      Effect.gen(function* () {
        const access = yield* requireCan(did, org, "assignRoles");
        const snapshot = yield* groupSnapshot(did, org);
        const current = (yield* snapshot.memberships).find(
          (m) => m.did === member,
        );
        if (!current) {
          return yield* new BadRequest({ message: "They aren't in the group" });
        }
        if (roles.length === 0) {
          return yield* new BadRequest({
            message: "Give them at least one role",
          });
        }
        const changed = [
          ...roles.filter((r) => !current.roles.includes(r)),
          ...current.roles.filter((r) => !roles.includes(r)),
        ];
        yield* requireAssignable(access, changed);
        yield* putGroupRecord(
          org,
          atgrp.membersSpace(org),
          atgrpLex.atgrp.membership.main,
          member,
          {
            roles: [...roles],
            createdAt:
              ifDatetimeString(current.createdAt) ?? currentDatetimeString(),
          },
        );
        yield* Effect.logInfo("assigned roles", { org, member, roles });
      }),
    ),
  );

// --- Roles & access ---------------------------------------------------------

export interface RolesPayload {
  roles: (RoleView & { memberCount: number })[];
}

// getRolesAndPermissions lists the group's roles, each with how many of the
// group's members hold it.
export const getRolesAndPermissions = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("roles.get", ({ did, org }) =>
      Effect.gen(function* () {
        const snapshot = yield* groupSnapshot(did, org);
        const [roles, members] = yield* Effect.all(
          [snapshot.roles, roster(did, org)],
          { concurrency: "unbounded" },
        );
        return {
          roles: roles.map((r) => ({
            ...roleView(r),
            memberCount: members.filter((m) => m.roles.includes(r.id)).length,
          })),
        } satisfies RolesPayload;
      }),
    ),
  );

// putRole creates or renames a role, and sets its permissions and the roles
// it may assign when given: it writes an org.atgrp.role record as the
// group, keeping what the input leaves out (whether it's a default role, its
// permissions and canAssign). The member's roles must let them edit roles
// and assign this one, and any role they add to its canAssign list.
export const putRole = createServerFn({ method: "POST" })
  .validator(
    orgInput({
      role: Schema.String,
      name: Schema.String,
      description: Schema.optional(Schema.String),
      permissions: Schema.optional(Schema.Array(Schema.String)),
      canAssign: Schema.optional(Schema.Array(Schema.String)),
    }),
  )
  .handler(
    orgFn("roles.put", ({ did, org }, input) =>
      Effect.gen(function* () {
        const role = input.role.trim();
        if (!atgrp.isValidRoleId(role)) {
          return yield* new BadRequest({
            message: "Role ids are at least 3 lowercase letters or dashes",
          });
        }
        const access = yield* requireCan(did, org, "editRoles");
        yield* requireAssignable(access, [role]);
        const snapshot = yield* groupSnapshot(did, org);
        const existing = (yield* snapshot.roles).find((r) => r.id === role);
        if (input.canAssign) {
          yield* requireCanAssignEntries(
            access,
            input.canAssign.filter((e) => !existing?.canAssign.includes(e)),
          );
        }
        yield* putGroupRecord(
          org,
          atgrp.membersSpace(org),
          atgrpLex.atgrp.role.main,
          role,
          {
            displayName: input.name.trim() || role,
            description: input.description?.trim() || undefined,
            default: existing?.default || undefined,
            permissions: [
              ...(input.permissions ?? existing?.permissions ?? []),
            ],
            canAssign: [...(input.canAssign ?? existing?.canAssign ?? [])],
          },
        );
      }),
    ),
  );

export const deleteRole = createServerFn({ method: "POST" })
  .validator(orgInput({ role: Schema.String }))
  .handler(
    orgFn("roles.delete", ({ did, org }, { role }) =>
      Effect.gen(function* () {
        const access = yield* requireCan(did, org, "editRoles");
        yield* requireAssignable(access, [role]);
        yield* deleteGroupRecord(
          org,
          atgrp.membersSpace(org),
          atgrpLex.atgrp.role.main,
          role,
        );
      }),
    ),
  );
