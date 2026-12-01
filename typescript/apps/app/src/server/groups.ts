import { SpaceRef, type DidString, type NsidString } from "@atproto/syntax";
import { community, network } from "api";
import { Effect, Option } from "effect";
import * as atgrp from "internal/atgrp";
import { connectedOrgNames, isConnectedOrg } from "@/db";
import { HabitatError, OrgNotConnected } from "./effect/errors";
import { LEGACY_MEMBERS_SPACE_TYPE } from "./members/sink";
import { AppEnv, Database, Habitat, type CallOptions } from "./effect/services";
import { readRepoRecord } from "./spaceReads";
import { createOAuthClient } from "./oauth";

// Reads and writes of a group's records (its profile, roster, roles and
// permissions), shared by the server functions in ./fns.
//
// A group is on Atmosphere Groups (org.atgrp: meta and members spaces) or,
// until the data migration converts it, on the legacy community.opensocial
// records. Reads go to org.atgrp first and fall back to the legacy records
// for a group that has no meta space. Management-plane calls are made as the
// signed-in member, proxied to the group's own Habitat instance, so pear's
// permission checks decide what each member may do; the app only shapes the
// results.

export const ABOUT_SPACE_TYPE = "community.opensocial.about";

// membersSpace is a legacy group's members space.
export function membersSpace(org: string): string {
  return new SpaceRef(
    org as DidString,
    LEGACY_MEMBERS_SPACE_TYPE,
    "self",
  ).toString();
}

export function aboutSpace(org: string): string {
  return new SpaceRef(org as DidString, ABOUT_SPACE_TYPE, "self").toString();
}

// GroupKind says which records a group keeps.
export type GroupKind = "atgrp" | "legacy";

// getGroupRecord reads one record of the group's own, or none if it isn't
// there (a missing record, or a space that doesn't exist).
const getGroupRecord = Effect.fn("getGroupRecord")(function* (
  did: string,
  space: string,
  repo: string,
  collection: string,
  rkey: string,
) {
  const habitat = yield* Habitat;
  return yield* habitat
    .call<{ value?: Record<string, unknown> }>(
      did,
      "network.habitat.space.getRecord",
      "GET",
      { space, repo, collection, rkey },
    )
    .pipe(
      Effect.map((r) => r.value),
      Effect.catchTag("HabitatError", (e) =>
        e.status === 404 || e.status === 400
          ? Effect.succeed(undefined)
          : Effect.fail(e),
      ),
    );
});

// readMemberRecord reads a record from a member's own repo: from the group's
// Habitat instance when it hosts that member (it serves only the records it
// holds itself), else from the member's own PDS, which holds it.
const readMemberRecord = Effect.fn("readMemberRecord")(function* (
  did: string,
  space: string,
  repo: string,
  collection: string,
  rkey: string,
) {
  const local = yield* getGroupRecord(did, space, repo, collection, rkey);
  if (local !== undefined) return local;
  return yield* readRepoRecord(did, space, repo, collection, rkey);
});

// readAtgrpAbout reads an org.atgrp group's about record, or none for a
// group that isn't on org.atgrp (it has no meta space).
const readAtgrpAbout = (did: string, org: string) =>
  getGroupRecord(
    did,
    atgrp.metaSpace(org),
    org,
    atgrp.ABOUT_COLLECTION,
    "self",
  );

// groupKind tells an org.atgrp group from a legacy one by its about record,
// which every org.atgrp group has from creation.
export const groupKind = Effect.fn("groupKind")(function* (
  did: string,
  org: string,
) {
  const about = yield* readAtgrpAbout(did, org);
  return (about === undefined ? "legacy" : "atgrp") satisfies GroupKind;
});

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

