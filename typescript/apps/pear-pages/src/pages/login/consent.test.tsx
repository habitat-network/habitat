import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { useForm } from "@inertiajs/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { mockInertia } from "@/test/inertia";
import ConsentPage from "./consent";

vi.mock("@inertiajs/react", () => ({
  Head: () => null,
  useForm: vi.fn(),
  usePage: vi.fn(),
}));

afterEach(() => {
  cleanup();
});

describe("login/consent", () => {
  it("posts the request when the user authorizes", () => {
    mockInertia();
    render(
      <ConsentPage
        request="req-1"
        scopes={["atproto"]}
        clientId="https://app.example/client-metadata.json"
        clientName="Example"
        clientUri=""
        logoUri=""
        tosUri=""
        policyUri=""
      />,
    );

    fireEvent.click(screen.getByRole("button", { name: "Authorize" }));

    expect(vi.mocked(useForm)).toHaveBeenCalledWith({ request: "req-1" });
    const form = vi.mocked(useForm).mock.results[0]?.value as {
      post: ReturnType<typeof vi.fn>;
    };
    expect(form.post).toHaveBeenCalledWith("/oauth/consent");
  });
});
