import { useForm } from "@inertiajs/react";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { mockInertia } from "@/test/inertia";
import Member from "./member";

vi.mock("@inertiajs/react", () => ({
  Head: () => null,
  useForm: vi.fn(),
  usePage: vi.fn(),
}));

afterEach(() => {
  cleanup();
  vi.mocked(useForm).mockReset();
});

describe("authorize/member", () => {
  it("leaves an empty handle to the server's message", () => {
    const message = "Enter your handle.";
    mockInertia({ handle: message });
    render(
      <Member
        request="req-1"
        orgProfile={{ displayName: "Acme" }}
        clientName="Example"
        clientUri=""
        logoUri=""
      />,
    );

    expect(screen.getByText(message)).toBeTruthy();
    // Not required in the browser, so an empty submit reaches pear.
    expect(screen.getByLabelText("Handle").hasAttribute("required")).toBe(
      false,
    );
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    const form = vi.mocked(useForm).mock.results[0]?.value;
    expect(form.post).toHaveBeenCalledWith("/ui/authorize/member");
  });

  it("says where the answer goes", () => {
    mockInertia();
    render(
      <Member
        request="req-1"
        orgProfile={{ displayName: "Acme" }}
        clientName="Example"
        clientUri=""
        logoUri=""
        redirectTarget="app.example"
      />,
    );

    expect(
      screen.getByText("You'll be sent to app.example when you finish."),
    ).toBeTruthy();
  });
});
