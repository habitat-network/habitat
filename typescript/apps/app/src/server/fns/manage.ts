import { createServerFn } from "@tanstack/react-start";
import {
  currentDatetimeString,
  ifDatetimeString,
  SpaceRef,
  type DidString,
} from "@atproto/syntax";
import { com, org as atgrpLex } from "api";
import { errorNamed } from "@/server/xrpc/errors";
import { Effect, Schema } from "effect";
import * as atgrp from "internal/atgrp";
import { BadRequest } from "@/server/effect/errors";
import { orgFn, orgInput } from "@/server/effect/orgFn";
import { OAuth } from "@/server/effect/services";
import { Xrpc } from "@/server/xrpc/client";
import {
  groupAccess,
  groupCapabilities,
  groupRoles,
  requireAssignable,
  requireCan,
  requireCanAssignEntries,
  roleView,
  type RoleView,
} from "@/server/group/access";
import {
  getProfiles,
  listMembers,
  roster,
  type MemberView,
} from "@/server/group/profile";
import { groupRepo, writeInvite } from "@/server/group/writes";

// Managing a group: its roster and invites, its roles and what they're
// allowed to do. The group's records are written as the group through the
// member's own group session (../group/writes.ts), which pear narrows to their
// roles. Reads of the roster and roles come from the request's
// GroupAccess, so each is read once however often a function asks.

export type { MemberView, RoleView };

