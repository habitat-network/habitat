# Pear User Session Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A revocable 30-day user session on pear's own origin that lets authorize requests skip the provider login for the same account, and lets pear-pages pages know who is signed in.

**Architecture:** A new `internal/usersession` package keeps `{DID, CreatedAt}` in a keyval namespace under a random ID carried in an HttpOnly host-only cookie. `internal/oauthserver` starts a session wherever a person finishes a provider login, and consults it in the four places a provider login is started. Two new same-origin JSON endpoints and one pear-pages route give pages outside the OAuth flow a "who am I" and a sign-in that returns to them.

**Tech Stack:** Go 1.26 (gorilla/mux, gorilla/sessions, fosite), `internal/keyval`, React + TanStack Router (pear-pages), testify.

**Spec:** `docs/superpowers/specs/2026-12-10-pear-user-session-design.md`

## Global Constraints

- Base branch is `demo`. Work on `claude/lucid-franklin-b81rpb`.
- Follow `.claude/rules/go-conventions.md`: constructors taking interfaces, typed IDs, no `context.WithValue`, no type assertions, handle-or-return errors. Use the go-tdd skill for each Go task.
- Cookie: name `habitat_session`, `HttpOnly`, `Secure`, `SameSite=Lax`, `Path=/`, no `Domain`, `Max-Age` 30 days.
- Record TTL: 30 days, fixed, no renewal on read.
- Session ID: at least 128 bits from `crypto/rand`.
- A session's DID is always a person, never a group DID.
- A session never signs a browser in as a different account than its own: on mismatch, behave exactly as the code does today.
- `prompt=login` / `prompt=select_account` (`asksForAccount`) always ignores the session.
- Account precedence: explicit login hint on the request, then session, then remembered-login cookie.
- App sign-out is unchanged. Only `POST /oauth/forget-login` and expiry end a session.
- `HandleCreateGroup` is never skipped.
- No new table or migration.

## Review Focus

1. `return_to` values such as `//evil.example`, `/ui/../oauth/x`, `/ui\evil`, `https://evil.example/ui/`, and `/uix`: a user expects to land only on a pear `/ui/` page. (Task 7)
2. A session cookie whose keyval record is gone (expired or ended elsewhere): reads as signed out, and the stale cookie is cleared rather than re-sent forever. (Task 1)
3. A session for account A when the request's hint names account B: B signs in through its provider, and afterwards the session is B's and A's record is deleted. (Tasks 3, 4)
4. A member with a session who has since been removed from the org: org sign-in is refused, not skipped through. (Task 6)
5. A session whose account no longer has stored provider credentials (PDS session deleted): falls back to the provider login instead of issuing tokens pear cannot back. (Tasks 2, 4)

---

### Task 1: `internal/usersession`

**Files:**
- Create: `internal/usersession/usersession.go`
- Test: `internal/usersession/usersession_test.go`

**Interfaces:**
- Consumes: `keyval.Store` (`Put`, `Get`, `Delete`), `keyval.ErrNotFound`.
- Produces:

```go
package usersession

const CookieName = "habitat_session"
const Lifetime = 30 * 24 * time.Hour

type ID string

type Session struct {
    DID       syntax.DID `json:"did"`
    CreatedAt time.Time  `json:"createdAt"`
}

type Manager struct{ /* kv keyval.Store; now func() time.Time */ }

func New(kv keyval.Store) *Manager

// Start ends any session r carries, stores a new one for did and sets its cookie.
func (m *Manager) Start(ctx context.Context, w http.ResponseWriter, r *http.Request, did syntax.DID) error

// Read returns r's session. ok is false, with a nil error, when r has no
// cookie or the cookie names no live record; in the latter case the cookie
// is expired on w.
func (m *Manager) Read(ctx context.Context, w http.ResponseWriter, r *http.Request) (s Session, ok bool, err error)

// End deletes r's session record and expires the cookie. No session is not an error.
func (m *Manager) End(ctx context.Context, w http.ResponseWriter, r *http.Request) error
```

