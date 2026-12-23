# Pear session and the connection page — design

Date: 2026-12-18. Builds on
[credential providers, clients and the MCP door](./2026-12-18-credential-providers-design.md),
which must be built first. This design is specified now and implemented
later.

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

```go
// signedIn is who a browser session belongs to.
type signedIn struct {
	DID syntax.DID // the person, never a group
	At  time.Time  // when they proved it
}
```

Stored in the existing session payload under one key. A session with no such
value is anonymous, as every session is today.

### When it is set

- Whenever a person completes a sign-in at pear through any login provider:
  in the provider callback, right after the login exchange succeeds and
  where the hint cookie is set today, so every path through it is covered
  (requests with no scopes and group creation included); and at the end of
  the standalone sign-in below. The person is the member who authenticated
  (the `Authorizer` when signing in for a group), never the group.
- Setting it **regenerates the session ID**. Sibling subdomains can write
  cookies on the shared parent domain, so a planted session ID must never
  become a signed-in one.
- Flow records are owned by the session ID today (every
  `r.Session().ID()` in `browser.go`, `oauth_server.go` and
  `credential_connect.go`). They move to a random owner key kept in the
  session payload. **(call)** The key is created on first use, kept when the
  session ID is regenerated at sign-in, and gone at sign-out, which ends any
  flow in progress in that browser.
- Regeneration also rotates the CSRF token, so a pear form already open in
  another tab fails once with the kernel's "page expired" response and works
  after a reload. Accepted. **(call)** The tabs share one cookie, so flows in
  other tabs keep their owner key and continue.

### How long it lasts

- Idle: 30 minutes, the session's existing lifetime.
- Absolute: 12 hours after `At`, whatever the activity. **(call)** Reaching
  it removes only `signedIn`; the rest of the payload, the owner key
  included, stays.
- After either, the session is anonymous and the next page that needs a
  person runs a sign-in. With the vendor or PDS still signed in, that is one
  redirect and back.

There is no separate "recent sign-in" rule for sensitive forms: the session
is short enough that being signed in is recent. **(call)**

### Signing in outside an authorization request

