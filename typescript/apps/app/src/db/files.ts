// Queries over the synced files table, ported from Drop.
import { desc, eq } from "drizzle-orm";
import { files } from "./schema";
import type { Db } from ".";

export interface FileSummary {
  uri: string;
  space: string;
  name: string;
  mimeType: string;
  size: number;
  uploadedBy: string | null;
  createdAt: number;
}

// filesForOrg lists an org's synced files, newest first. Only what the file
// list renders — the blob CID stays server-side, behind the download route's
// membership check.
export async function filesForOrg(
  db: Db,
  orgDid: string,
): Promise<FileSummary[]> {
  return db
    .select({
      uri: files.uri,
      space: files.space,
      name: files.name,
      mimeType: files.mimeType,
      size: files.size,
      uploadedBy: files.uploadedBy,
      createdAt: files.createdAt,
    })
    .from(files)
    .where(eq(files.orgDid, orgDid))
    .orderBy(desc(files.createdAt), desc(files.uri));
}

export async function fileByUri(db: Db, uri: string) {
  const [row] = await db
    .select()
    .from(files)
    .where(eq(files.uri, uri))
    .limit(1);
  return row;
}
