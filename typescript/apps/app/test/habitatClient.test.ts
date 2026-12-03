import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { env } from "cloudflare:workers";
import { setupServer } from "msw/node";
import { http, HttpResponse } from "msw";
import { network } from "api";
import { Effect } from "effect";
import { instanceProxy } from "../src/server/habitatClient";
import { SessionExpired } from "../src/server/effect/errors";
import { makeHabitat } from "../src/server/effect/services";
import { getDb } from "../src/db";

vi.mock("../src/server/oauth", () => import("./fakeOAuth"));

const testEnv = env;

// habitat is the Habitat service as the Durable Objects and requests build
// it, with each call run to a Promise that rejects with its typed failure.
const habitat = () => {
  const service = makeHabitat(testEnv, getDb(testEnv), () => undefined);
  return {
    call: <T>(...args: Parameters<typeof service.call>) =>
      Effect.runPromise(service.call<T>(...args)),
    getBlob: (...args: Parameters<typeof service.getBlob>) =>
      Effect.runPromise(service.getBlob(...args)),
    uploadBlob: (...args: Parameters<typeof service.uploadBlob>) =>
      Effect.runPromise(service.uploadBlob(...args)),
    deleteRelation: (uri: string) =>
      Effect.runPromise(
        service.xrpc(
          "did:plc:member1",
          network.habitat.relationship.deleteRelation.main,
          { body: { uri } },
        ),
      ),
  };
};

