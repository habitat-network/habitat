import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRouteWithContext,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { SidebarProvider, toast } from "internal/components/ui";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AppSidebar } from "@/components/shell/AppSidebar";
import {
  notRead,
  SIGN_IN_AGAIN,
  STATE_UNREADABLE,
  UNREACHABLE,
} from "@/lib/connectors";
import { UNSURE_SAVED } from "@/lib/salesforceConnector";
import { Route } from "@/routes/_member/g.$org/connectors";

// The Connectors page: what it asks for whom, and what it says when the service
// that runs the connectors can't be reached or answers something new.

const fns = vi.hoisted(() => ({
  getConnectors: vi.fn(),
  startConnectorSetup: vi.fn(),
  getSourceConnector: vi.fn(),
  linkConnectorUsers: vi.fn(),
  syncConnectorNow: vi.fn(),
  getGongConnector: vi.fn(),
  setGongSince: vi.fn(),
  getNotionConnector: vi.fn(),
  getSalesforceConnector: vi.fn(),
  setMyConnectionShared: vi.fn(),
  setSalesforceOrg: vi.fn(),
  setSalesforceObjects: vi.fn(),
}));
const groups = vi.hoisted(() => ({
  getGroup: vi.fn(),
  getGroupMemberCount: vi.fn(),
  getMyGroupProfile: vi.fn(),
  hasGroupContent: vi.fn(),
  listMyGroups: vi.fn(),
  listMyInvites: vi.fn(),
}));
const manage = vi.hoisted(() => ({
  listGroupMembers: vi.fn(),
  listGroupInvites: vi.fn(),
  getRolesAndPermissions: vi.fn(),
}));

vi.mock("@/server/fns/connectors", () => fns);
vi.mock("@/server/fns/groups", () => groups);
vi.mock("@/server/fns/manage", () => manage);
vi.mock("@/server/fns/auth", () => ({ signOut: vi.fn() }));
vi.mock("@/integrations/posthog/client", () => ({ resetMember: vi.fn() }));

const ORG = "did:web:org.example";
const MEMBER = { did: "did:plc:ann", handle: "ann.example" };

const listed = (id: string, over: object = {}) => ({
  id,
  name: id[0]!.toUpperCase() + id.slice(1),
  status: "running",
  ...over,
});
const source = (over: object = {}) => ({
  status: "running",
  available: true,
  connection: "c1",
  sharedApp: false,
  users: [{ id: "U1", name: "Ann Source", email: "" }],
  usersError: null,
  identities: {},
  ...over,
});
const notion = (over: object = {}) => ({
  available: true,
  connected: true,
  error: null,
  canSync: false,
  sharedMembers: [],
  myConnection: null,
  myConnectionError: null,
  connectUrl: "https://pear.example/connect-notion",
  ...over,
});
const salesforce = (over: object = {}) => ({
  available: true,
  connected: true,
  error: null,
  canConfigure: false,
  myConnections: [],
  myConnectionsError: null,
  own: null,
  isLoading: false,
  connectUrl: "https://pear.example/connect-salesforce",
  connectSandboxUrl: "https://pear.example/connect-sandbox",
  admin: null,
  ...over,
});

const aGroup = ({ admin = true, hasConnectors = true } = {}) => ({
  name: "Acme",
  myRoles: [],
  can: { configureConnectors: admin },
  hasConnectors,
});

function renderPage(search = "", { sidebar = false } = {}) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { staleTime: 60_000 } },
  });
  const root = createRootRouteWithContext<{ queryClient: QueryClient }>()({
    component: () => (
      <>
        {sidebar && (
          <AppSidebar
            member={MEMBER}
            groups={[
              {
                did: ORG,
                name: "Acme",
                avatarUrl: null,
                connected: true,
                admin: true,
              },
            ]}
            currentOrg={ORG}
          />
        )}
        <Outlet />
      </>
    ),
  });
  const member = createRoute({ getParentRoute: () => root, id: "_member" });
  // As routeTree.gen.ts places it.
  const page = Route.update({
    id: "/g/$org/connectors",
    path: "/g/$org/connectors",
    getParentRoute: () => member,
  } as never);
  const history = createMemoryHistory({
    initialEntries: [`/g/${ORG}/connectors${search}`],
  });
  const router = createRouter({
    routeTree: root.addChildren([member.addChildren([page])]),
    history,
    context: { queryClient },
    defaultNotFoundComponent: () => <p>Page not found</p>,
  });
  render(
    <QueryClientProvider client={queryClient}>
      <SidebarProvider>
        <RouterProvider router={router as never} />
      </SidebarProvider>
    </QueryClientProvider>,
  );
  return { history };
}

