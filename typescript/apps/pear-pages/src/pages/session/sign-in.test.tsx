import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { mockInertia } from "@/test/inertia";
import SignIn from "./sign-in";

vi.mock("@inertiajs/react", () => ({
  Head: () => null,
  useForm: vi.fn(),
  usePage: vi.fn(),
}));

afterEach(() => {
  cleanup();
});

describe("session/sign-in", () => {
  it("prefills the hint and shows the server's handle error", () => {
    const message = "That's a group. Sign in with your own account.";
    mockInertia({ handle: message });
    render(<SignIn return="/" loginHint="alice.example" signedInAs="" />);

    expect(screen.getByText(message)).toBeTruthy();
    expect((screen.getByLabelText("Handle") as HTMLInputElement).value).toBe(
      "alice.example",
    );
    expect(screen.queryByText(/You're signed in as/)).toBeNull();
  });

  it("says who is signed in now", () => {
    mockInertia();
    render(<SignIn return="/" loginHint="" signedInAs="bob.example" />);
    expect(screen.getByText("bob.example")).toBeTruthy();
  });
});
