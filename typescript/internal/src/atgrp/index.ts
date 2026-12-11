import { SpaceRef, type DidString, type SpaceRefString } from "@atproto/syntax";
import { PermissionSet, type SpaceSelector } from "./permissions";

// Shared reading of Atmosphere Groups (org.atgrp) records for apps: where a
// group's records live, its roster, and what a member's roles allow. It only
// interprets records; fetching them is up to each app.

export { PermissionSet } from "./permissions";
export type { RecordAction, SpaceSelector, WriteAction } from "./permissions";

export const META_SPACE_TYPE = "org.atgrp.meta";
export const MEMBERS_SPACE_TYPE = "org.atgrp.members";
export const INBOX_SPACE_TYPE = "org.atgrp.inbox";

export const ABOUT_COLLECTION = "org.atgrp.about";
export const CONFIG_COLLECTION = "org.atgrp.config";
export const ROLE_COLLECTION = "org.atgrp.role";
export const MEMBERSHIP_COLLECTION = "org.atgrp.membership";
export const CONFIRMATION_COLLECTION = "org.atgrp.confirmation";
export const INVITE_COLLECTION = "org.atgrp.invite";

export const ADMIN_ROLE = "admin";
export const MEMBER_ROLE = "member";

const SELF = "self";

// metaSpace holds the group's about and config records. Anyone can read it.
export function metaSpace(group: string): SpaceRefString {
  return new SpaceRef(group as DidString, META_SPACE_TYPE, SELF).toString();
}

// membersSpace holds the group's roles and memberships, and its members'
// confirmations.
export function membersSpace(group: string): SpaceRefString {
  return new SpaceRef(group as DidString, MEMBERS_SPACE_TYPE, SELF).toString();
}

// inboxSpace is where groups write invites to user. The user hosts it.
export function inboxSpace(user: string): SpaceRefString {
  return new SpaceRef(user as DidString, INBOX_SPACE_TYPE, SELF).toString();
}

// selector describes a group's own space for permission checks.
export function selector(
  group: string,
  type: string,
  key = SELF,
): SpaceSelector {
  return { type, authority: group, key };
}

// A record as listed from a space: its key, author and value.
export interface ListedRecord {
  rkey: string;
  repo?: string;
  value: Record<string, unknown>;
}

function str(value: unknown): string | null {
  return typeof value === "string" ? value : null;
}

function strings(value: unknown): string[] {
  return Array.isArray(value)
    ? value.filter((v): v is string => typeof v === "string")
    : [];
}

export interface About {
  displayName: string | null;
  description: string | null;
  website: string | null;
  // The CID of the group's avatar blob, as the record's blob ref names it.
  avatarCid: string | null;
}

export function readAbout(value: Record<string, unknown> | undefined): About {
  return {
    displayName: str(value?.displayName),
    description: str(value?.description),
    website: str(value?.website),
    avatarCid: blobCid(value?.avatar),
  };
}

// The accepted types and largest size of a group's avatar, as the
// org.atgrp.about lexicon declares them.
export const AVATAR_MIME_TYPES = ["image/png", "image/jpeg", "image/webp"];
export const AVATAR_MAX_BYTES = 2_000_000;

// blobCid reads the CID out of a blob ref in its JSON form
// ({ $type: "blob", ref: { $link } }).
function blobCid(value: unknown): string | null {
  if (typeof value !== "object" || value === null) return null;
  const ref = (value as { ref?: unknown }).ref;
  if (typeof ref !== "object" || ref === null) return null;
  const link = (ref as { $link?: unknown }).$link;
  return typeof link === "string" && link ? link : null;
}

export type JoinPolicy = "open" | "approval" | "invite";

// readJoinPolicy reads org.atgrp.config. A missing or unknown policy is
// invite, the most restrictive.
export function readJoinPolicy(
  value: Record<string, unknown> | undefined,
): JoinPolicy {
  const p = value?.joinPolicy;
  return p === "open" || p === "approval" ? p : "invite";
}

export interface Role {
  id: string;
  displayName: string;
  description: string | null;
  // Granted to members admitted through requestJoin.
  default: boolean;
  permissions: string[];
  // Roles this role may assign, or "*" for every role.
  canAssign: string[];
}

export function readRole(record: ListedRecord): Role {
  const v = record.value;
  return {
    id: record.rkey,
    displayName: str(v.displayName) ?? record.rkey,
    description: str(v.description),
    default: v.default === true,
    permissions: strings(v.permissions),
    canAssign: strings(v.canAssign),
  };
}

