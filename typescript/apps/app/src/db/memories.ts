// Queries over the memories mirror (src/server/memories/sink.ts).
import { and, desc, eq, exists, inArray, or } from "drizzle-orm";
import { memories, memoryAccess } from "./schema";
import type { Db } from ".";

export type MemoryRow = typeof memories.$inferSelect;

// Who a memory's space is shared with, as the Memories page shows it.
export type MemoryAudience =
  | { kind: "everyone" }
  | { kind: "private" }
  | { kind: "members"; count: number };

// The space type of every memory space, shared and per-memory alike.
export const MEMORY_SPACE_TYPE = "network.habitat.memory.space";

// selfSpaceUri is org's shared memory space, which every member can read.
export function selfSpaceUri(org: string): string {
  return `at:space/${org}/${MEMORY_SPACE_TYPE}/self`;
}

// upsertMemory records or updates a note's row, keyed by its record URI.
export async function upsertMemory(db: Db, row: MemoryRow): Promise<void> {
  const { uri: _, ...set } = row;
  await db
    .insert(memories)
    .values(row)
    .onConflictDoUpdate({ target: memories.uri, set });
}

// deleteMemory removes a note's row by its record URI.
export async function deleteMemory(db: Db, uri: string): Promise<void> {
  await db.delete(memories).where(eq(memories.uri, uri));
}

// upsertMemoryAccess records or updates a grant on a memory space, keyed by
// (subjectDid, spaceUri). uri is the relation record's own URI, kept so its
// delete tombstone can find the row.
export async function upsertMemoryAccess(
  db: Db,
  access: {
    uri: string;
    spaceUri: string;
    subjectDid: string;
    relation: string;
  },
): Promise<void> {
  const row = { ...access, updatedAt: Date.now() };
  await db
    .insert(memoryAccess)
    .values(row)
    .onConflictDoUpdate({
      target: [memoryAccess.subjectDid, memoryAccess.spaceUri],
      set: { uri: row.uri, relation: row.relation, updatedAt: row.updatedAt },
    });
}

// deleteMemoryAccess removes a grant by its relation record's URI.
export async function deleteMemoryAccess(db: Db, uri: string): Promise<void> {
  await db.delete(memoryAccess).where(eq(memoryAccess.uri, uri));
}

// memoriesFor returns the memories of orgDid that viewerDid can read, newest
// first: those in the org's shared self space, which every member reads, and
// those in a space where the viewer holds a grant. Callers have already
// checked that the viewer is a member of the org.
export async function memoriesFor(
  db: Db,
  viewerDid: string,
  orgDid: string,
): Promise<MemoryRow[]> {
  const granted = db
    .select({ one: memoryAccess.spaceUri })
    .from(memoryAccess)
    .where(
      and(
        eq(memoryAccess.spaceUri, memories.spaceUri),
        eq(memoryAccess.subjectDid, viewerDid),
      ),
    );
  return db
    .select()
    .from(memories)
    .where(
      and(
        eq(memories.orgDid, orgDid),
        or(eq(memories.spaceUri, selfSpaceUri(orgDid)), exists(granted)),
      ),
    )
    .orderBy(desc(memories.createdAt));
}

// D1 binds at most 100 parameters in one query, so memoryAudiences asks
// about that many spaces at a time.
const MAX_BOUND_PARAMS = 100;

// The relations a memory's creator holds on its own space.
const CREATOR_RELATIONS = new Set(["manager", "owner"]);

// memoryAudiences says who each of spaceUris is shared with. A self space
// is everyone. A space whose one grant is a manager or owner is private to
// its creator. Any other space is shared with members: count is the number
// of subjects with a grant, the creator included. A space with no grants
// indexed yet is reported private, since nobody else is known to hold one.
export async function memoryAudiences(
  db: Db,
  spaceUris: string[],
): Promise<Map<string, MemoryAudience>> {
  const relations = new Map<string, string[]>();
  for (let i = 0; i < spaceUris.length; i += MAX_BOUND_PARAMS) {
    const rows = await db
      .select({
        spaceUri: memoryAccess.spaceUri,
        relation: memoryAccess.relation,
      })
      .from(memoryAccess)
      .where(
        inArray(
          memoryAccess.spaceUri,
          spaceUris.slice(i, i + MAX_BOUND_PARAMS),
        ),
      );
    for (const { spaceUri, relation } of rows) {
      relations.set(spaceUri, [...(relations.get(spaceUri) ?? []), relation]);
    }
  }
  const audiences = new Map<string, MemoryAudience>();
  for (const spaceUri of spaceUris) {
    audiences.set(
      spaceUri,
      audienceOf(spaceUri, relations.get(spaceUri) ?? []),
    );
  }
  return audiences;
}

function audienceOf(spaceUri: string, relations: string[]): MemoryAudience {
  if (isSelfSpace(spaceUri)) return { kind: "everyone" };
  if (relations.length === 0) return { kind: "private" };
  if (relations.length === 1 && CREATOR_RELATIONS.has(relations[0] ?? "")) {
    return { kind: "private" };
  }
  // memory_access holds one row per subject on a space, so each relation is
  // a distinct subject.
  return { kind: "members", count: relations.length };
}

function isSelfSpace(spaceUri: string): boolean {
  return spaceUri.endsWith(`/${MEMORY_SPACE_TYPE}/self`);
}
