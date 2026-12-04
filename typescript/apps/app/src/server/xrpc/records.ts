import type { l, LexMap } from "@atproto/lex";
import type {
  DidString,
  NsidString,
  RecordKeyString,
  SpaceRefString,
} from "@atproto/syntax";
import { com, type network, type org } from "api";
import { Effect } from "effect";
import type { XrpcClient } from "./client";
import { type CallError, HabitatError } from "./errors";

// Typed reads and writes of one repo in its spaces, through the generated
// com.atproto.space.* schemas: a record's collection and shape come from
// its generated record schema. The client names who makes the call and
// where it goes (see ./client.ts); this names whose repo is read or
// written. lex's own com.atproto.repo record helpers aren't used: a space
// record needs a `space` parameter.

const space = com.atproto.space;

// Where a record lives in the repo: its space and key.
export interface RecordAt {
  readonly space: SpaceRefString;
  readonly rkey: string;
}

// A record's value as the caller writes it: its schema's input, less the
// $type the schema supplies.
type Value<R extends l.RecordSchema> = Omit<l.InferInput<R>, "$type">;

export interface ListedRecord<V> {
  readonly rkey: string;
  readonly cid: string;
  readonly value: V;
}

export interface SpaceRecords {
  // get reads the record at `at`, or undefined when the repo has none.
  readonly get: <R extends l.RecordSchema>(
    schema: R,
    at: RecordAt,
  ) => Effect.Effect<l.InferOutput<R> | undefined, CallError>;
  // list reads every record of the schema's collection in a space,
  // following the cursor to its end. A record that doesn't match the schema
  // is left out.
  readonly list: <R extends l.RecordSchema>(
    schema: R,
    space: SpaceRefString,
  ) => Effect.Effect<ReadonlyArray<ListedRecord<l.InferOutput<R>>>, CallError>;
  // put creates or replaces the record at `at`.
  readonly put: <R extends l.RecordSchema>(
    schema: R,
    at: RecordAt,
    value: Value<R>,
  ) => Effect.Effect<{ uri: string; cid: string }, CallError>;
  // create creates a record under a key the host mints.
  readonly create: <R extends l.RecordSchema>(
    schema: R,
    space: SpaceRefString,
    value: Value<R>,
  ) => Effect.Effect<{ uri: string; cid: string }, CallError>;
  // delete removes the record at `at`; one that isn't there is success.
  readonly delete: (
    schema: { readonly $type: NsidString },
    at: RecordAt,
  ) => Effect.Effect<void, CallError>;
  // clear removes every record the repo holds in a space; a space that
  // isn't there is success.
  readonly clear: (space: SpaceRefString) => Effect.Effect<void, CallError>;
  // putRaw writes a record as it is, for a collection whose generated
  // schema doesn't describe what the app writes (DocRoom's crdt record).
  readonly putRaw: (
    collection: NsidString,
    at: RecordAt,
    record: LexMap,
  ) => Effect.Effect<{ uri: string; cid: string }, CallError>;
}

