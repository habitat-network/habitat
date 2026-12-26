# OAuth Refactor Stage 3: Interactions Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** One stored record per authorization request, one function that decides its next step, and a package of its own for everything a person's browser visits.

**Architecture:** `internal/authorize` works one request through in one browser: it imports `oauthserver`, `signin` and `connections`, and none of them imports it. `oauthserver` keeps the protocol: it validates a request, and answers the client. The move comes first, on today's records, so that the diff that replaces the records is about nothing else.

**Tech Stack:** Go 1.26, `github.com/ory/fosite` v0.49.0, `go.laravel.com` (`web`, `routing`, `inertia`, `webtest`), keyval, React with Inertia, vitest, Playwright.

**Spec:** `docs/superpowers/specs/2026-12-25-oauth-refactor-design.md` ("Structure", "Interactions", "Doors", "Connections", "What fosite takes back" (PAR, reloads, replaying), "Behaviour changes", "Stages" item 3, "Testing")

> **Changed after this plan:** opening a pushed request again shows the "expired"
> page in every browser, and creating a group takes no claim. The design has the
> current rules; where tasks 2 to 5 say otherwise, it wins.

## Before starting

Stage 2 must be on the branch this starts from (`internal/signin/attempts.go` exists).

## Global Constraints

- Public URLs don't change: `/oauth/authorize`, `/oauth/par`, `/oauth/token`, `/oauth-callback`, `/oauth/credential-callback`, `/mcp/oauth/authorize`, `/mcp/oauth/register`, `/mcp/oauth/token`, `/ui/session/*`, `/ui/authorize` and the metadata documents.
- `authorize` may import `oauthserver`, `signin` and `connections`. `oauthserver` imports none of the three, nor `webui` or `atgrp`. `connections` may import `signin`. `signin` imports none of them, nor `fosite`.
- Anything a person's browser visits is a Kernel route; anything a program calls is plain `net/http`.
- Metric names, units and descriptions don't change.
- An interaction lasts 10 minutes from its last change.
- No code without consent, not even for a request that asks for no scopes.
- Tests that drive a browser keep what they assert, except where a task lists the change. Any other changed expectation means the behaviour changed.
- Before each commit: `go test ./internal/signin/ ./internal/authorize/ ./internal/oauthserver/ ./internal/connections/ ./internal/pear/... ./pkg/oauthclient/`, `go vet ./...`, `gofmt -l internal cmd pkg`, and `pnpm --filter pear-pages test` when pages change. Before the PR: `go test ./...`, `moon run root:lint-check root:format-check`, and the e2e suite.

## What people could notice

- A pushed request belongs to the first browser that opens it. Opening its link again, in any browser, gets the "expired" page.
- `/oauth/authorize` with a `request_uri` needs a `client_id` too.
- A group's handle typed for an MCP client asks which member signs in, as it does for other apps.
- The page that asks for an account is the same for every app. A handle that can't be found is answered beside the field; for atproto apps it was an error page.
- A request whose sign-in ran out, or whose person signed out while someone else is still signed in to the browser, sends them to sign in again. It used to show an error page. When the last person signs out, the browser's requests are over, and show the "expired" page.
- Going back after a group was created goes on with that group. It used to be possible to create a second one.
- When a provider can't start, the page that asks who is signing in shows again with a message, also for a request that named the person.
- Sign-ins in progress when this deploys start again.
- An app with a metadata document that signs in at the MCP endpoints gets that door's issuer in its answer, and a token for `/mcp`.

## Review Focus

1. **Loading `/ui/authorize` twice while a group is being created.** One group, and both loads end at consent. Task 5, `TestGroupIsCreatedOnce`.
2. **Double-clicking Authorize.** One code. Task 5, `TestConsentIssuesOneCode`.
3. **Changing the account on a page in one tab while another tab has signed in.** The new account needs its own sign-in. Task 5, `TestChangingTheAccountNeedsANewSignIn`.
4. **A browser that loads the same pushed request twice at once**, as prefetching does. Both loads reach the same request. Task 5, `TestReloadingAPushedRequestCarriesOn`.
5. **A late tab after the request is finished.** It gets the "expired" page and can't bring the request back. Task 5, `TestFinishedRequestStaysFinished`.

---

### Task 1: Tests for what must not change

Today's code, new tests only. Each must pass as written before anything else changes.

**Files:**
- Create: `internal/oauthserver/authorize_flow_test.go`

