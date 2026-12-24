import { test, expect } from "../harness/fixtures";
import { CHALK_ORIGIN } from "../harness/pear";

const fakeSlack = process.env.E2E_FAKE_SLACK_ADDRESS;

test.skip(
  !process.env.E2E_APP || !process.env.E2E_PDS_ACCOUNTS || !fakeSlack,
  "needs the compose test bed (serves the app, the PDS and the fake Slack)",
);

// An admin connects a Slack workspace (the fake Slack, compose.yaml
// `fake-slack`) to the group in the Habitat app:
//
// - the Slack app is Habitat's own, which pear keeps (harness/pear.ts);
// - authorizing the connectors signs the app in as the group again with
//   the connectors' credential scopes; on pear's consent page "Connect"
//   sends the browser to Slack's install page, which redirects back to
//   pear, and the workspace's bot token stays there;
// - the first crawl mirrors the channels the bot is in as group spaces and
//   their messages, thread replies and the channel itself as records
//   shaped like Slack's;
// - linking a Slack user to a member gives the member the channels Slack
//   lets that user read;
// - a message or reply posted afterwards arrives as a signed Events API
//   request.
//
// The group is the test's own, created by olive: authorizing replaces the
// group's session, which the shared org's other tests rely on.

const SPACE_TYPE = "network.habitat.connector.slack.channel";
const MESSAGE = "network.habitat.connector.slack.message";
const REPLY = "network.habitat.connector.slack.reply";
const CONVERSATION = "network.habitat.connector.slack.conversation";