- [ ] **Step 1: Write the failing tests** in `usersession_test.go` using `keyval_testutil.New(t)` and `httptest.NewRecorder`:

  - `TestStartSetsCookie`: after `Start(..., "did:plc:alice")` the response has one `habitat_session` cookie with `HttpOnly`, `Secure`, `SameSite == http.SameSiteLaxMode`, `Path == "/"`, `Domain == ""`, `MaxAge == 2592000`, and a value of at least 22 characters.
  - `TestReadRoundTrip`: a request carrying that cookie reads back `DID == "did:plc:alice"`, `ok == true`.
  - `TestReadWithoutCookie`: `ok == false`, `err == nil`, no `Set-Cookie`.
  - `TestReadUnknownIDClearsCookie`: cookie value `"nope"` gives `ok == false`, `err == nil`, and a `habitat_session` cookie with `MaxAge < 0` on the response.
  - `TestEndDeletesRecord`: after `End`, a request with the old cookie reads `ok == false`; the `End` response expires the cookie; `End` on a request with no cookie returns nil.
  - `TestStartReplacesExistingSession`: `Start` for alice, then `Start` for bob on a request carrying alice's cookie; alice's old cookie now reads `ok == false`, the new cookie reads bob.
  - `TestExpiredRecordReadsAsAbsent`: `Start`, then overwrite the stored record under the cookie's ID with an already-expired entry (`kv.Put(ctx, id, Session{DID: "did:plc:alice"}, -time.Second)`); `Read` gives `ok == false`.
  - `TestRecordLifetime`: build the `Manager` over a recording `keyval.Store` wrapper defined in the test that captures the `ttl` passed to `Put`; after `Start` the captured ttl equals `Lifetime`.

- [ ] **Step 2: Run** `go test ./internal/usersession/` — expected: build failure, package has no non-test files.

- [ ] **Step 3: Implement** the package. ID is `rand.Text()` (`crypto/rand`, 130 bits). The keyval key is the ID itself. Any `keyval.ErrNotFound` maps to `ok == false`; other store errors are returned.

- [ ] **Step 4: Run** `go test ./internal/usersession/` — expected: PASS.

- [ ] **Step 5: Commit** `feat(usersession): keyval-backed pear user session`.

---

### Task 2: `login.Provider.SignedIn`

Whether pear still holds what it needs to act for an account without a fresh provider login.

**Files:**
- Modify: `internal/login/provider.go`, `internal/login/pds.go`, `internal/login/google.go`, `internal/login/passthrough.go`, `internal/login/router.go`, `internal/login/testutil/passthrough.go`
- Test: `internal/login/router_test.go`, `internal/login/google_test.go`

**Interfaces:**
- Produces:

```go
// In Provider:
// SignedIn reports whether the provider still holds credentials for loginID
// from an earlier Exchange. It has no side effects.
SignedIn(ctx context.Context, loginID string) (bool, error)

// Routes exactly as Router.Authorize does.
func (r *Router) SignedIn(ctx context.Context, did syntax.DID) (bool, error)
```

- PDS provider: true when the pdsoauth session store has a session for the DID (`pdsoauth.Store.GetSession` semantics: presence only; a not-found is `false, nil`). Reach the store the way `pdsProvider.Exchange` already reaches the app.
- Google provider: true when `GetCredentials` finds stored credentials for the email; not-found is `false, nil`.
- Passthrough provider: always `true, nil`.
- `login_testutil.PassthroughProvider`: add an exported `SignedOut map[string]bool` field; `SignedIn` returns `!SignedOut[loginID]`.

- [ ] **Step 1: Write failing tests**
  - `TestRouterSignedInRoutesLikeAuthorize` in `router_test.go`: with the existing router fixtures, a passthrough DID reports true; an email-domain member reports what the email provider reports; any other DID reports what `Pds` reports. Use stub providers that record the `loginID` they were asked about and assert it equals what `Authorize` passes (`did.String()` for PDS and passthrough, the email for email login).
  - `TestGoogleSignedIn` in `google_test.go`: false before `Exchange`, true after, using the file's existing fake Google setup.