**Interfaces:**
- Consumes: `newBrowserFixture`, `newSessionFixture`, `testBrowser`, `pkceFlow`, `approveRequest`, `requestOf`, `runCreateGroup`'s fakes.

- [ ] **Step 1: Write the tests**
  - `TestReloadingAuthorizeCarriesOn`: open a pushed request, load the same URL again in the same browser, finish the second load's sign-in and approve: one code, which exchanges.
  - `TestTwoRequestsFromOneBrowserAreApart`: two requests from two apps for the same person; signing in for the first leaves the second at its provider, and `GET /ui/login/consent` for the second issues nothing.
  - `TestDoubleSubmitOfConsent`: approve, then approve again with the same form: the second answer has no `code`, and status 400.
  - `TestDoubleSubmitOfCreateGroup`: submit the create-group form twice, finish the later sign-in: one group.
  - `TestUnknownPARHintIsRefused`: `POST /oauth/par` with a `login_hint` that names no one: 400 `invalid_request`.
  - `TestJWTBearerNeedsNoBrowser` only if `pkg/oauthclient` doesn't cover it; check first.
- [ ] **Step 2: Run them.** `go test ./internal/oauthserver/ -run 'Reloading|TwoRequests|DoubleSubmit|UnknownPAR' -v`. Expected: PASS. Where one fails, today's behaviour differs from the plan: say so in the report, and assert today's behaviour.
- [ ] **Step 3: Commit** `[oauth]: test reloads and double submits`

---

### Task 2: Connecting a credential knows only where to go back to

`connections.Consents` was temporary. The page that starts a connection checks its own request; the callback checks the person.

**Files:**
- Modify: `internal/connections/{connections,connect,flow}.go`, `internal/oauthserver/{browser,oauth_server,credential_scopes}.go`
- Delete: `internal/oauthserver/consents.go`
- Test: `internal/connections/{connect,flow}_test.go`, `internal/oauthserver/credential_connect_test.go`

**Interfaces:**
- Produces, in `connections`:

```go
// Target is what a connection is made for, and where the browser goes after.
type Target struct {
	Org, Member syntax.DID
	// Return is a path on pear. Its page shows TakeFailure when connecting failed.
	Return string
}

func New(
	store Store, providers Providers, roles Roles, people *signin.Service,
	kv keyval.Store, issuer string,
) *Service

// Connect connects provider for t, by the form values or by sending the member
// to the provider. Only a member who manages the provider's credentials may.
func (s *Service) Connect(
	r *web.Request, t Target, provider string, values map[string]string,
) *web.Response
```

  `Routes` registers only the callback. The connection's record holds the person, the organization, the provider and the return path.
- Consumes: `signin.Service.IsSignedIn`.

- [ ] **Step 1: Write the failing tests** in `connect_test.go`, over the fixture's own page and `Connect`:
  - connecting by form, and by redirect and callback, both end at `Return`;
  - the callback refuses with 403, and connects nothing, when the member signed out, or no longer manages the provider (which covers leaving the organization); 500 when the role check fails;
  - the callback completes the connection for the organization and member it was started for, whatever became of the page it returns to;
  - `Return` is stored only if `signin.SafeReturn` keeps it.
- [ ] **Step 2: Run them, see them fail to compile.**
- [ ] **Step 3: Implement.** `Connect` replaces `connectCredential` and `requireConnectable`; it asks `roles.AllowsCredential(…, scope.CredentialManage)` and answers 403 `this credential can't be connected here` if not. `credentialCallback` checks `IsSignedIn(r, member)` and the same role, then completes, then goes to `Return`. Delete `Consent`, `Consents`, `credentialFlow.RequestKey`, `returnPath`'s fallback.
- [ ] **Step 4: Move the consent half into `oauthserver`.** `POST /oauth/consent/credential` becomes a handler there: `consentRequest`, `grantableScopes`, then 403 with the same message unless `connections.Entries` offers to connect the provider, then `Connect` with the consent page as `Return`. An unreadable form still answers 400 `We couldn't read that form.`
- [ ] **Step 5: Adjust `credential_connect_test.go`** where the callback used to look at the request. `TestCredentialCallbackAfterRequestExpired` and `…AfterRequestExpiredFails`: the browser goes to the consent page, which says the request expired; the connection was made. `…AfterSubjectChanged`: made for the organization it was started for. `…AfterLeavingOrg`: 403. `…MembershipCheckFails`: 500. No other expectation changes.
- [ ] **Step 6: Run the tests, then commit** `[connections]: return to a path instead of a consent request`