// readGroupProfile reads a group's name and description as the member: its
// org.atgrp.about record, else its legacy community.opensocial.profile.
// Anyone can read a group's meta space, and any member its legacy about
// space. A profile that can't be read comes back empty rather than failing
// the page around it.
export const readGroupProfile = Effect.fn("readGroupProfile")(function* (
  did: string,
  org: string,
) {
  const about = yield* readAtgrpAbout(did, org).pipe(
    Effect.catch(() => Effect.succeed(undefined)),
  );
  if (about !== undefined) {
    const a = atgrp.readAbout(about);
    return {
      name: a.displayName,
      description: a.description,
    } satisfies GroupProfile;
  }
  const habitat = yield* Habitat;
  const record = yield* habitat
    .call<{ value: Record<string, unknown> }>(
      did,
      "network.habitat.space.getRecord",
      "GET",
      {
        space: aboutSpace(org),
        repo: org,
        collection: "community.opensocial.profile",
        rkey: "self",
      },
    )
    .pipe(Effect.option);
  const value = Option.match(record, {
    onNone: () => ({}) as Record<string, unknown>,
    onSome: (r) => r.value,
  });
  return {
    name: typeof value.name === "string" ? value.name : null,
    description:
      typeof value.description === "string" ? value.description : null,
  } satisfies GroupProfile;
});

// listGroupRecords lists the records of one collection in the group's own
// repo in its members space, as the member (members may read it).
export const listGroupRecords = Effect.fn("listGroupRecords")(function* (
  did: string,
  org: string,
  collection: string,
  kind: GroupKind = "legacy",
) {
  const habitat = yield* Habitat;
  const body = yield* habitat.call<{
    records: { uri: string; rkey?: string; value: Record<string, unknown> }[];
  }>(did, "network.habitat.space.listRecords", "GET", {
    space: kind === "atgrp" ? atgrp.membersSpace(org) : membersSpace(org),
    repo: org,
    collection: collection as NsidString,
    limit: 1000,
  });
  return body.records.map((r) => ({
    rkey: r.rkey ?? r.uri.split("/").pop() ?? "",
    value: r.value ?? {},
  }));
});

// listAtgrpMembershipRecords reads an org.atgrp group's memberships without
// their confirmations (every one reads as unconfirmed), for what needs only
// who holds which roles.
export const listAtgrpMembershipRecords = Effect.fn(
  "listAtgrpMembershipRecords",
)(function* (did: string, org: string) {
  const records = yield* listGroupRecords(
    did,
    org,
    atgrp.MEMBERSHIP_COLLECTION,
    "atgrp",
  );
  return atgrp.readMemberships(records, []);
});

// listAtgrpMemberships reads an org.atgrp group's memberships, each paired
// with whether the member confirmed it (their own confirmation record).
export const listAtgrpMemberships = Effect.fn("listAtgrpMemberships")(
  function* (did: string, org: string) {
    const records = yield* listGroupRecords(
      did,
      org,
      atgrp.MEMBERSHIP_COLLECTION,
      "atgrp",
    );
    // Each confirmation is the member's own record, so it's read from their
    // repo's host (their PDS), not from the group's instance.
    const confirmations = yield* Effect.forEach(
      records,
      (m) =>
        readMemberRecord(
          did,
          atgrp.membersSpace(org),
          m.rkey,
          atgrp.CONFIRMATION_COLLECTION,
          "self",
        ).pipe(
          Effect.map((value) =>
            value === undefined ? [] : [{ rkey: "self", repo: m.rkey, value }],
          ),
          Effect.catch((e) =>
            Effect.logWarning("reading a confirmation failed", {
              member: m.rkey,
              error: String(e),
            }).pipe(Effect.as([])),
          ),
        ),
      { concurrency: 8 },
    );
    return atgrp.readMemberships(records, confirmations.flat());
  },
);

// listAtgrpRoster is an org.atgrp group's confirmed members, shaped like a
// legacy group's membership records.
const listAtgrpRoster = Effect.fn("listAtgrpRoster")(function* (
  did: string,
  org: string,
) {
  const memberships = yield* listAtgrpMemberships(did, org);
  return memberships
    .filter((m) => m.confirmed)
    .map((m) => ({
      rkey: m.did,
      value: { roles: m.roles, updatedAt: m.createdAt } as Record<
        string,
        unknown
      >,
    }));
});

