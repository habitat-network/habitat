import { getBlobCidString } from "@atproto/lex";
import type { DidString } from "@atproto/syntax";
import { network, org as lex } from "api";
import { Effect } from "effect";
import * as atgrp from "internal/atgrp";
import { connectedOrgNames } from "@/db";
import { groupAvatarUrl } from "@/lib/groupAvatar";
import { Database } from "@/server/effect/services";
import { Xrpc } from "@/server/xrpc/client";
import { catchWhen, isRefusal } from "@/server/xrpc/errors";
import { GroupAccess } from "./access";
import { groupRecords } from "./reader";

// A group's profile, its roster and people's profiles, as the server
// functions in ../fns show them.

export interface GroupProfile {
  name: string | null;
  description: string | null;
  // Where the browser loads the group's avatar, or null when it has none
  // (it's shown its generated one).
  avatarUrl: string | null;
}

const EMPTY_PROFILE: GroupProfile = {
  name: null,
  description: null,
  avatarUrl: null,
};

// readAboutRecord reads a group's org.atgrp.about record on did's behalf,
// or undefined when it can't be read.
export const readAboutRecord = Effect.fn("readAboutRecord")(function* (
  did: DidString,
  org: DidString,
) {
  const records = yield* groupRecords(org, did);
  // For display only: a refused read looks like a missing space here.
  return yield* records
    .get(lex.atgrp.about.main, { space: atgrp.metaSpace(org), rkey: "self" })
    .pipe(catchWhen(isRefusal, () => Effect.succeed(undefined)));
});

// readGroupProfile reads a group's name, description and avatar from its
// org.atgrp.about record, which anyone may read. A profile that isn't there,
// or that the group's host fails to answer for, comes back empty rather than
// failing the page around it. An expired session still fails, so the member
// is signed out.
export const readGroupProfile = Effect.fn("readGroupProfile")(function* (
  did: DidString,
  org: DidString,
) {
  const about = yield* readAboutRecord(did, org).pipe(
    Effect.catchTag("HabitatError", (e) =>
      Effect.logWarning("reading a group's profile failed", e).pipe(
        Effect.as(undefined),
      ),
    ),
  );
  if (about === undefined) return EMPTY_PROFILE;
  const avatarCid = getBlobCidString(about.avatar);
  return {
    name: about.displayName || null,
    description: about.description ?? null,
    avatarUrl: avatarCid ? groupAvatarUrl(org, avatarCid) : null,
  } satisfies GroupProfile;
});

// groupNames resolves display names (and avatars) for groups: the group's
// profile, else the name cached when it was connected. The cache is only a
// snapshot from connect time, so it must not win over the profile or a
// rename would never show.
export const groupNames = Effect.fn("groupNames")(function* (
  did: DidString,
  orgs: readonly DidString[],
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

export interface MemberView {
  did: string;
  roles: string[];
  handle: string | null;
  displayName: string | null;
  avatarUrl: string | null;
  updatedAt: string | null;
}

// roster is the group's members, as its membership records list them.
export const roster = (did: DidString, org: DidString) =>
  GroupAccess.use((a) => a.roster(org, did));

// listMembers reads the group's roster and each member's profile.
export const listMembers = Effect.fn("listMembers")(function* (
  did: DidString,
  org: DidString,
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

// getProfiles reads people's profiles from the group host's
// network.habitat.actor.getProfiles, as did, proxied by their PDS: their
// handle and public Bluesky profile, which pear resolves (the app holds no
// profile logic of its own). With org, the host checks did belongs to it.
// If it can't be reached the map comes back empty, and callers show people
// by their DID.
export const getProfiles = Effect.fn("getProfiles")(function* (
  did: DidString,
  dids: readonly string[],
  org?: DidString,
) {
  const profiles = new Map<string, ProfileView>();
  const unique = [...new Set(dids)];
  if (unique.length === 0) return profiles;
  const xrpc = yield* Xrpc;
  const client = xrpc.asUser(did).atHost;
  const batches: string[][] = [];
  for (let i = 0; i < unique.length; i += MAX_PROFILES_PER_CALL) {
    batches.push(unique.slice(i, i + MAX_PROFILES_PER_CALL));
  }
  yield* Effect.forEach(
    batches,
    (batch) =>
      client
        .call(network.habitat.actor.getProfiles.main, {
          params: { dids: batch as DidString[], ...(org ? { org } : {}) },
        })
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
