import type { PearInstance } from "./pear.ts";
import { seedLexiconAuthority } from "./lexicons.ts";
import { seedPdsAccounts, type PdsAccounts } from "./accounts.ts";

/**
 * Publishes the repository's lexicons and creates the accounts tests sign in
 * with on the test bed's PDS, and returns those accounts (undefined where there
 * is no PDS). Idempotent, so a kept-running test bed can be seeded again.
 *
 * Pear itself starts empty: tests create the orgs they need through the app,
 * as a member would, instead of sharing seeded ones.
 *
 * Why seed rather than commit a snapshot: a snapshot of the PDS accounts would
 * be the PDS's data directory plus the PLC directory's database, kept in step
 * with each other, and the alpha PDS warns that its schema changes without
 * clean migrations, so a snapshot breaks whenever its image moves. Creating
 * the accounts takes about a second, against tens of seconds for starting the
 * test bed, so they are seeded idempotently instead.
 */
export async function seedTestbed(
  pear: PearInstance,
): Promise<PdsAccounts | undefined> {
  if (!pear.pdsAddress) return undefined;
  if (pear.plcAddress)
    await seedLexiconAuthority(pear.plcAddress, pear.pdsAddress);
  return seedPdsAccounts(pear.pdsAddress);
}
