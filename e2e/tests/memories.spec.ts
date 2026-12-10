import { test, expect } from "../harness/fixtures";
import { authorizeMcpClient, type ElicitHandler } from "../harness/mcpClient";
import { PEAR_ORIGIN } from "../harness/pear";
import { PDS_ACCOUNTS } from "../harness/pds";

test.skip(
  !process.env.E2E_APP || !process.env.E2E_PDS_ACCOUNTS,
  "needs the compose test bed (serves the app and the PDS)",
);

// A memory saved over MCP and shared with specific people, from the
// assistant's call to the app's Memories page:
//
//   nora  creates the group, and saves the memory through an MCP client that
//         asks her (elicitation) who can see it: specific people, picked on
//         pear's share page in her browser
//   omar  is picked, and sees the memory in the app
//   pia   is a member too, but not picked, and doesn't
//
// The tests build on one another (serial) and share the group and memory.
test.describe.configure({ mode: "serial", timeout: 120_000 });
test.use({ actionTimeout: 15_000 });

test.afterEach(async ({ accounts }) => {
  if (test.info().status !== test.info().expectedStatus)
    await accounts.attachScreenshots();
});

const suffix = Date.now().toString(36);
const group = { did: "", name: `E2E Memories ${suffix}`, handle: `m${suffix}` };
const memory = {
  title: `E2E memory ${suffix}`,
  content: `The e2e launch code is ${suffix}.`,
};

// The app indexes a memory from the group's stream, and its Memories page
// polls every 10s.
const INDEXED = { timeout: 90_000 };

const SAVED = "Saved. You can close this tab and return to your assistant.";

test("nora creates a group with omar and pia in it", async ({ accounts }) => {
  // Each invitee has signed in once, which gives them the inbox groups
  // invite into.
  const omar = await accounts.as("omar");
  const pia = await accounts.as("pia");
  const nora = await accounts.as("nora");
  await nora.app.createGroup(group.name, nora.account, group.handle);
  group.did = nora.app.groupDid();

  await nora.app.openGroup(group.did, "members");
  await nora.app.invite(PDS_ACCOUNTS.omar.handle);
  await nora.app.invite(PDS_ACCOUNTS.pia.handle);
  for (const member of [omar, pia]) {
    await member.app.waitForInvite(group.name);
    await member.page.getByRole("button", { name: "Accept" }).click();
    await member.page.waitForURL(/\/g\/[^/]+\/?$/);
    expect(member.app.groupDid()).toBe(group.did);
    await member.app.expectClean();
  }

  await nora.app.openGroup(group.did, "members");
  await expect(nora.page.getByText(/^3 (members? )?in /)).toBeVisible({
    timeout: 15_000,
  });
  await nora.app.expectClean();
});

test("nora saves a memory over MCP and shares it with omar on the share page", async ({
  accounts,
}) => {
  test.setTimeout(240_000);
  const nora = await accounts.as("nora");
  const omar = PDS_ACCOUNTS.omar.handle;
  const { page } = nora;

  // What the client was asked, in order. An assertion that fails in the
  // handler is sent back to pear as an error, so it is kept here and thrown
  // in place of the tool call's own failure.
  const asked: string[] = [];
  let failure: unknown;
  const elicit: ElicitHandler = async (params) => {
    try {
      if (params.mode === "url") {
        asked.push("url");
        expect(params.url).toMatch(
          new RegExp(`^${escapeRegExp(`${PEAR_ORIGIN}/ui/memory/share?id=`)}`),
        );
        // nora's browser holds her pear session from authorizing the client.
        // pear learns of new members from the group's stream, so the page is
        // reloaded until omar is one it offers.
        await expect(async () => {
          await page.goto(params.url);
          await expect(page.getByText(memory.title)).toBeVisible({
            timeout: 5_000,
          });
          await expect(
            page.getByRole("radio", { name: "Specific people" }),
          ).toBeChecked();
          await page.getByLabel("Search people").fill(omar);
          await expect(page.getByRole("button", { name: omar })).toBeVisible({
            timeout: 2_000,
          });
        }).toPass({ timeout: 60_000, intervals: [3_000] });
        await page.getByRole("button", { name: omar }).click();
        await expect(
          page.getByRole("button", { name: /^Remove / }),
        ).toHaveCount(1);
        await page.getByRole("button", { name: "Save memory" }).click();
        await expect(page.getByText(SAVED)).toBeVisible();
        return { action: "accept" };
      }
      asked.push("form");
      expect(params.requestedSchema.properties.audience).toMatchObject({
        oneOf: [
          {
            const: "everyone",
            title: expect.stringMatching(/^Everyone in /),
          },
          { const: "private", title: "Private" },
          { const: "specific", title: "Specific people…" },
        ],
      });
      return { action: "accept", content: { audience: "specific" } };
    } catch (e) {
      failure ??= e;
      throw e;
    }
  };

  const client = await authorizeMcpClient({
    page,
    account: nora.account,
    org: group.did,
    elicit,
    consent: async (p) => {
      await p.getByRole("button", { name: "Authorize" }).click();
    },
  });

  // create_memory waits on the share page within the call; the default
  // request timeout (60s) is too short for the browser's part.
  const result = await client
    .callTool(
      {
        name: "create_memory",
        arguments: { title: memory.title, content: memory.content },
      },
      { timeout: 180_000 },
    )
    .catch((e: unknown) => {
      throw failure ?? e;
    });
  if (failure) throw failure;
  expect(asked).toEqual(["form", "url"]);
  expect(result.isError, JSON.stringify(result.content)).toBeFalsy();
  const out = result.structuredContent as { saved?: boolean; uri?: string };
  expect(out.saved).toBe(true);
  const space = `at:space/${group.did}/network.habitat.memory.space/`;
  expect(out.uri, `the memory's URI is in a space of its own`).toMatch(
    new RegExp(`^${escapeRegExp(space)}`),
  );
  await client.close();
  // pear's consent and share pages are not what the app's checks are about.
  // The share page never goes network-idle, so go back to the app first.
  await nora.app.openGroup(group.did, "memories");
  await nora.app.forgetErrors();
});

test("omar, who was picked, sees the memory in the app", async ({
  accounts,
}) => {
  const omar = await accounts.as("omar");
  await omar.app.openGroup(group.did, "");
  await omar.page.getByRole("link", { name: "Memories", exact: true }).click();
  await omar.page.waitForURL(/\/memories/);
  await expect(
    omar.page.getByRole("heading", { level: 1, name: "Memories" }),
  ).toBeVisible();

  const row = omar.page.getByRole("button", { name: memory.title });
  await expect(row).toBeVisible(INDEXED);
  await expect(row).toContainText("2 people");
  await expect(row).toContainText(memory.content);
  await omar.app.expectClean();
});

test("pia, a member who wasn't picked, doesn't see it", async ({
  accounts,
}) => {
  // omar has seen the memory, so the app has indexed it.
  const pia = await accounts.as("pia");
  await pia.app.openGroup(group.did, "memories");
  await expect(
    pia.page.getByRole("heading", { level: 1, name: "Memories" }),
  ).toBeVisible();
  await expect(pia.page.getByText(memory.title)).toHaveCount(0);
  await pia.app.expectClean();
});

test("nora, its creator, sees it too", async ({ accounts }) => {
  const nora = await accounts.as("nora");
  await nora.app.openGroup(group.did, "memories");
  const row = nora.page.getByRole("button", { name: memory.title });
  await expect(row).toBeVisible(INDEXED);
  await expect(row).toContainText("2 people");
  await nora.app.expectClean();
});

function escapeRegExp(s: string) {
  return s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}
