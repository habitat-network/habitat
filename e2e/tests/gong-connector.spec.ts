import { createHash } from "node:crypto";
import { test, expect } from "../harness/fixtures";
import type { Page } from "@playwright/test";
import { CHALK_ORIGIN } from "../harness/pear";

const fakeGong = process.env.E2E_FAKE_GONG_ADDRESS;

test.skip(
  !process.env.E2E_APP || !process.env.E2E_PDS_ACCOUNTS || !fakeGong,
  "needs the compose test bed (serves the app, the PDS and the fake Gong)",
);

// An admin connects a company's Gong (the fake Gong, compose.yaml
// `fake-gong`) to the group in the Habitat app, and each member reads the
// calls their own Gong user could open:
//
// - olive, the admin, manages dave and may see the calls of whoever reports
//   to them; dave is a rep with an open call and a private one; erin is a
//   rep who reports to neither;
// - a call's space is keyed by a hash of its workspace, whether it is
//   private, and its people. An open call is read through the coverage space
//   of each of its people, a private one by its people alone;
// - one call holds a value pear refuses ({"$link": 1}). The connector leaves
//   out only a record that pear calls "invalid record", so the call beside it
//   arrives only while pear still words it so.

const NS = "network.habitat.connector.gong";

async function gong<T>(path: string, body: unknown) {
  const res = await fetch(`http://${fakeGong}${path}`, {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify(body),
  });
  if (!res.ok) {
    throw new Error(`fake gong ${path}: ${res.status} ${await res.text()}`);
  }
  return (await res.json()) as T;
}

