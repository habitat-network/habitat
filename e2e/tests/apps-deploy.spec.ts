import { test, expect } from "../harness/fixtures";

test.skip(
  !process.env.E2E_APP || !process.env.E2E_PDS_ACCOUNTS,
  "needs the compose test bed (serves the app and the PDS)",
);

// A member creates an app from the Apps page, deploys the built-in example,
// and then loads it at its own URL: the app's record is written to the
// group's space, indexed from its stream, and the runner starts the code in a
// Dynamic Worker (the LOADER binding, under workerd) from the bundle in pear.
test("a member deploys the example app and loads it", async ({
  page,
  chalk,
  pdsAccounts,
}) => {
  // grace, not alice or bob: the web client's tests sign in as them and
  // expect them to belong to no group.
  const grace = pdsAccounts.grace;
  const name = `Hello ${Date.now().toString(36)}`;

  await test.step("sign in and create a group, linked from the start", async () => {
    await chalk.signIn(grace);
    await chalk.createGroup("E2E Apps", grace);
    // A group is connected before its pages open; an unconnected one would
    // have sent the member to Organizations.
    await expect(page).toHaveURL(/\/g\/[^/]+\/?$/);
    await chalk.expectClean();
  });

  let url = "";
  await test.step("create an app from the example and deploy it", async () => {
    await page.getByRole("link", { name: "Apps" }).click();
    await page.waitForURL(/\/g\/[^/]+\/apps/);
    await page.getByLabel("Name").fill(name);
    await page.getByRole("button", { name: "Use the example" }).click();
    await expect(page.getByText("index.js")).toBeVisible();
    await page.getByRole("button", { name: "Deploy", exact: true }).click();
    // Deploying returns once the stream has indexed the record, so the app's
    // page shows it straight away.
    await expect(page.getByRole("heading", { name })).toBeVisible({
      timeout: 15_000,
    });
    const link = page.getByRole("link", { name: /apps\.habitat-e2e\.dev/ });
    url = (await link.getAttribute("href")) ?? "";
    expect(url).toMatch(
      /^https:\/\/hello-[a-z0-9]+-[a-z0-9]+\.apps\.habitat-e2e\.dev\/$/,
    );
    await chalk.expectClean();
  });

  await test.step("the app answers at its own URL", async () => {
    const res = await page.goto(url);
    expect(res?.status()).toBe(200);
    await expect(page.getByRole("heading", { name })).toBeVisible();
    await expect(page.getByText("Version 1, served from /")).toBeVisible();

    await page.getByRole("link", { name: "Try the API" }).click();
    await expect(page.locator("body")).toContainText('{"hello":"habitat"}');
  });
});
