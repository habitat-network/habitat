import { test, expect } from "../harness/fixtures";
import { CHALK_ORIGIN } from "../harness/pear";
import { storageStateFor } from "../harness/state";

const fakeSource = process.env.E2E_FAKE_SOURCE_ADDRESS;

test.skip(
  !process.env.E2E_APP || !process.env.E2E_PDS_ACCOUNTS || !fakeSource,
  "needs the compose test bed (serves the app, the PDS and the fake source)",
);

// An admin adds the reference connector in the Habitat app, which mirrors
// the fake chat source (compose.yaml `fake-source`) into the group:
//
// - the source's API key and webhook secret go to pear's credential store,
//   and the app (the connector's host) is granted the connection, so every
//   source request goes through pear's proxy;
// - the first crawl writes each channel as a space owned by the group, its
//   messages as records shaped like the source's API response;
// - linking a source user to a member gives that member the channels the
//   source lets the user read, from the readers the crawl staged;
// - a message posted afterwards arrives by signed webhook.
//
// olive is the shared org's admin, signed in by the setup projects.
test.use({ storageState: storageStateFor("olive") });

const SPACE_TYPE = "network.habitat.connector.reference.channel";
const MESSAGE = "network.habitat.connector.reference.message";
const WEBHOOK_SECRET = "e2e-webhook-secret";

async function admin<T>(method: string, path: string, body?: unknown) {
  const res = await fetch(`http://${fakeSource}/admin${path}`, {
    method,
    headers: { "content-type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (!res.ok) {
    throw new Error(
      `fake source ${method} ${path}: ${res.status} ${await res.text()}`,
    );
  }
  return (await res.json()) as T;
}

test("an admin adds the reference connector and its records show up in the org", async ({
  page,
  chalk,
  org,
  pdsAccounts,
}) => {
  test.setTimeout(180_000);
  const olive = pdsAccounts.olive;

  // A workspace whose users are olive and someone who isn't in the group.
  const ws = await admin<{ workspaceId: string; token: string }>(
    "POST",
    "/workspaces",
  );
  await admin("POST", `/${ws.workspaceId}/users`, {
    id: "U1",
    email: "olive@example.com",
    name: "Olive Source",
  });
  await admin("POST", `/${ws.workspaceId}/users`, {
    id: "U2",
    email: "outsider@example.com",
    name: "Outsider",
  });
  const general = await admin<{ id: string }>(
    "POST",
    `/${ws.workspaceId}/channels`,
    {
      name: "general",
      private: false,
      members: ["U1", "U2"],
    },
  );
  const secret = await admin<{ id: string }>(
    "POST",
    `/${ws.workspaceId}/channels`,
    {
      name: "secret",
      private: true,
      members: ["U1"],
    },
  );
  const hidden = await admin<{ id: string }>(
    "POST",
    `/${ws.workspaceId}/channels`,
    {
      name: "hidden",
      private: true,
      members: ["U2"],
    },
  );
  await admin("POST", `/${ws.workspaceId}/messages`, {
    channelId: general.id,
    authorId: "U1",
    text: "hello from the source",
  });
  const secretMessage = await admin<{ id: string }>(
    "POST",
    `/${ws.workspaceId}/messages`,
    {
      channelId: secret.id,
      authorId: "U1",
      text: "only for members of secret",
    },
  );
  await admin("POST", `/${ws.workspaceId}/messages`, {
    channelId: hidden.id,
    authorId: "U2",
    text: "olive never reads this",
  });

  const recordsUrl = (channel: string) =>
    `${CHALK_ORIGIN}/g/${encodeURIComponent(org.did)}/explorer/${SPACE_TYPE}/${channel}/${encodeURIComponent(org.did)}/${MESSAGE}`;

  // Opens a channel's records as olive until text shows (the queues run
  // in the background).
  async function expectRecord(channel: string, text: string) {
    await expect(async () => {
      await page.goto(recordsUrl(channel));
      await expect(page.getByText(text)).toBeVisible({ timeout: 3_000 });
    }).toPass({ timeout: 60_000, intervals: [1_000, 2_000, 3_000] });
  }

  await test.step("add the connector with the source's credentials", async () => {
    await chalk.openGroup(org.did, "connectors");
    await expect(
      page.getByRole("heading", { level: 1, name: "Connectors" }),
    ).toBeVisible();
    await expect(page.getByTestId("connector-status")).toHaveText("Not added");
    const section = page.getByTestId("reference-connector");
    await section.getByLabel("Source host").fill("fakechat.habitat-e2e.dev");
    await section.getByLabel("API key").fill(ws.token);
    await section.getByLabel("Webhook secret").fill(WEBHOOK_SECRET);
    await section.getByRole("button", { name: "Add connector" }).click();
    await expect(page.getByTestId("connector-status")).toHaveText("Added", {
      timeout: 15_000,
    });
    // The app lists the source's users through pear's proxy.
    await expect(
      section.getByRole("cell", { name: "Olive Source", exact: true }),
    ).toBeVisible();
    await expect(
      section.getByRole("cell", { name: "Outsider", exact: true }),
    ).toBeVisible();
    await chalk.expectClean();
  });

  await test.step("the source sends its webhooks to the app", async () => {
    const url = await page.getByTestId("connector-webhook-url").textContent();
    expect(url).toBe(`${CHALK_ORIGIN}/connectors/reference/webhook/${org.did}`);
    await admin("PUT", `/${ws.workspaceId}/webhook`, {
      url,
      secret: WEBHOOK_SECRET,
    });
  });

  await test.step("link olive's source account to olive", async () => {
    const section = page.getByTestId("reference-connector");
    await section
      .getByLabel("Member for Olive Source")
      .selectOption({ label: olive.handle });
    await section.getByRole("button", { name: "Save links" }).click();
    await expect(page.getByText("Links saved")).toBeVisible();
  });

  await test.step("olive reads the channels the source lets her read", async () => {
    await expectRecord(general.id, "hello from the source");
    await expectRecord(secret.id, "only for members of secret");
    // The record is the source's message as its API gives it.
    await page.goto(`${recordsUrl(secret.id)}/${secretMessage.id}`);
    await expect(page.getByText(/"authorId":\s*"U1"/)).toBeVisible();
  });

  await test.step("a channel olive's source account can't read stays closed", async () => {
    await page.goto(recordsUrl(hidden.id));
    await page.waitForLoadState("networkidle");
    await expect(page.getByText("olive never reads this")).toHaveCount(0);
  });

  await test.step("a message posted now arrives by webhook", async () => {
    await admin("POST", `/${ws.workspaceId}/messages`, {
      channelId: general.id,
      authorId: "U2",
      text: "posted after the crawl",
    });
    await expectRecord(general.id, "posted after the crawl");
  });
});
