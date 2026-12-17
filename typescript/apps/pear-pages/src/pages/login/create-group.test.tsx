import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { mockInertia } from "@/test/inertia";
import CreateGroup from "./create-group";

vi.mock("@inertiajs/react", () => ({
  Head: () => null,
  useForm: vi.fn(),
  usePage: vi.fn(),
}));

afterEach(() => {
  cleanup();
});

const props = {
  request: "req-1",
  clientName: "Example",
  clientUri: "https://example.com",
  logoUri: "",
};

describe("login/create-group", () => {
  it("shows field errors under their fields", () => {
    const message = "That handle is taken. Try another one.";
    mockInertia({ handle: message });
    render(<CreateGroup {...props} creator="" creatorFixed={false} />);

    const handle = screen.getByLabelText("Group handle");
    const field = handle.closest("[data-slot=field]");
    expect(field?.textContent).toContain(message);
    expect(handle.getAttribute("aria-invalid")).toBe("true");
    // Only the handle field has an error.
    expect(
      screen.getByLabelText("Group name").getAttribute("aria-invalid"),
    ).toBe("false");
  });

  it("locks the creator field when creatorFixed", () => {
    mockInertia();
    render(<CreateGroup {...props} creator="alice.example.com" creatorFixed />);

    const creator = screen.getByLabelText<HTMLInputElement>("Your handle");
    expect(creator.readOnly).toBe(true);
    expect(creator.value).toBe("alice.example.com");
  });
});