- [ ] **Step 2: Run** `go test ./internal/login/...` — expected: FAIL to compile (`SignedIn` undefined).
- [ ] **Step 3: Implement** on all providers and the router.
- [ ] **Step 4: Run** `go test ./internal/login/... ./internal/oauthserver/...` — expected: PASS (oauthserver must still compile against the wider interface).
- [ ] **Step 5: Commit** `feat(login): report whether a provider still holds an account's credentials`.

---

### Task 3: Start and end sessions in the OAuth server

**Files:**
- Modify: `internal/oauthserver/oauth_server.go` (`OAuthServer` struct, `NewOAuthServer`, `HandleCallback`), `internal/oauthserver/login_hint_cookie.go` (`HandleForgetLogin`), `cmd/pear/components.go:317`, `internal/pearapp/pearapp.go`, `internal/pearserver/testutil/server.go`, every `NewOAuthServer(` call in `internal/oauthserver/*_test.go`
- Test: `internal/oauthserver/user_session_test.go` (new)

**Interfaces:**
- Consumes: `usersession.Manager` (Task 1).
- Produces:
  - `NewOAuthServer` gains a final parameter `userSessions UserSessions`, documented in its comment.

```go
// UserSessions is the part of *usersession.Manager the OAuth server uses.
type UserSessions interface {
    Start(ctx context.Context, w http.ResponseWriter, r *http.Request, did syntax.DID) error
    Read(ctx context.Context, w http.ResponseWriter, r *http.Request) (usersession.Session, bool, error)
    End(ctx context.Context, w http.ResponseWriter, r *http.Request) error
}
```

  - `pearapp.App.UserSessions *usersession.Manager`, built in `components.go` as `usersession.New(kv.Namespace("user_session"))` and passed to `NewOAuthServer`.
  - Test helper in `user_session_test.go`, used by Tasks 4 to 7:

```go
// newSessionTestServer returns an OAuthServer over a passthrough PDS provider,
// an httptest TLS server routing /authorize, /oauth-callback, /forget,
// /opensocial and the MCP and /ui-api paths to it, and a cookie-jar client
// that does not follow redirects.
func newSessionTestServer(t *testing.T) (*OAuthServer, *httptest.Server, *http.Client, *login_testutil.PassthroughProvider)

// signIn drives /authorize?login_hint=<handle> through the provider callback
// to completion and returns the final response.
func signIn(t *testing.T, client *http.Client, base string, handle string) *http.Response
```

  Model both on `TestOAuthServerRemembersLogin` in `login_hint_cookie_test.go`.

- [ ] **Step 1: Write failing tests** in `user_session_test.go`:
  - `TestCallbackStartsSession`: after `signIn`, the client's jar holds `habitat_session` for the server's host, and `oauthServer.userSessions.Read` on a request with that cookie returns the signed-in DID.
  - `TestForgetLoginEndsSession`: after `signIn` then `POST /forget`, the old cookie value no longer reads as a session and the response expires `habitat_session` as well as `habitat_login_hint`.
  - `TestNewLoginReplacesSession` (Review Focus 3): `signIn` as alice, then `signIn` with `login_hint` bob; alice's old cookie value reads `ok == false`; the jar's cookie reads bob.
  - `TestOrgSignInStartsSessionForMember`: drive an org (group) sign-in as in `group_login_test.go`; the resulting session's DID is the member's, not the org's.
