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
// missingSessions lists DIDs the app holds no session for (a group nobody
// has connected); restoring one fails.
export const missingSessions = new Set<string>();
export const scopeFor = () => "atproto";

export const authorize = vi.fn(
  async (_hint: string, _opts?: unknown) =>
    new URL("https://pear.test/oauth/authorize"),
);

export function createOAuthClient(_env?: unknown) {
  return {
    authorize,
    restore: async (did: string) => {
      if (missingSessions.has(did)) throw new Error(`no session for ${did}`);
      return session(did);
    },
    // Every DID is hosted at PDS.
    identityResolver: {
      resolve: async (did: string) => ({
        did,
        didDoc: {
          id: did,
          service: [{ id: "#atproto_pds", serviceEndpoint: PDS }],
        },
      }),
    },
  };
}

function session(did: string) {
  return {
    did,
    getTokenInfo: async () => ({ aud: PDS }),
    fetchHandler: (path: string, init: RequestInit = {}) => {
      const headers = new Headers(init.headers);
      headers.set(TEST_DID_HEADER, did);
      // Absolute URLs (a stream's upgrade request) go where they say.
      const url = /^https?:/.test(path) ? path : `${PDS}${path}`;
      return fetch(url, { ...init, headers });
    },
  };
}

export function clientMetadata() {
  return {};
}
