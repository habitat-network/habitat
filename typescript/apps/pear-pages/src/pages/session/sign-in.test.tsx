import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { mockPage, spyPost } from "@/test/inertia";
import SignIn from "./sign-in";

vi.mock("@inertiajs/react", async (importActual) => ({
  ...(await importActual<typeof import("@inertiajs/react")>()),
  Head: () => null,
  usePage: vi.fn(),
}));

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("session/sign-in", () => {
  it("prefills the handle and submits it with the return path", () => {
    mockPage();
    const post = spyPost();
    render(<SignIn return="/ui/next" loginHint="alice.example.com" />);

    const handle = screen.getByLabelText("Handle") as HTMLInputElement;
    expect(handle.value).toBe("alice.example.com");

    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(post).toHaveBeenCalledExactlyOnceWith(
      "/ui/session/sign-in",
      { return: "/ui/next", handle: "alice.example.com" },
      expect.anything(),
    );
  });

  it("shows the server's handle error", () => {
    const message =
      "We couldn't find that account. Check the handle and try again.";
    mockPage({ handle: message });
    render(<SignIn return="/" loginHint="" />);

    expect(screen.getByText(message)).toBeTruthy();
  });
});