---

### Task 3: Move the browser's half to `internal/authorize`

No behaviour change. Records, URLs and page names stay. The tests move with the code.

**Files:**
- Create: `internal/authorize/` from `oauthserver`'s `browser.go`, `resume.go`, `flows.go`, `group_create.go`, `group_login.go`, the browser handlers in `oauth_server.go` and `mcp.go`, and a `metrics.go`; `internal/oauthserver/request.go`
- Modify: `internal/oauthserver/{oauth_server,mcp,credential_scopes,authorize_response,metrics}.go`, `internal/pear/services/services.go`, wherever `BrowserRoutes` is mounted, `internal/pear/routes/routes.go` (comments), `pkg/oauthclient/jwt_bearer_test.go`
- Test: every test in `oauthserver` that drives a browser moves to `internal/authorize`, with `git mv` so its history follows. Tests of storage, clients, metadata, JSON bodies, loopback and audience stay.

**Interfaces:**
- Produces, in `oauthserver`:

```go
// Door is which set of authorization endpoints a request came through.
type Door string

const (
	ATProto Door = "atproto"
	MCP     Door = "mcp"
)

// Request is an authorization request. Its Door is MCP for a client registered
// with pear, whichever endpoint it used.
type Request struct {
	fosite.AuthorizeRequester
	Door Door
}

// ErrInvalidClient means the client's metadata document breaks the rules, so it
// isn't one to redirect to.
var ErrInvalidClient = errors.New(…)

// OpenRequest validates the authorization request params describe. On an error
// it may still return the request, for Refuse.
func (o *OAuthServer) OpenRequest(ctx context.Context, door Door, params url.Values) (*Request, error)

// Approval is what a person approved.
type Approval struct {
	Subject, Authorizer syntax.DID
	Scopes              []string
}

// Answer ends an authorization request.
type Answer struct {
	// Location is where the browser goes next. It is empty when the client's
	// redirect URI can't be trusted, and Error is shown instead.
	Location string
	Error    *fosite.RFC6749Error
}

func (o *OAuthServer) Approve(ctx context.Context, req *Request, a Approval) (Answer, error)
func (o *OAuthServer) Refuse(ctx context.Context, req *Request, err error) Answer

// Client is how the request's client presents itself.
func (r *Request) Client() ClientInfo // ID, Name, URI, LogoURI, TosURI, PolicyURI string; Registered bool

// Audience is what a token for req would be meant for if scopes were granted.
func (o *OAuthServer) Audience(req *Request, scopes []string) []string

// Hooks is what the server asks of the rest of pear.
type Hooks struct {
	// CheckScopes says why no app may be granted requested, or nil.
	CheckScopes func(requested []string) error
	// ResolveHint returns the account a pushed request's login hint names, "" for none.
	ResolveHint func(ctx context.Context, hint string) (syntax.DID, error)
	// CodeExchanged runs once a client's code is exchanged, before it gets its
	// tokens. An error keeps them from it.
	CodeExchanged func(ctx context.Context, subject syntax.DID, clientID string, scopes []string) error
}

func NewOAuthServer(
	secret []byte, directory identity.Directory, db *gorm.DB, kv keyval.Store,
	meter metric.Meter, issuer string, approvedJwtBearerClients ApprovedClientStore,
	hooks Hooks, opts ...Option,
) (*OAuthServer, error)
```

  and, marked temporary, for Task 5 to delete: `SaveRequest(ctx, key, *Request) error`, `LoadRequest(ctx, key) (*Request, error)`, `SetRequestSubject(ctx, key, syntax.DID) error`, `DropRequest(ctx, key) error`.
- Produces, in `authorize`:

```go
func New(
	server *oauthserver.OAuthServer, people *signin.Service, conns *connections.Service,
	groups Groups, creator GroupCreator, dir identity.Directory, kv keyval.Store, meter metric.Meter,
) (*Service, error)

// Routes registers the authorization endpoints and pages, and those of signin
// and connections.
func (s *Service) Routes(rt *routing.Router)
```

  `Groups` and `GroupCreator` move here unchanged. `services.Services` gets an `Authorize *authorize.Service`; `oauthserver.WithCredentialProviders` and `WithCredentials` go, since `services.go` builds `connections` itself.

