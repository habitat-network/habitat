import { env } from "cloudflare:workers";
import {
  afterAll,
  afterEach,
  beforeAll,
  beforeEach,
  describe,
  expect,
  it,
  vi,
} from "vitest";
import { http, HttpResponse } from "msw";
import { setupServer } from "msw/node";
import type { DidString } from "@atproto/syntax";
import { getSpaceBlob } from "../src/server/blobs";
import { getDb, upsertGroupConnection } from "../src/db";
import {
  memberSessions,
  TEST_DID_HEADER,
  TEST_MEMBER_HEADER,
} from "./fakeOAuth";

vi.mock("../src/server/oauth", () => import("./fakeOAuth"));

const ORG = "did:web:org.example" as DidString;
const MEMBER = "did:web:alice.example" as DidString;
const SPACE = `at:space/${ORG}/network.habitat.docs/abc`;

const server = setupServer();
beforeAll(() => server.listen({ onUnhandledRequest: "error" }));
afterEach(() => server.resetHandlers());
afterAll(() => server.close());

// MEMBER has connected the group, so its reads go through their session of it.
beforeEach(async () => {
  memberSessions.add(`${MEMBER}|${ORG}`);
  await upsertGroupConnection(getDb(env), {
    orgDid: ORG,
    memberDid: MEMBER,
    name: "Org",
  });
});

describe("getSpaceBlob", () => {
  it("reads through com.atproto.space.getBlob as the space's group, with no credential exchange", async () => {
    const calls: { path: string; as: string | null; member: string | null }[] =
      [];
    server.use(
      http.all("http://pds.test/xrpc/*", ({ request }) => {
        const url = new URL(request.url);
        calls.push({
          path: url.pathname,
          as: request.headers.get(TEST_DID_HEADER),
          member: request.headers.get(TEST_MEMBER_HEADER),
        });
        if (url.pathname !== "/xrpc/com.atproto.space.getBlob") {
          return new HttpResponse(null, { status: 500 });
        }
        expect(url.searchParams.get("space")).toBe(SPACE);
        expect(url.searchParams.get("repo")).toBe(MEMBER);
        expect(url.searchParams.get("cid")).toBe("bafkblob");
        return new HttpResponse(new Uint8Array([1, 2, 3]));
      }),
    );

    // MEMBER wrote the blob, but the group reads it, through MEMBER's
    // session of it.
    const bytes = await getSpaceBlob(env, MEMBER, SPACE, MEMBER, "bafkblob");

    expect(bytes).toEqual(new Uint8Array([1, 2, 3]));
    expect(calls).toEqual([
      { path: "/xrpc/com.atproto.space.getBlob", as: ORG, member: MEMBER },
    ]);
  });

  it("falls back to the repo's host when pear lacks the blob, and fails if that fails too", async () => {
    server.use(
      http.get(
        "http://pds.test/xrpc/com.atproto.space.getDelegationToken",
        () => HttpResponse.json({ error: "NotFound" }, { status: 404 }),
      ),
      http.get("http://pds.test/xrpc/com.atproto.space.getBlob", () =>
        HttpResponse.json({ error: "BlobNotFound" }, { status: 404 }),
      ),
    );
    await expect(
      getSpaceBlob(
        env,
        MEMBER,
        SPACE,
        MEMBER,
        "bafkreihdwdcefgh4dqkjv67uzcmw7ojee6xedzdetojuzjevtenxquvyku",
      ),
    ).rejects.toThrow();
  });
});
