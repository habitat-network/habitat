# OAuth Refactor Stage 0: Fixes Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Close the OAuth spec gaps that don't need the refactor, and make `/mcp` accept only tokens meant for it, including atproto tokens that carry an MCP scope.

**Architecture:** Small changes inside today's packages. Tokens gain an audience: the MCP door grants the resource asked for, and an MCP scope at the atproto door grants `/mcp`. The MCP server, which knows its own URL, compares the two. It logs what it would refuse first and refuses in a later PR.

**Tech Stack:** Go 1.26, `github.com/ory/fosite` v0.49, indigo `atproto/auth/oauth`, `modelcontextprotocol/go-sdk` v1.9, keyval; React + Inertia in `typescript/apps/pear-pages`; vitest.

**Spec:** `docs/superpowers/specs/2026-12-25-oauth-refactor-design.md` ("MCP access", "Spec gaps" stage 0 rows)

## Before starting

[PR 1886](https://github.com/habitat-network/habitat/pull/1886) is on `main` (`e5a1ecc2`). The names in this plan were checked against that commit, and the packages it touches pass their tests there.

Each task is one PR, in this order. Tasks 1, 2, 3, 4 and 7 don't depend on the others, except that 3 follows 2. **Task 9 waits** for the conditions it lists.

## Global Constraints

- Original `github.com/ory/fosite` only. Never add `authelia.com/provider/oauth2`.
- Access tokens last `15 * time.Minute`. Refresh tokens and codes keep their lifetimes.
- Existing refresh tokens keep working: new fields on `requestRecord` and `refreshRecord` are optional JSON.
- The MCP scopes are `mcp`, and anything starting `mcp_tool:`, `mcp_res:` or `mcp_prompt:`.
- The MCP base audience is `<origin>/mcp`; an org's is `<origin>/mcp/<org DID>`, never a handle.
- Client metadata is cached 5 minutes. Fetching it follows no redirects.
- Follow `.claude/rules/go-conventions.md` and `go-tests.md`: `require`, fakes not mocks, no `time.Sleep`, no values in contexts.
- Never skip or weaken a test. Fixtures may be corrected where a task says so.
- If a command rewrites `go.work.sum` or module files a task doesn't mention, `git checkout --` them.
- Before each PR: `go test ./...`, `moon run root:lint-check`, `moon run root:format-check`, and `pnpm --filter pear-pages test` when pear-pages changed. Run `moon run e2e:test -- tests/groups.spec.ts` once after the last task before Task 9, and again after Task 9.

## Review Focus

1. **An MCP client that signed in before audiences existed.** Its next refresh must give a token `/mcp` accepts, with no new sign-in. Task 6, `TestRefreshGrantsMCPAudienceToOldSessions`.
2. **An MCP client connected by the organization's handle.** The token's audience holds the DID, so both URLs must work. Task 8, `TestMCPAdmission`.
3. **A client that just added a scope to its metadata.** It is refused for up to 5 minutes and then works without a restart. Task 2, `TestResolverCachesMetadata`.
4. **An app signed in to a group with an MCP scope.** The scope must survive narrowing to the member's roles. Task 5, `TestStoreAuthorizeGroupScopesKeepsMCP`.
5. **A native MCP client whose redirect has no host**, such as `com.example.app:/cb`. The page names the scheme rather than showing a blank. Task 4, `TestRedirectTarget`.

---

### Task 1: Shorter access tokens, no debug messages to clients

**Files:**
- Modify: `internal/oauthserver/oauth_server.go` (`NewOAuthServer`'s `fosite.Config`)
- Test: `internal/oauthserver/mcp_test.go`

**Interfaces:**
- Produces: `const accessTokenLifetime = 15 * time.Minute`

- [ ] **Step 1: Write the failing assertions**

In `TestMCPOAuthFullFlow`, after `require.Equal(t, "Bearer", tok["token_type"])`:

```go
require.EqualValues(t, 900, tok["expires_in"])
```

And a new test, using the existing helpers:

```go
func TestTokenErrorsHoldNoDebugText(t *testing.T) {
	ts := setupMCPTest(t)
	clientID := ts.register(t)
	status, body := ts.token(t, url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {"unknown.token"}, "client_id": {clientID},
	})
	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, "invalid_grant", body["error"])
	require.NotContains(t, body["error_description"], "keyval")
	require.NotContains(t, body, "error_debug")
}
```

- [ ] **Step 2: Run** `go test ./internal/oauthserver/ -run 'TestMCPOAuthFullFlow|TestTokenErrors'`. Expected: FAIL, with `3599` or `3600` for `expires_in`. If `TestTokenErrors` already passes, print the body once and assert the absence of the debug text it shows.
- [ ] **Step 3: Implement.** Set `AccessTokenLifespan: accessTokenLifetime` and remove `SendDebugMessagesToClients`. `logError` already logs the debug text.
- [ ] **Step 4: Run** `go test ./internal/oauthserver/ ./pkg/oauthclient/`. Expected: PASS.
- [ ] **Step 5: Commit** `[oauth]: expire access tokens after 15 minutes and keep debug text out of errors`

### Task 2: Fetch client metadata safely, and cache it

**Files:**
- Create: `internal/httpx/document.go`, `internal/httpx/document_test.go`
- Modify: `internal/clientmetadata/resolver.go`, `internal/oauthserver/credential_scopes.go` (beside the other options), `internal/pear/services/services.go`, `go.mod` (`go-retryablehttp` becomes direct)
- Test: `internal/clientmetadata/resolver_test.go`, `internal/oauthserver/oauth_server_test.go`

**Interfaces:**
- Produces:
  - `func NewDocumentClient(base *http.Client) *http.Client` in `httpx`: `base`'s transport, a 10-second timeout, redirects returned rather than followed, and a response body that errors past 256 KiB.
  - `var ErrClientIDMismatch = errors.New("client metadata names a different client_id")` in `clientmetadata`
  - `func WithOutboundClient(c *http.Client) Option` in `oauthserver`

- [ ] **Step 1: Write the failing tests**

`TestDocumentClient` in `httpx`: a 302 comes back as status 302 with the target never requested; a body of `256<<10` bytes reads whole; one more byte makes `io.ReadAll` return an error.

In `resolver_test.go`:

```go
func TestResolverRefusesAnotherClientsMetadata(t *testing.T) // document's client_id differs: ErrorIs ErrClientIDMismatch
func TestResolverFollowsNoRedirect(t *testing.T)             // 302 to a valid document: error, target not requested
func TestResolverCachesMetadata(t *testing.T)
```

`TestResolverCachesMetadata` runs under `synctest.Test` with an in-memory `http.RoundTripper` passed through `WithClient`. It counts fetches: two calls make 1; after `time.Sleep(5*time.Minute + time.Second)` in the bubble a third makes 2 and returns the changed scope. A failed fetch followed by a good one makes 2, so errors aren't cached.

In `oauth_server_test.go`, `TestJWKSFetchedWithOutboundClient`: build the server with `WithOutboundClient` of a client whose transport records URLs and serves a JWKS, call `o.config.GetJWKSFetcherStrategy(ctx).Resolve(ctx, "https://client.example/jwks.json", true)`, and require that the recorder saw that URL.

- [ ] **Step 2: Run** `go test ./internal/httpx/ ./internal/clientmetadata/ ./internal/oauthserver/ -run 'Document|Resolver|JWKSFetched'`. Expected: FAIL to compile.
- [ ] **Step 3: Implement**
  - `Resolver` passes its client through `NewDocumentClient`, for metadata and `jwks_uri` alike. It compares `client_id` after decoding. Localhost clients are still made up locally and never cached.
  - Cache with `expirable.NewLRU[string, *oauth.ClientMetadata](1000, nil, 5*time.Minute)` from `golang-lru/v2`, already a dependency. Its cleanup goroutine never ends, which `synctest` reports as a deadlock; if so, use the plain `lru.New` with a stored expiry checked on read. Callers must not modify what they get; say so in the doc comment.
  - `WithOutboundClient` replaces `o.storage.clientMeta` and sets `o.config.JWKSFetcherStrategy` to `fosite.NewDefaultJWKSFetcherStrategy(fosite.JWKSFetcherWithHTTPClient(rc))`. `rc` is a `retryablehttp` client with `HTTPClient: httpx.NewDocumentClient(c)`, `RetryMax: 1` and `Logger: nil`.
  - In `services.go`, pass `oauthserver.WithOutboundClient(outbound)`, and build `s.ClientMetadata` with `clientmetadata.WithClient(outbound)`.
- [ ] **Step 4: Run** the Step 2 command, then `go test ./internal/... ./pkg/...`. Expected: PASS. A test whose client changes its metadata mid-test needs a new client ID.
- [ ] **Step 5: Commit** `[oauth]: fetch client metadata from public addresses only, and cache it`

### Task 3: Check atproto clients' metadata

New requests only. A session that already exists must not end because its app's document has a fault.

**Files:**
- Modify: `internal/oauthserver/oauth_server.go` (`HandlePAR`, `retrieveAuthorizeRequest`), `internal/oauthserver/browser.go` (message)
- Test: `internal/oauthserver/browser_test.go`; fixtures there and in `credential_consent_test.go`, `group_create_test.go`, `login_hint_cookie_test.go`, `oauth_server_test.go`

**Interfaces:**
- Produces: `func checkClientMetadata(c fosite.Client) error`: `(*client).Validate(c.GetID())` for a metadata client, nil for a registered one.

- [ ] **Step 1: Correct the fixtures.** Every `oauth.ClientMetadata` literal in `browser`, `group_create`, `login_hint_cookie` and `oauth_server_test.go` gets `TokenEndpointAuthMethod: "none"` and `DPoPBoundAccessTokens: true`, and `Scope: "atproto"` where it has none. `TestPersonalSessionTokenCarriesNoCredentialScope` requests `atproto credential:openai.com`. Tried already: with these and the check in place, the package passes. Run `go test ./internal/oauthserver/`. Expected: PASS before any product change.
- [ ] **Step 2: Write the failing test** `TestInvalidClientMetadataRefused`. Its client serves `DPoPBoundAccessTokens: false`.
  - `POST /oauth/par` answers 401 with `"error": "invalid_client"`.
  - `GET /oauth/authorize?response_type=code…` answers 400 with the Error page showing `msgClientInvalid`, and never redirects to the client.
  - A refresh token issued while the document was valid still refreshes after it turns invalid. Use a new server with the same database and keyval, so the cached copy isn't what passes.
- [ ] **Step 3: Run** `go test ./internal/oauthserver/ -run TestInvalidClientMetadata`. Expected: FAIL.
- [ ] **Step 4: Implement.** Check just before `checkCredentialScopes` in both places. PAR answers `fosite.ErrInvalidClient.WithHint(err.Error())`. The browser gets `web.Abortf(http.StatusBadRequest, msgClientInvalid)`, with the reason logged. The message is `"This app isn't set up correctly, so you can't sign in to it. Contact the app's developer."`
- [ ] **Step 5: Run** `go test ./internal/oauthserver/ ./pkg/oauthclient/`. Expected: PASS.
- [ ] **Step 6: Commit** `[oauth]: refuse sign-ins from clients with invalid metadata`

### Task 4: Show where an MCP client's answer goes

Anyone can register an MCP client under any name, so the redirect target is the one thing a person can check. The handle page always shows, and consent shows only when scopes are requested, so both name it.

**Files:**
- Create: `typescript/apps/pear-pages/src/components/RedirectNote.tsx`
- Modify: `internal/oauthserver/browser.go` (`mcpPage`, `consentPage`), `typescript/apps/pear-pages/src/pages/login/{mcp,consent}.tsx`
- Test: `internal/oauthserver/mcp_test.go`, `typescript/apps/pear-pages/src/pages/login/{mcp,consent}.test.tsx`

**Interfaces:**
- Produces: `func redirectTarget(requester fosite.AuthorizeRequester) string`; the page prop `redirectTarget: string`, `""` for a client with a metadata document; `<RedirectNote target={string} />`

- [ ] **Step 1: Write the failing tests**

`TestRedirectTarget`, a table: `https://claude.ai/api/cb` gives `claude.ai`; `http://127.0.0.1:9/callback` gives `127.0.0.1`; `cursor://anysphere.mcp/cb` gives `cursor://anysphere.mcp`; `com.example.app:/cb` gives `com.example.app:`; a metadata client gives `""`. `TestMCPPagesNameTheRedirect` requests scope `mcp` and requires the prop to be `127.0.0.1` on both pages.

In each page's vitest file:

| `redirectTarget` | Shown |
| --- | --- |
| `claude.ai` | `You'll be sent to claude.ai when you finish.` |
| `127.0.0.1`, `localhost`, `::1` | `You'll be sent to an app on this computer when you finish.` |
| `cursor://anysphere.mcp` | `You'll be sent to cursor://anysphere.mcp when you finish.` |
| `""` or absent | no such line |

- [ ] **Step 2: Run** `go test ./internal/oauthserver/ -run 'RedirectTarget|NameTheRedirect'` and `pnpm --filter pear-pages test`. Expected: FAIL.
- [ ] **Step 3: Implement.** Host only for `http` and `https`; scheme and host for other schemes. `RedirectNote` is a `text-sm text-muted-foreground` paragraph above the submit button.
- [ ] **Step 4: Run** both again. Expected: PASS. Look at both pages in a browser once.
- [ ] **Step 5: Commit** `[oauth]: say where an MCP client sends you after signing in`

### Task 5: Give the MCP scopes a meaning

**Files:**
- Create: `internal/scope/mcp.go`, `internal/scope/mcp_test.go`
- Modify: `internal/scope/describe.go`, `internal/atgrp/access.go` (`AuthorizeGroupScopes`), `internal/oauthserver/mcp.go` (drop `scopeMCP`), `typescript/apps/pear-pages/src/components/{scopes.ts,ScopeAccordion.tsx}`
- Test: `internal/scope/describe_test.go`, `internal/atgrp/store_test.go`, `typescript/apps/pear-pages/src/components/scopes.test.ts`

**Interfaces:**
- Produces: `const MCP = "mcp"`; `func IsMCP(raw string) bool`; `func HasMCP(scopes []string) bool`, all in `scope`

- [ ] **Step 1: Write the failing tests**

`TestIsMCP`: true for `mcp`, `mcp_tool:github`, `mcp_res:x`, `mcp_prompt:x`; false for `""`, `atproto`, `mcpx`, `mcp:`, `mcp_tool`.

In `TestScopeDescribe`, add `"mcp"` to the input and require `Resource == "mcp"`.

```go
func TestStoreAuthorizeGroupScopesKeepsMCP(t *testing.T) {
	s, _ := testGroupStore(t)
	admit(t, s, member)
	got, err := s.AuthorizeGroupScopes(t.Context(), testGroup, member, []string{"atproto", "mcp"})
	require.NoError(t, err)
	require.Equal(t, []string{"atproto", "mcp"}, got)
	got, err = s.AuthorizeGroupScopes(t.Context(), testGroup, "did:plc:stranger", []string{"mcp"})
	require.NoError(t, err)
	require.Empty(t, got)
}
```

In `scopes.test.ts`, `sectionsFor([{ scope: "mcp", resource: "mcp" }])` gives one section: `kind: "mcp"`, title `Tools`, detail `Search your organization's data and use its connected tools.`

- [ ] **Step 2: Run** `go test ./internal/scope/ ./internal/atgrp/` and `pnpm --filter pear-pages test`. Expected: FAIL.
- [ ] **Step 3: Implement.** `AuthorizeGroupScopes` puts `atproto` first, then the MCP scopes requested, then the narrowed ones. The accordion's `mcp` icon is lucide's `Wrench`.
- [ ] **Step 4: Run** Step 2 again plus `go test ./internal/oauthserver/ ./internal/pear/...`. Expected: PASS.
- [ ] **Step 5: Commit** `[oauth]: let a group session hold an MCP scope, and explain it at consent`

### Task 6: Put an audience in MCP tokens

Tried already on fosite v0.49: an audience granted when the code is issued is in the first token and in the refreshed one, given the storage and strategy changes below.

**Files:**
- Create: `internal/oauthserver/audience.go`, `internal/oauthserver/audience_test.go`
- Modify: `internal/oauthserver/fosite_storage.go`, `oauth_server.go` (`NewOAuthServer`, `finishAuthorize`), `mcp.go` (`mcpAuthorize`)

**Interfaces:**
- Consumes: `scope.HasMCP` from Task 5
- Produces:
  - `func (o *OAuthServer) TokenAudience(token string) []string`: the `aud` of a token `VerifyToken` accepted, nil if it can't be read
  - `func (o *OAuthServer) canonicalResource(ctx context.Context, resource string) (string, bool)`, replacing `isMCPResource`
  - `func grantedAudience(client fosite.Client, requested, scopes []string, base string) []string`

- [ ] **Step 1: Write the failing tests**

`TestCanonicalResource` with origin `https://habitat.example`: `…/mcp` and `…/mcp/` give `…/mcp`; `…/mcp/did:plc:org` is unchanged; `…/mcp/org.example.com` gives `…/mcp/did:plc:org`; `…/mcp/unknown.example.com`, `…/mcpx`, `…/mcp/a/b` and `https://other.example/mcp` are refused.

`TestGrantedAudience`: a registered client gets what it requested, or the base when it named nothing; a metadata client gets the base with scopes `atproto mcp` and nothing with `atproto`, whatever it requested.

`TestTokenAudience`, over HTTP: the MCP flow with `resource` naming an org has that org's audience in the first token and the refreshed one; an atproto sign-in with scope `atproto mcp` has `…/mcp`; one with `atproto` has none. Signing in as a group with `atproto mcp` (fixture `fakeGroups{held: …}`) also has `…/mcp`, which is Brain's case for a group.

`TestRefreshGrantsMCPAudienceToOldSessions`: put a `refreshRecord` with no audience straight into keyval, as today's code writes it. Refreshing gives `…/mcp` for a registered client and for scopes `atproto mcp`, and no audience for `atproto`.

- [ ] **Step 2: Run** `go test ./internal/oauthserver/ -run 'Resource|Audience'`. Expected: FAIL to compile.
- [ ] **Step 3: Implement**
  - `requestRecord` and `refreshRecord` get ``Audience []string `json:"audience,omitempty"` ``. As with `Scopes`, a pushed request stores the audience requested and a code the one granted. Restore both `RequestedAudience` and `GrantedAudience`.
  - `mcpAuthorize` canonicalises `resource`, keeps today's error for a bad one, and calls `ar.SetRequestedAudience`.
  - `finishAuthorize` calls `requester.GrantAudience` for each value `grantedAudience` returns.
  - `GetRefreshTokenSession` uses `grantedAudience` when the record has none. The store gets a `mcpResource string` field that `NewOAuthServer` sets.
  - `AudienceMatchingStrategy` accepts `<origin>/mcp` and anything under it, and refuses the rest. Without it fosite refuses every refresh that has an audience.
  - Leave the JWT bearer grant alone: its audience is what the service signed in its assertion, so a service reaches `/mcp` only by naming it there.
  - `TokenAudience` parses the payload itself. fosite reads a JSON list back as no audience. `jwt.Claims` in `go-jose/v3/jwt`, already imported, handles both forms.
- [ ] **Step 4: Run** `go test ./internal/oauthserver/ ./pkg/oauthclient/`. Expected: PASS.
- [ ] **Step 5: Commit** `[oauth]: say in the token when it is meant for the MCP server`

### Task 7: Brain asks for the MCP scope

**Files:**
- Modify: `typescript/apps/brain/src/server/oauth.ts` (`OAUTH_SCOPE`)
- Test: Create `typescript/apps/brain/test/oauth.test.ts`

- [ ] **Step 1: Write the failing test:** `clientMetadata("https://brain.example").scope.split(" ")` contains `"mcp"`.
- [ ] **Step 2: Run** `pnpm --filter brain test`. Expected: FAIL.
- [ ] **Step 3: Implement.** Add `"mcp"` after `"atproto"`, with a comment that pear's `/mcp` endpoint requires it.
- [ ] **Step 4: Run** it again. Expected: PASS. Then sign in to Brain locally, check consent shows the Tools row, and call a tool.
- [ ] **Step 5: Commit** `[brain]: request the MCP scope`

People already signed in keep a session without the scope until they sign in again. For up to 5 minutes after the deploy, sign-in can fail with `invalid_scope` while pear holds Brain's old metadata.

### Task 8: Check the audience at `/mcp`, and log

**Files:**
- Create: `internal/mcpserver/admission.go`, `internal/mcpserver/admission_test.go`
- Modify: `internal/mcpserver/mcpserver.go` (`TokenVerifier`, `verifyToken`), and its fakes in `internal/mcpserver/mcpserver_test.go` and `integration/mcp-evals/ragbench/pearmcp/pearmcp.go`

**Interfaces:**
- Consumes: `(*oauthserver.OAuthServer).TokenAudience(token string) []string` from Task 6
- Produces:
  - `TokenVerifier` gains `TokenAudience(token string) []string`
  - `var errNoMCPAudience, errOtherOrg error`
  - `func (a admission) check(ctx context.Context, audience []string, org syntax.AtIdentifier) error`, where `admission` holds the base URL (`origin + Path`) and the identity directory

- [ ] **Step 1: Write the failing tests**

`TestMCPAdmission`, a table at the endpoint for `testOrg`, by DID and by `testOrgHandle`:

| Audience | By DID | By handle |
| --- | --- | --- |
| base | nil | nil |
| base + `/did:plc:org` | nil | nil |
| base + `/did:plc:other` | `errOtherOrg` | `errOtherOrg` |
| `https://other.example/mcp` | `errNoMCPAudience` | `errNoMCPAudience` |
| none | `errNoMCPAudience` | `errNoMCPAudience` |

Also require that the directory is asked nothing when the audience is the base or absent. `TestMCPServerLogsButAdmits`: a token with no audience still gets through.

- [ ] **Step 2: Run** `go test ./internal/mcpserver/`. Expected: FAIL to compile.
- [ ] **Step 3: Implement.** `verifyToken` runs the check after the token verifies. On an error it logs a warning, `"mcp: token would be refused"`, with `reason` and `org` but no token or DID, and adds 1 to the counter `mcp.admission.refused` with attribute `reason` (`no_scope` or `other_org`). Fakes return the base audience.
- [ ] **Step 4: Run** `go test ./internal/mcpserver/ ./internal/pear/...`, then `go build ./...` in `integration/mcp-evals`. Expected: PASS.
- [ ] **Step 5: Commit** `[mcp]: log tokens that weren't issued for the MCP server`

### Task 9: Refuse them

**Wait until all of these are true:** Tasks 6 to 8 have been in production for over an hour, so every older access token has expired; Brain's change is deployed; and `mcp.admission.refused` has settled at a level the team accepts. What remains is mostly Brain sessions from before Task 7, whose people will have to sign in again.

**Reading the counter:** it counts requests, not tokens or people. `reason="no_scope"` is complete. `other_org` can be low: production may slow or drop work done after a response, and at most 8 handles are looked up at once, cached ones included. Read it beside the "token couldn't be checked" warnings, or fix the cap first if they are common.

**Decide first:** what a request gets when the org's handle in its URL can't be resolved. Today it is logged and admitted.

**Files:**
- Modify: `internal/mcpserver/mcpserver.go`, `internal/mcpserver/admission.go` (the check moves from the background into the request, so `admission` takes the plain directory without the cap)
- Test: `internal/mcpserver/mcpserver_test.go`

- [ ] **Step 1: Replace `TestMCPServerLogsButAdmits` with the failing** `TestMCPServerRefusesOtherTokens`:
  - No audience: 403, and `WWW-Authenticate` contains `error="insufficient_scope"` and `scope="mcp"`.
  - Another org's audience: 401, `error="invalid_token"`, and this org's `resource_metadata` URL.
  - The base audience: neither 401 nor 403.
- [ ] **Step 2: Run** `go test ./internal/mcpserver/ -run TestMCPServerRefuses`. Expected: FAIL.
- [ ] **Step 3: Implement.** Set `Scopes: []string{scope.MCP}` in `RequireBearerTokenOptions`. Return `TokenInfo.Scopes` of `[]string{scope.MCP}` when admitted and none for `errNoMCPAudience`, which the SDK turns into the 403. Wrap `errOtherOrg` in `auth.ErrInvalidToken`. Keep the counter.
- [ ] **Step 4: Run** `go test ./internal/mcpserver/ ./internal/oauthserver/`. Expected: PASS. Then connect one MCP client and Brain to a local pear and call a tool from each.
- [ ] **Step 5: Commit** `[mcp]: accept only tokens issued for the MCP server or holding an MCP scope`

The 401 now names `mcp`, so MCP clients that asked for no scopes will ask for it. An approved JWT bearer service can hold the audience without an MCP scope, so compare audiences only.

[PR 1816](https://github.com/habitat-network/habitat/pull/1816) refuses a person's own atproto session at `/mcp`. It has to drop that rule, and can use `scope.IsMCP`, before it merges.
