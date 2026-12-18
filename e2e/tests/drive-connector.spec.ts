import { test, expect } from "../harness/fixtures";
import { CHALK_ORIGIN, PEAR_ORIGIN } from "../harness/pear";

const fakeDrive = process.env.E2E_FAKE_DRIVE_ADDRESS;

test.skip(
  !process.env.E2E_APP || !process.env.E2E_PDS_ACCOUNTS || !fakeDrive,
  "needs the compose test bed (serves the app, the PDS and the fake Google)",
);

// An admin connects Google Drive (the fake Google, compose.yaml
// `fake-drive`) to the group in the Habitat app:
//
// - the org's own Google OAuth client (ID and secret) is saved in pear's
//   credential store as an integration;
// - authorizing the connectors signs the app in as the group again with
//   the connectors' credential scopes; on pear's consent page "Connect"
//   sends the browser to Google's consent page, which returns to pear with
//   a code, and pear keeps the Workspace admin's refreshable token;
// - the first crawl mirrors folders as relationspaces holding the file
//   records that are shared as their folder is, and gives a file shared
//   differently a space of its own; a Google group becomes a memberspace;
// - linking a Drive user to a member gives the member what Drive lets that
//   user read: here a folder shared with their group, so a space relation
//   to the group's space; a file shared with the whole domain is read by
//   every member, through the org's metadata space;
// - a file added afterwards arrives when the admin syncs (the changes
//   feed, which the app also polls every few minutes).

const FOLDER_SPACE = "network.habitat.connector.drive.folder";
const FILE_SPACE = "network.habitat.connector.drive.file";
const FILE = "network.habitat.connector.drive.file";
const FOLDER = "network.habitat.connector.drive.folder";

