import { test, expect } from "../harness/fixtures";

// Member sign-in on pear's sign-in prompt, where an OAuth authorize request
// lands: identifiers that resolve to no org are refused there. (Orgs are made
// through the app, which makes no email-domain orgs, so sending a work email
// on to Google is covered by pear's Go tests, not here.)
test.describe("member login", () => {
  test("sends a member of an email-domain org to Google", async ({
    page,
    seed,
    mcpClient,
    memberLogin,
  }) => {
    await page.route("https://accounts.google.com/**", (route) =>
      route.fulfill({ status: 200, body: "google" }),
    );

    await page.goto(
      mcpClient.authorizeUrl(`${PEAR_ORIGIN}/mcp/${seed.org.did}`).url,
    );
    await expect(page).toHaveURL(/\/ui\/login\/mcp/);
    await memberLogin.submitIdentifier(`alice@${seed.org.domain}`);

    await page.waitForURL("https://accounts.google.com/**");
    const google = new URL(page.url());
    expect(google.searchParams.get("client_id")).toBe("e2e-google-client-id");
    expect(google.searchParams.get("login_hint")).toBe(
      `alice@${seed.org.domain}`,
    );
    expect(google.searchParams.get("redirect_uri")).toBe(
      `${PEAR_ORIGIN}/oauth-callback`,
    );
  });

  test("rejects an email at a domain no org owns", async ({
    page,
    seed,
    mcpClient,
    memberLogin,
  }) => {
    await page.goto(
      mcpClient.authorizeUrl(`${PEAR_ORIGIN}/mcp/${seed.org.did}`).url,
    );
    await memberLogin.submitIdentifier("alice@unclaimed.test");

    await memberLogin.expectError("Couldn't sign in with that handle");
    await expect(page).toHaveURL(/\/ui\/login\/mcp/);
  });

  test("rejects an unknown handle", async ({
    page,
    seed,
    mcpClient,
    memberLogin,
  }) => {
    await page.goto(
      mcpClient.authorizeUrl(`${PEAR_ORIGIN}/mcp/${seed.org.did}`).url,
    );
    await memberLogin.submitIdentifier("nobody.nowhere.localhost");

    await memberLogin.expectError("Couldn't sign in with that handle");
  });
});
