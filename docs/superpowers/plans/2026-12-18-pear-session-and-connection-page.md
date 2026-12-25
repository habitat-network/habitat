# Pear Session and Connection Page Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Give pear a signed-in browser session, and two pages on it (connect an account, enter an org's own OAuth client) that apps link to with hints in the URL.

> **Changed after implementation:** who is signed in is a list in the session
> payload (`accounts.go`), not the `browser_accounts` table that Tasks 2 and 3
> describe. There is no migration. The spec has the current design.

**Architecture:** Three kinds of state are kept apart. The kernel session's payload holds one value, a stable `BrowserID`. Signed-in people (up to 5 per browser) are rows in a new `browser_accounts` table keyed by browser ID and DID, written (with session-ID regeneration) wherever a login provider exchange succeeds. Flow records stay in keyval and are stamped with the browser ID instead of the session ID, so they survive regeneration. Nobody signed in is "current": each page picks who it acts as from the link's `login_hint`, which can only select among people already signed in. The two pages are new Inertia routes on `OAuthServer.BrowserRoutes`; the vendor callback `/oauth/credential-callback` serves both consent and the page. Nothing in a link is trusted: every hint is re-checked against the session, live membership, role policy and the app-access record.

**Tech Stack:** Go 1.26, `go.laravel.com` v0.4.0 (`web`, `session`, `inertia`, `routing`, `webtest`), keyval, `internal/credentials`, `internal/atgrp`, GORM with Atlas migrations (`moon run pear:migration-diff`); React + Inertia in `typescript/apps/pear-pages`; `typescript/internal`; vitest.

**Spec:** `docs/superpowers/specs/2026-12-18-pear-session-and-connection-page-design.md`

## Global Constraints

