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
// TEST_MANAGER_HEADER names the member whose group session a call used.
export const TEST_MANAGER_HEADER = "X-Test-Manager";

// managers lists the members holding a group session, as "member|group".
// A test adds to it to let a member manage a group.
export const managers = new Set<string>();
export const scopeFor = () => "atproto";

export const authorize = vi.fn(
  async (_hint: string, _opts?: unknown) =>
    new URL("https://pear.test/oauth/authorize"),
);

export function createOAuthClient(_env?: unknown, manager?: string) {
  return {
    authorize,
    restore: async (did: string) => {
      if (manager && !managers.has(`${manager}|${did}`)) {
        throw new Error(`no session for ${did} authorized by ${manager}`);
      }
      return session(did, manager);
    },
  };
}

function session(did: string, manager?: string) {
  return {
    did,
    fetchHandler: (path: string, init: RequestInit = {}) => {
      const headers = new Headers(init.headers);
      headers.set(TEST_DID_HEADER, did);
      if (manager) headers.set(TEST_MANAGER_HEADER, manager);
      // Absolute URLs (a stream's upgrade request) go where they say.
      const url = /^https?:/.test(path) ? path : `${PDS}${path}`;
      return fetch(url, { ...init, headers });
    },
  };
}

export function clientMetadata() {
  return {};
}