- [ ] **Step 2: Run** `go test ./internal/oauthserver/ -run 'Session'` — expected: FAIL to compile.
- [ ] **Step 3: Implement.** In `HandleCallback`, call `o.userSessions.Start` in three places: next to `o.loginHint.set` for the personal branch (DID = `did`); after `requireGroupAuthorizer` succeeds in the group branch (DID = `hop.GroupAuthorizer`); after `completeGroupCreate` succeeds (DID = `hop.GroupAuthorizer`). A `Start` error is a server error response. `HandleForgetLogin` calls `End` before clearing the hint. Update all constructor call sites; tests pass `usersession.New(keyval_testutil.New(t))`.
- [ ] **Step 4: Run** `go test ./internal/oauthserver/... ./internal/pearserver/... ./cmd/pear/...` — expected: PASS.
- [ ] **Step 5: Commit** `feat(oauth): start a pear user session on sign-in, end it on forget-login`.

---

### Task 4: Skip the provider login in `HandleAuthorize`

**Files:**
- Modify: `internal/oauthserver/oauth_server.go` (`HandleAuthorize`); new file `internal/oauthserver/user_session.go` for the helper
- Test: `internal/oauthserver/user_session_test.go`

**Interfaces:**
- Consumes: `UserSessions`, `login.Router.SignedIn` (Task 2), `asksForAccount`, `continueToConsent`, `loginProof`.
- Produces (used by Tasks 5 and 6):

```go
// sessionFor returns the DID of r's user session when it may stand in for a
// provider login on requester: there is a session, the request does not ask
// for the account prompt, and stillSignedIn reports true for the DID. A
// session whose account is no longer signed in is ended. ok is false in
// every other case.
func (o *OAuthServer) sessionFor(
    ctx context.Context, w http.ResponseWriter, r *http.Request,
    requester fosite.AuthorizeRequester,
    stillSignedIn func(context.Context, syntax.DID) (bool, error),
) (did syntax.DID, ok bool, err error)
```

Behaviour in `HandleAuthorize`, after the create-group branch and before the remembered-login lookup:

1. Call `sessionFor` with `o.loginRouter.SignedIn`.
2. If the request has no subject and a session is usable, set the PAR subject to the session DID (as the remembered-login branch does with `UpdatePARSessionSubject`). The session takes precedence over the remembered cookie.
3. If the subject is a group account, continue to the opensocial page exactly as today (Task 6 handles the skip there).
4. If the subject equals the session DID, save the cookie and call `o.continueToConsent(ctx, w, r, session, requestKey, requester, loginProof{RequestKey: requestKey, Subject: did})`, then record `authorizeSuccess`. Do not call `loginRouter.Authorize`.
5. Otherwise proceed exactly as today.

- [ ] **Step 1: Write failing tests:**
  - `TestAuthorizeSkipsProviderWithSession`: after `signIn` as alice, a second `/authorize?login_hint=<alice>` with scopes redirects to `consentPath` (303) and the passthrough provider saw no second `Authorize` call (count calls via a counter added to the test provider if it has none).
  - `TestAuthorizeWithSessionAndNoHintUsesSession`: second `/authorize` with no `login_hint` and the login-hint cookie removed from the jar still redirects to `consentPath`, and the stored PAR subject is alice.
  - `TestAuthorizeNoScopesFinishesWithSession`: a second authorize requesting no scopes redirects to the client's `redirect_uri` with a `code`.
  - `TestAuthorizeDifferentHintIgnoresSession`: session alice, `login_hint` bob → redirect goes to the provider.
  - `TestAuthorizePromptLoginIgnoresSession`: `prompt=login` and `prompt=select_account` both go to the provider / disambiguation as they do without a session.
  - `TestAuthorizeSessionWithoutCredentialsFallsBack` (Review Focus 5): set `pds.SignedOut[alice] = true`; the second authorize goes to the provider, and alice's old session cookie value no longer reads.
  - `TestAuthorizeEndedSessionTakesProvider`: after `POST /forget`, authorize goes to the provider or disambiguation.
- [ ] **Step 2: Run** `go test ./internal/oauthserver/ -run 'Authorize.*Session|AuthorizeSkips|AuthorizeNoScopes|AuthorizeDifferentHint|AuthorizePromptLogin'` — expected: FAIL.
- [ ] **Step 3: Implement** `sessionFor` and the `HandleAuthorize` changes.
- [ ] **Step 4: Run** `go test ./internal/oauthserver/...` — expected: PASS, including the existing `TestOAuthServerRemembersLogin`.
- [ ] **Step 5: Commit** `feat(oauth): skip the provider login when the browser has a session for the account`.

