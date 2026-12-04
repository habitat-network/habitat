import type { DidString } from "@atproto/syntax";
import { org as lex } from "api";
import { Cache, Context, Effect, Layer } from "effect";
import * as atgrp from "internal/atgrp";
import { Forbidden } from "@/server/effect/errors";
import { Database } from "@/server/effect/services";
import { Xrpc } from "@/server/xrpc/client";
import { SpaceCredentials } from "@/server/xrpc/credential";
import type { CallError } from "@/server/xrpc/errors";
import { groupRecords } from "./reader";

// Who may do what in a group, read live from the group's members space:
// the app's role checks on the group's session. An org.atgrp group has one
// session in this app, which an admin connected and every member's group
// writes go through: the Atmosphere Groups spec's "shared application
// session". pear limits that session to the connecting admin's roles, so
// it's the app's job to check that the member asking may do what they ask
// before it writes as the group for them. Every server function that writes
// as the group starts with one of these checks.
//
// Capabilities always come from here, never from the memberships index,
// whose roles are for display only.

export class GroupAccess extends Context.Service<
  GroupAccess,
  {
    // membership is did's membership record in org, read as the group (one
    // getRecord), or undefined when they have none.
    readonly membership: (
      org: DidString,
      did: DidString,
    ) => Effect.Effect<atgrp.Membership | undefined, CallError>;
    // roles is org's role records, read on reader's behalf.
    readonly roles: (
      org: DidString,
      reader: DidString,
    ) => Effect.Effect<ReadonlyArray<atgrp.Role>, CallError>;
    // roster is org's membership records, read on reader's behalf.
    readonly roster: (
      org: DidString,
      reader: DidString,
    ) => Effect.Effect<ReadonlyArray<atgrp.Membership>, CallError>;
    // access is what did may do in org: their membership record and the
    // roles it names, resolved the way pear resolves them.
    readonly access: (
      org: DidString,
      did: DidString,
    ) => Effect.Effect<atgrp.Access, CallError>;
  }
>()("app/GroupAccess") {
  // layer keeps each read for as long as the layer lives (a request; see
  // RequestLayer in ../effect/layers.ts).
  static readonly layer = Layer.effect(
    GroupAccess,
    Effect.gen(function* () {
      const services = yield* Effect.context<
        Database | Xrpc | SpaceCredentials
      >();
      const provide = <A, E>(
        effect: Effect.Effect<A, E, Database | Xrpc | SpaceCredentials>,
      ) => Effect.provide(effect, services);
      const cache = <A>(lookup: (key: string) => Effect.Effect<A, CallError>) =>
        Cache.make({ capacity: 64, lookup });

      const memberships = yield* cache((key) => {
        const [org, did] = key.split(" ") as [DidString, DidString];
        return provide(
          Effect.gen(function* () {
            const records = yield* groupRecords(org, did);
            const value = yield* records.get(lex.atgrp.membership.main, {
              space: atgrp.membersSpace(org),
              rkey: did,
            });
            if (!value) return undefined;
            return atgrp.readMemberships([{ rkey: did, value }], [])[0];
          }),
        );
      });
      const roles = yield* cache((key) => {
        const [org, reader] = key.split(" ") as [DidString, DidString];
        return provide(
          Effect.gen(function* () {
            const records = yield* groupRecords(org, reader);
            const list = yield* records.list(
              lex.atgrp.role.main,
              atgrp.membersSpace(org),
            );
            return list.map((r) => atgrp.readRole(r));
          }),
        );
      });
      const rosters = yield* cache((key) => {
        const [org, reader] = key.split(" ") as [DidString, DidString];
        return provide(
          Effect.gen(function* () {
            const records = yield* groupRecords(org, reader);
            const list = yield* records.list(
              lex.atgrp.membership.main,
              atgrp.membersSpace(org),
            );
            return atgrp.readMemberships(list, []);
          }),
        );
      });

      const service = GroupAccess.of({
        membership: (org, did) => Cache.get(memberships, `${org} ${did}`),
        roles: (org, reader) => Cache.get(roles, `${org} ${reader}`),
        roster: (org, reader) => Cache.get(rosters, `${org} ${reader}`),
        access: Effect.fn("GroupAccess.access")(function* (org, did) {
          const [mine, all] = yield* Effect.all(
            [service.membership(org, did), service.roles(org, did)],
            { concurrency: "unbounded" },
          );
          return atgrp.access(org, did, mine ? [mine] : [], all);
        }),
      });
      return service;
    }),
  );
}

// GroupCapabilities are the management controls a member's roles allow,
// read straight from the permissions their roles grant (Atmosphere Groups
// has no named actions), so pages can hide what the member can't use. pear
// checks every write again.
export interface GroupCapabilities extends atgrp.Capabilities {
  // Add, update and remove the group's MCP servers: the role grants rpc:
  // permission for Habitat's MCP configuration methods.
  configureMcp: boolean;
}

// MCP_CONFIGURE_METHOD stands for the MCP configuration methods, which the
// admin role grants together (internal/atgrp MCPConfigureMethods in pear).
const MCP_CONFIGURE_METHOD = "network.habitat.mcp.addServer";

export function groupCapabilities(
  org: string,
  a: atgrp.Access,
): GroupCapabilities {
  return {
    ...atgrp.capabilities(org, a),
    configureMcp:
      a.member && a.permissions.allowsRpc(MCP_CONFIGURE_METHOD, "*"),
  };
}

export interface RoleView {
  id: string;
  name: string;
  description: string | null;
  // The role's group-wide permissions and the roles it may assign.
  permissions: string[];
  canAssign: string[];
}

export function roleView(r: atgrp.Role): RoleView {
  return {
    id: r.id,
    name: r.displayName,
    description: r.description,
    permissions: r.permissions,
    canAssign: r.canAssign,
  };
}

// groupRoles is org's role records, read on did's behalf.
export const groupRoles = (did: DidString, org: DidString) =>
  GroupAccess.use((a) => a.roles(org, did));

// groupAccess is did's access in org.
export const groupAccess = (did: DidString, org: DidString) =>
  GroupAccess.use((a) => a.access(org, did));

// requireCan fails with Forbidden unless did's roles in org allow
// capability.
export const requireCan = Effect.fn("requireCan")(function* (
  did: DidString,
  org: DidString,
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

// anyGroupSpace selects every one of org's spaces.
function anyGroupSpace(org: string): atgrp.SpaceSelector {
  return { type: "*", authority: org, key: "*" };
}

// isGroupAdmin reports whether a's roles make the member an admin of org:
// they may read and manage every one of its spaces, as the built-in admin
// role's space grant allows. Connecting the group needs one, because pear
// narrows the group's own session to the roles of the member who authorized
// it, and every member's file and app reads go through that session.
export function isGroupAdmin(org: string, a: atgrp.Access): boolean {
  const anySpace = anyGroupSpace(org);
  return (
    a.permissions.allowsRecord(anySpace, "", "read") &&
    a.permissions.allowsManage(anySpace, "update")
  );
}

// isAdminOf reports whether did is an admin of org.
export const isAdminOf = Effect.fn("isAdminOf")(function* (
  did: DidString,
  org: DidString,
) {
  return isGroupAdmin(org, yield* groupAccess(did, org));
});

// requireGroupAdmin fails with Forbidden unless did is an admin of org.
// Connecting and disconnecting the group's own session are, since that
// session serves every member.
export const requireGroupAdmin = Effect.fn("requireGroupAdmin")(function* (
  did: DidString,
  org: DidString,
  message: string,
) {
  if (!(yield* isAdminOf(did, org))) return yield* new Forbidden({ message });
});