// Role IDs follow label value syntax and are at least 3 characters.
export function isValidRoleId(id: string): boolean {
  return /^[a-z-]{3,}$/.test(id);
}

export interface Membership {
  did: string;
  roles: string[];
  createdAt: string | null;
  // Whether the member wrote a confirmation. Only confirmed members are in
  // the roster; the rest are still joining.
  confirmed: boolean;
}

// readMemberships pairs the group's membership records (keyed by member
// DID) with members' confirmations. A confirmation without a membership is
// ignored, as the spec says.
export function readMemberships(
  memberships: readonly ListedRecord[],
  confirmations: readonly ListedRecord[],
): Membership[] {
  const confirmed = new Set(
    confirmations.flatMap((c) => (c.repo ? [c.repo] : [])),
  );
  return memberships.map((m) => ({
    did: m.rkey,
    roles: strings(m.value.roles),
    createdAt: str(m.value.createdAt),
    confirmed: confirmed.has(m.rkey),
  }));
}

// Access is what one member may do in a group.
export interface Access {
  member: boolean;
  roles: string[];
  permissions: PermissionSet;
  // canAssign reports whether the member's roles may assign role.
  canAssign: (role: string) => boolean;
}

// access resolves member's roles the way pear does: the roles named in
// their membership, each role's permissions and canAssign combined. The
// group account itself holds everything.
export function access(
  group: string,
  member: string,
  memberships: readonly Membership[],
  roles: readonly Role[],
): Access {
  if (member === group) {
    return {
      member: true,
      roles: roles.map((r) => r.id),
      permissions: PermissionSet.everything(),
      canAssign: () => true,
    };
  }
  const mine = memberships.find((m) => m.did === member);
  if (!mine) {
    return {
      member: false,
      roles: [],
      permissions: PermissionSet.parse(group, []),
      canAssign: () => false,
    };
  }
  const held = roles.filter((r) => mine.roles.includes(r.id));
  const assignable = new Set(held.flatMap((r) => r.canAssign));
  return {
    member: true,
    roles: held.map((r) => r.id),
    permissions: PermissionSet.parse(
      group,
      held.flatMap((r) => r.permissions),
    ),
    canAssign: (role) =>
      assignable.has("*") || (isValidRoleId(role) && assignable.has(role)),
  };
}

// Capabilities are the group-management controls a member's access allows,
// for apps to show or hide. pear checks each write again.
export interface Capabilities {
  editAbout: boolean;
  editConfig: boolean;
  editRoles: boolean;
  // Change members' roles.
  assignRoles: boolean;
  // Remove (eject) members. Each role the member holds must also be one the
  // remover may assign (Access.canAssign).
  removeMembers: boolean;
  invite: boolean;
  createSpaces: boolean;
}

export function capabilities(group: string, a: Access): Capabilities {
  const meta = selector(group, META_SPACE_TYPE);
  const members = selector(group, MEMBERS_SPACE_TYPE);
  const anyInbox: SpaceSelector = {
    type: INBOX_SPACE_TYPE,
    authority: "*",
    key: SELF,
  };
  const p = a.permissions;
  return {
    editAbout: p.allowsRecord(meta, ABOUT_COLLECTION, "update"),
    editConfig: p.allowsRecord(meta, CONFIG_COLLECTION, "update"),
    editRoles: p.allowsRecord(members, ROLE_COLLECTION, "update"),
    assignRoles: p.allowsRecord(members, MEMBERSHIP_COLLECTION, "update"),
    removeMembers: p.allowsRecord(members, MEMBERSHIP_COLLECTION, "delete"),
    invite: p.allowsRecord(anyInbox, INVITE_COLLECTION, "create"),
    createSpaces: p.allowsManage(
      { type: "*", authority: group, key: "*" },
      "create",
    ),
  };
}

// PERMISSION_SET_SCOPES are the standard permission sets a role can carry,
// for role editors to offer, titled as their lexicons title them. Moderation
// isn't offered: Habitat doesn't moderate.
export const PERMISSION_SET_SCOPES = [
  {
    scope: "include:org.atgrp.authManageBasic",
    title: "Group profile",
    detail: "Edit the group's profile and rules.",
  },
  {
    scope: "include:org.atgrp.authManageMembers",
    title: "Group members",
    detail: "Manage the group's members, their roles, and invites.",
  },
  {
    scope: "include:org.atgrp.authManageAdmin",
    title: "Group administration",
    detail:
      "Manage everything in the group's info and member list, including its roles and what each role can do.",
  },
] as const;
