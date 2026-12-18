import { createHash } from "node:crypto";
import { test, expect } from "../harness/fixtures";
import type { Page } from "@playwright/test";
import { CHALK_ORIGIN, PEAR_ORIGIN } from "../harness/pear";

const fakeNotion = process.env.E2E_FAKE_NOTION_ADDRESS;

test.skip(
  !process.env.E2E_APP || !process.env.E2E_PDS_ACCOUNTS || !fakeNotion,
  "needs the compose test bed (serves the app, the PDS and the fake Notion)",
);

// Two members connect their own Notion (the fake Notion, compose.yaml
// `fake-notion`) to the group in the Habitat app, and each reads the pages
// their own Notion view reaches:
//
// - olive, the admin, authorizes the connectors: consent grants
//   credential:notion.com for the members' shared accounts, with no org
//   account;
// - each member follows "Connect your Notion" to pear's connection page,
//   signs in at pear if pear's session doesn't know them, keeps "let the
//   org's connectors read with this account" ticked, and Notion sends them
//   back through pear to the app;
// - the connector reads with each shared account; a page's readers are the
//   members whose accounts reach it, and pages with the same readers share
//   a relationspace keyed by a hash of the readers.

const PAGES_SPACE = "network.habitat.connector.notion.pages";
const PAGE = "network.habitat.connector.notion.page";