// spaceRecords is repo's records (the client's own by default), read and
// written by client.
export function spaceRecords(
  client: XrpcClient,
  repo: DidString = client.did,
): SpaceRecords {
  const putRaw = (collection: NsidString, at: RecordAt, record: LexMap) =>
    client
      .call(space.putRecord.main, {
        body: { ...at, repo, collection, record },
      })
      .pipe(Effect.map(({ uri, cid }) => ({ uri, cid })));

  return {
    get: Effect.fnUntraced(function* <R extends l.RecordSchema>(
      schema: R,
      at: RecordAt,
    ) {
      const body = yield* client
        .call(space.getRecord.main, {
          params: {
            space: at.space,
            repo,
            collection: schema.$type,
            rkey: at.rkey as RecordKeyString,
          },
        })
        .pipe(
          Effect.catchTag("HabitatError", (e) =>
            e.error === "RecordNotFound"
              ? Effect.succeed(undefined)
              : Effect.fail(e),
          ),
        );
      if (!body) return undefined;
      const parsed = schema.safeParse(body.value);
      if (!parsed.success) {
        return yield* new HabitatError({
          nsid: space.getRecord.main.nsid,
          status: 502,
          error: "InvalidRecord",
          message: `${body.uri} is not a valid ${schema.$type}: ${parsed.reason.message}`,
        });
      }
      return parsed.value as l.InferOutput<R>;
    }),

    list: Effect.fnUntraced(function* <R extends l.RecordSchema>(
      schema: R,
      at: SpaceRefString,
    ) {
      const records = yield* allPages((cursor) =>
        client
          .call(space.listRecords.main, {
            params: {
              space: at,
              repo,
              collection: schema.$type,
              limit: 1000,
              cursor,
            },
          })
          .pipe(Effect.map((page) => [page.records, page.cursor] as const)),
      );
      const out: ListedRecord<l.InferOutput<R>>[] = [];
      for (const record of records) {
        const parsed = schema.safeParse(record.value);
        if (parsed.success) {
          out.push({
            rkey: record.rkey,
            cid: record.cid,
            value: parsed.value as l.InferOutput<R>,
          });
        } else {
          yield* Effect.logWarning("skipping an invalid record").pipe(
            Effect.annotateLogs({
              collection: schema.$type,
              rkey: record.rkey,
              reason: parsed.reason.message,
            }),
          );
        }
      }
      return out;
    }),

    put: (schema, at, value) =>
      putRaw(schema.$type, at, { ...value, $type: schema.$type } as LexMap),

    create: (schema, at, value) =>
      client
        .call(space.createRecord.main, {
          body: {
            space: at,
            repo,
            collection: schema.$type,
            record: { ...value, $type: schema.$type } as LexMap,
          },
        })
        .pipe(Effect.map(({ uri, cid }) => ({ uri, cid }))),

    delete: (schema, at) =>
      client
        .call(space.deleteRecord.main, {
          body: { ...at, repo, collection: schema.$type },
        })
        .pipe(Effect.asVoid, unless("RecordNotFound")),

    clear: (at) =>
      client
        .call(space.clearRecords.main, { body: { space: at, repo } })
        .pipe(Effect.asVoid, unless("SpaceNotFound")),

    putRaw,
  };
}

// The policies a space is created with: those com.atproto.space names, and
// the app's own (an org.atgrp group's, relationspace), which its open union
// admits but can't name.
type KnownPolicy = com.atproto.space.createSpace.$InputBody["policy"];
export type Policy =
  | KnownPolicy
  | (org.atgrp.policy.Main & { $type: "org.atgrp.policy" })
  | (network.habitat.relationspace.policy.Main & {
      $type: "network.habitat.relationspace.policy";
    });

// createSpace creates a space owned by the client's DID, answering with its
// URI.
export const createSpace = (
  client: XrpcClient,
  spaceType: NsidString,
  policy: Policy,
  skey?: string,
): Effect.Effect<SpaceRefString, CallError> =>
  client
    .call(space.createSpace.main, {
      // An open union only admits an unknown member by a branded $type;
      // pear checks the policy itself.
      body: { spaceType, policy: policy as KnownPolicy, skey },
    })
    .pipe(Effect.map((out) => out.space as SpaceRefString));

// ifReadable reads a refused or missing read (any 4xx) as undefined. For
// display paths only: pear answers a refused read as SpaceNotFound (400),
// so this can't tell "absent" from "refused". Never use it to decide
// membership or to delete index rows.
export const ifReadable = <A>(
  self: Effect.Effect<A, CallError>,
): Effect.Effect<A | undefined, CallError> =>
  self.pipe(
    Effect.catchTag("HabitatError", (e) =>
      e.status >= 400 && e.status < 500
        ? Effect.succeed(undefined)
        : Effect.fail(e),
    ),
  );

// unless reads the host answering with the XRPC error named `error` as
// success: the outcome the caller asked for (RecordNotFound for a delete).
export const unless =
  (error: string) =>
  (self: Effect.Effect<void, CallError>): Effect.Effect<void, CallError> =>
    self.pipe(
      Effect.catchTag("HabitatError", (e) =>
        e.error === error ? Effect.void : Effect.fail(e),
      ),
    );

// allPages follows a listing's cursor to its end, stopping if a host
// repeats one.
export const allPages = Effect.fnUntraced(function* <A, E>(
  page: (
    cursor: string | undefined,
  ) => Effect.Effect<readonly [ReadonlyArray<A>, string | undefined], E>,
) {
  const items: A[] = [];
  const seen = new Set<string>();
  let cursor: string | undefined;
  do {
    const [batch, next] = yield* page(cursor);
    items.push(...batch);
    cursor = next;
    if (cursor !== undefined && seen.has(cursor)) break;
    if (cursor !== undefined) seen.add(cursor);
  } while (cursor);
  return items;
});
