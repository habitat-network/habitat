import { runInDurableObject } from "cloudflare:test";
import { env } from "cloudflare:workers";
import { JoseKey } from "@atproto/jwk-jose";
import type { Session } from "@atproto/oauth-client";
import type { DidString } from "@atproto/syntax";
import { assert, describe, it } from "@effect/vitest";
import { com } from "api";
import { Effect, Layer } from "effect";
import { http, HttpResponse } from "msw";
import { setupServer } from "msw/node";
import { afterAll, beforeAll, beforeEach } from "vitest";
import { DrizzleSessionStore } from "internal/oauthClient";
import { PearError } from "@habitat-network/connector-sdk";
import { fromRpcError } from "@habitat-network/connector-sdk/worker";
import { getDb, isConnectedOrg, upsertConnectedOrg } from "@/db";
import { connectedOrgs, oauthSessions } from "@/db/schema";
import type { ConnectorId } from "@/server/connectors/catalog";
import { connectorPearFetch } from "@/server/connectors/host";
import { AppEnv } from "@/server/effect/services";
import { PdsSession, type HostRequest } from "@/server/hosts/pdsSession";
import { Xrpc } from "@/server/xrpc/client";

// The two session hosts, UserHost and GroupHost, with the real OAuth client
// against a fake pear: identity, authorization server metadata, a token
// endpoint that rotates refresh tokens the way pear does, and a few XRPC
// methods. A second authorization server (ELSEWHERE) stands in for a
// member's own PDS that isn't the Habitat instance.
//
// A connector's session for a group is stored beside the group's own, under
// the connector's namespace, and used by the connector's group object.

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
// The server the DID document names for the account.
let pds: string;
// The Atproto-Proxy header of each call that reached an upstream.
let proxies: (string | null)[];
// The Authorization header of each of those calls.
let authorizations: (string | null)[];
// The client_id of each refresh.
let refreshedBy: string[];
// What happens while a refresh is with pear, before it answers.
let duringRefresh: () => Promise<void>;
// When set, what each request to pear fails with: a status, or no answer.
let outage:
  { at: "metadata" | "identity" | "token"; status?: number } | undefined;

const down = (at: NonNullable<typeof outage>["at"]) => {
  if (outage?.at !== at) return undefined;
  return outage.status
    ? new HttpResponse("unavailable", { status: outage.status })
    : HttpResponse.error();
};

