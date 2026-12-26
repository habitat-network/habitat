import type { Page } from "@playwright/test";
import { test, expect } from "../harness/fixtures";
import { CHALK_ORIGIN } from "../harness/pear";
import { PDS_ACCOUNTS } from "../harness/pds";

test.skip(
  !process.env.E2E_APP || !process.env.E2E_PDS_ACCOUNTS,
  "needs the compose test bed (serves the app and the PDS)",
);

// The life of an org.atgrp group across accounts, each in a browser of its own
// and each signed in to the app at its own PDS. The test bed's app resolves
// identities like any atproto client (APP_HANDLE_RESOLVER in compose.yaml),
// not through the Habitat instance's identity resolver.
//
//   dave   creates the group, so he is its admin
//   erin   is invited, accepts, and works with dave on files, docs and apps
//   frank  is invited and the invite revoked; later invited again, joins, leaves
//
// The tests build on one another (serial) and share the group through `group`.
//
// Every account is a member on an outside PDS (the alpha PDS), which is what
// this suite is for.
test.describe.configure({ mode: "serial", timeout: 120_000 });
test.use({ actionTimeout: 15_000 });

test.afterEach(async ({ accounts }) => {
  if (test.info().status !== test.info().expectedStatus)
    await accounts.attachScreenshots();
});

const suffix = Date.now().toString(36);
const group = { did: "", name: `E2E Group ${suffix}`, handle: `g${suffix}` };
const doc = {
  title: `Notes ${suffix}`,
  body: "Written by dave, read by erin.",
};
const file = { name: `dave-${suffix}.txt`, body: "uploaded by dave" };
const erinFile = { name: `erin-${suffix}.txt`, body: "uploaded by erin" };
// A file of dave's of its own, so the files list holds one link by its name.
const privateFile = {
  name: `dave-private-${suffix}.txt`,
  body: "uploaded by dave, not for outsiders",
};

// download reads a file the way a link in the page does, from inside that
// account's browser (the browser resolves the test domains, Playwright's
// request context doesn't).
async function download(page: Page, href: string) {
  return page.evaluate(async (url) => {
    const res = await fetch(url);
    return { status: res.status, body: await res.text() };
  }, href);
}

// expectInvite waits for an invite to group to show on the member's join
// page. The group's host tells the member's PDS of the invite in the
// background (pear's repoupdate sender, every 10s), so the page is reloaded
// until it is there.
async function expectInvite(page: Page, name: string) {
  await page.goto(`${CHALK_ORIGIN}/organizations`);
  await expect(async () => {
    await page.reload();
    await expect(page.getByText(name)).toBeVisible({ timeout: 2_000 });
  }).toPass({ timeout: 45_000, intervals: [3_000] });
}

async function upload(page: Page, f: { name: string; body: string }) {
  const uploaded = page.waitForResponse(
    (res) =>
      res.url().includes("/api/upload") && res.request().method() === "POST",
  );
  await page.locator('input[type="file"]').setInputFiles({
    name: f.name,
    mimeType: "text/plain",
    buffer: Buffer.from(f.body),
  });
  const res = await uploaded;
  expect(res.ok()).toBe(true);
  expect(
    ((await res.json()) as { syncError?: string }).syncError,
  ).toBeUndefined();
}

test("dave creates a group and is its admin", async ({ accounts }) => {
  const dave = await accounts.as("dave");
  await dave.app.createGroup(group.name, dave.account, group.handle);
  group.did = dave.app.groupDid();
  expect(group.did).toMatch(/^did:web:/);

  // The group is on dave's list, and its roles are his.
  await expect(
    dave.page.getByRole("button", { name: new RegExp(group.name) }),
  ).toBeVisible();
  await expect(dave.page.getByText("admin, member")).toBeVisible();
  await dave.app.expectClean();
});

test("a taken handle keeps dave on the form", async ({ accounts }) => {
  const dave = await accounts.as("dave");
  await dave.app.openCreateGroupForm(dave.account);
  await dave.app.submitCreateGroupForm("Another group", group.handle);
  // pear sends him back to the form, as he filled it in, before any sign-in.
  await expect(dave.page.getByText("That handle is taken")).toBeVisible();
  expect(new URL(dave.page.url()).pathname).toBe("/ui/authorize/create-group");
  await expect(dave.page.getByLabel("Group name")).toHaveValue("Another group");
  await expect(dave.page.getByLabel("Group handle")).toHaveValue(group.handle);
});

test("the roster lists dave", async ({ accounts }) => {
  const dave = await accounts.as("dave");
  await dave.app.openGroup(group.did, "members");
  await expect(dave.page.getByText("1 in")).toBeVisible({ timeout: 10_000 });
  const row = dave.page.getByRole("row", { name: /dave/i });
  await expect(row).toContainText("(you)");
  await expect(row).toContainText(/admin/i);
});

