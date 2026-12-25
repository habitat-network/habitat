import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import Choose from "./choose";

vi.mock("@inertiajs/react", () => ({
  Head: () => null,
}));

afterEach(() => {
  cleanup();
});

describe("session/choose", () => {
  it("links to the page as each account, and to sign-in for another", () => {
    render(
      <Choose
        accounts={[
          {
            did: "did:plc:alice",
            handle: "alice.example.com",
            href: "/ui/next?login_hint=did%3Aplc%3Aalice",
          },
          {
            did: "did:plc:bob",
            handle: "bob.example.com",
            href: "/ui/next?login_hint=did%3Aplc%3Abob",
          },
        ]}
        another="/ui/session/sign-in?return=%2Fui%2Fnext"
      />,
    );

    const hrefOf = (name: string) =>
      screen.getByRole("link", { name }).getAttribute("href");
    expect(hrefOf("alice.example.com")).toBe(
      "/ui/next?login_hint=did%3Aplc%3Aalice",
    );
    expect(hrefOf("bob.example.com")).toBe(
      "/ui/next?login_hint=did%3Aplc%3Abob",
    );
    expect(hrefOf("Use another account")).toBe(
      "/ui/session/sign-in?return=%2Fui%2Fnext",
    );
  });
});
