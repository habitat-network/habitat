import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { useForm } from "@inertiajs/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { mockInertia } from "@/test/inertia";
import ConsentPage from "./consent";

vi.mock("@inertiajs/react", () => ({
  Head: () => null,
  useForm: vi.fn(),
  usePage: vi.fn(),
}));

afterEach(() => {
  cleanup();
  vi.mocked(useForm).mockReset();
});

describe("authorize/consent", () => {
  it("posts the request when the user authorizes", () => {
    mockInertia();
    render(
      <ConsentPage
        request="req-1"
        account="did:plc:org"
        member="did:plc:alice"
        scopes={["atproto"]}
        clientId="https://app.example/client-metadata.json"
        clientName="Example"
        clientUri=""
        logoUri=""
        tosUri=""
        policyUri=""
      />,
    );

    fireEvent.click(screen.getByRole("button", { name: "Authorize" }));

    expect(vi.mocked(useForm)).toHaveBeenCalledWith({
      request: "req-1",
      account: "did:plc:org",
      member: "did:plc:alice",
    });
    const form = vi.mocked(useForm).mock.results[0]?.value as {
      post: ReturnType<typeof vi.fn>;
    };
    expect(form.post).toHaveBeenCalledWith("/ui/authorize/consent");
  });

  it("starts over when the request is for someone else", () => {
    mockInertia();
    const page = (account: string) => (
      <ConsentPage
        request="req-1"
        account={account}
        member=""
        scopes={["atproto"]}
        credentials={credentials}
        clientId="https://app.example/client-metadata.json"
        clientName="Example"
        clientUri=""
        logoUri=""
        tosUri=""
        policyUri=""
      />
    );
    const boxes = () =>
      screen.getAllByRole<HTMLInputElement>("checkbox").map((b) => b.checked);
    const { rerender } = render(page("did:plc:alice"));
    fireEvent.click(screen.getAllByRole("checkbox")[1]!);
    expect(boxes()).toEqual([true, false]);

    rerender(page("did:plc:bob"));

    expect(boxes()).toEqual([true, true]);
    expect(vi.mocked(useForm)).toHaveBeenCalledWith({
      request: "req-1",
      account: "did:plc:bob",
      member: "",
    });
  });

  const credentials = [
    {
      scope: "credential:openai.com?action=proxy",
      provider: "openai.com",
      providerName: "OpenAI",
      actions: ["proxy"],
      state: "ready" as const,
      connections: [
        { id: "c1", name: "A", account: "" },
        { id: "c2", name: "B", account: "" },
      ],
    },
  ];

  function renderWithCredentials(list: typeof credentials) {
    const transforms: ((d: unknown) => unknown)[] = [];
    mockInertia();
    const impl = vi.mocked(useForm).getMockImplementation()!;
    vi.mocked(useForm).mockImplementation(((data: Record<string, unknown>) => ({
      ...(impl as (d: unknown) => object)(data),
      transform: (fn: (d: unknown) => unknown) => {
        transforms.push(fn);
      },
    })) as unknown as typeof useForm);
    render(
      <ConsentPage
        request="req-1"
        account="did:plc:org"
        member="did:plc:alice"
        scopes={["atproto"]}
        credentials={list}
        clientId="https://app.example/client-metadata.json"
        clientName="Example"
        clientUri=""
        logoUri=""
        tosUri=""
        policyUri=""
      />,
    );
    return () => {
      fireEvent.click(screen.getByRole("button", { name: "Authorize" }));
      return transforms[transforms.length - 1]!({ request: "req-1" });
    };
  }

  it("posts the narrowed credential connections", () => {
    const authorize = renderWithCredentials(credentials);
    fireEvent.click(screen.getAllByRole("checkbox")[1]!);
    expect(authorize()).toEqual({
      request: "req-1",
      credentials: { "openai.com": ["c1"] },
    });
  });

  it("posts no credential narrowing when nothing changed", () => {
    const authorize = renderWithCredentials(credentials);
    expect(authorize()).toEqual({ request: "req-1", credentials: {} });
  });

  it("shows no connected accounts section without credentials", () => {
    renderWithCredentials([]);
    expect(screen.queryByText("Connected accounts")).toBeNull();
  });

  it.each([
    ["claude.ai", "You'll be sent to claude.ai when you finish."],
    ["127.0.0.1", "You'll be sent to an app on this computer when you finish."],
    ["localhost", "You'll be sent to an app on this computer when you finish."],
    ["::1", "You'll be sent to an app on this computer when you finish."],
    [
      "cursor://anysphere.mcp",
      "You'll be sent to cursor://anysphere.mcp when you finish.",
    ],
    ["", null],
    [undefined, null],
  ])("says where redirectTarget %j goes", (redirectTarget, line) => {
    mockInertia();
    render(
      <ConsentPage
        request="req-1"
        account="did:plc:org"
        member="did:plc:alice"
        scopes={["mcp"]}
        clientId="mcp-1"
        clientName="Example"
        clientUri=""
        logoUri=""
        tosUri=""
        policyUri=""
        redirectTarget={redirectTarget}
      />,
    );

    expect(screen.queryByText(/^You'll be sent to/)?.textContent ?? null).toBe(
      line,
    );
  });

  // What scope.Describe returns for the MCP access of a registered client.
  const tools = [{ scope: "mcp", resource: "mcp" }];

  function renderWithoutScopes(
    props: Partial<Parameters<typeof ConsentPage>[0]>,
  ) {
    mockInertia();
    render(
      <ConsentPage
        request="req-1"
        account="did:plc:org"
        member="did:plc:alice"
        scopes={[]}
        described={[]}
        spaceTypes={{}}
        credentials={[]}
        clientId="https://app.example/client-metadata.json"
        clientName="Claude"
        clientUri=""
        logoUri=""
        tosUri=""
        policyUri=""
        {...props}
      />,
    );
  }

  it("says a client with a document that asks for no scopes signs you in", () => {
    renderWithoutScopes({});

    expect(screen.getByText("Claude")).toBeTruthy();
    expect(screen.getByText("app.example")).toBeTruthy();
    expect(
      screen.getByText("Claude wants to sign you in with your account."),
    ).toBeTruthy();
    expect(screen.queryByText(/asking for permission to/)).toBeNull();
    expect(screen.queryByText("Tools")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "Technical details" }));
    expect(screen.getByText("None")).toBeTruthy();
  });

  it("shows a registered client that asks for no scopes its tools", () => {
    renderWithoutScopes({
      clientId: "mcp-1",
      described: tools,
      redirectTarget: "claude.ai",
    });

    expect(
      screen.getByText("Claude is asking for permission to:"),
    ).toBeTruthy();
    expect(screen.getByText("Tools")).toBeTruthy();
    expect(
      screen.getByText("You'll be sent to claude.ai when you finish."),
    ).toBeTruthy();
    // The access is shown, but the scope wasn't requested.
    fireEvent.click(screen.getByRole("button", { name: "Technical details" }));
    expect(screen.getByText("None")).toBeTruthy();
  });

  it("answers the request without scopes", () => {
    renderWithoutScopes({});
    const posts = () =>
      vi
        .mocked(useForm)
        .mock.results.flatMap(
          (r) =>
            (r.value as { post: ReturnType<typeof vi.fn> }).post.mock.calls,
        );

    fireEvent.click(screen.getByRole("button", { name: "Deny" }));
    expect(posts()).toEqual([["/ui/authorize/consent/deny"]]);

    fireEvent.click(screen.getByRole("button", { name: "Authorize" }));
    expect(posts()).toContainEqual(["/ui/authorize/consent"]);
    expect(vi.mocked(useForm)).toHaveBeenLastCalledWith({ request: "req-1" });
  });
});
