import type { l, LexMap } from "@atproto/lex";
import type { DidString, NsidString, SpaceRefString } from "@atproto/syntax";
import { com, type network, type org } from "api";
import { Effect } from "effect";
import type { HabitatError, SessionExpired } from "@/server/effect/errors";
import type { CallOptions, HabitatService } from "@/server/effect/services";

// Typed writes to a DID's own repo in a space, through the generated
// com.atproto.space.* schemas: a record's collection and shape come from its
// generated record schema. Reads go through SpaceReads (../spaceReads.ts).

const space = com.atproto.space;

// Where a record lives in the repo: its space and key.
export interface RecordAt {
  readonly space: SpaceRefString;
  readonly rkey: string;
}

// A record's value as the caller writes it: its schema's input, less the
// $type the schema supplies.
type Value<R extends l.RecordSchema> = Omit<l.InferInput<R>, "$type">;

// The policies a space is created with: those com.atproto.space names, and
// the app's own (an org.atgrp group's, relationspace), which its open union
// admits but can't name.
type KnownPolicy = com.atproto.space.createSpace.$InputBody["policy"];
type Policy =
  | KnownPolicy
  | (org.atgrp.policy.Main & { $type: "org.atgrp.policy" })
  | (network.habitat.relationspace.policy.Main & {
      $type: "network.habitat.relationspace.policy";
    });

// spaceRepo is did's own repo, written through habitat as did (for a group,
// through the acting member's session of it: see makeHabitat).
export function spaceRepo(
  habitat: HabitatService,
  did: DidString,
  call?: CallOptions,
) {
  // putRecord writes record as it is, for a collection whose generated
  // schema doesn't describe what the app writes (see DocRoom's crdt record).
  const putRecord = (collection: NsidString, at: RecordAt, record: LexMap) =>
    habitat.xrpc(
      did,
      space.putRecord.main,
      { body: { ...at, repo: did, collection, record } },
      call,
    );

  return {
    putRecord,

    // put creates or replaces the record at `at`.
    put: <R extends l.RecordSchema>(schema: R, at: RecordAt, value: Value<R>) =>
      putRecord(schema.$type, at, { ...value, $type: schema.$type }),

    // create creates a record under a key pear mints, answering with its
    // URI and CID.
    create: <R extends l.RecordSchema>(
      schema: R,
      at: SpaceRefString,
      value: Value<R>,
    ) => {
      const record = { ...value, $type: schema.$type };
      const body = { space: at, repo: did, collection: schema.$type, record };
      return habitat.xrpc(did, space.createRecord.main, { body }, call);
    },

    delete: (schema: { $type: NsidString }, at: RecordAt) => {
      const body = { ...at, repo: did, collection: schema.$type };
      return habitat.xrpc(did, space.deleteRecord.main, { body }, call);
    },

    // clear deletes every record did holds in a space.
    clear: (at: SpaceRefString) =>
      habitat.xrpc(
        did,
        space.clearRecords.main,
        { body: { space: at, repo: did } },
        call,
      ),

    // createSpace creates a space owned by did, answering with its URI.
    createSpace: (spaceType: NsidString, policy: Policy, skey?: string) => {
      // An open union only admits an unknown member by a branded $type;
      // pear checks the policy itself.
      const body = { spaceType, policy: policy as KnownPolicy, skey };
      return habitat
        .xrpc(did, space.createSpace.main, { body }, call)
        .pipe(Effect.map((out) => out.space));
    },
  };
}

// unless recovers from pear answering with the XRPC error named error, which
// the caller counts as the outcome it asked for (RecordNotFound for a
// delete, SpaceAlreadyExists for a create).
export const unless =
  (error: string) =>
  <A>(self: Effect.Effect<A, HabitatError | SessionExpired>) =>
    self.pipe(
      Effect.catchTag("HabitatError", (e) =>
        e.error === error ? Effect.void : Effect.fail(e),
      ),
    );
