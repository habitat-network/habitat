import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import DisambiguatePage from "./disambiguate";

vi.mock("@inertiajs/react", () => ({
  Head: () => null,
}));

afterEach(() => {
  cleanup();
});

describe("login/disambiguate", () => {
  it("re-issues the request to /oauth/authorize with the entered handle", () => {
    const { container } = render(<DisambiguatePage request="req-1" />);

    expect(container.querySelector("form")?.getAttribute("action")).toBe(
      "/oauth/authorize",
    );
    const requestURI = container.querySelector<HTMLInputElement>(
      "input[type=hidden][name=request_uri]",
    );
    expect(requestURI?.value).toBe("req-1");
    // pear reads the handle from the disambiguation parameter.
    expect(screen.getByLabelText("Handle").getAttribute("name")).toBe(
      "disambiguation",
    );
  });
});
