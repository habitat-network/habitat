// @vitest-environment jsdom
import {
  cleanup,
  fireEvent,
  render as rtlRender,
  screen,
  waitFor,
} from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactElement } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { ShareLoad } from "@/lib/memoryShare";
import { MemorySharePage } from "./MemoryShare";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function render(ui: ReactElement) {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false } },
  });
  return rtlRender(
    <QueryClientProvider client={client}>{ui}</QueryClientProvider>,
  );
}

const pending: ShareLoad = {
  kind: "pending",
  draft: { title: "Standup time", content: "Standup is at 10am." },
  org: { did: "did:plc:o", name: "acme.example" },
  members: [
    { did: "did:plc:a", handle: "alice.example", displayName: "Alice A" },
    { did: "did:plc:b", handle: "bob.example" },
  ],
};

const isChecked = (el: HTMLElement) => el.getAttribute("aria-checked");

function stubFetch(status: number, body: unknown = {}) {
  const fn = vi.fn(
    async () =>
      new Response(status === 204 ? null : JSON.stringify(body), { status }),
  );
  vi.stubGlobal("fetch", fn);
  return fn;
}

describe("MemorySharePage", () => {
  it("renders the draft and the three choices", () => {
    render(<MemorySharePage id="s1" load={pending} />);
    expect(screen.getByText("Standup time")).toBeTruthy();
    expect(screen.getByText("Standup is at 10am.")).toBeTruthy();
    expect(screen.getByText("Everyone in acme.example")).toBeTruthy();
    expect(screen.getByRole("radio", { name: "Private" })).toBeTruthy();
    expect(screen.getByRole("radio", { name: "Specific people" })).toBeTruthy();
  });

  it("starts on Specific people with Save disabled", () => {
    render(<MemorySharePage id="s1" load={pending} />);
    expect(
      isChecked(screen.getByRole("radio", { name: "Specific people" })),
    ).toBe("true");
    expect(
      (screen.getByRole("button", { name: "Save memory" }) as HTMLButtonElement)
        .disabled,
    ).toBe(true);
  });

  it("disables Save for Specific people until one is picked", () => {
    render(<MemorySharePage id="s1" load={pending} />);
    fireEvent.click(screen.getByRole("radio", { name: "Specific people" }));
    const save = screen.getByRole("button", { name: "Save memory" });
    expect((save as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(screen.getByPlaceholderText("Search people"), {
      target: { value: "alice" },
    });
    expect(screen.queryByText("bob.example")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /Alice A/ }));
    expect((save as HTMLButtonElement).disabled).toBe(false);
    fireEvent.click(screen.getByRole("button", { name: "Remove Alice A" }));
    expect((save as HTMLButtonElement).disabled).toBe(true);
  });

  it("saves and shows the saved copy", async () => {
    const fn = stubFetch(200, { uri: "at:space/x" });
    render(<MemorySharePage id="s1" load={pending} />);
    expect(isChecked(screen.getByRole("radio", { name: "Private" }))).toBe(
      "false",
    );
    fireEvent.click(screen.getByRole("radio", { name: "Private" }));
    fireEvent.click(screen.getByRole("button", { name: "Save memory" }));
    await screen.findByText(
      "Saved. You can close this tab and return to your assistant.",
    );
    const init = (fn.mock.calls[0] as unknown as [string, RequestInit])[1];
    expect(JSON.parse(init.body as string)).toEqual({
      id: "s1",
      audience: { kind: "private" },
    });
  });

  it("shows a generic error for a rejected pick", async () => {
    stubFetch(400, { message: "x" });
    render(<MemorySharePage id="s1" load={pending} />);
    fireEvent.click(
      screen.getByRole("radio", { name: "Everyone in acme.example" }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Save memory" }));
    await screen.findByText(
      "Someone you picked isn't a member of this organization.",
    );
  });

  it("cancels", async () => {
    stubFetch(204);
    render(<MemorySharePage id="s1" load={pending} />);
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await screen.findByText("Cancelled. Nothing was saved.");
  });

  it("says already saving on 409, then refetches", async () => {
    const fn = vi
      .fn()
      .mockResolvedValueOnce(new Response("{}", { status: 409 }))
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({ status: "committed", uri: "u", org: pending.org }),
          { status: 200 },
        ),
      );
    vi.stubGlobal("fetch", fn);
    render(<MemorySharePage id="s1" load={pending} />);
    fireEvent.click(
      screen.getByRole("radio", { name: "Everyone in acme.example" }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Save memory" }));
    await screen.findByText(
      "Saved. You can close this tab and return to your assistant.",
    );
    await waitFor(() => expect(fn).toHaveBeenCalledTimes(2));
  });

  it("shows the expired copy", () => {
    render(<MemorySharePage id="s1" load={{ kind: "expired" }} />);
    screen.getByText(
      "This link has expired; ask your assistant to save the memory again.",
    );
  });

  it("shows no content when forbidden", () => {
    const { container } = render(
      <MemorySharePage id="s1" load={{ kind: "forbidden" }} />,
    );
    screen.getByText("This memory belongs to someone else.");
    expect(container.textContent).not.toContain("Standup");
  });

  it("shows saved for an already committed stage", () => {
    render(
      <MemorySharePage
        id="s1"
        load={{ kind: "committed", org: pending.org }}
      />,
    );
    screen.getByText(
      "Saved. You can close this tab and return to your assistant.",
    );
  });
});