- Nothing in a link is trusted: not who the member is, which org they act for, or where to send them afterwards.
- No secret (API key, token, client secret) appears in any response body, flash value, log line, or redirect URL. Use `redact` for messages built from provider errors.
- Session lifetimes: idle `30 * time.Minute` (unchanged), absolute at each person's own `browserAccount.ExpiresAt`, `12 * time.Hour` after they signed in. Reaching it ends only that person's sign-in.
- At most `maxSignedIn = 5` people per browser, one row per (browser, DID). Adding a sixth removes the row with the oldest `AuthenticatedAt`.
- Signing in always calls `r.Session().Regenerate()`. Signing everyone out (or the last person) always deletes the browser's rows and calls `r.Session().Invalidate()`; signing out one of several only deletes their row.
- `browserAccount.DID` is a person, never a group.
- The session payload holds exactly one thing of pear's: `browser` (a `BrowserID`). Who is signed in lives in the `browser_accounts` table; flow records live in keyval. Never put either in the session, which is saved whole with no locking.
- The `BrowserID` never appears in a response, a URL or a log line.
- `login_hint` never signs anyone in. It selects among the list, or sends the browser to sign-in.
- A page's forms post to the URL the page was shown at, `login_hint` included; the submit acts as that person and is refused (redirect to sign-in, nothing changed) if they are no longer in the list.
- A `return` path is valid only if it starts with `/`, its second character is neither `/` nor `\`, and it parses as a URL with no scheme and no host. Anything else becomes `/`.
- A bad `return_to` is never an error and never followed.
- Error pages for a non-member and for an unknown org are byte-identical in message: `msgNoSuchOrg = "We couldn't find that organization, or you are not a member of it."`
- Return codes on `return_to`: `cancelled`, `denied`, `expired`, `failed`. Success adds `connection=<id>` and `provider=<id>`. No message text.
- Every page the kernel serves sends `Content-Security-Policy: frame-ancestors 'none'` and `Referrer-Policy: same-origin`.
- Every GET changes nothing. Every check on GET runs again on POST.
- Go conventions in `.claude/rules/go-conventions.md`: typedefs over raw strings, `errors.New` sentinels, no `context.WithValue`, no type assertions, handle or return errors.
- Go tests use the package's existing `webtest` browser (`testBrowser`, `newBrowserFixture` in `internal/oauthserver/browser_test.go`) and fakes (`fakeGroups`, `fakeCredentials`). Never skip or disable a test.
- After `moon` commands, revert `go.mod`, `go.sum`, `go.work.sum`, `cmd/pear/go.mod`, `cmd/pear/go.sum` with `git checkout --` if they changed.
- Each phase ships on its own: after its last task `go test ./...`, `moon run root:lint-check`, `moon run root:format-check` and the touched TS projects' `test` pass.

## Review Focus

1. **A tab open on consent when another tab signs in.** The first tab's next POST still works from a browser that sends `Sec-Fetch-Site: same-origin`, for which the kernel skips the CSRF token; without it the POST gets a 403 with `X-Csrf-Error: token-mismatch` once, then works after reload. Its flow records are still readable. Test in Task 2 (`TestFlowSurvivesSignInInSecondTab`).
2. **`login_hint` that is a handle or email, not a DID.** `pickAccount` must resolve it with `resolveLoginHint` before comparing; an unresolvable hint counts as no hint, not an error. Test in Task 3 (`TestPickAccount`).
3. **`return_to` with the right origin but userinfo, a fragment, or existing `connection`/`error` query keys.** Userinfo is refused (dropped); the fragment is kept; pear's keys replace any the app sent. Test in Task 5 (`TestValidReturn`).
4. **Double submit of the connect form.** The second POST of a form provider hits `ErrNameTaken` on the same name and must show the page again with that message, not a 500. Test in Task 7 (`TestConnectPageFormNameTaken`).
5. **Vendor callback after the 10-minute flow TTL.** The flow record is gone, so there is no validated `return_to`: show the kernel error page with `msgRequestExpired`, connect nothing. Test in Task 8 (`TestConnectPageCallbackAfterFlowExpired`).

---

## File Structure

| File | Responsibility |
| --- | --- |
| `internal/oauthserver/session.go` (new) | `BrowserID`, `browserOf`, `signIn`, `accounts`, `pickAccount`, `safeReturn`, standalone sign-in, chooser and sign-out handlers |
| `internal/oauthserver/browser_accounts.go` (new) | the `browserAccount` model and its queries |
| `cmd/pear/migrations/{sqlite,postgres}/*_browser_accounts.sql` (generated) | the table |
| `internal/oauthserver/flows.go` | `loginHop.Return`, `credentialFlow.Page` |
| `internal/oauthserver/return_to.go` (new) | `validReturn`, `finishURL` |
| `internal/oauthserver/connection_page.go` (new) | connect page GET/POST, shared checks, finishing |
| `internal/oauthserver/client_page.go` (new) | client page GET/POST |
| `internal/oauthserver/credential_connect.go` | callback dispatches on `credentialFlow.Page` |
| `internal/webui/webui.go` | security-headers middleware, cookie name |
| `internal/credentials/provider.go`, `helpers/oauth2.go`, `providers/slack`, `providers/google` | `ClientForm` |
| `internal/atgrp/login.go` | `HasAppAccess` |
| `typescript/apps/pear-pages/src/pages/session/{sign-in,choose}.tsx`, `pages/connections/{connect,done,client}.tsx` (new) | the pages |
| `typescript/internal/src/connectionPage.ts` (new) | link helper for apps |
| `typescript/apps/app/src/routes/_member/g.$org/mcp.$serverId.tsx` | link to the page for provider servers |

---

# Phase 1 — The session

### Task 1: A stable browser ID, and flow records stamped with it

**Files:**
- Create: `internal/oauthserver/session.go`
- Modify: every `r.Session().ID()` in `internal/oauthserver/{browser,oauth_server,credential_connect,mcp,group_create}.go` (15 sites; `grep -n "Session().ID()"`), `flows.go`
- Test: `internal/oauthserver/session_test.go`

**Interfaces:**
- Produces:
```go
// BrowserID names one browser's session for as long as it lasts. Unlike the
// cookie's token it does not change when someone signs in.
type BrowserID string

const browserKey = "browser"

// browserOf returns the session's browser ID, creating it on first use.
func browserOf(r *web.Request) (BrowserID, error)
```
- `browserOf` creates the ID with `randomToken(32)` (exists in `mcp.go`) and `Put`s it under `browserKey`.
- `flowRecord.Browser`, and the `browser` parameter of `putFlow`, `getFlow` and every `flowStore` method, become `BrowserID`.
- Each handler gets the ID once at its top: `browser, err := browserOf(r)`, answering `web.Abortf(http.StatusInternalServerError, "failed to start session: %w", err)` on error.

- [ ] **Step 1: Write the failing tests** in `session_test.go`

```go
// A flow started before the session ID changes still belongs to the browser.
func TestBrowserIDSurvivesRegenerate(t *testing.T) // handler A: id1 := browserOf(r); r.Session().Regenerate()
                                                    // handler B: browserOf(r) == id1, and the session cookie changed
func TestBrowserIDDiffersPerBrowser(t *testing.T)   // two webtest clients get different IDs
func TestBrowserIDGoneAfterInvalidate(t *testing.T) // after r.Session().Invalidate(), browserOf(r) != id1
func TestBrowserIDNotInResponse(t *testing.T)       // the ID appears in no body or header of the exchange
```

Use a tiny `webui.New` with two test routes, as `internal/webui/webui_test.go` builds one.

- [ ] **Step 2: Run** `go test ./internal/oauthserver -run TestBrowserID` — FAIL, `browserOf` undefined.
- [ ] **Step 3: Implement** `BrowserID` and `browserOf`, and replace all 15 `r.Session().ID()` call sites. Update the `flowStore` doc comment: records carry the browser ID, not the session ID.
- [ ] **Step 4: Run** `go test ./internal/oauthserver` — PASS (the whole package: every existing flow test now goes through the browser ID).
- [ ] **Step 5: Commit** `Stamp sign-in flow records with a stable browser ID`

### Task 2: Signed-in accounts, written at every completed sign-in, 12 hours each

**Files:**
- Create: `internal/oauthserver/browser_accounts.go`, `browser_accounts_test.go`
- Modify: `internal/oauthserver/session.go`, `oauth_server.go` (`callback`, `NewOAuthServer`), `group_create.go` (`completeGroupCreate`), `metrics.go`, the package's `Models()`
- Generate: `moon run pear:migration-diff -- browser_accounts` (needs Docker for the Postgres replay)
- Test: `internal/oauthserver/session_test.go`

**Interfaces:**
- Produces, in `browser_accounts.go` (queries on the package's existing `store`, which holds the `*gorm.DB`):
```go
// browserAccount is one person signed in to one browser.
type browserAccount struct {
	Browser         BrowserID  `gorm:"column:browser_id;primaryKey"`
	DID             syntax.DID `gorm:"column:did;primaryKey;index"`
	AuthenticatedAt time.Time
	ExpiresAt       time.Time `gorm:"index"`
}
func (browserAccount) TableName() string { return "browser_accounts" }

const signedInLifetime = 12 * time.Hour
const maxSignedIn = 5

// putAccount signs did in to browser at now, or renews them, in one
// transaction: upsert the row, delete every expired row (any browser),
// then delete this browser's oldest rows beyond maxSignedIn.
func (s *store) putAccount(ctx context.Context, browser BrowserID, did syntax.DID, now time.Time) error
// listAccounts returns browser's unexpired rows, newest AuthenticatedAt first.
func (s *store) listAccounts(ctx context.Context, browser BrowserID, now time.Time) ([]browserAccount, error)
// deleteAccount signs did out of browser; did "" signs everyone out.
// It returns how many rows it removed.
func (s *store) deleteAccount(ctx context.Context, browser BrowserID, did syntax.DID) (int64, error)
```
- Produces, in `session.go`:
```go
// signIn records that did proved who they are in this browser and
// regenerates the session ID.
func (o *OAuthServer) signIn(r *web.Request, did syntax.DID) error
// accounts returns who is signed in to this browser, newest first.
func (o *OAuthServer) accounts(r *web.Request) ([]browserAccount, error)
// isSignedIn reports whether did is one of accounts.
func (o *OAuthServer) isSignedIn(r *web.Request, did syntax.DID) (bool, error)
```
- A failed `signIn` at a call site aborts with `web.Abortf(http.StatusInternalServerError, "failed to save sign-in: %w", err)`: a person is never treated as signed in when the row was not written.
- `OAuthServer` gains `now func() time.Time`, set to `time.Now` in `NewOAuthServer`; tests in the package overwrite the field.
- `metrics` gains `sessionSignIn(ctx)` and `sessionSignOut(ctx)` counters, named beside the existing ones.

**Where `signIn` is called** (the person who authenticated, never the group):
- `callback`, after `o.loginRouter.Exchange` succeeds: `o.signIn(r, signingIn)` — covers plain sign-in, the group path (`signingIn` is `hop.GroupAuthorizer`), MCP sign-in and requests with no scopes.
- `completeGroupCreate`, after its own successful exchange: `o.signIn(r, hop.GroupAuthorizer)`.

- [ ] **Step 1: Write the failing tests**

```go
// browser_accounts_test.go, against the package's test database:
func TestPutAccountUpsertsOneRowPerPerson(t *testing.T)  // same (browser, did) twice: one row, AuthenticatedAt and ExpiresAt renewed
func TestPutAccountKeepsOthers(t *testing.T)             // A then B: listAccounts == [B, A]
func TestPutAccountDropsOldestPastFive(t *testing.T)     // six people at increasing now: the first is gone
func TestPutAccountPrunesExpired(t *testing.T)           // another browser's expired row is deleted by any putAccount
func TestListAccountsHidesExpired(t *testing.T)          // now past ExpiresAt: not listed, even before pruning
func TestListAccountsIsPerBrowser(t *testing.T)
func TestDeleteAccount(t *testing.T)                     // one did → 1, others kept; "" → all of that browser, other browsers untouched
func TestPutAccountConcurrentPeople(t *testing.T)        // putAccount for A and B from two goroutines: both listed

// session_test.go:
func TestSignInSetsSessionAndRegenerates(t *testing.T)
// full authorize → provider → callback with the package fixture; assert the
// pear_session cookie value differs before/after, and a probe route reports
// accounts == [the member's DID].
func TestSignInKeepsOthers(t *testing.T)
// A then B sign in: accounts == [B, A]. A again: still two entries, A first.
func TestPlantedSessionIsAnonymousAfterSignIn(t *testing.T)
// copy the pre-sign-in cookie into a second client; after the first signs
// in, the second's accounts is empty.
func TestFlowSurvivesSignInSameTab(t *testing.T)
// authorize request A reaches consent (signIn ran); POST /oauth/consent succeeds.
func TestFlowSurvivesSignInInSecondTab(t *testing.T)
// start request A to consent; run a full sign-in for request B in the same
// client; A's consent POST with its stale CSRF token and no
// Sec-Fetch-Site: same-origin gets 403 (X-Csrf-Error: token-mismatch); after
// re-visiting A's consent page the POST succeeds.
func TestSignedInExpiresAfterTwelveHoursEach(t *testing.T)
// A signs in at t0, B at t0+6h. At t0+12h1s: accounts == [B]; browserOf
// unchanged. At t0+18h1s: accounts empty.
func TestIdledOutSessionIsAnonymous(t *testing.T)
// the session payload is deleted from keyval (as its 30-minute TTL would):
// the next request has a new browserOf and no accounts, though the rows remain.
func TestGroupSignInRecordsTheAuthorizer(t *testing.T)
// opensocial flow: accounts == [authorizer], never the group DID.
```

The probe route is test-only: register it in the test's `Routes` func next to `o.BrowserRoutes`.

- [ ] **Step 2: Run** `go test ./internal/oauthserver -run 'SignIn|SignedIn|PlantedSession|FlowSurvives'` — FAIL.
- [ ] **Step 3: Implement** the model and its three queries; add `browserAccount{}` to `Models()`; then `signIn`, `accounts`, `isSignedIn`, `o.now`, the two call sites, the metrics. `signIn` does `browserOf` → `putAccount` → `Regenerate()` → `o.metrics.sessionSignIn(ctx)`.
- [ ] **Step 3b: Generate the migration** with `moon run pear:migration-diff -- browser_accounts`; check both dialects create only `browser_accounts` and its two indexes; run `moon run pear:migration-check`. Revert the go.mod/go.sum files moon rewrote.
- [ ] **Step 4: Run** `go test ./internal/oauthserver` — PASS.
- [ ] **Step 5: Commit** `Record who is signed in to each browser`

### Task 3: Sign in, choose an account and sign out outside an authorization request

**Files:**
- Modify: `internal/oauthserver/session.go`, `flows.go` (`loginHop`), `oauth_server.go` (`callback`), `browser.go` (`BrowserRoutes`)
- Create: `typescript/apps/pear-pages/src/pages/session/{sign-in,choose}.tsx` with tests
- Test: `internal/oauthserver/session_test.go`

**Interfaces:**
- Produces:
```go
const (
	sessionSignInPath  = "/ui/session/sign-in"
	sessionChoosePath  = "/ui/session/choose"
	sessionSignOutPath = "/ui/session/sign-out"
)
// safeReturn is raw if it is a path on pear, else "/".
func safeReturn(raw string) string
// signInURL is the sign-in page that comes back to returnPath.
func signInURL(returnPath, loginHint string) string
// withLoginHint is path with its login_hint query value set to did, or
// removed when did is "".
func withLoginHint(path string, did syntax.DID) string
// pickAccount says who the page at r acts as, per the spec's table in
// "Choosing who a page acts as". A non-nil response means stop and send
// it: a redirect to sign-in or to the chooser, returning to r's URL.
func (o *OAuthServer) pickAccount(r *web.Request) (syntax.DID, *web.Response)
```
- `pickAccount` reads `login_hint` from `r.URL.Query()` (GET and POST alike: forms post to the page's own URL) and resolves it with `resolveLoginHint`; a lookup error or empty result counts as no hint.
- `loginHop` gains `Return string \`json:"t,omitempty"\``. Exactly one of `RequestKey` and `Return` is set. `takeHop` keeps requiring `Subject != ""`.
- Routes: `rt.Get(sessionSignInPath, o.sessionSignInPage)`, `rt.Post(sessionSignInPath, o.sessionSignIn)`, `rt.Get(sessionChoosePath, o.sessionChoosePage)`, `rt.Post(sessionSignOutPath, o.sessionSignOut)`.
- Inertia page `session/choose`, props `{accounts: [{did, handle, href}], another: string}`: `href` is `withLoginHint(return, did)`, `another` is `signInURL(return, "")`. With no accounts the handler redirects to `another`.
- Inertia page `session/sign-in`, props `{return: string, loginHint: string}`. `loginHint` is the `login_hint` query value, else the `habitat_login_hint` cookie's handle (`o.loginHint.read`), else `""`.
- Sign-in form body: `{return, handle}`. Sign-out form body: `{return, did}`; `did` empty signs everyone out.

**Behavior:**
- `sessionSignIn`: `did := resolveLoginHint(handle)`; empty → `web.Invalid` on field `handle` with "We couldn't find that account."; `isGroupAccount(did)` → same response with "Sign in as a person, not an organization."; then `o.loginRouter.Authorize(ctx, did)`, `saveHop(state, browser, loginHop{Return: safeReturn(form.Return), Subject: did, ProviderStateKey: key})`, redirect to the provider.
- `callback`: when `hop.Return != ""`, skip `GetPARSession` and the group checks; `Exchange(ctx, hop.Subject, …)`; on `login.ErrWrongAccount` the existing 401; on success `o.signIn(r, hop.Subject)` and `seeOther(withLoginHint(hop.Return, hop.Subject)).WithCookie(o.loginHint.set(ctx, o.directory, hop.Subject))`.
- `sessionSignOut`, `did` empty or naming the only account: `deleteAccount(browser, "")`, `r.Session().Invalidate()`, clear the hint cookie. `did` naming one of several: `deleteAccount(browser, did)` only, and clear the hint cookie only if `o.loginHint.read` names them. `did` naming nobody signed in: change nothing. `o.metrics.sessionSignOut(ctx)` when a row was removed, then `seeOther(safeReturn(form.Return))`.

- [ ] **Step 1: Write the failing Go tests**

```go
func TestSafeReturn(t *testing.T) {
	for raw, want := range map[string]string{
		"/ui/connections/connect?provider=slack.com": "/ui/connections/connect?provider=slack.com",
		"//evil.example":       "/",
		`/\evil.example`:       "/",
		"https://evil.example": "/",
		`\\evil`:               "/",
		"":                     "/",
		"relative":             "/",
	} {
		require.Equal(t, want, safeReturn(raw), raw)
	}
}
func TestSessionSignInRoundTrip(t *testing.T)     // GET page → POST handle → provider → callback → 303 to return with login_hint=<did>; accounts has them; hint cookie set
func TestPickAccount(t *testing.T) // a probe route returning pickAccount's answer; table:
//  nobody signed in                         → 303 sign-in?return=<url>&login_hint=<hint>
//  A signed in, no hint                     → A
//  A signed in, hint = A's DID / A's handle → A, no redirect
//  A and B signed in, hint = B              → B
//  A and B signed in, no hint               → 303 /ui/session/choose?return=<url>
//  A and B signed in, unresolvable hint     → 303 choose
//  A signed in, hint = C (not signed in)    → 303 sign-in prefilled with C; after C signs in, accounts == [C, A]
func TestChoosePage(t *testing.T)           // lists A and B with href = return + login_hint; bad return → "/"; nobody signed in → 303 sign-in
func TestWithLoginHint(t *testing.T)        // sets, replaces and removes the key; keeps other query keys and the fragment
func TestSessionSignInPrefillsFromHintCookie(t *testing.T)
func TestSessionSignInRefusesGroup(t *testing.T)  // group DID: validation error, no hop saved
func TestSessionSignInBadReturn(t *testing.T)     // return=//evil.example lands on "/"
func TestSessionSignOut(t *testing.T)             // no did: session cookie changes, accounts empty, the browser's rows deleted, hint cookie cleared (MaxAge<0), browserOf changed
func TestSessionSignOutOne(t *testing.T)          // did=A of [A,B]: accounts == [B], browserOf unchanged, a consent in progress still completes; hint cookie kept when it names B, cleared when it names A
func TestSessionSignOutLast(t *testing.T)         // did=A of [A]: same as signing everyone out
func TestSessionSignOutNeedsCSRF(t *testing.T)    // POST without token → 403
```

- [ ] **Step 2: Run** — FAIL.
- [ ] **Step 3: Implement** the Go side.
- [ ] **Step 4: Write `sign-in.tsx`** on the pattern of `pages/login/disambiguate.tsx` (same `Brand`, a handle input prefilled from `loginHint`, a hidden `return`), posting with Inertia's `useForm` to `/ui/session/sign-in`. Test: renders the prefilled handle; submits `{return, handle}`; shows the `handle` validation error. **Write `choose.tsx`**: heading "Choose an account", one link per account showing its handle, and "Use another account". Test: each link's `href`; the "another" link.
- [ ] **Step 5: Run** `go test ./internal/oauthserver` and `moon run pear-pages:test` — PASS.
- [ ] **Step 6: Commit** `Sign in to, choose an account in, and sign out of pear`

### Task 4: Security headers and the cookie name

**Files:**
- Modify: `internal/webui/webui.go`
- Test: `internal/webui/webui_test.go`

**Interfaces:**
- Produces: `type securityHeaders struct{}` implementing the kernel middleware `Handle(r *web.Request, next web.Next) *web.Response`, first in the `rt.Middleware(...)` list so error responses carry the headers too.

- [ ] **Step 1: Write the failing tests**

```go
func TestEveryPageSendsSecurityHeaders(t *testing.T)
// a 200 page, a 303 redirect, a web.Abortf 400 and a CSRF 403 each carry
//   Content-Security-Policy: frame-ancestors 'none'
//   Referrer-Policy: same-origin
func TestSessionCookieIsHostPrefixed(t *testing.T)
// Set-Cookie name is "__Host-pear_session", Path=/, Secure, HttpOnly, no Domain.
```

- [ ] **Step 2: Run** `go test ./internal/webui` — FAIL.
- [ ] **Step 3: Implement** `securityHeaders`; set `cfg.Session.Cookie = "__Host-pear_session"` and `cfg.Session.Path = "/"` in `kernelConfig`. If the kernel refuses or mangles the prefixed name (the second test cannot pass), keep `pear_session`, delete that test, and say so in the report — regeneration (Task 2) is the required defence.
- [ ] **Step 4: Run** `go test ./internal/webui ./internal/oauthserver ./internal/pear/...` — PASS. Fix any test that names the cookie literally.
- [ ] **Step 5: Phase gate.** `go test ./...`, `moon run root:lint-check`, `moon run root:format-check`.
- [ ] **Step 6: Commit** `Forbid framing pear's pages and prefix the session cookie`

---

# Phase 2 — The connection page

### Task 5: Validating `return_to`

**Files:**
- Create: `internal/oauthserver/return_to.go`, `return_to_test.go`
- Modify: `internal/oauthserver/group_login.go` (`Groups`), `internal/atgrp/login.go`, `internal/atgrp/login_test.go`, the package's `fakeGroups`

**Interfaces:**
- Produces:
```go
// in Groups, and on *atgrp.Store:
// HasAppAccess reports whether group has an app-access record for clientID.
HasAppAccess(ctx context.Context, group syntax.DID, clientID string) (bool, error)

// validReturn is returnTo if clientID is an app org already uses and
// returnTo shares an origin with one of that client's redirect URIs; else "".
func (o *OAuthServer) validReturn(ctx context.Context, org syntax.DID, clientID, returnTo string) string

type returnCode string
const (
	returnCancelled returnCode = "cancelled"
	returnDenied    returnCode = "denied"
	returnExpired   returnCode = "expired"
	returnFailed    returnCode = "failed"
)
// finishURL is returnTo with pear's result set, replacing any connection,
// provider or error keys the app sent. code "" means success.
func finishURL(returnTo string, conn credentials.ConnectionID, provider credentials.ProviderID, code returnCode) string
```
- `HasAppAccess` reads the record `RecordAppAccess` writes: collection `habitat_syntax.AppAccessCollection`, rkey `habitat_syntax.AppAccessRkey(clientID)`, in `MembersSpace(group)`. Not found is `false, nil`.
- `validReturn` resolves the client with `o.storage.GetClient(ctx, clientID)` and compares scheme + host (with port) against each `GetRedirectURIs()`. It returns `""` on any error (logged at warn), on a `returnTo` that does not parse, is not `https` (or `http` on a loopback host, per `loopback.go`), or carries userinfo.

- [ ] **Step 1: Write the failing tests**

```go
func TestHasAppAccess(t *testing.T) // atgrp: false before RecordAppAccess, true after, false for another client
func TestValidReturn(t *testing.T)  // table:
//  same origin, different path, app-access present        → kept
//  same origin with a #fragment                            → kept, fragment intact
//  another origin                                          → ""
//  unknown client_id                                       → ""
//  known client, no app-access record for this org         → ""
//  https://user@app.example/…                              → ""
//  javascript:alert(1), empty, "/relative"                 → ""
func TestFinishURL(t *testing.T)
//  success: ?connection=<id>&provider=slack.com
//  failure: ?error=denied and no connection key
//  app-sent ?connection=x&error=y&keep=1 → pear's values replace them, keep=1 stays
```

- [ ] **Step 2: Run** — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test ./internal/oauthserver ./internal/atgrp` — PASS.
- [ ] **Step 5: Commit** `Validate where the connection page sends a member back`

### Task 6: The connection page (GET) and its checks

**Files:**
- Create: `internal/oauthserver/connection_page.go`, `connection_page_test.go`
- Modify: `internal/oauthserver/credential_consent.go` (`Credentials`), `internal/credentials/consent.go`, `browser.go` (routes), `credential_connect.go` (`freeNames` takes a member)
- Create: `typescript/apps/pear-pages/src/pages/connections/{connect,done}.tsx` with tests

**Interfaces:**
- Consumes: `pickAccount`, `withLoginHint`, `validReturn`.
- Produces:
```go
const connectPagePath = "/ui/connections/connect"

type connectionOwner string
const (
	ownerOrg    connectionOwner = "org"
	ownerMember connectionOwner = "member"
)

// connectTarget is a connection-page link once every check has passed.
type connectTarget struct {
	Person    syntax.DID
	Org       syntax.DID
	Owner     connectionOwner
	Provider  credentials.Provider
	Reconnect credentials.ConnectionID // "" for a new connection
	ReturnTo  string                   // validated, or ""
	Option    credentials.ConnectOption
}

// checkConnect runs checks 1 to 8 of the spec, in order, on the link's
// parameters. A non-nil response means stop and send it.
func (o *OAuthServer) checkConnect(r *web.Request, q url.Values) (connectTarget, *web.Response)
```
- `Credentials` gains (and `*credentials.Store` implements; add what is missing):
```go
Provider(id credentials.ProviderID) (credentials.Provider, bool) // s.reg.Get
GetConnection(ctx context.Context, org syntax.DID, id credentials.ConnectionID) (credentials.Connection, error)
```
- `freeNames(ctx, org, member syntax.DID, provider string)`; consent passes `""`.
- Inertia pages and props:
  - `connections/connect`: `{person: {did, handle}, org: {did, name}, provider: {id, name}, owner, using: "habitat"|"org", reconnect: bool, name: string, kind: "form"|"redirect", fields: [{name,label,secret,optional}], returnHost: string, query: string, error?: string, values?: Record<string,string>}`. `query` is the link's raw query with `login_hint` set to `person.did`, which the form posts back, so the submit acts as the person shown. `values` holds non-secret fields only. Also `switchAccount: string` = `sessionChoosePath + "?return=" + <this URL without login_hint>`, and `self: string` = this URL (the sign-out form's `return`).
  - `connections/done`: `{message: string}`.

**What each check answers with** (order is the spec's):

| # | Failing | Response |
| --- | --- | --- |
| 1–2 | `pickAccount(r)` returns a response | that response (sign-in or the chooser); nothing about the link is rendered |
| 3 | provider unregistered or `Private` | `web.Abortf(404, "This connector isn't available.")` |
| 4 | `!IsMember(org, person)`, org unknown, or `org` not a DID | `web.Abortf(404, msgNoSuchOrg)` |
| 5 | `owner=org` and `!AllowsCredential(org, person, provider, "", scope.CredentialManage)` | `web.Abortf(403, "An admin of this organization must connect this.")`; `owner` neither value → 400 |
| 6 | `reconnect` set and the connection is missing, of another provider, or another owner (for `member`: `Member != person`; for `org`: `Member != ""`) | `web.Abortf(404, "We couldn't find that connection.")` |
| 7 | — | never fails; sets `ReturnTo` |
| 8 | `ConnectOptionFor` returns `ErrNoClient` | `web.Abortf(409, "This connector isn't set up for this organization yet.")` |

Use the action constant the package already uses for `manage` (see `credential_consent.go:266`). The `using` prop is `"org"` when `ListClients`/the store reports an org client for the provider's app; add `OrgClientFor(ctx, org, app) (credentials.OrgClient, bool, error)` to `Credentials` and `*credentials.Store` for this (Task 10 uses it for `current` too).

- [ ] **Step 1: Write the failing Go tests**

```go
func TestConnectPageAnonymousGoesToSignInAndBack(t *testing.T)
// GET the link → 303 to /ui/session/sign-in?return=<the link>&login_hint=…;
// after signing in the browser lands on the same link and gets connections/connect.
func TestConnectPageActsAsHintedPerson(t *testing.T)     // A and B signed in, A manages, B does not: hint=A → page with person A; hint=B, owner=org → 403
func TestConnectPageTwoPeopleNoHint(t *testing.T)        // 303 to the chooser; choosing A lands on the page as A
func TestConnectPageHintNotSignedIn(t *testing.T)        // A signed in, hint=C → sign-in for C; nothing about the link rendered; A still signed in afterwards
func TestConnectPageQueryPinsPerson(t *testing.T)        // props.query contains login_hint=<person.did> even when the link had none
func TestConnectPagePrivateOrUnknownProvider(t *testing.T) // "mcp" and "nope" → same 404
func TestConnectPageNonMemberAndUnknownOrgLookTheSame(t *testing.T) // equal status and equal message prop
func TestConnectPageOrgOwnerNeedsManage(t *testing.T)
func TestConnectPageMemberOwnerNeedsNoRole(t *testing.T)
func TestConnectPageReconnectMustMatch(t *testing.T)     // other provider, other member's, org-vs-member mismatch → 404
func TestConnectPageDropsBadReturn(t *testing.T)         // returnHost == "" for other origin / unknown client / no app access
func TestConnectPageNoClient(t *testing.T)               // redirect provider, ErrNoClient → 409
func TestConnectPageDefaultName(t *testing.T)            // "slack.com", then "slack.com-2" when taken; absent for reconnect
func TestConnectPageGetChangesNothing(t *testing.T)      // fake store records no calls that write
```

- [ ] **Step 2: Run** — FAIL.
- [ ] **Step 3: Implement** `checkConnect` and `connectPage`; register `rt.Get(connectPagePath, o.connectPage)`.
- [ ] **Step 4: Write the two pear-pages pages.** `connect.tsx` follows the spec's sketch: a "Signed in as {person.handle}" line with a "Switch account" link (`switchAccount`) and a sign-out form (POST `/ui/session/sign-out` with `did` = `person.did`, `return` = `self`), heading "Connect {provider.name} to {org.name}", "For: the whole organization" / "For: you", "Using: Habitat's {provider.name} app" / "{org.name}'s own {provider.name} app", a Name input (hidden when `reconnect`), then either "Continue to {provider.name}" or the fields (reuse the field rendering in `components/CredentialSection.tsx`; secret fields are `type="password"`, never given a `defaultValue`) and "Connect", a Cancel button (POST with `cancel: true`), and "You will return to {returnHost}" when set. It posts to `/ui/connections/connect?{query}`. Tests: both kinds render; secret inputs are password type and empty even when `values` is passed; cancel posts `cancel`.
- [ ] **Step 5: Run** `go test ./internal/oauthserver ./internal/credentials` and `moon run pear-pages:test` — PASS.
- [ ] **Step 6: Commit** `Add the connection page`

### Task 7: Submitting a form provider, cancelling, finishing

**Files:**
- Modify: `internal/oauthserver/connection_page.go`, `browser.go`
- Test: `internal/oauthserver/connection_page_test.go`

**Interfaces:**
- Consumes: `checkConnect`, `finishURL`, `redact`, `submitFormPrefix`, `msgCredentialConnect`.
- Produces:
```go
// connectPageForm is the connect page's POST body; the link's parameters
// stay in the query string.
type connectPageForm struct {
	Name   string            `json:"name"`
	Cancel bool              `json:"cancel"`
	Values map[string]string `json:"values"` // secrets: never echoed
}
// finish ends a connection-page visit: at returnTo if set, else on pear.
func (o *OAuthServer) finish(returnTo string, conn credentials.Connection, code returnCode) *web.Response
```
- `finish` with `returnTo == ""`: success renders `connections/done` with "Done. You can close this tab."; a failure code aborts with a fixed message per code (no provider text).
- Route: `rt.Post(connectPagePath, o.connectPageSubmit)` (CSRF stays on).
- `ConnectInput` for the page: `{Org, Member: person when owner=member else "", Provider, Name, Reconnect, Actor: person}`.

**Behavior:** `checkConnect` again on the POST's query → `cancel` → `finish(returnTo, _, returnCancelled)` → form kind → `ConnectWithForm`. On error: flash `{error, values}` where `error` is `"A connection with this name already exists."` for `ErrNameTaken`, the redacted provider words when the error carries `submitFormPrefix`, else `msgCredentialConnect`; `values` keeps only fields whose `Field.Secret` is false; then `seeOther` back to the GET link. The GET handler reads the flash into the `error` and `values` props.

- [ ] **Step 1: Write the failing tests**

```go
func TestConnectPageFormConnects(t *testing.T)            // lands on return_to?connection=<id>&provider=openai.com; ConnectInput.Actor == person
func TestConnectPageFormMemberOwner(t *testing.T)         // ConnectInput.Member == person
func TestConnectPageFormWithoutReturnShowsDone(t *testing.T)
func TestConnectPageFormErrorKeepsNonSecretValues(t *testing.T)
// provider error "api key sk-123 is invalid": page shows "api key … is invalid";
// "sk-123" appears in no response body of the whole exchange; non-secret value kept.
func TestConnectPageFormNameTaken(t *testing.T)           // second identical POST → page again with the name message, 200 not 500
func TestConnectPageSubmitRechecksManage(t *testing.T)    // hand-built POST, owner=org, no manage → 403, store not called
func TestConnectPageSubmitNeedsCSRF(t *testing.T)         // 403
func TestConnectPageSubmitAnonymous(t *testing.T)         // 303 to sign-in, store not called
func TestConnectPageSubmitActsAsPagePerson(t *testing.T)  // A and B signed in; page shown for A, then B signs in again (newest); POST → Actor == A
func TestConnectPageSubmitAfterPersonSignedOut(t *testing.T) // page shown for A; A signs out, B remains; POST → 303 sign-in for A, store not called
func TestConnectPageCancel(t *testing.T)                  // return_to?error=cancelled; without return_to → done page
func TestConnectPageReconnect(t *testing.T)               // ConnectInput.Reconnect set, Name ""
```

- [ ] **Step 2: Run** — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test ./internal/oauthserver` — PASS.
- [ ] **Step 5: Commit** `Connect form providers from the connection page`

### Task 8: Redirect providers and the shared callback

**Files:**
- Modify: `internal/oauthserver/flows.go`, `credential_connect.go`, `connection_page.go`
- Test: `internal/oauthserver/connection_page_test.go`, `flows_test.go`

**Interfaces:**
- Produces, in `flows.go`:
```go
// pageFlow is a connection the member started from the connection page.
type pageFlow struct {
	Person   syntax.DID                `json:"n"` // who started it
	Org      syntax.DID                `json:"o"`
	Owner    connectionOwner           `json:"w"`
	ReturnTo string                    `json:"t,omitempty"` // validated
	// Result is where the first visit to the callback ended, for a reload.
	Result string `json:"e,omitempty"`
}
// credentialFlow gains:
	Page *pageFlow `json:"g,omitempty"` // nil: started during consent (RequestKey set)

func (f *flowStore) saveCredentialFlow(ctx context.Context, browser, state string, flow credentialFlow) error
func (f *flowStore) setCredentialResult(ctx context.Context, browser, state, result string) error
```
- `saveCredentialState` becomes a call to `saveCredentialFlow`.

**Behavior:**
- `connectPageSubmit`, redirect kind: `StartConnection(ctx, in, o.issuer+credentialCallbackPath)`, read `state` from the returned URL as `startCredentialRedirect` does (extract that into `stateOf(authURL string) string` and use it in both), `saveCredentialFlow(…, credentialFlow{Provider, Page: &pageFlow{…}})`, `leave(r, authURL, seeOther(authURL))`. A `StartConnection` error → `finish(returnTo, _, returnFailed)`.
- `credentialCallback`: after `credentialState`, `if flow.Page != nil { return o.connectPageCallback(r, state, flow) }`; the consent path below is unchanged.
- `connectPageCallback`, in order:
  1. `flow.Used` → `seeOther(flow.Page.Result)` if set, else the done page. Connect nothing.
  2. `o.isSignedIn(r, flow.Page.Person)` is false (an error counts as false, logged) → result `finish(returnTo, _, returnExpired)`, whoever else is signed in. The callback carries no hint; the person is always the record's.
  3. Query has `error` → `returnDenied` when it is `access_denied`, else `returnFailed`.
  4. `CompleteConnection(ctx, flow.Page.Person, state, query)`: `ErrFlowCaller`/`ErrDenied` → `returnFailed`; other errors → `returnFailed` (logged with `redact`); success → `finish(returnTo, conn, "")`.
  5. Before returning, `setCredentialResult` with the URL being redirected to (`""` when the answer is a pear page).
- A missing or foreign flow record keeps today's answer: `web.Abortf(400, msgRequestExpired)`.

- [ ] **Step 1: Write the failing tests**

```go
func TestConnectPageRedirectRoundTrip(t *testing.T)        // POST → vendor URL; callback → return_to?connection=…&provider=slack.com; CompleteConnection caller == person
func TestConnectPageCallbackAnonymousIsExpired(t *testing.T) // o.now +12h1s before the callback: CompleteConnection not called; lands on return_to?error=expired
func TestConnectPageCallbackCompletesAsStarter(t *testing.T) // A starts; B signs in before the vendor returns; CompleteConnection caller == A
func TestConnectPageCallbackStarterSignedOut(t *testing.T)   // A starts, signs out, B remains: nothing connected, error=expired
func TestConnectPageCallbackReload(t *testing.T)           // second GET of the callback: same Location as the first, CompleteConnection called once
func TestConnectPageCallbackFromOtherSession(t *testing.T) // other client → 400 msgRequestExpired; the owner's callback still works after
func TestConnectPageCallbackVendorDenied(t *testing.T)     // ?error=access_denied → error=denied
func TestConnectPageCallbackFails(t *testing.T)            // CompleteConnection error → error=failed, no error text in Location
func TestConnectPageCallbackAfterFlowExpired(t *testing.T) // record deleted → 400 msgRequestExpired, nothing connected
func TestConsentCallbackUnchanged(t *testing.T)            // a consent-started flow still returns to consent
```

- [ ] **Step 2: Run** — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Phase gate.** `go test ./...`, `moon run root:lint-check`, `moon run root:format-check`, `moon run pear-pages:test`.
- [ ] **Step 5: Commit** `Connect redirect providers from the connection page`

---

# Phase 3 — The client page

### Task 9: `Provider.ClientForm`

**Files:**
- Modify: `internal/credentials/provider.go`, `internal/credentials/helpers/oauth2.go`, `internal/credentials/providers/slack/provider.go`, `internal/credentials/providers/google/*.go`
- Test: `internal/credentials/helpers/oauth2_test.go`, `providers/slack/provider_test.go`, `providers/google/*_test.go`

**Interfaces:**
- Produces, in `provider.go` (text from the spec):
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
- `helpers.OAuth2ClientForm` (a struct with `Extra []credentials.Field`): fields `client_id` ("Client ID"), `client_secret` ("Client secret", `Secret`, `Optional`) then `Extra`. `Client` requires a non-empty `client_id` (error `"client ID is required"`), puts `client_secret` under `helpers.ClientSecretKey` and each non-empty `Extra` value under its field name in `Secrets`. Empty secrets are omitted, so `PutClient` keeps the stored ones.
- Slack sets `ClientForm: helpers.OAuth2ClientForm{Extra: []credentials.Field{{Name: slack.SigningSecretKey, Label: "Signing secret", Secret: true, Optional: true}}}`.
- The four Google providers set the same `helpers.OAuth2ClientForm{}` value.

- [ ] **Step 1: Write the failing tests**

```go
func TestOAuth2ClientForm(t *testing.T)
// Fields order and Secret flags; Client({"client_id":"a","client_secret":"s"}) →
// Client{ID:"a", Secrets:{ClientSecretKey:"s"}}; empty secret → no Secrets entry;
// empty client_id → error.
func TestSlackClientFormHasSigningSecret(t *testing.T) // Client(...).Secrets[SigningSecretKey]
func TestGoogleProductsShareOneClientForm(t *testing.T) // every google provider has a non-nil, equal ClientForm
```

- [ ] **Step 2: Run** `go test ./internal/credentials/...` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** — PASS.
- [ ] **Step 5: Commit** `Let a provider describe its app's client form`

### Task 10: The client page

**Files:**
- Create: `internal/oauthserver/client_page.go`, `client_page_test.go`, `typescript/apps/pear-pages/src/pages/connections/client.tsx`, `client.test.tsx`
- Modify: `internal/oauthserver/credential_consent.go` (`Credentials`), `internal/credentials/consent.go`, `browser.go`, `connection_page.go` (the "not set up" page links here)

**Interfaces:**
- Consumes: `checkConnect`'s steps 1–4 and 7 (the person chosen by `pickAccount`, as on the connect page) — split them out of `checkConnect` as `func (o *OAuthServer) checkLink(r *web.Request, q url.Values) (linkTarget, *web.Response)` with `linkTarget{Person, Org, Provider, ReturnTo}`; `checkConnect` calls it and continues with 5, 6, 8.
- Produces: `const clientPagePath = "/ui/connections/client"`; routes `rt.Get(clientPagePath, o.clientPage)`, `rt.Post(clientPagePath, o.clientPageSubmit)`.
- `Credentials` gains (and `*credentials.Store` implements; add what is missing):
```go
AppProviders(app credentials.AppID) []credentials.Provider // registered, non-private, App == app
PutClient(ctx context.Context, org syntax.DID, in credentials.NewClient) (credentials.OrgClient, error)
ListClientConnections(...) // the store's existing signature
```
- Inertia page `connections/client`, props `{person, org, provider: {id, name}, app: string, redirectUris: [o.issuer+credentialCallbackPath, o.issuer+"/mcp-oauth/callback"], current?: {clientId: string}, fields, returnHost, query, error?, inUse?: string[]}`. No prop ever carries a secret.

**Behavior:**
- Permission: for every provider in `AppProviders(provider.App)`, `AllowsCredential(org, person, p.ID, "", manage)`; any false → `web.Abortf(403, "An admin of this organization must set this up.")`. A provider with `ClientForm == nil` → 404 "This connector doesn't take an organization's own app.".
- POST body `{cancel bool, values map[string]string}`. `ClientForm.Client(values)` error → flash the message, back to GET. `PutClient(org, NewClient{App, Name: "", ClientID, Secrets, Actor: person})`. `ErrClientInUse` → flash `error = "Disconnect these connections before changing the client ID."` and `inUse` = the names from `ListClientConnections`. Success → `finish(returnTo, credentials.Connection{}, "")` (so `finishURL` must omit `connection` when the ID is empty; add that case to `TestFinishURL`).
- In `checkConnect` step 8, when the provider has a `ClientForm` and the member passes the client-page permission, the 409 page's props include `clientPage: clientPagePath + "?" + <provider, org, client_id, return_to, login_hint>`.

- [ ] **Step 1: Write the failing Go tests**

```go
func TestClientPageNeedsManageOnEveryProviderOfTheApp(t *testing.T) // manage on drive only → 403; on all four → 200
func TestClientPageShowsClientIDNotSecret(t *testing.T)   // body contains the client ID; the stored secret string appears nowhere
func TestClientPageSave(t *testing.T)                     // PutClient called with App, ClientID, Secrets, Actor == person
func TestClientPageEmptySecretKeepsStored(t *testing.T)   // NewClient.Secrets empty
func TestClientPageChangeIDWhileInUse(t *testing.T)       // ErrClientInUse → page again with inUse names
func TestClientPageSubmitRechecks(t *testing.T)           // hand-built POST without manage → 403; without CSRF → 403
func TestClientPageNoClientForm(t *testing.T)             // provider without ClientForm → 404
func TestConnectPageNotSetUpLinksToClientPage(t *testing.T) // only for a member who may use it
```

- [ ] **Step 2: Run** — FAIL.
- [ ] **Step 3: Implement** the Go side.
- [ ] **Step 4: Write `client.tsx`**: heading "{org.name}'s own {provider.name} app", the two redirect URIs as copyable text, "Current client ID: {current.clientId}" when set, the fields (secret fields `type="password"`, empty, with the hint "Leave blank to keep the current secret" when `current` is set), Save, Cancel. Tests: no secret default value; `inUse` names listed with the error.
- [ ] **Step 5: Phase gate.** `go test ./...`, `moon run root:lint-check`, `moon run root:format-check`, `moon run pear-pages:test`.
- [ ] **Step 6: Commit** `Add the page for an org's own OAuth client`

---

# Phase 4 — Apps switch over

### Task 11: The link helper

**Files:**
- Create: `typescript/internal/src/connectionPage.ts`, `connectionPage.test.ts`
- Modify: `typescript/internal/src/index.ts`

**Interfaces:**
- Produces:
```ts
export interface ConnectionLink {
  provider: string;
  org: string; // org DID
  owner: "org" | "member";
  reconnect?: string;
  returnTo: string;
}
export interface ConnectionLinkSession {
  serverUrl: string; // pear's origin
  clientId: string;  // this app's OAuth client ID
  did: string;       // the signed-in member
}
export function connectionPageUrl(link: ConnectionLink, session: ConnectionLinkSession): string;
export function clientPageUrl(link: Pick<ConnectionLink, "provider" | "org" | "returnTo">, session: ConnectionLinkSession): string;
export type ConnectionResult =
  | { connection: string; provider: string }
  | { error: "cancelled" | "denied" | "expired" | "failed" };
// What pear added to the URL the member came back on, if anything.
export function readConnectionResult(search: string): ConnectionResult | undefined;
```

- [ ] **Step 1: Write the failing tests**: the URL is `${serverUrl}/ui/connections/connect` with `provider, org, owner, client_id, return_to, login_hint` (and `reconnect` only when given), each URL-encoded; `clientPageUrl` uses `/ui/connections/client` without `owner`; `readConnectionResult` parses success, each error code, returns `undefined` for neither and for an unknown error code.
- [ ] **Step 2: Run** `moon run typescript/internal:test` — FAIL.
- [ ] **Step 3: Implement** and export from `index.ts`.
- [ ] **Step 4: Run** — PASS.
- [ ] **Step 5: Commit** `Add the connection page link helper`

### Task 12: The Habitat app's MCP page links to the connection page

**Files:**
- Modify: `typescript/apps/app/src/routes/_member/g.$org/mcp.$serverId.tsx`, its test, `typescript/apps/app/src/server/fns/mcp.ts` only if a now-unused export results

**Interfaces:**
- Consumes: `connectionPageUrl`, `readConnectionResult`; the server view's optional `provider` (already in the lexicon).

**Behavior:**
- A server with `provider` set: the Connect / Reconnect control is a link to `connectionPageUrl({provider: server.provider, org, owner: "member", reconnect: <the member's connection id when reconnecting>, returnTo: window.location.href}, session)`. Neither `startAuthorization` nor the token form is offered for it.
- A server without `provider` (custom): unchanged.
- On load, `readConnectionResult(location.search)`: on success invalidate the server/connection queries; on an error other than `cancelled` show the page's existing error notice with a fixed line per code; then strip `connection`, `provider`, `error` from the URL with a replace navigation.

- [ ] **Step 1: Write the failing tests** in the route's test file: a provider server renders a link whose `href` starts with `${serverUrl}/ui/connections/connect?` and contains `owner=member` and `provider=<id>`; no token input is rendered for it (GitHub included); a custom server still renders today's controls; returning with `?connection=c1&provider=slack.com` refetches and cleans the URL; `?error=denied` shows the notice.
- [ ] **Step 2: Run** `moon run app:test` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Phase gate.** `moon run app:test`, `moon run app:lint-check`, `moon run app:format-check`, `moon run typescript/internal:test`, `go test ./...`.
- [ ] **Step 5: Commit** `Connect provider MCP servers through pear's connection page`

---

## Not in this plan

- Single sign-on for authorization requests from the session (spec non-goal).
- A pear page that lists connections; the app's catalog UI.
- Removing `network.habitat.mcp.startAuthorization` or `connectWithToken`: custom servers keep using them.
