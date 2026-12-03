import type { DidString } from "@atproto/syntax";
import { network } from "api";
import { Effect } from "effect";
import * as atgrp from "internal/atgrp";
import { connectedOrgNames, deleteConnectedOrg, isConnectedOrg } from "@/db";
import { Forbidden, HabitatError, OrgNotConnected } from "./effect/errors";
import {
  AppEnv,
  Database,
  Habitat,
  OAuth,
  type CallOptions,
} from "./effect/services";
import { groupAvatarUrl } from "@/lib/groupAvatar";
import { groupSnapshot } from "./groupSnapshot";
import { readRepoRecordIfReadable } from "./spaceReads";

// Reads and writes of a group's records (its profile, roster and roles),
// shared by the server functions in ./fns. Groups are Atmosphere Groups
// (org.atgrp): a meta space holding their about record and a members space
// holding their roles and memberships. Management-plane calls are made as
// the signed-in member, proxied to the group's own Habitat instance, so
// pear's permission checks decide what each member may do; the app only
// shapes the results.

// viaGroup proxies a call to the group's own Habitat instance.
export function viaGroup(org: string): CallOptions {
  return { proxy: org };
}

// viaInstance proxies a call to this app's Habitat instance, for
// management-plane calls not about one group (creating one, listing the
// member's invites).
export const viaInstance = Effect.gen(function* () {
  const env = yield* AppEnv;
  return { proxy: `did:web:${new URL(env.APP_HABITAT_URL).host}` };
});

export interface GroupProfile {
  name: string | null;
  description: string | null;
  // Where the browser loads the group's avatar, or null when it has none
  // (it's shown its generated one).
  avatarUrl: string | null;
}

// readGroupProfile reads a group's name, description and avatar from its
// org.atgrp.about record, which anyone may read. A profile that isn't there,
// or that the group's host fails to answer for, comes back empty rather than
// failing the page around it. An expired session still fails, so the member
// is signed out.
export const readGroupProfile = Effect.fn("readGroupProfile")(function* (
  did: string,
  org: string,
) {
  const about = yield* readRepoRecordIfReadable(
    did,
    atgrp.metaSpace(org),
    org,
    atgrp.ABOUT_COLLECTION,
    "self",
  ).pipe(
    Effect.catchTag("HabitatError", (e) =>
      Effect.logWarning("reading a group's profile failed", e).pipe(
        Effect.as(undefined),
      ),
    ),
  );
  if (about === undefined) {
    return {
      name: null,
      description: null,
      avatarUrl: null,
    } satisfies GroupProfile;
  }
  const a = atgrp.readAbout(about);
  return {
    name: a.displayName,
    description: a.description,
    avatarUrl: a.avatarCid ? groupAvatarUrl(org, a.avatarCid) : null,
  } satisfies GroupProfile;
});

export interface MemberView {
  did: string;
  roles: string[];
  handle: string | null;
  displayName: string | null;
  avatarUrl: string | null;
  updatedAt: string | null;
}

// roster is the group's members, as its membership records list them.
export const roster = Effect.fn("roster")(function* (did: string, org: string) {
  const snapshot = yield* groupSnapshot(did, org);
  return yield* snapshot.memberships;
});

// listMembers reads the group's roster and each member's profile.
export const listMembers = Effect.fn("listMembers")(function* (
  did: string,
  org: string,
) {
  const members = yield* roster(did, org);
  const profiles = yield* getProfiles(
    did,
    members.map((m) => m.did),
    org,
  );
  return members.map((m): MemberView => {
    const profile = profiles.get(m.did);
    return {
      did: m.did,
      roles: m.roles,
      handle: profile?.handle ?? null,
      displayName: profile?.displayName ?? null,
      avatarUrl: profile?.avatarUrl ?? null,
      updatedAt: m.createdAt,
    };
  });
});

export interface ProfileView {
  did: DidString;
  handle?: string;
  displayName?: string;
  bio?: string;
  avatarUrl?: string;
}

