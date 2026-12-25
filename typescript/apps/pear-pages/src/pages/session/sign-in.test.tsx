import { useForm } from "@inertiajs/react";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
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
  vi.mocked(useForm).mockReset();
});

describe("session/sign-in", () => {
  it("prefills the handle and submits it with the return path", () => {
    mockInertia();
    render(<SignIn return="/ui/next" loginHint="alice.example.com" />);

    const handle = screen.getByLabelText("Handle") as HTMLInputElement;
    expect(handle.value).toBe("alice.example.com");
    expect(useForm).toHaveBeenCalledWith({
      return: "/ui/next",
      handle: "alice.example.com",
    });

    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    const form = vi.mocked(useForm).mock.results[0]?.value;
    expect(form.post).toHaveBeenCalledWith("/ui/session/sign-in");
  });

  it("shows the server's handle error", () => {
    const message =
      "We couldn't find that account. Check the handle and try again.";
    mockInertia({ handle: message });
    render(<SignIn return="/" loginHint="" />);

    expect(screen.getByText(message)).toBeTruthy();
  });
});
