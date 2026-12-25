# OAuth Refactor Stage 1: Packages Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Move browser sign-ins and credential connections out of `internal/oauthserver` into packages of their own, changing nothing anyone can see.

**Architecture:** `internal/signin` owns who is signed in to a browser. `internal/connections` owns offering, narrowing and connecting credentials. For now `oauthserver` imports both, because the authorization flow stays there until stage 3. `NewOAuthServer` builds both, so its signature and its callers barely change.

**Tech Stack:** Go 1.26, `go.laravel.com` (`web`, `routing`, `inertia`, `webtest`), keyval.

**Spec:** `docs/superpowers/specs/2026-12-25-oauth-refactor-design.md` ("Structure", "Stages" item 1)

## Before starting

[PR 1886](https://github.com/habitat-network/habitat/pull/1886) is on `main` (`e5a1ecc2`). Do this before [PR 1885](https://github.com/habitat-network/habitat/pull/1885) merges. Stage 0 can land before, after or between these tasks. Each task is one PR.

## Global Constraints

- No behaviour change: the same URLs, page names, props, messages, cookie, session keys (`browser`, `accounts`), keyval keys, metric names and log messages. Stored records may gain an optional field (Task 2) and lose none. A sign-in in progress survives the deploy.
- Move code; don't improve it. Doc comments move too, edited only where they name something that moved.
- Tests that drive a browser stay in `oauthserver`. In them, only names from the rename tables change. A changed expectation means the move broke something.
- `signin` must not import `fosite`, `oauthserver`, `connections`, `atgrp` or `login`. `connections` must not import `fosite`, `oauthserver`, `atgrp` or `login`.
- Use `git mv` where a file moves mostly whole, so history follows it.
- Before each PR: `go test ./...`, `moon run root:lint-check`, `moon run root:format-check`.

## Review Focus

1. **A connection started before the deploy and finished after it.** The callback must still find the record under `oauth_flows`, key `cred:<state>`. Task 2, `TestFlowReadsTodaysRecord`.
2. **A connection that comes back after the 10-minute request expired.** The credential is still saved, and the person sees the expired message. Existing `TestCredentialCallbackAfterRequestExpired`, unchanged.
3. **Someone whose roles changed while they were at the provider.** The callback must not start checking grantable scopes, which it doesn't do today. That is why `Consents` has two methods. Task 2, `TestCallbackDoesNotRecheckScopes`.
4. **A form of secrets that fails.** No submitted value reaches the page or the log. Existing `TestCredentialConnectFormError`, unchanged.
5. **Someone signed in when the deploy happens.** They stay signed in. Task 1, `TestAccountsReadTodaysSession`.

---

### Task 1: `internal/signin`

**Files:**
- Create: `internal/signin/{signin,accounts,pages,paths,cookie,resolve,metrics}.go`, `internal/webui/respond.go`
- Remove: `internal/oauthserver/{accounts,login_hint_cookie}.go`
- Modify: `internal/oauthserver/{session,browser,oauth_server,mcp,group_create,metrics,flows}.go`, `internal/pear/services/services.go`
- Test: move `accounts_test.go`, `login_hint_test.go`, the first two tests of `login_hint_cookie_test.go`, and `TestSafeReturn` and `TestWithLoginHint` from `session_test.go`

| File | From `oauthserver` |
| --- | --- |
| `signin.go` | the `Service`, `BrowserID`, `browserOf`, `signIn`, `accounts`, `isSignedIn`, `pickAccount`, `hintedDID`, `handleOf` |
| `accounts.go` | `accounts.go` |
| `pages.go` | the sign-in page (GET), the chooser, sign-out |
| `paths.go` | `safeReturn`, `parseLocalPath`, `signInURL`, `withLoginHint` |
| `cookie.go` | `login_hint_cookie.go`, except `asksForAccount` and `prompts`, which read the OAuth request and go to `oauth_server.go` |
| `resolve.go` | `EmailIdentityResolver`, `resolveLoginHint` |
| `metrics.go` | the `oauth.session.sign_in` and `oauth.session.sign_out` counters, names unchanged |

What stays until stage 2: the provider callback, `startLogin`, `completeLogin`, `completeSignIn`, and the sign-in page's POST. They serve authorization requests too, and the POST has to know whether an account is a group.

**Interfaces:**
- Produces, in `signin`:

```go
func New(
	secret []byte, issuer string, domain CookieDomain, dir identity.Directory,
	emails EmailIdentityResolver, meter metric.Meter, now func() time.Time,
) (*Service, error)

func Browser(r *web.Request) BrowserID
func SafeReturn(raw string) string
func WithLoginHint(path string, did syntax.DID) string
func PageURL(returnPath, loginHint string) string

func (s *Service) Routes(rt *routing.Router)
func (s *Service) SignIn(r *web.Request, person syntax.DID)
func (s *Service) Accounts(r *web.Request) []Account
func (s *Service) IsSignedIn(r *web.Request, person syntax.DID) bool
func (s *Service) Require(r *web.Request) (syntax.DID, *web.Response)
func (s *Service) Resolve(ctx context.Context, typed string) (syntax.DID, error)
func (s *Service) HandleOf(ctx context.Context, did syntax.DID) string
func (s *Service) Remember(ctx context.Context, person syntax.DID) *http.Cookie
func (s *Service) Remembered(r *http.Request) (RememberedLogin, bool)
func (s *Service) Forget() *http.Cookie
```

- Produces, in `webui`: `func SeeOther(loc string) *web.Response` and `func FormError(page, field, message string) *web.Response`, moved so both packages can use them.

Renames, for the tests that stay and for rebasing PR 1885:

| Before | After |
| --- | --- |
| `browserOf(r)` | `signin.Browser(r)` |
| `o.accounts(r)`, `account` | `o.signin.Accounts(r)`, `signin.Account` |
| `o.isSignedIn`, `o.signIn` | `o.signin.IsSignedIn`, `o.signin.SignIn` |
| `o.pickAccount(r)` | `o.signin.Require(r)` |
| `o.resolveLoginHint`, `o.handleOf` | `o.signin.Resolve`, `o.signin.HandleOf` |
| `o.loginHint.set(ctx, o.directory, did)` | `o.signin.Remember(ctx, did)` |
| `o.loginHint.read`, `o.loginHint.clear` | `o.signin.Remembered`, `o.signin.Forget` |
| `remembered.display()` | `remembered.Display()` |
| `safeReturn`, `withLoginHint`, `signInURL` | `signin.SafeReturn`, `signin.WithLoginHint`, `signin.PageURL` |
| `sessionSignInPath`, `sessionChoosePath`, `sessionSignOutPath` | `signin.PagePath`, `signin.ChoosePath`, `signin.SignOutPath` |
| `LoginHintCookieName`, `CookieDomain`, `EmailIdentityResolver` | the same names in `signin` |
| `seeOther`, `formError` | `webui.SeeOther`, `webui.FormError` |

- [ ] **Step 1: Pin the session format.** Before moving anything, add `TestAccountsReadTodaysSession` to `internal/oauthserver/session_test.go`. A test-only route puts the raw value `[{"did":"did:plc:alice","expiresAt":"<now + 1h>"}]` under the session key `accounts`; the probe route must then list Alice.
- [ ] **Step 2: Run** `go test ./internal/oauthserver/`. Expected: PASS. This is the baseline.
- [ ] **Step 3: Move `seeOther` and `formError` to `webui`** and update callers. Run `go test ./internal/webui/ ./internal/oauthserver/`. Expected: PASS.
- [ ] **Step 4: Create `signin`** with the code and pure tests above. `Account`'s and `RememberedLogin`'s JSON tags don't change. Run `go test ./internal/signin/`. Expected: PASS.
- [ ] **Step 5: Use it from `oauthserver`.** `NewOAuthServer` builds the service, passing `func() time.Time { return o.now() }` so tests that set `o.now` still move the clock. `BrowserRoutes` calls `o.signin.Routes(rt)` and registers `rt.Post(signin.PagePath, o.sessionSignIn)` itself. `HandleForgetLogin` stays as a method that sets `o.signin.Forget()`, so `routes.go` doesn't change. `services.go` uses `signin.CookieDomain`.
- [ ] **Step 6: Run** `go test ./internal/signin/ ./internal/oauthserver/ ./internal/pear/... ./pkg/oauthclient/`. Expected: PASS.
- [ ] **Step 7: Check the boundary**

```bash
go list -f '{{join .Imports "\n"}}' ./internal/signin | grep -E 'fosite|oauthserver|connections|atgrp|internal/login$'
```

Expected: no output.

- [ ] **Step 8: Commit** `[oauth]: move browser sign-ins to their own package`

### Task 2: `internal/connections`

**Files:**
- Create: `internal/connections/{connections,entries,narrow,scopes,connect,flow}.go`, `internal/connections/testutil/store.go`
- Remove: `internal/oauthserver/{credential_connect,credential_consent}.go`
- Modify: `internal/oauthserver/{credential_scopes,flows,group_login,browser,oauth_server,permission}.go`
- Create: `internal/oauthserver/consents.go`
- Test: move `TestCredentialEntries*`, `TestNarrowCredentials` and `TestValidateCredentialScopes`; create `internal/connections/flow_test.go`

| File | From `oauthserver` |
| --- | --- |
| `connections.go` | the `Service`, its interfaces, `Routes` |
| `entries.go` | `credentialEntry` and its parts, `credentialEntries`, `offeredEntries`, `grantedEntry`, `offerConnect`, the state and note constants |
| `narrow.go` | `grantedCredentials`, `credentialsByProvider`, `narrowCredentials`, `narrowProvider` |
| `scopes.go` | `credentialScopePrefix`, `validateCredentialScopes`, `credentialProviders`, `withoutCredentialScopes`, `withheldCredentialScopes` |
| `connect.go` | `connectCredential`, `requireConnectable`, `freeNames`, `startCredentialRedirect`, `credentialCallback`, `credentialFailed`, `redact` |
| `flow.go` | `credentialFlow`, `saveCredentialState`, `credentialState` |

**Interfaces:**
- Consumes: `signin.Browser`, `signin.BrowserID`, `webui.SeeOther` from Task 1
- Produces, in `connections`:

```go
// Store is today's oauthserver.Credentials. Providers is CredentialProviders.
type Store interface{ /* unchanged */ }
type Providers interface{ Requestable(id credentials.ProviderID) bool }
// Roles is the one method of oauthserver.Groups this package needs.
type Roles interface{ AllowsCredential(/* unchanged */) (bool, error) }

// Grantable is today's grantable.
type Grantable struct{ Granted, Withheld []string }

// Consent is a consent request a connection is being made for.
type Consent struct {
	Return      string // the consent page's path, with its request
	Org, Member syntax.DID
	Requested   []string
}

// Consents looks up consent requests. Temporary: stage 3 replaces it with a
// return path.
type Consents interface {
	// Consent returns the request key names if this browser's person may act
	// on it. A non-nil response means stop. When only the request itself has
	// expired, Org and Member are still set beside the response, so a
	// connection already made at the provider can be kept.
	Consent(r *web.Request, key string) (Consent, *web.Response)
	// Grantable splits the scopes c asks for by what its member's roles hold.
	Grantable(ctx context.Context, c Consent) (Grantable, *web.Response)
}

func New(store Store, providers Providers, roles Roles, consents Consents, kv keyval.Store, issuer string) *Service

func (s *Service) Routes(rt *routing.Router)
func (s *Service) CheckRequested(scopes []string) error
func (s *Service) Entries(ctx context.Context, org, member syntax.DID, g Grantable) ([]Entry, error)
func (s *Service) Narrow(ctx context.Context, org syntax.DID, g Grantable, chosen map[string][]string) ([]string, error)
func TakeFailure(r *web.Request) (Failure, bool)

func WithoutCredentials(scopes []string) []string
func Withheld(requested, granted []string) []string

var ErrNotOffered = errors.New("connections: connection not offered")
```

`kv` is the store `NewOAuthServer` receives; `New` takes the `oauth_flows` namespace of it. `store` and `providers` may be nil, as today. `Routes` registers `POST /oauth/consent/credential` and `GET /oauth/credential-callback`.

- [ ] **Step 1: Pin two behaviours, before moving anything**

In `internal/oauthserver/credential_connect_test.go`, `TestCallbackDoesNotRecheckScopes`: start a redirect connection, make `fakeGroups.AuthorizeGroupScopes` hold nothing, then follow the callback. The connection is completed and the browser goes to the consent page's path. In `internal/oauthserver/flows_test.go`, `TestFlowReadsTodaysRecord`: put `{"b":"browser-1","v":{"r":"req-1","p":"openai.com"}}` at `cred:state-1`; `credentialState` returns that request and provider with `Used` false, and the next call returns `Used` true.

- [ ] **Step 2: Run** `go test ./internal/oauthserver/`. Expected: PASS.
- [ ] **Step 3: Move the pure parts** (`entries.go`, `narrow.go`, `scopes.go`) with their tests. `fakeCredentials` becomes `testutil.Store`, its fields exported, since both packages' tests use it. `scopeStrategySelf` stays in `permission.go`; give `connections` its own copy of that constant. `CheckRequested` returns a plain error, and `checkCredentialScopes` in `oauthserver` still wraps it as `fosite.ErrInvalidScope`. `Narrow` covers `offeredEntries` and `narrowCredentials`; `narrowedScopes` keeps the responses, matching `ErrNotOffered`.
- [ ] **Step 4: Run** `go test ./internal/connections/... ./internal/oauthserver/`. Expected: PASS.
- [ ] **Step 5: Move the handlers and the flow record.** Move `TestFlowReadsTodaysRecord` too. `oauthserver/consents.go` implements `Consents` on a small type holding the `*OAuthServer`:
  - `Consent` is `consentRequest`, returning `pagePath(consentPath, key)` as `Return`. When `pageRequest` stops, it fills `Org` and `Member` only if the saved proof belongs to this browser, its person is signed in, and `requireGroupAuthorizer` passes, exactly as `credentialCallback` checks today.
  - `Grantable` is `grantableScopes`.
  - The callback completes the connection when it gets a stop with `Member` set, logs a failure, and sends the stop.
  - A reloaded callback (`Used`) goes straight to the consent page without calling `Consent`, as today. `connections` needs the path for that, so give the record a third field, `"t"`, holding `Return`. When it is empty, in a record from before the deploy, use `/ui/login/consent?request=<r>`.
- [ ] **Step 6: Wire it.** `NewOAuthServer` builds the service after applying the options. `WithCredentials` and `WithCredentialProviders` stay, taking `connections.Store` and `connections.Providers`. `BrowserRoutes` calls `o.connections.Routes(rt)`. `consentPage` uses `Entries` and `TakeFailure`; the prop is still `credentialError`.
- [ ] **Step 7: Run** `go test ./internal/connections/... ./internal/oauthserver/ ./internal/pear/...`. Expected: PASS.
- [ ] **Step 8: Check the boundary**

```bash
go list -f '{{join .Imports "\n"}}' ./internal/connections | grep -E 'fosite|oauthserver|atgrp|internal/login$'
```

Expected: no output.

- [ ] **Step 9: Commit** `[credentials]: move connecting credentials out of the OAuth server`

### Task 3: Documentation, and a full check

**Files:**
- Modify: `internal/oauthserver/README.md`, the package comment in `internal/webui/webui.go`
- Create: package comments in `internal/signin/signin.go` and `internal/connections/connections.go`

- [ ] **Step 1: Update the text.** Each package comment says what the package owns and what it knows nothing about, from the design's Structure table. The README's "Browser sessions and flow state" section names the new packages. `webui.go`'s comment says `oauthserver` and `connections` both keep records in `oauth_flows`.
- [ ] **Step 2: Run everything:** `go test ./...`, `moon run root:lint-check`, `moon run root:format-check`, and the sign-in and group e2e tests with `moon run e2e:test -- tests/groups.spec.ts`. Expected: PASS with no e2e file changed.
- [ ] **Step 3: Commit** `[oauth]: describe the sign-in and connections packages`

## Rebasing PR 1885

Its author does this once Task 2 lands.

- `connection_page.go`, `client_page.go` and `return_to.go` move to `internal/connections`; their handlers become methods of `connections.Service`.
- Apply Task 1's rename table.
- Its flow record's `Page` field stays beside the `"t"` field Task 2 adds: a record has one or the other.
- It adds methods to `Groups` and `Credentials`. Put those it needs on `connections.Roles` and `connections.Store`.