const list = (...connectors: object[]) =>
  fns.getConnectors.mockResolvedValue({ connectors });
const button = (name: string | RegExp) => screen.findByRole("button", { name });

beforeEach(() => {
  vi.resetAllMocks();
  // React logs what an error boundary catches.
  vi.spyOn(console, "error").mockReturnValue();
  vi.spyOn(console, "warn").mockReturnValue();
  // jsdom has no media queries, which the sidebar asks about.
  vi.stubGlobal("matchMedia", () => ({
    matches: false,
    addEventListener: () => {},
    removeEventListener: () => {},
  }));
  groups.getGroup.mockResolvedValue(aGroup());
  groups.getGroupMemberCount.mockResolvedValue(1);
  groups.getMyGroupProfile.mockResolvedValue({});
  manage.listGroupMembers.mockResolvedValue([MEMBER]);
  fns.getSourceConnector.mockResolvedValue(source());
  fns.getNotionConnector.mockResolvedValue(notion());
  fns.getSalesforceConnector.mockResolvedValue(salesforce());
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("without a service that runs connectors", () => {
  it("the page is not found, and nothing is asked", async () => {
    groups.getGroup.mockResolvedValue(aGroup({ hasConnectors: false }));
    renderPage();
    await screen.findByText("Page not found");
    expect(fns.getConnectors).not.toHaveBeenCalled();
  });

  it.each([
    [true, true, true],
    [true, false, false],
    [false, true, false],
  ])(
    "the sidebar links there only in development (%s) with one (%s)",
    async (isDev, hasConnectors, isLinked) => {
      vi.stubEnv("DEV", isDev);
      groups.getGroup.mockResolvedValue(aGroup({ hasConnectors }));
      list();
      renderPage("", { sidebar: true });
      await waitFor(() => expect(groups.getGroup).toHaveBeenCalled());
      await screen.findByText(hasConnectors ? /Mirror an/ : "Page not found");
      expect(
        screen.queryAllByRole("link", { name: "Connectors" }),
      ).toHaveLength(isLinked ? 1 : 0);
      vi.unstubAllEnvs();
    },
  );
});

describe("when the service can't be reached", () => {
  it("says so, and tries again when asked", async () => {
    fns.getConnectors.mockRejectedValueOnce(new Error(UNREACHABLE));
    list(listed("slack"));
    renderPage();
    await screen.findByText(UNREACHABLE);
    // At once, not after tries of its own.
    expect(fns.getConnectors).toHaveBeenCalledTimes(1);

    fireEvent.click(await button("Try again"));

    await screen.findByText("Ann Source");
    expect(screen.queryByText(UNREACHABLE)).toBeNull();
  });

  it("says so in the app's words when anything else fails", async () => {
    fns.getConnectors.mockRejectedValue(new Error("pear: no such thing"));
    renderPage();
    await screen.findByText(UNREACHABLE);
    expect(screen.queryByText(/pear/)).toBeNull();
  });

  it("sends a member whose sign-in is too old to sign in", async () => {
    fns.getConnectors.mockRejectedValue(new Error(SIGN_IN_AGAIN));
    renderPage();
    await screen.findByText(SIGN_IN_AGAIN);
    expect(
      screen.getByRole("button", { name: "Sign in" }).getAttribute("href"),
    ).toBe("/login");
    expect(screen.queryByRole("button", { name: "Try again" })).toBeNull();
  });
});

describe("for an admin", () => {
  it("one connector that can't be read leaves the others", async () => {
    list(listed("slack"), listed("github"), listed("drive"));
    fns.getSourceConnector.mockImplementation(async ({ data }) => {
      if (data.connector === "slack") return source({ status: "unknown" });
      if (data.connector === "drive") throw new Error(UNREACHABLE);
      return source();
    });
    renderPage();
    await screen.findByText("Ann Source");
    expect(await screen.findAllByText(STATE_UNREADABLE)).toHaveLength(2);
    expect(
      within(screen.getByTestId("slack-connector")).getByText(STATE_UNREADABLE),
    ).toBeTruthy();

    // Reading again helps both kinds.
    fns.getSourceConnector.mockResolvedValue(source());
    for (const again of await screen.findAllByRole("button", {
      name: "Try again",
    })) {
      fireEvent.click(again);
    }
    await waitFor(() =>
      expect(screen.getAllByText("Ann Source")).toHaveLength(3),
    );
  });

  it("shows why a section fails only in the app's words", async () => {
    list(listed("slack"), listed("github"));
    fns.getSourceConnector.mockImplementation(async ({ data }) => {
      throw new Error(
        data.connector === "slack" ? "pear: no such thing" : SIGN_IN_AGAIN,
      );
    });
    renderPage();
    await screen.findByText(STATE_UNREADABLE);
    await screen.findByText(SIGN_IN_AGAIN);
    expect(screen.queryByText(/pear/)).toBeNull();
  });

  it("says of one in an unknown state just that, once", async () => {
    list(listed("slack", { status: "unknown" }));
    fns.getSourceConnector.mockResolvedValue(source({ status: "unknown" }));
    renderPage();
    await screen.findByTestId("slack-connector");
    expect(screen.getAllByText(STATE_UNREADABLE)).toHaveLength(1);
    expect(screen.queryByTestId("slack-next-step")).toBeNull();
  });

  // An organization can't add a GitHub App of its own, as it can a Slack app.
  it("doesn't tell an admin to add their own GitHub App", async () => {
    const webhookUrl = "https://connectors.example/webhooks";
    const off = { status: "notSetUp", webhookUrl } as const;
    list(listed("slack", off), listed("github", off));
    fns.getSourceConnector.mockResolvedValue(
      source({ status: "notSetUp", available: false, sharedApp: false }),
    );
    renderPage();

    const github = await screen.findByTestId("github-connector");
    expect(github.textContent).toBe(
      "GitHub isn't available on this Habitat yet.",
    );
    const slack = await screen.findByTestId("slack-connector");
    expect(slack.textContent).toContain("adds the organization's own");
    expect(within(slack).getByText(webhookUrl)).toBeTruthy();
  });

  it("says that Habitat's GitHub App delivers the webhooks", async () => {
    list(listed("github"));
    fns.getSourceConnector.mockResolvedValue(source({ sharedApp: true }));
    renderPage();
    await screen.findByText(/Habitat's GitHub App delivers/);
  });

  describe("linking a source's users", () => {
    const BO = { did: "did:plc:bo", handle: "bo.example" };
    const users = ["Ann", "Bo", "Cy"].map((name, i) => ({
      id: `U${i + 1}`,
      name,
      email: "",
    }));
    const member = (name: string) =>
      screen.findByLabelText<HTMLSelectElement>(`Member for ${name}`);
    const pick = async (name: string, did: string) =>
      fireEvent.change(await member(name), { target: { value: did } });
    // The service's links, which anyone may change after the page read them.
    let links: Record<string, string>;

    beforeEach(() => {
      list(listed("slack"));
      manage.listGroupMembers.mockResolvedValue([MEMBER, BO]);
      links = { U1: MEMBER.did };
      fns.getSourceConnector.mockImplementation(async () =>
        source({ users, identities: { ...links } }),
      );
      fns.linkConnectorUsers.mockImplementation(async ({ data }) => {
        for (const [id, did] of Object.entries(data.changes)) {
          if (did) links[id] = did as string;
          else delete links[id];
        }
        return { linked: 0 };
      });
    });

    it("saves only what the admin changed, and shows what is current", async () => {
      renderPage();
      expect(await button("Save links")).toHaveProperty("disabled", true);
      await pick("Ann", "");
      await pick("Bo", BO.did);
      // Changed and changed back.
      await pick("Cy", BO.did);
      await pick("Cy", "");
      links.U3 = MEMBER.did;

      fireEvent.click(await button("Save links"));

      await waitFor(async () =>
        expect((await member("Cy")).value).toBe(MEMBER.did),
      );
      expect(fns.linkConnectorUsers.mock.calls).toEqual([
        [
          {
            data: {
              org: ORG,
              connector: "slack",
              changes: { U1: null, U2: BO.did },
            },
          },
        ],
      ]);
      expect(links).toEqual({ U2: BO.did, U3: MEMBER.did });
      expect((await member("Ann")).value).toBe("");
      expect((await member("Bo")).value).toBe(BO.did);
      expect(await button("Save links")).toHaveProperty("disabled", true);
    });

    it("shows a saved link while the service still takes it in", async () => {
      fns.linkConnectorUsers.mockResolvedValue({ linked: 1 });
      renderPage();
      await pick("Bo", BO.did);
      fireEvent.click(await button("Save links"));
      await waitFor(() =>
        expect(fns.getSourceConnector).toHaveBeenCalledTimes(2),
      );
      expect((await member("Bo")).value).toBe(BO.did);
      expect(await button("Save links")).toHaveProperty("disabled", true);
    });

    it("keeps the changes of a save that failed, to save again", async () => {
      fns.linkConnectorUsers.mockRejectedValueOnce(new Error(UNREACHABLE));
      renderPage();
      await pick("Bo", BO.did);
      fireEvent.click(await button("Save links"));
      await waitFor(() =>
        expect(fns.getSourceConnector).toHaveBeenCalledTimes(2),
      );
      expect((await member("Bo")).value).toBe(BO.did);
      const save = await button("Save links");
      await waitFor(() => expect(save).toHaveProperty("disabled", false));
      fireEvent.click(save);
      await waitFor(() => expect(links.U2).toBe(BO.did));
    });

    it("saves nothing while the users could not be listed", async () => {
      renderPage();
      await pick("Bo", BO.did);
      fns.linkConnectorUsers.mockRejectedValueOnce(new Error(UNREACHABLE));
      fns.getSourceConnector.mockResolvedValue(
        source({ users: [], usersError: "listing the users: pause" }),
      );
      fireEvent.click(await button("Save links"));
      await screen.findByText("listing the users: pause");
      expect(await button("Save links")).toHaveProperty("disabled", true);
    });
  });

  it("shows only the name of one that is new to this app, or in a new state", async () => {
    list(
      listed("jira", { name: "Jira" }),
      listed("slack", { status: "resting" }),
      listed("github"),
    );
    renderPage();
    await screen.findByText("Ann Source");
    expect(screen.getByRole("heading", { name: "Jira" })).toBeTruthy();
    expect(screen.getByTestId("connector-slack-status").textContent).toBe(
      "Unknown",
    );
    expect(screen.queryByTestId("slack-connector")).toBeNull();
    expect(fns.getSourceConnector).toHaveBeenCalledTimes(1);
  });

  it("shows where a source sends its events before a first setup", async () => {
    const webhookUrl = "https://connectors.example/hook/1";
    list(listed("slack", { status: "notSetUp", webhookUrl }));
    fns.getSourceConnector.mockResolvedValue(
      source({ status: "notSetUp", users: [], connection: null }),
    );
    renderPage();
    expect((await screen.findByTestId("slack-request-url")).textContent).toBe(
      webhookUrl,
    );
    expect(screen.getByTestId("slack-next-step").textContent).toMatch(
      /^Set up Slack above/,
    );
  });

  it("starts a setup, or says why it can't", async () => {
    const add = vi.spyOn(toast, "add");
    list(listed("slack", { status: "notSetUp" }));
    fns.startConnectorSetup.mockRejectedValue(new Error(UNREACHABLE));
    renderPage();
    fireEvent.click(await button("Set up Slack"));
    await waitFor(() =>
      expect(add).toHaveBeenCalledWith({
        type: "error",
        title: "Couldn't start setting up Slack",
        description: UNREACHABLE,
      }),
    );
    expect(fns.startConnectorSetup).toHaveBeenCalledWith({
      data: { org: ORG, connector: "slack" },
    });
  });

  it.each([
    ["notAdmin", "Only an admin of this group can set up a connector."],
    ["cancelled", "Setup was cancelled. Nothing changed."],
    ["failed", "Setup failed. Try again."],
    ["fullMoon", "Setup failed. Try again."],
  ])("says how a setup went, and cleans the URL: %s", async (problem, line) => {
    list(listed("slack"), listed("github"));
    const { history } = renderPage(`?connector=slack&problem=${problem}`);
    expect(
      (await screen.findByTestId("connector-slack-problem")).textContent,
    ).toBe(line);
    expect(screen.queryByTestId("connector-github-problem")).toBeNull();
    await waitFor(() => expect(history.location.search).toBe(""));
    expect(screen.getByText(line)).toBeTruthy();
  });

  it("sends the browser to where the service says a setup starts", async () => {
    const assign = vi.fn();
    vi.stubGlobal("location", { ...window.location, assign });
    const redirectUrl = "https://connectors.example/setup?token=t";
    list(listed("slack", { status: "notSetUp" }));
    fns.startConnectorSetup.mockResolvedValue({ redirectUrl });
    renderPage();
    fireEvent.click(await button("Set up Slack"));
    await waitFor(() => expect(assign.mock.calls).toEqual([[redirectUrl]]));
  });

  it("shows how far Gong is, and why a sync has to wait", async () => {
    const add = vi.spyOn(toast, "add");
    list(listed("gong"));
    fns.getGongConnector.mockResolvedValue({
      ...source(),
      mirrored: {
        since: "2026-01-01T00:00:00.000Z",
        choice: null,
        progress: ["Calls are read up to March", "12 requests today"],
      },
      statusError: null,
    });
    fns.syncConnectorNow.mockResolvedValue({
      waits: "Gong asked for a pause.",
    });
    renderPage();
    const progress = await screen.findByTestId("gong-progress");
    expect(
      within(progress)
        .getAllByRole("listitem")
        .map((li) => li.textContent),
    ).toEqual(["Calls are read up to March", "12 requests today"]);

    fireEvent.click(await button("Sync now"));

    await waitFor(() =>
      expect(add.mock.calls).toEqual([
        [
          {
            type: "info",
            title: "The sync has to wait",
            description: "Gong asked for a pause.",
          },
        ],
      ]),
    );
    expect(fns.syncConnectorNow).toHaveBeenCalledWith({
      data: { org: ORG, connector: "gong" },
    });
  });

  it.each([
    ["notion", "Notion"],
    ["salesforce", "Salesforce"],
  ])("says once that the state of %s can't be read", async (id, name) => {
    const error = notRead(name);
    fns.getNotionConnector.mockResolvedValue(
      notion({ connected: false, canSync: true, error }),
    );
    fns.getSalesforceConnector.mockResolvedValue(
      salesforce({ connected: false, canConfigure: true, error }),
    );
    list(listed(id, { status: "unknown" }));
    renderPage();
    await screen.findByTestId(`${id}-connector`);
    expect(screen.getAllByText(STATE_UNREADABLE)).toHaveLength(1);
    expect(screen.queryByText(error)).toBeNull();
    cleanup();

    // The section says it where the heading knows better.
    list(listed(id));
    renderPage();
    await screen.findByText(error);
    expect(screen.queryByText(STATE_UNREADABLE)).toBeNull();
  });

  it.each(["?connector=5&problem=7", "?connector=nope&problem=kept"])(
    "is not put off by a URL that says nonsense: %s",
    async (search) => {
      list(listed("slack"));
      renderPage(search);
      await screen.findByText("Ann Source");
      expect(screen.queryByTestId("connector-slack-problem")).toBeNull();
    },
  );

  it("does not say that a choice of objects was not saved when that is unknown", async () => {
    list(listed("salesforce"));
    const object = { custom: false, chosen: false, standard: true };
    fns.getSalesforceConnector.mockResolvedValue(
      salesforce({
        canConfigure: true,
        admin: {
          org: "00D1",
          orgs: [{ id: "00D1", name: "Acme", sandbox: false, members: 1 }],
          objects: [{ ...object, name: "Case", label: "Case" }],
          members: [],
          progress: [],
        },
      }),
    );
    fns.setSalesforceObjects.mockRejectedValue(new Error(UNSURE_SAVED));
    renderPage();
    fireEvent.click(await screen.findByRole("checkbox", { name: "Case" }));
    fireEvent.click(await button("Save objects"));
    expect((await screen.findByTestId("salesforce-refused")).textContent).toBe(
      UNSURE_SAVED,
    );
  });
});

describe("for a member who is no admin", () => {
  beforeEach(() => {
    groups.getGroup.mockResolvedValue(aGroup({ admin: false }));
  });

  it("shows only what reads with their own connection", async () => {
    list(listed("slack"), listed("gong"), listed("notion"));
    renderPage();
    await screen.findByTestId("notion-connector");
    expect(screen.queryByRole("heading", { name: "Slack" })).toBeNull();
    expect(screen.queryByRole("button", { name: /Set up|again/ })).toBeNull();
    for (const fn of [
      fns.getSourceConnector,
      fns.getGongConnector,
      fns.getSalesforceConnector,
    ]) {
      expect(fn).not.toHaveBeenCalled();
    }
  });

  it("says who manages connectors when none is for them", async () => {
    list(listed("slack"));
    renderPage();
    await screen.findByText("Connectors are managed by admins");
    expect(fns.getNotionConnector).not.toHaveBeenCalled();
  });

  it.each([[listed("slack")], [listed("slack"), listed("notion")]])(
    "says that only an admin can set one up, and cleans the URL",
    async (...connectors) => {
      list(...connectors);
      const { history } = renderPage("?connector=slack&problem=notAdmin");
      expect(
        (await screen.findByTestId("connector-slack-problem")).textContent,
      ).toBe("Only an admin of this group can set up a connector.");
      await waitFor(() => expect(history.location.search).toBe(""));
      expect(screen.getByTestId("connector-slack-problem")).toBeTruthy();
    },
  );

  it("lets them share theirs also when the connector can't be read", async () => {
    list(listed("notion"));
    fns.getNotionConnector.mockResolvedValue(
      notion({
        connected: false,
        error: notRead("Notion"),
        myConnection: {
          id: "c1",
          account: "Ann",
          status: "active",
          shared: false,
        },
      }),
    );
    fns.setMyConnectionShared.mockResolvedValue({ shared: true });
    renderPage();
    await screen.findByText(notRead("Notion"));
    expect(screen.queryByTestId("notion-status")).toBeNull();
    expect(screen.queryByTestId("notion-next-step")).toBeNull();
    fireEvent.click(screen.getByTestId("notion-shared"));
    await waitFor(() =>
      expect(fns.setMyConnectionShared).toHaveBeenCalledWith({
        data: { org: ORG, connector: "notion", id: "c1", shared: true },
      }),
    );
  });

  it("says once that their account is connected, and cleans the URL", async () => {
    const add = vi.spyOn(toast, "add");
    list(listed("notion"));
    const { history } = renderPage(
      "?connector=notion&connection=c1&provider=notion.com",
    );
    await waitFor(() => expect(history.location.search).toBe(""));
    expect(add.mock.calls).toEqual([
      [
        {
          type: "success",
          title: "Notion connected",
          description: "Your Notion connection is ready.",
        },
      ],
    ]);
  });
});
