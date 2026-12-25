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
`internal/signin` does this: its `Start` calls `Authorize` on the login router (`internal/login`), which returns a url where the User can enter their credentials.
The response to `/oauth/authorize`, or to the form of the page Habitat showed first, redirects the User to this url.
The app's request is saved as a pushed request, the flow state (see below) records which browser owns it and which sign-in it waits for, `internal/signin` records which provider `state` belongs to that sign-in, and the login provider keeps what its own flow needs. None of this goes in a cookie.

### 3. User authenticates with PDS

The user enters their credentials and the PDS redirects to Habitat's `/oauth-callback` endpoint which was encoded in the redirect url. `internal/signin` serves it, for every sign-in.
The `/oauth-callback` request includes information needed to complete the PDS OAuth flow (authorization code).

### 4. Habitat completes the PDS OAuth Flow

Habitat looks up the sign-in by the callback's `state` and calls `Exchange` on the login router, which keeps whatever the provider issues: a PDS Token for a PDS sign-in, Google credentials for Google, nothing for passthrough.
The user is then signed in to the browser and goes back to the request, at `/ui/authorize?request=<key>`. That page checks that the sign-in started for this request is the one that completed, creates the group for `prompt=create`, and goes on to consent. Signing in for one request never counts for another, and loading the page again just goes to consent.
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

The browser half of these flows (`/oauth/authorize`, `/oauth-callback`, `/ui/authorize`, and the `/ui/login/*` pages for consent, handle entry, disambiguation and group creation) and the session pages below are served by a standalone Laravel for Go `web.Kernel` built in `internal/webui`, with Inertia rendering the pear-pages React app. The Kernel is mounted on pear's router ahead of the `/mcp/` prefix, and the handlers are `web.Handler`s registered in `browser.go`, which also registers those of two other packages:

- `internal/signin` signs people in and keeps who is signed in to a browser. It serves the sign-in, chooser and sign-out pages and `/oauth-callback`.
- `internal/connections` offers, narrows and connects the credentials an app asks for. It serves the provider's redirect back to `/oauth/credential-callback`, and then returns to the path the connection was started with.

For now `oauthserver` imports both, since the authorization flow is still here.

- **Session**: the Kernel's session middleware keeps a server-side session in the `__Host-pear_session` cookie (`Path=/`, no `Domain`, `HttpOnly`, `Secure`, `SameSite=Lax` so the PDS and Google callbacks, which are top-level GET navigations from another site, carry it). Payloads live in the keyval namespace `ui_sessions` (`internal/webui/sessions.go`) and expire after 30 minutes idle. Every page sends `Content-Security-Policy: frame-ancestors 'none'` and `Referrer-Policy: same-origin` (other sites get no referrer; pear's own forms keep theirs, which a validation error redirects back to). CSRF protection applies to every route. Another site's POST arrives without the session cookie, so it is refused before a session starts; answering it with a new session would sign the visitor out. `/oauth/authorize` is therefore GET only.
- **Flow state**: a session is saved whole at the end of each request, so two sign-ins in one browser (two tabs, or opensocial's nested PDS login) would overwrite each other if their state lived there. In-progress state is therefore stored in two keyval namespaces, with a 10 minute TTL:
  - `oauth_flows`, per authorization request (`flows.go`) and per credential connection (`internal/connections/flow.go`), which records who connects what and the path to go back to.
  - `signin`, per sign-in, by `internal/signin/attempts.go`: who is signing in, the path to go back to and whether they finished, plus a single-use record that leads from the provider's `state` to the sign-in.

  Each record is tied to the browser that owns it by an ID (a value in the session that outlasts the session ID changing at sign-in), so a request key or provider state copied into another browser is refused.
- **Assets**: pear-pages is built by Vite into `internal/webui/public/ui` and read from disk (`--ui_public_dir`, default `/app/public`, so `/app/public/ui/.vite/manifest.json`); it is no longer embedded in the binary. `pear serve` fails at startup without a manifest unless `--ui_dev_proxy` is set; migrate and the tasks don't build the UI, so they don't need it.
- **Development**: with `--ui_dev_proxy` (env `HABITAT_UI_DEV_PROXY`), unrouted `/ui/` paths are reverse-proxied to the pear-pages Vite dev server, and pear writes a Vite hot file containing `/ui` so the client loads from `/ui/@vite/client` through that proxy and HMR works.

## Signed-in people

- **Signed-in people**: the browser's session holds who is signed in (`internal/signin/accounts.go`): up to 5 people, each for 12 hours from when they last proved who they are. Completing any sign-in adds the person, and every change to the list regenerates the session ID, so an old ID never gains or keeps a sign-in. No one is "current". A page picks who it acts as with `Require` (`internal/signin/signin.go`): a `login_hint` picks that person, or sends the browser to sign in if they aren't signed in. With no hint it is the only person signed in; if several are, the chooser, and if none, sign-in. No page calls it yet.
- **Session pages**: `/ui/session/sign-in` signs a person in outside an app's authorization request, `/ui/session/choose` picks who a page acts as, and `POST /ui/session/sign-out` signs one person or everyone out of this browser. Tokens already issued to apps are untouched.