// getProfiles reads people's profiles from Habitat's
// network.habitat.actor.getProfiles, as did: their handle and public
// Bluesky profile, which pear resolves (the app holds no profile logic of its
// own). With org, the call goes to the group's Habitat instance, which checks
// did belongs to it; without, to this app's. If pear can't be reached the
// map comes back empty, and callers show people by their DID.
export const getProfiles = Effect.fn("getProfiles")(function* (
  did: string,
  dids: readonly string[],
  org?: string,
) {
  const profiles = new Map<string, ProfileView>();
  const unique = [...new Set(dids)];
  if (unique.length === 0) return profiles;
  const habitat = yield* Habitat;
  const proxy = org ? viaGroup(org) : yield* viaInstance;
  const batches: string[][] = [];
  for (let i = 0; i < unique.length; i += MAX_PROFILES_PER_CALL) {
    batches.push(unique.slice(i, i + MAX_PROFILES_PER_CALL));
  }
  yield* Effect.forEach(
    batches,
    (batch) =>
      habitat
        .xrpc(
          did,
          network.habitat.actor.getProfiles.main,
          {
            params: {
              dids: batch as DidString[],
              ...(org ? { org: org as DidString } : {}),
            },
          },
          proxy,
        )
        .pipe(
          Effect.map(({ profiles: views }) => {
            for (const v of views) {
              profiles.set(v.did, {
                did: v.did as DidString,
                handle: v.handle && v.handle !== v.did ? v.handle : undefined,
                displayName: v.displayName || undefined,
                bio: v.bio || undefined,
                avatarUrl: v.avatarUrl || undefined,
              });
            }
          }),
          Effect.catchTag("HabitatError", (e) =>
            Effect.logWarning("reading profiles from Habitat failed", e),
          ),
        ),
    { concurrency: 4, discard: true },
  );
  return profiles;
});

// MAX_PROFILES_PER_CALL is getProfiles' limit on dids, from its lexicon.
const MAX_PROFILES_PER_CALL = 100;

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

// groupNames resolves display names (and avatars) for groups: the group's
// profile, else
// the name cached when it was connected. The cache is only a snapshot from
// connect time, so it must not win over the profile or a rename would never
// show.
export const groupNames = Effect.fn("groupNames")(function* (
  did: string,
  orgs: readonly string[],
) {
  const db = yield* Database;
  const cached = yield* Effect.promise(() => connectedOrgNames(db, [...orgs]));
  const names = new Map<
    string,
    { name: string | null; avatarUrl: string | null; connected: boolean }
  >();
  yield* Effect.forEach(
    orgs,
    (org) =>
      Effect.gen(function* () {
        const profile = yield* readGroupProfile(did, org);
        const fallback = cached.get(org);
        names.set(org, {
          name: profile.name ?? fallback ?? null,
          avatarUrl: profile.avatarUrl,
          connected: fallback !== undefined,
        });
      }),
    { concurrency: 8, discard: true },
  );
  return names;
});

// requireConnected fails with OrgNotConnected unless an admin has connected
// the group, i.e. the app holds the group's own OAuth session.
export const requireConnected = Effect.fn("requireConnected")(function* (
  org: string,
) {
  const db = yield* Database;
  const connected = yield* Effect.promise(() => isConnectedOrg(db, org));
  if (!connected) return yield* new OrgNotConnected({ org });
});

// isNotFound reports whether a Habitat failure means the thing asked for
// isn't there.
export function isNotFound(e: HabitatError): boolean {
  return e.status === 404 || e.error === "RecordNotFound";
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

// isAdminOf reports whether did is an admin of org, as their roles read
// from the group's members space say.
export const isAdminOf = Effect.fn("isAdminOf")(function* (
  did: string,
  org: string,
) {
  const snapshot = yield* groupSnapshot(did, org);
  const [memberships, roles] = yield* Effect.all(
    [snapshot.memberships, snapshot.roles],
    { concurrency: "unbounded" },
  );
  return isGroupAdmin(org, atgrp.access(org, did, memberships, roles));
});

// requireGroupAdmin fails with Forbidden unless did is an admin of org.
// Connecting and disconnecting the group's own session are, since that
// session serves every member.
export const requireGroupAdmin = Effect.fn("requireGroupAdmin")(function* (
  did: string,
  org: string,
  message: string,
) {
  if (!(yield* isAdminOf(did, org))) return yield* new Forbidden({ message });
});

// disconnectGroup takes org out of this app: it revokes the group's one
// session and forgets the group as connected. Only an admin may, since the
// connection serves every member; any admin may, so the group can be
// reconnected when the one who connected it has left or lost the role.
export const disconnectGroup = Effect.fn("disconnectGroup")(function* (
  did: string,
  org: string,
) {
  const oauth = yield* OAuth;
  const db = yield* Database;
  yield* requireGroupAdmin(
    did,
    org,
    "Only an admin of this group can disconnect it.",
  );
  yield* Effect.tryPromise(() => oauth.revoke(org)).pipe(
    // A session that's already gone is what was asked for.
    Effect.catch((e) => Effect.logWarning("revoking group session failed", e)),
  );
  yield* Effect.promise(() => deleteConnectedOrg(db, org));
  yield* Effect.logInfo("group disconnected", { org, by: did });
});