- [ ] **Step 1: Write the seam in `oauthserver`** and let the existing handlers use it, still in place. `OpenRequest` holds what `retrieveAuthorizeRequest` and `mcpAuthorize` do between parsing and saving: the loopback rewrite, fosite's validation, the client's document, credential scopes, and per door the audience, `resource`, eager PKCE and refusing `request_uri` at the MCP endpoint. `Approve` holds `finishAuthorize` from granting scopes on, with `iss`. Run the package's tests: PASS, unchanged.
- [ ] **Step 2: Move the code and the tests.** The fixtures build `signin`, `connections`, `oauthserver` and `authorize` as `services.go` does, in one test helper that every fixture uses and that takes the same knobs the old options set (groups, creator, credential store and providers, email resolver, clock).
- [ ] **Step 3: Check the boundary.** `go list -f '{{join .Imports "\n"}}' ./internal/oauthserver | grep -E 'internal/(signin|connections|webui|authorize|atgrp)$'` prints nothing, and neither does the same for `signin` with `oauthserver|connections|authorize|atgrp`.
- [ ] **Step 4: Check that only setup changed in the tests.** `git diff -M --stat` shows renames; list in the report every assertion that isn't identical, and why.
- [ ] **Step 5: Split the README.** `internal/authorize/README.md` takes the browser's half (steps 1 to 4 of the flow, sessions and flow state); `internal/oauthserver/README.md` keeps the protocol and points to it.
- [ ] **Step 6: Run the whole Go suite, then commit** `[oauth]: move the browser's half to its own package`

---

### Task 4: Pages under `/ui/authorize/`

Still on today's records. Each page posts to its own URL, and one page asks for the account.

**Files:**
- Move: `typescript/apps/pear-pages/src/pages/login/{consent,create-group}.tsx` and their tests to `pages/authorize/`; `opensocial.tsx` to `pages/authorize/member.tsx`; `mcp.tsx` to `pages/authorize/account.tsx`
- Delete: `pages/login/disambiguate.tsx` and its test
- Modify: `typescript/apps/pear-pages/src/components/{CredentialSection,CredentialSection.test}.tsx`, `src/main.tsx` (comment), `internal/authorize/*.go`, `internal/oauthserver/mcp.go`, `e2e/harness/oauth.ts`, `e2e/harness/pages/memberLogin.ts`, `e2e/tests/groups.spec.ts`, `cmd/pear/pear_test.go`

**Interfaces:**
- Produces, in `authorize`:

| Const | URL, GET and POST | Inertia page | Form |
| --- | --- | --- | --- |
| `accountPath` | `/ui/authorize/account` | `authorize/account` | `request`, `handle` |
| `memberPath` | `/ui/authorize/member` | `authorize/member` | `request`, `handle` |
| `createGroupPath` | `/ui/authorize/create-group` | `authorize/create-group` | as today |
| `consentPath` | `/ui/authorize/consent` | `authorize/consent` | as today |

  and, POST only, `/ui/authorize/consent/deny` and `/ui/authorize/consent/credential`. Props keep their names. The account page has today's MCP page's props: `request`, `clientName`, `loginHint`, `redirectTarget`, for every app: anyone can choose an app's name, so the page also says where the answer goes.
- Removed: `/oauth/consent`, `/oauth/consent/deny`, `/oauth/consent/credential`, `/oauth/opensocial`, `/oauth/create-group`, `/mcp/oauth/authorize/submit`, the `/ui/login/*` pages, and the `disambiguation` parameter of `/oauth/authorize`.

- [ ] **Step 1: Write the failing tests.**
  - Go, `TestAccountPage`: an atproto request with no hint lands on `/ui/authorize/account`; an empty handle and an unknown one come back with `Enter your handle.` and `We couldn't find that account. Check the handle and try again.` on `handle`; a person's handle goes to their provider; a group's goes to `/ui/authorize/member`. The same table runs for the MCP door.
  - vitest: `account.test.tsx` from `mcp.test.tsx`, posting to `/ui/authorize/account`.
