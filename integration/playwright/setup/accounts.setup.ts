import { test } from "../harness/fixtures";
import { PDS_ACCOUNTS, type PdsAccountName } from "testbed/accounts";
import { storageStateFor } from "../harness/state";

test.skip(
  !process.env.E2E_APP || !process.env.E2E_PDS_ACCOUNTS,
  "needs the compose test bed (serves the app and the PDS)",
);

// Signs every PDS account in to the app once per run, through the PDS's own
// sign-in and consent pages, and saves the browser state (the app's session
// cookie, and the PDS's) for the tests. One test per account, so they sign in
// in parallel.
for (const name of Object.keys(PDS_ACCOUNTS) as PdsAccountName[]) {
  test(`sign in as ${name}`, async ({ page, chalk, pdsAccounts }) => {
    await chalk.signIn(pdsAccounts[name]);
    await chalk.expectClean();
    await page.context().storageState({ path: storageStateFor(name) });
  });
}
