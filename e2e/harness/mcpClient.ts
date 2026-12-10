import { expect, type Page } from "@playwright/test";
import {
  Client,
  StreamableHTTPClientTransport,
  UnauthorizedError,
  type ElicitRequest,
  type ElicitResult,
  type FetchLike,
  type OAuthClientProvider,
  type OAuthClientInformationMixed,
  type OAuthTokens,
} from "@modelcontextprotocol/client";
import { ChalkApp } from "./pages/chalkApp";
import { MemberLoginPage } from "./pages/memberLogin";
import { PDS_ORIGIN, PEAR_ORIGIN } from "./pear";
import type { PdsAccount } from "./pds";

const REDIRECT_URI = "http://localhost:9999/callback";

/**
 * fetch for Node, which can't resolve the test domain: sends requests for
 * PEAR_ORIGIN to the pear the harness started (E2E_PEAR_ADDRESS, plain HTTP).
 */
export const pearFetch: FetchLike = (url, init) => {
  const u = new URL(url.toString());
  if (u.origin === PEAR_ORIGIN)
    return fetch(
      `http://${process.env.E2E_PEAR_ADDRESS}${u.pathname}${u.search}`,
      init,
    );
  return fetch(url, init);
};

export interface McpSession extends Client {
  /** The access token the OAuth flow ended with. */
  accessToken(): string;
}

const CONSENT_PATH = /\/ui\/login\/consent/;

/** Answers a server's elicitation/create request, as a person would. */
export type ElicitHandler = (
  params: ElicitRequest["params"],
) => Promise<ElicitResult>;

/**
 * An MCP client, as Claude or Cursor would be, authorized by a member in the
 * browser: connects to the org's MCP endpoint, is sent to /authorize, and
 * `page` signs in as `account` (handle, then the account's PDS) and runs
 * `consent` on pear's consent screen. When the browser already holds a pear
 * session for `account`, pear skips the handle prompt and the PDS and goes
 * straight to consent; `expectSession` asserts that it did (true) or did not
 * (false), and either is accepted when it is left out. The client keeps its
 * registration, tokens and PKCE verifier in memory, and comes back connected
 * with the granted token. With `elicit`, the connected client declares
 * elicitation (form and URL modes) and answers the server's elicitation
 * requests with it; without, it declares no elicitation.
 */
export async function authorizeMcpClient(opts: {
  page: Page;
  account: PdsAccount;
  org: string;
  consent: (page: Page) => Promise<void>;
  expectSession?: boolean;
  elicit?: ElicitHandler;
}): Promise<McpSession> {
  const { page, account, org, consent, expectSession, elicit } = opts;
  let clientInfo: OAuthClientInformationMixed | undefined;
  let tokens: OAuthTokens | undefined;
  let verifier = "";
  let callbackParams: URLSearchParams | undefined;

  await page.route(`${REDIRECT_URI}**`, (route) =>
    route.fulfill({ status: 200, body: "callback" }),
  );

  const provider: OAuthClientProvider = {
    get redirectUrl() {
      return REDIRECT_URI;
    },
    get clientMetadata() {
      return {
        client_name: "E2E MCP client",
        redirect_uris: [REDIRECT_URI],
        grant_types: ["authorization_code"],
        response_types: ["code"],
        token_endpoint_auth_method: "none",
      };
    },
    clientInformation: () => clientInfo,
    saveClientInformation: (info) => {
      clientInfo = info;
    },
    tokens: () => tokens,
    saveTokens: (t) => {
      tokens = t;
    },
    saveCodeVerifier: (v) => {
      verifier = v;
    },
    codeVerifier: () => verifier,
    // Pear's authorization server requires a state of at least 8 characters.
    state: () => crypto.randomUUID(),
    async redirectToAuthorization(url) {
      const callback = page.waitForRequest((r) =>
        r.url().startsWith(REDIRECT_URI),
      );
      await page.goto(url.toString());
      await expect(page).toHaveURL(/\/ui\/login\/(mcp|consent)/);
      const usedSession = CONSENT_PATH.test(new URL(page.url()).pathname);
      if (expectSession !== undefined)
        expect(
          usedSession,
          expectSession
            ? "the pear session should skip the handle prompt"
            : "the handle prompt should be shown",
        ).toBe(expectSession);
      if (!usedSession) {
        await new MemberLoginPage(page).submitIdentifier(account.handle);
        // A session for the account just entered also stands in for the PDS.
        await page.waitForURL(
          (u) => u.origin === PDS_ORIGIN || CONSENT_PATH.test(u.pathname),
        );
        if (!CONSENT_PATH.test(new URL(page.url()).pathname))
          await new ChalkApp(page).pdsSignIn(account);
      }
      await expect(page).toHaveURL(CONSENT_PATH);
      await consent(page);
      // Keep the whole response: the client checks its "iss" (RFC 9207).
      callbackParams = new URL((await callback).url()).searchParams;
      expect(callbackParams.get("code"), "the authorization code").toBeTruthy();
    },
  };

  const endpoint = new URL(`${PEAR_ORIGIN}/mcp/${org}`);
  const connect = async () => {
    const transport = new StreamableHTTPClientTransport(endpoint, {
      authProvider: provider,
      fetch: pearFetch,
    });
    const client = new Client(
      { name: "e2e", version: "1.0.0" },
      elicit ? { capabilities: { elicitation: { form: {}, url: {} } } } : {},
    );
    if (elicit)
      client.setRequestHandler("elicitation/create", (req) =>
        elicit(req.params),
      );
    await client.connect(transport);
    return { client, transport };
  };

  // The first connect is refused (401), which sends the browser through
  // consent; the code is then redeemed and a new connection uses the token.
  const first = new StreamableHTTPClientTransport(endpoint, {
    authProvider: provider,
    fetch: pearFetch,
  });
  await new Client({ name: "e2e", version: "1.0.0" }).connect(first).then(
    () => {
      throw new Error("expected the MCP endpoint to ask for authorization");
    },
    (e) => {
      if (!(e instanceof UnauthorizedError)) throw e;
    },
  );
  if (!callbackParams)
    throw new Error("the browser did not return an authorization code");
  await first.finishAuth(callbackParams);

  const { client } = await connect();
  return Object.assign(client, {
    accessToken() {
      if (!tokens) throw new Error("no access token");
      return tokens.access_token;
    },
  });
}

/**
 * Connects to `url` with a bearer token that was granted elsewhere (no
 * OAuth flow); rejects with the transport's error if it is refused.
 */
export async function connectWithToken(
  url: string,
  token: string,
): Promise<Client> {
  const client = new Client({ name: "e2e", version: "1.0.0" });
  await client.connect(
    new StreamableHTTPClientTransport(new URL(url), {
      authProvider: { token: async () => token },
      fetch: pearFetch,
    }),
  );
  return client;
}
