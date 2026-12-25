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
});

describe("login/consent", () => {
  it("posts the request when the user authorizes", () => {
    mockInertia();
    render(
      <ConsentPage
        request="req-1"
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

    expect(vi.mocked(useForm)).toHaveBeenCalledWith({ request: "req-1" });
    const form = vi.mocked(useForm).mock.results[0]?.value as {
      post: ReturnType<typeof vi.fn>;
    };
    expect(form.post).toHaveBeenCalledWith("/oauth/consent");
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
});
