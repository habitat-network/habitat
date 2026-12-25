import { useForm } from "@inertiajs/react";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { mockInertia } from "@/test/inertia";
import Account from "./account";

vi.mock("@inertiajs/react", () => ({
  Head: () => null,
  useForm: vi.fn(),
  usePage: vi.fn(),
}));

afterEach(() => {
  cleanup();
  vi.mocked(useForm).mockReset();
});

describe("authorize/account", () => {
  it("prefills the handle and submits it with the request", () => {
    mockInertia();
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
    expect(useForm).toHaveBeenCalledWith({
      request: "req-1",
      handle: "alice.example.com",
    });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    const form = vi.mocked(useForm).mock.results[0]?.value;
    expect(form.post).toHaveBeenCalledWith("/ui/authorize/account");
  });

  it.each([
    ["Claude", "Claude wants to connect to your Habitat data."],
    ["", "An application wants to connect to your Habitat data."],
  ])("names the app %j", (clientName, line) => {
    mockInertia();
    render(<Account request="req-1" clientName={clientName} loginHint="" />);

    expect(document.body.textContent).toContain(
      `${line} Enter your handle to sign in.`,
    );
  });

  it("shows the server's handle error", () => {
    const message =
      "Couldn't sign in with that handle. Check it and try again.";
    mockInertia({ handle: message });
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
    mockInertia();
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
