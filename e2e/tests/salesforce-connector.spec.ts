import { test, expect, type Actor } from "../harness/fixtures";
import type { Page } from "@playwright/test";
import { pdsServiceAuth } from "../harness/pds";
import { CHALK_ORIGIN, PEAR_DOMAIN, PEAR_ORIGIN } from "../harness/pear";

const fakeSalesforce = process.env.E2E_FAKE_SALESFORCE_ADDRESS;

test.skip(
  !process.env.E2E_APP || !process.env.E2E_PDS_ACCOUNTS || !fakeSalesforce,
  "needs the compose test bed (serves the app, the PDS and the fake Salesforce)",
);

// Two members connect their own Salesforce (the fake Salesforce, compose.yaml
// `fake-salesforce`) to the group in the Habitat app, and each reads what
// Salesforce shows them:
//
// - olive, the admin, sees two deals and their amounts; dave sees one of
//   them, and no amounts;
// - each follows "Connect Salesforce" to pear's connection page, as with
//   Notion. The app's cron then finds whose Salesforce org it is, and olive
//   picks it;
// - a space's key says nothing of its readers, so the test asks pear which
//   spaces a member may read, with service auth from the member's own PDS,
//   and reads those in the app's explorer as that member;
// - at the end olive stops mirroring an object, and then mirrors another org
//   instead: both ask first, as records are removed.

const NS = "network.habitat.connector.salesforce";
const RELATED = "network.habitat.relationship.listRelatedSpaces";
// The app's short cron (typescript/apps/app/wrangler.jsonc).
const POLL_CRON = "*/5 * * * *";

async function salesforce<T>(path: string, body: unknown) {
  const res = await fetch(`http://${fakeSalesforce}${path}`, {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify(body),
  });
  if (!res.ok) {
    throw new Error(
      `fake salesforce ${path}: ${res.status} ${await res.text()}`,
    );
  }
  return (await res.json()) as T;
}