// callsKey is the connector's space key for the calls of these people: the
// first 128 bits of SHA-256, in hex.
function callsKey(workspace: string, isPrivate: boolean, people: string[]) {
  return createHash("sha256")
    .update(JSON.stringify([workspace, isPrivate, [...people].sort()]))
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

test("an admin connects Gong and each member reads the calls they could open there", async ({
  accounts,
  createOrg,
}) => {
  test.setTimeout(420_000);
  const olive = await accounts.as("olive");
  const dave = await accounts.as("dave");
  const erin = await accounts.as("erin");
  const org = await createOrg();

  const workspace = `ws-${org.handle}`;
  const emails = {
    olive: `olive-${org.handle}@gong.test`,
    dave: `dave-${org.handle}@gong.test`,
    erin: `erin-${org.handle}@gong.test`,
  };
  // The card names the users as Gong does.
  const names = {
    olive: ["Olive", "Lead"],
    dave: ["Dave", "Rep"],
    erin: ["Erin", "Outsider"],
  };
  const addUser = async (who: keyof typeof emails, managerId?: string) => {
    const [firstName, lastName] = names[who];
    const user = { emailAddress: emails[who], firstName, lastName, managerId };
    return (await gong<{ id: string }>("/admin/users", user)).id;
  };
  const labelOf = (who: string) =>
    `Member for ${names[who as keyof typeof names].join(" ")}`;
  await gong("/admin/workspaces", { id: workspace, name: "Sales" });
  const manager = await addUser("olive");
  const rep = await addUser("dave", manager);
  const outsider = await addUser("erin");
  const addProfile = (level: string, userIds: string[]) =>
    gong("/admin/profiles", {
      workspaceId: workspace,
      userIds,
      callsAccess: { permissionLevel: level, teamLeadIds: [] },
    });
  await addProfile("report-to-them", [manager]);
  await addProfile("own", [rep, outsider]);
  const started = new Date(Date.now() - 60 * 60_000).toISOString();
  const addCall = async (title: string, more: Record<string, unknown> = {}) =>
    (
      await gong<{ id: string }>("/admin/calls", {
        title,
        started,
        workspaceId: workspace,
        primaryUserId: rep,
        ...more,
      })
    ).id;
  const openCall = await addCall("Open call with Acme", {
    transcript: "hello from the open call",
  });
  await addCall("Private call with Acme", { isPrivate: true });
  await addCall("Call pear refuses", { content: { brief: { $link: 1 } } });

  const openSpace = callsKey(workspace, false, [rep]);
  const privateSpace = callsKey(workspace, true, [rep]);
  const recordsUrl = (type: string, skey: string, collection: string) =>
    `${CHALK_ORIGIN}/g/${encodeURIComponent(org.did)}/explorer/${NS}.${type}/${skey}/${encodeURIComponent(org.did)}/${NS}.${collection}`;
  const callsUrl = (skey: string) => recordsUrl("calls", skey, "call");
  async function expectReads(p: Page, url: string, text: string) {
    await expect(async () => {
      await p.goto(url);
      await expect(p.getByText(text)).toBeVisible({ timeout: 3_000 });
    }).toPass({ timeout: 90_000, intervals: [1_000, 2_000, 3_000] });
  }
  // expectClosed waits until the page has said that the member can't read
  // the space, or that nothing is there: a page still loading, or one that
  // failed, doesn't show the text either.
  async function expectClosed(p: Page, url: string, text: string) {
    await p.goto(url);
    await expect(
      p
        .getByTestId("error-note")
        .filter({ hasText: /AccountNotAuthorized|SpaceDeleted|SpaceNotFound/ })
        .or(p.getByText("No records in this collection.")),
    ).toBeVisible({ timeout: 30_000 });
    await expect(p.getByText(text)).toHaveCount(0);
  }

  const section = olive.page.getByTestId("gong-connector");

  await test.step("olive invites dave and erin, who join", async () => {
    for (const member of [dave, erin]) {
      await olive.app.openGroup(org.did, "members");
      await olive.app.invite(member.account.handle);
      await expectInvite(member.page, org.name);
      await member.page.getByRole("button", { name: "Accept" }).click();
      await member.page.waitForURL(/\/g\/[^/]+\/?$/);
    }
  });

  await test.step("olive connects Gong at the consent page", async () => {
    await olive.app.openGroup(org.did, "connectors");
    await expect(section.getByTestId("gong-status")).toHaveText("Not running");
    await expect(section.getByTestId("gong-next-step")).toContainText(
      "sign in to Gong as a tech admin",
    );
    await olive.app.authorizeConnectors(
      olive.account,
      async ({ page, provider }) => {
        // Gong's page approves at once and returns to pear's consent page,
        // where the company's token is now a connection.
        const connect = provider("Gong").getByRole("button", {
          name: "Connect",
          exact: true,
        });
        await connect.click();
        await expect(
          page.getByRole("heading", { name: "Connected accounts" }),
        ).toBeVisible({ timeout: 30_000 });
        await expect(connect).toHaveCount(0);
      },
    );
    await expect(section.getByTestId("gong-status")).toHaveText("Running", {
      timeout: 15_000,
    });
  });

  await test.step("olive links the three Gong users to members", async () => {
    // The connector's first pass reads the company's users.
    await expect(async () => {
      await olive.page.reload();
      await expect(section.getByLabel(labelOf("erin"))).toBeVisible({
        timeout: 3_000,
      });
    }).toPass({ timeout: 60_000, intervals: [1_000, 2_000, 3_000] });
    for (const { name, account } of [olive, dave, erin]) {
      await section
        .getByLabel(labelOf(name))
        .selectOption({ label: account.handle });
    }
    await section.getByRole("button", { name: "Save links" }).click();
    await expect(olive.page.getByText("Links saved")).toBeVisible();
    await olive.app.expectClean();
  });

  await test.step("dave reads their calls and the transcript", async () => {
    await expectReads(dave.page, callsUrl(openSpace), "Open call with Acme");
    await expectReads(
      dave.page,
      callsUrl(privateSpace),
      "Private call with Acme",
    );
    await expectReads(
      dave.page,
      recordsUrl("calls", openSpace, "transcript"),
      "hello from the open call",
    );
  });

  await test.step("olive reads dave's open call, not the private one", async () => {
    await expectReads(olive.page, callsUrl(openSpace), "Open call with Acme");
    await expectClosed(
      olive.page,
      callsUrl(privateSpace),
      "Private call with Acme",
    );
  });

  await test.step("erin reads neither", async () => {
    // Every linked user reads the catalog, so erin's link works.
    await expectReads(
      erin.page,
      recordsUrl("catalog", "company", "user"),
      emails.erin,
    );
    await expectClosed(erin.page, callsUrl(openSpace), "Open call with Acme");
    await expectClosed(
      erin.page,
      callsUrl(privateSpace),
      "Private call with Acme",
    );
  });

  await test.step("the card says how far the sync got, and that nothing failed", async () => {
    await olive.app.openGroup(org.did, "connectors");
    const progress = section.getByTestId("gong-progress");
    await expect(progress).toContainText(/First sync|Up to date/);
    // What a pass that threw at the refused call would leave here.
    await expect(progress).not.toContainText(
      /Something went wrong|Gong refused|did not answer/,
    );
    // Dave reads that space, so the page lists the call beside it.
    await expectReads(dave.page, callsUrl(openSpace), "Open call with Acme");
    await expect(dave.page.getByText("Call pear refuses")).toHaveCount(0);
  });

  await test.step("the open call is made private: olive loses it, dave does not", async () => {
    await gong("/admin/calls/private", { id: openCall, on: true });
    await olive.app.openGroup(org.did, "connectors");
    await section.getByRole("button", { name: "Sync now" }).click();
    await expect(
      olive.page.getByText("Syncing", { exact: true }),
    ).toBeVisible();
    // It leaves the open space before it enters the private one.
    await expectReads(dave.page, callsUrl(privateSpace), "Open call with Acme");
    await expectReads(
      dave.page,
      recordsUrl("calls", privateSpace, "transcript"),
      "hello from the open call",
    );
    await expectClosed(olive.page, callsUrl(openSpace), "Open call with Acme");
    await expectClosed(
      olive.page,
      callsUrl(privateSpace),
      "Open call with Acme",
    );
  });
});
