# OAuth Refactor Stage 4: Clients, Sessions and Grants Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `oauthserver` leans on fosite's own clients, sessions and response writers, and stores what fosite needs to refuse a reused code, refresh token or client assertion.

**Architecture:** The hand-written adapters go first, with no change in behaviour. Then codes and refresh tokens share one record, `grant`, which keeps the request's ID. With the ID stored, fosite's own reuse handling works, and only the markers it asks for are left to write.

**Tech Stack:** Go 1.26, `github.com/ory/fosite` v0.49.0, `go-jose` v3, keyval.

**Spec:** `docs/superpowers/specs/2026-12-25-oauth-refactor-design.md` ("What fosite takes back" (responses, clients, sessions, audience), "Storage", "Doors", "Spec gaps" rows for stage 4, "Behaviour changes", "Decided for now")

> **Changed after this plan:** assertions are used up through fosite's own storage
> methods, by `jti` alone, and one that a JWT bearer request carries besides its own
> is ignored, as before. The client's key is looked up once. Nothing records when a
> session began (`Began`). A lost race for a code is a 500. A failed or interrupted
> sign-out after reuse is only logged. The design has the current rules; where the
> tasks say otherwise, it wins.

## Before starting

Stage 3 must be on the branch this starts from (`internal/authorize/next.go` exists).

## Global Constraints

- Every session and code issued before the deploy keeps working. A refresh record or code written by the new version must also be readable by the old one, for a deploy that is rolled back: the JSON names `client_id`, `subject`, `authorizer`, `scopes` (space-separated), `audience`, `expires_at`, `code_challenge` and `code_challenge_method` keep their meaning, and a used refresh token never leaves a record under the key the old version reads.
- Access tokens last 15 minutes, refresh tokens 30 days from their last refresh. Nothing limits a session's total length.
- A store failure never lets a request through. It is logged, and answered as fosite answers a server error.
- Token endpoint errors keep fosite's JSON. Debug text never reaches a client.
- Nothing is passed through `context.WithValue`. fosite's storage methods don't say which client asks, so what depends on that is checked in `HandleToken` or in client authentication instead.
- `oauthserver` imports none of `signin`, `connections`, `webui`, `authorize`, `atgrp`.
- Metric names, units and descriptions don't change.
- Before each commit: `go test ./internal/oauthserver/ ./internal/authorize/ ./internal/pear/... ./pkg/oauthclient/`, `go vet ./...`, `gofmt -l internal cmd pkg`. Before the PR: `go test ./...` with coverage, `moon run root:lint-check root:format-check`, and the e2e suite.

## What people could notice

- An app that sends a redirect URI at the token endpoint that isn't the one it signed in with is refused. One that sends none still works, since OAuth 2.1, which MCP follows, drops that parameter.
- An app that uses a refresh token a second time, more than a minute after the first, is signed out: every refresh token of that sign-in stops working. Within that minute it is only refused. The same happens when a code is used twice.
- When an app sends a refresh token twice at the same moment, only one request gets tokens.
- After a reuse, an access token already issued still works until it expires, at most 15 minutes.
- When a code can't be read, the answer is a 500 and no longer `invalid_grant`, so the app can try again. So it is when its client's document is fetched but a later read of it, for the same request, fails. A document that can't be fetched at all is a 401 `invalid_client`, as before.
- A client that signs its requests must keep signing with one key: the one it signed the session's first token request with, or for a session from before, the first it refreshes with. When it changes keys, its people sign in again.
- A client assertion works once, counted across `/oauth/par` and the token endpoint together, and so does the assertion of a JWT bearer request. A request that is refused after its client was authenticated has used its assertion up, so a retry needs a new one.
- Either kind must expire within 24 hours from now, by pear's clock and give or take a minute. One without a real expiry is refused.
- An assertion longer than 64 KiB, or with a key in its header, is refused, and so is such an access token, service auth token or OpenID request object. A `request` parameter that isn't a compact JWT, or is one of those, is refused also without the scope `openid`. Until now it was ignored then.
- An access token names every scope its app was granted, so an app with some 870 scopes or more gets one over 64 KiB, and every call with it is refused.
- A pushed request with a multipart body is checked as any other: a wrong `login_hint` in it is refused, and `http://localhost` in its redirect URI is accepted for a client that registered `http://127.0.0.1`.
- Of the keys at a `jwks_uri`, RSA keys over 8192 bits and private keys are ignored.
- A registered client that sends a client secret, which it was never given, is refused. Until now the secret was ignored.
- Tokens for a client with a metadata document are now `Bearer`, as registered clients' are, for people who sign in at the MCP endpoints after the deploy. Older sessions stay `DPoP` until they sign in again.

