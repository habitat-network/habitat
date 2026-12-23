import { startPear } from "./pear";
import { seedLexiconAuthority } from "./lexicons";
import { seedPdsAccounts } from "./pds";

/**
 * Starts pear and seeds it once for the whole run. The details are handed to
 * workers through environment variables (workers are spawned afterwards and
 * inherit them); see harness/fixtures.ts for where they are read.
 *
 * Pear itself starts empty: tests create the orgs they need through the app,
 * as a member would (the `createOrg` fixture), instead of sharing seeded ones.
 *
 * Why seed rather than commit a snapshot: a snapshot of the PDS accounts would
 * be the PDS's data directory plus the PLC directory's database, kept in step
 * with each other, and the alpha PDS warns that its schema changes without
 * clean migrations, so a snapshot breaks whenever its image moves. Creating
 * the accounts takes about a second, against tens of seconds for starting the
 * test bed, so they are seeded idempotently instead.
 */
export default async function globalSetup() {
  const pear = await startPear();
  try {
    if (pear.plcAddress && pear.pdsAddress)
      await seedLexiconAuthority(pear.plcAddress, pear.pdsAddress);
    if (pear.pdsAddress)
      process.env.E2E_PDS_ACCOUNTS = JSON.stringify(
        await seedPdsAccounts(pear.pdsAddress),
      );
  } catch (err) {
    await pear.stop();
    throw err;
  }
  process.env.E2E_PEAR_ADDRESS = pear.address;
  process.env.E2E_PEAR_TLS_ADDRESS = pear.tlsAddress;
  if (pear.app) process.env.E2E_APP = "1";
  if (pear.pdsAddress) process.env.E2E_PDS_ADDRESS = pear.pdsAddress;
  if (pear.jetstreamSpacesAddress)
    process.env.E2E_JETSTREAM_SPACES_ADDRESS = pear.jetstreamSpacesAddress;
  if (pear.fakeSourceAddress)
    process.env.E2E_FAKE_SOURCE_ADDRESS = pear.fakeSourceAddress;
  if (pear.fakeSlackAddress)
    process.env.E2E_FAKE_SLACK_ADDRESS = pear.fakeSlackAddress;
  if (pear.fakeGitHubAddress)
    process.env.E2E_FAKE_GITHUB_ADDRESS = pear.fakeGitHubAddress;
  if (pear.fakeDriveAddress)
    process.env.E2E_FAKE_DRIVE_ADDRESS = pear.fakeDriveAddress;
  if (pear.fakeNotionAddress)
    process.env.E2E_FAKE_NOTION_ADDRESS = pear.fakeNotionAddress;
  if (pear.fakeGongAddress)
    process.env.E2E_FAKE_GONG_ADDRESS = pear.fakeGongAddress;
  if (pear.fakeSalesforceAddress)
    process.env.E2E_FAKE_SALESFORCE_ADDRESS = pear.fakeSalesforceAddress;
  return () => pear.stop();
}
