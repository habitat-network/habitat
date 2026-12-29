import { startPear } from "testbed/pear";
import { seedTestbed } from "testbed/seed";

/**
 * Starts the test bed (or finds the one kept running) and seeds it once for the
 * whole run. The details are handed to workers through environment variables
 * (workers are spawned afterwards and inherit them); see harness/fixtures.ts
 * for where they are read.
 */
export default async function globalSetup() {
  const pear = await startPear();
  try {
    const accounts = await seedTestbed(pear);
    if (accounts) process.env.E2E_PDS_ACCOUNTS = JSON.stringify(accounts);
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
