# Authorizing apps

This package takes a person's browser through an App's authorization request: who is signing in, their sign-in, and what they approve. `internal/oauthserver` speaks the protocol: it validates the request, answers the App and issues its tokens. Its README names the parties and has the steps that follow.

## Authorization flow

### 1. App issues an `/authorize` request beginning Habitat OAuth Flow

App navigates the user to Habitat's `/oauth/authorize` endpoint, with the standard OAuth authorize parameters or the `request_uri` of a request it pushed to `/oauth/par`.
It may name the user with `login_hint`. Beside a `request_uri`, the URL must also have the App's `client_id`; anything else on it but a `login_hint` is ignored.
`internal/oauthserver` parses the request (`OpenRequest`), and Habitat will stop the flow by responding with any errors.
An app identified by a client metadata document has it checked against the atproto rules on every new request. Documents are fetched from public addresses only, unless pear runs with `--allow_private_networks`, and those of up to 16 KiB are cached for 5 minutes.

The request then becomes an interaction (see below), which belongs to the browser that opened it. Loading the URL of a pushed request again carries on with it in that browser, and says it expired in any other.

### 2. Habitat begins PDS OAuth Flow

Habitat first shows a page of its own when the app asks to create a group (`prompt=create`), when it doesn't know who is signing in, or when that account is a group. An MCP client's request always gets the page that asks for the account, starting with its `login_hint`. Each of these pages also says where the answer goes, for every app, since anyone can choose an app's name. Each page posts to its own URL.
If the request is valid, Habitat will initiate the PDS OAuth Flow (or the flow of whichever other login provider the user's org uses).
`internal/signin` does this: its `Start` calls `Authorize` on the login router (`internal/login`), which returns a url where the User can enter their credentials.
The response to `/oauth/authorize`, or to the form of the last page Habitat showed, redirects the User to this url.
If that can't start, the page that asks who is signing in shows again, with a message.
The interaction records which sign-in the request waits for, `internal/signin` records which provider `state` belongs to that sign-in, and the login provider keeps what its own flow needs. None of this goes in a cookie.

### 3. User authenticates with PDS

The user enters their credentials and the PDS redirects to Habitat's `/oauth-callback` endpoint which was encoded in the redirect url. `internal/signin` serves it, for every sign-in.
The `/oauth-callback` request includes information needed to complete the PDS OAuth flow (authorization code).

### 4. Habitat completes the PDS OAuth Flow

Habitat looks up the sign-in by the callback's `state` and calls `Exchange` on the login router, which keeps whatever the provider issues: a PDS Token for a PDS sign-in, Google credentials for Google, nothing for passthrough.
The user is then signed in to the browser and goes back to the request, at `/ui/authorize?request=<id>`, which takes them to whatever it needs next: for `prompt=create` it creates the group, and then goes on to consent. Signing in for one request never counts for another.
The user then approves or denies the request on the consent page, which names the App and what it asks for. Every request goes there, also one that asks for no scopes: anyone can register an App under any name and send someone a link to sign in to it.
Habitat then continues the Habitat OAuth Flow and redirects to the App with an authorization code (`Approve`), or with the error `access_denied` (`Refuse`).

## Interactions

Each authorization request is one record, the interaction (`interaction.go`): the App's request, the browser it belongs to, and what is known so far. `nextStep` (`next.go`) decides from it what the request needs, and is the only place that does. The first that applies counts:

| What is missing | What happens |
| --- | --- |
| `prompt=create`, and the new group isn't named | `create-group` page |
| The account isn't known | `account` page |
| The account is a group, and the member who signs in isn't known | `member` page |
| That person hasn't signed in for this request, or isn't signed in any more | their login provider |
| A group is to be created | create it, with them as its admin |
| Nothing | `consent` page |

Every page and form loads the interaction, changes it if it has something to add, saves it, and ends in `next`, which takes the browser to that step. So reloading, going back or changing an answer always leads somewhere sensible, and an answer that changes who signs in needs their sign-in.

- The consent page and its forms go to `next` too, unless consent is all that is missing. They also check that a group's member still is one. Approving and connecting a credential say which account and member the page was shown for: if another tab changed that, nothing is approved or connected, and the page shows again for who it is now.
- Approving or denying takes the interaction out of the store, which works once, before the App gets its answer. An approval only counts for the interaction as it was checked: if another tab changed it since, the request is over. A denial counts either way.
- A pushed request belongs to the browser that opens it. A browser without a session is therefore first sent to the same URL once more, marked `cookie_check`, so that it has its cookie before the request is opened. One that comes back without the cookie is told that signing in needs cookies, and the request stays for one that has it.
- Opening a pushed request uses it up, and creating a group can't be undone. So of several loads that would do either, one claims it (`claim.go`) and finishes it even if its tab closes, while the others wait and go on with what came of it. A claim runs out, after 10 seconds for opening and a minute for a group, and the work it is for has to end before that. If the app's document can't be fetched, the pushed request isn't used up, and the page says to try again.
- A record beside the interaction keeps which group was made for it. Giving up a claim never touches it.
- An interaction lasts 10 minutes from its last change. When the last person signs out of a browser, its ID goes too, so its requests are over; someone who signs out while another person stays signed in is asked to sign in again.

## Browser sessions and flow state

The browser half of these flows (`/oauth/authorize`, `/oauth-callback`, `/ui/authorize`, and the pages under it: `account` and `member` ask who is signing in, `create-group` names a new group, and `consent` approves the request) and the session pages below are served by a standalone Laravel for Go `web.Kernel` built in `internal/webui`, with Inertia rendering the pear-pages React app. The Kernel is mounted on pear's router ahead of the `/mcp/` prefix, and the handlers are `web.Handler`s registered by `Service.Routes` in `browser.go`, which also registers those of two other packages:

- `internal/signin` signs people in and keeps who is signed in to a browser. It serves the sign-in, chooser and sign-out pages and `/oauth-callback`.
- `internal/connections` offers, narrows and connects the credentials an app asks for. It serves the provider's redirect back to `/oauth/credential-callback`, and then returns to the path the connection was started with.

- **Session**: the Kernel's session middleware keeps a server-side session in the `__Host-pear_session` cookie (`Path=/`, no `Domain`, `HttpOnly`, `Secure`, `SameSite=Lax` so the PDS and Google callbacks, which are top-level GET navigations from another site, carry it). Payloads live in the keyval namespace `ui_sessions` (`internal/webui/sessions.go`) and expire after 30 minutes idle. Every page sends `Content-Security-Policy: frame-ancestors 'none'` and `Referrer-Policy: same-origin` (other sites get no referrer; pear's own forms keep theirs, which a validation error redirects back to). CSRF protection applies to every route. Another site's POST arrives without the session cookie, so it is refused before a session starts; answering it with a new session would sign the visitor out. `/oauth/authorize` is therefore GET only.
- **Flow state**: a session is saved whole at the end of each request, so two sign-ins in one browser (two tabs, or a member's own PDS login, nested in a group's) would overwrite each other if their state lived there. In-progress state is therefore stored in keyval namespaces of its own, with a 10 minute TTL:
  - `interactions`, per authorization request (see above), with the groups made for them in `interaction_groups`, and the claims in `interaction_opening_claims` and `interaction_group_claims`.
  - `oauth_flows`, per credential connection (`internal/connections/flow.go`), which records who connects what and the path to go back to.
  - `signin`, per sign-in, by `internal/signin/attempts.go`: who is signing in, the path to go back to and whether they finished, plus a single-use record that leads from the provider's `state` to the sign-in.

  Each record is tied to the browser that owns it by an ID (a value in the session that outlasts the session ID changing at sign-in), so a request ID or provider state copied into another browser is refused.
