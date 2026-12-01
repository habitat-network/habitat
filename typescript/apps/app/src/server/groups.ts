import type { DidString } from "@atproto/syntax";
import { Effect } from "effect";
import * as atgrp from "internal/atgrp";
import { connectedOrgNames, isConnectedOrg } from "@/db";
import { HabitatError, OrgNotConnected } from "./effect/errors";
import { AppEnv, Database, type CallOptions } from "./effect/services";
import {
  listRepoRecords,
  readRepoRecord,
  readRepoRecordIfReadable,
} from "./spaceReads";
import { createOAuthClient } from "./oauth";

// Reads and writes of a group's records (its profile, roster and roles),
// shared by the server functions in ./fns. Groups are Atmosphere Groups
// (org.atgrp): a meta space holding their about record and a members space
// holding their roles and memberships. Management-plane calls are made as
// the signed-in member, proxied to the group's own Habitat instance, so
// pear's permission checks decide what each member may do; the app only
// shapes the results.

// readMemberRecord reads a record from a member's own repo, at whichever host
// holds that repo (the group's instance, or the member's own PDS).
const readMemberRecord = Effect.fn("readMemberRecord")(function* (
  did: string,
  space: string,
  repo: string,
  collection: string,
  rkey: string,
) {
  return yield* readRepoRecord(did, space, repo, collection, rkey);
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

// listGroupRecords lists the records of one collection in the group's own
// repo in its members space, as the member (members may read it).
export const listGroupRecords = Effect.fn("listGroupRecords")(function* (
  did: string,
  org: string,
  collection: string,
) {
  const records = yield* listRepoRecords(
    did,
    atgrp.membersSpace(org),
    org,
    collection,
  );
  return records.map((r) => ({
    rkey: r.rkey,
    value: (r.value ?? {}) as Record<string, unknown>,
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

// listRoster is the group's confirmed members.
const listRoster = Effect.fn("listRoster")(function* (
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

// listMembers reads the group's roster (its memberships that the member has
// confirmed) and each member's profile.
export const listMembers = Effect.fn("listMembers")(function* (
  did: string,
  org: string,
) {
  const memberships = yield* listRoster(did, org);
  const profiles = yield* getProfiles(memberships.map((m) => m.rkey));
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

export interface ProfileView {
  did: DidString;
  handle?: string;
  displayName?: string;
  bio?: string;
  avatarUrl?: string;
}

// getProfiles fetches members' profiles. A group has no profile record of
// its own for a member, so each member is shown as their own public atproto
// identity. Anyone left without a profile is shown by the handle their DID
// document claims, not their DID.
export const getProfiles = Effect.fn("getProfiles")(function* (
  dids: readonly string[],
) {
  const profiles = new Map<string, ProfileView>();
  if (dids.length === 0) return profiles;
  yield* atgrpProfiles(dids, profiles);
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
  // The role's group-wide permissions and the roles it may assign.
  permissions: string[];
  canAssign: string[];
}

// listAtgrpRoles reads the group's role records.
export const listAtgrpRoles = Effect.fn("listAtgrpRoles")(function* (
  did: string,
  org: string,
) {
  const records = yield* listGroupRecords(did, org, atgrp.ROLE_COLLECTION);
  return records.map(atgrp.readRole);
});

export const listRoles = Effect.fn("listRoles")(function* (
  did: string,
  org: string,
) {
  const roles = yield* listAtgrpRoles(did, org);
  return roles.map((r): RoleView => ({
    id: r.id,
    name: r.displayName,
    description: r.description,
    permissions: r.permissions,
    canAssign: r.canAssign,
  }));
});

// groupActions is what the member's roles let them do in the group, named
// as actions the pages check. pear checks every write again.
export function groupActions(org: string, a: atgrp.Access): string[] {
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
