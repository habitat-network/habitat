import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { mockInertia } from "@/test/inertia";
import McpLogin from "./mcp";

vi.mock("@inertiajs/react", () => ({
  Head: () => null,
  useForm: vi.fn(),
  usePage: vi.fn(),
}));

afterEach(() => {
  cleanup();
});

describe("login/mcp", () => {
  it("shows the server's handle error", () => {
    const message =
      "Couldn't sign in with that handle. Check it and try again.";
    mockInertia({ handle: message });
    render(<McpLogin request="req-1" clientName="Claude" loginHint="" />);

    expect(screen.getByText(message)).toBeTruthy();
    // Not required in the browser: an empty submit must reach pear, whose
    // "Enter your handle." message shows beside the field.
    const handle = screen.getByPlaceholderText("alice.example.com");
    expect(handle.hasAttribute("required")).toBe(false);
    expect(screen.getByRole("button", { name: "Continue" })).toBeTruthy();
  });
});
