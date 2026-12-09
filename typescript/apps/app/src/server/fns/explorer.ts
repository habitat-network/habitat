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
import { com } from "api";
import { Effect, Schema } from "effect";
import { BadRequest } from "@/server/effect/errors";
import { orgFn, orgInput } from "@/server/effect/orgFn";
import { requireGroupAdmin } from "@/server/group/access";
import { requireConnected } from "@/server/group/connection";
import { Xrpc } from "@/server/xrpc/client";
import { SpaceCredentials } from "@/server/xrpc/credential";
import { catchWhen, errorNamed } from "@/server/xrpc/errors";

// The records explorer (a dev page): a group's spaces, their writers, and
// the records each writer holds, read straight from com.atproto.space.*
// with no schema. The group's own repo is read with its session; any other
// writer's repo with the group's space credential, at the repo's own host
// (which may be an outside PDS). Every read is one the group's admin role
// allows, so only an admin may use it.

const space = com.atproto.space;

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
  // gate checks the member may explore org: an admin of a connected group.
  gate: Effect.fnUntraced(function* (did: DidString, org: DidString) {
    yield* requireConnected(org);
    yield* requireGroupAdmin(
      did,
      org,
      "Only an admin of this group can explore its records.",
    );
  }),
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

// listExplorerSpaces lists the group's spaces (those the group holds a repo
// in, as listSpaces answers), optionally of one type.
export const listExplorerSpaces = createServerFn({ method: "GET" })
  .validator(orgInput({ spaceType: Schema.optional(Schema.String) }))
  .handler(
    orgFn("explorer.listSpaces", function* ({ did, org }, { spaceType }) {
      const orgDid = org as DidString;
      yield* ExplorerFns.gate(did, orgDid);
      const xrpc = yield* Xrpc;
      const body = yield* xrpc.asGroup(orgDid).call(space.listSpaces.main, {
        params: {
          spaceDid: orgDid,
          spaceType: spaceType as NsidString | undefined,
        },
      });
      return body.spaces.map((s) => s.space as string);
    }),
  );

// getExplorerSpace reads a space's policy and its writers.
export const getExplorerSpace = createServerFn({ method: "GET" })
  .validator(orgInput(SpaceInput))
  .handler(
    orgFn("explorer.getSpace", function* ({ did, org }, input) {
      const orgDid = org as DidString;
      yield* ExplorerFns.gate(did, orgDid);
      const ref = yield* ExplorerFns.ref(orgDid, input.space);
      const xrpc = yield* Xrpc;
      const credentials = yield* SpaceCredentials;
      const [policy, writers] = yield* Effect.all(
        [
          xrpc
            .asGroup(orgDid)
            .call(space.getSpace.main, { params: { space: ref } })
            .pipe(Effect.map((s) => toJson(s.policy))),
          credentials
            .asGroup(orgDid)
            .listWriters(ref)
            .pipe(
              Effect.map((repos) =>
                repos.flatMap((w) => {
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
                }),
              ),
            ),
        ],
        { concurrency: "unbounded" },
      );
      return { space: ref as string, policy, writers };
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
      yield* ExplorerFns.gate(did, orgDid);
      const ref = yield* ExplorerFns.ref(orgDid, input.space);
      const repo = input.repo as DidString;
      const collection = input.collection as NsidString | undefined;
      const page =
        repo === orgDid
          ? yield* (yield* Xrpc).asGroup(orgDid).call(space.listRecords.main, {
              params: {
                space: ref,
                repo,
                collection,
                limit: 100,
                cursor: input.cursor,
              },
            })
          : yield* (yield* SpaceCredentials)
              .asGroup(orgDid)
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
      yield* ExplorerFns.gate(did, orgDid);
      const ref = yield* ExplorerFns.ref(orgDid, input.space);
      const repo = input.repo as DidString;
      const body =
        repo === orgDid
          ? yield* (yield* Xrpc)
              .asGroup(orgDid)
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
          : yield* (yield* SpaceCredentials)
              .asGroup(orgDid)
              .raw(repo)
              .getRecord({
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