async function notion<T>(method: string, path: string, body?: unknown) {
  const res = await fetch(`http://${fakeNotion}${path}`, {
    method,
    headers: { "content-type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (!res.ok) {
    throw new Error(
      `fake notion ${method} ${path}: ${res.status} ${await res.text()}`,
    );
  }
  return (await res.json()) as T;
}

// readersKey is the connector's space key for a reader set: the first 128
// bits of SHA-256 over the sorted DIDs joined by newlines, in hex.
function readersKey(dids: string[]): string {
  return createHash("sha256")
    .update([...dids].sort().join("\n"))
    .digest("hex")
    .slice(0, 32);
}

// expectInvite waits for an invite to show on the member's join page: the
// group's host tells the member's PDS in the background.
async function expectInvite(page: Page, name: string) {
  await page.goto(`${CHALK_ORIGIN}/organizations`);
  await expect(async () => {
    await page.reload();
    await expect(page.getByText(name)).toBeVisible({ timeout: 2_000 });
  }).toPass({ timeout: 45_000, intervals: [3_000] });
}

test("members connect their own Notion and each reads the pages they reach", async ({
  accounts,
  createOrg,
}) => {
  test.setTimeout(300_000);
  const olive = await accounts.as("olive");
  const dave = await accounts.as("dave");
  const org = await createOrg();

  // The workspace: a roadmap both members picked in Notion's page picker,
  // and a page each that only they picked.
  const users = {
    olive: `olive-${org.handle}@notion.test`,
    dave: `dave-${org.handle}@notion.test`,
  };
  await notion("POST", "/admin/users", { name: "Olive", email: users.olive });
  await notion("POST", "/admin/users", { name: "Dave", email: users.dave });
  const page = async (title: string, text: string, pickedBy: string[]) => {
    const { id } = await notion<{ id: string }>("POST", "/admin/pages", {
      title,
      text,
    });
    for (const email of pickedBy) {
      await notion("POST", "/admin/share", { email, pageId: id });
    }
    return id;
  };
  await page("Roadmap", "the roadmap both read", [users.olive, users.dave]);
  await page("Olive's notes", "only olive reads these", [users.olive]);
  await page("Dave's notes", "only dave reads these", [users.dave]);

  const recordsUrl = (skey: string) =>
    `${CHALK_ORIGIN}/g/${encodeURIComponent(org.did)}/explorer/${PAGES_SPACE}/${skey}/${encodeURIComponent(org.did)}/${PAGE}`;
  async function expectReads(p: Page, skey: string, text: string) {
    await expect(async () => {
      await p.goto(recordsUrl(skey));
      await expect(p.getByText(text)).toBeVisible({ timeout: 3_000 });
    }).toPass({ timeout: 60_000, intervals: [1_000, 2_000, 3_000] });
  }
  async function expectClosed(p: Page, skey: string, text: string) {
    await p.goto(recordsUrl(skey));
    await p.waitForLoadState("networkidle");
    await expect(p.getByText(text)).toHaveCount(0);
  }

  await test.step("olive invites dave, who joins", async () => {
    await olive.app.openGroup(org.did, "members");
    await olive.app.invite(dave.account.handle);
    await expectInvite(dave.page, org.name);
    await dave.page.getByRole("button", { name: "Accept" }).click();
    await dave.page.waitForURL(/\/g\/[^/]+\/?$/);
  });

  await test.step("olive authorizes the connectors; Notion runs on members' accounts", async () => {
    await olive.app.openGroup(org.did, "connectors");
    await olive.app.authorizeConnectors(olive.account, async ({ provider }) => {
      await expect(provider("Notion")).toContainText(
        "Members' own accounts, as each member shares theirs",
      );
    });
    const section = olive.page.getByTestId("notion-connector");
    await expect(section.getByTestId("notion-status")).toHaveText("Running", {
      timeout: 15_000,
    });
  });

  // connect follows "Connect your Notion" to pear's connection page and
  // back. Pear signs the member in first when its session doesn't know them.
  async function connect(who: typeof olive, email: string) {
    const p = who.page;
    await notion("POST", "/admin/next-user", { email });
    await who.app.openGroup(org.did, "connectors");
    const section = p.getByTestId("notion-connector");
    await section.getByTestId("notion-connect").click();
    await p.waitForURL(`${PEAR_ORIGIN}/**`);
    const signIn = p.getByRole("heading", { name: "Sign in to Habitat" });
    const connectPage = p.getByRole("heading", { name: /^Connect Notion to / });
    await expect(signIn.or(connectPage).first()).toBeVisible();
    if (await signIn.isVisible()) {
      await p.getByLabel("Handle").fill(who.account.handle);
      await p.getByRole("button", { name: "Continue" }).click();
      await who.app.pdsSignIn(who.account);
      await expect(connectPage).toBeVisible({ timeout: 30_000 });
    }
    await expect(p.getByText("you", { exact: true })).toBeVisible();
    await expect(
      p.getByLabel(/connectors read with this account/),
    ).toBeChecked();
    await p.getByRole("button", { name: "Continue to Notion" }).click();
    await p.waitForURL(/\/connectors(\?.*)?$/, { timeout: 30_000 });
    await expect(section.getByTestId("notion-account")).toHaveText(email, {
      timeout: 15_000,
    });
    await expect(section.getByTestId("notion-shared")).toBeChecked();
  }

  await test.step("olive connects her Notion at pear", async () => {
    await connect(olive, users.olive);
  });

  await test.step("dave connects his Notion at pear", async () => {
    await connect(dave, users.dave);
  });

  await test.step("the admin syncs", async () => {
    await olive.app.openGroup(org.did, "connectors");
    const section = olive.page.getByTestId("notion-connector");
    await section.getByRole("button", { name: "Sync now" }).click();
  });

  const both = readersKey([olive.account.did, dave.account.did]);
  const oliveOnly = readersKey([olive.account.did]);
  const daveOnly = readersKey([dave.account.did]);

  await test.step("both read the page both reach in Notion", async () => {
    await expectReads(olive.page, both, "the roadmap both read");
    await expectReads(dave.page, both, "the roadmap both read");
  });

  await test.step("each reads their own page, and not the other's", async () => {
    await expectReads(olive.page, oliveOnly, "only olive reads these");
    await expectReads(dave.page, daveOnly, "only dave reads these");
    await expectClosed(olive.page, daveOnly, "only dave reads these");
    await expectClosed(dave.page, oliveOnly, "only olive reads these");
  });
});