export interface MemberView {
  did: string;
  roles: string[];
  handle: string | null;
  displayName: string | null;
  avatarUrl: string | null;
  updatedAt: string | null;
}

// listMembers reads the group's roster and each member's profile within the
// group. An org.atgrp group's roster is its memberships that the member has
// confirmed; a legacy group's is its membership records.
export const listMembers = Effect.fn("listMembers")(function* (
  did: string,
  org: string,
  kind?: GroupKind,
) {
  const k = kind ?? (yield* groupKind(did, org));
  const memberships =
    k === "atgrp"
      ? yield* listAtgrpRoster(did, org)
      : yield* listGroupRecords(did, org, "community.opensocial.membership");
  const profiles = yield* getProfiles(
    did,
    org,
    memberships.map((m) => m.rkey),
  );
  return memberships.map((m): MemberView => {
    const profile = profiles.get(m.rkey);
    return {
      did: m.rkey,
      roles: Array.isArray(m.value.roles) ? (m.value.roles as string[]) : [],
      handle: profile?.handle ?? null,
      displayName: profile?.displayName ?? null,
      avatarUrl: profile?.avatarUrl ?? null,
      updatedAt:
        typeof m.value.updatedAt === "string" ? m.value.updatedAt : null,
    };
  });
});

export type ProfileView = network.habitat.opensocial.getProfiles.ProfileView;