- [ ] **Step 2: Run them, see them fail.**
- [ ] **Step 3: Implement.** The account form sets the request's subject and then does what `authorize` does once it knows the account. A group's handle at the MCP door therefore reaches the member page; the message `Sign in as a person, not an organization.` stays for the create-group page's creator.
- [ ] **Step 4: Change the paths in the moved tests.** Go tests use the constants. `TestHandleAuthorizeDisambiguation` posts the handle to the account page instead of loading `/oauth/authorize` again. The MCP tests' "a group's handle is refused" becomes "asks for the member". Nothing else changes in what they assert.
- [ ] **Step 5: Update e2e** paths and comments. `git grep -n "ui/login\|oauth/consent\|oauth/opensocial\|oauth/create-group\|authorize/submit"` finds nothing outside `docs/` and `internal/webui`'s own tests.
- [ ] **Step 6: Run everything, look at the four pages in a browser, then commit** `[pear-pages]: serve the authorization pages under /ui/authorize`

---

### Task 5: One record and one next step

**Files:**
- Create: `internal/authorize/interaction.go` (the record and its store), `internal/authorize/next.go`, and their tests
- Modify: the rest of `internal/authorize`, `internal/oauthserver/{request,oauth_server,fosite_storage}.go`
- Delete: `internal/authorize/{flows,resume}.go` and `flows_test.go`; `oauthserver`'s temporary `SaveRequest`, `LoadRequest`, `SetRequestSubject`, `DropRequest`, and `store.UpdatePARSessionSubject`
- Test: also `resume_test.go`, `pushed_request_test.go`, `session_test.go`, `unscoped_consent_test.go`, `internal/oauthserver/storage_test.go`

**Interfaces:**
- Produces, in `oauthserver`:

```go
// ReplayRequest validates a request again from its Form.
func (o *OAuthServer) ReplayRequest(ctx context.Context, door Door, form url.Values) (*Request, error)

// Form is the validated request's parameters, enough to replay it. It has no
// request_uri and no client credentials.
func (r *Request) Form() url.Values
```

  `OpenRequest` also takes a pushed request, which can be opened once.
- Produces, in `authorize`:

```go
type interaction struct {
	ID      string
	Browser signin.BrowserID
	Door    oauthserver.Door
	Form    url.Values

	Account syntax.DID // who the session is for: a person or a group; "" until known
	Actor   syntax.DID // the member who signs in for a group or creates one; "" for a person
	Named   named      // who the client says is signing in, for the member and create-group pages
	Hint    string     // what the account page's field starts with

	NewGroup *newGroup // the group to create once Actor has signed in
	SignIn   signin.AttemptID
}

// person is who signs in.
func (i interaction) person() syntax.DID { return cmp.Or(i.Actor, i.Account) }

type step int

const (
	askGroup step = iota
	askAccount
	askMember
	signInPerson
	makeGroup
	askConsent
)

// nextStep returns the first step i still needs. create is whether the request
// asks for a new group, group whether Account is one, and signedIn whether
// SignIn ended with person signed in.
func nextStep(i interaction, create, group, signedIn bool) step
```

- [ ] **Step 1: Write the failing tests for the record and the table.**
  - `TestNextStep`, one row per line of the spec's table, in its order, plus: a person with no `Actor` goes to sign in; a created group (`Account` set, `NewGroup` nil, `SignIn` done) goes to consent and not back to the create-group page.
  - `TestInteractionStore`: `create` refuses an ID that exists; `load` refuses another browser and an expired one; `save` uses `PutIfPresent`, so it answers `ErrNotFound` after `finish`; `finish` succeeds once of two.
- [ ] **Step 2: Implement both files.** Keyval namespace `interactions`, 10 minutes, renewed by each write. A store failure counts as missing but is logged, as `getFlow` does.
- [ ] **Step 3: Write the failing browser tests.**
  - `TestPushedRequestBelongsToItsFirstBrowser`: a second browser gets the expired page, and the first finishes.
  - `TestReloadingAPushedRequestCarriesOn`: a reload after sign-in lands on consent without another sign-in; two loads at once both reach the same request.
  - `TestAuthorizeWithRequestURINeedsClientID`: 400.
  - `TestGroupIsCreatedOnce`: two loads of `/ui/authorize` while the creator blocks: one group, both end at consent; going back and submitting the form with another handle goes on to consent for the first group.
  - `TestTakenHandleKeepsTheSignIn`: a handle taken during sign-in returns to the form with the message; submitting another handle for the same creator creates the group without a second sign-in.
  - `TestConsentIssuesOneCode`: two submits at once give one code; the other gets the expired page.
  - `TestFinishedRequestStaysFinished`: after approving, and after denying, every page and form of the request, `/ui/authorize` and `/oauth/authorize` with the same `request_uri` answer with the expired page.
  - `TestChangingTheAccountNeedsANewSignIn`: after signing in, posting another account on the account page sends them to a provider, and approving meanwhile issues nothing. The same for the member page.
  - `TestSignedOutRequestSignsInAgain`: signing out before consent makes both the consent page and its form send the browser to the provider, and no code is issued.
  - `TestGroupNamedAsCreatorCanBeCorrected`: `prompt=create` with a group's `login_hint` shows an editable creator field.
  - `TestCreateRequestHasNoAccountPage`: the account page and form of a `prompt=create` request answer as the create-group page does for other requests. At the MCP door `prompt=create` means nothing, as today.
  - `TestProviderCannotStart`: for each of a request with a hint, the account page, the member page and the create-group page, the matching page shows `signin.StartMessage`'s text.
