import { useForm } from "@inertiajs/react";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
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
  vi.mocked(useForm).mockReset();
});

const props = {
  request: "req-1",
  clientName: "Example",
  clientUri: "https://example.com",
  logoUri: "",
};

describe("authorize/create-group", () => {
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

  it("says where the answer goes", () => {
    mockInertia();
    render(<CreateGroup {...props} redirectTarget="app.example" />);

    expect(
      screen.getByText("You'll be sent to app.example when you finish."),
    ).toBeTruthy();
  });

  it("posts to its own URL", () => {
    mockInertia();
    render(<CreateGroup {...props} creator="" creatorFixed={false} />);

    const button = screen.getByRole("button", { name: "Create group" });
    fireEvent.submit(button.closest("form")!);
    const form = vi.mocked(useForm).mock.results[0]?.value;
    expect(form.post).toHaveBeenCalledWith("/ui/authorize/create-group");
  });
});