---

### Task 5: Skip in the MCP authorize flow

**Files:**
- Modify: `internal/oauthserver/mcp.go` (`HandleMCPAuthorize`, `HandleMCPAuthorizeSubmit`)
- Test: `internal/oauthserver/mcp_session_skip_test.go` (new; `mcp_session_test.go` already exists for another purpose)

**Interfaces:**
- Consumes: `sessionFor` (Task 4), `continueToConsent`.

Behaviour:

- `HandleMCPAuthorize`, after the PAR session is stored and the cookie saved: resolve the request's `login_hint` (if any) with `resolveLoginHint`. If `sessionFor` gives a DID and the hint is empty or resolves to that DID, set the PAR subject to it, re-read the requester from storage, and call `continueToConsent` with `loginProof{RequestKey: requestKey, Subject: did}` (MCP clients always land on the consent picker). Otherwise redirect to the handle prompt as today.
- `HandleMCPAuthorizeSubmit`, after the handle resolves and the PAR subject is updated: if `sessionFor` gives that same DID, do not call `loginRouter.Authorize`; store the login proof and request key in the cookie the way `continueToConsent` does and respond `{"redirect": consentPath}`. Extract the cookie-writing half of `continueToConsent` into a helper both use rather than duplicating it.

- [ ] **Step 1: Write failing tests**, reusing the MCP client registration helpers in `mcp_test.go`:
  - `TestMCPAuthorizeSkipsPromptWithSession`: after `signIn` as alice, `GET` the MCP authorize URL (valid `resource`, PKCE) → 303 to `consentPath`, not `MCPAuthorizePagePath`.
  - `TestMCPAuthorizeHintForOtherAccountShowsPrompt`: with `login_hint` naming bob → 303 to `MCPAuthorizePagePath`.
  - `TestMCPAuthorizePromptLoginShowsPrompt`: `prompt=login` → `MCPAuthorizePagePath`.
  - `TestMCPSubmitSkipsProviderWithSession`: session alice; authorize with `login_hint` bob so the prompt is shown; submit handle alice → JSON `redirect == consentPath` and no provider `Authorize` call.
  - `TestMCPSubmitOtherAccountTakesProvider`: session alice, submit handle bob → `redirect` is the provider URL.
- [ ] **Step 2: Run** `go test ./internal/oauthserver/ -run 'MCPAuthorize.*Session|MCPSubmit|MCPAuthorizeHint|MCPAuthorizePrompt'` — expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test ./internal/oauthserver/...` — expected: PASS.
- [ ] **Step 5: Commit** `feat(oauth): use the pear session in the MCP authorize flow`.

---

### Task 6: Skip the member's nested login in org sign-in

**Files:**
- Modify: `internal/oauthserver/oauth_server.go` (`HandleOpensocial`, POST branch)
- Test: `internal/oauthserver/user_session_test.go`

**Interfaces:**
- Consumes: `sessionFor` (with `stillSignedIn` = a closure over `o.loginRouter.Pds.SignedIn(ctx, did.String())`), `requireGroupAuthorizer`, `continueToConsent`.

Behaviour: after `memberID` is resolved and `requireGroupAuthorizer(orgDID, memberID)` passes, if `sessionFor` gives `memberID`, call `continueToConsent` with `loginProof{RequestKey: requestKey, Subject: orgDID, Authorizer: memberID}` instead of starting the PDS login. The membership check always runs first.

- [ ] **Step 1: Write failing tests**, following `group_login_test.go`'s setup:
  - `TestOrgSignInSkipsNestedLoginWithSession`: member has a session (from a personal `signIn`); POST to the opensocial handler with the member's handle → 303 to `consentPath`; no PDS `Authorize` call.
  - `TestOrgSignInWithSessionStillChecksMembership` (Review Focus 4): the session's member is not (or no longer) a member of the org → 401, no redirect.
  - `TestOrgSignInOtherMemberTakesProvider`: session is alice, form handle is bob (a member) → redirect to the provider.
- [ ] **Step 2: Run** `go test ./internal/oauthserver/ -run OrgSignIn` — expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test ./internal/oauthserver/...` — expected: PASS.
- [ ] **Step 5: Commit** `feat(oauth): let a pear session stand in for a member's nested login`.