For whoever runs pear:

- After a rollback, sessions that were revoked for reuse work again, and a used code can be used once more until it expires, for up to 15 minutes.
- Every refresh leaves a small marker for 30 days, about 96 a day for a busy session.
- Traces from before the deploy still hold token signatures.

## Review Focus

1. **An app that refreshes from two places at once.** One gets tokens, the other an error, and the winner's tokens keep working. Task 4, `TestTwoRefreshesAtOnce`.
2. **A refresh record from before this deploy, refreshed twice in a row.** Both work, and reuse of the first is detected. Task 4, `TestRefreshRecordFromBefore`.
3. **A token request without `redirect_uri`.** It works. Task 3, `TestRedirectURIAtTheTokenEndpoint`.
4. **An assertion sent to PAR and then to the token endpoint.** The second is refused. Task 5, `TestClientAssertionWorksOnce`.
5. **A refresh in progress when its family is revoked.** The token it gets doesn't refresh again. Task 4, `TestRevokedFamilyStaysRevoked`.

---

### Task 1: fosite's own client type

No behaviour change except that a registered client may name a `response_mode` of `query` or `fragment`.

**Files:**
- Modify: `internal/oauthserver/fosite_client.go`, `fosite_storage.go` (`GetClient`), and every `*dynamicClient` and `*client` type switch in `oauthserver`
- Test: `internal/oauthserver/client_id_test.go`, new `fosite_client_test.go`

**Interfaces:**
- Produces:

```go
// client is an OAuth client: one described by the metadata document at its
// client ID, or one registered with pear.
type client struct {
	*fosite.DefaultOpenIDConnectClient
	info     ClientInfo            // how it presents itself; info.Registered for one registered with pear
	metadata *oauth.ClientMetadata // its document; nil when registered
	// key is the thumbprint of the key that signed this request's client
	// assertion. Empty when it sent none. Set by Task 5.
	key string
}

func clientFromMetadata(m *oauth.ClientMetadata) *client
func clientFromRow(row *RegisteredClient) (*client, error)

// GetResponseModes implements fosite.ResponseModeClient.
func (c *client) GetResponseModes() []fosite.ResponseModeType
```

- Removed: `clientDisplay`, `dynamicClient` and both adapters' getters.

- [ ] **Step 1: Write the test.** `TestClientFromMetadata` and `TestClientFromRow`, tables over every fosite getter: ID, redirect URIs, grant types, response types, scopes (split on spaces; `mcp` for a registered client), empty audience, public, auth method (`none` when the document names none), signing algorithm, keys (without a `kid` skipped, `use` defaulting to `sig`), `jwks_uri`, response modes, and the display fields. `DefaultOpenIDConnectClient` answers `RS256` when no signing algorithm is set, and `DefaultClient` fills in empty grant and response types. Neither may happen: a document that leaves them out is treated as it is today.
- [ ] **Step 2: Run, see it fail, implement, run the package.** Every existing test passes unchanged.
- [ ] **Step 3: Commit** `[oauth]: use fosite's client type`

---

### Task 2: fosite's session and response writers

No behaviour change.

**Files:**
- Modify: `internal/oauthserver/{fosite_session,request,authorize_response}.go` and their users
- Test: `internal/oauthserver/authorize_response_test.go`, new `fosite_session_test.go`

