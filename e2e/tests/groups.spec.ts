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
// this suite is for, and two gaps in how pear serves such members keep the
// steps that need them from working yet. Those tests call knownGap(): they
// are expected to fail, so the suite passes, but one that starts passing
// fails the run, which says the gap is closed and its knownGap() goes.
//
// A test marked this way still runs in full, so what it asserts is what should
// hold once the gap is closed.
test.describe.configure({ mode: "serial", timeout: 120_000 });
// A step that can't work (a button that isn't there) fails after this rather
// than at the test's timeout, which a test marked by knownGap() would not
// count as the failure it expects.
test.use({ actionTimeout: 15_000 });

test.afterEach(async ({ accounts }) => {
  if (test.info().status !== test.info().expectedStatus)
    await accounts.attachScreenshots();
});

const GAPS = {
  // A member's confirmation (org.atgrp.confirmation) is a record in the
  // member's own repo, which pear only holds as a synced copy
  // (space_remote_records, internal/spaces/remote.go) that getRecord doesn't
  // serve. The app asks getRecord for each membership's confirmation, finds
  // none, and the group's roster, which lists confirmed members, stays empty:
  // nobody appears on the Members page, so nothing there (roles, removing)
  // can be reached either.
  confirmations:
    "pear's getRecord doesn't serve the confirmations synced from members' PDSes",
  // The invite pear wrote into a member's inbox sits in a space whose
  // authority is the member's PDS, so pear has no row (and no policy) for it.
  // The app lists the inbox with network.habitat.space.listRepos through the
  // member's PDS, and pear refuses that with a bare InvalidRequest (its read
  // check looks the space up, internal/spaces/policy.go GetSpacePolicy). The
  // PDS doesn't hold the invite itself either (RepoNotFound). So an invited
  // member on an outside PDS never sees the invite and cannot join.
  inbox:
    "a member on an outside PDS can't list their org.atgrp inbox: pear refuses reads of spaces it has no row for",
} as const;

function knownGap(gap: keyof typeof GAPS) {
  test.fail(true, GAPS[gap]);
}

const suffix = Date.now().toString(36);
const group = { did: "", name: `E2E Group ${suffix}` };
const doc = {
  title: `Notes ${suffix}`,
  body: "Written by dave, read by erin.",
};
const file = { name: `dave-${suffix}.txt`, body: "uploaded by dave" };
const erinFile = { name: `erin-${suffix}.txt`, body: "uploaded by erin" };

// download reads a file the way a link in the page does, from inside that
// account's browser (the browser resolves the test domains, Playwright's
// request context doesn't).
async function download(page: Page, href: string) {
  return page.evaluate(async (url) => {
    const res = await fetch(url);
    return { status: res.status, body: await res.text() };
  }, href);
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
  await dave.app.createGroup(group.name, dave.account);
  group.did = dave.app.groupDid();
  expect(group.did).toMatch(/^did:web:/);

  // The group is on dave's list, and its roles are his.
  await expect(
    dave.page.getByRole("button", { name: new RegExp(group.name) }),
  ).toBeVisible();
  await expect(dave.page.getByText("admin, member")).toBeVisible();
  await dave.app.expectClean();
});

test("the roster lists dave", async ({ accounts }) => {
  knownGap("confirmations");
  const dave = await accounts.as("dave");
  await dave.app.openGroup(group.did, "members");
  await expect(dave.page.getByText("1 in")).toBeVisible({ timeout: 10_000 });
  const row = dave.page.getByRole("row", { name: /dave/ });
  await expect(row).toContainText("(you)");
  await expect(row).toContainText(/admin/i);
});

test("dave invites erin, and the invite is pending", async ({ accounts }) => {
  const dave = await accounts.as("dave");
  await dave.app.openGroup(group.did, "members");
  await dave.app.invite(PDS_ACCOUNTS.erin.handle);
  await dave.page.getByRole("tab", { name: /Invites/ }).click();
  await expect(dave.page.getByRole("row", { name: /erin/ })).toBeVisible();
  await dave.app.expectClean();
});

