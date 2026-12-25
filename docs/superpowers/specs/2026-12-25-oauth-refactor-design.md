# OAuth refactor: sign-in, interactions and fosite — design

Date: 2026-12-25. Describes the code on `claude/pear-session-1798180220`
([PR 1886](https://github.com/habitat-network/habitat/pull/1886)), plus
[PR 1887](https://github.com/habitat-network/habitat/pull/1887), now on `main`.

Calls made without asking are marked **(call)**. Decisions the user made are
marked **(decided)**.

## Intent

Pear's OAuth code has become hard to change. It implements two OAuth profiles
(atproto and MCP), signs people in, creates groups and connects credentials,
all as methods of one struct. Pear's pages and browser session are about to
serve more than OAuth, starting with the credential store's connection forms,
and each new page adds to the same struct.

Restructure it so that signing in stands on its own, an authorization request
has one record and one place that decides its next step, and fosite does the
protocol work it already knows how to do.

## Goals

1. A page that needs a signed-in person can have one without touching OAuth.
2. One stored record per authorization request, and one function that says what
   happens next.
3. atproto and MCP go through the same code, differing only in settings.
4. fosite handles requests from start to finish. We write only what it lacks.
5. Pear meets the atproto and MCP requirements listed under
   [Spec gaps](#spec-gaps).
6. Every stage ships on its own with the existing browser tests passing.

## Non-goals

- Skipping sign-in during authorization because the person is already signed in
  to pear (single sign-on). It stays a non-goal, as in the
  [session design](./2026-12-18-pear-session-and-connection-page-design.md).
- Choosing servers and tools at consent. That is
  [PR 1816](https://github.com/habitat-network/habitat/pull/1816).
- Changing how login providers work (`internal/login`). That seam is good.
- A token revocation endpoint. Stage 4 makes it cheap to add later.
- A new look for the pages.

## Anti-goals

- A second authorization server running beside the first.
- An abstraction over fosite so it could be swapped out.
- A generic workflow engine. The next step is one Go function.

## Where the complexity comes from

- **Sign-in is a step inside OAuth.** `loginHop`, `loginProof` and the callback
  assume an authorization request. The standalone sign-in was added as a second
  branch (`hop.Return`), and consent now checks both the per-request proof and
  the session (`consentProof`).
- **One sign-in is spread over three stores.** The PAR record, five kinds of
  flow record (`bind`, `hop`, `proof`, `hint`, `cred`) and the session. Requests
  that never used PAR get a fake PAR record, and its subject is rewritten from
  five places.
- **The next step is implied.** Handlers infer it from which fields are empty.
- **fosite is bypassed in the middle.** We look up PAR records ourselves, copy
  its response writers (`authorize_response.go`), and store requests in a lossy
  form (`requestRecord`) that drops the request ID and audience.
- **MCP has its own authorize handler, handle page and submit handler.** The
  issuer and token type are then chosen with a type switch on `*dynamicClient`.
- **Unrelated features share the struct**: about 750 lines for credential
  connections, plus group creation.

## Approaches

- **A. Tidy in place.** Split files and remove duplication. Lowest risk, but the
  three stores and the implied steps stay.
- **B. Restructure in stages (chosen) (decided).** The existing tests, about
  7,000 lines and mostly over HTTP, guard each stage.
- **C. Rewrite alongside and switch over.** The cleanest start, but two
  authorization servers to keep correct while other PRs change the first.

On libraries:

- **Stay on `github.com/ory/fosite` v0.49 (decided).** Authelia's fork adds DPoP,
  resource indicators and client metadata documents. The user ruled it out,
  including its DPoP package. fosite's last release was in December 2024, so we
  write those parts as fosite handlers and own them.
- **Use more of indigo**, which pear already depends on. See
  [What indigo gives us](#what-indigo-gives-us).

## Structure

| Package | Owns | Knows nothing about |
| --- | --- | --- |
| `internal/signin` | People signed in to the browser, the sign-in, chooser and sign-out pages, the login provider callback | OAuth, groups |
| `internal/authorize` | One authorization request in the browser: account, member, group creation and consent pages | Tokens, fosite storage |
| `internal/oauthserver` | fosite setup, storage, clients, PAR and token endpoints, metadata, verifying tokens | Browser sessions, pages |
| `internal/connections` | Pages and callback for connecting a credential, used by consent and by the standalone pages | OAuth requests |

`authorize` imports the other three. They don't import it or each other, except
that `connections` uses `signin` to know who is there. `internal/credentials`
remains the credential store itself.

Two rules keep the HTTP styles apart:

- Anything a person's browser visits is a Laravel Kernel route.
- Anything a program calls (PAR, token, registration, metadata) is plain
  `net/http`.

`oauthserver` needs a few answers from outside. It takes them as functions when
constructed, not as imports:

- whether requested scopes are allowed (today `checkCredentialScopes`);
- how to resolve a login hint, so PAR can still refuse an unknown one;
- what to do after a code is exchanged (today `RecordAppAccess` for groups).

## Sign-in

`signin` offers four things:

```go
// Start sends person to their login provider. They come back to returnPath,
// a path on pear. The attempt it returns is how the caller asks about it. An
// error means their provider could not start, so the caller can ask again.
func (s *Service) Start(r *web.Request, person syntax.DID, returnPath string) (AttemptID, *web.Response, error)

// Completed reports whether attempt ended with person signed in, in this
// browser, and they still are.
func (s *Service) Completed(r *web.Request, attempt AttemptID, person syntax.DID) bool

// Require picks who a page acts as, from its login_hint. A non-nil response
// sends the browser to sign in or to the chooser, and back again.
func (s *Service) Require(r *web.Request) (syntax.DID, *web.Response)

// Resolve turns what someone typed (handle, DID or work email) into a DID.
func (s *Service) Resolve(ctx context.Context, typed string) (syntax.DID, error)
```

- `Require` is today's `pickAccount`. Connection pages and any later page use it.
- An attempt is one keyval record: browser, person, return path, and whether it
  finished. A second single-use key maps the provider's `state` to the attempt
  and holds the provider's state key. Both last 10 minutes, as today.
- The callback finishes the attempt, adds the person to the session, regenerates
  the session ID and goes to the return path. It has one path, with no branch for
  authorization requests.
- On failure (wrong account, the provider refused) it shows the error page, as
  today.

**Authorization keeps its own sign-in.** An interaction stores the attempt it
started, and only that attempt satisfies it. I first planned to accept any
sign-in newer than the request. That would let signing in for one app also
satisfy a request another app had open for the same person. If single sign-on is
wanted later, it is one extra condition in `next`.

## Interactions

An interaction is one authorization request being worked through in one browser.
It replaces the fake PAR record and the `bind`, `hop`, `proof` and `hint`
records.

```go
type interaction struct {
	ID      string
	Browser signin.BrowserID
	Door    Door       // atproto or MCP; see "Doors"
	Form    url.Values // the validated request, replayed through fosite

	Account syntax.DID // who the session is for: a person or a group
	Actor   syntax.DID // the person who signs in; Account itself for a person
	// Hint prefills the person on a page. Fixed means the client named them,
	// so the page doesn't let them be changed.
	Hint  string
	Fixed bool

	NewGroup *newGroup // the group to create once Actor has signed in
	SignIn   signin.AttemptID
}
```

- It lives in keyval for 10 minutes from its last change and is stamped with the
  browser's ID. Another browser gets the "expired" page, as today.
- The stored `Form` leaves out `request_uri`. fosite keeps it when it merges a
  pushed request, and replaying it would look for a record already deleted.
- Someone choosing a different `Account` or `Actor` on a page clears `SignIn`, so a
  new choice needs its own sign-in.
- Updates use `PutIfPresent`, so a late tab can't bring back a finished one.

### The next step

The account, member and create-group pages change the interaction and then call
`next`. Every return from sign-in goes to `GET /ui/authorize?request=<id>`, which
only calls `next`. Submitting the consent page finishes the request: it checks
that `next` still leads to consent, then issues the code.

| In order, the first that applies | Goes to |
| --- | --- |
| `prompt=create`, no `Account`, and no `NewGroup` | the create-group page |
| no `Account`, and not creating a group | the account page |
| `Account` is a group and there is no `Actor` | the member page |
| `SignIn` not completed by `Actor` | their login provider |
| `NewGroup` is set | create it, set `Account` to it, and look again |
| otherwise | the consent page |

Nothing finishes without consent, not even a request for no scopes. Anyone can
register a client under any name, so the person must see who is asking and where
the answer goes before a code is issued.

If the provider can't start, `next` shows the account page again with the error.

`next` checks group membership before sending someone to sign in, and the
consent page and its submit check it again, since roles can change meanwhile.
Those are the only places that check.

- **Creating a group must happen once.** `next` claims the step with
  `PutIfAbsent` on a key for the interaction before creating. One write then sets
  `Account` to the group, clears `NewGroup` and keeps `SignIn`, since the creator
  has just signed in. A handle taken in the meantime releases the claim, clears
  `NewGroup` and returns to the form with the message.
- **Finishing must happen once.** After every check passes, `Consume` removes the
  interaction, and only then is the code issued. Double-clicking Authorize shows the expired page rather than
  issuing two codes.

### Who the request starts with

- `login_hint` in the request itself sets `Account`. For `prompt=create` it sets
  `Actor` instead, since the group doesn't exist yet.
- `login_hint` on the `/oauth/authorize` URL beside a `request_uri` names the
  person signing in: the member for a group, or the creator. It sets `Actor` and
  `Fixed`, never `Account`. The Habitat app relies on this (`withLoginHint` in
  `typescript/apps/app/src/server/fns/auth.ts`). It is read before fosite sees the
  request.
- With no hint, the account page asks. pear doesn't remember who signed in before.
- A person the client named still signs in.

### Pages

| Page | Replaces |
| --- | --- |
| `/ui/authorize/account` | `login/disambiguate` and `login/mcp` |
| `/ui/authorize/member` | `login/opensocial` |
| `/ui/authorize/create-group` | `login/create-group` |
| `/ui/authorize/consent` | `login/consent` |

Each takes `?request=<id>` and posts to its own URL. The account page and
`session/sign-in` share one handle form component, one resolver and one set of
error messages. The account page accepts a group's handle; `session/sign-in`
does not.

Public URLs don't change: `/oauth/authorize`, `/oauth/par`, `/oauth/token`,
`/oauth-callback`, `/oauth/credential-callback`, `/mcp/oauth/*`, `/ui/session/*` and the metadata documents.

## Doors

Both authorize endpoints call the same handler with a `Door`:

| Setting | atproto | MCP |
| --- | --- | --- |
| Issuer | the origin | the origin + `/mcp` |
| Pushed requests | accepted | refused |
| Clients | metadata documents | registered, and metadata documents (advertised from stage 5) |
| `resource` | ignored | must name this MCP server |
| Token type | `DPoP` | `Bearer` |
| Always ask for the account | no; a hint skips it | yes, prefilled |

The door is stored in the interaction and then in the grant, so the token
endpoint reads it instead of switching on the client's Go type. A registered
client belongs to the MCP door. One with a metadata document may use either: the
MCP door already accepts it, though pear doesn't advertise that.

## Connections

The credential callback's record holds the person, the organization, the
provider and a **return path on pear**. For consent, the path is the consent
page's. For the standalone pages in
[PR 1885](https://github.com/habitat-network/habitat/pull/1885) it is the page's
own outcome step, which then applies that design's `return_to` rules. The record
no longer needs one shape for consent and another for pages.

Building the list of connections consent offers, and narrowing scopes to those
chosen, moves here from `credential_consent.go`. `authorize` calls it.

## What fosite takes back

- **PAR.** `PARStorage` holds only pushed requests. The handler gives fosite's
  `NewAuthorizeRequest` a request carrying **only** `client_id` and
  `request_uri`, because fosite otherwise keeps extra URL parameters beside the
  pushed ones. This keeps the rule PR 1887 set: a pushed request is used as it
  was pushed.
- **Reloads.** fosite deletes a pushed request on first use. A keyval entry maps
  the `request_uri` to its interaction, so a reload in the same browser carries
  on. See [Behaviour changes](#behaviour-changes).
- **Replaying.** The interaction stores the validated form. Finishing builds the
  request again with `NewAuthorizeRequest`, which validates it again.
- **Responses.** Write fosite's response into an `httptest.ResponseRecorder` and
  return its `Location` through Inertia. That deletes `authorize_response.go`,
  and gives one place to add `iss` to both success and error redirects.
- **Clients.** Build fosite's own client types from a metadata document or a
  registration row, wrapped with the display fields and door. That replaces the
  two hand-written adapters. Keep the response modes atproto clients need.
- **Sessions.** Wrap fosite's `JWTSession`, with the authorizer as an extra claim.
  The wrapper's `SetSubject` must also set the `sub` claim: fosite's sets only its
  own field, so tokens from the JWT bearer grant would have no subject.
- **Audience.** fosite takes `audience`, not `resource`, so the door translates
  one to the other. It also checks a granted audience against the client's list
  again at refresh, so our client type must allow this server's own resources.

### Storage

One stored shape, `grant`, covers codes and refresh tokens: request ID, client,
door, subject, authorizer, granted scopes and audience, when the session began,
the DPoP key thumbprint, and the client's authentication key. A code also holds
its PKCE challenge and the redirect URI, with a `localhost` that the client
didn't register rewritten to `127.0.0.1`.

- **The redirect URI** is compared by the server itself, and only when the token
  request names one. fosite would refuse a request without it, but OAuth 2.1,
  which MCP follows, has no such parameter there.
- **Codes** are marked used with `PutIfAbsent`, not deleted, until they expire. Of
  two exchanges at once, one fails. A later replay makes fosite call the
  revocation methods.
- **The client's authentication key** never reaches storage by itself. Wrap
  fosite's `ClientAuthenticationStrategy` so the client it returns carries the key
  that signed the assertion: the published one that verifies it, whatever name
  the assertion gives.
- **Refresh tokens** rotate with `Consume`, so two requests can't both succeed. A
  used one leaves a marker holding its request ID. The marker is written first:
  if the server stops in between, the token still works, since its record counts
  for more than the marker.
- **Reuse** revokes the family: `RevokeRefreshToken` writes `revoked/<request
  ID>`, which every refresh checks.
- **Reuse within 60 seconds is refused without revoking. (call)** An app that
  refreshes from two places at once would otherwise sign its user out. This
  matters more once access tokens are shorter.
- **Access tokens** are signed and not stored, so `RevokeAccessToken` does
  nothing, successfully, and they last until they expire. This is why they are
  short.
- **Existing refresh tokens keep working.** The reader accepts today's
  `refreshRecord`, giving it a door and start time on first use, and its own
  signature as its request ID, so two uses at once agree on it.
  `dropRetiredScopes` stays.

## Laravel

- Keep the standalone Kernel. A full `laravel.New` app would bring its own
  database, keys and configuration for little we'd use.
- Validate forms with `r.Validate` and rules on the form types. One small
  middleware sends a failed form back to its own URL. Laravel would otherwise use
  the Referer or the last page loaded, which may be another tab's.
- Don't use `auth.Session` (one user per session) or `auth.Via` guards. A guard
  on the bare Kernel answers a signed-out visitor with a 500, because its
  redirect looks up a named route.
- Named routes can't be used for the same reason: `web.RedirectRoute` needs the
  application context only `laravel.New` sets up. Paths stay Go constants.

## What indigo gives us

`github.com/bluesky-social/indigo` is a module dependency, not a submodule under
`external/`. Its OAuth code is a client. It has no server and nothing that
verifies a DPoP proof, but these parts are useful:

| Helper | Use |
| --- | --- |
| `oauth.ClientMetadata.Validate(clientID)` | Checks a fetched document, including that its `client_id` is the URL it came from. We use the type today but never call this. atproto door only: it requires the `atproto` scope and DPoP. |
| `oauth.ClientMetadata.IsConfidential()` | Decides which session lifetime applies. |
| `atcrypto.ParsePublicJWKBytes`, and the `ES256` method `atproto/auth` registers with `golang-jwt` | Verify a proof's signature. |
| `oauth.S256CodeChallenge(token)` | Computes a proof's `ath`. |
| `oauth.NewAuthDPoP`, `ClientSession.NewHostDPoP` | Make real proofs in tests. |
| `oauth.AuthServerMetadata.Validate(url)` | A test that our own metadata document is valid. |

Its `Resolver.ResolveClientMetadata` also fetches and validates, on a client that
reaches only public addresses. We keep our own resolver because indigo's refuses
localhost development clients and any port, and doesn't cache or resolve keys.

## MCP access

**(decided)** The MCP endpoint accepts an atproto token as long as it carries an
MCP scope.

The MCP spec also requires the endpoint to check that a token was meant for it.
Both rules become one check: granting an MCP scope at the atproto door also grants
the audience `/mcp`. A request to `/mcp/<org>` is then allowed when the token's
audience includes `/mcp`, or `/mcp/<org>` for the organization in the path.
What the token may do there is decided as it is today.

An MCP scope is `mcp`, or any of the `mcp_tool:`, `mcp_res:` and `mcp_prompt:`
scopes PR 1816 adds. One function in `internal/scope` decides, so adding those
changes one place. Which tools a scope then reveals is PR 1816's subject.

- A token for another organization's endpoint gets a 401 with the resource metadata
  URL. A token with no MCP audience gets a 403 `insufficient_scope` naming `mcp`.
- The audience must be read from the verified token's own payload. fosite reads it
  back as empty after verifying, because it doesn't expect a decoded JSON list.
- This comes before the new storage, so stage 0 adds one optional `audience` field
  to today's `requestRecord` and `refreshRecord`. Stage 4 reads it like the rest.
- The MCP door grants the `resource` the client asked for, with a handle resolved
  to its DID, or `/mcp` when it named none.
- Refresh tokens issued before this have no audience. Refreshing one from a
  registered MCP client, or one carrying an MCP scope, grants `/mcp`, so MCP
  clients refresh rather than sign in again.
- `AuthorizeGroupScopes` drops everything but `atproto` and role permissions, so
  a group session would lose `mcp`. It must keep MCP scopes for a member.
- `scope.Describe` gets an entry for `mcp`, so consent explains it.
- An approved JWT bearer service gets the audience its signed assertion names. It
  can hold `/mcp` without an MCP scope, so the check at `/mcp` compares audiences
  and assumes nothing about scopes.

**Brain must change first.** It calls `/mcp/<org>` with a member's ordinary
atproto token and doesn't request `mcp`. Add the scope to Brain, let people sign
in again, watch a log of requests that would be refused, then enforce. Audiences
must also have been granted for over an hour by then, so every older access token
has expired and been refreshed.

**This differs from PR 1816**, whose design refuses a person's own atproto session
at `/mcp` and drops MCP scopes from it at consent. That PR needs to follow this
rule instead.

## DPoP

Written as our own code on fosite: `internal/dpop` verifies proofs, and a fosite
token handler, added last with `compose.Compose`, binds the token. A throwaway
test ran this against proofs made by indigo's client. A refused proof left the
code usable, and the token came out with `cnf.jkt` and type `DPoP`.

- **Verifying a proof:** type `dpop+jwt`, `ES256`, a public key in the header,
  `htm`, `htu`, a recent `iat`, a `jti`, a nonce we issued, and `ath` for resource
  requests. The key's thumbprint comes from `go-jose`.
- **`htu`** is compared with pear's configured origin plus the request path, not
  the `Host` header, because pear runs behind a proxy.
- **Nonces** are an HMAC of the current time window, so nothing is stored. The
  current and previous windows are accepted, each 2 minutes, which keeps them
  under the spec's 5-minute limit. Every response carries `DPoP-Nonce`.
- **Replay:** `jti` is stored with `PutIfAbsent` for PAR and token requests.
  Resource requests rely on the nonce, `ath`, `htm` and `htu`, to avoid a
  database write on every call. **(call)**
- **Binding starts at PAR.** The proof's thumbprint is added to the stored form as
  `dpop_jkt`. The code, the token and every refresh must use the same key.
- **Resource requests:** a token with `cnf.jkt` needs a matching proof on every
  route that accepts it: XRPC, forwarding, and `/mcp`, where Brain uses one. The
  check belongs in `Authenticate` and `VerifyToken`, so the latter must take the
  request and not only the token.
- **Exempt:** MCP-door tokens, and the approved JWT bearer clients, which send no
  proofs and are issued `Bearer`.

**Rollout.** First, verify and bind when a proof is sent, and log atproto clients
that send none. Then require one, at which point tokens issued without a key stop
working and those people sign in again.

## Spec gaps

Found by reading the code against
[atproto OAuth](https://atproto.com/specs/oauth) and
[MCP authorization (draft)](https://modelcontextprotocol.io/specification/draft/basic/authorization).

| Gap | Fix | Stage |
| --- | --- | --- |
| `/mcp` accepts any pear token | [MCP access](#mcp-access) | 0 |
| Access tokens last 1 hour and can't be revoked (atproto: at most 15 minutes) | 15 minutes | 0 |
| A metadata document's `client_id` isn't compared with its URL | `ClientMetadata.Validate` | 0 |
| Metadata is fetched with an unrestricted client, following redirects | The `outbound` client `services.go` builds, which honours `AllowPrivateNets`; no redirects; a size limit. fosite fetches `jwks_uri` with its own client, so set `JWKSFetcherStrategy` too | 0 |
| Metadata is fetched on every use | Cache for 5 minutes **(call)** | 0 |
| MCP consent doesn't show where the answer goes | Show the redirect URI's host | 0 |
| fosite's debug messages reach clients | Turn off `SendDebugMessagesToClients` | 0 |
| Error redirects lack `iss` | Set where they are written | 0 |
| Reusing a code or refresh token revokes nothing | [Storage](#storage) | 4 |
| The redirect URI isn't compared when a code is exchanged | [Storage](#storage) | 4 |
| Client assertions can be replayed | Record `jti` with `PutIfAbsent` until it expires | 4 |
| A confidential client's session isn't tied to its key | Store the key in the grant and require it on refresh | 4 |
| Public clients' sessions have no overall limit | Decided: not limited for now; only record when each began | 4 |
| MCP clients aren't told they can use a metadata document, and the MCP door holds theirs to atproto's rules | Give them the check below; advertise it | 5 |
| atproto requests are accepted without PAR | Log, then refuse in the atproto door. fosite's own setting would also refuse MCP requests and the replay at finish | 5 |
| DPoP is advertised but never checked | [DPoP](#dpop) | 5 |

MCP documents get their own check at that door (`client_id`, redirect URIs, auth
method), since indigo's demands atproto's scope and DPoP. Registration stays.

## Behaviour changes

Everything else should look the same to people and apps.

- **A pushed request's link works once, as fosite does by default (decided).** The
  first browser to open it keeps it, and a second one gets the "expired" page.
  Today the latest browser takes over. Reloading in the first browser still works.
- `/oauth/authorize` with a `request_uri` needs `client_id`, as fosite requires.
- Signing in with a group's handle from an MCP client asks which member is
  signing in, as atproto does. Today it fails after sign-in.
- An app that asks for no scopes now gets a consent page too, and the page has a
  Deny button, which answers the app with `access_denied`.
- Access tokens last 15 minutes, so apps refresh four times as often.
- An atproto token without an MCP scope stops working at `/mcp`.
- An app that sends a different redirect URI when it exchanges a code is refused.
- A code or refresh token used a second time signs the app out. For a refresh token
  that is only so after a minute; until then it is just refused. Of two requests
  at the same moment, only one gets tokens.
- When a code can't be read, or its client's document can't be read again later in
  the same request, the answer is a 500 and no longer `invalid_grant`. A document
  that can't be fetched at all is still a 401 `invalid_client`.
- Tokens for a client with a metadata document are `Bearer` for people who sign in
  at the MCP endpoints after stage 4 deploys. Older sessions stay `DPoP`.
- An app that signs its requests needs a new assertion for each, at `/oauth/par`
  and the token endpoint alike, and also after a request that was refused. It must
  keep the key of the session's first token request, or for an older session the
  first it refreshes with. When it changes keys, its people sign in again.
- An assertion must expire within 24 hours from now by pear's clock, give or take a
  minute, or it is refused. So is one over 64 KiB or with a key in its header, and
  so is such an access token or service auth token. RSA keys over 8192 bits at a
  `jwks_uri` are ignored.
- A JWT bearer request that also carries a client assertion is refused if that one
  is wrong or was used before.
- Sign-ins in progress when stage 3 deploys must be started again.

## Stages

Each is one or more PRs that ship alone.

0. **Fixes that don't wait.** Merge PR 1886, which now conflicts with `main` in
   `oauth_server.go` and `mcp.go`. Then the stage 0 rows above, each its own small
   PR. The MCP check follows the Brain change.
1. **Move code**, with no behaviour change; records and URLs stay.
   - `signin` gets the signed-in people, the chooser and sign-out pages and
     handle resolution. The provider callback stays in `oauthserver` until stage 2,
     because it serves authorization too.
   - `connections` gets listing, narrowing and connecting credentials, and their
     callback. Until stage 3 `oauthserver` gives it a function that checks a
     consent request still belongs to this browser and person.
   - Do this before PR 1885 merges, since it adds about 1,000 lines to
     `oauthserver`; then rebase it onto `connections`.
2. **Sign-in stands alone.** Attempts, one callback path in `signin`, the shared
   handle form. The authorization flow's steps after sign-in move from the
   callback to the page it returns to, still on its existing records.
3. **Interactions.** The `authorize` package: the record, `next`, the pages and
   doors. Delete the fake PAR records, `flows.go`, the MCP authorize handlers and
   the temporary function from stage 1.
4. **fosite.** The grant storage, clients, sessions and response writing. Delete
   the adapters and copied writers.
5. **Remaining gaps.** MCP metadata documents, then DPoP, then requiring PAR.

PR 1816 changes the same files. It should land after stage 3, when consent has one
home, or before stage 1.

## Testing

- Most of today's tests drive a browser over HTTP and must pass unchanged through
  stages 1 and 2. Tests of internals (`flows_test.go`,
  `authorize_response_test.go`) go when their code does.
- Stage 3 changes page URLs, so those tests change their paths and nothing else.
  A test needing more is a behaviour change to explain in the PR.
- `next` gets a table test with one row per line of its table.
- Before stage 3, add tests for what isn't covered: two browsers on one pushed
  request, reloading `/oauth/authorize`, double submits of consent and
  create-group, and a sign-in for one app not satisfying another's request.
- Storage: a replayed code or refresh token revokes the family; two refreshes at
  once give one success and no revocation; a refresh record in today's format
  still works; a wrong redirect URI at the token endpoint is refused; a JWT bearer
  token names its subject.
- MCP access: a table of door, audience and scope for a person and a group,
  including Brain's case, and that the audience survives a refresh.
- DPoP: indigo's client end to end, including its nonce retry, then each field of
  a proof wrong in turn.
- The e2e suite runs at each stage. `groups.spec.ts` checks a page path that
  stage 3 changes.

## Decided for now: public clients' sessions don't end after two weeks

atproto says they should, however active the person is. Today a session lasts 30
days from its last refresh, and it stays that way for now. Habitat's own web apps
are public clients (`token_endpoint_auth_method: "none"`), so everyone would sign
in again every two weeks. If this is taken up later, the way around it is to make
those apps confidential clients, which may stay signed in indefinitely. Stage 4
records when each session began and enforces nothing.

## Left to the builder

- Names of types and files within each package.
- The shape of the functions `oauthserver` is given.
- How the consent and account pages share components.
- Whether stage 1 is one PR or one per package.
- Log fields and metrics, keeping the existing metric names.
