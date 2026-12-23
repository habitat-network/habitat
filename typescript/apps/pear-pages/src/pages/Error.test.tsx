import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import ErrorView from "./Error";

vi.mock("@inertiajs/react", () => ({ Head: () => null }));

afterEach(() => {
  cleanup();
});

const error = { status: 409, message: "This connector isn't set up." };

describe("Error", () => {
  it("links to the client page when pear offers one", () => {
    const href = "/ui/connections/client?provider=slack.com";
    render(<ErrorView error={error} clientPage={href} />);
    expect(
      screen
        .getByRole("link", { name: "Set up the organization's own app" })
        .getAttribute("href"),
    ).toBe(href);
  });

  it("shows only the message otherwise", () => {
    render(<ErrorView error={error} />);
    expect(screen.getByText(error.message)).toBeTruthy();
    expect(screen.queryByRole("link")).toBeNull();
  });
});
