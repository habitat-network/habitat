# Pear Session and Connection Page Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Two pages on pear's signed-in browser session (connect an account, enter an org's own OAuth client) that apps link to with hints in the URL.

**Architecture:** The pages are handlers of `internal/connections`. `internal/signin` says who a page acts as, and knows nothing about them. A connection made at a vendor has one kind of record, for consent and for the pages: who connects what, and a path on pear to go back to. Consent goes back to its page. The connection page goes back to a finish step of its own, which reads how the connection ended and applies the `return_to` rules. Nothing in a link is trusted: every hint is checked again against the session, live membership, role policy and the app-access record.

**Tech Stack:** Go, `go.laravel.com` (`web`, `routing`, `inertia`, `webtest`), keyval, `internal/credentials`, `internal/atgrp`; React with Inertia in `typescript/apps/pear-pages`; `typescript/internal`; vitest.

**Spec:** `docs/superpowers/specs/2026-12-18-pear-session-and-connection-page-design.md`. For package boundaries and the credential callback, `docs/superpowers/specs/2026-12-25-oauth-refactor-design.md` ("Structure", "Sign-in", "Connections").

> **Rewritten 2026-12-26.** The first version put everything in `internal/oauthserver`. The session has since shipped, and stages 0 to 4 of the OAuth refactor moved or replaced what the pages were built on. This version keeps what is done as a summary and plans what is left: moving the pages, which are written and tested on this branch, onto that code. The first version is in this file's git history.

## Where things stand

