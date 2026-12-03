// Which members have connected which groups (see groupConnections).
import { and, desc, eq, inArray } from "drizzle-orm";
import { groupConnections } from "./schema";
import type { Db } from ".";

export interface GroupConnection {
  orgDid: string;
  memberDid: string;
  name: string;
}

// upsertGroupConnection records that memberDid has connected orgDid: the
// app holds the group session they approved.
export async function upsertGroupConnection(
  db: Db,
  connection: GroupConnection,
): Promise<void> {
  const row = { ...connection, connectedAt: Date.now() };
  await db
    .insert(groupConnections)
    .values(row)
    .onConflictDoUpdate({
      target: [groupConnections.orgDid, groupConnections.memberDid],
      set: { name: row.name, connectedAt: row.connectedAt },
    });
}

// deleteGroupConnection forgets memberDid's connection to orgDid, once its
// session is revoked or no longer refreshes.
export async function deleteGroupConnection(
  db: Db,
  orgDid: string,
  memberDid: string,
): Promise<void> {
  await db
    .delete(groupConnections)
    .where(
      and(
        eq(groupConnections.orgDid, orgDid),
        eq(groupConnections.memberDid, memberDid),
      ),
    );
}

// isConnected reports whether memberDid has connected orgDid.
export async function isConnected(
  db: Db,
  orgDid: string,
  memberDid: string,
): Promise<boolean> {
  const [row] = await db
    .select({ orgDid: groupConnections.orgDid })
    .from(groupConnections)
    .where(
      and(
        eq(groupConnections.orgDid, orgDid),
        eq(groupConnections.memberDid, memberDid),
      ),
    )
    .limit(1);
  return row !== undefined;
}

// connectedGroupNames maps each of orgIds that memberDid has connected to
// its cached name.
export async function connectedGroupNames(
  db: Db,
  memberDid: string,
  orgIds: string[],
): Promise<Map<string, string>> {
  if (orgIds.length === 0) return new Map();
  const rows = await db
    .select({ orgDid: groupConnections.orgDid, name: groupConnections.name })
    .from(groupConnections)
    .where(
      and(
        eq(groupConnections.memberDid, memberDid),
        inArray(groupConnections.orgDid, orgIds),
      ),
    );
  return new Map(rows.map((r) => [r.orgDid, r.name]));
}

// connectedMembers lists the members who have connected orgDid, most
// recently connected first: whose session the group's background work (its
// event stream) runs as.
export async function connectedMembers(
  db: Db,
  orgDid: string,
): Promise<string[]> {
  const rows = await db
    .select({ memberDid: groupConnections.memberDid })
    .from(groupConnections)
    .where(eq(groupConnections.orgDid, orgDid))
    .orderBy(desc(groupConnections.connectedAt));
  return rows.map((r) => r.memberDid);
}

// connectedGroups is every group any member has connected: the groups whose
// docs reach this deployment.
export const connectedGroups = (db: Db) =>
  db.selectDistinct({ orgDid: groupConnections.orgDid }).from(groupConnections);

// connectedAmong returns which of orgIds any member has connected: the
// groups whose streams this deployment runs.
export async function connectedAmong(
  db: Db,
  orgIds: string[],
): Promise<Set<string>> {
  if (orgIds.length === 0) return new Set();
  const rows = await db
    .selectDistinct({ orgDid: groupConnections.orgDid })
    .from(groupConnections)
    .where(inArray(groupConnections.orgDid, orgIds));
  return new Set(rows.map((r) => r.orgDid));
}