describe("Habitat", () => {
  const server = setupServer();
  beforeEach(() => server.listen({ onUnhandledRequest: "error" }));
  afterEach(() => {
    server.resetHandlers();
    server.close();
  });

  it("calls through the DID's own OAuth session, with GET params in the query", async () => {
    let request: Request | undefined;
    server.use(
      http.get(
        "http://pds.test/xrpc/com.atproto.space.listRecords",
        ({ request: r }) => {
          request = r;
          return HttpResponse.json({ records: [] });
        },
      ),
    );
    await habitat().call(
      "did:plc:member1",
      "com.atproto.space.listRecords",
      "GET",
      {
        space: "at:space/did:plc:owner/network.habitat.docs/abc",
        cursor: undefined,
      },
    );
    expect(request?.headers.get("X-Test-Did")).toBe("did:plc:member1");
    expect(new URL(request!.url).searchParams.toString()).toBe(
      new URLSearchParams({
        space: "at:space/did:plc:owner/network.habitat.docs/abc",
      }).toString(),
    );
  });

  it("calls through each DID's own session", async () => {
    let did: string | null = null;
    server.use(
      http.post(
        "http://pds.test/xrpc/network.habitat.relationship.setSpaceRelation",
        ({ request }) => {
          did = request.headers.get("X-Test-Did");
          return HttpResponse.json({ uri: "at://x" });
        },
      ),
    );
    await habitat().call(
      "did:plc:owner",
      "network.habitat.relationship.setSpaceRelation",
      "POST",
      {},
    );
    expect(did).toBe("did:plc:owner");
  });

  it("sends a POST's payload as JSON, with Atproto-Proxy when asked", async () => {
    let body: unknown;
    let proxy: string | null = null;
    server.use(
      http.post(
        "http://pds.test/xrpc/community.opensocial.createSpace",
        async ({ request }) => {
          body = await request.json();
          proxy = request.headers.get("Atproto-Proxy");
          return HttpResponse.json({ uri: "at://x" });
        },
      ),
    );
    const out = await habitat().call<{ uri: string }>(
      "did:plc:member1",
      "community.opensocial.createSpace",
      "POST",
      { org: "did:web:org.example" },
      { proxy: "did:web:org.example" },
    );
    expect(out).toEqual({ uri: "at://x" });
    expect(body).toEqual({ org: "did:web:org.example" });
    expect(proxy).toBe("did:web:org.example#atgrp");
  });

  it("throws with the response body on a non-2xx response", async () => {
    server.use(
      http.post("http://pds.test/xrpc/com.atproto.space.createSpace", () =>
        HttpResponse.json({ error: "SpaceAlreadyExists" }, { status: 400 }),
      ),
    );
    await expect(
      habitat().call(
        "did:plc:member1",
        "com.atproto.space.createSpace",
        "POST",
        {},
      ),
    ).rejects.toMatchObject({
      _tag: "HabitatError",
      status: 400,
      error: "SpaceAlreadyExists",
      message:
        'com.atproto.space.createSpace failed (400): {"error":"SpaceAlreadyExists"}',
    });
  });

  it("rejects with SessionExpired carrying the DID on a 401", async () => {
    server.use(
      http.get("http://pds.test/xrpc/com.atproto.space.listSpaces", () =>
        HttpResponse.json({ error: "InvalidToken" }, { status: 401 }),
      ),
    );
    const err = await habitat()
      .call("did:plc:member1", "com.atproto.space.listSpaces", "GET", {})
      .catch((e: unknown) => e);
    expect(err).toBeInstanceOf(SessionExpired);
    expect((err as SessionExpired).did).toBe("did:plc:member1");
  });

  it("getBlob reads a blob from the DID's own space repo as the DID", async () => {
    server.use(
      http.get(
        "http://pds.test/xrpc/com.atproto.space.getBlob",
        ({ request }) => {
          const params = new URL(request.url).searchParams;
          expect(params.get("space")).toBe("at:space/did:web:org/t/k");
          expect(params.get("repo")).toBe("did:web:org");
          expect(params.get("cid")).toBe("bafkcode");
          return new HttpResponse(new Uint8Array([7, 8]));
        },
      ),
    );
    await expect(
      habitat().getBlob(
        "did:web:org",
        "at:space/did:web:org/t/k",
        "did:web:org",
        "bafkcode",
      ),
    ).resolves.toEqual(new Uint8Array([7, 8]));
  });

  it("uploadBlob rejects with SessionExpired on a 401", async () => {
    server.use(
      http.post(
        "http://pds.test/xrpc/com.atproto.repo.uploadBlob",
        () => new HttpResponse(null, { status: 401 }),
      ),
    );
    await expect(
      habitat().uploadBlob(
        "did:plc:member1",
        new Uint8Array([1]),
        "application/octet-stream",
      ),
    ).rejects.toBeInstanceOf(SessionExpired);
  });

  // Regression test: a procedure with no output schema (e.g.
  // network.habitat.relationship.deleteRelation) returns an empty 200 body.
  // call() used to do an unconditional res.json(), which throws "Unexpected
  // end of JSON input" on an empty body — surfaced live as "Couldn't remove
  // access: Unexpected end of JSON input" when deleteRelation's caller
  // ignores the return value, exactly as it's meant to.
  it("does not throw on a 200 response with an empty body", async () => {
    server.use(
      http.post(
        "http://pds.test/xrpc/network.habitat.relationship.deleteRelation",
        () => new HttpResponse(null, { status: 200 }),
      ),
    );
    await expect(
      habitat().call(
        "did:plc:member1",
        "network.habitat.relationship.deleteRelation",
        "POST",
        { uri: "at:space/did:plc:owner/network.habitat.docs/abc/rel/xyz" },
      ),
    ).resolves.toBeUndefined();
    // The same through the typed client, as the sharing paths call it.
    await expect(
      habitat().deleteRelation(
        "at:space/did:plc:owner/network.habitat.docs/abc/rel/xyz",
      ),
    ).resolves.toBeUndefined();
  });

  it("uploadBlob POSTs raw bytes to com.atproto.repo.uploadBlob and returns the blob ref", async () => {
    server.use(
      http.post(
        "http://pds.test/xrpc/com.atproto.repo.uploadBlob",
        async ({ request }) => {
          const buf = await request.arrayBuffer();
          expect(new Uint8Array(buf)).toEqual(new Uint8Array([1, 2, 3]));
          expect(request.headers.get("content-type")).toBe(
            "application/octet-stream",
          );
          return HttpResponse.json({
            blob: { ref: "bafy123" },
            cid: "bafy123",
          });
        },
      ),
    );
    const out = await habitat().uploadBlob(
      "did:plc:member1",
      new Uint8Array([1, 2, 3]),
      "application/octet-stream",
    );
    expect(out.cid).toBe("bafy123");
  });
});

describe("instanceProxy", () => {
  const env = { APP_HABITAT_URL: "https://pear.example" };
  const at = (issuer: string) =>
    ({ serverMetadata: { issuer } }) as Parameters<typeof instanceProxy>[0];

  it("routes a Habitat method from another PDS to the instance", () => {
    expect(
      instanceProxy(
        at("https://pds.example"),
        env,
        "network.habitat.mcp.listServers",
      ),
    ).toBe("did:web:pear.example#atgrp");
  });

  it("leaves a session with the instance itself alone", () => {
    expect(
      instanceProxy(
        at("https://pear.example/"),
        env,
        "network.habitat.mcp.listServers",
      ),
    ).toBeUndefined();
  });

  it("leaves methods the PDS serves itself alone", () => {
    expect(
      instanceProxy(
        at("https://pds.example"),
        env,
        "com.atproto.space.putRecord",
      ),
    ).toBeUndefined();
  });
});
