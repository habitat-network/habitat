// Queries over the sent_invites table.
import { and, eq } from "drizzle-orm";
import { sentInvites } from "./schema";
import type { Db } from ".";

export type SentInvite = typeof sentInvites.$inferSelect;

export async function sentInvitesOf(
  db: Db,
  orgDid: string,
): Promise<SentInvite[]> {
  return db.select().from(sentInvites).where(eq(sentInvites.orgDid, orgDid));
}

export async function sentInvite(
  db: Db,
  orgDid: string,
  inviteeDid: string,
): Promise<SentInvite | undefined> {
  const rows = await db
    .select()
    .from(sentInvites)
    .where(
      and(
        eq(sentInvites.orgDid, orgDid),
        eq(sentInvites.inviteeDid, inviteeDid),
      ),
    )
    .limit(1);
  return rows[0];
}

export async function recordSentInvite(db: Db, row: SentInvite) {
  await db
    .insert(sentInvites)
    .values(row)
    .onConflictDoUpdate({
      target: [sentInvites.orgDid, sentInvites.inviteeDid],
      set: {
        rkey: row.rkey,
        invitedBy: row.invitedBy,
        createdAt: row.createdAt,
      },
    });
}

export async function forgetSentInvite(
  db: Db,
  orgDid: string,
  inviteeDid: string,
) {
  await db
    .delete(sentInvites)
    .where(
      and(
        eq(sentInvites.orgDid, orgDid),
        eq(sentInvites.inviteeDid, inviteeDid),
      ),
    );
}