---

### Task 7: Session endpoints for pear-pages

**Files:**
- Create: `internal/oauthserver/user_session_endpoints.go`
- Modify: `internal/oauthserver/oauth_server.go` (`loginHop`, `HandleCallback`), `cmd/pear/main.go` (route registration next to `/oauth/forget-login`)
- Test: `internal/oauthserver/user_session_endpoints_test.go`

**Interfaces:**
- Produces:

```go
const (
    UserSessionPath       = "/ui-api/session" // GET
    UserSessionSignInPath = "/ui-api/sign-in" // POST
)

// GET: 200 {"did": "...", "handle": "..."} for the request's session
// (handle omitted when it does not resolve), else 401.
func (o *OAuthServer) HandleUserSession(w http.ResponseWriter, r *http.Request)

// POST {"handle": "...", "return_to": "/ui/..."}:
//   - 400 when return_to is not acceptable (see validReturnTo) or the handle
//     does not resolve to a personal account;
//   - {"redirect": return_to} when the browser already has a session for
//     that account;
//   - otherwise starts the account's provider login and answers
//     {"redirect": <provider URL>}.
func (o *OAuthServer) HandleUserSessionSignIn(w http.ResponseWriter, r *http.Request)

// validReturnTo reports whether p is a same-origin path under /ui/.
func validReturnTo(p string) bool
```

- `loginHop` gains `ReturnTo string \`json:"t,omitempty"\``. A hop with `ReturnTo` set has `Subject` = the account and no `RequestKey`.
- `HandleCallback`: immediately after `takeLoginHop`, if `hop.ReturnTo != ""`: run `o.loginRouter.Exchange(ctx, hop.Subject, r.URL.Query(), hop.ProviderStateKey)`, then `loginHint.set`, `userSessions.Start`, save the cookie and `303` to `hop.ReturnTo`. This path never touches PAR storage and never mints tokens.
- `validReturnTo`: parse with `url.Parse`; accept only when scheme, host and user are empty, the raw string starts with `/ui/`, contains no backslash, and `path.Clean(u.Path)` still starts with `/ui/`.
- A group DID as the handle is refused (400): sessions belong to people.
- Both endpoints require the request's `Origin` header, when present, to equal the server's issuer origin; `HandleUserSessionSignIn` also requires `Content-Type: application/json`.

- [ ] **Step 1: Write failing tests:**
  - `TestValidReturnTo` (Review Focus 1), table-driven: accepts `/ui/memory/share?id=abc`, `/ui/`; rejects `""`, `/`, `/uix`, `/ui`, `//evil.example`, `//evil.example/ui/`, `https://evil.example/ui/`, `/ui/../oauth/authorize`, `/ui\\evil`, `\\/evil.example`, `/ui/%2e%2e/oauth` .
  - `TestUserSessionEndpoint`: 401 with no session; after `signIn`, 200 with the DID and handle.
  - `TestUserSessionCookieGone` (Review Focus 2): with a cookie whose record was deleted from the store → 401 and the response expires the cookie.
  - `TestSignInWithExistingSessionReturnsReturnTo`: session alice, POST `{handle: alice, return_to: "/ui/x"}` → `{"redirect": "/ui/x"}`.
  - `TestSignInRunsProviderThenReturns`: no session; POST → `redirect` is the provider URL; following it through `/oauth-callback` ends in a 303 to `/ui/x`, with a session for alice and a login-hint cookie set, and no `code` parameter anywhere.
  - `TestSignInRejectsBadReturnTo`: `return_to: "//evil.example"` → 400.
  - `TestSignInRejectsGroupAccount`: handle of a group → 400.
  - `TestSignInRejectsCrossOrigin`: `Origin: https://evil.example` → 403.
