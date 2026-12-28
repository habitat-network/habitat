import { useForm } from "@inertiajs/react";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import ConnectPage from "./connect";

vi.mock("@inertiajs/react", () => ({
  Head: () => null,
  useForm: vi.fn(),
}));

type Posted = { url: string; data: unknown };

let posted: Posted[] = [];

beforeEach(() => {
  posted = [];
  // useForm holds its data and records what each form posts.
  vi.mocked(useForm).mockImplementation(((initial: object) => {
    const [data, setAll] = useState(initial);
    return {
      data,
      processing: false,
      setData: (key: string, value: unknown) =>
        setAll((d) => ({ ...d, [key]: value })),
      post: (url: string) => posted.push({ url, data }),
    };
  }) as unknown as typeof useForm);
});

afterEach(() => {
  cleanup();
});

type Props = Parameters<typeof ConnectPage>[0];

const query = "org=did%3Aplc%3Aorg&login_hint=did%3Aplc%3Aalice";

const base: Props = {
  person: { did: "did:plc:alice", handle: "alice.example.com" },
  org: { did: "did:plc:org", name: "Acme Co-op" },
  provider: { id: "slack.com", name: "Slack" },
  owner: "org",
  using: "habitat",
  reconnect: false,
  shareable: false,
  share: false,
  alreadyShared: false,
  loginHost: "",
  name: "slack.com",
  kind: "redirect",
  fields: [],
  returnHost: "",
  query,
  switchAccount: "/ui/session/choose?return=x",
  self: `/ui/connections/connect?${query}`,
};

const form: Props = {
  ...base,
  provider: { id: "openai.com", name: "OpenAI" },
  name: "openai.com",
  kind: "form",
  fields: [
    { name: "label", label: "Label", secret: false, optional: true },
    { name: "apiKey", label: "API key", secret: true, optional: false },
  ],
};

const action = `/ui/connections/connect?${query}`;

function input(label: string) {
  return screen.getByLabelText(label) as HTMLInputElement;
}

describe("connections/connect", () => {
  it("says who is connecting what, for whom and with which app", () => {
    render(<ConnectPage {...base} />);
    expect(screen.getByText("Signed in as alice.example.com")).toBeTruthy();
    expect(
      screen.getByRole("heading", { name: "Connect Slack to Acme Co-op" }),
    ).toBeTruthy();
    expect(screen.getByText("For: the whole organization")).toBeTruthy();
    expect(screen.getByText("Using: Habitat's Slack app")).toBeTruthy();
    expect(
      screen.getByRole("link", { name: "Switch account" }).getAttribute("href"),
    ).toBe(base.switchAccount);
    expect(screen.queryByText(/You will return to/)).toBeNull();
  });

  it("names the member, the org's own app and where they return", () => {
    render(
      <ConnectPage
        {...base}
        owner="member"
        using="org"
        returnHost="app.example.com"
      />,
    );
    expect(screen.getByText("For: you")).toBeTruthy();
    expect(screen.getByText("Using: Acme Co-op's own Slack app")).toBeTruthy();
    expect(screen.getByText("You will return to app.example.com")).toBeTruthy();
  });

  it("continues to a redirect provider with the chosen name", () => {
    render(<ConnectPage {...base} />);
    fireEvent.change(input("Name"), { target: { value: "Work" } });
    fireEvent.click(screen.getByRole("button", { name: "Continue to Slack" }));
    expect(posted).toEqual([
      { url: action, data: { name: "Work", shared: false, values: {} } },
    ]);
  });

  it("asks for no name when reconnecting", () => {
    render(<ConnectPage {...base} reconnect name="" />);
    expect(screen.queryByLabelText("Name")).toBeNull();
  });

  it("posts a form provider's fields", () => {
    render(<ConnectPage {...form} />);
    expect(input("Label").type).toBe("text");
    expect(input("API key").type).toBe("password");
    fireEvent.change(input("API key"), { target: { value: "sk-1" } });
    fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    expect(posted).toEqual([
      {
        url: action,
        data: {
          name: "openai.com",
          shared: false,
          values: { apiKey: "sk-1" },
        },
      },
    ]);
    // A form provider has no vendor app to name.
    expect(screen.queryByText(/^Using:/)).toBeNull();
  });

  it("lets the member share the account, or not", () => {
    render(<ConnectPage {...base} owner="member" shareable share />);
    const box = input("Let Acme Co-op's connectors read with this account");
    expect(box.checked).toBe(true);
    const submit = screen.getByRole("button", { name: "Continue to Slack" });
    fireEvent.click(submit);
    fireEvent.click(box);
    fireEvent.click(submit);
    expect(posted.map((p) => p.data)).toEqual([
      { name: "slack.com", shared: true, values: {} },
      { name: "slack.com", shared: false, values: {} },
    ]);
  });

  it("says that a shared connection stays shared on reconnecting", () => {
    const { rerender } = render(<ConnectPage {...base} reconnect />);
    expect(screen.queryByText(/connectors will read/)).toBeNull();
    rerender(<ConnectPage {...base} reconnect alreadyShared />);
    expect(
      screen.getByText(
        "Acme Co-op's connectors will read with the account you choose.",
      ),
    ).toBeTruthy();
  });

  it("offers no sharing where pear allows none", () => {
    render(<ConnectPage {...base} />);
    expect(screen.queryByRole("checkbox")).toBeNull();
  });

  it("names the host to sign in at only when it isn't the usual one", () => {
    const { rerender } = render(<ConnectPage {...base} />);
    expect(screen.queryByText(/^Signing in at/)).toBeNull();
    rerender(<ConnectPage {...base} loginHost="test.slack.com" />);
    expect(screen.getByText("Signing in at: test.slack.com")).toBeTruthy();
  });

  it("refills only the fields that aren't secret", () => {
    render(
      <ConnectPage
        {...form}
        error="That key was rejected."
        values={{ label: "Mine", apiKey: "sk-leaked" }}
      />,
    );
    expect(screen.getByRole("alert").textContent).toBe(
      "That key was rejected.",
    );
    expect(input("Label").value).toBe("Mine");
    expect(input("API key").value).toBe("");
    expect(document.body.innerHTML).not.toContain("sk-leaked");
  });

  it("cancels", () => {
    render(<ConnectPage {...form} />);
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(posted).toEqual([{ url: action, data: { cancel: true } }]);
  });

  it("signs out the person shown and comes back", () => {
    render(<ConnectPage {...base} />);
    fireEvent.click(screen.getByRole("button", { name: "Sign out" }));
    expect(posted).toEqual([
      {
        url: "/ui/session/sign-out",
        data: { did: "did:plc:alice", return: base.self },
      },
    ]);
  });
});