test("dave invites erin, and the invite is pending", async ({ accounts }) => {
  // erin has signed in once, which gives her the inbox groups invite into.
  await accounts.as("erin");
  const dave = await accounts.as("dave");
  await dave.app.openGroup(group.did, "members");
  await dave.app.invite(PDS_ACCOUNTS.erin.handle);
  await dave.page.getByRole("tab", { name: /Invites/ }).click();
  await expect(dave.page.getByRole("row", { name: /erin/i })).toBeVisible();
  await dave.app.expectClean();
});

test("erin sees the invite and accepts it", async ({ accounts }) => {
  const dave = await accounts.as("dave");
  // erin has no group yet.
  const erin = await accounts.as("erin");
  await expectInvite(erin.page, group.name);
  await erin.page.getByRole("button", { name: "Accept" }).click();
  await erin.page.waitForURL(/\/g\/[^/]+\/?$/);
  expect(erin.app.groupDid()).toBe(group.did);
  await erin.app.expectClean();

  // The invite is no longer pending, and erin is on the roster.
  await dave.app.openGroup(group.did, "members");
  await expect(dave.page.getByText("2 in")).toBeVisible();
  await dave.page.getByRole("tab", { name: /Invites/ }).click();
  await expect(dave.page.getByText("No pending invites")).toBeVisible();
  await dave.app.expectClean();
});

test("files are shared between members", async ({ accounts }) => {
  const dave = await accounts.as("dave");
  const erin = await accounts.as("erin");

  await dave.app.openGroup(group.did, "files");
  await upload(dave.page, file);
  await expect(dave.page.getByRole("link", { name: file.name })).toBeVisible();

  // erin reads dave's file and its bytes, as a member of the group.
  await erin.app.openGroup(group.did, "files");
  const link = erin.page.getByRole("link", { name: file.name });
  await expect(link).toBeVisible({ timeout: 15_000 });
  const read = await download(erin.page, (await link.getAttribute("href"))!);
  expect(read.status).toBe(200);
  expect(read.body).toBe(file.body);

  // and the other way round.
  await upload(erin.page, erinFile);
  await dave.app.openGroup(group.did, "files");
  const back = dave.page.getByRole("link", { name: erinFile.name });
  await expect(back).toBeVisible({ timeout: 15_000 });
  const got = await download(dave.page, (await back.getAttribute("href"))!);
  expect(got.status).toBe(200);
  expect(got.body).toBe(erinFile.body);
  await dave.app.expectClean();
  await erin.app.expectClean();
});

test("members open the group's Home, and show as their own profiles", async ({
  accounts,
}) => {
  const dave = await accounts.as("dave");
  const erin = await accounts.as("erin");

  // Home is served by the group's host, which has to know its members are
  // members: org.atgrp members count, not just legacy role holders.
  for (const member of [dave, erin]) {
    await member.app.openGroup(group.did, "");
    await expect(member.page.getByText("Couldn't open this group")).toHaveCount(
      0,
    );
    await member.app.expectClean();
  }

  // The roster names members by their Bluesky profile, which Habitat reads
  // from the AppView. The test bed's PDS isn't indexed there, so members
  // show by their handle.
  await erin.app.openGroup(group.did, "members");
  const row = erin.page.getByRole("row", { name: dave.account.handle });
  await expect(row).toBeVisible();
  await expect(row).toContainText(/admin/i);
  await erin.app.expectClean();
});

test("every member can open every page of the group", async ({ accounts }) => {
  // dave is an admin and erin a plain member: both see Home, Files, Search,
  // Apps, Members, and each of the settings pages (Roles & access, MCP
  // servers, Group settings), and the app's own Organizations page.
  for (const name of ["dave", "erin"] as const) {
    const member = await accounts.as(name);
    await member.app.visitEveryPage(group.did);
  }
});

