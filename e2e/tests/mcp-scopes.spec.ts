import { test, expect } from "../harness/fixtures";
import {
  authorizeMcpClient,
  connectWithToken,
  pearFetch,
  type McpSession,
} from "../harness/mcpClient";
import { PEAR_ORIGIN } from "../harness/pear";

// What an MCP client is granted at consent: the apps (connected MCP servers)
// and, per app, the tools, resources and prompts a member picks. Each test
// authorizes a fresh client with a different consent and checks what the
// token can list and call.
test.describe("MCP scopes", () => {
  test.describe.configure({ mode: "serial" });

  const HABITAT_TOOLS = [
    "call_tool",
    "create_memory",
    "get_blob",
    "get_context",
    "get_record",
  ];
  let org: string;
  let picked: McpSession;

  test.beforeAll(async ({ accounts }) => {
    test.setTimeout(120_000);
    const judy = await accounts.as("judy");
    await judy.app.createGroup("Scopes", judy.account);
    org = judy.app.groupDid();
    await judy.app.addMcpServer(org, {
      name: "mock",
      url: "http://mock-mcp:8080/mcp",
    });
  });

  test("picked tools are the only tools listed and callable", async ({
    accounts,
  }) => {
    const { page, account } = await accounts.as("judy");
    const client = await authorizeMcpClient({
      page,
      account,
      org,
      consent: async (p) => {
        await p.getByRole("radio", { name: "Choose apps" }).check();
        const mock = p.getByRole("group", { name: "mock" });
        await mock.getByRole("checkbox", { name: "Allow mock" }).check();
        await mock.getByRole("radio", { name: "Choose tools" }).check();
        await mock.getByRole("checkbox", { name: "echo" }).check();
        await mock.getByRole("checkbox", { name: "Resources" }).uncheck();
        await p.getByRole("button", { name: "Authorize" }).click();
      },
    });
    picked = client;

    const names = (await client.listTools()).tools.map((t) => t.name);
    expect(names).toContain("mock:echo");
    expect(names).not.toContain("mock:add");
    expect(names).not.toContain("mock:delete_everything");
    expect(
      await client.callTool({ name: "mock:echo", arguments: { text: "hi" } }),
    ).toMatchObject({ content: [{ type: "text", text: "hi" }] });
    await expect(
      client.callTool({ name: "mock:add", arguments: { a: 1, b: 2 } }),
    ).rejects.toThrow(/unknown tool|not found/i);
    const viaCallTool = await client.callTool({
      name: "call_tool",
      arguments: { name: "mock:add", arguments: { a: 1, b: 2 } },
    });
    expect(viaCallTool.isError).toBe(true);
    expect(
      (await client.listResources()).resources.map((r) => r.uri),
    ).not.toContainEqual(expect.stringContaining("readme"));
    expect((await client.listPrompts()).prompts.map((p) => p.name)).toContain(
      "mock:greet",
    );
  });

  test("all apps grants every tool, resource and prompt", async ({
    accounts,
  }) => {
    const { page, account } = await accounts.as("judy");
    const client = await authorizeMcpClient({
      page,
      account,
      org,
      // judy signed in earlier in this browser, so her pear session takes
      // her straight to consent, with no handle prompt or PDS sign-in.
      expectSession: true,
      consent: async (p) => {
        await p.getByRole("button", { name: "Authorize" }).click();
      },
    });

    const names = (await client.listTools()).tools.map((t) => t.name);
    expect(names).toEqual(
      expect.arrayContaining([
        "mock:echo",
        "mock:add",
        "mock:delete_everything",
      ]),
    );
    expect(
      await client.callTool({ name: "mock:add", arguments: { a: 1, b: 2 } }),
    ).toMatchObject({ content: [{ type: "text", text: "3" }] });
    expect(
      (await client.listResources()).resources.map((r) => r.uri),
    ).toContainEqual(expect.stringContaining("readme"));
    expect((await client.listPrompts()).prompts.map((p) => p.name)).toContain(
      "mock:greet",
    );
  });

  test("no apps grants Habitat's own tools only", async ({ accounts }) => {
    const { page, account } = await accounts.as("judy");
    const client = await authorizeMcpClient({
      page,
      account,
      org,
      consent: async (p) => {
        await p.getByRole("radio", { name: "Choose apps" }).check();
        await p.getByRole("button", { name: "Authorize" }).click();
      },
    });

    const names = (await client.listTools()).tools.map((t) => t.name);
    expect([...names].sort()).toEqual(HABITAT_TOOLS);
  });

  test("a token for one org is refused at another org's endpoint", async ({
    createOrg,
  }) => {
    const other = await createOrg();
    await expect(
      connectWithToken(`${PEAR_ORIGIN}/mcp/${other.did}`, picked.accessToken()),
    ).rejects.toThrow(/401|unauthorized/i);
  });

  test("an MCP token is refused on XRPC", async () => {
    const res = await pearFetch(
      `${PEAR_ORIGIN}/xrpc/network.habitat.mcp.listServers?${new URLSearchParams({ org })}`,
      { headers: { authorization: `Bearer ${picked.accessToken()}` } },
    );
    expect(res.status).toBe(401);
  });
});
