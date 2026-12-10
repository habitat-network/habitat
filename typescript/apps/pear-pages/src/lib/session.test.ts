import { afterEach, describe, expect, it, vi } from "vitest";
import { fetchSession, isSafeReturnTo, signInUrl } from "./session";

function mockFetch(status: number, body: unknown) {
  const fn = vi.fn(async () => new Response(JSON.stringify(body), { status }));
  vi.stubGlobal("fetch", fn);
  return fn;
}

afterEach(() => vi.unstubAllGlobals());

describe("fetchSession", () => {
  it("returns the body on 200", async () => {
    const fn = mockFetch(200, { did: "did:plc:a", handle: "a.example" });
    await expect(fetchSession()).resolves.toEqual({
      did: "did:plc:a",
      handle: "a.example",
    });
    expect(fn).toHaveBeenCalledWith("/ui-api/session", expect.anything());
  });

  it("returns null on 401", async () => {
    mockFetch(401, { error: "Unauthorized", message: "not signed in" });
    await expect(fetchSession()).resolves.toBeNull();
  });

  it("rejects on 500", async () => {
    mockFetch(500, { error: "ServerError", message: "boom" });
    await expect(fetchSession()).rejects.toThrow();
  });
});

describe("signInUrl", () => {
  it("encodes return_to", () => {
    expect(signInUrl("/ui/memory/share?id=a b")).toBe(
      "/ui/login/session?return_to=%2Fui%2Fmemory%2Fshare%3Fid%3Da%20b",
    );
  });
});

describe("isSafeReturnTo", () => {
  it.each(["/ui/", "/ui/a/b?x=1", "/ui/a/", "/ui/a?next=/../x"])(
    "accepts %s",
    (p) => expect(isSafeReturnTo(p)).toBe(true),
  );
  it.each([
    "/ui/../x",
    "/ui/%2e%2e/x",
    "/ui/%2E/x",
    "/ui/./x",
    "/ui//x",
    "/ui/a#b",
    "/ui/a\\b",
    "//evil.com",
    "/oauth/x",
    "/ui",
    "/ui/%zz",
    "/ui/a\nb",
  ])("rejects %s", (p) => expect(isSafeReturnTo(p)).toBe(false));

  it("signInUrl throws on unsafe input", () => {
    expect(() => signInUrl("/ui/../x")).toThrow();
  });
});
