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
  it("shows the heading and message pear sends", () => {
    render(<DonePage heading="Cancelled" message="You can close this tab." />);
    expect(screen.getByRole("heading", { name: "Cancelled" })).toBeTruthy();
    expect(screen.getByText("You can close this tab.")).toBeTruthy();
  });
});
