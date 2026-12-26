import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRouteWithContext,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import { SidebarProvider, toast } from "internal/components/ui";
import { StrictMode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Route } from "@/routes/_member/g.$org/mcp.$serverId";
import type { McpServerView } from "@/server/fns/mcp";

// The MCP server page: a provider's server is connected on pear's connection
// page, and the page reads pear's answer off the URL it is sent back to.

const fns = vi.hoisted(() => ({
  listMcpServers: vi.fn(),
  listMcpTools: vi.fn(),
  getOrgMcpUrl: vi.fn(),
  getPearLink: vi.fn(),
  connectMcpServer: vi.fn(),
  disconnectMcpServer: vi.fn(),
  removeMcpServer: vi.fn(),
  getGroup: vi.fn(),
  // The rest of the groups module, which the query options name.
  getGroupMemberCount: vi.fn(),
  getMyGroupProfile: vi.fn(),
  hasGroupContent: vi.fn(),
  listMyGroups: vi.fn(),
  listMyInvites: vi.fn(),
}));

vi.mock("@/server/fns/mcp", () => fns);
vi.mock("@/server/fns/groups", () => fns);

const ORG = "did:web:org.example";
const MEMBER = "did:plc:alice";
const PEAR = "https://pear.example";
const CLIENT_ID = "https://app.example/oauth/client-metadata.json";

const slack: McpServerView = {
  server: {
    id: "slack",
    name: "slack",
    authType: "oauth",
    provider: "slack.com",
  },
  connected: false,
};
const github: McpServerView = {
  server: {
    id: "github",
    name: "github",
    authType: "token",
    provider: "github.com",
  },
  connected: false,
};
const customToken: McpServerView = {
  server: { id: "tracker", name: "tracker", authType: "token" },
  connected: false,
};
const customOAuth: McpServerView = {
  server: { id: "linear", name: "linear", authType: "oauth" },
  connected: false,
};

// renderPage shows the page of one server, at its URL with search on the end.
async function renderPage(server: McpServerView, search = "") {
  fns.listMcpServers.mockResolvedValue([server]);
  const queryClient = new QueryClient({
    defaultOptions: { queries: { staleTime: 60_000, retry: false } },
  });
  const root = createRootRouteWithContext<{ queryClient: QueryClient }>()();
  const member = createRoute({
    getParentRoute: () => root,
    id: "_member",
    beforeLoad: () => ({ member: { did: MEMBER, handle: "alice.example" } }),
  });
  // As routeTree.gen.ts places it.
  const page = Route.update({
    id: "/g/$org/mcp/$serverId",
    path: "/g/$org/mcp/$serverId",
    getParentRoute: () => member,
  } as never);
  const path = `/g/${ORG}/mcp/${server.server.id}`;
  const history = createMemoryHistory({ initialEntries: [path + search] });
  const router = createRouter({
    routeTree: root.addChildren([member.addChildren([page])]),
    history,
    context: { queryClient },
  });
  render(
    <StrictMode>
      <QueryClientProvider client={queryClient}>
        {/* The page header has the sidebar's toggle. */}
        <SidebarProvider>
          <RouterProvider router={router as never} />
        </SidebarProvider>
      </QueryClientProvider>
    </StrictMode>,
  );
  await screen.findByText("Your connection");
  return { history };
}

const linkParams = (name: string) => {
  const href = screen.getByRole("link", { name }).getAttribute("href") ?? "";
  expect(href.startsWith(`${PEAR}/ui/connections/connect?`)).toBe(true);
  return Object.fromEntries(new URL(href).searchParams);
};

beforeEach(() => {
  vi.resetAllMocks();
  // jsdom has no media queries, which the sidebar asks about.
  vi.stubGlobal("matchMedia", () => ({
    matches: false,
    addEventListener: () => {},
    removeEventListener: () => {},
  }));
  fns.getGroup.mockResolvedValue({ can: { configureMcp: false } });
  fns.getPearLink.mockResolvedValue({ serverUrl: PEAR, clientId: CLIENT_ID });
  fns.listMcpTools.mockResolvedValue({ tools: [], error: null });
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("a provider's server", () => {
  it.each([slack, github])(
    "links to pear's connection page to connect $server.id",
    async (server) => {
      await renderPage(server);

      expect(linkParams("Connect")).toEqual({
        provider: server.server.provider,
        org: ORG,
        owner: "member",
        client_id: CLIENT_ID,
        login_hint: MEMBER,
        return_to: `${window.location.origin}/g/${ORG}/mcp/${server.server.id}`,
      });
      expect(screen.queryByLabelText("Access token")).toBeNull();
      expect(screen.queryByRole("button", { name: "Connect" })).toBeNull();
      expect(screen.queryByRole("button", { name: "Save token" })).toBeNull();
    },
  );

  it("authorizes the member's connection again when it stopped working", async () => {
    await renderPage({ ...slack, connectionId: "c1" });

    expect(linkParams("Reconnect").reconnect).toBe("c1");
  });

  it("offers only disconnecting once connected", async () => {
    await renderPage({ ...slack, connected: true, connectionId: "c1" });

    expect(screen.getByRole("button", { name: "Disconnect" })).toBeTruthy();
    expect(screen.queryByRole("link", { name: /connect/i })).toBeNull();
  });
});

describe("a custom server", () => {
  it("still asks for a token", async () => {
    await renderPage(customToken);

    expect(screen.getByLabelText("Access token")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Save token" })).toBeTruthy();
    expect(screen.queryByRole("link", { name: "Connect" })).toBeNull();
  });

  it("still starts sign-in from the page", async () => {
    await renderPage(customOAuth);

    expect(screen.getByRole("button", { name: "Connect" })).toBeTruthy();
    expect(screen.queryByRole("link", { name: "Connect" })).toBeNull();
  });
});

describe("coming back from pear", () => {
  it("refetches the servers and cleans the URL after connecting", async () => {
    const add = vi.spyOn(toast, "add");
    const { history } = await renderPage(
      slack,
      "?connection=c1&provider=slack.com&other=kept",
    );

    await waitFor(() => expect(history.location.search).toBe("?other=kept"));
    await waitFor(() => expect(fns.listMcpServers).toHaveBeenCalledTimes(2));
    expect(history.length).toBe(1);
    expect(add).not.toHaveBeenCalled();
    expect(linkParams("Connect").return_to).not.toContain("?");
  });

  it.each([
    ["denied", "The connection was refused."],
    ["expired", "That sign-in expired. Try connecting again."],
    ["failed", "Something went wrong. Try connecting again."],
    ["<b>nonsense</b>", "Something went wrong. Try connecting again."],
  ])("says once why it failed: %s", async (error, description) => {
    const add = vi.spyOn(toast, "add");
    const { history } = await renderPage(
      slack,
      `?error=${encodeURIComponent(error)}&provider=slack.com`,
    );

    await waitFor(() => expect(history.location.search).toBe(""));
    expect(add.mock.calls).toEqual([
      [{ type: "error", title: "Couldn't connect Slack", description }],
    ]);
  });

  it("says nothing when the member cancelled", async () => {
    const add = vi.spyOn(toast, "add");
    const { history } = await renderPage(slack, "?error=cancelled");

    await waitFor(() => expect(history.location.search).toBe(""));
    expect(add).not.toHaveBeenCalled();
    expect(fns.listMcpServers).toHaveBeenCalledTimes(1);
  });
});
