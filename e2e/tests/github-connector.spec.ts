import { test, expect } from "../harness/fixtures";
import { CHALK_ORIGIN, PEAR_ORIGIN } from "../harness/pear";

const fakeGitHub = process.env.E2E_FAKE_GITHUB_ADDRESS;

test.skip(
  !process.env.E2E_APP || !process.env.E2E_PDS_ACCOUNTS || !fakeGitHub,
  "needs the compose test bed (serves the app, the PDS and the fake GitHub)",
);

// An admin connects a GitHub organization (the fake GitHub, compose.yaml
// `fake-github`) to the group in the Habitat app:
//
// - the group's own GitHub App (client ID, slug, private key, webhook
//   secret) is saved in pear's credential store as an integration;
// - authorizing the connectors signs the app in as the group again with
//   the connectors' credential scopes; on pear's consent page "Connect"
//   sends the browser to the App's install page, which returns to pear
//   (the App's Setup URL), and pear mints installation tokens with the
//   App's key from then on;
// - the first crawl mirrors the installation's repositories as
//   relationspaces holding repository, issue, pull and comment records
//   shaped like GitHub's, and the organization's teams as memberspaces;
// - linking a GitHub user to a member gives the member the repositories
//   GitHub lets that user read: here through a team, so a space relation;
// - an issue opened afterwards arrives as a signed webhook.

const SPACE_TYPE = "network.habitat.connector.github.repo";
const ISSUE = "network.habitat.connector.github.issue";
const PULL = "network.habitat.connector.github.pull";
const COMMENT = "network.habitat.connector.github.comment";
const REPOSITORY = "network.habitat.connector.github.repository";

