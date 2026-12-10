# Habitat OAuth Server/Provider

Habitat uses a user's atproto PDS as an identity provider to provide a brokered OAuth server to client apps.

### Terminology

1. **User**: the user of the App that has data and permissions stored in Habitat and an identity stored in their PDS.
1. **App**: the app that wants to use Habitat to access user data. It is the "client" in the Habitat OAuth Flow
1. **Habitat**: the Habitat server that authenticates users and authorizes apps. It is the "server" in the Habitat OAuth Flow and the "client" in the PDS OAuth Flow
1. **Habitat OAuth Flow**: the authentication flow between App and Habitat
1. **Habitat Token**: the information needed by the App to make authenticated requests to Habitat
1. **PDS**: the user's atproto PDS that is pointed to by their DID document. It is the "server" in the PDS OAuth flow
1. **PDS OAuth Flow**: the authentication flow between Habitat and Atproto
1. **PDS Token**: the information needed by Habitat to make authenticated requests to the PDS (access token + refresh token)

## Authentication Flow

### 1. App issues an `/authorize` request beginning Habitat OAuth Flow

App navigates the user to Habitat's `/authorize` endpoint.
The request's query includes the user's handle along with standard OAuth authorize parameters.
Habitat parses the request and will stop the flow by responding with any errors.

### 2. Habitat begins PDS OAuth Flow

If the request is valid, Habtiat will initiate the PDS OAuth Flow.
It will resolves the handle and create a DPop key needed for the PDS OAuth Flow.
It calls `auth.OAuthClient.Authorize` which returns a url where the User can enter their credentials.
The `/authorize` response redirects the User to this url.
Before redirecting, Habitat saves what it needs to continue both the Habitat OAuth Flow and the PDS OAuth Flow in the response cookie.
This includes the `/authorize` params, the DPop key, and the PDS OAuth Flow state.

### 3. User authenticates with PDS

The user enters their credentials and the PDS redirects to Habitat's `/callback` endpoint which was encoded in the redirect url.
The `/callback` request includes information needed to complete the PDS OAuth flow (authorization code).

### 4. Habitat completes the PDS OAuth Flow

Habitat retrieves the `/authorize` params, the DPop key, and the PDS OAuth Flow state from the request cookie.
Habitat calls auth.OAuthClient.ExchangeCode with the necessary arguments (DPop key, PDS OAuth Flow state, and authorization code) to retrieve the PDS Token.
Using the `/authorize` params, it continues the Habitat OAuth Flow and redirects to the App with an authorization code.
The PDS Token is encoded in the authorization code.

### 5. App issues a `/token` request

The App now calls the `/token` endpoint to receive a Habitat Token.
Habitat retrieves the PDS Token from decoding the request's authorization code.
Habitat creates a Habitat Token which encodes the PDS Token.
Finally, it responds to the App with the Habitat Token.

### 6. App can now make authenticated resource requests to Habitat

Whenever Habitat receieves a request for some resource, it can validate the attached Habitat Token and decode it to get the PDS Token.
Habitat can then use the PDS Token in its handlers to make authenticated requests to the PDS.

## Remembered login (login-hint cookie)

Once the PDS OAuth Flow completes in `/callback`, Habitat sets a `habitat_login_hint` cookie naming the user who just signed in (their DID, plus their handle for display).
It is a hint of who to sign in as, never a credential: it holds no tokens, and on its own it never stands in for the user's real login. When the browser also has a pear session (see below), the session takes precedence: a request with no login hint signs in as the session's account, without the provider login.

- **Scope**: `--login_hint_cookie_domain` (env `HABITAT_LOGIN_HINT_COOKIE_DOMAIN`) sets its `Domain`, e.g. `habitat.network` so every `*.habitat.network` app sees it. It must cover Habitat's own host. Unset, the cookie is host-only.
- **Attributes**: `Secure`, `SameSite=Lax`, 30-day `Max-Age` refreshed on every sign-in, and deliberately not `HttpOnly` so sibling apps can read it from JavaScript (`readRememberedLogin` in `typescript/internal`). Any script on the cookie's domain can therefore see who last signed in.
- **Signing**: the value is `base64url(JSON).base64url(HMAC-SHA256)`, keyed off the OAuth server secret. JavaScript readers ignore the signature; Habitat only acts on a cookie it signed, so a sibling subdomain can't plant one that steers the next sign-in.
- **Use in Habitat**: an `/authorize` request with no login hint signs in as the remembered DID instead of redirecting to the handle prompt, unless it carries `prompt=login` or `prompt=select_account`. If that DID can no longer sign in, the cookie is cleared and the prompt is shown. The MCP handle prompt is prefilled with it.
- **Forgetting**: `POST /oauth/forget-login` clears it, and so can any app on its domain from JavaScript (`forgetRememberedLogin`, which `AuthManager.logout` calls).

## User session (`habitat_session`)

Pear keeps its own revocable browser session, so a person who just signed in is not sent back to their provider every time. It is never a Habitat Token and is never sent to apps, but it does stand in for the provider login: an authorization request it signs in still ends, once the user approves at consent, with an authorization code for the client.

- **Creation**: finishing a provider login starts a session for the person who did it: personal sign-in, the member in org sign-in, the creator in group creation, and the `/ui-api/sign-in` flow. Sessions belong to people, never groups. Starting one ends any the browser already had. If a session can't be started after a sign-in for a client, the sign-in goes on without one; only `/ui-api/sign-in`, whose sole outcome is the session, fails.
- **What it skips**: the provider login in `HandleAuthorize`; the handle prompt and the provider login in the MCP authorize flow; and the member's nested PDS login in org sign-in, after the live membership check. It never skips consent: a request it signs in always goes to the consent page, even one asking for no scopes (which, after a real provider login, finishes at once), so no site learns who is visiting without a click. `prompt=login` and `prompt=select_account` always ignore it, and it is only used for its own account: a request naming another account takes the normal login, and once that login finishes its session replaces this one.
- **Cross-site requests**: the flow cookie is `SameSite=None`, so the state-changing endpoints that act on a signed-in request (`POST /oauth/consent`, `POST /oauth/opensocial`, `POST /mcp/oauth/authorize/submit`, `POST /oauth/forget-login`) refuse requests another origin's page sends, judged by `Sec-Fetch-Site` and, failing that, `Origin` (Go's `http.CrossOriginProtection`).
- **Ending**: if the account no longer resolves (the directory reports its DID not found), or the provider no longer holds credentials for it, the personal and MCP flows end the session and org sign-in just doesn't use it. Any other error reading or checking it falls back to the normal login and keeps the session. `POST /oauth/forget-login` ends it, as does the 30-day expiry. App sign-out does not.
- **Cookie**: `habitat_session` holds an opaque random ID, `HttpOnly`, `Secure`, `SameSite=Lax`, host-only, 30 days. The record (DID and creation time) lives in the keyval namespace `user_session`.
- **Endpoints** (same-origin only): `GET /ui-api/session` answers `{did, handle}` or 401. `POST /ui-api/sign-in` takes `{handle, return_to}` and answers `{redirect}`: `return_to` itself if the browser already has a session for that account, otherwise the provider login, whose callback starts the session and redirects to `return_to`. `return_to` must be a canonical `/ui/` path.
