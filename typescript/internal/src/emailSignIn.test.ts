import { describe, expect, it, vi } from "vitest";
import { authorizeUrlFor } from "./emailSignIn";

const PEAR = "https://pear.test";
const pushed = () =>
  Promise.resolve(new URL(`${PEAR}/oauth/authorize?request_uri=abc`));

// Shaped like the OAuth client's error around the identity resolver's.
const resolverError = (xrpcError: string) =>
  new Error("Failed to resolve identity", {
    cause: Object.assign(new Error("no"), { xrpcError }),
  });

describe("authorizeUrlFor", () => {
  it("leaves a handle's sign-in alone", async () => {
    const authorize = vi.fn(pushed);
    const url = await authorizeUrlFor(authorize, PEAR, "alice.test");
    expect(authorize.mock.calls).toEqual([["alice.test"]]);
    expect(url.searchParams.has("login_hint")).toBe(false);
  });

  it("names the email someone typed", async () => {
    const authorize = vi.fn(pushed);
    const url = await authorizeUrlFor(authorize, PEAR, "alice@acme.com");
    expect(authorize.mock.calls).toEqual([["alice@acme.com"]]);
    expect(url.searchParams.get("login_hint")).toBe("alice@acme.com");
    expect(url.searchParams.get("request_uri")).toBe("abc");
  });

  it("sends an email without an identity yet to pear to sign in", async () => {
    const authorize = vi
      .fn(pushed)
      .mockRejectedValueOnce(resolverError("EmailNotProvisioned"));
    const url = await authorizeUrlFor(authorize, PEAR, "alice@acme.com");
    expect(authorize.mock.calls).toEqual([["alice@acme.com"], [PEAR]]);
    expect(url.searchParams.get("login_hint")).toBe("alice@acme.com");
  });

  it("fails for an email that can't sign in", async () => {
    const error = resolverError("DidNotFound");
    const authorize = vi.fn(pushed).mockRejectedValueOnce(error);
    await expect(
      authorizeUrlFor(authorize, PEAR, "sam@gmail.com"),
    ).rejects.toBe(error);
    expect(authorize).toHaveBeenCalledOnce();
  });
});
