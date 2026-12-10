import { createServerFn } from "@tanstack/react-start";
import type { LexValue } from "@atproto/lex";
import { lexToJson } from "@atproto/lex-json";
import {
  type DidString,
  type NsidString,
  type RecordKeyString,
  SpaceRef,
  type SpaceRefString,
} from "@atproto/syntax";
import { com, network } from "api";
import { Effect, Schema } from "effect";
import { BadRequest } from "@/server/effect/errors";
import { orgFn, orgInput } from "@/server/effect/orgFn";
import { Xrpc } from "@/server/xrpc/client";
import { SpaceCredentials } from "@/server/xrpc/credential";
import { catchWhen, errorNamed, isRefusal } from "@/server/xrpc/errors";

// The records explorer (a dev page): a group's spaces, their writers, and
// the records each writer holds, read straight from com.atproto.space.*
// with no schema. Every read is made as the signed-in member, so it shows
// only what they may see: their own repo with their own session, and every
// other repo (the group's, other members') with their space credential, at
// the repo's own host (which may be an outside PDS). A space their roles
// don't let them read refuses the credential.

const space = com.atproto.space;
const memberspace = com.atproto.memberspace;
const relationship = network.habitat.relationship;

const SpaceInput = { space: Schema.String };
const RepoInput = { ...SpaceInput, repo: Schema.String };

export interface ExplorerRecord {
  collection: string;
  rkey: string;
  cid: string;
  // The value as JSON (lex's JSON form: $link, $bytes, blob refs).
  json: string;
}

export interface ExplorerRecordPage {
  records: ExplorerRecord[];
  cursor: string | null;
}

const ExplorerFns = {
  // ref parses a space URI that must belong to org.
  ref: (org: DidString, uri: string) =>
    Effect.try({
      try: () => SpaceRef.parse(uri),
      catch: () => new BadRequest({ message: `${uri} is not a space URI` }),
    }).pipe(
      Effect.filterOrFail(
        (ref) => ref.spaceDid === org,
        () =>
          new BadRequest({
            message: `${uri} isn't one of this group's spaces`,
          }),
      ),
      Effect.map((ref) => ref.toString() as SpaceRefString),
    ),
};

const toJson = (value: unknown) =>
  JSON.stringify(lexToJson(value as LexValue), null, 2);

// listExplorerSpaces lists the group's spaces the member holds a repo in
// (what their PDS's listSpaces answers), optionally of one type.
export const listExplorerSpaces = createServerFn({ method: "GET" })
  .validator(orgInput({ spaceType: Schema.optional(Schema.String) }))
  .handler(
    orgFn("explorer.listSpaces", function* ({ did, org }, { spaceType }) {
      const orgDid = org as DidString;
      const xrpc = yield* Xrpc;
      const body = yield* xrpc.asUser(did).call(space.listSpaces.main, {
        params: {
          spaceDid: orgDid,
          spaceType: spaceType as NsidString | undefined,
        },
      });
      return body.spaces.map((s) => s.space as string);
    }),
  );

// getExplorerSpace lists a space's writers.
export const getExplorerSpace = createServerFn({ method: "GET" })
  .validator(orgInput(SpaceInput))
  .handler(
    orgFn("explorer.getSpace", function* ({ did, org }, input) {
      const ref = yield* ExplorerFns.ref(org as DidString, input.space);
      const repos = yield* (yield* SpaceCredentials)
        .asUser(did)
        .listWriters(ref);
      const writers = repos.flatMap((w) => {
        const removed = space.defs.repoRemoved.isTypeOf(w);
        return removed || space.defs.repoWrite.isTypeOf(w)
          ? [
              {
                repo: w.repo as string,
                removed,
                spaceRev: w.spaceRev as string,
              },
            ]
          : [];
      });
      return { space: ref as string, writers };
    }),
  );

// listExplorerRecords lists one page of a repo's records in a space, in
// one collection or all of them.
export const listExplorerRecords = createServerFn({ method: "GET" })
  .validator(
    orgInput({
      ...RepoInput,
      collection: Schema.optional(Schema.String),
      cursor: Schema.optional(Schema.String),
    }),
  )
  .handler(
    orgFn("explorer.listRecords", function* ({ did, org }, input) {
      const orgDid = org as DidString;
      const ref = yield* ExplorerFns.ref(orgDid, input.space);
      const repo = input.repo as DidString;
      const collection = input.collection as NsidString | undefined;
      const page =
        repo === did
          ? yield* (yield* Xrpc).asUser(did).call(space.listRecords.main, {
              params: {
                space: ref,
                repo,
                collection,
                limit: 100,
                cursor: input.cursor,
              },
            })
          : yield* (yield* SpaceCredentials)
              .asUser(did)
              .raw(repo)
              .listRecords(ref, collection, input.cursor);
      return {
        records: page.records.map((r): ExplorerRecord => ({
          collection: r.collection,
          rkey: r.rkey,
          cid: r.cid,
          json: r.value === undefined ? "" : toJson(r.value),
        })),
        cursor: page.cursor ?? null,
      } satisfies ExplorerRecordPage;
    }),
  );

// getExplorerRecord reads one record, or null when the repo has none there.
export const getExplorerRecord = createServerFn({ method: "GET" })
  .validator(
    orgInput({ ...RepoInput, collection: Schema.String, rkey: Schema.String }),
  )
  .handler(
    orgFn("explorer.getRecord", function* ({ did, org }, input) {
      const orgDid = org as DidString;
      const ref = yield* ExplorerFns.ref(orgDid, input.space);
      const repo = input.repo as DidString;
      const body =
        repo === did
          ? yield* (yield* Xrpc)
              .asUser(did)
              .call(space.getRecord.main, {
                params: {
                  space: ref,
                  repo,
                  collection: input.collection as NsidString,
                  rkey: input.rkey as RecordKeyString,
                },
              })
              .pipe(
                catchWhen(errorNamed("RecordNotFound"), () =>
                  Effect.succeed(undefined),
                ),
              )
          : yield* (yield* SpaceCredentials).asUser(did).raw(repo).getRecord({
              space: ref,
              collection: input.collection,
              rkey: input.rkey,
            });
      if (!body) return null;
      return {
        uri: body.uri as string,
        cid: body.cid as string,
        json: toJson(body.value),
      };
    }),
  );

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
  const listed = yield* (yield* Xrpc)
    .asUser(did)
    .atHost.call(relationship.listRelations.main, { params: { space: ref } })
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

export const getExplorerSpacePolicy = createServerFn({ method: "GET" })
  .validator(orgInput(SpaceInput))
  .handler(
    orgFn("explorer.getSpacePolicy", function* ({ did, org }, input) {
      const ref = yield* ExplorerFns.ref(org as DidString, input.space);
      return yield* explorerSpacePolicy(did, ref);
    }),
  );