**Interfaces:**
- Produces:

```go
// session is what a code or token stands for.
type session struct {
	*oauth2.JWTSession
	Authorizer string    // the member a group session acts for; "" otherwise
	Door       Door      // "" for a JWT bearer token
	Began      time.Time // when the person signed in
	ClientKey  string    // thumbprint of the key the client signs with; "" for a public client
	// RedirectURI is where the code went, as the client sent it. Codes only.
	RedirectURI string
}

func newSession() *session
```

  `SetSubject` also sets the `sub` claim, and the authorizer is the extra claim `authorizerClaim`. The header's `typ` stays `oauth+JWT`. `Clone` copies everything.
- Removed: `session.Scopes`, `session.ClientID` (read them from the request), the copied writers in `authorize_response.go`.

- [ ] **Step 1: Write the session's tests:** `TestSessionSubjectReachesTheToken` for a person, a group with its authorizer, and one whose subject the JWT bearer handler sets; `TestSessionClone` changes a clone's claims and expiry and finds the original unchanged.
- [ ] **Step 2: Implement the session.** Run the package: PASS.
- [ ] **Step 3: Replace the writers.** `Approve` and `Refuse` run fosite's `WriteAuthorizeResponse` and `WriteAuthorizeError` into an `httptest.ResponseRecorder` and return its `Location`. An error's location gains `iss`, in the query or the fragment as the response mode says. A request whose redirect URI can't be trusted returns `Error` and writes nothing. Give fosite a copy of the redirect URL: it changes the one it is given. `TestAuthorizeResponsesMatchFosite` compared the copies with fosite, so it goes; keep its cases that check `iss`, a redirect URI with its own query, the fragment mode and an untrusted redirect URI, as `TestAnswerLocation`.
- [ ] **Step 4: Run everything, then commit** `[oauth]: use fosite's session and response writers`

---

### Task 3: One record for codes and refresh tokens

**Files:**
- Create: `internal/oauthserver/grant.go`, `grant_test.go`
- Modify: `internal/oauthserver/{fosite_storage,oauth_server,request}.go`, `README.md`
- Test: `storage_test.go`, new `token_test.go` (over HTTP), `audience_test.go`

**Interfaces:**
- Produces:

```go
// grant is what a code or refresh token stands for.
type grant struct {
	RequestID  string    `json:"request_id,omitempty"`
	ClientID   string    `json:"client_id"`
	Door       Door      `json:"door,omitempty"`
	Subject    string    `json:"subject"`
	Authorizer string    `json:"authorizer,omitempty"`
	Scopes     string    `json:"scopes"` // granted, space-separated
	Audience   []string  `json:"audience,omitempty"` // granted
	Began      time.Time `json:"began,omitzero"`
	ClientKey  string    `json:"client_key,omitempty"`
	ExpiresAt  time.Time `json:"expires_at"`

	// Codes only.
	RedirectURI         string `json:"redirect_uri,omitempty"` // as the client sent it
	CodeChallenge       string `json:"code_challenge,omitempty"`
	CodeChallengeMethod string `json:"code_challenge_method,omitempty"`
}

func grantFrom(r fosite.Requester, kind fosite.TokenType) grant
func (g grant) request(client *client, mcpResource string) *fosite.Request
```

- Removed: `codeRecord`, `refreshRecord`, `authorizerSession`, `authorizerOf`. Pushed requests keep their own record, `pushedRequest`.
- For a record without them, `request` fills in: the door (`MCP` for a registered client, else `ATProto`), `Began` (now), the audience as today, and leaves the ID empty, since fosite then makes one, which the next record keeps. `dropRetiredScopes` stays for refresh tokens.

