import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { mockInertia } from "@/test/inertia";
import OpensocialLogin from "./opensocial";

vi.mock("@inertiajs/react", () => ({
  Head: () => null,
  useForm: vi.fn(),
  usePage: vi.fn(),
}));

afterEach(() => {
  cleanup();
});

describe("login/opensocial", () => {
  it("leaves an empty handle to the server's message", () => {
    const message = "Enter your handle.";
    mockInertia({ handle: message });
    render(
      <OpensocialLogin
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
  });
});
