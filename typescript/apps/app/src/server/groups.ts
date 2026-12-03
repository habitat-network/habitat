import type { DidString } from "@atproto/syntax";
import { Effect } from "effect";
import * as atgrp from "internal/atgrp";
import { connectedOrgNames, deleteConnectedOrg, isConnectedOrg } from "@/db";
import { Forbidden, HabitatError, OrgNotConnected } from "./effect/errors";
import { AppEnv, Database, OAuth, type CallOptions } from "./effect/services";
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
}

// readGroupProfile reads a group's name and description from its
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
    return { name: null, description: null } satisfies GroupProfile;
  }
  const a = atgrp.readAbout(about);
  return {
    name: a.displayName,
    description: a.description,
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

// roster is the group's confirmed members.
export const roster = Effect.fn("roster")(function* (did: string, org: string) {
  const snapshot = yield* groupSnapshot(did, org);
  const memberships = yield* snapshot.confirmedMemberships;
  return memberships.filter((m) => m.confirmed);
});

// listMembers reads the group's roster and each member's profile.
export const listMembers = Effect.fn("listMembers")(function* (
  did: string,
  org: string,
) {
  const members = yield* roster(did, org);
  const profiles = yield* getProfiles(members.map((m) => m.did));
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

// getProfiles fetches people's profiles. A group has no profile record of
// its own for a member, so each person is shown as their own atproto
// identity: the app.bsky.actor.profile record on their own PDS (which is
// where a Habitat-hosted account keeps it), falling back to their Bluesky
// profile from the public AppView when that read finds nothing. Anyone left
// without a profile is shown by the handle their DID document claims, not
// their DID.
export const getProfiles = Effect.fn("getProfiles")(function* (
  dids: readonly string[],
) {
  const profiles = new Map<string, ProfileView>();
  if (dids.length === 0) return profiles;
  yield* atgrpProfiles(dids, profiles);
  yield* appViewProfiles(
    dids.filter((d) => {
      const p = profiles.get(d);
      return !p?.displayName && !p?.avatarUrl;
    }),
    profiles,
  );
  const resolver = (yield* OAuth).identityResolver;
  yield* Effect.forEach(
    dids,
    (d) => {
      const known = profiles.get(d);
      if (known && known.handle && known.handle !== d) return Effect.void;
      return Effect.tryPromise(() => resolver.resolve(d)).pipe(
        Effect.map((ident) => {
          if (!ident.handle || ident.handle === "handle.invalid") return;
          profiles.set(d, {
            ...known,
            did: d as DidString,
            handle: ident.handle,
          });
        }),
        Effect.catch(() => Effect.void),
      );
    },
    { concurrency: 8, discard: true },
  );
  return profiles;
});

// PUBLIC_APPVIEW is Bluesky's public AppView, which serves anyone's
// profile without authentication.
export const PUBLIC_APPVIEW = "https://public.api.bsky.app";

// appViewProfiles reads profiles from the public AppView, 25 at a time (its
// limit for app.bsky.actor.getProfiles), over what profiles already holds
// for them. Accounts it doesn't know, and a failed request's whole batch,
// are left as they were.
const appViewProfiles = Effect.fn("appViewProfiles")(function* (
  dids: readonly string[],
  profiles: Map<string, ProfileView>,
) {
  const unique = [...new Set(dids)];
  const batches: string[][] = [];
  for (let i = 0; i < unique.length; i += 25) {
    batches.push(unique.slice(i, i + 25));
  }
  yield* Effect.forEach(
    batches,
    (batch) =>
      Effect.tryPromise(async () => {
        const url = new URL("/xrpc/app.bsky.actor.getProfiles", PUBLIC_APPVIEW);
        for (const d of batch) url.searchParams.append("actors", d);
        const res = await fetch(url);
        if (!res.ok) throw new Error(`AppView getProfiles: ${res.status}`);
        const body = (await res.json()) as { profiles?: AppViewProfile[] };
        for (const p of body.profiles ?? []) {
          if (!batch.includes(p.did)) continue;
          const known = profiles.get(p.did);
          const view = appViewProfileView(p);
          profiles.set(p.did, {
            ...view,
            handle:
              known?.handle && known.handle !== p.did
                ? known.handle
                : view.handle,
          });
        }
      }).pipe(
        Effect.catch((e) =>
          Effect.logWarning("reading profiles from the AppView failed", e),
        ),
      ),
    { concurrency: 4, discard: true },
  );
});

interface AppViewProfile {
  did: string;
  handle?: string;
  displayName?: string;
  description?: string;
  avatar?: string;
}

function appViewProfileView(p: AppViewProfile): ProfileView {
  const text = (v: unknown) => (typeof v === "string" && v ? v : undefined);
  const handle = text(p.handle);
  return {
    did: p.did as DidString,
    handle: handle && handle !== "handle.invalid" ? handle : undefined,
    displayName: text(p.displayName),
    bio: text(p.description),
    avatarUrl: text(p.avatar),
  };
}

// atgrpProfiles shows each member as their own atproto identity. The
// org.atgrp spec has no per-group member profile: a member is their DID, with
// the handle its document claims and the app.bsky.actor.profile record in
// their own repo, read from their own PDS (public data, so it needs no space
// credential). A member with no such record keeps just their handle.
const atgrpProfiles = Effect.fn("atgrpProfiles")(function* (
  dids: readonly string[],
  profiles: Map<string, ProfileView>,
) {
  const resolver = (yield* OAuth).identityResolver;
  yield* Effect.forEach(
    dids,
    (d) =>
      Effect.tryPromise(async () => {
        const ident = await resolver.resolve(d);
        const view: ProfileView = {
          did: d as DidString,
          handle:
            ident.handle && ident.handle !== "handle.invalid"
              ? ident.handle
              : d,
        };
        const pds = ident.didDoc?.service?.find(
          (s) => s.id === "#atproto_pds" || s.id.endsWith("#atproto_pds"),
        )?.serviceEndpoint;
        if (typeof pds === "string") {
          Object.assign(view, await publicProfile(pds, d));
        }
        profiles.set(d, view);
      }).pipe(
        Effect.catch((e) =>
          Effect.logWarning("reading a member's profile failed", e),
        ),
      ),
    { concurrency: 8, discard: true },
  );
});

// publicProfile reads the member's app.bsky.actor.profile record from their
// PDS, or nothing if they have none.
async function publicProfile(pds: string, did: string) {
  const url = new URL("/xrpc/com.atproto.repo.getRecord", pds);
  url.searchParams.set("repo", did);
  url.searchParams.set("collection", "app.bsky.actor.profile");
  url.searchParams.set("rkey", "self");
  const res = await fetch(url);
  if (!res.ok) return {};
  const { value } = (await res.json()) as {
    value?: {
      displayName?: unknown;
      description?: unknown;
      avatar?: { ref?: { $link?: unknown } };
    };
  };
  const text = (v: unknown) => (typeof v === "string" && v ? v : undefined);
  const cid = value?.avatar?.ref?.$link;
  const avatar =
    typeof cid === "string"
      ? new URL("/xrpc/com.atproto.sync.getBlob", pds)
      : undefined;
  avatar?.searchParams.set("did", did);
  avatar?.searchParams.set("cid", String(cid));
  return {
    displayName: text(value?.displayName),
    bio: text(value?.description),
    avatarUrl: avatar?.toString(),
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

// groupNames resolves display names for groups: the group's profile, else
// the name cached when it was connected. The cache is only a snapshot from
// connect time, so it must not win over the profile or a rename would never
// show.
export const groupNames = Effect.fn("groupNames")(function* (
  did: string,
  orgs: readonly string[],
) {
  const db = yield* Database;
  const cached = yield* Effect.promise(() => connectedOrgNames(db, [...orgs]));
  const names = new Map<string, { name: string | null; connected: boolean }>();
  yield* Effect.forEach(
    orgs,
    (org) =>
      Effect.gen(function* () {
        const profile = yield* readGroupProfile(did, org);
        const fallback = cached.get(org);
        names.set(org, {
          name: profile.name ?? fallback ?? null,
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

// disconnectGroup takes org out of this app: it revokes the group's own
// session (the one an admin connected, which docs and files use), forgets
// the group as connected, and revokes the session did authorized to manage
// it with, if any. While the group is connected only an admin may, since
// the connection serves every member; any admin may, so the group can be
// reconnected when the one who connected it has left or lost the role.
// Other members' manage sessions are theirs to revoke and are left alone.
export const disconnectGroup = Effect.fn("disconnectGroup")(function* (
  did: string,
  org: string,
) {
  const oauth = yield* OAuth;
  const db = yield* Database;
  const connected = yield* Effect.promise(() => isConnectedOrg(db, org));
  if (connected) {
    yield* requireGroupAdmin(
      did,
      org,
      "Only an admin of this group can disconnect it.",
    );
  }
  const revoke = (manager?: string) =>
    Effect.tryPromise(() =>
      (manager ? oauth.forManager(manager) : oauth).revoke(org),
    ).pipe(
      // A session that's already gone is what was asked for.
      Effect.catch((e) =>
        Effect.logWarning("revoking group session failed", e),
      ),
    );
  yield* revoke(did);
  if (connected) {
    yield* revoke();
    yield* Effect.promise(() => deleteConnectedOrg(db, org));
  }
  yield* Effect.logInfo("group disconnected", { org, by: did });
});
