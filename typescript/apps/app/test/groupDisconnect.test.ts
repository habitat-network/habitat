import { env } from "cloudflare:workers";
import type { DidString } from "@atproto/syntax";
import { Effect, Layer } from "effect";
import { http, HttpResponse } from "msw";
import { setupServer } from "msw/node";
import { afterAll, beforeAll, beforeEach, expect, it } from "vitest";
import { getDb, isConnectedOrg, upsertConnectedOrg } from "@/db";
import { oauthSessions } from "@/db/schema";
import { ALL_CONNECTORS } from "@/server/connectors/catalog";
import { AppEnv, Database, OAuth } from "@/server/effect/services";
import { disconnectGroup } from "@/server/group/connection";
import { connectorSessions } from "@/server/oauth";
import { storeConnectorSession } from "./connectorSession";
import { ADMIN_ROLE, fakeGroupAccess } from "./fakeGroup";

// Disconnecting a group ends every connector's session for it: the real OAuth
// clients and stores against a fake pear that takes revocations.

const PEAR = env.APP_HABITAT_URL;
const ORG = "did:web:org.example" as DidString;
const OTHER = "did:web:other.example" as DidString;
const ADMIN = "did:plc:admin" as DidString;

// What pear was asked to revoke: the token, by the client that asked.
let revoked: Record<string, string>;

const server = setupServer(
  http.get(`${PEAR}/.well-known/oauth-protected-resource`, () =>
    HttpResponse.json({ resource: PEAR, authorization_servers: [PEAR] }),
  ),
  http.get(`${PEAR}/.well-known/oauth-authorization-server`, () =>
    HttpResponse.json({
      issuer: PEAR,
      authorization_endpoint: `${PEAR}/oauth/authorize`,
      token_endpoint: `${PEAR}/oauth/token`,
      revocation_endpoint: `${PEAR}/oauth/revoke`,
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
  http.post(`${PEAR}/oauth/revoke`, async ({ request }) => {
    const form = new URLSearchParams(await request.text());
    revoked[form.get("client_id")!] = form.get("token")!;
    return HttpResponse.json({});
  }),
);

beforeAll(() => server.listen({ onUnhandledRequest: "error" }));
afterAll(() => server.close());

beforeEach(async () => {
  revoked = {};
  await getDb(env).delete(oauthSessions);
  await upsertConnectedOrg(getDb(env), {
    orgDid: ORG,
    name: "Org",
    connectedBy: ADMIN,
  });
  for (const { id } of ALL_CONNECTORS) {
    await storeConnectorSession(id, ORG);
    await storeConnectorSession(id, OTHER);
  }
});

// disconnect disconnects ORG where only Slack is enabled.
const disconnect = () =>
  Effect.runPromise(
    disconnectGroup(ADMIN, ORG).pipe(
      Effect.provide(
        Layer.mergeAll(
          fakeGroupAccess({
            roles: [ADMIN_ROLE],
            memberships: [{ rkey: ADMIN, value: { roles: ["admin"] } }],
          }),
          Layer.succeed(AppEnv, {
            ...env,
            APP_CONNECTORS: "slack",
          } as unknown as Env),
          Layer.succeed(Database, getDb(env)),
          Layer.succeed(OAuth, { revoke: async () => {} } as never),
        ),
      ),
    ),
  );

// holding is the connectors with a session for org.
async function holding(org: DidString) {
  const ids: string[] = [];
  for (const { id } of ALL_CONNECTORS) {
    if (await connectorSessions(env, id).get(org)) ids.push(id);
  }
  return ids;
}

const clientId = (id: string) =>
  `${env.APP_BASE_URL}/oauth/connectors/${id}/client-metadata.json`;
const everyone = ALL_CONNECTORS.map((c) => c.id);

it("revokes and forgets every connector's session, enabled or not", async () => {
  await disconnect();
  expect(await holding(ORG)).toEqual([]);
  expect(revoked).toEqual(
    Object.fromEntries(everyone.map((id) => [clientId(id), `access-${id}`])),
  );
  expect(await isConnectedOrg(getDb(env), ORG)).toBe(false);
});

it("goes on past a session that can't be revoked, and forgets it too", async () => {
  // Not a session: opening it to revoke it fails.
  await getDb(env)
    .insert(oauthSessions)
    .values({
      did: `connector:slack|${ORG}`,
      value: new Uint8Array(40),
      updatedAt: 0,
    })
    .onConflictDoUpdate({
      target: oauthSessions.did,
      set: { value: new Uint8Array(40) },
    });
  await disconnect();
  expect(await getDb(env).select().from(oauthSessions)).toHaveLength(
    ALL_CONNECTORS.length,
  );
  expect(Object.keys(revoked).sort()).toEqual(
    everyone
      .filter((id) => id !== "slack")
      .map(clientId)
      .sort(),
  );
  expect(await isConnectedOrg(getDb(env), ORG)).toBe(false);
});

it("leaves another group's sessions", async () => {
  await disconnect();
  expect(await holding(OTHER)).toEqual(everyone);
});
