import { afterEach, describe, expect, it, vi } from "vitest";
import { cancelShare, commitShare, fetchShare } from "./memoryShare";

afterEach(() => vi.unstubAllGlobals());

function stubFetch(status: number, body?: unknown) {
  const fn = vi.fn(
    async () =>
      new Response(body === undefined ? null : JSON.stringify(body), {
        status,
      }),
  );
  vi.stubGlobal("fetch", fn);
  return fn;
}

describe("fetchShare", () => {
  it("maps 404 to expired", async () => {
    stubFetch(404, { error: "NotFound" });
    expect(await fetchShare("s1")).toEqual({ kind: "expired" });
  });

  it("maps 403 to forbidden", async () => {
    stubFetch(403, { error: "Forbidden" });
    expect(await fetchShare("s1")).toEqual({ kind: "forbidden" });
  });

  it("returns a pending stage", async () => {
    const fn = stubFetch(200, {
      status: "pending",
      draft: { title: "T", content: "C" },
      org: { did: "did:plc:o", name: "acme.example" },
      members: [{ did: "did:plc:a", handle: "a.example" }],
    });
    expect(await fetchShare("a b")).toEqual({
      kind: "pending",
      draft: { title: "T", content: "C" },
      org: { did: "did:plc:o", name: "acme.example" },
      members: [{ did: "did:plc:a", handle: "a.example" }],
    });
    expect(fn).toHaveBeenCalledWith(
      "/ui-api/memory/share?id=a%20b",
      expect.anything(),
    );
  });

  it("returns a committed stage", async () => {
    stubFetch(200, {
      status: "committed",
      uri: "at:space/x",
      org: { did: "did:plc:o", name: "acme.example" },
    });
    expect(await fetchShare("s1")).toEqual({
      kind: "committed",
      org: { did: "did:plc:o", name: "acme.example" },
    });
  });

  it("throws on other statuses", async () => {
    stubFetch(500);
    await expect(fetchShare("s1")).rejects.toThrow();
  });
});

describe("commitShare", () => {
  it("posts the members audience as JSON", async () => {
    const fn = stubFetch(200, { uri: "at:space/x" });
    expect(
      await commitShare("s1", { kind: "members", members: ["did:plc:a"] }),
    ).toEqual({ kind: "saved" });
    expect(fn).toHaveBeenCalledWith("/ui-api/memory/share", {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({
        id: "s1",
        audience: { kind: "members", members: ["did:plc:a"] },
      }),
    });
  });

  it("omits members for other kinds", async () => {
    const fn = stubFetch(200, { uri: "at:space/x" });
    await commitShare("s1", { kind: "private" });
    const init = (fn.mock.calls[0] as unknown as [string, RequestInit])[1];
    expect(JSON.parse(init.body as string)).toEqual({
      id: "s1",
      audience: { kind: "private" },
    });
  });

  it.each([
    [409, "conflict"],
    [404, "expired"],
    [403, "forbidden"],
    [401, "unauthorized"],
  ])("maps %i to %s", async (status, kind) => {
    stubFetch(status, { error: "x" });
    expect(await commitShare("s1", { kind: "everyone" })).toEqual({ kind });
  });

  it("maps 400 to invalid", async () => {
    stubFetch(400, { error: "InvalidRequest", message: "x" });
    expect(await commitShare("s1", { kind: "everyone" })).toEqual({
      kind: "invalid",
    });
  });

  it("throws on other statuses", async () => {
    stubFetch(500);
    await expect(commitShare("s1", { kind: "everyone" })).rejects.toThrow();
  });
});

describe("cancelShare", () => {
  it("posts the id as JSON", async () => {
    const fn = stubFetch(204);
    await cancelShare("s1");
    expect(fn).toHaveBeenCalledWith("/ui-api/memory/share/cancel", {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ id: "s1" }),
    });
  });
});
