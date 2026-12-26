import { lexToJson } from "@atproto/lex-json";
import type { LexValue } from "@atproto/lex";
import { type DidString, SpaceRef, type SpaceRefString } from "@atproto/syntax";
import { com, network } from "api";
import { Effect } from "effect";
import { atHost } from "@/server/xrpc/atgrpHosts";
import { Xrpc } from "@/server/xrpc/client";
import { SpaceCredentials } from "@/server/xrpc/credential";
import { catchWhen, isRefusal } from "@/server/xrpc/errors";

// A space's policy as the records explorer shows it, read as the signed-in
// member (never the group): getSpace, which pear answers for anyone who may
// read the space, else the copy the authority publishes in the space.

const space = com.atproto.space;
const memberspace = com.atproto.memberspace;
const relationship = network.habitat.relationship;

const toJson = (value: unknown) =>
  JSON.stringify(lexToJson(value as LexValue), null, 2);

// How many people a policy summary names at most: the list shows a few
// avatars, and the rest as a count.
const PEOPLE_LIMIT = 100;

// PolicySummary is what the explorer shows of a space's policy at a glance,
// by policy type. people is null where the member can't see who is in it.
export type PolicySummary =
  | { kind: "personal" }
  | { kind: "member"; people: string[] | null; publicRead: boolean }
  | {
      kind: "roles";
      publicRead: boolean;
      roles: {
        role: string;
        read: boolean;
        write: boolean;
        permissions: string[];
      }[];
    }
  | { kind: "relation"; people: string[] | null; linkedSpaces: number }
  | { kind: "managed"; managingApp: string }
  | { kind: "other" };

export interface ExplorerSpacePolicy {
  // The policy object's $type.
  type: string;
  // Where it was read: getSpace, or the copy the authority publishes in the
  // space (com.atproto.space.policy/self).
  source: "getSpace" | "published";
  json: string;
  summary: PolicySummary;
}

type PolicyObject = { $type?: string } & Record<string, unknown>;

// readPolicy reads a space's policy as the member: getSpace first (pear
// answers anyone who may read the space, when it hosts their account), then
// the copy the authority publishes in the space. null when neither answers.
const readPolicy = Effect.fn("explorer.readPolicy")(function* (
  did: DidString,
  ref: SpaceRefString,
) {
  const refused = () => Effect.succeed(undefined);
  const direct = yield* (yield* Xrpc)
    .asUser(did)
    .call(space.getSpace.main, { params: { space: ref } })
    .pipe(catchWhen(isRefusal, refused));
  if (direct)
    return {
      policy: direct.policy as PolicyObject,
      source: "getSpace" as const,
    };
  const authority = SpaceRef.parse(ref).spaceDid as DidString;
  const published = yield* (yield* SpaceCredentials)
    .asUser(did)
    .raw(authority)
    .getRecord({ space: ref, collection: space.policy.$nsid, rkey: "self" })
    .pipe(catchWhen(isRefusal, refused));
  const value = published?.value as { policy?: PolicyObject } | undefined;
  if (!value?.policy) return null;
  return { policy: value.policy, source: "published" as const };
});

// memberspaceMembers lists a memberspace's members: its member list if the
// member may manage it, else the entries the authority publishes.
const memberspaceMembers = Effect.fn("explorer.memberspaceMembers")(function* (
  did: DidString,
  ref: SpaceRefString,
) {
  const listed = yield* (yield* Xrpc)
    .asUser(did)
    .call(memberspace.listMembers.main, {
      params: { space: ref, limit: PEOPLE_LIMIT },
    })
    .pipe(catchWhen(isRefusal, () => Effect.succeed(undefined)));
  if (listed) return listed.members.map((m) => m.did as string);
  const authority = SpaceRef.parse(ref).spaceDid as DidString;
  const published = yield* (yield* SpaceCredentials)
    .asUser(did)
    .raw(authority)
    .listRecords(ref, memberspace.member.$nsid, undefined)
    .pipe(catchWhen(isRefusal, () => Effect.succeed(undefined)));
  return published && published.records.length > 0
    ? published.records.map((r) => r.rkey as string)
    : null;
});

// spaceRelations reads a relationspace's userRelation subjects and how many
// spaceRelations (other spaces' role holders) it grants to.
const spaceRelations = Effect.fn("explorer.spaceRelations")(function* (
  did: DidString,
  ref: SpaceRefString,
) {
  const host = yield* atHost(
    (yield* Xrpc).asUser(did),
    SpaceRef.parse(ref).spaceDid,
  );
  const listed = yield* host
    .call(relationship.listRelations.main, { params: { space: ref } })
    .pipe(catchWhen(isRefusal, () => Effect.succeed(undefined)));
  if (!listed) return { people: null, linkedSpaces: 0 };
  const people = new Set<string>();
  let linkedSpaces = 0;
  for (const r of listed.relations) {
    if (relationship.listRelations.userRelationView.isTypeOf(r))
      people.add(r.subject);
    else if (relationship.listRelations.spaceRelationView.isTypeOf(r))
      linkedSpaces++;
  }
  return { people: [...people], linkedSpaces };
});

const summarize = Effect.fn("explorer.summarizePolicy")(function* (
  did: DidString,
  ref: SpaceRefString,
  policy: PolicyObject,
) {
  switch (policy.$type) {
    case "com.atproto.personalspace.policy":
      return { kind: "personal" } satisfies PolicySummary;
    case "com.atproto.memberspace.policy":
      return {
        kind: "member",
        publicRead: policy.publicRead === true,
        people: yield* memberspaceMembers(did, ref),
      } satisfies PolicySummary;
    case "org.atgrp.policy": {
      const grants = (policy.grants ?? []) as {
        role: string;
        read?: boolean;
        write?: boolean;
        permissions?: string[];
      }[];
      return {
        kind: "roles",
        publicRead: policy.publicRead === true,
        roles: grants
          .map((g) => ({
            role: g.role,
            read: g.read === true,
            write: g.write === true,
            permissions: g.permissions ?? [],
          }))
          .filter((g) => g.read || g.write || g.permissions.length > 0),
      } satisfies PolicySummary;
    }
    case "network.habitat.relationspace.policy":
      return {
        kind: "relation",
        ...(yield* spaceRelations(did, ref)),
      } satisfies PolicySummary;
    case "com.atproto.managedspace.policy":
      return {
        kind: "managed",
        managingApp: String(policy.managingApp ?? ""),
      } satisfies PolicySummary;
    default:
      return { kind: "other" } satisfies PolicySummary;
  }
});

// explorerSpacePolicy reads a space's policy as the member, with a summary
// of who it lets in. null when the member can't read it.
export const explorerSpacePolicy = Effect.fn("explorer.spacePolicy")(function* (
  did: DidString,
  ref: SpaceRefString,
) {
  const read = yield* readPolicy(did, ref);
  if (!read) return null;
  return {
    type: read.policy.$type ?? "",
    source: read.source,
    json: toJson(read.policy),
    summary: yield* summarize(did, ref, read.policy),
  } satisfies ExplorerSpacePolicy;
});