// readableSpaces is the keys of the spaces with Salesforce records that the
// member may read, as pear says.
async function readableSpaces({ account }: Actor): Promise<string[]> {
  const token = await pdsServiceAuth(
    process.env.E2E_PDS_ADDRESS!,
    account,
    `did:web:${PEAR_DOMAIN}`,
    RELATED,
  );
  const params = new URLSearchParams({
    did: account.did,
    access: "read",
    spaceType: `${NS}.records`,
  });
  const res = await fetch(
    `http://${process.env.E2E_PEAR_ADDRESS}/xrpc/${RELATED}?${params}`,
    { headers: { authorization: `Bearer ${token}` } },
  );
  if (!res.ok) throw new Error(`${RELATED} ${res.status}: ${await res.text()}`);
  const { spaces } = (await res.json()) as { spaces: string[] };
  return spaces.map((uri) => uri.split("/").at(-1)!);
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

test("members connect their own Salesforce and each reads the records and fields it shows them", async ({
  accounts,
  createOrg,
}) => {
  test.setTimeout(600_000);
  const olive = await accounts.as("olive");
  const dave = await accounts.as("dave");
  const org = await createOrg();

  const emails = {
    olive: `olive-${org.handle}@salesforce.test`,
    dave: `dave-${org.handle}@salesforce.test`,
    other: `dave-${org.handle}@other.test`,
  };
  await salesforce("/admin/users", { name: "Olive", email: emails.olive });
  await salesforce("/admin/users", {
    name: "Dave",
    email: emails.dave,
    hiddenFields: { Opportunity: ["Amount"] },
  });
  const add = async (
    object: string,
    fields: Record<string, unknown>,
    readers: string[],
    inOrg?: string,
  ) => {
    const body = { object, fields, readers, org: inOrg };
    return (await salesforce<{ id: string }>("/admin/records", body)).id;
  };
  const both = [emails.olive, emails.dave];
  const x = await add("Opportunity", { Name: "Deal X", Amount: 1200 }, both);
  const y = await add("Opportunity", { Name: "Deal Y", Amount: 3400 }, [
    emails.olive,
  ]);
  const acme = await add("Account", { Name: "Acme" }, both);

  // Another company's. Ids are of an org alone, so its Globex has the id of
  // Acme here.
  const otherName = `Other ${org.handle}`;
  const { id: other } = await salesforce<{ id: string }>("/admin/orgs", {
    name: otherName,
  });
  await salesforce("/admin/users", {
    org: other,
    name: "Dave",
    email: emails.other,
  });
  const addOther = () => add("Account", { Name: "Globex" }, [], other);
  let globex = await addOther();
  while (globex < acme) globex = await addOther();
  expect(globex).toBe(acme);
  await salesforce("/admin/share", {
    org: other,
    id: globex,
    email: emails.other,
  });

  // open shows a writer's page of the explorer once it has loaded, and throws
  // when it failed: that says nothing of what is there.
  async function open(p: Page, path: string) {
    const did = encodeURIComponent(org.did);
    await p.goto(
      `${CHALK_ORIGIN}/g/${did}/explorer/${NS}.records/${path.replace("{repo}", did)}`,
    );
    const rows = p.locator("tbody tr");
    const error = p.getByTestId("error-note");
    const empty = p.getByText(/^(This repo has no|No) records in /);
    await expect(rows.or(error).or(empty).first()).toBeVisible({
      timeout: 15_000,
    });
    await expect(error).toHaveCount(0);
    return rows;
  }

  // What each space holds: one collection, for good.
  const holds = new Map<string, string>();
  interface Shown {
    id: string;
    Name: string;
    // A decimal is text in Habitat's records.
    Amount?: string;
  }
  // records is every copy of an object's records that the member can read.
  async function records(who: Actor, object: string): Promise<Shown[]> {
    const out: Shown[] = [];
    for (const skey of await readableSpaces(who)) {
      if (!holds.has(skey)) {
        const rows = await open(who.page, `${skey}/{repo}`);
        if ((await rows.count()) === 0) continue;
        holds.set(skey, await rows.first().getByRole("link").innerText());
      }
      if (holds.get(skey) !== `${NS}.${object}`) continue;
      const rows = await open(who.page, `${skey}/{repo}/${NS}.${object}`);
      for (const row of await rows.all()) {
        const [id, json] = await row.getByRole("cell").allTextContents();
        const { Name, Amount } = JSON.parse(json!) as Shown;
        out.push({ id: id!, Name, Amount });
      }
    }
    return out.sort((a, b) => a.id.localeCompare(b.id));
  }
  // expectRecords waits until the member reads exactly these, each once.
  async function expectRecords(who: Actor, object: string, expected: Shown[]) {
    await expect(async () => {
      expect(await records(who, object)).toEqual(expected);
    }).toPass({ timeout: 120_000, intervals: [1_000, 2_000, 3_000] });
  }

  const section = (who: Actor) => who.page.getByTestId("salesforce-connector");
  const orgs = section(olive).getByTestId("salesforce-org");
  const objects = section(olive).getByTestId("salesforce-objects");
  const opportunities = objects.getByRole("checkbox", {
    name: "Opportunity",
    exact: true,
  });
  const dialog = olive.page.getByTestId("salesforce-confirm");

  // accountRow is one of the member's connections on the page.
  const accountRow = (who: Actor, email: string) =>
    section(who)
      .locator("div")
      .filter({
        has: who.page
          .getByTestId("salesforce-account")
          .getByText(email, { exact: true }),
      })
      .last();

  // connect follows "Connect Salesforce" to pear's connection page and back.
  // Pear signs the member in first when its session doesn't know them.
  async function connect(who: Actor, email: string) {
    const p = who.page;
    await salesforce("/admin/next-user", { email });
    await who.app.openGroup(org.did, "connectors");
    await section(who).getByTestId("salesforce-connect").click();
    await p.waitForURL(`${PEAR_ORIGIN}/**`);
    const signIn = p.getByRole("heading", { name: "Sign in to Habitat" });
    const connectPage = p.getByRole("heading", {
      name: /^Connect Salesforce to /,
    });
    await expect(signIn.or(connectPage).first()).toBeVisible();
    if (await signIn.isVisible()) {
      await p.getByLabel("Handle").fill(who.account.handle);
      await p.getByRole("button", { name: "Continue" }).click();
      await who.app.pdsSignIn(who.account);
      await expect(connectPage).toBeVisible({ timeout: 30_000 });
    }
    await expect(
      p.getByLabel(/connectors read with this account/),
    ).toBeChecked();
    await p.getByRole("button", { name: "Continue to Salesforce" }).click();
    await p.waitForURL(/\/connectors(\?.*)?$/, { timeout: 30_000 });
    await expect(
      accountRow(who, email).getByTestId("salesforce-shared"),
    ).toBeChecked({ timeout: 15_000 });
    // Pear's page is sent on to Salesforce with a 409, as Inertia has it.
    await who.app.forgetErrors();
  }

  // runCron does what Cloudflare does every five minutes, and the test bed
  // never: it starts a tick. olive's page must be on the app.
  async function runCron() {
    const status = await olive.page.evaluate(
      async (cron) =>
        (await fetch(`/cdn-cgi/handler/scheduled?${cron}`)).status,
      new URLSearchParams({ cron: POLL_CRON }).toString(),
    );
    expect(status).toBe(200);
  }

  // expectOrg runs the cron until olive's page offers the Salesforce org with
  // so many members.
  async function expectOrg(name: string, members: string) {
    await olive.app.openGroup(org.did, "connectors");
    await expect(async () => {
      await runCron();
      await olive.page.reload();
      await expect(
        orgs.getByRole("listitem").filter({ hasText: name }),
      ).toContainText(members, { timeout: 5_000 });
    }).toPass({ timeout: 90_000, intervals: [1_000, 2_000, 3_000] });
  }

  // expectCancel cancels the open dialog, and expects that nothing was sent
  // since it was asked for by `ask`.
  async function expectCancel(ask: () => Promise<void>, title: string) {
    const sent: string[] = [];
    const listen = (r: { method(): string; url(): string }) => {
      if (r.method() !== "GET") sent.push(`${r.method()} ${r.url()}`);
    };
    olive.page.on("request", listen);
    await ask();
    await expect(dialog.getByRole("heading")).toHaveText(title);
    await dialog.getByRole("button", { name: "Cancel" }).click();
    await expect(dialog).toHaveCount(0);
    // Requests are told of in order: anything Cancel sent comes before this.
    const later = olive.page.waitForRequest(/\/drizzle\.svg\?later$/);
    await olive.page.evaluate(() => fetch("/drizzle.svg?later"));
    await later;
    olive.page.off("request", listen);
    expect(sent).toEqual([]);
  }

  await test.step("olive invites dave, who joins", async () => {
    await olive.app.openGroup(org.did, "members");
    await olive.app.invite(dave.account.handle);
    await expectInvite(dave.page, org.name);
    await dave.page.getByRole("button", { name: "Accept" }).click();
    await dave.page.waitForURL(/\/g\/[^/]+\/?$/);
  });

  await test.step("olive authorizes the connectors; Salesforce runs on members' accounts", async () => {
    await olive.app.openGroup(org.did, "connectors");
    await olive.app.authorizeConnectors(olive.account, async ({ provider }) => {
      await expect(provider("Salesforce")).toContainText(
        "Members' own accounts, as each member shares theirs",
      );
    });
    await expect(section(olive).getByTestId("salesforce-status")).toHaveText(
      "Running",
      { timeout: 15_000 },
    );
  });

  await test.step("olive and dave connect their Salesforce at pear", async () => {
    await connect(olive, emails.olive);
    await connect(dave, emails.dave);
  });

  await test.step("olive picks the org, and leaves the usual objects", async () => {
    await expectOrg("Fake Org", "2 members");
    await orgs.getByRole("radio", { name: /^Fake Org/ }).check();
    // The first one takes nothing away, so nothing is asked.
    await orgs
      .getByRole("button", { name: "Mirror this organization" })
      .click();
    await expect(opportunities).toBeChecked({ timeout: 30_000 });
    await expect(orgs.getByTestId("salesforce-defaults-refused")).toHaveCount(
      0,
    );
    await olive.app.expectClean();
  });

  const X = { id: x, Name: "Deal X", Amount: "1200" };
  const Y = { id: y, Name: "Deal Y", Amount: "3400" };
  const Acme = { id: acme, Name: "Acme" };

  await test.step("olive reads both deals with their amounts", async () => {
    await expectRecords(olive, "opportunity", [X, Y]);
  });

  await test.step("dave reads one copy of one deal, without its amount", async () => {
    await expectRecords(dave, "opportunity", [{ id: x, Name: "Deal X" }]);
    await expectRecords(dave, "account", [Acme]);
    await dave.app.openGroup(org.did, "connectors");
    await expect(section(dave).getByTestId("salesforce-own")).toHaveAttribute(
      "data-state",
      "reading",
    );
  });

  await test.step("dave is given the other deal, which is edited: they read it as it is now", async () => {
    await salesforce("/admin/share", { id: y, email: emails.dave });
    await salesforce("/admin/edit", { id: y, fields: { Name: "Deal Y won" } });
    await olive.app.openGroup(org.did, "connectors");
    await section(olive).getByRole("button", { name: "Sync now" }).click();
    await expect(
      olive.page.getByText("Syncing", { exact: true }),
    ).toBeVisible();
    // Who reads an edit is asked once it is ten seconds old, as Salesforce's
    // stamps are whole seconds. That is the next cron's work, not this sync's.
    await expect(async () => {
      await runCron();
      expect(await records(dave, "opportunity")).toEqual([
        { id: x, Name: "Deal X" },
        { id: y, Name: "Deal Y won" },
      ]);
    }).toPass({ timeout: 120_000, intervals: [1_000, 2_000, 3_000] });
    await expectRecords(olive, "opportunity", [
      X,
      { ...Y, Name: "Deal Y won" },
    ]);
  });

  await test.step("dave stops sharing: they read nothing, olive still both", async () => {
    await dave.app.openGroup(org.did, "connectors");
    // Not uncheck(): the box changes only once pear has answered.
    await accountRow(dave, emails.dave)
      .getByTestId("salesforce-shared")
      .click();
    await expect(dave.page.getByText("Stopped sharing")).toBeVisible();
    await expect(async () => {
      expect(await readableSpaces(dave)).toEqual([]);
    }).toPass({ timeout: 90_000, intervals: [1_000, 2_000, 3_000] });
    await expectRecords(olive, "opportunity", [
      X,
      { ...Y, Name: "Deal Y won" },
    ]);
    await expectRecords(olive, "account", [Acme]);
  });

  const save = () =>
    objects.getByRole("button", { name: "Save objects" }).click();

  await test.step("olive stops mirroring opportunities, and only once they confirm", async () => {
    await olive.app.openGroup(org.did, "connectors");
    await opportunities.uncheck();
    await expectCancel(save, "Stop mirroring Opportunity?");
    // Still to be saved, and saved as it was.
    await expect(opportunities).not.toBeChecked();
    await olive.page.reload();
    await expect(opportunities).toBeChecked();

    await opportunities.uncheck();
    await save();
    await expect(dialog).toContainText("All records of Opportunity");
    await dialog.getByRole("button", { name: "Remove and save" }).click();
    await expect(objects.getByTestId("salesforce-takes")).toBeVisible({
      timeout: 30_000,
    });
    await expectRecords(olive, "opportunity", []);
    await expectRecords(olive, "account", [Acme]);
  });

  await test.step("dave connects another company's Salesforce", async () => {
    await connect(dave, emails.other);
    // From reading a space that was just removed, say.
    await olive.app.forgetErrors();
    await expectOrg(otherName, "1 member");
  });

  await test.step("olive mirrors that org instead, and only once they confirm", async () => {
    // What the page says of the last choice is not to be said of another org.
    const tasks = objects.getByRole("checkbox", { name: "Task", exact: true });
    await tasks.uncheck();
    await save();
    await dialog.getByRole("button", { name: "Remove and save" }).click();
    await expect(objects.getByTestId("salesforce-takes")).toBeVisible({
      timeout: 30_000,
    });
    await objects.getByLabel("Search objects").fill("acc");
    await expect(opportunities).toHaveCount(0);

    const picked = orgs.getByRole("radio", { name: new RegExp(otherName) });
    await picked.check();
    const mirror = () =>
      orgs.getByRole("button", { name: "Mirror this organization" }).click();
    await expectCancel(mirror, `Mirror ${otherName} instead?`);
    await expect(objects.getByTestId("salesforce-takes")).toBeVisible();

    await mirror();
    await expect(dialog).toContainText("All records of Fake Org");
    await dialog.getByRole("button", { name: "Remove and mirror" }).click();
    // The usual objects again.
    await expect(opportunities).toBeChecked({ timeout: 30_000 });
    await expect(objects.getByLabel("Search objects")).toHaveValue("");
    await expect(objects.getByTestId("salesforce-takes")).toHaveCount(0);
    await olive.app.expectClean();

    await expectRecords(dave, "account", [{ id: globex, Name: "Globex" }]);
    await expect(async () => {
      expect(await readableSpaces(olive)).toEqual([]);
    }).toPass({ timeout: 90_000, intervals: [1_000, 2_000, 3_000] });
  });
});
