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

App navigates the user to Habitat's `/oauth/authorize` endpoint, with the standard OAuth authorize parameters or the `request_uri` of a request it pushed to `/oauth/par`.
It may name the user with `login_hint`.
Habitat parses the request and will stop the flow by responding with any errors.
An app identified by a client metadata document has it checked against the atproto rules on every new request. Documents are fetched from public addresses only, unless pear runs with `--allow_private_networks`, and those of up to 16 KiB are cached for 5 minutes.

### 2. Habitat begins PDS OAuth Flow

Habitat first shows a page of its own when the app asks to create a group (`prompt=create`), when it doesn't know who is signing in, or when that account is a group.
If the request is valid, Habitat will initiate the PDS OAuth Flow (or the flow of whichever other login provider the user's org uses).
It calls `Authorize` on its login router (`internal/login`), which returns a url where the User can enter their credentials.
The response to `/oauth/authorize`, or to the form of the page Habitat showed first, redirects the User to this url.
The app's request is saved as a pushed request, the flow state (see below) records which browser owns it and which provider `state` leads back to it, and the login provider keeps what its own flow needs. None of this goes in a cookie.

### 3. User authenticates with PDS

The user enters their credentials and the PDS redirects to Habitat's `/oauth-callback` endpoint which was encoded in the redirect url.
The `/oauth-callback` request includes information needed to complete the PDS OAuth flow (authorization code).

### 4. Habitat completes the PDS OAuth Flow

Habitat looks up the saved flow state by the callback's `state` and calls `Exchange` on the login router, which keeps whatever the provider issues: a PDS Token for a PDS sign-in, Google credentials for Google, nothing for passthrough.
The user then approves or denies the request on the consent page, which names the App and what it asks for. Every request goes there, also one that asks for no scopes: anyone can register an App under any name and send someone a link to sign in to it.
Habitat then continues the Habitat OAuth Flow and redirects to the App with an authorization code, or with the error `access_denied`.

### 5. App issues a `/token` request

The App now calls the `/oauth/token` endpoint to receive a Habitat Token.
Habitat looks up the request the authorization code stands for and responds with an access token, which lasts 15 minutes, and a refresh token.

### 6. App can now make authenticated resource requests to Habitat

Whenever Habitat receives a request for some resource, it can validate the attached Habitat Token to learn who it is for.
For someone who signed in through their PDS, Habitat can then use the PDS Token it keeps to make authenticated requests to the PDS.

Tokens for MCP also carry an audience, `<origin>/mcp` or `<origin>/mcp/<org DID>`.
`/mcp` logs, but doesn't yet refuse, tokens without a matching one.

## Browser sessions and flow state

The browser half of these flows (`/oauth/authorize`, `/oauth-callback`, and the `/ui/login/*` pages for consent, handle entry, disambiguation and group creation) and the session pages below are served by a standalone Laravel for Go `web.Kernel` built in `internal/webui`, with Inertia rendering the pear-pages React app. The Kernel is mounted on pear's router ahead of the `/mcp/` prefix, and the handlers are `web.Handler`s registered in `browser.go`, which also registers those of two other packages:

- `internal/signin` keeps who is signed in to a browser, and serves the sign-in, chooser and sign-out pages and the login-hint cookie.
- `internal/connections` offers, narrows and connects the credentials an app asks for, including the provider's redirect back to `/oauth/credential-callback`. It also serves the pages apps link to for connecting an account or entering an org's own client.

For now `oauthserver` imports both, since the authorization flow, the sign-in page's POST and `/oauth-callback` are still here.

- **Session**: the Kernel's session middleware keeps a server-side session in the `__Host-pear_session` cookie (`Path=/`, no `Domain`, `HttpOnly`, `Secure`, `SameSite=Lax` so the PDS and Google callbacks, which are top-level GET navigations from another site, carry it). Payloads live in the keyval namespace `ui_sessions` (`internal/webui/sessions.go`) and expire after 30 minutes idle. Every page sends `Content-Security-Policy: frame-ancestors 'none'` and `Referrer-Policy: same-origin` (other sites get no referrer; pear's own forms keep theirs, which a validation error redirects back to). CSRF protection applies to every route. Another site's POST arrives without the session cookie, so it is refused before a session starts; answering it with a new session would sign the visitor out. `/oauth/authorize` is therefore GET only.
- **Flow state**: a session is saved whole at the end of each request, so two sign-ins in one browser (two tabs, or opensocial's nested PDS login) would overwrite each other if their state lived there. In-progress state is therefore stored per request in the keyval namespace `oauth_flows` with a 10 minute TTL, by sign-ins (`flows.go`) and by credential connections (`internal/connections/flow.go`). Each record carries the ID of the browser that owns it (a value in the session that outlasts the session ID changing at sign-in), so a request key or provider state copied into another browser is refused.
- **Assets**: pear-pages is built by Vite into `internal/webui/public/ui` and read from disk (`--ui_public_dir`, default `/app/public`, so `/app/public/ui/.vite/manifest.json`); it is no longer embedded in the binary. `pear serve` fails at startup without a manifest unless `--ui_dev_proxy` is set; migrate and the tasks don't build the UI, so they don't need it.
- **Development**: with `--ui_dev_proxy` (env `HABITAT_UI_DEV_PROXY`), unrouted `/ui/` paths are reverse-proxied to the pear-pages Vite dev server, and pear writes a Vite hot file containing `/ui` so the client loads from `/ui/@vite/client` through that proxy and HMR works.

## Signed-in people and connection pages

- **Signed-in people**: the browser's session holds who is signed in (`internal/signin/accounts.go`): up to 5 people, each for 12 hours from when they last proved who they are. Completing any sign-in adds the person, and every change to the list regenerates the session ID, so an old ID never gains or keeps a sign-in. No one is "current". A page picks who it acts as with `Require` (`internal/signin/signin.go`): a `login_hint` picks that person, or sends the browser to sign in if they aren't signed in. With no hint it is the only person signed in; if several are, the chooser, and if none, sign-in. The connection pages do.
- **Session pages**: `/ui/session/sign-in` signs a person in outside an app's authorization request, `/ui/session/choose` picks who a page acts as, and `POST /ui/session/sign-out` signs one person or everyone out of this browser. The sign-in page's form posts to `oauthserver` (`session.go`), which starts the sign-in with the login provider. Tokens already issued to apps are untouched.
- **Connection pages**: apps link to `/ui/connections/connect` to have a member connect an account (`internal/connections/connection_page.go`), and to `/ui/connections/client` for an org to enter its own OAuth client for a provider's app (`client_page.go` there). Every link parameter is a hint that pear checks again on each request: sign-in, membership, role policy and, for `return_to`, the org's app-access record (`return_to.go`). `typescript/internal` builds these links.

## Remembered login (login-hint cookie)

Once the PDS OAuth Flow completes in `/oauth-callback`, Habitat sets a `habitat_login_hint` cookie naming the user who just signed in (their DID, plus their handle for display).
It is a hint of who to sign in as, never a credential: it holds no tokens, and every use of it still sends the user through their real login.

- **Scope**: `--login_hint_cookie_domain` (env `HABITAT_LOGIN_HINT_COOKIE_DOMAIN`) sets its `Domain`, e.g. `habitat.network` so every `*.habitat.network` app sees it. It must cover Habitat's own host. Unset, the cookie is host-only.
- **Attributes**: `Secure`, `SameSite=Lax`, 30-day `Max-Age` refreshed on every sign-in, and deliberately not `HttpOnly` so sibling apps can read it from JavaScript (`readRememberedLogin` in `typescript/internal`). Any script on the cookie's domain can therefore see who last signed in.
- **Signing**: the value is `base64url(JSON).base64url(HMAC-SHA256)`, keyed off the OAuth server secret. JavaScript readers ignore the signature; Habitat only acts on a cookie it signed, so a sibling subdomain can't plant one that steers the next sign-in.
- **Use in Habitat** (the cookie is `internal/signin/cookie.go`): an `/authorize` request with no login hint signs in as the remembered DID instead of redirecting to the handle prompt, unless it carries `prompt=login` or `prompt=select_account`. If that DID can no longer sign in, the cookie is cleared and the prompt is shown. The MCP sign-in page (`/ui/login/mcp`) is prefilled with it.
- **Forgetting**: `POST /oauth/forget-login` clears it, and so can any app on its domain from JavaScript (`forgetRememberedLogin`, which `AuthManager.logout` calls).
