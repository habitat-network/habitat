import { env } from "cloudflare:workers";
import { eq } from "drizzle-orm";
import { getDb } from "@/db";
import { upsertMembership } from "@/db/memberships";
import { memberships } from "@/db/schema";

// seedMemberships makes org's rows in the memberships table the given
// membership records, as the group's stream would have synced them.
export async function seedMemberships(
  org: string,
  records: readonly {
    rkey: string;
    value: { roles?: string[]; createdAt?: string };
  }[],
): Promise<void> {
  const db = getDb(env);
  await db.delete(memberships).where(eq(memberships.orgDid, org));
  for (const r of records) {
    await upsertMembership(db, {
      orgDid: org,
      memberDid: r.rkey,
      roles: r.value.roles ?? [],
      createdAt: r.value.createdAt ?? null,
    });
  }
}
