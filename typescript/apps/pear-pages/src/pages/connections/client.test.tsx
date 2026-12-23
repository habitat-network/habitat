import { useForm } from "@inertiajs/react";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import ClientPage from "./client";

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
  vi.restoreAllMocks();
});

type Props = Parameters<typeof ClientPage>[0];

const query = "org=did%3Aplc%3Aorg&login_hint=did%3Aplc%3Aalice";
const action = `/ui/connections/client?${query}`;

const base: Props = {
  person: { did: "did:plc:alice", handle: "alice.example.com" },
  org: { did: "did:plc:org", name: "Acme Co-op" },
  provider: { id: "slack.com", name: "Slack" },
  app: "slack",
  redirectUris: [
    "https://pear.example/oauth/credential-callback",
    "https://pear.example/mcp-oauth/callback",
  ],
  fields: [
    {
      name: "client_id",
      label: "Client ID",
      secret: false,
      optional: false,
      set: false,
    },
    {
      name: "client_secret",
      label: "Client secret",
      secret: true,
      optional: true,
      set: false,
    },
    {
      name: "signing_secret",
      label: "Signing secret",
      secret: true,
      optional: true,
      set: false,
    },
  ],
  returnHost: "",
  query,
  switchAccount: "/ui/session/choose?return=x",
  self: action,
};

const registered: Props = {
  ...base,
  current: { clientId: "C123" },
  fields: base.fields.map((f) => ({ ...f, set: f.name === "client_secret" })),
};

function input(label: string) {
  return screen.getByLabelText(label) as HTMLInputElement;
}

const keep = "Leave blank to keep the current secret";

describe("connections/client", () => {
  it("says whose app is being set up and what to register at the vendor", () => {
    render(<ClientPage {...base} />);
    expect(screen.getByText("Signed in as alice.example.com")).toBeTruthy();
    expect(
      screen.getByRole("heading", { name: "Acme Co-op's own Slack app" }),
    ).toBeTruthy();
    for (const uri of base.redirectUris) {
      expect(screen.getByText(uri)).toBeTruthy();
    }
    expect(screen.queryByText(/Current client ID/)).toBeNull();
    expect(screen.queryByText(keep)).toBeNull();
    expect(screen.queryByRole("button", { name: "Remove app" })).toBeNull();
  });

  it("never fills a secret, and says which are stored", () => {
    render(
      <ClientPage
        {...registered}
        values={{ client_id: "C999", client_secret: "cs-leaked" }}
      />,
    );
    expect(screen.getByText("Current client ID: C123")).toBeTruthy();
    expect(input("Client ID").value).toBe("C999");
    for (const label of ["Client secret", "Signing secret"]) {
      expect(input(label).type).toBe("password");
      expect(input(label).value).toBe("");
    }
    expect(screen.getAllByText(keep)).toHaveLength(1);
    expect(screen.getAllByText("Not set")).toHaveLength(1);
    expect(document.body.innerHTML).not.toContain("cs-leaked");
  });

  it("saves the fields", () => {
    render(<ClientPage {...registered} />);
    fireEvent.change(input("Client secret"), { target: { value: "cs-1" } });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(posted).toEqual([
      {
        url: action,
        data: { values: { client_id: "C123", client_secret: "cs-1" } },
      },
    ]);
  });

  it("names the connections that stand in the way", () => {
    render(
      <ClientPage
        {...registered}
        error="Disconnect these connections before changing the client ID."
        inUse={["work", "work"]}
      />,
    );
    expect(screen.getByRole("alert").textContent).toContain(
      "Disconnect these connections before changing the client ID.",
    );
    expect(screen.getAllByRole("listitem").map((i) => i.textContent)).toEqual(
      expect.arrayContaining(["work", "work"]),
    );
  });

  it("removes the app only once confirmed", () => {
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    render(<ClientPage {...registered} />);
    const remove = screen.getByRole("button", { name: "Remove app" });
    fireEvent.click(remove);
    expect(posted).toEqual([]);
    confirm.mockReturnValue(true);
    fireEvent.click(remove);
    expect(posted).toEqual([{ url: action, data: { remove: true } }]);
  });

  it("cancels, and says where it returns to", () => {
    render(<ClientPage {...base} returnHost="app.example.com" />);
    expect(screen.getByText("You will return to app.example.com")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(posted).toEqual([{ url: action, data: { cancel: true } }]);
  });
});