// getProfiles fetches members' profiles within the group, 100 at a time. A
// legacy group serves them (memberProfile record, else public profile). An
// org.atgrp group has no profile endpoint or record of its own, so each member
// is shown as their own public atproto identity. Anyone left without a
// profile is shown by the handle their DID document claims, not their DID.
export const getProfiles = Effect.fn("getProfiles")(function* (
  did: string,
  org: string,
  dids: readonly string[],
) {
  const profiles = new Map<string, ProfileView>();
  if (dids.length === 0) return profiles;
  const kind = yield* groupKind(did, org);
  if (kind === "legacy") {
    yield* legacyProfiles(did, org, dids, profiles);
  } else {
    yield* atgrpProfiles(dids, profiles);
  }
  const env = yield* AppEnv;
  const resolver = createOAuthClient(env).identityResolver;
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

const legacyProfiles = Effect.fn("legacyProfiles")(function* (
  did: string,
  org: string,
  dids: readonly string[],
  profiles: Map<string, ProfileView>,
) {
  const habitat = yield* Habitat;
  for (let i = 0; i < dids.length; i += 100) {
    const batch = dids.slice(i, i + 100) as DidString[];
    const body = yield* habitat
      .xrpc(
        did,
        network.habitat.opensocial.getProfiles.main,
        { params: { org: org as DidString, dids: batch } },
        viaGroup(org),
      )
      .pipe(
        Effect.tapError((e) => Effect.logWarning("getProfiles failed", e)),
        Effect.option,
      );
    if (Option.isSome(body)) {
      for (const p of body.value.profiles) profiles.set(p.did, p);
    }
  }
});

// atgrpProfiles shows each member as their own atproto identity. The
// org.atgrp spec has no per-group member profile: a member is their DID, with
// the handle its document claims and the app.bsky.actor.profile record in
// their own repo, read from their own PDS (public data, so it needs no space
// credential). A member with no such record keeps just their handle.
const atgrpProfiles = Effect.fn("atgrpProfiles")(function* (
  dids: readonly string[],
  profiles: Map<string, ProfileView>,
) {
  const env = yield* AppEnv;
  const resolver = createOAuthClient(env).identityResolver;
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
  // An org.atgrp role's group-wide permissions and the roles it may assign
  // (legacy groups keep these in their permissions record instead).
  permissions: string[];
  canAssign: string[];
}

// listAtgrpRoles reads an org.atgrp group's role records.
export const listAtgrpRoles = Effect.fn("listAtgrpRoles")(function* (
  did: string,
  org: string,
) {
  const records = yield* listGroupRecords(
    did,
    org,
    atgrp.ROLE_COLLECTION,
    "atgrp",
  );
  return records.map(atgrp.readRole);
});

export const listRoles = Effect.fn("listRoles")(function* (
  did: string,
  org: string,
  kind?: GroupKind,
) {
  const k = kind ?? (yield* groupKind(did, org));
  if (k === "atgrp") {
    const roles = yield* listAtgrpRoles(did, org);
    return roles.map((r): RoleView => ({
      id: r.id,
      name: r.displayName,
      description: r.description,
      permissions: r.permissions,
      canAssign: r.canAssign,
    }));
  }
  const records = yield* listGroupRecords(
    did,
    org,
    "community.opensocial.role",
  );
  return records.map((r): RoleView => ({
    id: r.rkey,
    name: typeof r.value.name === "string" ? r.value.name : r.rkey,
    description:
      typeof r.value.description === "string" ? r.value.description : null,
    permissions: [],
    canAssign: [],
  }));
});

// assignableWith is the assignable list that also lets every role holding
// role.assign assign role, or null when it already does (or nothing holds
// role.assign).
export function assignableWith(
  bindings: readonly { action: string; roles: readonly string[] }[],
  assignable: readonly { role: string; roles: readonly string[] }[],
  role: string,
): { role: string; roles: string[] }[] | null {
  const next = assignable.map((a) => ({ role: a.role, roles: [...a.roles] }));
  const assigners = new Set(
    bindings.filter((b) => b.action === "role.assign").flatMap((b) => b.roles),
  );
  let changed = false;
  for (const assigner of assigners) {
    const entry = next.find((a) => a.role === assigner);
    if (!entry) {
      next.push({ role: assigner, roles: [role] });
      changed = true;
    } else if (!entry.roles.includes(role)) {
      entry.roles.push(role);
      changed = true;
    }
  }
  return changed ? next : null;
}

export type ActionBinding = community.opensocial.permissions.ActionBinding;
export type AssignableBinding =
  community.opensocial.permissions.AssignableBinding;

export interface PermissionsView {
  // Whether the group has a permissions record at all. Without one, pear
  // lets admins (and only admins) do everything.
  exists: boolean;
  bindings: ActionBinding[];
  assignable: AssignableBinding[];
}

// readPermissions reads the group's permissions record: which roles hold
// which actions, and which roles each role may assign. A group that never
// wrote one has none.
export const readPermissions = Effect.fn("readPermissions")(function* (
  did: string,
  org: string,
) {
  const habitat = yield* Habitat;
  const record = yield* habitat
    .call<{ value?: Partial<PermissionsView> }>(
      did,
      "network.habitat.space.getRecord",
      "GET",
      {
        space: membersSpace(org),
        repo: org,
        collection: "community.opensocial.permissions",
        rkey: "self",
      },
    )
    .pipe(
      Effect.catchTag("HabitatError", (e) =>
        e.status === 404 || e.status === 400
          ? Effect.succeed({ value: undefined })
          : Effect.fail(e),
      ),
    );
  return {
    exists: record.value !== undefined,
    bindings: record.value?.bindings ?? [],
    assignable: record.value?.assignable ?? [],
  } satisfies PermissionsView;
});

// atgrpActions is what the member's roles let them do in an org.atgrp
// group, named as the legacy opensocial actions the pages already check.
// pear checks every write again. mcp.configure is left out: pear still
// checks it against legacy opensocial roles only.
export function atgrpActions(org: string, a: atgrp.Access): string[] {
  const c = atgrp.capabilities(org, a);
  const anySpace = { type: "*", authority: org, key: "*" };
  // No eject: a group session may change a membership's roles but not
  // delete it, so members leave on their own (leaveGroup).
  const actions: [string, boolean][] = [
    ["invite", c.invite],
    ["role.assign", c.assignRoles],
    ["space.create", c.createSpaces],
    ["space.configure", a.permissions.allowsManage(anySpace, "update")],
    ["space.delete", a.permissions.allowsManage(anySpace, "delete")],
    ["community.configure", c.editAbout],
  ];
  return actions.filter(([, ok]) => ok).map(([action]) => action);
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
