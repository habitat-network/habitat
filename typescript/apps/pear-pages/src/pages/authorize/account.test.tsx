import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { mockPage, spyPost } from "@/test/inertia";
import Account from "./account";

vi.mock("@inertiajs/react", async (importActual) => ({
  ...(await importActual<typeof import("@inertiajs/react")>()),
  Head: () => null,
  usePage: vi.fn(),
}));

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("authorize/account", () => {
  it("prefills the handle and submits it with the request", () => {
    mockPage();
    const post = spyPost();
    render(
      <Account
        request="req-1"
        clientName="Claude"
        loginHint="alice.example.com"
      />,
    );

    expect(screen.getByLabelText<HTMLInputElement>("Handle").value).toBe(
      "alice.example.com",
    );
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(post).toHaveBeenCalledExactlyOnceWith(
      "/ui/authorize/account",
      { request: "req-1", handle: "alice.example.com" },
      expect.anything(),
    );
  });

  it.each([
    ["Claude", "Claude wants to connect to your Habitat data."],
    ["", "An application wants to connect to your Habitat data."],
  ])("names the app %j", (clientName, line) => {
    mockPage();
    render(<Account request="req-1" clientName={clientName} loginHint="" />);

    expect(document.body.textContent).toContain(
      `${line} Enter your handle to sign in.`,
    );
  });

  it("shows the server's handle error", () => {
    const message =
      "Couldn't sign in with that handle. Check it and try again.";
    mockPage({ handle: message });
    render(<Account request="req-1" clientName="Claude" loginHint="" />);

    expect(screen.getByText(message)).toBeTruthy();
    // Not required in the browser: an empty submit must reach pear, whose
    // "Enter your handle." message shows beside the field.
    const handle = screen.getByPlaceholderText("alice.example.com");
    expect(handle.hasAttribute("required")).toBe(false);
    expect(screen.getByRole("button", { name: "Continue" })).toBeTruthy();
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
    mockPage();
    render(
      <Account
        request="req-1"
        clientName="Claude"
        loginHint=""
        redirectTarget={redirectTarget}
      />,
    );

    expect(screen.queryByText(/^You'll be sent to/)?.textContent ?? null).toBe(
      line,
    );
  });
});
