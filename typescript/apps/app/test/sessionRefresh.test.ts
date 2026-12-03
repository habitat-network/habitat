import { env } from "cloudflare:workers";
import { JoseKey } from "@atproto/jwk-jose";
import type { Session } from "@atproto/oauth-client";
import { setupServer } from "msw/node";
import { http, HttpResponse } from "msw";
import {
  afterAll,
  afterEach,
  beforeAll,
  beforeEach,
  expect,
  it,
  vi,
} from "vitest";
import { DrizzleSessionStore } from "internal/oauthClient";
import { getDb, isConnectedOrg, upsertConnectedOrg } from "@/db";
import { oauthSessions } from "@/db/schema";
import { sessionAgent } from "@/server/sessions";

// The session host with the real OAuth client (no fakeOAuth here) against a
// fake pear: identity, authorization server metadata, a token endpoint that
// rotates refresh tokens the way pear does, and one XRPC method.

const PEAR = env.APP_HABITAT_URL;
const DID = "did:plc:abcdefghijklmnopqrstuvwx";

let refreshes: string[];
// The refresh token pear currently accepts; using any other fails, as a
// rotated one does.
let current: string;
let issued: number;
// When set, pear refuses every refresh with this answer.
let refusal: { status: number; error: string } | undefined;

const server = setupServer(
  http.get(`${PEAR}/xrpc/com.atproto.identity.resolveIdentity`, () =>
    HttpResponse.json({
      did: DID,
      handle: "refresher.test",
      didDoc: {
        id: DID,
        alsoKnownAs: ["at://refresher.test"],
        service: [
          {
            id: "#atproto_pds",
            type: "AtprotoPersonalDataServer",
            serviceEndpoint: PEAR,
          },
        ],
      },
    }),
  ),
  http.get(`${PEAR}/.well-known/oauth-protected-resource`, () =>
    HttpResponse.json({ resource: PEAR, authorization_servers: [PEAR] }),
  ),
  http.get(`${PEAR}/.well-known/oauth-authorization-server`, () =>
    HttpResponse.json({
      issuer: PEAR,
      authorization_endpoint: `${PEAR}/oauth/authorize`,
      token_endpoint: `${PEAR}/oauth/token`,
      pushed_authorization_request_endpoint: `${PEAR}/oauth/par`,
      require_pushed_authorization_requests: true,
      response_types_supported: ["code"],
      grant_types_supported: ["authorization_code", "refresh_token"],
      code_challenge_methods_supported: ["S256"],
      token_endpoint_auth_methods_supported: ["none"],
      dpop_signing_alg_values_supported: ["ES256"],
      scopes_supported: ["atproto"],
      authorization_response_iss_parameter_supported: true,
      client_id_metadata_document_supported: true,
    }),
  ),
  http.post(`${PEAR}/oauth/token`, async ({ request }) => {
    const form = new URLSearchParams(await request.text());
    const token = form.get("refresh_token") ?? "";
    refreshes.push(token);
    if (refusal) {
      return HttpResponse.json(
        { error: refusal.error, error_description: "refused" },
        { status: refusal.status },
      );
    }
    if (token !== current) {
      return HttpResponse.json(
        { error: "invalid_grant", error_description: "token rotated" },
        { status: 400 },
      );
    }
    issued++;
    current = `refresh-${issued}`;
    return HttpResponse.json({
      access_token: `access-${issued}`,
      refresh_token: current,
      token_type: "DPoP",
      scope: "atproto",
      sub: DID,
      expires_in: 3600,
    });
  }),
  http.get(`${PEAR}/xrpc/x.y.z`, ({ request }) =>
    HttpResponse.json({ auth: request.headers.get("authorization") }),
  ),
);

beforeAll(() => server.listen({ onUnhandledRequest: "error" }));
afterAll(() => server.close());

afterEach(() => {
  vi.restoreAllMocks();
});

beforeEach(async () => {
  refreshes = [];
  current = "refresh-0";
  issued = 0;
  refusal = undefined;
  const db = getDb(env);
  await db.delete(oauthSessions);
  await new DrizzleSessionStore(db, env.APP_CREDENTIALS_KEY).set(DID, {
    dpopKey: await JoseKey.generate(["ES256"]),
    authMethod: { method: "none" },
    tokenSet: {
      iss: PEAR,
      sub: DID,
      aud: PEAR,
      scope: "atproto",
      access_token: "access-0",
      refresh_token: "refresh-0",
      token_type: "DPoP",
      // Expired, so the next call refreshes.
      expires_at: new Date(Date.now() - 60_000).toISOString(),
    },
  } as Session);
});

