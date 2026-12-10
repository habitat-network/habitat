// The part of D1 that mirrors a group's spaces: its docs and their sharing
// and comments, its files, its apps and its memories. All of it is rebuilt
// by the group's stream (see src/server/index/), so it can be thrown away
// and replayed.
import { eq, or, sql } from "drizzle-orm";
import type { SQLiteColumn } from "drizzle-orm/sqlite-core";
import {
  apps,
  commentReplies,
  comments,
  docAccess,
  docOrgAccess,
  docs,
  files,
  memories,
  memoryAccess,
} from "./schema";
import type { Db } from ".";

// inGroupSpace matches a space URI (or a record URI within a space) whose
// space belongs to org, in the current at:space/ form or the spaces alpha's
// at://{did}/space/... form.
function inGroupSpace(column: SQLiteColumn, org: string) {
  return or(
    startsWith(column, `at:space/${org}/`),
    startsWith(column, `at://${org}/space/`),
  );
}

// startsWith compares a prefix exactly; LIKE would read a DID's % or _ as
// wildcards.
function startsWith(column: SQLiteColumn, prefix: string) {
  return sql`substr(${column}, 1, ${prefix.length}) = ${prefix}`;
}

// deleteOrgIndex deletes every row mirrored from org's spaces. Memberships,
// the group's connection and its session are left alone.
export async function deleteOrgIndex(db: Db, org: string): Promise<void> {
  await db.batch([
    db
      .delete(commentReplies)
      .where(inGroupSpace(commentReplies.docSpaceUri, org)),
    db.delete(comments).where(inGroupSpace(comments.docSpaceUri, org)),
    db.delete(docOrgAccess).where(inGroupSpace(docOrgAccess.spaceUri, org)),
    db.delete(docAccess).where(inGroupSpace(docAccess.spaceUri, org)),
    db.delete(docs).where(inGroupSpace(docs.spaceUri, org)),
    db.delete(files).where(eq(files.orgDid, org)),
    db.delete(apps).where(eq(apps.orgDid, org)),
    db.delete(memoryAccess).where(inGroupSpace(memoryAccess.spaceUri, org)),
    db.delete(memories).where(eq(memories.orgDid, org)),
  ]);
}
