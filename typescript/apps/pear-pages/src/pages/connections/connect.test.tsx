import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { mockInertia } from "@/test/inertia";
import Connect, { type ConnectProps } from "./connect";

vi.mock("@inertiajs/react", () => ({
  Head: () => null,
  useForm: vi.fn(),
  usePage: vi.fn(),
}));

afterEach(() => {
  cleanup();
});

const link = {
  provider: "fakechat.test",
  org: "did:plc:org",
  owner: "member",
  reconnect: "",
  client_id: "",
  return_to: "",
  login_hint: "",
  login_host: "",
  share: "",
};

function props(over: Partial<ConnectProps> = {}): ConnectProps {
  return {
    link,
    signedInAs: "alice.example",
    signOutReturn: "/ui/session/sign-in",
    provider: "fakechat.test",
    providerName: "Fake chat",
    orgName: "Acme Co-op",
    owner: "member",
    reconnect: false,
    kind: "form",
    using: "",
    fields: [
      { name: "host", label: "Host", secret: false, optional: false },
      { name: "apiKey", label: "API key", secret: true, optional: false },
    ],
    name: "fakechat.test",
    shareable: false,
    share: false,
    loginHost: "",
    returnHost: "",
    cancel: "/ui/connections/done",
    ...over,
  };
}

describe("connections/connect", () => {
  it("shows a form provider's fields, secrets as password inputs", () => {
    mockInertia();
    render(<Connect {...props()} />);

    expect(screen.getByText("Connect Fake chat to Acme Co-op")).toBeTruthy();
    expect(screen.getByText("Signed in as")).toBeTruthy();
    expect(screen.getByText("you")).toBeTruthy();
    expect(screen.queryByText("Using:")).toBeNull();
    expect((screen.getByLabelText("Name") as HTMLInputElement).value).toBe(
      "fakechat.test",
    );
    expect(screen.getByLabelText("Host").getAttribute("type")).toBe("text");
    expect(screen.getByLabelText("API key").getAttribute("type")).toBe(
      "password",
    );
    expect(screen.getByRole("button", { name: "Connect" })).toBeTruthy();
    expect(screen.queryByRole("checkbox")).toBeNull();
    expect(screen.getByText("Cancel").getAttribute("href")).toBe(
      "/ui/connections/done",
    );
    expect(screen.queryByText(/You will return to/)).toBeNull();
  });

  it("offers to share a member's connection, ticked by the link", () => {
    mockInertia();
    render(<Connect {...props({ shareable: true, share: true })} />);

    const box = screen.getByLabelText(
      "Let Acme Co-op's connectors read with this account",
    ) as HTMLInputElement;
    expect(box.checked).toBe(true);
  });

  it("shows an org connection through Habitat's app", () => {
    mockInertia();
    render(
      <Connect
        {...props({
          owner: "org",
          kind: "redirect",
          using: "habitat",
          fields: [],
          returnHost: "app.habitat.network",
        })}
      />,
    );

    expect(screen.getByText("the whole organization")).toBeTruthy();
    expect(screen.getByText("Habitat's Fake chat app")).toBeTruthy();
    expect(
      screen.getByRole("button", { name: "Continue to Fake chat" }),
    ).toBeTruthy();
    expect(screen.queryByLabelText("API key")).toBeNull();
    expect(
      screen.getByText("You will return to app.habitat.network"),
    ).toBeTruthy();
  });

  it("shows where the member will sign in", () => {
    mockInertia();
    const { rerender } = render(
      <Connect
        {...props({ kind: "redirect", loginHost: "test.salesforce.com" })}
      />,
    );
    const label = screen.getByText("Signing in at:");
    expect(`${label.textContent} ${label.nextSibling?.textContent}`).toBe(
      "Signing in at: test.salesforce.com",
    );

    rerender(<Connect {...props({ kind: "redirect" })} />);
    expect(screen.queryByText("Signing in at:")).toBeNull();
  });

  it("names the org's own app", () => {
    mockInertia();
    render(<Connect {...props({ kind: "redirect", using: "org" })} />);
    expect(screen.getByText("Acme Co-op's own Fake chat app")).toBeTruthy();
  });

  it("refills only the non-secret values after an error", () => {
    mockInertia();
    render(
      <Connect
        {...props({
          error: {
            message: "host must be a bare hostname",
            name: "",
            values: { host: "bad/host" },
          },
        })}
      />,
    );

    expect(screen.getByRole("alert").textContent).toBe(
      "host must be a bare hostname",
    );
    expect((screen.getByLabelText("Host") as HTMLInputElement).value).toBe(
      "bad/host",
    );
    expect((screen.getByLabelText("API key") as HTMLInputElement).value).toBe(
      "",
    );
  });

  it("hides the name on a reconnect", () => {
    mockInertia();
    render(<Connect {...props({ reconnect: true })} />);
    expect(screen.queryByLabelText("Name")).toBeNull();
    expect(screen.getByRole("button", { name: "Reconnect" })).toBeTruthy();
  });
});
