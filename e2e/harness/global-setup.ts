import { PEAR_DOMAIN, startPear } from "./pear";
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
  bypassProxyForTestBed();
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
  return () => pear.stop();
}

/**
 * Keeps browsers from sending the test bed's domain to an HTTP(S) proxy set in
 * the environment (as in Claude Code cloud sessions): a proxy resolves the
 * name itself, so the host resolver rule that maps it to the test bed never
 * applies. Workers, and the browsers they launch, inherit this.
 */
function bypassProxyForTestBed() {
  if (!process.env.HTTPS_PROXY && !process.env.https_proxy) return;
  for (const key of ["NO_PROXY", "no_proxy"]) {
    const entries = (process.env[key] ?? "").split(",").filter(Boolean);
    process.env[key] = [...entries, PEAR_DOMAIN, `.${PEAR_DOMAIN}`].join(",");
  }
}