async function slack<T>(method: string, path: string, body?: unknown) {
  const res = await fetch(`http://${fakeSlack}${path}`, {
    method,
    headers: { "content-type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (!res.ok) {
    throw new Error(
      `fake slack ${method} ${path}: ${res.status} ${await res.text()}`,
    );
  }
  return (await res.json()) as T;
}

test("an admin connects Slack and its channels show up in the org", async ({
  accounts,
  createOrg,
}) => {
  test.setTimeout(240_000);
  const { page, app: chalk, account: olive } = await accounts.as("olive");
  const org = await createOrg();

  // A workspace whose users are olive and someone who isn't in the group.
  const oliveUser = await slack<{ id: string }>("POST", "/admin/users", {
    name: "Olive Slack",
    email: "olive@example.com",
  });
  const outsider = await slack<{ id: string }>("POST", "/admin/users", {
    name: "Slack Outsider",
    email: "outsider@example.com",
  });
  const general = await slack<{ id: string }>("POST", "/admin/channels", {
    name: "general",
    members: [oliveUser.id, outsider.id],
  });
  const secret = await slack<{ id: string }>("POST", "/admin/channels", {
    name: "secret",
    private: true,
    members: [oliveUser.id],
  });
  const hidden = await slack<{ id: string }>("POST", "/admin/channels", {
    name: "hidden",
    private: true,
    members: [outsider.id],
  });
  const hello = await slack<{ ts: string }>("POST", "/admin/messages", {
    channel: general.id,
    user: oliveUser.id,
    text: "hello from slack",
  });
  const firstReply = await slack<{ ts: string }>("POST", "/admin/messages", {
    channel: general.id,
    user: outsider.id,
    text: "a reply in the thread",
    thread_ts: hello.ts,
  });
  const secretMessage = await slack<{ ts: string }>("POST", "/admin/messages", {
    channel: secret.id,
    user: oliveUser.id,
    text: "only for the secret channel",
  });
  await slack("POST", "/admin/messages", {
    channel: hidden.id,
    user: outsider.id,
    text: "olive never reads this slack message",
  });

  const recordsUrl = (channel: string, collection = MESSAGE) =>
    `${CHALK_ORIGIN}/g/${encodeURIComponent(org.did)}/explorer/${SPACE_TYPE}/${channel}/${encodeURIComponent(org.did)}/${collection}`;
  async function expectRecord(
    channel: string,
    text: string,
    collection = MESSAGE,
  ) {
    await expect(async () => {
      await page.goto(recordsUrl(channel, collection));
      await expect(page.getByText(text)).toBeVisible({ timeout: 3_000 });
    }).toPass({ timeout: 60_000, intervals: [1_000, 2_000, 3_000] });
  }

  const section = page.getByTestId("slack-connector");

  await test.step("Habitat's Slack app sends every workspace's events to one URL", async () => {
    await chalk.openGroup(org.did, "connectors");
    await expect(section.getByTestId("slack-status")).toHaveText("Not running");
    // Where an org's own Slack app would send the workspace's events.
    await expect(section.getByTestId("slack-request-url")).toHaveText(
      `${CHALK_ORIGIN}/connectors/slack/webhook/${org.did}`,
    );
    // The group connects through Habitat's app (the bed's pear has its
    // client), whose Request URL is the app's shared one: the app routes
    // each event by its workspace.
    await slack("PUT", "/admin/events-url", {
      url: `${CHALK_ORIGIN}/connectors/slack/webhook`,
    });

    await expect(section.getByTestId("slack-next-step")).toContainText(
      "install the Slack app",
    );
  });

  await test.step("authorize the connectors and install the app at consent", async () => {
    await chalk.authorizeConnectors(olive, async ({ page, provider }) => {
      // Slack's install page approves at once and redirects back to pear's
      // consent page, where the workspace is now a connection.
      await provider("Slack")
        .getByRole("button", { name: "Connect", exact: true })
        .click();
      await expect(
        page.getByRole("heading", { name: "Connected accounts" }),
      ).toBeVisible({ timeout: 30_000 });
      await expect(
        provider("Slack").getByRole("button", {
          name: "Connect",
          exact: true,
        }),
      ).toHaveCount(0);
    });
    await expect(section.getByTestId("slack-status")).toHaveText("Running", {
      timeout: 15_000,
    });
    await expect(section.getByTestId("slack-shared-app")).toContainText(
      "Habitat's Slack app delivers",
    );
    // The app lists the workspace's users through pear's proxy.
    await expect(
      section.getByRole("cell", { name: "Olive Slack", exact: true }),
    ).toBeVisible();
    await chalk.expectClean();
  });

  await test.step("link olive's Slack account to olive", async () => {
    await section
      .getByLabel("Member for Olive Slack")
      .selectOption({ label: olive.handle });
    await section.getByRole("button", { name: "Save links" }).click();
    await expect(page.getByText("Links saved")).toBeVisible();
  });

  await test.step("olive reads the channels Slack lets them read", async () => {
    await expectRecord(general.id, "hello from slack");
    await expectRecord(secret.id, "only for the secret channel");
    // The record is Slack's message object, keyed by its ts.
    await page.goto(`${recordsUrl(secret.id)}/${secretMessage.ts}`);
    await expect(
      page.getByText(new RegExp(`"user":\\s*"${oliveUser.id}"`)),
    ).toBeVisible();
    // Thread replies are their own records, pointing at their parent.
    await expectRecord(general.id, "a reply in the thread", REPLY);
    await page.goto(`${recordsUrl(general.id, REPLY)}/${firstReply.ts}`);
    await expect(
      page.getByText(new RegExp(`"thread_ts":\\s*"${hello.ts}"`)),
    ).toBeVisible();
    // The channel itself is a record too, as conversations.info returns it.
    await page.goto(`${recordsUrl(general.id, CONVERSATION)}/self`);
    await expect(page.getByText(/"name":\s*"general"/)).toBeVisible();
  });

  await test.step("a channel olive's Slack account can't read stays closed", async () => {
    await page.goto(recordsUrl(hidden.id));
    await page.waitForLoadState("networkidle");
    await expect(
      page.getByText("olive never reads this slack message"),
    ).toHaveCount(0);
  });

  await test.step("a message and a reply posted now arrive through the Events API", async () => {
    await slack("POST", "/admin/messages", {
      channel: general.id,
      user: outsider.id,
      text: "posted after the crawl",
    });
    await expectRecord(general.id, "posted after the crawl");
    await slack("POST", "/admin/messages", {
      channel: general.id,
      user: outsider.id,
      text: "a reply after the crawl",
      thread_ts: hello.ts,
    });
    await expectRecord(general.id, "a reply after the crawl", REPLY);
  });
});