- **Assets**: pear-pages is built by Vite into `internal/webui/public/ui` and read from disk (`--ui_public_dir`, default `/app/public`, so `/app/public/ui/.vite/manifest.json`); it is no longer embedded in the binary. `pear serve` fails at startup without a manifest unless `--ui_dev_proxy` is set; migrate and the tasks don't build the UI, so they don't need it.
- **Development**: with `--ui_dev_proxy` (env `HABITAT_UI_DEV_PROXY`), unrouted `/ui/` paths are reverse-proxied to the pear-pages Vite dev server, and pear writes a Vite hot file containing `/ui` so the client loads from `/ui/@vite/client` through that proxy and HMR works.

## Signed-in people

- **Signed-in people**: the browser's session holds who is signed in (`internal/signin/accounts.go`): up to 5 people, each for 12 hours from when they last proved who they are. Completing any sign-in adds the person, and every change to the list regenerates the session ID, so an old ID never gains or keeps a sign-in. No one is "current". A page picks who it acts as with `Require` (`internal/signin/signin.go`): a `login_hint` picks that person, or sends the browser to sign in if they aren't signed in. With no hint it is the only person signed in; if several are, the chooser, and if none, sign-in. No page calls it yet.
- **Session pages**: `/ui/session/sign-in` signs a person in outside an app's authorization request, `/ui/session/choose` picks who a page acts as, and `POST /ui/session/sign-out` signs one person or everyone out of this browser. Tokens already issued to apps are untouched.