| Part of the spec | State |
| --- | --- |
| The session: browser ID, signed-in people, chooser, sign-in and sign-out pages, headers | On `main` ([PR 1886](https://github.com/habitat-network/habitat/pull/1886)), since moved to `internal/signin` and `internal/webui` |
| Connection page, client page, `Provider.ClientForm` | Written on this branch ([PR 1885](https://github.com/habitat-network/habitat/pull/1885)); doesn't merge with `main` |
| Link helper and the app's MCP page | Written on this branch; `main` didn't touch it |

## What changed on `main`, and what it means here

| Change | Consequence for the pages |
| --- | --- |
| `internal/oauthserver` was split: `signin` (people), `connections` (credentials), `authorize` (a request in the browser), `oauthserver` (protocol only) | The pages stay in `connections`. Nothing of theirs is in `oauthserver` except one lookup, `RedirectURIs` |
| `signin.Service` runs a sign-in from start to finish (`Start`, `Completed`) and serves `/oauth-callback`. `SignIn` is no longer exported | The pages still call `Require`, `IsSignedIn`, `Browser` and `ChoosePath`. They need `handleOf` exported. Test fixtures must sign people in through a provider |
| The `habitat_login_hint` cookie is gone ([PR 1899](https://github.com/habitat-network/habitat/pull/1899)) | Nothing to clear on sign-out; the sign-in page is prefilled from `login_hint` alone |
| Consent requests are interactions in `authorize`. `connections.Consents` and `Consent` are gone; consent calls `Service.Connect(r, Target, provider, values)` | This branch's `consents.go` and its `requireConnectable` go. `main`'s `requireManager` replaces its `requireManage` |
| The callback's record is `{Org, Member, Provider, Return, Used}`. A record without `Member` counts as expired | This branch's `Page` record inside it goes; see "One record" below |
| `connections.New` is called before `NewOAuthServer`, which takes `conns.CheckRequested` | The lookup of a client's redirect URIs has to be a function that is called later, not the server itself |
| `/ui/login/*` became `/ui/authorize/*`; `CredentialSection` takes `fields` (request, account, member) | Only its form's inputs collide with this branch's `CredentialFields` |

Trying the merge with `main`'s side of every conflict, only `internal/connections` fails to build.

### One record

`main`'s record gains two fields, and both callers use it:

```go
type credentialFlow struct {
	Org      syntax.DID `json:"o"`
	Member   syntax.DID `json:"m"` // who started it, and who completes it
	Provider string     `json:"p"`
	Return   string     `json:"t"` // the path on pear to go back to
	Used     bool       `json:"u,omitempty"`
	// Owner is whom the connection is for. Anything but ownerMember is the
	// org's, also "", which records from before this field have.
	Owner connectionOwner `json:"w,omitempty"`
	// Reports is set when Return shows how connecting ended, refusals too.
	// Otherwise the callback answers those itself.
	Reports bool `json:"x,omitempty"`
}
```

How connecting ended is kept under a key of its own, with the org and the browser. A second hit of the callback rewrites the flow's record, and would lose an outcome kept inside it. (Changed while building; the first draft kept it in the record.)

- The app's `return_to` is not stored. The submit checks it, puts it in the finish step's own URL, and the finish step checks it again. So an app whose access was removed while the member was at the vendor no longer gets them back, and they end on pear's "Done" page. The same happens if the app's metadata can't be fetched at that moment.
- `Reports` is there because consent and the pages answer refusals differently: consent shows a 403, the page sends the app an error code. Consent's answers don't change.

## Global Constraints

- Nothing in a link is trusted: not who the member is, which org they act for, or where to send them afterwards.
- No secret (API key, token, client secret, vendor `code`) appears in a response body, flash value, log line or redirect URL. Use `redact` for messages built from provider errors.
- `connections` may import `signin`. It must not import `oauthserver`, `authorize`, `atgrp`, `login` or `fosite`. `oauthserver`, `signin` and `authorize` don't import anything new because of the pages.
- Consent behaves as it does on `main`. `main`'s tests in `internal/authorize` and `internal/connections` keep what they assert.
- Public URLs: `/ui/connections/connect`, `/ui/connections/client`, `/oauth/credential-callback`. `/ui/connections/finish` is new and internal; apps never link to it.
- `login_hint` never signs anyone in. A page's forms post to the URL it was shown at, `login_hint` included; the submit acts as that person, or goes to sign-in and changes nothing.
- A bad `return_to` is never an error and never followed. An app's client is looked up only after the org's app-access record for it is found, since anyone can put any URL in a link.
- A non-member and an unknown org get the same status and message.
- Return codes: `cancelled`, `denied`, `expired`, `failed`. Success adds `connection` and `provider`.
- Every GET of the pages changes nothing, and every check runs again on POST and on the vendor's callback.
- Go conventions in `.claude/rules/go-conventions.md`. Never skip or disable a test. No `git rebase` or force-push on this branch: merge.
- After `moon` commands, revert `go.mod`, `go.sum`, `go.work.sum`, `cmd/pear/go.mod` and `cmd/pear/go.sum` if they changed beyond the merge.

## Review Focus

1. **The callback of a connection started during consent, after this lands.** Same redirects, 403s and messages as on `main`. `main`'s `TestCallbackRefused` and `TestCredentialCallback*` pass unedited (Tasks 1 and 2).
2. **A connection in progress at a vendor when this deploys.** Its record has no `Owner`; it completes as the org's and needs `manage`. Task 2, `TestCallbackOfARecordWithoutOwner`.
3. **Opening the finish step's URL with someone else's `state`, or a `return_to` edited to another site.** Another browser gets the "expired" page; an edited `return_to` ends on "Done". Task 2, `TestFinishStep`.
4. **Reloading at any point after the vendor.** The callback connects once; the callback and the finish step both end where the first visit did. Task 2, `TestConnectPageCallbackReload`.
5. **A person signed in for an app's authorization request who then opens a connection link.** They are signed in to the browser, so the page opens with no second sign-in. Task 3, `TestConnectionPageAfterAuthorizing`.

## File Structure

| File | Responsibility |
| --- | --- |
| `internal/connections/connections.go` | `Store`, `Roles`, `RedirectURIs`, `Target`, `New`, `Routes` |
| `internal/connections/connect.go` | consent's `Connect`, the vendor callback, `redact` |
| `internal/connections/flow.go` | the callback's record |
| `internal/connections/connection_page.go` | the connection page and its checks |
| `internal/connections/finish.go` (new) | the finish step, and how a visit to either page ends |
| `internal/connections/client_page.go` | the client page |
| `internal/connections/return_to.go` | `validReturn`, `finishURL` |
| `internal/oauthserver/request.go` | `RedirectURIs` |
| `internal/pear/services/services.go` | wiring |

---

### Task 1: Merge `main`, with the pages building and passing on it

One merge commit. It keeps this branch's `Page` record for now, so the diff is only about the packages that moved.

**Files:**
- Take `main`'s side whole: `internal/oauthserver/oauth_server.go`, `internal/oauthserver/README.md`, `pkg/oauthclient/jwt_bearer_test.go`
- Delete: `internal/oauthserver/consents.go`, `internal/oauthserver/connection_pages_test.go` (Task 3 brings its end-to-end test back)
- Resolve by hand: `internal/connections/{connections,connect,flow}.go`, `connect_test.go`, `internal/authorize/group_login_test.go`, `typescript/apps/pear-pages/src/components/CredentialSection.tsx`
- Modify: `internal/connections/{connection_page,client_page,return_to}.go`, `page_test.go`, `return_to_test.go`, `entries_test.go`, `flow_test.go`, `internal/authorize/{group_login,setup_test}.go`, `internal/oauthserver/request.go`, `request_test.go`, `internal/pear/services/services.go`

**Interfaces:**
- Produces, in `connections.go`:
```go
// RedirectURIs returns the redirect URIs of the app clientID names. It may
// fetch the URL that clientID is.
type RedirectURIs func(ctx context.Context, clientID string) ([]string, error)

func New(
	store Store, providers Providers, roles Roles, redirectURIs RedirectURIs,
	people *signin.Service, kv keyval.Store, issuer string,
) *Service

// Roles gains, beside AllowsCredential (*atgrp.Store has all three):
IsMember(ctx context.Context, group, actor syntax.DID) (bool, error)
About(ctx context.Context, group syntax.DID) (atgrp_api.OrgAtgrpAbout, error)
// HasAppAccess reports whether group has an app-access record for clientID.
HasAppAccess(ctx context.Context, group syntax.DID, clientID string) (bool, error)
```
- `Store` keeps this branch's extra methods: `GetConnection`, `Provider`, `OrgClientFor`, `AppProviders`, `PutClient`, `ListClientConnections`, `OrgClientSecretNames`.
- Produces, in `oauthserver/request.go`:
```go
// RedirectURIs returns the redirect URIs of the client clientID names, which
// may be registered with pear or described by the document at that URL. The
// caller checks first that clientID is worth fetching.
func (o *OAuthServer) RedirectURIs(ctx context.Context, clientID string) ([]string, error)
```
- Produces, in `signin`: `handleOf` renamed `HandleOf` (this branch has it; the merge applies it).
- Removed: `connections.Apps`, the `apps` adapter, and `HasAppAccess` from `authorize.Groups`, where git merges it in without a conflict.

**How the hand-resolved parts come out:**
- `Service` has `main`'s fields plus `redirectURIs`. The pages say `s.people` where they said `s.signin`.
- `connect.go` is `main`'s, with these kept from this branch: `freeNames` takes the member (consent passes `""`), `stateOf`, `connectFailure`, `redact` replacing the longest value first, and `callbackSecrets` passed to `credentialFailed` from the callback, so the vendor's `code` isn't logged. Drop this branch's `requireManage` and `msgCantConnectHere` for `requireManager` and `MsgCannotConnect`.
- `flow.go` is `main`'s, plus `Page *pageFlow` and `setCredentialResult`. `pageFlow` loses `Person` and `Org`: the page sets the record's own `Member` and `Org`, without which `credentialState` calls it expired.
- `msgBadForm` moved to `authorize`; the pages need a constant of their own with the same text.
- `validReturn` calls `roles.HasAppAccess` first and `redirectURIs` only if it says yes.
- `CredentialSection.tsx` is `main`'s, with the mapped inputs replaced by `<CredentialFields fields={inputs} … />`.
- In `services.go`, `connections.New` runs before `s.OAuthServer` is set, so it gets a function that reads the field when called:
```go
func(ctx context.Context, clientID string) ([]string, error) {
	return s.OAuthServer.RedirectURIs(ctx, clientID)
},
```
  `authorize/setup_test.go`'s `newPear` does the same with `p.OAuthServer`.

- [x] **Step 1: Merge** with `git merge --no-commit origin/main`, take and delete the files listed above, and resolve the rest as described.
- [x] **Step 2: Move the fixtures over.** `newPageFixture` builds `signin.New(&login.Router{Pds: …}, directory, nil, isOrganization, kv, noop.Meter{}, now)`. Its `signInAs` goes through `people.Start` and `signin.CallbackPath`, as `connectFixture.signIn` in `connect_test.go` does, since `SignIn` is private now. `fakeApps` becomes a `RedirectURIs` function, and `pageRoles` gains `HasAppAccess`. `fakeRoles` and `authorize`'s `fakeGroups` gain it too (`fakeGroups` answers from a new `apps []string`), as does any other fake of `Roles` the build names. Use `telemetry/testutil.CaptureLogs` in place of `captureLogs`.
- [x] **Step 3: Write the tests for the new seam**
```go
// return_to_test.go. The function counts its calls.
func TestValidReturnLooksUpOnlyUsedApps(t *testing.T)
// no app-access record: "" and 0 calls; HasAppAccess fails: "" and 0 calls;
// a record: the return_to and 1 call

// oauthserver/request_test.go
func TestRedirectURIs(t *testing.T)
// a client registered with pear and one with a metadata document both answer
// with their URIs; an unknown one is an error
```
- [x] **Step 4: Run** `go build ./... && go vet ./internal/... ./cmd/pear/... ./pkg/...`, then `go test ./internal/connections/ ./internal/authorize/ ./internal/oauthserver/ ./internal/signin/ ./internal/atgrp/ ./internal/credentials/... ./internal/pear/... ./pkg/oauthclient/`. Expected: PASS, with no expectation changed in a test that is also on `main`.
- [x] **Step 5: Check nothing was lost.** Every `func Test` in `internal/connections` before the merge, on either side, is still there, except this branch's tests of what `main` removed: `TestConnectNotOffered`, `TestCallbackStopped`, `TestCallbackRecordWithoutReturnPath`, `TestFlowReadsTodaysRecord`. `TestCallbackRechecksManage` is now a case of `main`'s `TestCallbackRefused`, and `TestAppsRedirectURIs` is the two tests of Step 3.
- [x] **Step 6: Run** `pnpm install --frozen-lockfile`, `pnpm --filter pear-pages test` and `pnpm --filter pear-pages exec tsc --noEmit`. Expected: PASS.
- [x] **Step 7: Commit the merge** as `Merge main, which split the OAuth server into packages`

### Task 2: One record, and a finish step

**Files:**
- Create: `internal/connections/finish.go`, `finish_test.go`
- Modify: `internal/connections/{flow,connect,connection_page,connections}.go`
- Test: `connection_page_test.go`, `flow_test.go`, `connect_test.go`

**Interfaces:**
- Produces, in `flow.go`: `credentialFlow` as under "One record" above, and
```go
// outcome is how connecting for org at a provider ended.
type outcome struct {
	Org        syntax.DID               `json:"o"`
	Code       returnCode               `json:"c,omitempty"` // "" on success
	Connection credentials.ConnectionID `json:"i,omitempty"`
	Provider   credentials.ProviderID   `json:"p,omitempty"`
}
// setOutcome keeps how the flow under state ended, for its Return to read.
func (s *Service) setOutcome(ctx context.Context, browser signin.BrowserID, state string, o outcome) error
// ended returns how the flow under state ended, if it has and browser started
// it. It uses nothing up.
func (s *Service) ended(ctx context.Context, browser signin.BrowserID, state string) (outcome, bool)
```
- Produces, in `connect.go`:
```go
var (
	errSignedOut     = errors.New("the member signed out")
	errMayNotConnect = errors.New("the member may not connect this")
)
// mayComplete checks again, at the callback, that flow's member is signed in
// and may make the connection: manage for the org's, membership for their own.
func (s *Service) mayComplete(r *web.Request, flow credentialFlow) error
```
- Produces, in `finish.go`: `const finishPath = "/ui/connections/finish"`, `s.finishStep` (registered with `rt.Get`), and `finish` and `donePage`, moved from `connection_page.go`.
- Removed: `pageFlow`, `pageOutcome`, `setCredentialResult`, `connectPageCallback`, `completePageConnection`, `stillMayConnect`.

**Behavior:**
- `startPageRedirect` saves `Return: finishPath + "?" + <client_id, return_to>`, with both left out when `checkConnect` dropped the link's `return_to`, and `Reports: true`. Consent's `startCredentialRedirect` saves `Owner: ownerOrg`.
- `credentialCallback`, for a flow with `Reports`:
  1. already used → redirect to the finish step;
  2. `mayComplete`: `errSignedOut` → `expired`, `errMayNotConnect` → `denied`, anything else → `failed`, logged;
  3. the vendor sent `error` → `denied` for `access_denied`, else `failed`;
  4. `CompleteConnection` fails → `failed`, logged with `redact` and `callbackSecrets`;
  5. `setOutcome`, then 303 to `Return` with `state` added. If the outcome can't be saved, a 500: the finish step would have nothing to show.
- Without `Reports`, as on `main`: `errSignedOut` and `errMayNotConnect` → 403 `MsgCannotConnect`, any other error from `mayComplete` → 500, and a failed `CompleteConnection` → `credentialFailed`.
- `finishStep`: `ended(…, state)`; if there is none, 409 `msgStillConnecting` while the callback is at work, else 400 `msgRequestExpired`. (The callback runs on when its browser reloads or leaves; added after the final review.) Otherwise `finish(s.validReturn(ctx, flow.Org, client_id, return_to), …)`. The org is the record's, never the URL's. It doesn't ask for a signed-in person: an `expired` visit has to get back to its app too.
- A form provider, and Cancel, call `finish` directly, as now.

- [x] **Step 1: Write the failing tests**
```go
// finish_test.go
func TestFinishStep(t *testing.T)
//  after a success                      → the app, ?connection=…&provider=slack.com
//  return_to changed to another origin  → "Done", nothing sent there
//  client_id changed to an unused app   → "Done", and that client is not looked up
//  in another browser                   → 400 msgRequestExpired
//  unknown state, or no outcome yet     → 400 msgRequestExpired
//  loaded twice                         → the same answer
func TestFinishStepAppLostAccess(t *testing.T) // access removed while at the vendor → connected, ends on "Done"
func TestCallbackOutcomeNotSaved(t *testing.T) // the store fails on setOutcome → 500, no store error in the body

// flow_test.go, replacing TestSetCredentialResult
func TestSetOutcome(t *testing.T) // ended refuses another browser and an unknown state, and uses nothing up
func TestOutcomeSurvivesASecondHit(t *testing.T)

// connect_test.go
func TestCallbackOfARecordWithoutOwner(t *testing.T)
// a record as main writes it, with no "w": completes for a manager, 403 for someone who isn't
```
  In `connection_page_test.go`, only the helper changes: `requireSentBack` and the callback's `requireError` first follow the 303 to `finishPath`. The table of codes and messages each test expects stays as it is.
- [x] **Step 2: Run** `go test ./internal/connections/`. Expected: FAIL to build, `finishPath` undefined.
- [x] **Step 3: Implement.**
- [x] **Step 4: Run** `go test ./internal/connections/ ./internal/authorize/`. Expected: PASS, with `internal/authorize` unedited.
- [x] **Step 5: Check the guards are tested.** Take each of these out in turn and see a test fail: the browser check in `ended`, `validReturn` in `finishStep`, the signed-in check and the role check in `mayComplete`.
- [x] **Step 6: Commit** `Return from a provider the same way for consent and the connection page`

### Task 3: The pages through the whole server

**Files:**
- Create: `internal/authorize/connection_pages_test.go`

**Interfaces:**
- Consumes: `newPear` with `pearSetup{credentials, groups}`, `newSessionFixture`, `finishSignIn`, `signInAs`, `redirectOf`, `testClientApp`. `newSessionFixture` takes no setup, so let it accept one, or build the fixture with `newBrowserFixtureWith`; don't replace a service's fields after it is built.

- [x] **Step 1: Write the tests**
```go
// An app's link works from signed out to back at the app.
func TestConnectionPageThroughTheServer(t *testing.T)
// GET link → sign-in page → provider → the same link with login_hint →
// connections/connect with person.did and returnHost → POST → the app's URL
// with connection and provider. This is the test Task 1 deleted, on newPear.

// Signing in for an app's request counts for the pages.
func TestConnectionPageAfterAuthorizing(t *testing.T)
// finish a sign-in for /oauth/authorize, then open the link: 200, no redirect

// The other way round it doesn't.
func TestConnectionPageSignInDoesNotAuthorize(t *testing.T)
// sign in through the link, then start an authorization request for the same
// person: it goes to their login provider
```
- [x] **Step 2: Run** `go test ./internal/authorize/ -run ConnectionPage -v`. Expected: PASS. A failure is a bug in Task 1 or 2: fix it there.
- [x] **Step 3: Commit** `Test the connection page through the whole server`

### Task 4: Docs, checks and the PR

**Files:**
- Modify: `internal/authorize/README.md`, the package comments of `internal/connections/connections.go` and `internal/webui/webui.go`, the body of PR 1885

- [x] **Step 1: Update the text.** In `internal/authorize/README.md`: the bullet on `internal/connections` says it also serves the pages apps link to; `oauth_flows` also keeps how a connection ended; "Signed-in people" no longer ends in "No page calls it yet", and gains a bullet on the connection pages (this branch's `internal/oauthserver/README.md` has the words, before the merge). The comment in `connections.go` names both pages and what the package knows nothing about: OAuth requests and clients.
- [x] **Step 2: Run everything**, the slow ones side by side: `go test ./...` (needs Docker), `golangci-lint run ./internal/... ./pkg/...`, `moon run root:format-check pear-pages:lint-check pear-pages:format-check typescript/internal:lint-check app:lint-check`, and the tests of `pear-pages`, `typescript/internal` and `app`. Expected: PASS. `tsc` in `app` shows only the errors `main` has.
- [x] **Step 3: Check the boundary.** `go list -f '{{join .Imports "\n"}}' ./internal/connections | grep -E 'fosite|oauthserver|authorize|internal/atgrp|internal/login'`. Expected: no output.
- [x] **Step 4: Commit** `Describe the connection pages`, then push to `claude/pear-session-plan-179763573921001`.
- [x] **Step 5: Update the PR body.** It names #1895; add stages 2 to 4, the finish step, and that an app that loses access mid-way doesn't get the member back. Keep "Deploying", "Known limits" and the note that nothing was tried in a real browser.

---

## Already done

Kept so that the spec can be traced to the code. Nothing here is to be built again.

| Spec section | Code |
| --- | --- |
| The pear session, signing in, choosing, signing out | `internal/signin` on `main`: `Browser`, `Accounts`, `Require`, `Start`, `pages.go`, `paths.go` |
| Cookie, posts from other sites, headers | `internal/webui/webui.go` on `main` |
| The connection page: link, checks, form, submit, reconnect | `connection_page.go`, `pages/connections/connect.tsx`, `done.tsx` |
| The client page and `ClientForm` | `client_page.go`, `pages/connections/client.tsx`, `internal/credentials/provider.go`, `helpers/oauth2.go`, the Slack and Google providers |
| What apps do | `typescript/internal/src/connectionPage.ts`, `typescript/apps/app/src/routes/_member/g.$org/mcp.$serverId.tsx`, `connectionId` in `network.habitat.mcp.listServers` |

## Not in this plan

- Skipping sign-in for an authorization request because the person is signed in to pear: a non-goal of both designs. An interaction accepts only the sign-in it started.
- Stage 5 of the OAuth refactor (MCP metadata documents, DPoP, requiring PAR). None of it touches the pages.
- [PR 1816](https://github.com/habitat-network/habitat/pull/1816), which changes the consent page. Whichever lands second resolves `CredentialSection.tsx`.
- A pear page that lists connections, and the app's catalog.
- Removing `network.habitat.mcp.startAuthorization` or `connectWithToken`: custom servers use them.
