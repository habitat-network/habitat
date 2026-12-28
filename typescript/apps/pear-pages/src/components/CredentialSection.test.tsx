import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { useForm } from "@inertiajs/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { CredentialSection } from "./CredentialSection";
import type { CredentialEntry } from "./credentials";

vi.mock("@inertiajs/react", () => ({
  useForm: vi.fn(),
}));

afterEach(() => {
  cleanup();
});

const base: CredentialEntry = {
  scope: "credential:openai.com?action=proxy",
  provider: "openai.com",
  providerName: "OpenAI",
  actions: ["proxy"],
  state: "ready",
  connections: [],
};

// What every form sends along.
const fields = {
  request: "req-1",
  account: "did:plc:org",
  member: "did:plc:alice",
};

type Posted = { url: string; data: unknown };

// mockForm stands in for useForm: transform records the payload builder and
// post applies it.
function mockForm(posted: Posted[]) {
  vi.mocked(useForm).mockImplementation((() => {
    let build: (d: unknown) => unknown = (d) => d;
    return {
      data: {},
      processing: false,
      transform: (fn: (d: unknown) => unknown) => {
        build = fn;
      },
      post: (url: string) => posted.push({ url, data: build({}) }),
    };
  }) as unknown as typeof useForm);
}

function renderSection(
  entries: CredentialEntry[],
  extra: Partial<Parameters<typeof CredentialSection>[0]> = {},
) {
  return render(
    <CredentialSection
      fields={fields}
      entries={entries}
      ticked={{}}
      onTick={vi.fn()}
      {...extra}
    />,
  );
}

