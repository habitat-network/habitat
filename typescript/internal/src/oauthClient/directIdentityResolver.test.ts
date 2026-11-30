import { afterEach, describe, expect, it, vi } from "vitest";
import { DirectIdentityResolver } from "./directIdentityResolver";

const DID = "did:plc:abc123";
const doc = (id: string, handle: string) => ({
  id,
  alsoKnownAs: [`at://${handle}`],
  service: [],
});

// stubFetch answers by URL, and fails the test on any other.
function stubFetch(routes: Record<string, unknown>) {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: URL | string) => {
      const url = String(input);
      calls.push(url);
      if (!(url in routes)) throw new Error(`unexpected fetch ${url}`);
      return Response.json(routes[url]);
    }),
  );
  return calls;
}

const resolver = new DirectIdentityResolver({
  handleResolver: "https://pds.test",
  plcDirectoryUrl: "https://plc.test",
});

describe("DirectIdentityResolver", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("resolves a handle at the XRPC service and its did:plc in the directory", async () => {
    const calls = stubFetch({
      "https://pds.test/xrpc/com.atproto.identity.resolveHandle?handle=alice.pds.test":
        { did: DID },
      [`https://plc.test/${encodeURIComponent(DID)}`]: doc(
        DID,
        "alice.pds.test",
      ),
    });
    const info = await resolver.resolve("alice.pds.test");
    expect(info.did).toBe(DID);
    expect(info.handle).toBe("alice.pds.test");
    expect(calls).toHaveLength(2);
  });

  it("resolves a DID to the handle its document claims", async () => {
    stubFetch({
      [`https://plc.test/${encodeURIComponent(DID)}`]: doc(
        DID,
        "alice.pds.test",
      ),
    });
    expect((await resolver.resolve(DID)).handle).toBe("alice.pds.test");
  });

  it("reads a did:web document from its host", async () => {
    const web = "did:web:org.example.com";
    stubFetch({
      "https://org.example.com/.well-known/did.json": doc(
        web,
        "org.example.com",
      ),
    });
    expect((await resolver.resolve(web)).did).toBe(web);
  });

  it("rejects a handle the DID document doesn't claim back", async () => {
    stubFetch({
      "https://pds.test/xrpc/com.atproto.identity.resolveHandle?handle=mallory.pds.test":
        { did: DID },
      [`https://plc.test/${encodeURIComponent(DID)}`]: doc(
        DID,
        "alice.pds.test",
      ),
    });
    await expect(resolver.resolve("mallory.pds.test")).rejects.toThrow(
      /doesn't resolve back/,
    );
  });

  it("rejects a document whose id isn't the DID", async () => {
    stubFetch({
      [`https://plc.test/${encodeURIComponent(DID)}`]: doc(
        "did:plc:other",
        "x.test",
      ),
    });
    await expect(resolver.resolve(DID)).rejects.toThrow(/different id/);
  });
});
