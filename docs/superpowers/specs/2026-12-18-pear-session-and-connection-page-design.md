# Pear session and the connection page — design

Date: 2026-12-18. Builds on
[credential providers, clients and the MCP door](./2026-12-18-credential-providers-design.md),
which must be built first.

Updated 2026-12-26 for the
[OAuth refactor](./2026-12-25-oauth-refactor-design.md), which moved the
session to `internal/signin` and the pages to `internal/connections`, removed
the `habitat_login_hint` cookie, and gave the credential callback one record
with a path to return to. "Today" below describes pear before this design.

Calls I made without asking are marked **(call)**.

## Intent

An app lists an org's connections and offers a catalog of connector types,
but the form that takes a secret, or sends the member to a vendor to sign in,
belongs to pear: secrets must not pass through an app. Today every page pear
serves lives inside one OAuth authorization request, so there is no page an
app can simply link to.

Give pear a signed-in browser session of its own, and two pages that use it:
one to connect an account, one to enter an org's own client. An app navigates
to them with hints in the URL and gets the member back when they are done.

## Goals

1. An app links to a pear page to connect an account. No API call first.
2. Pear knows who is at the browser from its own session, not from the link.
3. No secret (API key, token, client secret) is ever typed into, or passes
   through, an app.
4. The same session serves any page pear adds later.
5. Several people can be signed in in one browser at once, and a link's hint
   picks between them without anyone signing out.

## Non-goals

- Using the session to skip sign-in during an OAuth authorization request
  (single sign-on). Authorization requests keep their own sign-in. The
  session makes that possible later; this design does not do it.
- A pear page that lists or manages connections. Apps list them through the
  XRPC methods in the providers design.
- Moving custom MCP servers' sign-in to these pages. `startAuthorization`
  keeps serving them.
- The app's catalog and list UI.

## Anti-goals

- Trusting anything in the link: who the member is, which org they may act
  for, or where to send them afterwards.
- A session that a sibling site on the same parent domain can plant.

## Today

- Pear's pages run on a kernel with a session cookie `pear_session`
  (`HttpOnly`, `Secure`, `SameSite=Lax`), payload in keyval, 30 minutes idle
  (`internal/webui`).
- The session holds no identity. Sign-in state is a `loginProof` kept per
  authorization request and owned by the session's ID (`flowStore`).
- A `habitat_login_hint` cookie, readable by sibling apps, names the last
  person who signed in. It is a hint: every use still goes through a real
  sign-in.
- Connecting an account exists only inside consent
  (`POST /oauth/consent/credential`, `GET /oauth/credential-callback`).

## Approaches

- **A pear session plus hints in the link (chosen).** The standard identity
  provider pattern. Apps only build a URL. Works for future pages. Costs: the
  session cookie becomes proof of identity, so it needs fixation protection,
  a bounded life and sign-out.
- A one-time link minted by an authenticated XRPC call. No session to
  protect, but every app needs an API round trip before each navigation, and
  it does nothing for future pages.
- Forms in the app, secrets sent over XRPC. Every app would handle secrets.
  Rejected.

## The pear session

### What it holds

Three kinds of state, kept apart because they live for different lengths of
time and are written by different requests. This is the usual shape of an
identity provider's session (the account chooser of Google, Keycloak's user
session versus authentication session), not something particular to pear.

| State | Where | Keyed by | Lives |
| --- | --- | --- | --- |
| The browser session | the session payload | the cookie's token | 30 minutes idle |
| Signed-in accounts | the session payload | the cookie's token | 12 hours each |
| Flows in progress | keyval, as today | the flow's own ID, stamped with the browser ID | 10 minutes |

**The browser session.** The cookie holds an opaque random token and nothing
else. The payload holds the browser's stable ID and who is signed in,
beside the kernel's own CSRF token and flash data:

```go
const browserKey = "browser" // the browser's stable ID

// BrowserID names one browser's session for as long as it lasts. Unlike the
// cookie's token it does not change when someone signs in.
type BrowserID string
```

- Created on first use, random, never shown to the browser.
- Everything else refers to the browser by this ID, so the cookie's token
  can be replaced at every sign-in without anything losing its place.
- Read and written with the kernel's typed session API (`Value[T]`, `Put`;
  see <https://laravel.com/go/docs/session>).