test("erin sees the invite and accepts it", async ({ accounts }) => {
  knownGap("inbox");
  const dave = await accounts.as("dave");
  // erin has no group yet.
  const erin = await accounts.as("erin");
  await erin.page.goto(`${CHALK_ORIGIN}/join`);
  await expect(erin.page.getByText(group.name)).toBeVisible({
    timeout: 15_000,
  });
  await erin.page.getByRole("button", { name: "Accept" }).click();
  await erin.page.waitForURL(/\/g\/[^/]+\/files/);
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
  knownGap("inbox");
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

test("a doc dave writes is read by erin", async ({ accounts }) => {
  knownGap("inbox");
  const dave = await accounts.as("dave");
  const erin = await accounts.as("erin");

  await dave.app.openGroup(group.did, "files");
  await dave.page.getByRole("button", { name: "New doc" }).click();
  await dave.page.waitForURL(/\/docs\//);
  await dave.app.editor().click();
  await dave.page.keyboard.type(doc.title);
  await dave.page.keyboard.press("Enter");
  await dave.page.keyboard.type(doc.body);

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
  knownGap("inbox");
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
  knownGap("inbox");
  const dave = await accounts.as("dave");
  const erin = await accounts.as("erin");

  // A plain member has no way to invite.
  await erin.app.openGroup(group.did, "members");
  await expect(erin.page.getByRole("button", { name: "Invite" })).toHaveCount(
    0,
  );

  await dave.app.openGroup(group.did, "members");
  await dave.page.getByRole("button", { name: /Manage erin/ }).click();
  await dave.page.getByRole("menuitemcheckbox", { name: /admin/i }).click();
  await expect(dave.page.getByRole("row", { name: /erin/ })).toContainText(
    /admin/i,
  );
  await dave.app.expectClean();

  await erin.app.openGroup(group.did, "members");
  await expect(erin.page.getByRole("row", { name: /erin/ })).toContainText(
    /admin/i,
  );
  await expect(erin.page.getByRole("button", { name: "Invite" })).toBeVisible();
  await erin.app.expectClean();
});

test("dave revokes an invite to frank", async ({ accounts }) => {
  const dave = await accounts.as("dave");

  await dave.app.openGroup(group.did, "members");
  await dave.app.invite(PDS_ACCOUNTS.frank.handle);
  await dave.page.getByRole("tab", { name: /Invites/ }).click();
  const row = dave.page.getByRole("row", { name: /frank/ });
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
  await upload(dave.page, file);
  const link = dave.page.getByRole("link", { name: file.name });
  await expect(link).toBeVisible();
  const href = (await link.getAttribute("href"))!;
  expect((await download(dave.page, href)).body).toBe(file.body);

  await frank.app.openGroup(group.did, "files");
  await expect(frank.page.getByText("Couldn't open this group")).toBeVisible();
  const read = await download(frank.page, href);
  expect(read.status).toBeGreaterThanOrEqual(400);
  expect(read.body).not.toContain(file.body);
});

test("erin, an admin, invites frank, who joins and leaves", async ({
  accounts,
}) => {
  knownGap("inbox");
  const erin = await accounts.as("erin");
  const frank = await accounts.as("frank");
  const dave = await accounts.as("dave");

  // erin's admin role came from dave; to invite she approves the app to
  // manage the group for her, with the roles she holds.
  await erin.app.openGroup(group.did, "members");
  await erin.app.manageGroup(erin.account);
  await erin.app.openGroup(group.did, "members");
  await erin.app.invite(PDS_ACCOUNTS.frank.handle);

  await frank.page.goto(`${CHALK_ORIGIN}/join`);
  await expect(frank.page.getByText(group.name)).toBeVisible({
    timeout: 15_000,
  });
  await frank.page.getByRole("button", { name: "Accept" }).click();
  await frank.page.waitForURL(/\/g\/[^/]+\/files/);
  await expect(frank.page.getByRole("link", { name: file.name })).toBeVisible({
    timeout: 15_000,
  });
  await frank.app.expectClean();

  await frank.app.openGroup(group.did, "settings");
  await frank.page.getByRole("button", { name: "Leave group" }).click();
  await frank.page
    .getByRole("button", { name: "Yes, leave the group" })
    .click();
  await frank.page.waitForURL(`${CHALK_ORIGIN}/join`);

  // He's out: the group's pages are closed to him again, and dave's roster
  // no longer lists him.
  await frank.app.openGroup(group.did, "files");
  await expect(frank.page.getByText("Couldn't open this group")).toBeVisible();

  await dave.app.openGroup(group.did, "members");
  await expect(dave.page.getByRole("row", { name: /frank/ })).toHaveCount(0);
});