describe("CredentialSection", () => {
  it("says members' shared accounts serve a shareable provider", () => {
    renderSection([{ ...base, membersShare: true }]);
    expect(
      screen.getByText(/Members' own accounts, as each member shares theirs/),
    ).toBeTruthy();
    expect(screen.queryByRole("checkbox")).toBeNull();
  });

  it("renders nothing without entries", () => {
    mockForm([]);
    const { container } = renderSection([]);
    expect(container.innerHTML).toBe("");
  });

  it("shows a single connection by name without a checkbox", () => {
    mockForm([]);
    renderSection([
      { ...base, connections: [{ id: "c1", name: "Work key", account: "" }] },
    ]);
    expect(screen.getByText("Connected accounts")).toBeTruthy();
    expect(screen.getByText("Work key")).toBeTruthy();
    expect(screen.getByText(/make requests as the org's account/)).toBeTruthy();
    expect(screen.queryByRole("checkbox")).toBeNull();
  });

  it("shows the provider's name and each connection's account", () => {
    mockForm([]);
    renderSection([
      {
        ...base,
        provider: "drive.google.com",
        providerName: "Google Drive",
        connections: [
          { id: "c1", name: "Drive 1", account: "ada@example.com" },
          { id: "c2", name: "Drive 2", account: "" },
        ],
      },
    ]);
    expect(screen.getByText("Google Drive")).toBeTruthy();
    expect(screen.queryByText("drive.google.com")).toBeNull();
    expect(screen.getByText("ada@example.com")).toBeTruthy();
    expect(screen.getByText("Drive 2")).toBeTruthy();
    expect(screen.queryByText("Drive 1")).toBeNull();
  });

  it("falls back to the provider ID without a name", () => {
    mockForm([]);
    renderSection([{ ...base, providerName: "" }]);
    expect(screen.getByText("openai.com")).toBeTruthy();
  });

  it("shows a checkbox per connection, all ticked", () => {
    mockForm([]);
    renderSection([
      {
        ...base,
        connections: [
          { id: "c1", name: "A", account: "" },
          { id: "c2", name: "B", account: "" },
        ],
      },
    ]);
    const boxes = screen.getAllByRole("checkbox") as HTMLInputElement[];
    expect(boxes).toHaveLength(2);
    expect(boxes.every((b) => b.checked)).toBe(true);
  });

  it("reports a toggled connection", () => {
    mockForm([]);
    const onTick = vi.fn();
    renderSection(
      [
        {
          ...base,
          connections: [
            { id: "c1", name: "A", account: "" },
            { id: "c2", name: "B", account: "" },
          ],
        },
      ],
      { ticked: { "openai.com": ["c1", "c2"] }, onTick },
    );
    fireEvent.click(screen.getAllByRole("checkbox")[1]!);
    expect(onTick).toHaveBeenCalledWith("openai.com", ["c1"]);
  });

  it("explains needsManager with the provider name", () => {
    mockForm([]);
    renderSection([{ ...base, state: "needsManager" }]);
    expect(
      screen.getByText("Not set up yet. Ask someone who manages OpenAI."),
    ).toBeTruthy();
    expect(screen.getByText("Not granted")).toBeTruthy();
  });

  it("prefers the entry's note for needsManager", () => {
    mockForm([]);
    renderSection([
      {
        ...base,
        state: "needsManager",
        note: "Set this provider up in settings first.",
      },
    ]);
    expect(
      screen.getByText("Set this provider up in settings first."),
    ).toBeTruthy();
  });

  it("explains unavailable", () => {
    mockForm([]);
    renderSection([{ ...base, state: "unavailable" }]);
    expect(screen.getByText("Your roles can't grant this.")).toBeTruthy();
    expect(screen.getByText("Not granted")).toBeTruthy();
  });

  it("prefers the entry's note for unavailable", () => {
    mockForm([]);
    renderSection([
      {
        ...base,
        state: "unavailable",
        note: "This provider can't do what the app asked.",
      },
    ]);
    expect(
      screen.getByText("This provider can't do what the app asked."),
    ).toBeTruthy();
    expect(screen.queryByText("Your roles can't grant this.")).toBeNull();
    expect(screen.getByText("Not granted")).toBeTruthy();
  });

  it("offers no connect for a ready entry without connect", () => {
    mockForm([]);
    renderSection([
      { ...base, connections: [{ id: "c1", name: "Work key", account: "" }] },
    ]);
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("connects another form connection to a ready entry", () => {
    const posted: Posted[] = [];
    mockForm(posted);
    renderSection([
      {
        ...base,
        connections: [{ id: "c1", name: "Work key", account: "" }],
        connect: {
          kind: "form",
          fields: [
            { name: "apiKey", label: "API key", secret: true, optional: false },
          ],
        },
      },
    ]);
    expect(screen.getByText("Work key")).toBeTruthy();
    expect(screen.queryByLabelText("API key")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Connect another" }));
    fireEvent.change(screen.getByLabelText("API key"), {
      target: { value: "sk-2" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    expect(posted).toEqual([
      {
        url: "/ui/authorize/consent/credential",
        data: {
          ...fields,
          provider: "openai.com",
          values: { apiKey: "sk-2" },
        },
      },
    ]);
  });

  it("connects another redirect connection to a ready entry", () => {
    const posted: Posted[] = [];
    mockForm(posted);
    renderSection([
      {
        ...base,
        provider: "github.com",
        connections: [{ id: "c1", name: "Org", account: "" }],
        connect: { kind: "redirect" },
      },
    ]);
    fireEvent.click(screen.getByRole("button", { name: "Connect another" }));
    expect(posted).toEqual([
      {
        url: "/ui/authorize/consent/credential",
        data: { ...fields, provider: "github.com", values: {} },
      },
    ]);
  });

  it("posts a form connection's values", () => {
    const posted: Posted[] = [];
    mockForm(posted);
    renderSection([
      {
        ...base,
        state: "needsSetup",
        connect: {
          kind: "form",
          fields: [
            { name: "label", label: "Label", secret: false, optional: true },
            { name: "apiKey", label: "API key", secret: true, optional: false },
          ],
        },
      },
    ]);
    expect(screen.getByText("Not set up yet.")).toBeTruthy();
    const secret = screen.getByLabelText("API key") as HTMLInputElement;
    expect(secret.type).toBe("password");
    expect((screen.getByLabelText("Label") as HTMLInputElement).type).toBe(
      "text",
    );

    fireEvent.change(screen.getByLabelText("Label"), {
      target: { value: "Work" },
    });
    fireEvent.change(secret, { target: { value: "sk-1" } });
    fireEvent.click(screen.getByRole("button", { name: "Connect" }));

    expect(posted).toEqual([
      {
        url: "/ui/authorize/consent/credential",
        data: {
          ...fields,
          provider: "openai.com",
          values: { label: "Work", apiKey: "sk-1" },
        },
      },
    ]);
  });

  it("shows only a Connect button for a redirect provider", () => {
    const posted: Posted[] = [];
    mockForm(posted);
    renderSection([
      {
        ...base,
        provider: "github.com",
        state: "needsSetup",
        connect: { kind: "redirect" },
      },
    ]);
    expect(screen.queryByRole("textbox")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Connect" }));
    expect(posted).toEqual([
      {
        url: "/ui/authorize/consent/credential",
        data: { ...fields, provider: "github.com", values: {} },
      },
    ]);
  });

  it("shows a connect error under its provider", () => {
    mockForm([]);
    renderSection(
      [
        { ...base, state: "needsSetup", connect: { kind: "form", fields: [] } },
        { ...base, provider: "github.com", state: "unavailable" },
      ],
      { error: { provider: "openai.com", message: "That key was rejected." } },
    );
    expect(screen.getAllByText("That key was rejected.")).toHaveLength(1);
  });
});
