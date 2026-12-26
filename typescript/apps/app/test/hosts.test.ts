import { env } from "cloudflare:workers";
import { JoseKey } from "@atproto/jwk-jose";
import type { Session } from "@atproto/oauth-client";
import type { DidString } from "@atproto/syntax";
import { assert, describe, it } from "@effect/vitest";
import { com } from "api";
import { Effect, Layer } from "effect";
import { http, HttpResponse } from "msw";
import { setupServer } from "msw/node";
import { afterAll, beforeAll, beforeEach, vi } from "vitest";
import { DrizzleSessionStore } from "internal/oauthClient";
import { getDb, isConnectedOrg, upsertConnectedOrg } from "@/db";
import { connectedOrgs, oauthSessions } from "@/db/schema";
import { AppEnv } from "@/server/effect/services";
import { PdsSession, type HostRequest } from "@/server/hosts/pdsSession";
import { Xrpc } from "@/server/xrpc/client";

// The two session hosts, UserHost and GroupHost, with the real OAuth client
// against a fake pear: identity, authorization server metadata, a token
// endpoint that rotates refresh tokens the way pear does, and a few XRPC
// methods. A second authorization server (ELSEWHERE) stands in for a
// member's own PDS that isn't the Habitat instance.

const PEAR = env.APP_HABITAT_URL;
const ELSEWHERE = "https://pds.elsewhere.test";
const DID: DidString = "did:plc:abcdefghijklmnopqrstuvwx";

let refreshes: string[];
// The refresh token pear currently accepts; using any other fails, as a
// rotated one does.
let current: string;
let issued: number;
// When set, pear refuses every refresh with this answer.
let refusal: { status: number; error: string } | undefined;
// The Atproto-Proxy header of each call that reached an upstream.
let proxies: (string | null)[];
// The origin of each server a group's stream was read from.
let streamed: string[];