- [ ] **Step 4: Open the interaction.** `/oauth/authorize` and `/mcp/oauth/authorize` call one handler with their `Door`:
  - For a `request_uri`, the interaction's ID is the `request_uri` itself: first look for an interaction with that ID, which carries on in its browser and is refused in another; else call `OpenRequest` with only `client_id` and `request_uri`, then `create`; when that says it exists, or fosite no longer has the request, look once more before giving up. Any other request gets a random ID.
  - `oauthserver` stores a pushed request with its whole form, without `client_assertion`, `client_assertion_type` and `client_secret`. A record from before that counts as expired.
  - `Account` is the request's own `login_hint` (or `handle` on the URL of a request that wasn't pushed), resolved; a hint that names no one answers 400 `msgAccountNotFound` as today. At the MCP endpoint it only sets `Hint`. For `prompt=create` it goes to `Named` instead. A `login_hint` on the URL beside a `request_uri` sets `Named` and never `Account`; `signInHintFor`'s rules on whom it may name stay. One more: a group named as a new group's creator is only prefilled, not fixed, so the person can correct it.
  - For the MCP door the canonical `resource` is stored in the form as `audience`, which fosite reads back on replay; for the atproto door `audience` is removed.
- [ ] **Step 5: Implement `next(r, i) *web.Response`** in `next.go`, which acts on `nextStep`:
  - The pages change the interaction, save it, and call `next`. `GET /ui/authorize` only calls it. A changed `Account` or `Actor` clears `SignIn`.
  - Before `signInPerson` for a group, check membership with `requireGroupAuthorizer`. `Start` failing sends the browser back to the page that chose the person, with `signin.StartMessage` on its field, and clears that choice.
  - `makeGroup`: claim it with `PutIfAbsent` under the interaction's ID for 1 minute, then create on `context.WithoutCancel`. One write then sets `Account`, clears `NewGroup` and keeps `SignIn` and `Actor`. On any error release the claim; a handle that is taken or invalid also clears `NewGroup` and returns to the form. A load that finds the claim taken waits for the other to finish, looking every 200 ms for at most 10 seconds, and then decides again.
  - The consent page and its form replay the request, and go to `next` unless it says `askConsent`. The membership check runs on both.
  - Finishing: replay, check, narrow the scopes, then `finish`, then `Approve`. Denying: `finish`, then `Refuse` with `access_denied`; it needs only the browser that owns the request.
- [ ] **Step 6: Change the tests whose expectation the plan changes,** and no others: `TestResumeNeedsTheSignIn`, `TestConsentRefusedAfterSignOut` and `TestConsentRefusedAfterSignInExpires` now end at the provider with no code issued; `TestSignInWithoutScopesNeedsConsent`'s "request stored by another browser" row now ends at the expired page; `TestPushedRequestIgnoresURLParameters` reads the consent page instead of the store.
- [ ] **Step 7: Delete the old records and the temporary functions.** `git grep -nE 'loginProof|signInStep|flowStore|saveHint|UpdatePARSessionSubject|SaveRequest|LoadRequest'` finds nothing outside `docs/`.
- [ ] **Step 8: Update both READMEs and the package comments** to describe the interaction and `next`, then run the whole Go suite and pear-pages tests, and commit `[oauth]: keep one record per authorization request`

---

## After the last task

- [ ] `go test ./... -coverprofile=coverage.out && go-test-coverage --config .testcoverage.yml --profile coverage.out`, then remove `coverage.out`
- [ ] `(cd cmd/pear && go test ./...)`, `moon run root:lint-check root:format-check`, `pnpm --filter pear-pages test`, `npx tsc --noEmit` in pear-pages
- [ ] The full e2e suite
