// Queries over the synced memberships table.
import { and, eq, notInArray } from "drizzle-orm";
import { memberships } from "./schema";
import type { Db } from ".";

export interface MembershipRow {
  orgDid: string;
  memberDid: string;
  roles: string[];
  // The membership record's createdAt, when it has one.
  createdAt?: string | null;
}

// orgsOf lists the groups a member currently belongs to, as last synced.
export async function orgsOf(db: Db, memberDid: string): Promise<string[]> {
  const rows = await db
    .select({ orgDid: memberships.orgDid })
    .from(memberships)
    .where(eq(memberships.memberDid, memberDid));
  return rows.map((r) => r.orgDid);
}

export async function isMemberOf(
  db: Db,
  orgDid: string,
  memberDid: string,
): Promise<boolean> {
  const rows = await db
    .select({ orgDid: memberships.orgDid })
    .from(memberships)
    .where(
      and(eq(memberships.orgDid, orgDid), eq(memberships.memberDid, memberDid)),
    )
    .limit(1);
  return rows.length > 0;
}

// memberDidsOf lists a group's members, as last synced.
export async function memberDidsOf(db: Db, orgDid: string): Promise<string[]> {
  const rows = await db
    .select({ memberDid: memberships.memberDid })
    .from(memberships)
    .where(eq(memberships.orgDid, orgDid));
  return rows.map((r) => r.memberDid);
}

// membershipsOf lists a group's membership rows, as last synced.
export async function membershipsOf(
  db: Db,
  orgDid: string,
): Promise<MembershipRow[]> {
  const rows = await db
    .select()
    .from(memberships)
    .where(eq(memberships.orgDid, orgDid));
  return rows.map((r) => ({
    orgDid: r.orgDid,
    memberDid: r.memberDid,
    roles: parseRoles(r.roles),
    createdAt: r.createdAt,
  }));
}

function parseRoles(json: string): string[] {
  try {
    const roles: unknown = JSON.parse(json);
    return Array.isArray(roles)
      ? roles.filter((r): r is string => typeof r === "string")
      : [];
  } catch {
    return [];
  }
}

export function upsertMembershipStatement(db: Db, row: MembershipRow) {
  const values = {
    orgDid: row.orgDid,
    memberDid: row.memberDid,
    roles: JSON.stringify(row.roles),
    createdAt: row.createdAt ?? null,
    updatedAt: Date.now(),
  };
  return db
    .insert(memberships)
    .values(values)
    .onConflictDoUpdate({
      target: [memberships.orgDid, memberships.memberDid],
      set: {
        roles: values.roles,
        createdAt: values.createdAt,
        updatedAt: values.updatedAt,
      },
    });
}

export async function upsertMembership(
  db: Db,
  row: MembershipRow,
): Promise<void> {
  await upsertMembershipStatement(db, row);
}

// reconcileMemberships makes a member's rows equal the groups pear confirmed
// for them: the bootstrap at sign-in, before (and alongside) the syncer
// keeping them current.
export async function reconcileMemberships(
  db: Db,
  memberDid: string,
  confirmed: readonly {
    orgDid: string;
    roles: string[];
    createdAt?: string | null;
  }[],
): Promise<void> {
  const keep = confirmed.map((c) => c.orgDid);
  await db.batch([
    db
      .delete(memberships)
      .where(
        and(
          eq(memberships.memberDid, memberDid),
          ...(keep.length > 0 ? [notInArray(memberships.orgDid, keep)] : []),
        ),
      ),
    ...confirmed.map((c) => upsertMembershipStatement(db, { ...c, memberDid })),
  ]);
}
