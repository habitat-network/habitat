import type { SessionStore } from "@atproto/oauth-client";
import { describe, expect, it, vi } from "vitest";
import { clientMetadata, createOAuthClient } from "internal/oauthClient";

// An OAuth client's lock on a DID's session, held while the session is read
// and refreshed. It gives up on a holder only after 15 s, far longer than
// these tests wait for anything.

// client is an OAuth client that reads its sessions with get.
const client = (path: string, get: SessionStore["get"]) =>
  createOAuthClient({
    clientMetadata: clientMetadata({
      baseUrl: "https://app.test",
      name: "Test",
      scope: "atproto",
      path,
    }),
    stateStore: { get: () => undefined, set: () => {}, del: () => {} },
    sessionStore: { get, set: () => {}, del: () => {} },
    habitatUrl: "https://pear.test",
  });

// There is never a session to get: only when each client looks matters.
const getting = (from: ReturnType<typeof client>, did: string) =>
  from.sessionGetter.getSession(did).catch(() => {});

// stall is a read that answers once released.
function stall() {
  let release!: () => void;
  const answer = new Promise<undefined>(
    (resolve) => (release = () => resolve(undefined)),
  );
  return { answer, release };
}

describe("the request lock", () => {
  it("holds up no other client of the same DID", async () => {
    const did = "did:web:one.test";
    const { answer, release } = stall();
    const read: string[] = [];
    const slack = client("/slack.json", () => answer);
    const gong = client("/gong.json", () => void read.push("gong"));

    const both = [getting(slack, did), getting(gong, did)];
    try {
      await vi.waitFor(() => expect(read).toEqual(["gong"]));
    } finally {
      release();
      await Promise.all(both);
    }
  });

  it("still has two instances of one client take turns", async () => {
    const did = "did:web:two.test";
    const { answer, release } = stall();
    const read: string[] = [];
    const first = client("/slack.json", () => {
      read.push("first");
      return answer;
    });
    const second = client("/slack.json", () => void read.push("second"));
    const other = client("/gong.json", () => void read.push("other"));

    const all = [getting(first, did), getting(second, did)];
    try {
      // By when a client that started later got through, so would the second.
      await vi.waitFor(() => expect(read).toEqual(["first"]));
      await getting(other, "did:web:three.test");
      expect(read).toEqual(["first", "other"]);
    } finally {
      release();
      await Promise.all(all);
    }
    expect(read).toEqual(["first", "other", "second"]);
  });
});
