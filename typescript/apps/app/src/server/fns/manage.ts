import { createServerFn } from "@tanstack/react-start";
import { SpaceRef, type NsidString } from "@atproto/syntax";
import { Effect, Schema } from "effect";
import * as atgrp from "internal/atgrp";
import { BadRequest } from "@/server/effect/errors";
import { requireOrg } from "@/server/effect/member";
import { runEffect } from "@/server/effect/run";
import { resolveIdentity } from "@/server/oauth";
import { asManager, AppEnv } from "@/server/effect/services";
import {
  clearGroupRecords,
  createGroupRecord,
  deleteGroupRecord,
  putGroupRecord,
} from "@/server/groupWrites";
import {
  getProfiles,
  listAtgrpMemberships,
  listAtgrpRoles,
  listMembers,
  listRoles,
  type MemberView,
  type RoleView,
} from "@/server/groups";

// Managing a group: its roster and invites, its roles and what they're
// allowed to do. The group's records are written as the group through the
// member's own group session (groupWrites.ts), which pear narrows to their
// roles.

export type { MemberView, RoleView };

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
}

// listGroupInvites lists the group's outstanding invites.
export const listGroupInvites = createServerFn({ method: "GET" })
  .validator(Schema.decodeUnknownSync(OrgInput))
  .handler(({ data }) =>
    runEffect(
      "members.listInvites",
      Effect.gen(function* () {
        const { did, org } = yield* requireOrg(data.org);
        return yield* listAtgrpInvites(did, org);
      }),
    ),
  );

// listAtgrpInvites lists the invites the group has sent that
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
  const profiles = yield* getProfiles(pending);
  return pending.map((invitee): PendingInviteView => {
    const p = profiles.get(invitee);
    return {
      id: invitee,
      invitee,
      inviteeHandle: p?.handle ?? null,
      inviteeName: p?.displayName ?? null,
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

// inviteMember invites someone, by handle or DID. An invite carries no
// roles: the group admits with its default roles, and managers assign others
// after.
export const inviteMember = createServerFn({ method: "POST" })
  .validator(
    Schema.decodeUnknownSync(
      Schema.Struct({
        org: Schema.String,
        invitee: Schema.String,
      }),
    ),
  )
  .handler(({ data }) =>
    runEffect(
      "members.invite",
      Effect.gen(function* () {
        const { did, org } = yield* requireOrg(data.org);
        const env = yield* AppEnv;
        const who = data.invitee.trim().replace(/^@/, "");
        const identity = yield* Effect.tryPromise({
          try: () => resolveIdentity(env, who),
          catch: () => new BadRequest({ message: `Couldn't find ${who}` }),
        });
        return yield* inviteToAtgrp(did, org, identity.did);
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

// revokeInvite revokes a pending invite: id is the invitee's DID, and the
// group's invite is cleared from their inbox.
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
        yield* clearGroupRecords(did, org, atgrp.inboxSpace(data.id));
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
        yield* assignAtgrpRoles(did, org, data.member, data.roles);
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

// --- Roles & access ---------------------------------------------------------

export interface RolesPayload {
  roles: (RoleView & { memberCount: number })[];
}

export const getRolesAndPermissions = createServerFn({ method: "GET" })
  .validator(Schema.decodeUnknownSync(OrgInput))
  .handler(({ data }) =>
    runEffect(
      "roles.get",
      Effect.gen(function* () {
        const { did, org } = yield* requireOrg(data.org);
        const [roles, members] = yield* Effect.all(
          [listRoles(did, org), listMembers(did, org)],
          { concurrency: "unbounded" },
        );
        return {
          roles: roles.map((r) => ({
            ...r,
            memberCount: members.filter((m) => m.roles.includes(r.id)).length,
          })),
        } satisfies RolesPayload;
      }),
    ),
  );

// putRole creates or renames a role, and sets its permissions and the roles
// it may assign when given. pear only lets a manager grant what their own
// roles hold.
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
        yield* putAtgrpRole(did, org, data);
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
        yield* deleteGroupRecord(
          did,
          org,
          atgrp.membersSpace(org),
          atgrp.ROLE_COLLECTION,
          data.role,
        );
      }),
    ),
  );
