import { cleanup, render } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import ConsentPage from "./consent";

vi.mock("@inertiajs/react", () => ({
  Head: () => null,
}));

afterEach(() => {
  cleanup();
});

// hiddenValue returns the value of the form's hidden input called name.
function hiddenValue(container: HTMLElement, name: string) {
  const input = container.querySelector<HTMLInputElement>(
    `input[type=hidden][name="${name}"]`,
  );
  expect(input, `hidden input ${name}`).toBeTruthy();
  return input?.value;
}

describe("login/consent", () => {
  it("posts the request and the session's CSRF token", () => {
    const { container } = render(
      <ConsentPage
        request="req-1"
        csrfToken="tok-1"
        scopes={["atproto"]}
        clientId="https://app.example/client-metadata.json"
        clientName="Example"
        clientUri=""
        logoUri=""
        tosUri=""
        policyUri=""
      />,
    );

    const form = container.querySelector("form");
    expect(form?.getAttribute("action")).toBe("/oauth/consent");
    expect(hiddenValue(container, "_token")).toBe("tok-1");
    expect(hiddenValue(container, "request")).toBe("req-1");
  });
});
