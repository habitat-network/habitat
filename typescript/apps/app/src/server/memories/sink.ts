import type { LexMap } from "@atproto/lex";
import { AtUri, SpaceRef } from "@atproto/syntax";
import { network } from "api";
import { eq } from "drizzle-orm";
import { Effect } from "effect";
import type { Domain } from "../index/domain";
import { relationFields } from "../docs/sink";
import {
  deleteMemory,
  deleteMemoryAccess,
  upsertMemory,
  upsertMemoryAccess,
  type Db,
  type MemoryRow,
} from "@/db";
import { memories, memoryAccess } from "@/db/schema";

export { MEMORY_SPACE_TYPE } from "@/db/memories";

export const MEMORY_NOTE_COLLECTION = network.habitat.memory.note.$nsid;
const USER_RELATION_COLLECTION =
  network.habitat.relationship.userRelation.$nsid;

// recordPlace reads where a record lives off its URI: the space, the space's
// authority (the org) and the repo that holds it. Undefined if the URI
// isn't a space record's.
function recordPlace(
  uri: string,
): { spaceUri: string; orgDid: string; repo: string } | undefined {
  let at: AtUri;
  try {
    at = new AtUri(uri);
  } catch {
    return undefined;
  }
  if (!at.spaceDid || !at.spaceType || !at.skey || !at.authorDid) {
    return undefined;
  }
  return {
    spaceUri: new SpaceRef(at.spaceDid, at.spaceType, at.skey).toString(),
    orgDid: at.spaceDid,
    repo: at.authorDid,
  };
}

// toMemoryRow maps one synced note to its memories row, or undefined if it
// isn't a well-formed network.habitat.memory.note record. A malformed record
// is skipped rather than failing the batch, since it could never be indexed
// on retry.
//
// The author is the repo the record lives in, never its createdBy field:
// members write to the shared space with their own tokens, so createdBy can
// name anyone, while a record can only be written into its own repo.
export function toMemoryRow(uri: string, value: LexMap): MemoryRow | undefined {
  const parsed = network.habitat.memory.note.$safeParse(value);
  if (!parsed.success) return undefined;
  const record = parsed.value;
  const place = recordPlace(uri);
  if (!place) return undefined;
  const created = Date.parse(record.createdAt);
  return {
    uri,
    spaceUri: place.spaceUri,
    orgDid: place.orgDid,
    authorDid: place.repo,
    title: record.title ?? null,
    content: record.content,
    client: record.client ?? null,
    createdAt: Number.isNaN(created) ? Date.now() : created,
  };
}

// memoriesDomain keeps memories and memory_access equal to the notes and
// grants in every synced memory space. Grants are mirrored like doc_access
// (see handleUserRelation in docs/sink.ts), but only those in the space
// authority's repo, which is where pear writes them: a member can write a
// userRelation into their own repo in the shared space, and it must not
// grant them anything here. Every handler is keyed on the event's uri, so a
// replay is a no-op.
export function memoriesDomain(db: Db): Domain {
  return {
    collections: [
      {
        collection: MEMORY_NOTE_COLLECTION,
        handlers: {
          put: (event) =>
            Effect.tryPromise(async () => {
              const row = toMemoryRow(event.uri, event.record);
              if (row) await upsertMemory(db, row);
            }),
          del: (event) => Effect.tryPromise(() => deleteMemory(db, event.uri)),
        },
      },
      {
        collection: USER_RELATION_COLLECTION,
        handlers: {
          put: (event) =>
            Effect.tryPromise(async () => {
              const place = recordPlace(event.uri);
              if (!place || place.repo !== place.orgDid) return;
              const grant = relationFields(event.record);
              if (!grant) return;
              await upsertMemoryAccess(db, {
                uri: event.uri,
                spaceUri: place.spaceUri,
                subjectDid: grant.subject,
                relation: grant.relation,
              });
            }),
          // A tombstone carries only the record's uri, which names its repo,
          // so a grant outside the authority's repo matches no row.
          del: (event) =>
            Effect.tryPromise(() => deleteMemoryAccess(db, event.uri)),
        },
      },
    ],
    spaceDeleted: (event) =>
      Effect.tryPromise(async () => {
        await db.batch([
          db.delete(memories).where(eq(memories.spaceUri, event.space)),
          db.delete(memoryAccess).where(eq(memoryAccess.spaceUri, event.space)),
        ]);
      }),
  };
}