- [ ] **Step 1: Write the failing tests.**
  - `TestGrantRoundTrip`: a code and a refresh token, every field.
  - `TestGrantReadsOldRecords`: literal JSON of today's code and refresh records.
  - `TestOldVersionReadsGrants`: decode a grant into copies of today's two structs, kept in the test.
  - `TestRedirectURIAtTheTokenEndpoint`: the same URI works; another is `invalid_grant`, and the code still works afterwards with the right one; none works; for a loopback client, `localhost` and `127.0.0.1` as `normalizeLoopbackRedirect` treats them.
  - `TestTokenType`: `DPoP` for the atproto door; `Bearer` for a registered client, for a document client at the MCP door; still `DPoP` for a JWT bearer token, whose client (`pkg/oauthclient`) does send proofs; the same after a refresh.
  - `TestSessionKeepsWhenItBegan`: a refresh keeps `Began` from the sign-in.
- [ ] **Step 2: Implement.** fosite would refuse a token request that leaves the redirect URI out, so it isn't put back into the form fosite compares. `HandleToken` compares the session's `RedirectURI` with the request's, when it has one, between `NewAccessRequest` and `NewAccessResponse`, before the code is used up. PKCE covers what a missing one would. `HandleToken` reads the token type from the session's `Door`.
- [ ] **Step 3: Run everything, then commit** `[oauth]: store codes and refresh tokens as one record`, with the redirect URI and token types in the body.

---

### Task 4: Reuse signs the app out

**Files:**
- Modify: `internal/oauthserver/{fosite_storage,oauth_server,grant}.go`, `README.md`
- Test: `token_test.go`, `storage_test.go`

**Interfaces:**
- Keys in the server's keyval namespace: `code-used/<signature>`, `refresh-used/<signature>`, `revoked/<request ID>`.

```go
// usedGrant is left behind by a refresh token that was used.
type usedGrant struct {
	RequestID string    `json:"request_id"`
	ClientID  string    `json:"client_id"`
	At        time.Time `json:"at"`
}

// reuseGrace is how long after its first use a refresh token is only refused.
// An app that refreshes from two places at once isn't a thief.
const reuseGrace = time.Minute
```

- [ ] **Step 1: Write the failing tests,** over HTTP, with the store's clock settable.
  - `TestCodeWorksOnce`: the second exchange is `invalid_grant`, and the refresh token from the first stops working.
  - `TestTwoExchangesAtOnce`: the store's `PutIfAbsent` blocks until both have read the code: one gets tokens, the other `invalid_grant` with a 400.
  - `TestReusedRefreshTokenSignsOut`: use token 1, get token 2, wait past the grace, use token 1 again: `invalid_grant`, then token 2 is refused too. Another sign-in of the same person and client still works.
  - `TestReuseWithinAMinuteIsOnlyRefused`: as above within the grace: token 2 still works.
  - `TestTwoRefreshesAtOnce`: one success, one 4xx error, and the winner's token still refreshes.
  - `TestRefreshRecordFromBefore`: literal JSON of today's record refreshes, its successor refreshes, and reusing the first after the grace revokes the successor.
  - `TestRevokedFamilyStaysRevoked`: revoke between a refresh's read and its write: the token it returns doesn't refresh.
  - `TestStoreFailureRefuses`: a store that fails to read the used or revoked marker gives a 500 and no tokens.
- [ ] **Step 2: Implement.**
  - `InvalidateAuthorizeCodeSession` claims the code with `PutIfAbsent` for the code's whole lifetime and answers `fosite.ErrInvalidatedAuthorizeCode` when it is taken; `HandleToken` turns that into `invalid_grant`, since fosite would call it a server error. `GetAuthorizeCodeSession` returns the request with that error for a used code, which makes fosite revoke. The code's own record isn't deleted.
  - A record without a request ID takes its own signature as the ID where it is read, so two uses at once agree on it.
  - `RotateRefreshToken` reads the record, writes the marker, then takes the record with `Consume`. If it stops in between, the token still works, since a record that is there wins over a marker. A record already gone is `fosite.ErrNotFound`.
  - `GetRefreshTokenSession`: no record and a marker within the grace is `ErrNotFound`; past it, `ErrInactiveToken` with a request holding the ID and client; a record whose family is revoked is `ErrNotFound`.
  - `RevokeRefreshToken` writes the family's marker. The warning with the client ID is logged where the reuse is found, since fosite passes only the request ID here. `RevokeAccessToken` does nothing, successfully.
  - The markers of used refresh tokens and revoked families last a little longer than the configured refresh token lifetime, since a refresh in progress may still store its token.
