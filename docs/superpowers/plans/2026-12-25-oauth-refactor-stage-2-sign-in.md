# OAuth Refactor Stage 2: Sign-in Stands Alone Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `internal/signin` runs a sign-in from start to finish, and the authorization flow only asks it whether the right person signed in.

**Architecture:** A sign-in becomes an *attempt*: one keyval record naming the browser, the person and the path to go back to. The login provider's callback moves to `signin` and has one path: finish the attempt, sign the person in, go back. Everything an authorization request does after a sign-in moves from the callback to `GET /ui/authorize?request=<key>`, the path stage 3 keeps.

**Tech Stack:** Go 1.26, `go.laravel.com` (`web`, `routing`, `inertia`, `webtest`), keyval, React with Inertia.

**Spec:** `docs/superpowers/specs/2026-12-25-oauth-refactor-design.md` ("Sign-in", "Stages" item 2, "Testing")

## Before starting

The login-hint cookie must be gone from the branch this starts from (`internal/signin/cookie.go` doesn't exist). [PR 1885](https://github.com/habitat-network/habitat/pull/1885) and [PR 1816](https://github.com/habitat-network/habitat/pull/1816) touch `internal/oauthserver`; neither has to land first.

## Global Constraints

- Public URLs don't change: `/oauth/authorize`, `/oauth/par`, `/oauth/token`, `/oauth-callback`, `/oauth/credential-callback`, `/mcp/oauth/*`, `/ui/session/*`. Page URLs, page names and props don't either. `/ui/authorize` is new.
- Metric names, units and descriptions don't change.
- Attempts and provider states last 10 minutes, as sign-ins in progress do today.
- `signin` must not import `fosite`, `oauthserver`, `connections` or `atgrp`. It may now import `login`.
- `signin` exports what stage 3 needs with these names: `Start`, `Completed`, `Require`, `Resolve`, `AttemptID`.
- Tests that drive a browser stay in `oauthserver` and pass unchanged, except where a task lists the change. Any other changed expectation means the behaviour changed.
- Before each commit: `go test ./internal/signin/ ./internal/oauthserver/ ./internal/pear/... ./pkg/oauthclient/`. Before the PR: `go test ./...`, `moon run root:lint-check`, `moon run root:format-check`, and the e2e suite.

## What people could notice

- Someone at their login provider when this deploys comes back to "unknown or expired login state" and starts again. The design accepts that for stage 3; carrying the old records over for 10 minutes isn't worth the code.
- If one request has two sign-ins open, such as after going back and pressing Continue again, only the latest one counts. Today either does, if it is for the same person.
- Handle forms share one set of messages (Task 3).
- Someone whose request expired or changed while they were at their provider is signed in to the browser before the request is refused. Today they aren't signed in.
- A group's handle, typed at the MCP prompt or as a new group's creator, is refused beside the field before going to a provider. Today it fails afterwards.
- The pages for signing in to a group and creating one show the form again when the provider can't start. Today they show a server error.
- `oauth.callback.success` counts every completed sign-in. Today it leaves out one whose request then fails.
- `oauth.authorize.err` no longer has the reason `bind_login`. What it counted is now under `begin_login`.
- `oauth.callback.err` with reason `complete_login` also counts failing to save the attempt.

## Review Focus

1. **Reloading after creating a group.** `/ui/authorize` is a page a browser can load twice, unlike the callback. The group is created once, and the reload lands on consent. Task 2, `TestResumeCreatesTheGroupOnce`.
2. **Signing in for one app while another app's request waits for the same person.** The second request still needs its own sign-in. Task 2, `TestSignInForOneRequestDoesNotSatisfyAnother`.
3. **A callback URL opened in another browser.** It is refused there, and the owner can still use it. Task 1, `TestCallbackBelongsToItsBrowser`.
4. **Turning the sign-in down at the provider, or signing in as someone else.** No one is signed in, the attempt stays unfinished, and `/ui/authorize` refuses the request. Task 1, `TestFailedSignInCompletesNothing`; Task 2, `TestResumeNeedsTheSignIn`.
5. **A provider that can't start.** The person sees the form again with a message, not a server error. Task 3, `TestSessionSignInProviderCannotStart`.

---

### Task 1: Sign-in attempts

The code is complete and tested here, but nothing uses it until Task 2, since `/oauth-callback` can have only one handler.

**Files:**
- Create: `internal/signin/attempts.go` (records), `internal/signin/attempts_test.go`
- Modify: `internal/signin/{signin,paths,metrics}.go`, `internal/oauthserver/oauth_server.go` (the `signin.New` call)
- Test: `internal/signin/signin_test.go` (the fixture), `internal/oauthserver/group_create_test.go` (its `signin.New` call)

**Interfaces:**
- Produces, in `signin`:

```go
const CallbackPath = "/oauth-callback"

// AttemptID names one sign-in someone was sent to their login provider for.
type AttemptID string

func New(
	logins *login.Router, dir identity.Directory, emails EmailIdentityResolver,
	isOrganization func(ctx context.Context, did syntax.DID) (bool, error),
	kv keyval.Store, meter metric.Meter, now func() time.Time,
) (*Service, error)

// Start sends person to their login provider. They come back to returnPath, a
// path on pear. The attempt it returns is how the caller asks about it. On an
// error nothing was started, so the caller can ask again.
func (s *Service) Start(r *web.Request, person syntax.DID, returnPath string) (AttemptID, *web.Response, error)

// Completed reports whether attempt ended with person signed in, in this
// browser, and they still are.
func (s *Service) Completed(r *web.Request, attempt AttemptID, person syntax.DID) bool

// callback is where login providers send people back to.
func (s *Service) callback(r *web.Request) *web.Response
```

`isOrganization` is what keeps groups out of this package: `NewOAuthServer` passes `o.isGroupAccount`. Task 2 uses it.

- [ ] **Step 1: Write the failing tests.** The fixture passes `New` a `login.Router` whose `Pds` provider returns to `testSessionBase + CallbackPath` with a fresh state per call, signs in whoever was asked for, and can be told to sign in someone else or to fail in `Authorize` or `Exchange`. It adds two test-only routes: one that calls `Start` for `?did=` and `?return=` and notes the attempt, one that notes `Completed` for `?attempt=` and `?did=`. It registers `rt.Get(CallbackPath, s.callback)` itself until Task 2.

| Test | Requires |
| --- | --- |
| `TestSignInRoundTrip` | `Start` answers 303 to the provider, or 409 with `X-Inertia-Location` for an Inertia request. `Completed` is false. The callback answers 303 to the return path, the session ID changes, the person is signed in, and `Completed` is true for them and false for anyone else |
| `TestCompletedNeedsThemSignedIn` | false after they sign out, after 12 hours, and in another browser |
| `TestCallbackIsUsedOnce` | the same callback URL again answers 400 `unknown or expired login state`, and `Completed` stays true |
| `TestCallbackBelongsToItsBrowser` | another browser gets that 400 and is signed in as no one; the owner's then works |
| `TestCallbackUnknownState` | no `state`, and an unknown one, answer that 400 |
| `TestFailedSignInCompletesNothing` | wrong account: 401 `signed in with a different account`. `Exchange` fails: 500. In both, no one is signed in and `Completed` is false |
| `TestStartFails` | `Authorize` fails, returns no state, or the store fails: an error and no response |
| `TestParallelAttempts` | two attempts in one browser, finished in the opposite order, each go to their own return path, and both are completed |
| `TestStartKeepsReturnOnPear` | `return=//evil.example` comes back to `/` |

- [ ] **Step 2: Run** `go test ./internal/signin/`. Expected: FAIL to compile.
- [ ] **Step 3: Implement**
  - Two records in keyval namespace `signin`, both for 10 minutes. `attempt:<id>` holds `{Browser, Person, Return, Finished}`, with a random ID (`utils.RandomNonce(24)`). `state:<state>` holds `{Attempt, ProviderKey}`.
  - `Start` runs `returnPath` through `SafeReturn` and saves both records before it answers. It uses `inertia.Location` for an Inertia request and `webui.SeeOther` otherwise, since `inertia.Location` would answer 302 where `/oauth/authorize` answers 303 today. Add no state to the provider's URL; `pdsoauth` already has its own there.
  - `callback` reads the state and its attempt, checks the browser, and only then uses `Consume` on the state. That way another browser can't use it up, and nothing has to be put back. A `Consume` that finds nothing is the same 400.
  - After `Exchange`, mark the attempt finished with `PutIfPresent`, which also renews its 10 minutes, then `SignIn`, then `webui.SeeOther`. An attempt that expired meanwhile is the same 400.
  - Copy `completeLogin`'s error handling from `internal/oauthserver/oauth_server.go`: the messages, statuses, the log line for a wrong account, and `oauth.callback.err` with reason `complete_login`.
  - `metrics.go` registers `oauth.callback.err` and `oauth.callback.success` exactly as `internal/oauthserver/metrics.go` does. The meter is shared, so both packages add to the same counters.
  - A store read that fails, other than `keyval.ErrNotFound`, counts as missing and is logged, as `getFlow` does.
- [ ] **Step 4: Run** `go test ./internal/signin/ ./internal/oauthserver/ ./pkg/oauthclient/`. Expected: PASS.
- [ ] **Step 5: Check the boundary**

```bash
go list -f '{{join .Imports "\n"}}' ./internal/signin | grep -E 'fosite|oauthserver|connections|atgrp'
```

Expected: no output.

- [ ] **Step 6: Commit** `[signin]: track each sign-in from start to finish`

### Task 2: Authorization resumes on its own page

**Files:**
- Create: `internal/oauthserver/resume.go`, `internal/oauthserver/resume_test.go`
- Modify: `internal/oauthserver/{oauth_server,browser,mcp,group_create,flows,README.md}`, `internal/signin/{signin,pages}.go`
- Remove: `internal/oauthserver/session.go`; from `oauth_server.go`, `callback`, `startLogin`, `completeLogin`, `loginHop` and the `loginRouter` field; from `flows.go`, `saveHop` and `takeHop`
- Test: `internal/oauthserver/{flows,oauth_server}_test.go`, `internal/signin/signin_test.go`

**Interfaces:**
- Consumes: `Start`, `Completed`, `CallbackPath` from Task 1.
- Produces, in `oauthserver`:

```go
// resumePath is where people come back to an authorization request after
// signing in for it.
const resumePath = "/ui/authorize"

// signInStep is what an authorization request does once the person it sent to
// sign in is back.
type signInStep struct {
	Attempt    signin.AttemptID `json:"i"`
	Subject    syntax.DID       `json:"s"`
	Authorizer syntax.DID       `json:"a,omitempty"`
	Create     *pendingGroup    `json:"c,omitempty"`
}

func (s signInStep) person() syntax.DID // Authorizer, else Subject

// startSignIn sends the person step names to sign in for the request, and
// saves step for when they come back (see resume). An error means their
// provider could not start.
func (o *OAuthServer) startSignIn(r *web.Request, requestKey string, step signInStep) (*web.Response, error)

func (o *OAuthServer) resume(r *web.Request) *web.Response

func (f *flowStore) saveStep(ctx context.Context, requestKey string, browser signin.BrowserID, s signInStep) error
func (f *flowStore) step(ctx context.Context, requestKey string, browser signin.BrowserID) (signInStep, bool)
func (f *flowStore) takeStep(ctx context.Context, requestKey string, browser signin.BrowserID) (signInStep, bool)
```

`loginProof` and its record stay, and so does the consent page's check of it. Stage 3 replaces them.

- [ ] **Step 1: Write the failing tests** in `resume_test.go`

```go
func TestCallbackReturnsToTheRequest(t *testing.T)               // the callback's Location is pagePath(resumePath, key), whose own is pagePath(consentPath, key)
func TestResumeAgainGoesToConsent(t *testing.T)                  // loading resumePath a second time lands on consent, 200
func TestResumeCreatesTheGroupOnce(t *testing.T)                 // after prompt=create, a second load lands on consent; len(creator.created) == 1
func TestSignInForOneRequestDoesNotSatisfyAnother(t *testing.T)
func TestResumeNeedsTheSignIn(t *testing.T)
func TestResumeBelongsToItsBrowser(t *testing.T)                 // another browser: 400 msgRequestExpired, and the owner's still works
```

`TestSignInForOneRequestDoesNotSatisfyAnother`: Alice starts requests A and B in one browser, both waiting at the provider. She finishes A. Loading `resumePath` for B answers 400 `login no longer matches the authorization request`, and B's consent page answers 401. Finishing B then works.

`TestResumeNeedsTheSignIn`: that same 400 when the provider refused, when someone else signed in, and when the request's subject changed while she was at the provider.

- [ ] **Step 2: Run** `go test ./internal/oauthserver/ -run 'Resume|ReturnsToTheRequest|DoesNotSatisfy'`. Expected: FAIL to compile.
- [ ] **Step 3: Move the sign-in page's form to `signin`.** `sessionSignIn` goes to `pages.go`, asking `isOrganization` where it asked `isGroupAccount`, and calls `Start` with `WithLoginHint(returnPath, did)`, which is where `completeSignIn` sent people. A failed `Start` stays a 500 until Task 3. `Routes` registers `Post(PagePath)` and `Get(CallbackPath)`; drop the fixture's line. Unexport `SignIn`.
- [ ] **Step 4: Start sign-ins through `startSignIn`.** `authorize`, `opensocial`, `createGroup` and `mcpAuthorizeSubmit` all call it. On an error the first three answer 500 as today, `authorize` still counting `begin_login`. `mcpAuthorizeSubmit` still shows its form error, and logs the error, which now may be the store's.
- [ ] **Step 5: Implement `resume`**, registered at `GET resumePath`. In order:
  1. `pageRequestOf`, which refuses a request that expired or is another browser's.
  2. No step saved: redirect to consent, which refuses if no one signed in. This is a reload.
  3. The attempt isn't `Completed` by `step.person()`, or the request's subject isn't `step.Subject`: 400 `login no longer matches the authorization request`.
  4. Unless creating a group, the two group checks `callback` makes today, with the same answers.
  5. `takeStep`, which only one of two loads at once gets. The other goes to consent.
  6. Creating a group: `completeGroupCreate`, without its `completeLogin` call.
  7. `continueToConsent`, which no longer counts `oauth.callback.success`.

  Checking before taking means a load that failed because a lookup did can be tried again.
- [ ] **Step 6: Update tests of internals.** In `flows_test.go`, the `takeHop` tests become tests of `takeStep` (taken once; another browser gets nothing and doesn't use it up). `TestFlowStoreSaveHopNeedsState` and `TestFlowStoreTakeHopRefusesEmptySubject` go, since Task 1 covers what they protect. `TestHandleOpensocialSurvivesNestedFlow` saves its nested sign-in with `saveStep`.
- [ ] **Step 7: Run** `go test ./internal/signin/ ./internal/oauthserver/ ./internal/pear/... ./pkg/oauthclient/`. Expected: PASS, with no other test changed. Then:

```bash
grep -rnE 'loginRouter|loginHop|takeHop|completeLogin|startLogin' internal/oauthserver --include=*.go | grep -v 'loginRouter \*login.Router\|loginRouter,'
```

Expected: only the doc comment for `NewOAuthServer`'s parameter, which it passes to `signin.New`.

- [ ] **Step 8: Update the docs.** In `internal/oauthserver/README.md`, steps 2 to 4, "Flow state" and "Session pages": who owns the callback, the two namespaces, and `/ui/authorize`. In `signin.go`, the package comment's "For now" paragraph goes.
- [ ] **Step 9: Run the e2e suite.** Expected: PASS unchanged.
- [ ] **Step 10: Commit** `[oauth]: resume requests on their own page after sign-in`

### Task 3: One handle form

**Files:**
- Create: `typescript/apps/pear-pages/src/components/HandleForm.tsx`, `HandleForm.test.tsx`
- Modify: `internal/signin/{resolve,pages}.go`, `internal/oauthserver/{browser,mcp,group_create,oauth_server}.go`, `typescript/apps/pear-pages/src/pages/{login/mcp,session/sign-in}.tsx`
- Test: `internal/signin/{resolve,signin}_test.go`; messages in `internal/oauthserver/{session,mcp,group_create}_test.go` and `e2e/tests/member-login.spec.ts`

**Interfaces:**
- Produces, in `signin`:

```go
// MsgCannotStart is what a handle form shows when Start fails.
const MsgCannotStart = "Couldn't sign in with that handle. Check it and try again."

// ReadHandle resolves what someone typed in a handle form: a handle, with or
// without its @, a DID or a work email. If it names no account, message is what
// to show beside the field, and did is empty.
func (s *Service) ReadHandle(ctx context.Context, typed string) (did syntax.DID, message string)
```

- Produces, in pear-pages:

```tsx
type HandleFormProps = {
  action: string; // where it posts
  fields: Record<string, string>; // sent with the handle: the request, or the return path
  defaultHandle: string;
  children?: ReactNode; // shown above the button
};
export function HandleForm(props: HandleFormProps): JSX.Element
```

The messages, for every form that takes a handle:

| Case | Message | Today |
| --- | --- | --- |
| Nothing typed | `Enter your handle.` | the sign-in page says the account wasn't found |
| Names no account | `We couldn't find that account. Check the handle and try again.` | four different wordings |
| An organization, on the sign-in page | `Sign in as a person, not an organization.` | the same |
| The provider can't start | `MsgCannotStart` | the sign-in page shows a server error |

- [ ] **Step 1: Write the failing Go tests.** `TestReadHandle`, a table: a handle, `@` and the handle, spaces around it, a DID, and a work email give the DID and no message; `""`, `"  "`, `"@"`, `"???"` and an unknown handle give the messages above. `TestSessionSignInProviderCannotStart`: the form comes back with `MsgCannotStart`, what was typed and the return path. Change the messages expected in the tests listed above; the e2e spec types an unknown handle, so it now expects `We couldn't find that account`.
- [ ] **Step 2: Run** `go test ./internal/signin/ ./internal/oauthserver/`. Expected: FAIL.
- [ ] **Step 3: Implement in Go.** `sessionSignIn`, `mcpAuthorizeSubmit`, `opensocial` and `createGroup` use `ReadHandle`. `opensocial` then answers something that isn't a handle beside the field, where today it shows the Error page. `sessionSignIn` answers a failed `Start` with `MsgCannotStart` and logs the error. `msgHandleNotFound` and `msgMCPHandleFailed` go. `/oauth/authorize` and PAR keep `Resolve`: they have no form to go back to.
- [ ] **Step 4: Run** the same. Expected: PASS.
- [ ] **Step 5: Write the failing component test.** `HandleForm` prefills the handle, posts `{...fields, handle}` to `action`, shows the server's `handle` error, shows its children, is disabled while sending, and doesn't mark the field `required`, so that an empty submit gets pear's message.
- [ ] **Step 6: Implement it** from the form both pages now have word for word, and use it in both. The pages keep their headings, text and tests; `login/mcp` passes `RedirectNote` as the child. Leave the other three alone until stage 3: `login/disambiguate` is a plain GET to `/oauth/authorize` with no way to show an error, and `login/opensocial` and `login/create-group` can hold someone the app named.
- [ ] **Step 7: Run** `pnpm --filter pear-pages test` and `npx tsc --noEmit` in `typescript/apps/pear-pages`. Expected: PASS. Look at both pages in a browser once, with and without an error.
- [ ] **Step 8: Run the e2e suite.** Expected: PASS.
- [ ] **Step 9: Commit** `[oauth]: share one handle form and its messages`

## Left for stage 3

The interaction record, `next`, moving the account, member, create-group and consent pages under `/ui/authorize/`, doors, and deleting `flows.go`, `loginProof` and the fake pushed requests. Also the design's other tests from before stage 3: two browsers on one pushed request, reloading `/oauth/authorize`, and double submits of consent and create-group.