async function github<T>(method: string, path: string, body?: unknown) {
  const res = await fetch(`http://${fakeGitHub}${path}`, {
    method,
    headers: { "content-type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (!res.ok) {
    throw new Error(
      `fake github ${method} ${path}: ${res.status} ${await res.text()}`,
    );
  }
  return (await res.json()) as T;
}

test("an admin connects GitHub and its repositories show up in the org", async ({
  accounts,
  createOrg,
}) => {
  test.setTimeout(240_000);
  const { page, app: chalk, account: olive } = await accounts.as("olive");
  const org = await createOrg();

  // An organization whose members are olive and someone who isn't in the
  // group. Olive reads core through the eng team, never hidden.
  const oliveUser = await github<{ id: number }>("POST", "/admin/users", {
    login: "olive-gh",
    member: "member",
  });
  const outsider = await github<{ id: number }>("POST", "/admin/users", {
    login: "outsider-gh",
    member: "member",
  });
  const core = await github<{ id: number }>("POST", "/admin/repos", {
    name: "core",
  });
  const hidden = await github<{ id: number }>("POST", "/admin/repos", {
    name: "hidden",
    collaborators: [outsider.id],
  });
  await github("POST", "/admin/teams", {
    name: "eng",
    members: [oliveUser.id],
    repos: [core.id],
  });
  const issue = await github<{ number: number }>("POST", "/admin/issues", {
    repo: core.id,
    user: oliveUser.id,
    title: "core issue from github",
  });
  await github("POST", "/admin/issues", {
    repo: core.id,
    user: outsider.id,
    title: "core pull from github",
    pull: true,
  });
  await github("POST", "/admin/comments", {
    repo: core.id,
    number: issue.number,
    user: outsider.id,
    body: "a comment on the issue",
  });
  await github("POST", "/admin/issues", {
    repo: hidden.id,
    user: outsider.id,
    title: "olive never reads this github issue",
  });

  const recordsUrl = (repo: number, collection = ISSUE) =>
    `${CHALK_ORIGIN}/g/${encodeURIComponent(org.did)}/explorer/${SPACE_TYPE}/${repo}/${encodeURIComponent(org.did)}/${collection}`;
  async function expectRecord(repo: number, text: string, collection = ISSUE) {
    await expect(async () => {
      await page.goto(recordsUrl(repo, collection));
      await expect(page.getByText(text)).toBeVisible({ timeout: 3_000 });
    }).toPass({ timeout: 60_000, intervals: [1_000, 2_000, 3_000] });
  }

  const section = page.getByTestId("github-connector");

  await test.step("save the group's GitHub App", async () => {
    await chalk.openGroup(org.did, "connectors");
    await expect(section.getByTestId("github-status")).toHaveText(
      "Not running",
    );
    // The URLs the admin enters in the App's settings.
    const webhookUrl = await section
      .getByTestId("github-webhook-url")
      .textContent();
    expect(webhookUrl).toBe(
      `${CHALK_ORIGIN}/connectors/github/webhook/${org.did}`,
    );
    const setupUrl = await section
      .getByTestId("github-setup-url")
      .textContent();
    expect(setupUrl).toBe(`${PEAR_ORIGIN}/oauth/credential-callback`);
    await github("PUT", "/admin/webhook-url", { url: webhookUrl });
    await github("PUT", "/admin/setup-url", { url: setupUrl });

    // What the App's settings page shows, its private key included.
    const app = await github<{
      clientId: string;
      slug: string;
      webhookSecret: string;
      privateKey: string;
    }>("GET", "/admin/app");
    await section.getByLabel("Client ID").fill(app.clientId);
    await section.getByLabel("App slug").fill(app.slug);
    await section.getByLabel("Private key").fill(app.privateKey);
    await section.getByLabel("Webhook secret").fill(app.webhookSecret);
    await section.getByRole("button", { name: "Save GitHub App" }).click();
    await expect(page.getByText("GitHub App saved")).toBeVisible();
  });

  await test.step("authorize the connectors and install the App at consent", async () => {
    await chalk.authorizeConnectors(olive, async ({ page, provider }) => {
      // The install page installs at once and returns to pear's consent
      // page, where the installation is now a connection.
      await provider("github.com")
        .getByRole("button", { name: "Connect", exact: true })
        .click();
      await expect(
        page.getByRole("heading", { name: "Connected accounts" }),
      ).toBeVisible({ timeout: 30_000 });
      await expect(
        provider("github.com").getByRole("button", {
          name: "Connect",
          exact: true,
        }),
      ).toHaveCount(0);
    });
    await expect(section.getByTestId("github-status")).toHaveText("Running", {
      timeout: 15_000,
    });
    // The app lists the organization's members through pear's proxy, once
    // the first crawl has seen the organization.
    await expect(async () => {
      await page.reload();
      await expect(
        section.getByRole("cell", { name: "olive-gh", exact: true }),
      ).toBeVisible({ timeout: 3_000 });
    }).toPass({ timeout: 60_000, intervals: [1_000, 2_000, 3_000] });
    await chalk.expectClean();
  });

  await test.step("link olive's GitHub account to olive", async () => {
    await section
      .getByLabel("Member for olive-gh")
      .selectOption({ label: olive.handle });
    await section.getByRole("button", { name: "Save links" }).click();
    await expect(page.getByText("Links saved")).toBeVisible();
  });

  await test.step("olive reads the repository their team reads", async () => {
    await expectRecord(core.id, "core issue from github");
    await expectRecord(core.id, "core pull from github", PULL);
    await expectRecord(core.id, "a comment on the issue", COMMENT);
    // The record is GitHub's issue object, keyed by its number.
    await page.goto(`${recordsUrl(core.id)}/${issue.number}`);
    await expect(page.getByText(/"login":\s*"olive-gh"/)).toBeVisible();
    // The repository itself is a record too.
    await page.goto(`${recordsUrl(core.id, REPOSITORY)}/self`);
    await expect(page.getByText(/"full_name":\s*"acme\/core"/)).toBeVisible();
  });

  await test.step("a repository olive's GitHub account can't read stays closed", async () => {
    await page.goto(recordsUrl(hidden.id));
    await page.waitForLoadState("networkidle");
    await expect(
      page.getByText("olive never reads this github issue"),
    ).toHaveCount(0);
  });

  await test.step("an issue opened now arrives as a webhook", async () => {
    await github("POST", "/admin/issues", {
      repo: core.id,
      user: outsider.id,
      title: "opened after the crawl",
    });
    await expectRecord(core.id, "opened after the crawl");
  });
});