export const listGroupMembers = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("members.list", function* ({ did, org }) {
      return yield* listMembers(did, org);
    }),
  );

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
    orgFn("members.listInvites", function* ({ did, org }) {
      // Pending invites are for members whose roles may invite.
      const access = yield* groupAccess(did, org);
      if (!groupCapabilities(org, access).invite) return [];
      const [invitees, memberships] = yield* Effect.all(
        [listInvitedInboxes(org), roster(did, org)],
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
  );

// listInvitedInboxes returns the owners of the inbox spaces the group has
// written an invite into, as the group.
const listInvitedInboxes = Effect.fn("listInvitedInboxes")(function* (
  org: DidString,
) {
  const xrpc = yield* Xrpc;
  const { spaces } = yield* xrpc
    .asGroup(org)
    .call(com.atproto.space.listSpaces.main, {
      params: { spaceType: atgrp.INBOX_SPACE_TYPE },
    });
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
    orgFn("members.invite", function* ({ did, org }, input) {
      yield* requireCan(did, org, "invite");
      const oauth = yield* OAuth;
      const who = input.invitee.trim().replace(/^@/, "");
      const { did: invitee } = yield* Effect.tryPromise({
        try: () => oauth.identityResolver.resolve(who),
        catch: () => new BadRequest({ message: `Couldn't find ${who}` }),
      });
      const [memberships, invited] = yield* Effect.all(
        [roster(did, org), listInvitedInboxes(org)],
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
          e._tag === "HabitatError" && errorNamed("SpaceNotFound")(e)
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
  );

// revokeInvite revokes a pending invite: id is the invitee's DID, and the
// group's invite is cleared from their inbox.
export const revokeInvite = createServerFn({ method: "POST" })
  .validator(orgInput({ id: Schema.String }))
  .handler(
    orgFn("members.revokeInvite", function* ({ did, org }, { id }) {
      yield* requireCan(did, org, "invite");
      const group = yield* groupRepo(org);
      yield* group.clear(atgrp.inboxSpace(id));
    }),
  );

// assignRoles sets a member's full role set: it rewrites their membership
// record as the group, keeping when they joined. Each role they gain or
// lose must be one the member's own roles may assign.
export const assignRoles = createServerFn({ method: "POST" })
  .validator(
    orgInput({ member: Schema.String, roles: Schema.Array(Schema.String) }),
  )
  .handler(
    orgFn("members.assignRoles", function* ({ did, org }, { member, roles }) {
      const access = yield* requireCan(did, org, "assignRoles");
      const current = (yield* roster(did, org)).find((m) => m.did === member);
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
      const group = yield* groupRepo(org);
      yield* group.put(
        atgrpLex.atgrp.membership.main,
        { space: atgrp.membersSpace(org), rkey: member },
        {
          roles: [...roles],
          createdAt:
            ifDatetimeString(current.createdAt) ?? currentDatetimeString(),
        },
      );
      yield* Effect.logInfo("assigned roles", { org, member, roles });
    }),
  );

// removeMember ejects a member: it deletes their membership record as the
// group, which takes them off the roster and out of the writers of the
// group's spaces. Every role they hold must be one the remover's roles may
// assign (atgrp spec), and pear refuses removing the group's last admin.
// Their own confirmation stays in their repo; without a membership it puts
// them on no roster. To remove yourself, leave the group instead.
export const removeMember = createServerFn({ method: "POST" })
  .validator(orgInput({ member: Schema.String }))
  .handler(
    orgFn("members.remove", function* ({ did, org }, { member }) {
      if (member === did) {
        return yield* new BadRequest({
          message: "To remove yourself, leave the group instead.",
        });
      }
      const access = yield* requireCan(did, org, "removeMembers");
      const current = (yield* roster(did, org)).find((m) => m.did === member);
      if (!current) {
        return yield* new BadRequest({ message: "They aren't in the group" });
      }
      yield* requireAssignable(access, current.roles);
      const group = yield* groupRepo(org);
      yield* group
        .delete(atgrpLex.atgrp.membership.main, {
          space: atgrp.membersSpace(org),
          rkey: member,
        })
        .pipe(
          Effect.mapError((e) =>
            e._tag === "HabitatError" &&
            e.status === 400 &&
            e.detail?.includes("last group administrator")
              ? new BadRequest({
                  message:
                    "They're the group's last admin. Make someone else an admin first.",
                })
              : e,
          ),
        );
      yield* Effect.logInfo("removed member", { org, member });
    }),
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
    orgFn("roles.get", function* ({ did, org }) {
      const [roles, members] = yield* Effect.all(
        [groupRoles(did, org), roster(did, org)],
        { concurrency: "unbounded" },
      );
      return {
        roles: roles.map((r) => ({
          ...roleView(r),
          memberCount: members.filter((m) => m.roles.includes(r.id)).length,
        })),
      } satisfies RolesPayload;
    }),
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
    orgFn("roles.put", function* ({ did, org }, input) {
      const role = input.role.trim();
      if (!atgrp.isValidRoleId(role)) {
        return yield* new BadRequest({
          message: "Role ids are at least 3 lowercase letters or dashes",
        });
      }
      const access = yield* requireCan(did, org, "editRoles");
      yield* requireAssignable(access, [role]);
      const existing = (yield* groupRoles(did, org)).find((r) => r.id === role);
      if (input.canAssign) {
        yield* requireCanAssignEntries(
          access,
          input.canAssign.filter((e) => !existing?.canAssign.includes(e)),
        );
      }
      const group = yield* groupRepo(org);
      const description = input.description?.trim();
      yield* group.put(
        atgrpLex.atgrp.role.main,
        { space: atgrp.membersSpace(org), rkey: role },
        {
          displayName: input.name.trim() || role,
          // Left out rather than undefined: the record encoder refuses
          // undefined values.
          ...(description ? { description } : {}),
          ...(existing?.default ? { default: true } : {}),
          permissions: [...(input.permissions ?? existing?.permissions ?? [])],
          canAssign: [...(input.canAssign ?? existing?.canAssign ?? [])],
        },
      );
    }),
  );

export const deleteRole = createServerFn({ method: "POST" })
  .validator(orgInput({ role: Schema.String }))
  .handler(
    orgFn("roles.delete", function* ({ did, org }, { role }) {
      const access = yield* requireCan(did, org, "editRoles");
      yield* requireAssignable(access, [role]);
      const group = yield* groupRepo(org);
      yield* group.delete(atgrpLex.atgrp.role.main, {
        space: atgrp.membersSpace(org),
        rkey: role,
      });
    }),
  );