it("refreshes an expired session once, however many calls race for it", async () => {
  const agent = sessionAgent(env, DID);
  const answers = await Promise.all(
    Array.from({ length: 5 }, async () => {
      const res = await agent.fetchHandler("/xrpc/x.y.z");
      return ((await res.json()) as { auth: string }).auth;
    }),
  );
  expect(refreshes).toEqual(["refresh-0"]);
  expect(answers).toEqual(Array(5).fill("DPoP access-1"));
});

it("keeps using the rotated tokens on later calls", async () => {
  const agent = sessionAgent(env, DID);
  await agent.fetchHandler("/xrpc/x.y.z");
  const res = await agent.fetchHandler("/xrpc/x.y.z");
  expect(((await res.json()) as { auth: string }).auth).toBe("DPoP access-1");
  expect(refreshes).toEqual(["refresh-0"]);
});

// A session that fails to refresh is no credential at all: the host forgets
// it, and a group whose own session it was is disconnected, as if it had
// never been connected.
it.each([
  { status: 400, error: "invalid_scope" },
  { status: 401, error: "invalid_client" },
  { status: 500, error: "server_error" },
])("forgets a session whose refresh fails with $error", async (refused) => {
  const db = getDb(env);
  await upsertConnectedOrg(db, {
    orgDid: DID,
    name: "group",
    connectedBy: "did:web:admin.test",
  });
  refusal = refused;
  const status = await sessionAgent(env, DID).status();
  expect(status).toHaveProperty("unavailable");
  expect(await db.select().from(oauthSessions)).toEqual([]);
  expect(await isConnectedOrg(db, DID)).toBe(false);
});

// Restoring the session and each request it makes both ask the store for
// it; a call reads D1 once, not once per ask.
it("reads the stored session once per call", async () => {
  const agent = sessionAgent(env, DID);
  await agent.fetchHandler("/xrpc/x.y.z"); // refreshes
  const get = vi.spyOn(DrizzleSessionStore.prototype, "get");
  const res = await agent.fetchHandler("/xrpc/x.y.z");
  expect(((await res.json()) as { auth: string }).auth).toBe("DPoP access-1");
  expect(get).toHaveBeenCalledTimes(1);
  await agent.fetchHandler("/xrpc/x.y.z");
  expect(get).toHaveBeenCalledTimes(2);
});

// Signing in again writes D1 from the request's own client, not through the
// host: the host's next call must use the new session, not one it read
// before (whose refresh token pear has rotated out).
it("uses a session written outside the host on its next call", async () => {
  const agent = sessionAgent(env, DID);
  await agent.fetchHandler("/xrpc/x.y.z");
  await new DrizzleSessionStore(getDb(env), env.APP_CREDENTIALS_KEY).set(DID, {
    dpopKey: await JoseKey.generate(["ES256"]),
    authMethod: { method: "none" },
    tokenSet: {
      iss: PEAR,
      sub: DID,
      aud: PEAR,
      scope: "atproto",
      access_token: "access-signed-in",
      refresh_token: "refresh-signed-in",
      token_type: "DPoP",
      expires_at: new Date(Date.now() + 3_600_000).toISOString(),
    },
  } as Session);
  const res = await agent.fetchHandler("/xrpc/x.y.z");
  expect(((await res.json()) as { auth: string }).auth).toBe(
    "DPoP access-signed-in",
  );
});

// The OAuth client bounds its session reads and refreshes with timeouts. One
// left pending keeps the host's invocation open until it fires (30s), long
// after the call has answered, so every one must be cleared.
it("leaves no timeout pending after a call", async () => {
  const pending = new Set<unknown>();
  const set = globalThis.setTimeout;
  const clear = globalThis.clearTimeout;
  vi.spyOn(globalThis, "setTimeout").mockImplementation(((
    fn: () => void,
    ms?: number,
    ...args: unknown[]
  ) => {
    const id = set(
      () => {
        pending.delete(id);
        fn();
      },
      ms,
      ...args,
    );
    if ((ms ?? 0) >= 10_000) pending.add(id);
    return id;
  }) as typeof setTimeout);
  vi.spyOn(globalThis, "clearTimeout").mockImplementation((id) => {
    pending.delete(id);
    clear(id);
  });
  const agent = sessionAgent(env, DID);
  await (await agent.fetchHandler("/xrpc/x.y.z")).json(); // refreshes
  await (await agent.fetchHandler("/xrpc/x.y.z")).json();
  expect(await agent.status()).toHaveProperty("issuer");
  expect(pending.size).toBe(0);
});
