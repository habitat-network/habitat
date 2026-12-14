import { type Agent, type DidString, type FetchHandler } from "@atproto/lex";
import {
  BrowserOAuthClient,
  OAuthCallbackError,
  oauthRedirectUriSchema,
  type OAuthSession,
} from "@atproto/oauth-client-browser";
import { HabitatIdentityResolver } from "@habitat-network/habitat";
import clientMetadata from "./clientMetadata";
import { authorizeUrlFor } from "./emailSignIn";
import { forgetRememberedLogin } from "./rememberedLogin";

export class AuthManager implements Agent {
  private client: BrowserOAuthClient;
  private serverUrl: string;
  private session: OAuthSession | undefined;
  private onUnauthenticated: (error?: string) => void;
  private initPromise: Promise<void> | undefined;

  get did(): DidString | undefined {
    return this.session?.did as DidString | undefined;
  }

  // Implements @atproto/lex's Agent.fetchHandler so AuthManager can be passed
  // straight to `xrpc()`.
  fetchHandler: FetchHandler = (path, init): Promise<Response> =>
    this.fetch(path, init.method, init.body, new Headers(init.headers));

  constructor(
    appName: string,
    baseUrl: string,
    serverUrl: string,
    onUnauthenticated: (error?: string) => void,
    // Must match the scope of the client metadata the app serves.
    scope?: string,
  ) {
    this.onUnauthenticated = onUnauthenticated;
    this.serverUrl = serverUrl;
    this.client = new BrowserOAuthClient({
      clientMetadata: clientMetadata(appName, baseUrl, scope),
      // Resolve handles/DIDs through the habitat instance's own identity
      // endpoint rather than the public network, since it also hosts
      // identities the public network doesn't know about.
      identityResolver: new HabitatIdentityResolver(serverUrl),
      // Return the authorization code in the query string, not the URL fragment:
      // fosite rejects fragment mode for this client, and the frontend uses hash
      // routing, so callback params in the fragment would collide with the router.
      responseMode: "query",
    });
  }

  // Processes an OAuth callback if present in the URL, otherwise restores an
  // existing session. The underlying client.init() must run exactly once (it
  // consumes the single-use authorization code in the URL), but TanStack
  // Router's root beforeLoad can invoke this multiple times concurrently
  // (route re-evaluation, React StrictMode). Memoize the call so every
  // caller awaits the same run instead of racing to set `this.session` from
  // their own independent client.init() call.
  init(): Promise<void> {
    if (!this.initPromise) {
      this.initPromise = this.doInit();
    }
    return this.initPromise;
  }

  private async doInit(): Promise<void> {
    try {
      const result = await this.client.init();
      this.session = result?.session;
    } catch (err) {
      // Either the provider (or the user) rejected the auth request, or a
      // previously persisted session could no longer be restored (e.g. an
      // expired/revoked refresh token). Both leave us unauthenticated, so
      // route back to login the same way any other unauthenticated state
      // does, carrying the reason along when there is one.
      this.onUnauthenticated(
        err instanceof OAuthCallbackError ? err.message : undefined,
      );
    }
  }

  getAuthInfo() {
    if (!this.session) {
      return undefined;
    }
    return { did: this.session.did };
  }

  // login sends the browser to sign in as who, a handle, DID or email. Like the
  // client's signInRedirect, it only settles if that fails or the person comes
  // back to this page.
  async login(who: string, redirectUrl?: string): Promise<never> {
    const options = {
      redirect_uri: redirectUrl
        ? oauthRedirectUriSchema.parse(redirectUrl)
        : undefined,
    };
    const url = await authorizeUrlFor(
      (input) => this.client.authorize(input, options),
      this.serverUrl,
      who,
    );
    window.location.href = url.href;
    return new Promise((_, reject) => {
      setTimeout(() => reject(new Error("User navigated back")), 5_000);
    });
  }

  // logout is an explicit sign-out, so it also forgets the remembered login
  // (the next sign-in, here or in any sibling app, asks for a handle again).
  logout = (error?: string) => {
    forgetRememberedLogin();
    this.endSession(error);
  };

  private endSession(error?: string) {
    void this.session?.signOut();
    this.session = undefined;
    this.onUnauthenticated(error);
  }

  async fetch(
    path: string,
    method: string = "GET",
    body?: BodyInit | null,
    headers?: Headers,
  ) {
    if (!this.session) {
      return this.handleUnauthenticated();
    }
    if (!headers) {
      headers = new Headers();
    }
    headers.append("Habitat-Auth-Method", "oauth");
    const response = await this.session.fetchHandler(path, {
      method,
      body,
      headers,
    });
    if (response.status === 401) {
      return this.handleUnauthenticated();
    }
    return response;
  }

  // An expired or revoked session isn't a sign-out: keep the remembered login
  // so signing back in is one click.
  private handleUnauthenticated(): Response {
    this.endSession();
    throw new UnauthenticatedError();
  }
}

export class UnauthenticatedError extends Error {}
