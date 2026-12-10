import { mkdirSync, writeFileSync } from "node:fs";
import { test, expect, type Org } from "../harness/fixtures";
import { SHARED_ORG_FILE, STATE_DIR, storageStateFor } from "../harness/state";

test.skip(
  !process.env.E2E_APP || !process.env.E2E_PDS_ACCOUNTS,
  "needs the compose test bed (serves the app and the PDS)",
);

test.use({ storageState: storageStateFor("olive") });

// Creates the org the tests share (the `org` fixture), as olive, through the
// app the way a member does. A new one every run, so a test bed that is kept
// running starts each run from a fresh org.
test("create the shared org", async ({ page, chalk, pdsAccounts }) => {
  const handle = `s${Date.now().toString(36)}`;
  const name = `E2E Shared ${handle}`;
  await chalk.createGroup(name, pdsAccounts.olive, handle);
  // A group is connected before its pages open; an unconnected one would
  // have sent the member to Organizations.
  await expect(page).toHaveURL(/\/g\/[^/]+\/?$/);
  await chalk.expectClean();
  const org: Org = { did: chalk.groupDid(), handle, name, creator: "olive" };
  mkdirSync(STATE_DIR, { recursive: true });
  writeFileSync(SHARED_ORG_FILE, JSON.stringify(org, null, 2));
});