**Signed-in accounts.** A list in the session payload, newest sign-in first:

```go
// account is one person signed in to the browser.
type account struct {
	DID       syntax.DID // the person, never a group
	ExpiresAt time.Time  // 12 hours after they proved who they are
}
```

- In the payload, not a table of its own. Every change to the list
  regenerates the session ID, so an ID never gains or keeps a sign-in: an
  old one that is saved again by a request still in flight holds only what it
  held then. **(call)**
- The kernel saves the whole payload after each request with no locking, so
  two tabs finishing sign-ins for different people at the same moment can
  keep only one of them. Accepted; signing in again fixes it. **(call)**
- A browser with no unexpired entries is anonymous, as every session is today.
- At most 5 people per browser. **(call)** Signing in a sixth removes the
  one who signed in longest ago.
- Nobody is "current". Each page decides who it acts as (see "Choosing who a
  page acts as").
- The list goes when the session does.
- Signing a person out of every browser (when they leave an org, say) would
  need more than this, such as a per-person "signed out before" time. Nothing
  needs it yet.

**Flows in progress.** One keyval record per flow (a sign-in, an
authorization request, a connection being made at a vendor), single-use where
a provider `state` must be. Each is stamped with the browser that started
it, by the browser ID and not the session ID, so records survive the token
changing at sign-in.

### When it is set

- Whenever a person completes a sign-in at pear through any login provider,
  they are added to the list, or renewed if already there; everyone else
  signed in to the browser stays:
  in the provider callback, right after the login exchange succeeds, so
  every path through it is covered
  (requests with no scopes and group creation included); and at the end of
  the standalone sign-in below. The person is the member who authenticated
  (the `Authorizer` when signing in for a group), never the group.
- Setting it **regenerates the session ID**. Sibling subdomains can write
  cookies on the shared parent domain, so a planted session ID must never
  become a signed-in one.
- The browser ID is kept when the session ID is regenerated at sign-in, and
  gone when everyone is signed out, which ends any flow in progress in that
  browser. **(call)**
- Regeneration also rotates the CSRF token. A browser that sends
  `Sec-Fetch-Site: same-origin` is not asked for the token, so a pear form
  already open in another tab still submits. Without that header the submit
  fails once, with a 403 carrying `X-Csrf-Error: token-mismatch`, and works
  after a reload. Accepted. **(call)** The tabs share one cookie, so flows in
  other tabs keep their browser ID and continue.

### How long it lasts

- Idle: 30 minutes, the session's existing lifetime.
- Absolute: each person's own `ExpiresAt`, 12 hours after they signed in,
  whatever the activity. **(call)** Reaching it ends only that person's
  sign-in; the others, the browser ID and flows in progress stay.
- After the idle limit the session is anonymous; after a person's absolute
  limit they are no longer signed in. The next page that needs them runs a
  sign-in. With the vendor or PDS still signed in, that is one
  redirect and back.

There is no separate "recent sign-in" rule for sensitive forms: the session
is short enough that being signed in is recent. **(call)**

### Signing in outside an authorization request

- `GET /ui/session/sign-in?return=<path>&login_hint=<did or handle>`.
  - `return` is a path on pear: it starts with `/`, its second character is
    neither `/` nor `\`, and it parses as a URL with no scheme and no host.
    Anything else is replaced by `/`.
  - The page asks who to sign in as, prefilled from `login_hint`.
  - It then runs the same login providers the authorization flow uses, and
    comes back through the same callback, which always goes to the path the
    sign-in was started with.
  - On success: add the person to the list, regenerate, redirect to `return` with `login_hint`
    set to the person who signed in, so the page they return to acts as
    them.
- Only people sign in here. A group DID is refused.

### Choosing who a page acts as

Every page that needs a person picks one of the people signed in to the
browser ("the list" below) the same way. The
hint can only select among people who already proved themselves in this
browser; it never signs anyone in.

| `login_hint` | The list | Result |
| --- | --- | --- |
| names a person in the list | any | act as them |
| names a person not in the list | any | sign-in, prefilled with the hint, returning to this URL |
| absent, or does not resolve | one person | act as them |
| absent, or does not resolve | several | the account chooser |
| any | empty | sign-in, returning to this URL |

- `GET /ui/session/choose?return=<path>`: lists the signed-in people. Each
  is a link to `return` with `login_hint` set to their DID. "Use another
  account" goes to sign-in with the same `return`. `return` follows the rule
  above. With an empty list it redirects to sign-in.
- A page's forms post back to the URL the page was shown at, `login_hint`
  included, so the person a page was shown for is the person its submit acts
  as. A submit whose person is no longer in the list goes to sign-in and
  changes nothing.
- Every page shows who it is acting as, with "Switch account" (the chooser,
  returning to this page without its `login_hint`) beside it. **(call)** A
  link can pick which signed-in person a page opens as; showing the name is
  what lets them notice.

### Signing out

- `POST /ui/session/sign-out` (CSRF-protected), then a redirect to a
  `return` path under the same rule.
  - With `did`: ends that person's sign-in. The session, the browser
    ID and flows in progress stay. Removing the last person is the same as signing
    everyone out.
  - Without: destroys the session.
- Tokens already issued to apps are untouched. Signing out of pear is not
  signing out of apps.

### Cookie

Unchanged attributes. The cookie stays host-only (no `Domain`), so sibling
subdomains cannot read it. It is named `__Host-pear_session` so browsers
also refuse one written by a subdomain; regeneration at sign-in is the
required defence either way.

### Posts from other sites

`SameSite=Lax` keeps the cookie out of another site's POST, so answering one
with a new session would replace the visitor's own and sign everyone out.
Such a POST is refused before a session starts, and `/oauth/authorize` takes
only GETs: atproto clients push their request (PAR) and then redirect, and
accepting a POST there is optional (RFC 6749, section 3.1).

### Headers

Every page the kernel serves, consent and sign-in included, sends
`Content-Security-Policy: frame-ancestors 'none'` and
`Referrer-Policy: same-origin`, so the pages cannot be framed and their URLs
do not leak to vendors or apps. A form's error redirects to that form's own
URL, not to the Referer, which a browser may strip. The kernel keeps none of a
refused form's input in the session, since it may hold secrets.

## The connection page

### The link

```
GET /ui/connections/connect
      ?provider=<provider id>
      &org=<org DID>
      &owner=org|member
     [&reconnect=<connection id>]
     [&client_id=<the calling app's OAuth client ID>]
     [&return_to=<URL at the calling app>]
     [&login_hint=<the member's DID>]
     [&share=1]
     [&login_host=<host to sign in at>]
```

- `share=1` ticks the box "Let <org>'s connectors read with this account"
  when the page opens. The box shows only for a new connection of the member's
  own, to a provider whose member connections can be shared, and what counts is
  how the member leaves it. Reconnecting keeps a connection shared or not, and
  the page says so when it is shared.
- `login_host` is where to sign in instead of the provider's usual host:
  `test.salesforce.com` for a Salesforce sandbox, or an org's My Domain. Case
  does not matter. The page shows the host, as whoever wrote the link chose it.

This URL shape is a public contract for apps. Every parameter is a hint.

### What pear checks, in order

1. **Signed in.** Someone is signed in to this browser. Otherwise redirect to sign-in
   with `return` set to this URL and `login_hint` passed through.
2. **Right person.** Chosen as in "Choosing who a page acts as": the hinted
   person if they are signed in; sign-in for them if they are not; the only
   person signed in if there is no hint; the chooser if there are several.
   Until a person is chosen nothing about the link is shown.
3. **Provider.** Registered and not `Private`. Otherwise the error page. The
   same, after check 4, if `login_host` is set and the provider allows no
   choice of host, or not this one.
4. **Org.** The signed-in person is a member of `org`, checked live.
   Otherwise the error page, which does not say whether the org exists.
5. **Permission.**
   - `owner=org`: the member's roles allow `manage` on the provider
     (`AllowsCredential(org, member, provider, "", manage)`). Otherwise a
     page saying an admin must do this.
   - `owner=member`: any member may connect their own account. **(call)** It
     is used only on their behalf, by pear's own gateways, and by the org's
     connectors if the member shares it with them.
6. **Reconnect.** If set, the connection exists in the org, has this
   provider and this owner (for `member`, is theirs). Otherwise the error
   page. Without a `login_host` in the link, the connection's own is used.
7. **Return.** Anyone can register an OAuth client with any redirect URIs,
   so matching `return_to` against the named client alone would prove
   nothing. `return_to` is kept only if both hold: `client_id` is an app the
   org already uses (it has an app-access record,
   `network.habitat.space.appAccess`, in the org's members space), and
   `return_to` has the same origin as one of that client's registered
   redirect URIs. **(call)** Otherwise it is dropped and the page ends on
   pear's own "Done" page. A bad `return_to` is never an error and never
   followed. The page names where the member will go back to.
8. **Client.** A redirect provider with no client for the org
   (`ErrNoClient`): a page saying this connector is not set up, with a link
   to the client page if the member may use it.

Every check runs again on submit. The GET changes nothing.

### What the member sees

```
Signed in as alice.example     [Switch account] [Sign out]

Connect Slack to Acme Co-op
For: the whole organization            (or: "For: you")
Using: Habitat's Slack app             (or: "Acme Co-op's own Slack app")

Name   [ slack.com        ]

[ Continue to Slack ]      (or the provider's fields and [ Connect ])

Cancel                          You will return to app.habitat.network
```

- The name defaults as consent's connect does today: the provider ID, with
  `-2`, `-3` when taken. Not shown for a reconnect.
- A form provider shows its `Fields`; secret fields are password inputs and
  are never echoed back, including after a validation error.
- "Cancel" goes to `return_to` with `error=cancelled`, or to "Done".
- "Sign out" signs out the person shown, not everyone.

### Submitting

`POST /ui/connections/connect` (CSRF-protected), carrying the same
parameters and the form values.

- **Form provider:** `Store.ConnectWithForm`. On success, finish (below). On
  a provider error, the page again with the message and the non-secret
  values.
- **Redirect provider:** `Store.StartConnection` with pear's existing
  callback `/oauth/credential-callback`, then redirect to the vendor.
  - The record kept under the vendor `state` has one shape for consent and
    for the page: the person who started it, org, owner, provider, and the
    path on pear to go back to. For consent that is the consent page. For the
    connection page it is a finish step, `/ui/connections/finish`, whose URL
    carries the link's `client_id` and `return_to`.
  - The callback keeps how it ended beside that record and goes to that path.
    The finish step reads it, only in the browser that started the connection,
    checks `return_to` again (check 7, against the record's org), and
    finishes as below. So an app whose access was removed meanwhile doesn't
    get the member back: they end on "Done".
  - The callback carries no hint, so it completes the connection for the
    person the record names (`Store.CompleteConnection` already refuses a
    different caller than the one who started), then finishes. Consent's
    callback and the page's both check, before completing, that the person is
    still signed in and may still make the connection.
  - If that person is no longer signed in when the vendor redirects back
    (their 12-hour limit passed, or they signed out meanwhile), nothing is
    connected and the page finishes with `error=expired`, whoever else is
    signed in. **(call)** While someone else keeps the browser signed in, the
    flow record is still readable, because the browser ID outlives the
    account, so the member still gets back to a valid `return_to`. If the
    starter was the last person, signing out dropped the browser ID, and the
    callback answers a fixed 400.
  - Reloading the callback after it was used goes to the same place the
    first visit did, through the finish step. It connects nothing twice. A
    reload doesn't stop the first visit, and until that has ended the finish
    step says pear is still connecting.

### Finishing

- With a validated `return_to`: redirect there with `connection=<id>` and
  `provider=<id>` added, or `error=<code>` on failure. Codes: `cancelled`,
  `denied` (the vendor refused), `expired`, `failed`. No message text, no secret.
- Without: pear's "Done. You can close this tab." page, or the error page.

## The client page

For an org that uses its own OAuth client for an app.

```
GET /ui/connections/client?provider=<id>&org=<DID>[&client_id=…&return_to=…&login_hint=…]
```

- Checks 1 to 4 and 7 as above, the person chosen the same way. Permission: the member's roles allow
  `manage` on **every registered provider that signs in through the same
  app**, since one client serves them all (four products for `google`).
  **(call)**
- The page shows the provider's app, the redirect URIs to register at the
  vendor (`/oauth/credential-callback` and `/mcp-oauth/callback` on pear's
  origin), whether the org has a client now (its client ID, never its
  secret), and the fields to enter one.
- The fields come from the provider. `Provider` gains one optional field:

```go
// ClientForm lets an org enter its own client for the provider's app.
type ClientForm interface {
	Fields() []Field
	// Client builds the client from submitted values.
	Client(values map[string]string) (Client, error)
}

// in Provider:
	ClientForm ClientForm // nil: the org cannot supply its own client
```

  - `helpers.OAuth2` implements it with `client_id` and `client_secret`.
  - Slack adds `signing_secret`.
  - Providers sharing an app share one `ClientForm`.
- `POST` calls `Store.PutClient`. A changed client ID while connections use
  the client is `ErrClientInUse`: the page says which connections to
  disconnect first. An empty secret keeps the stored one.
- The page does not offer removal: removing the client is the `deleteClient`
  XRPC method, from the app.

## What apps do

- Build the link. `typescript/internal` gets a small helper that takes
  `{provider, org, owner, reconnect?, returnTo}` and fills `client_id` and
  `login_hint` from the app's own session.
- On return, read `connection` or `error` from the URL and reload the list
  from `listConnections`.
- The Habitat app's MCP page links here (`owner=member`) to connect a
  provider's server. `network.habitat.mcp.startAuthorization` and the token
  form then serve custom servers only. The GitHub token no longer passes
  through the app.

Consent keeps its own inline connect: the member is already inside a pear
page there, mid-request.

## Audit

Connections and clients made from these pages record the signed-in person as
the actor, through the store's existing events. Sign-in and sign-out of the
pear session are counted in the OAuth server's metrics; no new audit table.

## Rollout

Each step ships on its own.

1. **The session.** The browser ID, the account list, regeneration, flow
   records stamped with the browser ID, the absolute lifetime, standalone
   sign-in, the account chooser and sign-out, headers. Nothing links to it
   yet; authorization flows behave as before.
2. **The connection page**, for form and redirect providers, with the
   callback serving both consent and the page.
3. **The client page** and `Provider.ClientForm`.
4. **Apps switch over**: the link helper, the Habitat app's MCP page.

## Left to the builder

- Page layout and copy beyond the sketch; pear-pages component reuse with
  consent's `CredentialSection`.
- Whether the kernel can use a `__Host-` cookie name.
- The exact wording of error pages, within "do not reveal whether an org or
  connection exists".

## Testing

- Several people: signing in as B keeps A; one person is never signed in twice
  to one browser; a sixth sign-in drops the oldest; A's 12 hours passing leaves B
  signed in; signing out A leaves B and B's flows in progress; a hint for a
  signed-in person acts as them with no redirect; a hint for someone not
  signed in goes to sign-in and keeps the others; no hint with two people
  shows the chooser; a submit acts as the person in its URL, and is refused
  if they have since signed out; a vendor callback completes as the person
  who started it even when someone else signed in meanwhile, and connects
  nothing if that person signed out.
- Session: signing in adds the person and changes the session ID; a session
  ID planted before sign-in is anonymous afterwards; an authorization flow
  started before sign-in still completes after regeneration, in the same tab
  and in a second tab; expiry at 30
  minutes idle and at 12 hours absolute; sign-out destroys the session;
  `return` values `//evil.example`,
  `/\evil.example`, `https://evil.example` and `\\evil` all become `/`; a group DID cannot
  sign in.
- Connection page: anonymous → sign-in → back to the same URL; non-member and unknown org give
  the same error page; `owner=org` without `manage` cannot submit even with
  a hand-built POST; a POST without the CSRF token is refused; `return_to`
  on another origin, with an unknown `client_id`, or with a client the org
  has no app-access record for, is dropped; an anonymous session at the
  vendor callback connects nothing and returns `error=expired`; reloading a
  used callback connects nothing and lands on the same page; a form
  provider's secret never appears in a response body; a redirect provider's
  callback, and its finish step, in another browser session are refused; the
  finish step never follows a `return_to` changed to another site; cancel and vendor denial
  return the documented codes.
- Client page: `manage` on only one of an app's providers is refused; the
  secret is never returned; changing the client ID while in use is refused;
  an empty secret keeps the old one.
- Headers: every page carries `frame-ancestors 'none'` and
  `Referrer-Policy: same-origin`.
