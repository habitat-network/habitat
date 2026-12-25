import { test, expect } from "../harness/fixtures";
import { appGroupSession } from "../harness/oauth";
import { CHALK_ORIGIN } from "../harness/pear";

const fakeSource = process.env.E2E_FAKE_SOURCE_ADDRESS;

test.skip(
  !process.env.E2E_APP || !process.env.E2E_PDS_ACCOUNTS || !fakeSource,
  "needs the compose test bed (serves the app, the PDS and the fake source)",
);

// An admin sets up the reference connector in the Habitat app, which
// mirrors the fake chat source (compose.yaml `fake-source`) into the group:
//
// - the connector is an OAuth client of its own, and setting it up signs it
//   in as the group; on pear's consent page the admin connects the source,
//   whose API key and webhook secret go to pear's credential store, so every
//   source request goes through pear's proxy with the connector's session;
// - the first crawl writes each channel as a space owned by the group, its
//   messages as records shaped like the source's API response;
// - linking a source user to a member gives that member the channels the
//   source lets the user read, from the readers the crawl staged;
// - a message posted afterwards arrives by signed webhook, also once another
//   connector was set up;
// - the app's own session for the group may not use the source.
//
// The group is the test's own, created by olive.

const SPACE_TYPE = "network.habitat.connector.reference.channel";
const MESSAGE = "network.habitat.connector.reference.message";
const WEBHOOK_SECRET = "e2e-webhook-secret";
const PROXY = "network.habitat.credential.proxy";

// Every connector the test bed's app runs (APP_CONNECTORS in compose.yaml).
const CONNECTORS = [
  "Slack",
  "GitHub",
  "Google Drive",
  "Notion",
  "Gong",
  "Salesforce",
  "Reference chat",
];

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

test("an admin connects the reference chat and its records show up in the org", async ({
  accounts,
  createOrg,
  api,
}) => {
  test.setTimeout(240_000);
  const { page, app: chalk, account: olive } = await accounts.as("olive");
  const org = await createOrg();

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

  await test.step("set the connector up and connect the source at consent", async () => {
    await chalk.openGroup(org.did, "connectors");
    await expect(
      page.getByRole("heading", { level: 1, name: "Connectors" }),
    ).toBeVisible();
    for (const name of CONNECTORS) {
      await expect(chalk.connector(name)).toContainText("Not set up");
      await expect(chalk.connectorButton(name)).toHaveText(`Set up ${name}`);
    }
    // Authorizing without connecting the source: nothing runs, and the page
    // says why. Members may share a Fake chat of their own, so pear grants its
    // credential all the same, and the connector has a session.
    await chalk.openConnectorConsent("Reference chat", olive);
    await chalk.authorizeConnector();
    await expect(page.getByTestId("connector-reference-problem")).toContainText(
      "it has no connection",
    );
    await expect(page.getByTestId("connector-reference-status")).toHaveText(
      "No connection",
    );
    // The notice is about the setup just made: a reload doesn't bring it back.
    await expect(page).not.toHaveURL(/problem=/);
    await expect(page.getByTestId("connector-reference-problem")).toBeVisible();
    await page.reload();
    await expect(page.getByTestId("connector-reference-status")).toHaveText(
      "No connection",
    );
    await expect(page.getByTestId("connector-reference-problem")).toHaveCount(
      0,
    );
    await chalk.setUpConnector("Reference chat", olive, async ({ source }) => {
      await expect(source).toContainText("Fake chat");
      await source
        .getByLabel("Source host (e.g. chat.example.com)")
        .fill("fakechat.habitat-e2e.dev");
      await source.getByLabel("API key").fill(ws.token);
      await source.getByLabel("Webhook signing secret").fill(WEBHOOK_SECRET);
      await source
        .getByRole("button", { name: "Connect", exact: true })
        .click();
      // Connected: the row names its connection instead of the form.
      await expect(source.getByLabel("API key")).toHaveCount(0);
    });
    for (const name of CONNECTORS) {
      if (name === "Reference chat") continue;
      await expect(chalk.connector(name)).toContainText("Not set up");
    }
    const section = page.getByTestId("reference-connector");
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

  await test.step("setting Slack up leaves the reference connector running", async () => {
    await chalk.openGroup(org.did, "connectors");
    await chalk.setUpConnector("Slack", olive, async ({ page, source }) => {
      const connect = source.getByRole("button", {
        name: "Connect",
        exact: true,
      });
      await connect.click();
      await expect(
        page.getByRole("heading", { name: "Connected accounts" }),
      ).toBeVisible({ timeout: 30_000 });
      await expect(connect).toHaveCount(0);
    });
    await expect(chalk.connector("Reference chat")).toContainText("Running");
    await admin("POST", `/${ws.workspaceId}/messages`, {
      channelId: general.id,
      authorId: "U2",
      text: "posted after Slack was set up",
    });
    await expectRecord(general.id, "posted after Slack was set up");
  });

  await test.step("the app's own session may not use the source", async () => {
    await chalk.openGroup(org.did, "connectors");
    const connection = await page
      .getByTestId("reference-connector")
      .getByRole("definition")
      .first()
      .textContent();
    const session = await appGroupSession(
      api,
      page,
      { group: org.did, admin: olive.did },
      async () => {
        await chalk.groupSignIn(olive);
        await page
          .getByRole("button", { name: "Authorize", exact: true })
          .click();
      },
    );
    expect(session.scope).toContain("include:network.habitat.authGroup");
    const res = await fetch(`${api.baseUrl}/xrpc/${PROXY}`, {
      method: "POST",
      headers: {
        authorization: `DPoP ${session.accessToken}`,
        "content-type": "application/json",
      },
      body: JSON.stringify({ connection, method: "GET", path: "/users" }),
    });
    expect({ status: res.status, body: await res.json() }).toMatchObject({
      status: 403,
      body: { error: "NotAuthorized" },
    });
  });
});