- [ ] **Step 3: Run everything, then commit** `[oauth]: sign an app out when a code or refresh token is reused`

---

### Task 5: Client assertions work once, and a session keeps its key

**Files:**
- Create: `internal/oauthserver/client_auth.go`, `client_auth_test.go`
- Modify: `internal/oauthserver/{oauth_server,fosite_storage}.go`, `README.md`

**Interfaces:**
- Produces:

```go
// authenticateClient is fosite's client authentication, which also notes the
// key that signed the client's assertion on the client it returns, and accepts
// each assertion once.
func (o *OAuthServer) authenticateClient(ctx context.Context, r *http.Request, form url.Values) (fosite.Client, error)
```

  set as `config.ClientAuthenticationStrategy`.

- [ ] **Step 1: Write the failing tests.**
  - `TestClientAssertionWorksOnce`: sent twice at the token endpoint, and once at PAR then at the token endpoint: the second is refused with a 4xx and nothing is issued. Two clients with the same `jti` both work. An assertion that failed because of its signature doesn't use up the `jti`.
  - `TestJWTBearerAssertionWorksOnce`.
  - `TestSessionKeepsItsClientKey`: sign in with key 1; refreshing with key 2, also in the client's document, is `invalid_grant`, and afterwards key 1 still refreshes the same token; a different key under key 1's `kid` is refused; a session from before keys were recorded takes the first key it refreshes with; keys at a `jwks_uri` work the same.
- [ ] **Step 2: Implement.**
  - The key is the one of the client's published keys that verifies the assertion, from the document or through the configured JWKS fetcher, which is asked for a new copy once if none does. Only keys fosite could pick are tried, at most three of a set: those for signing, of the right type, and with the assertion's `kid` if it has one. The fetcher leaves out RSA keys over 8192 bits and private keys before go-jose decodes them, and `checkToken` refuses a token with a key in its header before anything parses it (`internal/signedtoken`, which the `Authorization` header goes through too). Its thumbprint is `jwk.Thumbprint(crypto.SHA256)`, base64url without padding.
  - `authenticateClient` calls fosite's `DefaultClientAuthenticationStrategy`, then claims the verified assertion with `PutIfAbsent` until a minute after it expires, answering `fosite.ErrJTIKnown` when it is taken. One that expires more than fosite's `GetJWTMaxDuration` (24 hours) and a minute from now, or never, is refused before that, as `invalid_client`, or as `invalid_grant` if it is a JWT bearer assertion. The key is `jti/` and the hex SHA-256 of the client ID, a newline and the `jti`, since a `jti` can be any length. `HandleToken` claims a JWT bearer assertion the same way, under its issuer, between `NewAccessRequest` and `NewAccessResponse`. fosite ignores a failed client authentication in that grant, so `HandleToken` checks a client assertion sent along itself, once the bearer assertion is verified. The `jti` methods of the store stay permissive; their comments say where the check is.
  - `HandleToken` compares the session's `ClientKey` with the client's after `NewAccessRequest`, which has used nothing up yet, except for the JWT bearer grant. An empty one is set.
- [ ] **Step 3: Run everything, then commit** `[oauth]: accept a client assertion once and tie sessions to its key`

---

## After the last task

- [ ] `go test ./... -coverprofile=coverage.out && go-test-coverage --config .testcoverage.yml --profile coverage.out`, then remove `coverage.out`
- [ ] `(cd cmd/pear && go test ./...)`, `moon run root:lint-check root:format-check`
- [ ] The full e2e suite

## For stage 5

A client retries with the same assertion when it is asked for a DPoP nonce. The proof must therefore be checked before the client is authenticated.
