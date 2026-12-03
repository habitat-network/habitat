import { Effect } from "effect";
import * as atgrp from "internal/atgrp";
import { Forbidden } from "./effect/errors";
import { groupCapabilities, type GroupCapabilities } from "./groups";
import { groupSnapshot } from "./groupSnapshot";

// The app's role checks on the group's session. An org.atgrp group has one
// session in this app, which an admin connected and every member's group
// writes go through: the Atmosphere Groups spec's "shared application
// session". pear limits that session to the connecting admin's roles, so
// it's the app's job to check that the member asking may do what they ask
// before it writes as the group for them. Every server function that writes
// as the group starts with one of these checks.
//
// Each check reads the member's access the way pear resolves it (their
// membership, their roles' permissions and canAssign), from the request's
// snapshot of the group's members space.

// groupAccess is did's access in org: the roles their membership names, and
// what those roles grant.
export const groupAccess = Effect.fn("groupAccess")(function* (
  did: string,
  org: string,
) {
  const snapshot = yield* groupSnapshot(did, org);
  const [memberships, roles] = yield* Effect.all(
    [snapshot.memberships, snapshot.roles],
    { concurrency: "unbounded" },
  );
  return atgrp.access(org, did, memberships, roles);
});

// requireCan fails with Forbidden unless did's roles in org allow
// capability.
export const requireCan = Effect.fn("requireCan")(function* (
  did: string,
  org: string,
  capability: keyof GroupCapabilities,
) {
  const access = yield* groupAccess(did, org);
  if (!groupCapabilities(org, access)[capability]) {
    return yield* new Forbidden({ message: refusals[capability] });
  }
  return access;
});

const refusals: Record<keyof GroupCapabilities, string> = {
  editAbout: "Your roles don't let you edit this group's profile.",
  editConfig: "Your roles don't let you change this group's settings.",
  editRoles: "Your roles don't let you edit this group's roles.",
  assignRoles: "Your roles don't let you change members' roles.",
  invite: "Your roles don't let you invite people to this group.",
  createSpaces: "Your roles don't let you create spaces in this group.",
  configureMcp: "Your roles don't let you configure this group's MCP servers.",
};

// requireAssignable fails with Forbidden unless access may assign every one
// of roles: each role a member gains or loses, or whose grants are changed,
// must be in the union of the canAssign lists of the member's own roles.
// pear checks this against the connecting admin's roles, which is not the
// member asking, so the app checks it for them.
export function requireAssignable(
  access: atgrp.Access,
  roles: Iterable<string>,
) {
  const refused = [...new Set(roles)].filter((r) => !access.canAssign(r));
  return refused.length === 0
    ? Effect.void
    : Effect.fail(
        new Forbidden({
          message: `Your roles don't let you assign ${refused.join(", ")}.`,
        }),
      );
}

// requireCanAssignEntries fails with Forbidden unless access may put each of
// entries in a role's canAssign list: a role the member's own canAssign
// union covers, and "*" only when that union includes "*". Otherwise anyone
// who can edit roles could give their own role every other.
export function requireCanAssignEntries(
  access: atgrp.Access,
  entries: Iterable<string>,
) {
  // "*" isn't a role id, so canAssign("*") holds only for a union with "*".
  const refused = [...new Set(entries)].filter((e) => !access.canAssign(e));
  return refused.length === 0
    ? Effect.void
    : Effect.fail(
        new Forbidden({
          message: `Your roles don't let you let a role assign ${refused.join(", ")}.`,
        }),
      );
}