const authServer = (origin: string) => [
  http.get(`${origin}/.well-known/oauth-protected-resource`, () =>
    HttpResponse.json({ resource: origin, authorization_servers: [origin] }),
  ),
  http.get(
    `${origin}/.well-known/oauth-authorization-server`,
    () =>
      down("metadata") ??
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
  http.get(
    `${PEAR}/xrpc/com.atproto.identity.resolveIdentity`,
    () =>
      down("identity") ??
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
              serviceEndpoint: pds,
            },
          ],
        },
      }),
  ),
  http.post(`${PEAR}/oauth/token`, async ({ request }) => {
    const form = await request.formData();
    const token = String(form.get("refresh_token"));
    refreshes.push(token);
    refreshedBy.push(String(form.get("client_id")));
    await duringRefresh();
    const failed = down("token");
    if (failed) return failed;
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
  http.get(`${PEAR}/xrpc/x.y.key`, ({ request }) =>
    HttpResponse.json({
      auth: request.headers.get("authorization"),
      key: proofKey(request),
    }),
  ),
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
  // The access token is no longer accepted, whatever its expiry said.
  http.get(`${PEAR}/xrpc/x.y.expired`, () =>
    HttpResponse.json(
      { error: "invalid_token" },
      {
        status: 401,
        headers: { "www-authenticate": 'DPoP error="invalid_token"' },
      },
    ),
  ),
  // The first access token is no longer accepted.
  http.get(`${PEAR}/xrpc/x.y.stale`, ({ request }) => {
    const auth = request.headers.get("authorization");
    if (auth !== "DPoP access-0") return HttpResponse.json({ auth });
    return HttpResponse.json(
      { error: "invalid_token" },
      {
        status: 401,
        headers: { "www-authenticate": 'DPoP error="invalid_token"' },
      },
    );
  }),
  // The first access token is refused, once a new session is stored.
  http.get(`${PEAR}/xrpc/x.y.replaced`, async ({ request }) => {
    const auth = request.headers.get("authorization");
    if (auth !== "DPoP access-0") {
      return HttpResponse.json({ auth, key: proofKey(request) });
    }
    await storeSession(DID, { expiresIn: FRESH, access: "access-new" });
    return HttpResponse.json(
      { error: "invalid_token" },
      {
        status: 401,
        headers: { "www-authenticate": 'DPoP error="invalid_token"' },
      },
    );
  }),
  ...[PEAR, ELSEWHERE].flatMap((origin) =>
    ["com.atproto.space.listSpaces", "network.habitat.space.listSpaces"].map(
      (nsid) =>
        http.get(`${origin}/xrpc/${nsid}`, ({ request }) => {
          proxies.push(request.headers.get("atproto-proxy"));
          authorizations.push(request.headers.get("authorization"));
          return HttpResponse.json({ spaces: [] });
        }),
    ),
  ),
);

// proofKey is the public key a request's DPoP proof is signed with. Pear
// refuses a token sent with another session's.
function proofKey(request: Request): string {
  const [header] = request.headers.get("dpop")!.split(".");
  const json = atob(header!.replaceAll("-", "+").replaceAll("_", "/"));
  return (JSON.parse(json) as { jwk: { x: string } }).jwk.x;
}

beforeAll(() => server.listen({ onUnhandledRequest: "error" }));
afterAll(() => server.close());

// storeSession saves did's session as if it had signed in at `at`, with an
// access token that expires in `expiresIn` milliseconds. With connector it is
// that connector's session, with an access token of its own.
async function storeSession(
  did: string,
  {
    expiresIn,
    at = PEAR,
    connector,
    access = connector ? `access-${connector}` : "access-0",
  }: {
    expiresIn: number;
    at?: string;
    connector?: ConnectorId;
    access?: string;
  },
) {
  await new DrizzleSessionStore(
    getDb(env),
    env.APP_CREDENTIALS_KEY,
    connector && `connector:${connector}`,
  ).set(did, {
    dpopKey: await JoseKey.generate(["ES256"]),
    authMethod: { method: "none" },
    tokenSet: {
      iss: at,
      sub: did,
      aud: at,
      scope: "atproto",
      access_token: access,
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
  authorizations = [];
  refreshedBy = [];
  duringRefresh = async () => {};
  outage = undefined;
  pds = PEAR;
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

// storedKey is the public key of DID's session, as proofKey reads one.
async function storedKey(): Promise<string> {
  const store = new DrizzleSessionStore(getDb(env), env.APP_CREDENTIALS_KEY);
  const session = await store.get(DID);
  return (session!.dpopKey.bareJwk as { x: string }).x;
}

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

  it("a session pear refuses mid-call, and won't refresh, is forgotten", async () => {
    await storeSession(DID, { expiresIn: FRESH });
    refusal = { status: 400, error: "invalid_grant" };
    const res = await userHost().send(get("/xrpc/x.y.expired"));
    assert.strictEqual(res.status, 401);
    assert.deepStrictEqual(refreshes, ["refresh-0"]);
    assert.deepStrictEqual(await sessionRows(), []);
  });

  it.each([undefined, "slack"] as const)(
    "a session pear still refuses once refreshed is forgotten (connector: %s)",
    async (connector) => {
      await storeSession(DID, { expiresIn: FRESH, connector });
      const session = new PdsSession(env, DID, async () => {}, connector);
      const res = await session.send(get("/xrpc/x.y.expired"));
      assert.strictEqual(res.status, 401);
      assert.deepStrictEqual(refreshes, ["refresh-0"]);
      assert.deepStrictEqual(await sessionRows(), []);
    },
  );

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

  it("forgets a session that can't be opened", async () => {
    await storeSession(DID, { expiresIn: FRESH });
    await getDb(env)
      .update(oauthSessions)
      .set({ value: new Uint8Array(40) });
    const res = await userHost().send(get("/xrpc/x.y.z"));
    assert.strictEqual(res.status, 401);
    assert.deepStrictEqual(await sessionRows(), []);
  });
});

// Each way for pear, or the account's DID document, to end a session for good.
const ENDINGS: [string, () => void][] = [
  [
    "a refresh refused with invalid_grant",
    () => (refusal = { status: 400, error: "invalid_grant" }),
  ],
  [
    "a refresh refused with invalid_scope",
    () => (refusal = { status: 400, error: "invalid_scope" }),
  ],
  // What pear answers once its oauth_server_secret has changed.
  [
    "a refresh refused with invalid_request",
    () => (refusal = { status: 400, error: "invalid_request" }),
  ],
  // The OAuth client says so only in the message of a TypeError.
  ["its account's move to another server", () => (pds = ELSEWHERE)],
];

describe("a session that is over", () => {
  describe.each([undefined, "slack"] as const)(
    "(connector: %s)",
    (connector) => {
      const host = () => new PdsSession(env, DID, async () => {}, connector);

      it.each(ENDINGS)("is forgotten after %s", async (_, end) => {
        await storeSession(DID, { expiresIn: EXPIRING, connector });
        end();
        const res = await host().send(get("/xrpc/x.y.z"));
        assert.strictEqual(res.status, 401);
        assert.deepStrictEqual(await sessionRows(), []);
      });

      it.each(ENDINGS)(
        "is forgotten when its token is refused mid-call, then %s",
        async (_, end) => {
          await storeSession(DID, { expiresIn: FRESH, connector });
          end();
          const res = await host().send(get("/xrpc/x.y.expired"));
          assert.strictEqual(res.status, 401);
          assert.deepStrictEqual(await sessionRows(), []);
        },
      );
    },
  );

  // An admin can connect only a group that isn't connected.
  it.each(ENDINGS)("disconnects its group after %s", async (_, end) => {
    const db = getDb(env);
    await upsertConnectedOrg(db, {
      orgDid: DID,
      name: "group",
      connectedBy: "did:web:admin.test",
    });
    await storeSession(DID, { expiresIn: EXPIRING });
    end();
    // Inside the object: an RPC rejection would also be logged as uncaught.
    await runInDurableObject(groupHost(), async (host) => {
      const status = await host.status().catch((e: unknown) => String(e));
      assert.deepInclude(status, { _tag: "Unavailable" });
    });
    assert.isFalse(await isConnectedOrg(db, DID));
    assert.deepStrictEqual(await sessionRows(), []);
  });
});

// Nothing here says the session is over: pear is down or restarting, or it
// couldn't read the client's metadata from the app (invalid_client).
describe("a session that can't be restored for now", () => {
  const FAILURES: [string, () => void][] = [
    ["a refresh answered 503", () => (outage = { at: "token", status: 503 })],
    ["a refresh with no answer", () => (outage = { at: "token" })],
    [
      "a refresh answered server_error",
      () => (refusal = { status: 500, error: "server_error" }),
    ],
    [
      "a refresh answered invalid_client",
      () => (refusal = { status: 401, error: "invalid_client" }),
    ],
    ["metadata answered 503", () => (outage = { at: "metadata", status: 503 })],
    ["metadata with no answer", () => (outage = { at: "metadata" })],
    [
      "an identity answered 503",
      () => (outage = { at: "identity", status: 503 }),
    ],
    ["an identity with no answer", () => (outage = { at: "identity" })],
  ];
  const recover = () => {
    outage = undefined;
    refusal = undefined;
  };
  // A session's host, which must not take the failure for the session's end.
  const hostOf = (connector?: ConnectorId, on: Env = env) =>
    new PdsSession(on, DID, async () => assert.fail("forgotten"), connector);
  const rejects = async (call: Promise<unknown>) => {
    const error = await call.then(
      (answer) => assert.fail(`it answered ${JSON.stringify(answer)}`),
      (e: unknown) => e,
    );
    assert.strictEqual((error as { _tag?: string })._tag, "PdsUnreachable");
  };

  describe.each([undefined, "slack"] as const)(
    "(connector: %s)",
    (connector) => {
      it.each(FAILURES)(
        "is kept after %s, and works afterwards",
        async (_, fail) => {
          await storeSession(DID, { expiresIn: EXPIRING, connector });
          const rows = await sessionRows();
          const host = hostOf(connector);
          fail();
          await rejects(host.send(get("/xrpc/x.y.z")));
          await rejects(host.status());
          assert.deepStrictEqual(await sessionRows(), rows);
          recover();
          const res = await host.send(get("/xrpc/x.y.z"));
          assert.deepStrictEqual(await res.json(), { auth: "DPoP access-1" });
          assert.strictEqual(refreshes.at(-1), "refresh-0");
        },
      );

      it.each(FAILURES.slice(0, 4))(
        "is kept when its token is refused mid-call, then %s",
        async (_, fail) => {
          await storeSession(DID, {
            expiresIn: FRESH,
            connector,
            access: "access-0",
          });
          const rows = await sessionRows();
          const host = hostOf(connector);
          fail();
          await rejects(host.send(get("/xrpc/x.y.stale")));
          assert.deepStrictEqual(await sessionRows(), rows);
          recover();
          const res = await host.send(get("/xrpc/x.y.stale"));
          assert.deepStrictEqual(await res.json(), { auth: "DPoP access-1" });
        },
      );
    },
  );

  it("is kept, unexpired, when the metadata is answered 503 once", async () => {
    await storeSession(DID, { expiresIn: FRESH });
    const rows = await sessionRows();
    const host = hostOf();
    outage = { at: "metadata", status: 503 };
    await rejects(host.send(get("/xrpc/x.y.z")));
    recover();
    const res = await host.send(get("/xrpc/x.y.z"));
    assert.deepStrictEqual(await res.json(), { auth: "DPoP access-0" });
    assert.deepStrictEqual(refreshes, []);
    assert.deepStrictEqual(await sessionRows(), rows);
  });

  // The OAuth client takes a TypeError for a broken session.
  it.each([Error, TypeError])(
    "is kept when it can't be read from the database (%o)",
    async (Failure) => {
      await storeSession(DID, { expiresIn: FRESH });
      const rows = await sessionRows();
      let failing = true;
      const DB = afterRead(async () => {
        if (failing) throw new Failure("the database is down");
      });
      const host = hostOf(undefined, { ...env, DB });
      await rejects(host.send(get("/xrpc/x.y.z")));
      assert.deepStrictEqual(await sessionRows(), rows);
      failing = false;
      const res = await host.send(get("/xrpc/x.y.z"));
      assert.strictEqual(res.status, 200);
    },
  );

  // The same kind of error as an account that moved, but for its message.
  it("is kept after a refresh whose fetch throws a TypeError", async () => {
    await storeSession(DID, { expiresIn: EXPIRING });
    const rows = await sessionRows();
    outage = { at: "token" };
    let error: unknown = await hostOf()
      .send(get("/xrpc/x.y.z"))
      .then(
        () => assert.fail("it answered"),
        (e: unknown) => e,
      );
    const causes: unknown[] = [];
    for (; error instanceof Error; error = error.cause) causes.push(error);
    assert.isTrue(causes.some((e) => e instanceof TypeError));
    assert.deepStrictEqual(await sessionRows(), rows);
  });

  it("is not the one used next, when another was stored meanwhile", async () => {
    await storeSession(DID, { expiresIn: EXPIRING });
    const host = hostOf();
    outage = { at: "token", status: 503 };
    duringRefresh = () =>
      storeSession(DID, { expiresIn: FRESH, access: "access-new" });
    await rejects(host.send(get("/xrpc/x.y.z")));
    assert.lengthOf(await sessionRows(), 1);
    const res = await host.send(get("/xrpc/x.y.z"));
    assert.deepStrictEqual(await res.json(), { auth: "DPoP access-new" });
    assert.deepStrictEqual(refreshes, ["refresh-0"]);
  });

  it("leaves its group connected", async () => {
    const db = getDb(env);
    await upsertConnectedOrg(db, {
      orgDid: DID,
      name: "group",
      connectedBy: "did:web:admin.test",
    });
    await storeSession(DID, { expiresIn: EXPIRING });
    outage = { at: "token", status: 503 };
    // Inside the object: an RPC rejection would also be logged as uncaught.
    await runInDurableObject(groupHost(), (host) => rejects(host.status()));
    assert.isTrue(await isConnectedOrg(db, DID));
    assert.lengthOf(await sessionRows(), 1);
  });

  it.effect("doesn't sign the member out: the call got no answer", () =>
    Effect.gen(function* () {
      yield* Effect.promise(() => storeSession(DID, { expiresIn: EXPIRING }));
      outage = { at: "token", status: 503 };
      const xrpc = yield* Xrpc;
      const error = yield* xrpc
        .asUser(DID)
        .call(com.atproto.space.listSpaces.main, { params: {} })
        .pipe(Effect.flip);
      assert.deepInclude(error, { _tag: "HabitatError", status: 0 });
    }).pipe(Effect.provide(LiveXrpc)),
  );
});

describe("PdsSession.fetch", () => {
  it("reaches a path or APP_HABITAT_URL with the session, and refuses any other origin", async () => {
    await storeSession(DID, { expiresIn: FRESH });
    const session = new PdsSession(env, DID, async () => {});
    for (const target of ["/xrpc/x.y.z", `${PEAR}/xrpc/x.y.z`]) {
      const res = await session.fetch(target);
      assert.deepStrictEqual(await res.json(), { auth: "DPoP access-0" });
    }
    // The token and DPoP proof would go to whatever host is named: refused
    // before anything is sent (an unhandled request fails the test).
    const refused = await session.fetch(`${ELSEWHERE}/xrpc/x.y.z`).then(
      () => undefined,
      (error: unknown) => error,
    );
    assert.instanceOf(refused, Error);
    assert.include((refused as Error).message, ELSEWHERE);
  });
});

// Each refusal of a refresh that ends a session: the OAuth client takes the
// first for the end itself, the second only PdsSession does.
const REFUSALS = [
  { status: 400, error: "invalid_grant" },
  { status: 400, error: "invalid_scope" },
];

describe("a session stored while the one before it fails to restore", () => {
  it.each(REFUSALS)(
    "stays, and is what the next call uses ($error)",
    async (refused) => {
      await storeSession(DID, { expiresIn: EXPIRING });
      refusal = refused;
      duringRefresh = () =>
        storeSession(DID, { expiresIn: FRESH, access: "access-new" });

      const failed = await userHost().send(get("/xrpc/x.y.z"));
      assert.strictEqual(failed.status, 401);

      assert.lengthOf(await sessionRows(), 1);
      const res = await userHost().send(get("/xrpc/x.y.z"));
      assert.deepStrictEqual(await res.json(), { auth: "DPoP access-new" });
      assert.deepStrictEqual(refreshes, ["refresh-0"]);
    },
  );

  it.each(REFUSALS)("keeps its group connected ($error)", async (refused) => {
    const db = getDb(env);
    await upsertConnectedOrg(db, {
      orgDid: DID,
      name: "group",
      connectedBy: "did:web:admin.test",
    });
    await storeSession(DID, { expiresIn: EXPIRING });
    refusal = refused;
    duringRefresh = () => storeSession(DID, { expiresIn: FRESH });
    assert.strictEqual((await groupHost().status())._tag, "Unavailable");
    assert.isTrue(await isConnectedOrg(db, DID));
  });

  it("stays when there was none before it", async () => {
    // Stored right after the restore read that there is none.
    let stored = false;
    const session = new PdsSession(
      {
        ...env,
        DB: afterRead(async () => {
          if (stored) return;
          stored = true;
          await storeSession(DID, { expiresIn: FRESH });
        }),
      },
      DID,
      async () => {},
    );
    assert.strictEqual((await session.status())._tag, "Unavailable");
    assert.isTrue(stored);
    assert.lengthOf(await sessionRows(), 1);
    assert.strictEqual((await session.status())._tag, "Usable");
  });
});

describe("a session stored while the one before it is in use", () => {
  const storeNew = () =>
    storeSession(DID, { expiresIn: FRESH, access: "access-new" });
  const newAnswer = async () => ({
    auth: "DPoP access-new",
    key: await storedKey(),
  });

  it("is not replaced by the old one refreshed, and answers the calls that waited", async () => {
    await storeSession(DID, { expiresIn: EXPIRING });
    let after: Promise<unknown> | undefined;
    duringRefresh = async () => {
      await storeNew();
      after = userHost()
        .send(get("/xrpc/x.y.key"))
        .then((res) => res.json());
    };
    const before = await userHost().send(get("/xrpc/x.y.key"));
    assert.deepStrictEqual(await before.json(), await newAnswer());
    assert.deepStrictEqual(await after, await newAnswer());
    assert.deepStrictEqual(refreshes, ["refresh-0"]);
    assert.lengthOf(await sessionRows(), 1);
  });

  it("answers a call whose session was read before it", async () => {
    await storeSession(DID, { expiresIn: FRESH });
    let stored = false;
    const session = new PdsSession(
      {
        ...env,
        DB: afterRead(async () => {
          if (stored) return;
          stored = true;
          await storeNew();
        }),
      },
      DID,
      async () => {},
    );
    const res = await session.send(get("/xrpc/x.y.key"));
    assert.isTrue(stored);
    assert.deepStrictEqual(await res.json(), await newAnswer());
  });

  it("answers a call that pear refused with the old one", async () => {
    await storeSession(DID, { expiresIn: FRESH });
    const res = await userHost().send(get("/xrpc/x.y.replaced"));
    assert.strictEqual(res.status, 200);
    assert.deepStrictEqual(await res.json(), await newAnswer());
    // Neither was refreshed: the new one is as it was stored.
    assert.deepStrictEqual(refreshes, []);
  });

  it("stays gone when it was deleted instead", async () => {
    await storeSession(DID, { expiresIn: EXPIRING });
    duringRefresh = async () => void (await getDb(env).delete(oauthSessions));
    const res = await userHost().send(get("/xrpc/x.y.z"));
    assert.strictEqual(res.status, 401);
    assert.deepStrictEqual(await sessionRows(), []);
  });
});

// afterRead is the app's database, with something done after each read of a
// session and before its answer is given.
function afterRead(then: () => Promise<void>): D1Database {
  const wrap = (stmt: D1PreparedStatement): D1PreparedStatement =>
    new Proxy(stmt, {
      get(target, key) {
        const value = Reflect.get(target, key) as unknown;
        if (typeof value !== "function") return value;
        const method = value.bind(target) as (...args: unknown[]) => unknown;
        if (key === "bind") {
          return (...args: unknown[]) =>
            wrap(method(...args) as D1PreparedStatement);
        }
        return async (...args: unknown[]) => {
          const answer = await method(...args);
          await then();
          return answer;
        };
      },
    });
  return new Proxy(env.DB, {
    get(target, key) {
      if (key === "prepare") {
        return (sql: string) => {
          const stmt = target.prepare(sql);
          return /^select .* from "oauth_sessions"/.test(sql)
            ? wrap(stmt)
            : stmt;
        };
      }
      const value = Reflect.get(target, key) as unknown;
      return typeof value === "function" ? value.bind(target) : value;
    },
  });
}

describe("GroupHost", () => {
  it("GroupHost.send makes the call with the group's session", async () => {
    await storeSession(DID, { expiresIn: FRESH });
    const res = await groupHost().send(get("/xrpc/x.y.z"));
    assert.deepStrictEqual(await res.json(), { auth: "DPoP access-0" });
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

describe("a connector's session", () => {
  const slackGroup = () =>
    env.SLACK_CONNECTOR.get(env.SLACK_CONNECTOR.idFromName(DID));
  // A call the Slack group object makes to pear. It runs inside the object:
  // an RPC rejection would also be logged as uncaught.
  const listSpaces = () =>
    runInDurableObject(slackGroup(), (group) => group.listSpaces("x.y.type"));
  // The PearError a failing one of those calls sends over RPC.
  const failure = async () => {
    try {
      await listSpaces();
    } catch (err) {
      return fromRpcError(err) as PearError;
    }
    return assert.fail("the call succeeded");
  };

  it("is what the connector's group object sends with, not the group's own", async () => {
    await storeSession(DID, { expiresIn: FRESH });
    await storeSession(DID, { expiresIn: FRESH, connector: "slack" });
    assert.deepStrictEqual(await listSpaces(), []);
    assert.deepStrictEqual(authorizations, ["DPoP access-slack"]);
  });

  it("is refreshed as the connector's own client", async () => {
    await storeSession(DID, { expiresIn: EXPIRING, connector: "slack" });
    await listSpaces();
    assert.deepStrictEqual(refreshedBy, [
      `${env.APP_BASE_URL}/oauth/connectors/slack/client-metadata.json`,
    ]);
  });

  it("is required: the group's own session doesn't stand in for it", async () => {
    await storeSession(DID, { expiresIn: FRESH });
    const error = await failure();
    assert.instanceOf(error, PearError);
    assert.strictEqual(error.status, 401);
    assert.strictEqual(error.error, "SessionUnavailable");
    assert.deepStrictEqual(authorizations, []);
  });

  it("is all that is forgotten when it cannot be restored", async () => {
    const db = getDb(env);
    await upsertConnectedOrg(db, {
      orgDid: DID,
      name: "group",
      connectedBy: "did:web:admin.test",
    });
    await storeSession(DID, { expiresIn: FRESH });
    await storeSession(DID, { expiresIn: FRESH, connector: "gong" });
    const others = await sessionRows();
    await storeSession(DID, { expiresIn: EXPIRING, connector: "slack" });
    refusal = { status: 400, error: "invalid_grant" };

    const error = await failure();

    assert.strictEqual(error.error, "SessionUnavailable");
    assert.deepStrictEqual(refreshes, ["refresh-0"]);
    assert.sameDeepMembers(await sessionRows(), others);
    assert.isTrue(await isConnectedOrg(db, DID));
  });

  it("only reaches XRPC paths on its server", async () => {
    await storeSession(DID, { expiresIn: FRESH, connector: "slack" });
    const fetchHandler = connectorPearFetch(env, "slack", DID);
    // Both targets answer, so only the check on the path keeps a call from
    // them.
    const arrived: string[] = [];
    const targets = [`${ELSEWHERE}/xrpc/x.y.z`, `${PEAR}/oauth/token`];
    server.use(
      ...targets.map((url) =>
        http.all(url, ({ request }) => {
          arrived.push(request.url);
          return HttpResponse.json({});
        }),
      ),
    );
    try {
      const errors: unknown[] = [];
      for (const path of [targets[0]!, "/oauth/token"]) {
        errors.push(
          await fetchHandler(path, {}).then(
            () => "answered",
            (e: unknown) => e,
          ),
        );
      }
      assert.deepStrictEqual(arrived, []);
      for (const error of errors) {
        assert.match(String(error), /starting with "\/xrpc\/"/);
      }
    } finally {
      server.resetHandlers();
    }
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
