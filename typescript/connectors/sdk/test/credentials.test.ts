import { describe, expect, it } from "vitest";

import {
  ConnectionUnavailable,
  proxySource,
  sourceFetch,
  verifySourceWebhook,
} from "../src/credentials.ts";
import { PearError, type FetchHandler } from "../src/pear.ts";

/** A pear that records each call and answers with reply. */
function stubPear(reply: (nsid: string, input: any) => { status: number; body: unknown }) {
  const calls: { nsid: string; input: any; headers: Headers }[] = [];
  const pear: FetchHandler = async (path, init) => {
    const nsid = path.replace("/xrpc/", "");
    const input = JSON.parse(String(init.body));
    calls.push({ nsid, input, headers: new Headers(init.headers) });
    const { status, body } = reply(nsid, input);
    return Response.json(body, { status });
  };
  return { pear, calls };
}

describe("proxySource", () => {
  it("names the connection and passes the request as data; the caller sends no credential", async () => {
    const { pear, calls } = stubPear(() => ({
      status: 200,
      body: { status: 200, headers: [{ name: "content-type", value: "application/json" }], body: "{\"users\":[]}" },
    }));
    const fetchSource = sourceFetch((req) => proxySource(pear, "conn1", req));
    const res = await fetchSource("/api/users?cursor=2", { headers: { accept: "application/json" } });
    expect(res.status).toBe(200);
    expect(await res.json()).toEqual({ users: [] });
    expect(calls).toHaveLength(1);
    expect(calls[0]!.nsid).toBe("network.habitat.credential.proxy");
    expect(calls[0]!.input).toEqual({
      connection: "conn1",
      method: "GET",
      path: "/api/users?cursor=2",
      headers: [{ name: "accept", value: "application/json" }],
    });
    expect(calls[0]!.headers.get("authorization")).toBeNull();
  });

  it("keeps the source's 429 and Retry-After", async () => {
    const { pear } = stubPear(() => ({
      status: 200,
      body: { status: 429, headers: [{ name: "retry-after", value: "7" }], body: "" },
    }));
    const res = await sourceFetch((req) => proxySource(pear, "c", req))("/api/users");
    expect(res.status).toBe(429);
    expect(res.headers.get("retry-after")).toBe("7");
  });

  it("asks for a base64 body when binary, and sourceFetch decodes it to bytes", async () => {
    const { pear, calls } = stubPear(() => ({
      status: 200,
      body: { status: 200, headers: [], body: "/wCA", encoding: "base64" },
    }));
    const res = await sourceFetch((req) => proxySource(pear, "c", req))("/api/file", { binary: true });
    expect(calls[0]!.input.responseEncoding).toBe("base64");
    expect(new Uint8Array(await res.arrayBuffer())).toEqual(new Uint8Array([0xff, 0x00, 0x80]));
  });

  it("asks for text by default and leaves a text body alone", async () => {
    const { pear, calls } = stubPear(() => ({
      status: 200,
      body: { status: 200, headers: [], body: "hello", encoding: "text" },
    }));
    const res = await sourceFetch((req) => proxySource(pear, "c", req))("/api/x");
    expect(calls[0]!.input).not.toHaveProperty("responseEncoding");
    expect(await res.text()).toBe("hello");
  });

  it("a refused use is ConnectionUnavailable; another pear error is a PearError", async () => {
    const refused = stubPear(() => ({
      status: 400,
      body: { error: "ConnectionUnavailable", message: "credentials: denied" },
    }));
    await expect(proxySource(refused.pear, "c", { path: "/", method: "GET", headers: {} })).rejects.toBeInstanceOf(
      ConnectionUnavailable,
    );
    const broken = stubPear(() => ({ status: 401, body: { error: "SessionUnavailable" } }));
    await expect(proxySource(broken.pear, "c", { path: "/", method: "GET", headers: {} })).rejects.toBeInstanceOf(
      PearError,
    );
  });
});

describe("verifySourceWebhook", () => {
  it("sends the raw body and headers and reads pear's answer", async () => {
    const { pear, calls } = stubPear((_, input) => ({
      status: 200,
      body: { valid: input.body === "{\"a\":1}" },
    }));
    expect(await verifySourceWebhook(pear, "c", "{\"a\":1}", { "x-fake-signature": "sha256=ab" })).toBe(true);
    expect(await verifySourceWebhook(pear, "c", "{\"a\":2}", {})).toBe(false);
    expect(calls[0]!.input).toEqual({
      connection: "c",
      body: "{\"a\":1}",
      headers: [{ name: "x-fake-signature", value: "sha256=ab" }],
    });
  });
});