- [ ] **Step 2: Run** `go test ./internal/oauthserver/ -run 'ValidReturnTo|UserSession|SignIn'` — expected: FAIL to compile.
- [ ] **Step 3: Implement** the handlers, the `HandleCallback` branch and the two `mux.HandleFunc` registrations in `cmd/pear/main.go`.
- [ ] **Step 4: Run** `go test ./internal/oauthserver/... ./cmd/pear/...` — expected: PASS.
- [ ] **Step 5: Commit** `feat(oauth): who-am-I and first-party sign-in endpoints for pear-pages`.

---

### Task 8: pear-pages session helper and sign-in page

**Files:**
- Create: `typescript/apps/pear-pages/src/lib/session.ts`, `typescript/apps/pear-pages/src/lib/session.test.ts`, `typescript/apps/pear-pages/src/routes/login/session.tsx`

**Interfaces:**
- Consumes: `GET /ui-api/session`, `POST /ui-api/sign-in` (Task 7).
- Produces:

```ts
export type PearSession = { did: string; handle?: string };

// Resolves the signed-in user, or null on 401. Throws on any other failure.
export function fetchSession(): Promise<PearSession | null>;

// The pear-pages URL (including the /ui base path) that signs the user in
// and comes back to returnTo, which must be a path starting with /ui/.
export function signInUrl(returnTo: string): string; // "/ui/login/session?return_to=<encoded>"

// For route loaders: returns the session, or navigates the window to
// signInUrl(current path + search) and never resolves.
export function requireSession(): Promise<PearSession>;
```

- Route `/login/session` (`createFileRoute("/login/session")`), search `{ return_to: string }`. It is `routes/login/mcp.tsx` with these differences: title "Sign in"; the handle field is prefilled from the remembered login (`rememberedLogin` in `typescript/internal`); submit POSTs `{ handle, return_to }` as JSON to `/ui-api/sign-in` and sets `window.location.href` to the response's `redirect`; a non-OK response shows its `message` as the form's root error. On mount, if `fetchSession()` already returns a session, go to `return_to` at once.

- [ ] **Step 1: Write failing tests** in `session.test.ts` (vitest, mocked `fetch`): `fetchSession` returns the body on 200, `null` on 401, rejects on 500; `signInUrl("/ui/memory/share?id=a b")` equals `"/ui/login/session?return_to=%2Fui%2Fmemory%2Fshare%3Fid%3Da%20b"`.
- [ ] **Step 2: Run** `moon run pear-pages:test` — expected: FAIL (module not found). If pear-pages has no `test` task, run `pnpm --filter pear-pages exec vitest run src/lib/session.test.ts`.
- [ ] **Step 3: Implement** `session.ts` and the route.
- [ ] **Step 4: Run** `moon run pear-pages:build pear-pages:lint-check` and the test command from Step 2 — expected: PASS.
- [ ] **Step 5: Commit** `feat(pear-pages): session helper and first-party sign-in page`.

---

### Task 9: Whole-change verification

- [ ] **Step 1:** `go test ./...` — expected: PASS.
- [ ] **Step 2:** `moon run pear:migration-check` — expected: PASS with no new migration (keyval only).
- [ ] **Step 3:** `moon run e2e:test -- tests/member-login.spec.ts tests/mcp-scopes.spec.ts` — expected: PASS. These suites sign in more than once per browser context; if one now lands on consent where it expected a provider page, update the test to the new, intended behaviour and say so in the commit message.
- [ ] **Step 4:** Update `internal/oauthserver/README.md` with a short "User session" section: what creates it, what it skips, what ends it, the two `/ui-api` endpoints.
- [ ] **Step 5: Commit** `docs(oauth): describe the pear user session`.