test("a doc dave writes is read by erin", async ({ accounts }) => {
  const dave = await accounts.as("dave");
  const erin = await accounts.as("erin");

  await dave.app.openGroup(group.did, "files");
  await dave.page.getByRole("button", { name: "New doc" }).click();
  await dave.page.waitForURL(/\/docs\//);
  await dave.app.editor().click();
  await dave.page.keyboard.type(doc.title);
  await dave.page.keyboard.press("Enter");
  await dave.page.keyboard.type(doc.body);

  // A doc starts out private to its creator: dave shares it with the group.
  await dave.page.getByRole("button", { name: "Share" }).click();
  await dave.page
    .getByRole("combobox", { name: `Access for everyone at ${group.name}` })
    .click();
  await dave.page.getByRole("option", { name: "Can view" }).click();
  await expect(
    dave.page.getByRole("combobox", {
      name: `Access for everyone at ${group.name}`,
    }),
  ).toContainText("Can view");
  await dave.page.keyboard.press("Escape");

  // The doc's room publishes the edit to the group's space once edits go idle.
  await erin.app.openGroup(group.did, "files");
  await expect(async () => {
    await erin.page.reload();
    await expect(erin.page.getByRole("link", { name: doc.title })).toBeVisible({
      timeout: 2_000,
    });
  }).toPass({ timeout: 60_000, intervals: [3_000] });

  await erin.page.getByRole("link", { name: doc.title }).click();
  await erin.page.getByRole("button", { name: "Open doc" }).click();
  await erin.page.waitForURL(/\/docs\//);
  await expect(erin.app.editor()).toContainText(doc.body);
  await dave.app.expectClean();
  await erin.app.expectClean();
});

test("an app dave deploys is listed for erin", async ({ accounts }) => {
  const dave = await accounts.as("dave");
  const erin = await accounts.as("erin");
  const name = `Hello ${suffix}`;

  await dave.app.openGroup(group.did, "apps");
  await dave.page.getByLabel("Name").fill(name);
  await dave.page.getByRole("button", { name: "Use the example" }).click();
  await dave.page.getByRole("button", { name: "Deploy", exact: true }).click();
  await expect(dave.page.getByRole("heading", { name })).toBeVisible({
    timeout: 15_000,
  });

  await erin.app.openGroup(group.did, "apps");
  await expect(erin.page.getByText(name).first()).toBeVisible({
    timeout: 15_000,
  });
  await dave.app.expectClean();
  await erin.app.expectClean();
});

test("roles: dave makes erin an admin, who can then invite", async ({
  accounts,
}) => {
  const dave = await accounts.as("dave");
  const erin = await accounts.as("erin");

  // A plain member has no way to invite.
  await erin.app.openGroup(group.did, "members");
  await expect(erin.page.getByRole("button", { name: "Invite" })).toHaveCount(
    0,
  );

  await dave.app.openGroup(group.did, "members");
  await dave.page.getByRole("button", { name: /Manage erin/i }).click();
  await dave.page.getByRole("menuitemcheckbox", { name: /admin/i }).click();
  await expect(dave.page.getByRole("row", { name: /erin/i })).toContainText(
    /admin/i,
  );
  await dave.app.expectClean();

  await erin.app.openGroup(group.did, "members");
  await expect(erin.page.getByRole("row", { name: /erin/i })).toContainText(
    /admin/i,
  );
  await expect(erin.page.getByRole("button", { name: "Invite" })).toBeVisible();
  await erin.app.expectClean();
  // As an admin, erin sees every page too.
  await erin.app.visitEveryPage(group.did);
});

test("dave revokes an invite to frank", async ({ accounts }) => {
  const dave = await accounts.as("dave");

  await dave.app.openGroup(group.did, "members");
  await dave.app.invite(PDS_ACCOUNTS.frank.handle);
  await dave.page.getByRole("tab", { name: /Invites/ }).click();
  const row = dave.page.getByRole("row", { name: /frank/i });
  await expect(row).toBeVisible();

  await row.getByRole("button", { name: "Revoke" }).click();
  await expect(row).toHaveCount(0);
  await dave.app.expectClean();
});

test("frank, outside the group, can't open it or read its files", async ({
  accounts,
}) => {
  const dave = await accounts.as("dave");
  const frank = await accounts.as("frank");

  // dave's file, and the link to it as a member sees it.
  await dave.app.openGroup(group.did, "files");
  await upload(dave.page, privateFile);
  const link = dave.page.getByRole("link", { name: privateFile.name });
  await expect(link).toBeVisible();
  const href = (await link.getAttribute("href"))!;
  expect((await download(dave.page, href)).body).toBe(privateFile.body);

  await frank.app.openGroup(group.did, "files");
  await expect(frank.page.getByText("Couldn't open this group")).toBeVisible();
  const read = await download(frank.page, href);
  expect(read.status).toBeGreaterThanOrEqual(400);
  expect(read.body).not.toContain(privateFile.body);
  await frank.app.forgetErrors();
});

test("erin, an admin, invites frank, who joins and leaves", async ({
  accounts,
}) => {
  const erin = await accounts.as("erin");
  const frank = await accounts.as("frank");
  const dave = await accounts.as("dave");

  // erin's admin role came from dave. The app writes the invite through
  // the group's one session, which dave connected, after checking that
  // erin's own roles let her invite.
  await erin.app.openGroup(group.did, "members");
  await erin.app.invite(PDS_ACCOUNTS.frank.handle);

  await expectInvite(frank.page, group.name);
  await frank.page.getByRole("button", { name: "Accept" }).click();
  await frank.page.waitForURL(/\/g\/[^/]+\/?$/);
  await frank.app.openGroup(group.did, "files");
  await expect(frank.page.getByRole("link", { name: file.name })).toBeVisible({
    timeout: 15_000,
  });
  await frank.app.expectClean();
  await frank.app.visitEveryPage(group.did);

  await frank.app.openGroup(group.did, "settings");
  await frank.page.getByRole("button", { name: "Leave group" }).click();
  await frank.page
    .getByRole("button", { name: "Yes, leave the group" })
    .click();
  await frank.page.waitForURL(`${CHALK_ORIGIN}/organizations`);

  // He's out: the group's pages are closed to him again, and dave's roster
  // no longer lists him.
  await frank.app.openGroup(group.did, "files");
  await expect(frank.page.getByText("Couldn't open this group")).toBeVisible();
  await frank.app.forgetErrors();

  await dave.app.openGroup(group.did, "members");
  await expect(dave.page.getByRole("row", { name: /frank/i })).toHaveCount(0);
});
