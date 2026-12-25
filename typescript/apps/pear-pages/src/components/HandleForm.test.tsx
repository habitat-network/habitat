import { useForm } from "@inertiajs/react";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { mockInertia } from "@/test/inertia";
import { HandleForm } from "./HandleForm";

vi.mock("@inertiajs/react", () => ({
  useForm: vi.fn(),
  usePage: vi.fn(),
}));

afterEach(() => {
  cleanup();
  vi.mocked(useForm).mockReset();
});

function renderForm(children?: string) {
  render(
    <HandleForm
      action="/sign-in"
      fields={{ request: "req-1" }}
      defaultHandle="alice.example.com"
    >
      {children}
    </HandleForm>,
  );
}

describe("HandleForm", () => {
  it("prefills the handle and posts it with the fields", () => {
    mockInertia();
    renderForm();

    const handle = screen.getByLabelText("Handle") as HTMLInputElement;
    expect(handle.value).toBe("alice.example.com");
    // Not required in the browser, so an empty submit gets pear's message.
    expect(handle.hasAttribute("required")).toBe(false);
    expect(useForm).toHaveBeenCalledWith({
      request: "req-1",
      handle: "alice.example.com",
    });

    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    const form = vi.mocked(useForm).mock.results[0]?.value;
    expect(form.post).toHaveBeenCalledWith("/sign-in");
  });

  it("shows the server's handle error", () => {
    mockInertia({ handle: "Enter your handle." });
    renderForm();

    expect(screen.getByText("Enter your handle.")).toBeTruthy();
    const handle = screen.getByLabelText("Handle");
    expect(handle.getAttribute("aria-invalid")).toBe("true");
  });

  it("shows its children above the button", () => {
    mockInertia();
    renderForm("A note");

    const note = screen.getByText("A note", { exact: false });
    const button = screen.getByRole("button", { name: "Continue" });
    expect(
      note.compareDocumentPosition(button) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
  });

  it("is disabled while sending", () => {
    mockInertia();
    const idle = vi.mocked(useForm).getMockImplementation() as unknown as (
      data: object,
    ) => object;
    vi.mocked(useForm).mockImplementation(((data: object) => ({
      ...idle(data),
      processing: true,
    })) as unknown as typeof useForm);
    renderForm();

    const button = screen.getByRole("button", { name: "Signing in..." });
    expect(button.closest("fieldset")?.disabled).toBe(true);
  });
});
