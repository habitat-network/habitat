// Test stand-in for src/server/oauth.ts, swapped in with
// `vi.mock("../src/server/oauth", () => import("./fakeOAuth"))`. restore()
// hands back a session-like agent whose fetchHandler sends each call to PDS
// over the global fetch — which tests stub or intercept with msw — tagged
// with the DID it was made as, so a test can tell whose session a call used.
// authorize() records its calls on `authorize` (a vi.fn) for startLogin's
// tests to inspect or make fail.

import { vi } from "vitest";

export const PDS = "http://pds.test";
export const TEST_DID_HEADER = "X-Test-Did";
// TEST_MEMBER_HEADER names the member whose session of a group a call used.
export const TEST_MEMBER_HEADER = "X-Test-Member";

// memberSessions lists the members holding a session of a group, as
// "member|group". A test adds to it when a member connects a group.
export const memberSessions = new Set<string>();
// missingSessions lists DIDs with no session of their own (a group, which
// is only ever called through a member's session of it).
export const missingSessions = new Set<string>();
export const scopeFor = () => "atproto";

export const authorize = vi.fn(
  async (_hint: string, _opts?: unknown) =>
    new URL("https://pear.test/oauth/authorize"),
);

export function createOAuthClient(_env?: unknown, member?: string) {
  return {
    authorize,
    restore: async (did: string) => {
      if (member && !memberSessions.has(`${member}|${did}`)) {
        throw new Error(`no session for ${did} authorized by ${member}`);
      }
      if (!member && missingSessions.has(did)) {
        throw new Error(`no session for ${did}`);
      }
      return session(did, member);
    },
  };
}

function session(did: string, member?: string) {
  return {
    did,
    fetchHandler: (path: string, init: RequestInit = {}) => {
      const headers = new Headers(init.headers);
      headers.set(TEST_DID_HEADER, did);
      if (member) headers.set(TEST_MEMBER_HEADER, member);
      // Absolute URLs (a stream's upgrade request) go where they say.
      const url = /^https?:/.test(path) ? path : `${PDS}${path}`;
      return fetch(url, { ...init, headers });
    },
  };
}

export function clientMetadata() {
  return {};
}
