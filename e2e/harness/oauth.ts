import { createHash, randomBytes } from "node:crypto";
import type { Page } from "@playwright/test";
import { CHALK_ORIGIN, PEAR_ORIGIN } from "./pear";

const s256 = (verifier: string) =>
  createHash("sha256").update(verifier).digest("base64url");

/**
 * Pear's MCP OAuth endpoints accept dynamic client registration, which makes
 * them the one way to drive a full member sign-in (handle -> password ->
 * consent -> redirect with a code) without any external client or PDS.
 */
export interface McpClient {
  clientId: string;
  redirectUri: string;
  /** Builds the /authorize URL a browser is sent to, with a fresh PKCE challenge. */
  authorizeUrl(): { url: string; codeVerifier: string; state: string };
}

export async function registerMcpClient(
  api: { baseUrl: string },
  browserOrigin: string,
  redirectUri = "http://localhost:9999/callback",
  clientName = "E2E client",
): Promise<McpClient> {
  const res = await fetch(`${api.baseUrl}/mcp/oauth/register`, {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({
      client_name: clientName,
      redirect_uris: [redirectUri],
      grant_types: ["authorization_code"],
      response_types: ["code"],
      token_endpoint_auth_method: "none",
    }),
  });
  if (!res.ok)
    throw new Error(`register client ${res.status}: ${await res.text()}`);
  const { client_id: clientId } = (await res.json()) as { client_id: string };
  return {
    clientId,
    redirectUri,
    authorizeUrl() {
      const codeVerifier = randomBytes(32).toString("base64url");
      const state = randomBytes(8).toString("hex");
      const params = new URLSearchParams({
        response_type: "code",
        client_id: clientId,
        redirect_uri: redirectUri,
        state,
        code_challenge: s256(codeVerifier),
        code_challenge_method: "S256",
        scope: "mcp",
      });
      return {
        url: `${browserOrigin}/mcp/oauth/authorize?${params}`,
        codeVerifier,
        state,
      };
    },
  };
}

/**
 * A session of the Habitat app's own client for a group, asking for every
 * scope that client may ask for. The test takes the app's place: `page`,
 * which is on the app, goes through pear's sign-in and consent (`authorize`,
 * which ends by authorizing), and the code meant for the app's callback is
 * exchanged here.
 */
export async function appGroupSession(
  api: { baseUrl: string },
  page: Page,
  { group, admin }: { group: string; admin: string },
  authorize: () => Promise<void>,
): Promise<{ accessToken: string; scope: string }> {
  const client = {
    client_id: `${CHALK_ORIGIN}/oauth/client-metadata.json`,
    redirect_uri: `${CHALK_ORIGIN}/oauth/callback`,
  };
  const { scope } = await page.evaluate(
    async (url) => (await fetch(url)).json() as Promise<{ scope: string }>,
    client.client_id,
  );
  const post = async (path: string, form: Record<string, string>) => {
    const res = await fetch(`${api.baseUrl}${path}`, {
      method: "POST",
      body: new URLSearchParams(form),
    });
    const text = await res.text();
    if (!res.ok) throw new Error(`${path} ${res.status}: ${text}`);
    return JSON.parse(text) as Record<string, string>;
  };
  const verifier = randomBytes(32).toString("base64url");
  const { request_uri } = await post("/oauth/par", {
    ...client,
    response_type: "code",
    scope,
    state: randomBytes(8).toString("hex"),
    code_challenge: s256(verifier),
    code_challenge_method: "S256",
    login_hint: group,
  });

  const callback = (url: URL) => url.href.startsWith(client.redirect_uri);
  let code: string | null = null;
  await page.route(callback, (route) => {
    code = new URL(route.request().url()).searchParams.get("code");
    return route.fulfill({ contentType: "text/plain", body: "signed in" });
  });
  const params = new URLSearchParams({
    client_id: client.client_id,
    request_uri: request_uri!,
    login_hint: admin,
  });
  await page.goto(`${PEAR_ORIGIN}/oauth/authorize?${params}`);
  await authorize();
  await page.waitForURL(callback);
  await page.unroute(callback);
  if (!code) throw new Error(`no code at ${page.url()}`);

  const token = await post("/oauth/token", {
    ...client,
    grant_type: "authorization_code",
    code,
    code_verifier: verifier,
  });
  return { accessToken: token.access_token!, scope: token.scope! };
}
