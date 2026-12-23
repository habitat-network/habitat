import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import DonePage from "./done";

vi.mock("@inertiajs/react", () => ({
  Head: () => null,
}));

afterEach(() => {
  cleanup();
});

describe("connections/done", () => {
  it("shows the message", () => {
    render(<DonePage message="You can close this tab." />);
    expect(screen.getByRole("heading", { name: "Done" })).toBeTruthy();
    expect(screen.getByText("You can close this tab.")).toBeTruthy();
  });
});