- `GET /ui/session/sign-in?return=<path>&login_hint=<did or handle>`.
  - `return` is a path on pear: it starts with `/`, its second character is
    neither `/` nor `\`, and it parses as a URL with no scheme and no host.
    Anything else is replaced by `/`.
  - The page asks who to sign in as, prefilled from `login_hint`, else from
    the `habitat_login_hint` cookie.
  - It then runs the same login providers the authorization flow uses. The
    record a provider redirect comes back to (`loginHop`) names either an
    authorization request, as today, or a `return` path.
  - On success: set `signedIn`, regenerate, set the hint cookie as the
    authorization flow does, redirect to `return`.
- Only people sign in here. A group DID is refused.

### Signing out

- `POST /ui/session/sign-out` (CSRF-protected): destroys the session and
  clears the hint cookie, then redirects to a `return` path under the same
  rule.
- Tokens already issued to apps are untouched. Signing out of pear is not
  signing out of apps.

### Cookie

Unchanged attributes. The cookie stays host-only (no `Domain`), so sibling
subdomains cannot read it. Renaming it to `__Host-pear_session` so browsers
also refuse one written by a subdomain is left to the builder if the kernel
allows a prefixed name; regeneration at sign-in is the required defence
either way.

### Headers

Every page the kernel serves, consent and sign-in included, sends
`Content-Security-Policy: frame-ancestors 'none'` and
`Referrer-Policy: no-referrer`, so the pages cannot be framed and their URLs
do not leak to vendors.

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

- `share=1` ticks the box "let the org's connectors read with this account"
  when the page opens. The box shows only for a new connection of the member's
  own, to a provider whose member connections can be shared, and what counts is
  how the member leaves it.
- `login_host` is where to sign in instead of the provider's usual host:
  `test.salesforce.com` for a Salesforce sandbox, or an org's My Domain. Case
  does not matter. The page shows the host, as whoever wrote the link chose it.

This URL shape is a public contract for apps. Every parameter is a hint.

### What pear checks, in order

1. **Signed in.** Otherwise redirect to sign-in with `return` set to this
   URL and `login_hint` passed through.
2. **Right person.** If `login_hint` names a different DID than the session,
   show "You are signed in as A. This link is for B." with two actions: sign
   out and sign in as B, or go back. Nothing else is shown.
3. **Provider.** Registered and not `Private`. Otherwise the error page. The
   same if `login_host` is set and the provider allows no choice of host, or
   not this one.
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
Signed in as alice.example                      [Sign out]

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

### Submitting

`POST /ui/connections/connect` (CSRF-protected), carrying the same
parameters and the form values.

- **Form provider:** `Store.ConnectWithForm`. On success, finish (below). On
  a provider error, the page again with the message and the non-secret
  values.
- **Redirect provider:** `Store.StartConnection` with pear's existing
  callback `/oauth/credential-callback`, then redirect to the vendor.
  - The record kept under the vendor `state` (`credentialFlow`) names either
    a consent request, as today, or a connection-page return: org, owner,
    provider, and the validated `return_to`.
  - The callback completes the connection for the signed-in person
    (`Store.CompleteConnection` already refuses a different caller than the
    one who started), then finishes.
  - If the session is no longer signed in when the vendor redirects back
    (the 12-hour limit passed meanwhile), nothing is connected and the page
    finishes with `error=expired`. **(call)** The flow record is still
    readable, because the owner key outlives `signedIn`, so the member is
    still sent to the validated `return_to`.
  - Reloading the callback after it was used goes to the same place the
    first visit did: the stored `return_to`, or "Done". It connects nothing
    twice.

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

- Checks 1 to 4 and 7 as above. Permission: the member's roles allow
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
- Removing the client is the `deleteClient` XRPC method, from the app.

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

1. **The session.** `signedIn`, regeneration, the owner key for flow
   records, the absolute lifetime, standalone sign-in and sign-out, headers.
   Nothing links to it yet; authorization flows behave as before.
2. **The connection page**, for form and redirect providers, with the
   callback serving both consent and the page.
3. **The client page** and `Provider.ClientForm`.
4. **Apps switch over**: the link helper, the Habitat app's MCP page.

## Left to the builder

- Page layout and copy beyond the sketch; pear-pages component reuse with
  consent's `CredentialSection`.
- Whether the kernel can use a `__Host-` cookie name.
- How `loginHop` and `credentialFlow` encode their two continuations.
- The exact wording of error pages, within "do not reveal whether an org or
  connection exists".

## Testing

- Session: signing in sets `signedIn` and changes the session ID; a session
  ID planted before sign-in is anonymous afterwards; an authorization flow
  started before sign-in still completes after regeneration, in the same tab
  and in a second tab; expiry at 30
  minutes idle and at 12 hours absolute; sign-out destroys the session and
  clears the hint cookie; `return` values `//evil.example`,
  `/\evil.example`, `https://evil.example` and `\\evil` all become `/`; a group DID cannot
  sign in.
- Connection page: anonymous → sign-in → back to the same URL; hint for
  another person shows only the switch page; non-member and unknown org give
  the same error page; `owner=org` without `manage` cannot submit even with
  a hand-built POST; a POST without the CSRF token is refused; `return_to`
  on another origin, with an unknown `client_id`, or with a client the org
  has no app-access record for, is dropped; an anonymous session at the
  vendor callback connects nothing and returns `error=expired`; reloading a
  used callback connects nothing and lands on the same page; a form
  provider's secret never appears in a response body; a redirect provider's
  callback in another browser session is refused; cancel and vendor denial
  return the documented codes.
- Client page: `manage` on only one of an app's providers is refused; the
  secret is never returned; changing the client ID while in use is refused;
  an empty secret keeps the old one.
- Headers: every page carries `frame-ancestors 'none'` and
  `Referrer-Policy: no-referrer`.
