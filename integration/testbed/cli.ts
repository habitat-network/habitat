/**
 * Keeps a test bed running between test runs:
 *
 *   node cli.ts up     start (or rebuild) it, seed it, and leave it running
 *   node cli.ts down   stop it and delete its data
 */
import { startKeptTestbed, stopKeptTestbed } from "./pear.ts";
import { seedTestbed } from "./seed.ts";

const command = process.argv[2];
switch (command) {
  case "up": {
    const pear = await startKeptTestbed();
    const accounts = await seedTestbed(pear);
    console.log(`Test bed running. Test runs use it until testbed:down.

  pear              http://${pear.address}
  TLS proxy         https://${pear.tlsAddress} (every *.habitat-e2e.dev host)
  PDS               http://${pear.pdsAddress}
  PLC directory     http://${pear.plcAddress}
  jetstream-spaces  http://${pear.jetstreamSpacesAddress}
  accounts          ${Object.values(accounts ?? {})
    .map((a) => a.handle)
    .join(", ")}`);
    break;
  }
  case "down":
    stopKeptTestbed();
    break;
  default:
    console.error("usage: node cli.ts up|down");
    process.exitCode = 1;
}
