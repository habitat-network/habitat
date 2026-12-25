import { test, expect } from "../harness/fixtures";

// Member sign-in on pear's sign-in prompt, where an OAuth authorize request
// lands: handles that resolve to nothing are refused there, and emails are
// sent on to their login provider.
test.describe("member login", () => {
  // An email at a domain no org owns used to be refused here. It now gets a
  // personal identity, like a gmail address, so it can be invited to an org
  // (see identity.EmailResolver), and personal identities sign in with Google.
  // So pear sends it on to Google: e2e's Google client ID is a placeholder,
  // so Google's own error page is as far as it gets, which is enough to show
  // pear didn't refuse it.
  test("sends an email at a domain no org owns on to Google", async ({
    page,
    mcpClient,
    memberLogin,
  }) => {
    await page.goto(mcpClient.authorizeUrl().url);
    await memberLogin.submitIdentifier("alice@unclaimed.test");

    await expect(page).toHaveURL(
      /^https:\/\/accounts\.google\.com\/.*client_id=e2e-google-client-id/,
    );
  });

  test("rejects an unknown handle", async ({
    page,
    mcpClient,
    memberLogin,
  }) => {
    await page.goto(mcpClient.authorizeUrl().url);
    await memberLogin.submitIdentifier("nobody.nowhere.localhost");

    await memberLogin.expectError("Couldn't sign in with that handle");
  });
});