const authServer = (origin: string) => [
  http.get(`${origin}/.well-known/oauth-protected-resource`, () =>
    HttpResponse.json({ resource: origin, authorization_servers: [origin] }),
  ),
  http.get(`${origin}/.well-known/oauth-authorization-server`, () =>
    HttpResponse.json({
      issuer: origin,
      authorization_endpoint: `${origin}/oauth/authorize`,
      token_endpoint: `${origin}/oauth/token`,
      pushed_authorization_request_endpoint: `${origin}/oauth/par`,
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
];

const server = setupServer(
  ...authServer(PEAR),
  ...authServer(ELSEWHERE),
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
  http.post(`${PEAR}/oauth/token`, async ({ request }) => {
    const token = String((await request.formData()).get("refresh_token"));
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
  ...[PEAR, ELSEWHERE].map((origin) =>
    http.get(`${origin}/xrpc/x.y.z`, ({ request }) =>
      HttpResponse.json({ auth: request.headers.get("authorization") }),
    ),
  ),
  // A stream asks its host for a snapshot first; refusing it ends the stream.
  http.get(/\/xrpc\/network\.habitat\.space\.getSnapshot/, ({ request }) => {
    streamed.push(new URL(request.url).origin);
    return HttpResponse.json({ error: "Forbidden" }, { status: 403 });
  }),
  http.post(`${PEAR}/xrpc/x.y.z`, async ({ request }) =>
    HttpResponse.json({
      auth: request.headers.get("authorization"),
      type: request.headers.get("content-type"),
      body: await request.json(),
    }),
  ),
  http.get(`${PEAR}/xrpc/x.y.missing`, () =>
    HttpResponse.json({ error: "Nope" }, { status: 400 }),
  ),
  // What pear's proxy answers when the group host refuses: 401 with no
  // WWW-Authenticate (Task 0A stopped forwarding the upstream's).
  http.get(`${PEAR}/xrpc/x.y.denied`, () =>
    HttpResponse.json({ error: "AuthMissing" }, { status: 401 }),
  ),
  ...[PEAR, ELSEWHERE].flatMap((origin) =>
    ["com.atproto.space.listSpaces", "network.habitat.space.listSpaces"].map(
      (nsid) =>
        http.get(`${origin}/xrpc/${nsid}`, ({ request }) => {
          proxies.push(request.headers.get("atproto-proxy"));
          return HttpResponse.json({ spaces: [] });
        }),
    ),
  ),
);

beforeAll(() => server.listen({ onUnhandledRequest: "error" }));
afterAll(() => server.close());

// storeSession saves did's session as if it had signed in at `at`, with an
// access token that expires in `expiresIn` milliseconds.
async function storeSession(
  did: string,
  { expiresIn, at = PEAR }: { expiresIn: number; at?: string },
) {
  await new DrizzleSessionStore(getDb(env), env.APP_CREDENTIALS_KEY).set(did, {
    dpopKey: await JoseKey.generate(["ES256"]),
    authMethod: { method: "none" },
    tokenSet: {
      iss: at,
      sub: did,
      aud: at,
      scope: "atproto",
      access_token: "access-0",
      refresh_token: "refresh-0",
      token_type: "DPoP",
      expires_at: new Date(Date.now() + expiresIn).toISOString(),
    },
  } as Session);
}

// About to expire: inside the OAuth client's ten-second leeway, so the next
// restore refreshes.
const EXPIRING = 5_000;
const FRESH = 3_600_000;

beforeEach(async () => {
  refreshes = [];
  current = "refresh-0";
  issued = 0;
  refusal = undefined;
  proxies = [];
  streamed = [];
  const db = getDb(env);
  await db.delete(oauthSessions);
  await db.delete(connectedOrgs);
});

const userHost = (did: string = DID) =>
  env.USER_HOST.get(env.USER_HOST.idFromName(did));
const groupHost = (did: string = DID) =>
  env.GROUP_HOST.get(env.GROUP_HOST.idFromName(did));

const get = (path: string): HostRequest => ({
  path,
  method: "GET",
  headers: {},
});

const sessionRows = () => getDb(env).select().from(oauthSessions);

// The live transport and client, as a request reaches the hosts.
const LiveXrpc = Xrpc.layer.pipe(Layer.provide(AppEnv.layer));

describe("UserHost", () => {
  it("UserHost.send makes the call with the restored session", async () => {
    await storeSession(DID, { expiresIn: FRESH });
    const res = await userHost().send({
      path: "/xrpc/x.y.z",
      method: "POST",
      headers: { "content-type": "application/json" },
      body: new TextEncoder().encode(JSON.stringify({ a: 1 })),
    });
    assert.strictEqual(res.status, 200);
    assert.deepStrictEqual(await res.json(), {
      auth: "DPoP access-0",
      type: "application/json",
      body: { a: 1 },
    });
    // A non-2xx answer comes back as it is.
    const missing = await userHost().send(get("/xrpc/x.y.missing"));
    assert.strictEqual(missing.status, 400);
    assert.deepStrictEqual(await missing.json(), { error: "Nope" });
    assert.deepStrictEqual(refreshes, []);
  });

  it.effect("the live transport reaches the user's host", () =>
    Effect.gen(function* () {
      yield* Effect.promise(() => storeSession(DID, { expiresIn: FRESH }));
      const xrpc = yield* Xrpc;
      const body = yield* xrpc
        .asUser(DID)
        .call(com.atproto.space.listSpaces.main, { params: {} });
      assert.deepStrictEqual(body, { spaces: [] });
      assert.deepStrictEqual(yield* xrpc.asUser(DID).status, {
        issuer: PEAR,
      });
    }).pipe(Effect.provide(LiveXrpc)),
  );

  it("twenty concurrent sends with the stored token about to expire refresh once", async () => {
    await storeSession(DID, { expiresIn: EXPIRING });
    // Through separate stubs, as separate requests (isolates) would.
    const answers = await Promise.all(
      Array.from({ length: 20 }, async () => {
        const res = await userHost().send(get("/xrpc/x.y.z"));
        return ((await res.json()) as { auth: string }).auth;
      }),
    );
    assert.deepStrictEqual(refreshes, ["refresh-0"]);
    assert.deepStrictEqual(answers, Array(20).fill("DPoP access-1"));
  });

  it("keeps using the rotated tokens on later calls", async () => {
    await storeSession(DID, { expiresIn: EXPIRING });
    await userHost().send(get("/xrpc/x.y.z"));
    const res = await userHost().send(get("/xrpc/x.y.z"));
    assert.strictEqual(
      ((await res.json()) as { auth: string }).auth,
      "DPoP access-1",
    );
    assert.deepStrictEqual(refreshes, ["refresh-0"]);
  });

  it("a proxied 401 with no WWW-Authenticate header leaves the session stored and makes no refresh", async () => {
    await storeSession(DID, { expiresIn: FRESH });
    const res = await userHost().send({
      ...get("/xrpc/x.y.denied"),
      headers: { "atproto-proxy": "did:web:pear.test#atgrp" },
    });
    assert.strictEqual(res.status, 401);
    assert.deepStrictEqual(refreshes, []);
    assert.lengthOf(await sessionRows(), 1);
    assert.deepInclude(await userHost().status(), {
      _tag: "Usable",
      issuer: PEAR,
    });
  });

  it("a session that cannot be restored answers 401 SessionUnavailable and is forgotten", async () => {
    // Never signed in.
    const never = await userHost().send(get("/xrpc/x.y.z"));
    assert.strictEqual(never.status, 401);
    assert.strictEqual(
      ((await never.json()) as { error: string }).error,
      "SessionUnavailable",
    );

    // Refused its refresh: forgotten.
    await storeSession(DID, { expiresIn: EXPIRING });
    refusal = { status: 400, error: "invalid_grant" };
    const refused = await userHost().send(get("/xrpc/x.y.z"));
    assert.strictEqual(refused.status, 401);
    const body = (await refused.json()) as { error: string; message: string };
    assert.strictEqual(body.error, "SessionUnavailable");
    assert.isNotEmpty(body.message);
    assert.deepStrictEqual(await sessionRows(), []);
  });

  it.effect(
    "through the live transport, an unrestorable session is SessionExpired",
    () =>
      Effect.gen(function* () {
        const xrpc = yield* Xrpc;
        const call = yield* xrpc
          .asUser(DID)
          .call(com.atproto.space.listSpaces.main, { params: {} })
          .pipe(Effect.flip);
        assert.strictEqual(call._tag, "SessionExpired");
        const status = yield* Effect.flip(xrpc.asUser(DID).status);
        assert.strictEqual(status._tag, "SessionExpired");
        assert.strictEqual(status.did, DID);
      }).pipe(Effect.provide(LiveXrpc)),
  );

  for (const refused of [
    { status: 400, error: "invalid_scope" },
    { status: 401, error: "invalid_client" },
    { status: 500, error: "server_error" },
  ]) {
    it(`forgets a session whose refresh fails with ${refused.error}`, async () => {
      await storeSession(DID, { expiresIn: EXPIRING });
      refusal = refused;
      const status = await userHost().status();
      assert.strictEqual(status._tag, "Unavailable");
      assert.deepStrictEqual(await sessionRows(), []);
    });
  }
});

describe("PdsSession.fetch", () => {
  it("reaches a path or a URL on the session's own server, and refuses any other origin", async () => {
    await storeSession(DID, { expiresIn: FRESH, at: ELSEWHERE });
    const session = new PdsSession(env, DID, async () => {});
    assert.strictEqual(await session.origin(), ELSEWHERE);
    for (const target of ["/xrpc/x.y.z", `${ELSEWHERE}/xrpc/x.y.z`]) {
      const res = await session.fetch(target);
      assert.deepStrictEqual(await res.json(), { auth: "DPoP access-0" });
    }
    // The token and DPoP proof would go to whatever host is named: refused
    // before anything is sent (an unhandled request fails the test).
    const refused = await session.fetch(`${PEAR}/xrpc/x.y.z`).then(
      () => undefined,
      (error: unknown) => error,
    );
    assert.instanceOf(refused, Error);
    assert.include((refused as Error).message, PEAR);
  });
});

describe("GroupHost", () => {
  it("GroupHost.send makes the call with the group's session", async () => {
    await storeSession(DID, { expiresIn: FRESH });
    const res = await groupHost().send(get("/xrpc/x.y.z"));
    assert.deepStrictEqual(await res.json(), { auth: "DPoP access-0" });
  });

  it("follows the stream of the server the group's session is for", async () => {
    await storeSession(DID, { expiresIn: FRESH, at: ELSEWHERE });
    await upsertConnectedOrg(getDb(env), {
      orgDid: DID,
      name: "group",
      connectedBy: "did:web:admin.test",
    });
    await groupHost().touch();
    await vi.waitFor(() => assert.isNotEmpty(streamed));
    assert.deepStrictEqual([...new Set(streamed)], [ELSEWHERE]);
  });

  it("GroupHost forgetting its session deletes the connected_orgs row; UserHost does not touch it", async () => {
    const db = getDb(env);
    await upsertConnectedOrg(db, {
      orgDid: DID,
      name: "group",
      connectedBy: "did:web:admin.test",
    });
    refusal = { status: 400, error: "invalid_scope" };

    await storeSession(DID, { expiresIn: EXPIRING });
    assert.strictEqual((await userHost().status())._tag, "Unavailable");
    assert.deepStrictEqual(await sessionRows(), []);
    assert.isTrue(await isConnectedOrg(db, DID));

    await storeSession(DID, { expiresIn: EXPIRING });
    assert.strictEqual((await groupHost().status())._tag, "Unavailable");
    assert.deepStrictEqual(await sessionRows(), []);
    assert.isFalse(await isConnectedOrg(db, DID));
  });
});

it("no Atproto-Proxy header is added by a host", async () => {
  // Signed in somewhere other than the Habitat instance, where SessionHost
  // used to route network.habitat.* calls to the instance on its own.
  await storeSession(DID, { expiresIn: FRESH, at: ELSEWHERE });
  for (const host of [userHost(), groupHost()]) {
    for (const nsid of [
      "network.habitat.space.listSpaces",
      "com.atproto.space.listSpaces",
    ]) {
      const res = await host.send(get(`/xrpc/${nsid}`));
      assert.strictEqual(res.status, 200);
    }
  }
  assert.deepStrictEqual(proxies, [null, null, null, null]);
});
