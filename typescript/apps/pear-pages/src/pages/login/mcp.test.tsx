import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { mockPage } from "@/test/inertia";
import McpLogin from "./mcp";

vi.mock("@inertiajs/react", async (importActual) => ({
  ...(await importActual<typeof import("@inertiajs/react")>()),
  Head: () => null,
  usePage: vi.fn(),
}));

afterEach(() => {
  cleanup();
});

describe("login/mcp", () => {
  it("shows the server's handle error", () => {
    const message =
      "Couldn't sign in with that handle. Check it and try again.";
    mockPage({ handle: message });
    render(<McpLogin request="req-1" clientName="Claude" loginHint="" />);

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
      <McpLogin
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
