import { test, expect } from "../harness/fixtures";
import { PEAR_ORIGIN } from "../harness/pear";

// Member sign-in on pear's sign-in prompt, where an OAuth authorize request
// lands: identifiers that resolve to no org are refused there. (Orgs are made
// through the app, which makes no email-domain orgs, so sending a work email
// on to Google is covered by pear's Go tests, not here.)
test.describe("member login", () => {
  test("rejects an email at a domain no org owns", async ({
    page,
    createOrg,
    mcpClient,
    memberLogin,
  }) => {
    const org = await createOrg();
    await page.goto(mcpClient.authorizeUrl(`${PEAR_ORIGIN}/mcp/${org.did}`).url);
    await memberLogin.submitIdentifier("alice@unclaimed.test");

    await memberLogin.expectError("Couldn't sign in with that handle");
    await expect(page).toHaveURL(/\/ui\/login\/mcp/);
  });

  test("rejects an unknown handle", async ({
    page,
    createOrg,
    mcpClient,
    memberLogin,
  }) => {
    const org = await createOrg();
    await page.goto(mcpClient.authorizeUrl(`${PEAR_ORIGIN}/mcp/${org.did}`).url);
    await memberLogin.submitIdentifier("nobody.nowhere.localhost");

    await memberLogin.expectError("Couldn't sign in with that handle");
  });
});