async function google<T>(method: string, path: string, body?: unknown) {
  const res = await fetch(`http://${fakeDrive}${path}`, {
    method,
    headers: { "content-type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (!res.ok) {
    throw new Error(
      `fake google ${method} ${path}: ${res.status} ${await res.text()}`,
    );
  }
  return (await res.json()) as T;
}

test("an admin connects Google Drive and its files show up in the org", async ({
  accounts,
  createOrg,
}) => {
  test.setTimeout(240_000);
  const { page, app: chalk, account: olive } = await accounts.as("olive");
  const org = await createOrg();

  // A domain where olive is in the eng group, which reads the projects
  // folder; the memo is shared with the whole domain; the hidden file only
  // with someone who isn't in the group.
  const { email: oliveEmail } = await google<{ email: string }>(
    "POST",
    "/admin/users",
    { local: "olive" },
  );
  const { email: outsider } = await google<{ email: string }>(
    "POST",
    "/admin/users",
    { local: "outsider" },
  );
  const { email: eng } = await google<{ email: string }>(
    "POST",
    "/admin/groups",
    { local: "eng", members: [oliveEmail] },
  );
  const { id: projects } = await google<{ id: string }>(
    "POST",
    "/admin/items",
    { name: "Projects", folder: true, shares: [{ type: "group", email: eng }] },
  );
  const { id: plan } = await google<{ id: string }>("POST", "/admin/items", {
    name: "Plan from drive",
    parent: projects,
  });
  const { id: memo } = await google<{ id: string }>("POST", "/admin/items", {
    name: "Memo for everyone",
    shares: [{ type: "domain", domain: "example.com" }],
  });
  const { id: hidden } = await google<{ id: string }>("POST", "/admin/items", {
    name: "olive never reads this drive file",
    shares: [{ type: "user", email: outsider }],
  });

  const recordsUrl = (spaceType: string, skey: string, collection = FILE) =>
    `${CHALK_ORIGIN}/g/${encodeURIComponent(org.did)}/explorer/${spaceType}/${skey}/${encodeURIComponent(org.did)}/${collection}`;
  async function expectRecord(spaceType: string, skey: string, text: string) {
    await expect(async () => {
      await page.goto(recordsUrl(spaceType, skey));
      await expect(page.getByText(text)).toBeVisible({ timeout: 3_000 });
    }).toPass({ timeout: 60_000, intervals: [1_000, 2_000, 3_000] });
  }

  const section = page.getByTestId("drive-connector");

  await test.step("save the org's Google OAuth client", async () => {
    await chalk.openGroup(org.did, "connectors");
    await expect(section.getByTestId("drive-status")).toHaveText("Not running");
    await expect(section.getByTestId("drive-redirect-uri")).toHaveText(
      `${PEAR_ORIGIN}/oauth/credential-callback`,
    );
    // What the Google Cloud console shows for the client.
    const client = await google<{ clientId: string; clientSecret: string }>(
      "GET",
      "/admin/app",
    );
    await section.getByLabel("Client ID").fill(client.clientId);
    await section.getByLabel("Client secret").fill(client.clientSecret);
    await section.getByRole("button", { name: "Save OAuth client" }).click();
    await expect(page.getByText("Google OAuth client saved")).toBeVisible();
  });

  await test.step("authorize the connectors and consent at Google", async () => {
    await chalk.authorizeConnectors(olive, async ({ page, provider }) => {
      // Google's consent page consents at once and returns to pear's
      // consent page, where the admin's token is now a connection.
      await provider("drive.google.com")
        .getByRole("button", { name: "Connect", exact: true })
        .click();
      await expect(
        page.getByRole("heading", { name: "Connected accounts" }),
      ).toBeVisible({ timeout: 30_000 });
      await expect(
        provider("drive.google.com").getByRole("button", {
          name: "Connect",
          exact: true,
        }),
      ).toHaveCount(0);
    });
    await expect(section.getByTestId("drive-status")).toHaveText("Running", {
      timeout: 15_000,
    });
    // The app lists the domain's users through pear's proxy.
    await expect(async () => {
      await page.reload();
      await expect(
        section.getByRole("cell", { name: oliveEmail, exact: true }),
      ).toBeVisible({ timeout: 3_000 });
    }).toPass({ timeout: 60_000, intervals: [1_000, 2_000, 3_000] });
    await chalk.expectClean();
  });

  await test.step("a file shared with the domain is every member's", async () => {
    await expectRecord(FILE_SPACE, memo, "Memo for everyone");
  });

  await test.step("link olive's Google account to olive", async () => {
    await chalk.openGroup(org.did, "connectors");
    await section
      .getByLabel("Member for olive")
      .selectOption({ label: olive.handle });
    await section.getByRole("button", { name: "Save links" }).click();
    await expect(page.getByText("Links saved")).toBeVisible();
  });

  await test.step("olive reads the folder their group reads, and its files", async () => {
    await expectRecord(FOLDER_SPACE, projects, "Plan from drive");
    // The record is Drive's file resource, keyed by its id.
    await page.goto(`${recordsUrl(FOLDER_SPACE, projects)}/${plan}`);
    await expect(
      page.getByText(/"mimeType":\s*"application\/vnd.google-apps.document"/),
    ).toBeVisible();
    // The folder itself is a record too.
    await page.goto(`${recordsUrl(FOLDER_SPACE, projects, FOLDER)}/self`);
    await expect(page.getByText(/"name":\s*"Projects"/)).toBeVisible();
  });

  await test.step("a file olive's Google account can't read stays closed", async () => {
    await page.goto(recordsUrl(FILE_SPACE, hidden));
    await page.waitForLoadState("networkidle");
    await expect(
      page.getByText("olive never reads this drive file"),
    ).toHaveCount(0);
  });

  await test.step("a file added now arrives when the admin syncs", async () => {
    await google("POST", "/admin/items", {
      name: "added after the crawl",
      parent: projects,
    });
    await chalk.openGroup(org.did, "connectors");
    await section.getByRole("button", { name: "Sync now" }).click();
    await expect(page.getByText("Syncing")).toBeVisible();
    await expectRecord(FOLDER_SPACE, projects, "added after the crawl");
  });
});
