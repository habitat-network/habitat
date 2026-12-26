import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
} from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { mockPage, spyPost } from "@/test/inertia";
import { HandleForm } from "./HandleForm";

vi.mock("@inertiajs/react", async (importActual) => ({
  ...(await importActual<typeof import("@inertiajs/react")>()),
  usePage: vi.fn(),
}));

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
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
  it("prefills the handle and posts what was typed with the fields", () => {
    mockPage();
    const post = spyPost();
    renderForm();

    const handle = screen.getByLabelText("Handle") as HTMLInputElement;
    expect(handle.value).toBe("alice.example.com");
    // Not required in the browser, so an empty submit gets pear's message.
    expect(handle.hasAttribute("required")).toBe(false);

    fireEvent.change(handle, { target: { value: "bob.example.com" } });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(post).toHaveBeenCalledExactlyOnceWith(
      "/sign-in",
      { request: "req-1", handle: "bob.example.com" },
      expect.anything(),
    );
  });

  it("shows the server's handle error", () => {
    mockPage({ handle: "Enter your handle." });
    renderForm();

    expect(screen.getByText("Enter your handle.")).toBeTruthy();
    const handle = screen.getByLabelText("Handle");
    expect(handle.getAttribute("aria-invalid")).toBe("true");
  });

  it("shows its children above the button", () => {
    mockPage();
    renderForm("A note");

    const note = screen.getByText("A note", { exact: false });
    const button = screen.getByRole("button", { name: "Continue" });
    expect(
      note.compareDocumentPosition(button) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
  });

  it("is disabled while sending", () => {
    mockPage();
    const post = spyPost();
    renderForm();

    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    const visit = post.mock.calls[0]?.[2];
    act(() => void visit?.onStart?.({} as never));
    const button = screen.getByRole("button", { name: "Signing in..." });
    expect(button.closest("fieldset")?.disabled).toBe(true);

    act(() => void visit?.onFinish?.({} as never));
    expect(button.closest("fieldset")?.disabled).toBe(false);
  });
});
