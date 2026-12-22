# App Installations Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A customer's admin approves an app once; the app then gets short-lived tokens with its own signing key, limited to the approved slice, until the org pauses or removes it.

**Architecture:** The approval is a reserved record in the group's members space, read live by `atgrp`. `authn` gets a new kind of caller, `Installation`, that names no account and so is refused by every endpoint that has not opted in. `oauthserver` creates installations through `prompt=install` and exchanges signed assertions for tokens.

**Tech Stack:** Go 1.26, fosite v0.49.0, golang-jwt v5, gorm, keyval, Inertia + React (`pear-pages`), TanStack Start (`app`), lexgen.

**Spec:** [2026-12-22-app-installations-design.md](../specs/2026-12-22-app-installations-design.md)

## Before starting

- **Base:** `main`, after `claude/external-connectors-design` lands. Names and
  signatures below were read from that branch at `2b40d8c`; it is still moving,
  so check each one before relying on it.
- **MCP endpoint:** it drops a group session's scopes and authorizer. Until that
  is fixed separately, an old group session could still read through it after its
  app is removed. Land that fix before Task 6 ships.

## Global Constraints

- Collection `network.habitat.app.installation`; methods
  `network.habitat.app.{listInstallations,setInstallationPaused,removeInstallation}`;
  permission `network.habitat.app.install`.
- Statuses are exactly `active`, `paused`, `removed`. A record is never deleted.
- An installation reaches only the group's own spaces, never writes or manages
  `org.atgrp.meta` or `org.atgrp.members`, and holds no `rpc:` scope and no
  `credential:` `manage`.
- Live permission = record's scopes ∩ token's scopes. Nothing about an
  installation is cached across requests.
- Assertions: `ES256`; `aud` is the issuer; `iat` and `jti` required; at most 5
  minutes between `iat` and `exp`; 60 seconds of leeway.
- No refresh token is ever issued for an installation.
- Members and ordinary group sessions behave as before: existing tests change
  only where a signature does.
- Go follows `.claude/rules/go-conventions.md` and `go-tests.md`: typedefs, fakes
  not mocks, `require`, no `time.Sleep`.

## Review Focus

1. An app opens a stream, then is removed: the stream must stop carrying events
   without a reconnect (Task 4).
2. An admin approves, another removes the app, then the app redeems the code: the
   removal wins (Task 6).
3. A person asks by an email that belongs to another org, or to nobody: refused,
   and no identity is created (Task 9).
4. A second admin who cannot grant everything re-approves: nothing the app still
   asks for is lost (Task 6).
5. An installed app calls search without naming a space: refused, not answered
   with everything the group can read (Task 5).

## Files

| File | Responsibility |
|---|---|
| `internal/groupactor/actor.go` | Who acts for a group: a member or an installation |
| `internal/atgrp/installation_scopes.go` | What an installation may hold |
| `internal/atgrp/installation.go` | The record: install, read, list, pause, remove |
| `internal/authn/caller_installation.go` | The `Installation` caller |
| `internal/clientmetadata/assertion.go` | Verifying a signed assertion |
| `internal/oauthserver/install.go` | `prompt=install`, approval and code exchange |
| `internal/oauthserver/installation_token.go` | Assertion in, token out |
| `internal/pear/handlers/app/*.go` | The three management methods |
| `typescript/apps/pear-pages/src/pages/login/install.tsx` | Asks which org |
| `typescript/apps/app/src/server/fns/installations.ts`, `src/components/apps/InstalledApps.tsx` | "Apps with access" |

---

### Task 1: What an installation may hold

**Files:**
- Create: `internal/groupactor/actor.go`, `internal/atgrp/installation_scopes.go`
- Test: `internal/atgrp/installation_scopes_test.go`

**Interfaces:**
- Produces:

```go
package groupactor

type ClientID string
type InstallationID string

// Actor is who acts for a group: a Member or an Installation.
type Actor interface{ isActor() }

// Member is a member acting through an app. ClientID is empty when no app is
// involved.
type Member struct {
	DID      syntax.DID
	ClientID ClientID
}
type Installation struct {
	ID       InstallationID
	ClientID ClientID
}

package atgrp

var ErrInstallationScope = errors.New("not available to an installed app")

// CheckInstallationScopes returns ErrInstallationScope, naming the scope, for
// the first of requested an installation on group can never hold. An empty
// group skips only the check of which authority a scope names.
func CheckInstallationScopes(group syntax.DID, requested []string) error

// installationPermissions is what stored scopes grant an installation on
// group. It drops whatever CheckInstallationScopes would refuse.
func installationPermissions(group syntax.DID, stored []string) scope.Set
```

- [ ] **Step 1: Write the failing test** `TestCheckInstallationScopes`, a table over group `did:plc:group`:

| Scope | Result |
|---|---|
| `atproto` | ok (grants nothing) |
| `space:network.habitat.slack.channel?action=read` | ok |
| `space:network.habitat.slack.channel?authority=did:plc:group&action=read` | ok |
| `space:network.habitat.slack.channel?authority=*&action=read` | refused |
| `space:network.habitat.slack.channel?authority=did:plc:other&action=read` | refused; ok when group is empty |
| `space:*?action=read` | ok |
| `space:*?action=create` | refused: covers configuration spaces |
| `space:org.atgrp.members?action=read` | ok |
| `space:org.atgrp.members?collection=org.atgrp.role&action=update` | refused |
| `space:org.atgrp.meta?manage=update` | refused |
| `space:network.habitat.slack.channel?manage=create` | ok |
| `rpc:network.habitat.relationship.setUserRelation?aud=*` | refused |
| a `credential:` scope with action `proxy` | ok |
| a `credential:` scope with action `manage` | refused |
| `nonsense:x` | refused |

  And `TestInstallationPermissionsDropRefusedScopes`: stored `space:*?action=create` plus a channel read → a set that reads the channel and `AllowsRecord` nothing in the members space.
- [ ] **Step 2: Run** `go test ./internal/atgrp -run 'InstallationScopes|InstallationPermissions'` — FAIL, undefined.
- [ ] **Step 3: Implement.** Parse with `scope.Parse(raw, group)`. Both functions share one unexported predicate over a parsed `scope.Scope`, so they cannot disagree. Use the existing credential scope syntax in `internal/scope/credential.go` for the test's literals.
- [ ] **Step 4: Run** the same command — PASS.
- [ ] **Step 5: Commit** "Add the scopes an installed app may hold".

### Task 2: The installation record

**Files:**
- Create: `lexicons/network/habitat/app/installation.json`, `internal/atgrp/installation.go`
- Modify: `internal/syntax/reserved.go` (`InstallationCollection`, added to `ReservedCollections`), `internal/atgrp/habitat.go` (add `network.habitat.app.install`, `.setInstallationPaused`, `.removeInstallation` to `ConfigureMethods`; `.listInstallations` to `MemberMethods`), generated `api/`
- Test: `internal/atgrp/installation_test.go`

**Interfaces:**
- Consumes: Task 1.
- Produces:

```go
type InstallationStatus string // InstallationActive, InstallationPaused, InstallationRemoved

type InstalledApp struct {
	ID         groupactor.InstallationID
	ClientID   groupactor.ClientID
	Scopes     []string
	Status     InstallationStatus
	ApprovedBy syntax.DID
	ApprovedAt time.Time
	RemovedAt  time.Time // zero unless removed
}

type InstallInput struct {
	Group      syntax.DID
	ClientID   groupactor.ClientID
	Scopes     []string
	ApprovedBy syntax.DID
	ApprovedAt time.Time
}

var ErrNotInstalled, ErrMayNotInstall, ErrRemovedSinceApproval error

func (s *Store) Install(ctx context.Context, in InstallInput) (InstalledApp, error)
// InstalledApp returns the record in any status, or ErrNotInstalled.
func (s *Store) InstalledApp(ctx context.Context, group syntax.DID, client groupactor.ClientID) (InstalledApp, error)
func (s *Store) ListInstalledApps(ctx context.Context, group syntax.DID) ([]InstalledApp, error)
func (s *Store) SetInstallationPaused(ctx context.Context, group syntax.DID, client groupactor.ClientID, paused bool) error
func (s *Store) RemoveInstallation(ctx context.Context, group syntax.DID, client groupactor.ClientID) error
```

The lexicon's fields are the spec's table, all required but `removedAt`. The key is `habitat_syntax.AppAccessRkey(clientID)`.

- [ ] **Step 1: Write the failing tests**
  - `TestInstallLifecycle`: install → `active` with an ID; install again with other scopes → same ID, new scopes and approver; pause, install again → still `paused`, scopes replaced; resume → `active`; remove → `removed` with `RemovedAt`; pausing a removed app → `ErrNotInstalled`; install after removal → `active` with a **different** ID and zero `RemovedAt`.
  - `TestInstallNeedsTheInstallMethod`: `ApprovedBy` a plain member, or someone who left → `ErrMayNotInstall`, and nothing is stored.
  - `TestInstallRefusesScopesNoAppMayHold` → `ErrInstallationScope`.
  - `TestRemovalBeatsAnEarlierApproval`: remove at T, `Install` with `ApprovedAt` before T → `ErrRemovedSinceApproval`; status stays `removed`.
  - `TestInstallationRecordIsReserved`, in `internal/pear/handlers/space`: an admin's group session calling `putRecord` on this collection is refused as it is for `appAccess`.
- [ ] **Step 2: Run** `go test ./internal/atgrp ./internal/pear/handlers/space -run Install` — FAIL.
- [ ] **Step 3: Implement.** Every change runs in `WithGroupTx`, reading the record there first. The approver check is `AllowsMethod(…, "network.habitat.app.install")` in the same transaction. IDs are 128 random bits, base32. Regenerate the API packages the way the repo's other lexicon commits do, including `lexgen.json` if it lists lexicons by name.
- [ ] **Step 4: Run** the same command, plus `go test ./internal/atgrp -run GrantBuiltin` — PASS. The second confirms existing groups' roles gain the new methods.
- [ ] **Step 5: Commit** "Keep app installations in the group's members space".

### Task 3: Group checks take an actor

**Files:**
- Modify: `internal/atgrp/access.go`, `guard.go`, `writes.go`; `internal/authn/caller.go` (`Groups`), `caller_group_session.go`; `internal/authn/testutil/verifier.go`; `internal/pear/handlers/space/{atgrp_guard,create_space,delete_space,policy}.go`; `internal/pear/handlers/credential/use.go`; tests that call these
- Test: `internal/atgrp/installation_access_test.go`

**Interfaces:**
- Consumes: Tasks 1 and 2.
- Produces: `authorizer syntax.DID` becomes `actor groupactor.Actor` in
  `SessionPermissions`, `ApplyGroupWrites`, `AuthorizeGroupRecordWrites`,
  `AuthorizeSessionWrites`, `UpdateSpacePolicyAs`, `CreateSpaceAs` and
  `DeleteSpaceAs`; parameter order is unchanged. New:

```go
// LoadActorAccess is what actor may do in group right now.
func (s *Store) LoadActorAccess(ctx context.Context, group syntax.DID, actor groupactor.Actor) (Access, error)
```

Rules for `LoadActorAccess`:
- **Installation:** loads the record by `ClientID`. Unless its ID matches and it is `active`, returns an empty `Access`. Otherwise an `Access` that acts for the group with `installationPermissions`, no roles and nothing assignable.
- **Member:** `LoadAccess`, except that a non-empty `ClientID` with an installation record on the group, in any status, returns an empty `Access`. This is what stops an app's old group sessions, open streams included.
- A nil actor, or a member that is empty or the group itself, returns an empty `Access`. The existing "missing group session authorizer" errors stay.

- [ ] **Step 1: Write the failing tests**
  - `TestInstallationPermissionsAreLive`: `SessionPermissions` for an installation allowed to read channels, with a token that says the same, reads the channel; with a narrower token, only that; after pause, after removal, and with a stale ID, nothing.
  - `TestInstallationActsOnlyWithinItsSlice`: with write and manage on one space type it can create such a space, write a record there and delete the space; it cannot create another type, write a role or membership, or call `UpdateSpacePolicyAs` on the members space.
  - `TestInstallingEndsTheAppsGroupSessions`: an admin's session for client A works; installing A makes it hold nothing; removing A leaves it holding nothing; client B's session is untouched.
- [ ] **Step 2: Run** `go test ./internal/atgrp -run Install` — FAIL.
- [ ] **Step 3: Implement.** Let the compiler find every caller. `GroupSession` passes `Member{DID: Authorizer, ClientID: ClientID}`. Check each remaining use of `Access.Member` for an installation: it must never make one an admin or count it as a member (`hasRecoveryMember`, `canRecover`).
- [ ] **Step 4: Run** `go build ./... && go test ./internal/atgrp ./internal/authn/... ./internal/pear/... ./internal/oauthserver` — PASS.
- [ ] **Step 5: Commit** "Let an installation act for a group".

### Task 4: The installation caller, refused by default

**Files:**
- Create: `internal/authn/caller_installation.go`, `internal/pear/routes/installation_test.go`
- Modify: `internal/authn/caller.go` (interface, `Access.Installation`), the other `caller_*.go`
- Test: `internal/authn/caller_test.go`

**Interfaces:**
- Consumes: Task 3.
- Produces:

```go
type Installation struct {
	Group    syntax.DID
	ID       groupactor.InstallationID
	ClientID groupactor.ClientID
	Scopes   scope.Set
	// Person is set in Task 9.
}

// GroupActor is a caller that may write as a group.
type GroupActor struct {
	Group  syntax.DID
	Actor  groupactor.Actor
	Scopes scope.Set
}

// added to Caller: true for GroupSession and Installation, false for the rest
AsGroupActor() (GroupActor, bool)
```

`Installation` answers:

| Question | Answer |
|---|---|
| `Subject`, `AsGroupSession` | no |
| `ReadSpace`, `HoldAccess`, `WriteRepo`, `RemoveFromRepo` | as `GroupSession`, with the installation as actor |
| `Reads` | `ReadGrant{Reader: Group, Limit: …}`, the limit asking live permissions each time |
| `ManageSpace` | create, update, delete, getSpace, members; the rest denied |
| `DelegateRead`, `MintServiceAuth`, `GroupMember`, `GroupMethod` | denied |

- [ ] **Step 1: Write the failing tests** in `caller_test.go`, on the existing `host`:
  - `TestInstallationAnswersWithinItsSlice`: one row per question above, in and out of the slice, and in another authority's space the group may read (`lent`): denied.
  - `TestInstallationReadLimitFollowsRemoval`: take `Reads()`, remove the app, `Limit.ReadAccess` → `ReadNone`.
  - `TestInstallationNamesNoAccount`.
- [ ] **Step 2: Write the failing test** `TestInstallationRefusedUnlessListed` in `internal/pear/routes`. Walk the router from `RegisterHandlers` with `mux.Walk`. Every path must be in one map, path → `{allowed bool; request}`, so a new route fails until someone lists it. For each refused route, send its minimal valid request as an installation and require 401, 403 or 404. At this task every route is refused except those that only ask `ReadSpace`, `Reads` or `HoldAccess`, but **search is refused** until Task 5. Also call the MCP endpoint, `getServiceAuth`, a proxied call and `getDelegationToken`.
- [ ] **Step 3: Run** `go test ./internal/authn ./internal/pear/routes` — FAIL.
- [ ] **Step 4: Implement.** Move the checks `GroupSession` and `Installation` share into functions over `GroupActor`, so the rules exist once. Add `OneSpace bool` to `ReadGrant`, "the reader may read more than Limit covers, so an index that matches only the reader must be asked about one space"; set it for both. `SearchRecords` uses it in place of `AsGroupSession`.
- [ ] **Step 5: Run** `go test ./internal/authn/... ./internal/pear/... ./internal/spacestream/... ./internal/mcpserver/...` — PASS.
- [ ] **Step 6: Commit** "Add the installation caller, refused by default".

### Task 5: Endpoints that accept an installation

**Files:**
- Modify: `internal/pear/handlers/space/{create_space,delete_space,policy,atgrp_guard,remote_write,list_spaces,search_records}.go`, `internal/pear/handlers/relationship/list_related_spaces.go`, `internal/pear/handlers/credential/use.go`
- Test: `internal/pear/handlers/space/installation_test.go`, `internal/pear/handlers/credential/use_test.go`, `internal/pear/routes/installation_test.go`

**Interfaces:**
- Consumes: `Caller.AsGroupActor`, `ReadGrant.OneSpace`.
- Produces: no new names.

- [ ] **Step 1: Write the failing tests**
  - `TestInstallationWritesItsOwnSpaces`: create a memberspace, put its members, put and delete a record, delete the space; the same on a type outside the slice → 403 `NotAuthorized` for create, 404 otherwise.
  - `TestListSpacesShowsAnInstallationItsSlice`: the group has a Slack and a GitHub space, the slice covers Slack → only Slack. An ordinary group session's answer is unchanged.
  - `TestSearchAsInstallation`: no `space` → 400; a covered space → matches; an uncovered one → 404.
  - `TestStreamEndsForARemovedApp`: open `subscribe`, receive one event, remove the app, write another → it never arrives.
  - `TestInstallationUsesNamedConnections`: `listUsable` and `proxy` work for the connection the scope names, and for no other, including one a member shares. The recorded event's consumer is the client ID and its actor is empty.
- [ ] **Step 2: Run** `go test ./internal/pear/...` — FAIL.
- [ ] **Step 3: Implement.** Where a handler takes the group from `Subject` in order to write, take it from `AsGroupActor` first and fall back to `Subject`. `ListSpaces` for an installation lists as `Reads().Reader`, then keeps the spaces `ReadSpace` allows. In `credential/use.go`, `orgSession` returns a `GroupActor` and its client ID; an installation never gets a shared member connection. Move the newly allowed routes to `allowed: true` in the route table. `uploadBlob` stays refused.
- [ ] **Step 4: Run** the same command — PASS.
- [ ] **Step 5: Commit** "Serve installed apps their slice".

### Task 6: Installing

**Files:**
- Create: `internal/oauthserver/install.go`, `typescript/apps/pear-pages/src/pages/login/install.tsx`
- Modify: `internal/oauthserver/{oauth_server,browser,fosite_session,credential_consent,group_login}.go`, `internal/authn/credential_info.go`, `internal/pear/services/services.go`, `typescript/apps/pear-pages/src/pages/login/consent.tsx`
- Test: `internal/oauthserver/install_test.go`, `install.test.tsx`, `consent.test.tsx`

**Interfaces:**
- Consumes: Task 2's store, `authn.Access.Installation`.
- Produces:

```go
// Installations is the group store as the OAuth server uses it. *atgrp.Store
// implements it.
type Installations interface {
	Install(context.Context, atgrp.InstallInput) (atgrp.InstalledApp, error)
	InstalledApp(context.Context, syntax.DID, groupactor.ClientID) (atgrp.InstalledApp, error)
	AllowsMethod(ctx context.Context, group, actor syntax.DID, method syntax.NSID) (bool, error)
}

// WorkEmails looks emails and domains up without creating anything.
// *emaildomain.Store implements it.
type WorkEmails interface {
	LookupDomain(ctx context.Context, domain string) (syntax.DID, emaildomain.LoginMethod, bool, error)
	GetDID(ctx context.Context, email emaildomain.Email) (syntax.DID, bool, error)
	GetOrgDID(ctx context.Context, did syntax.DID) (syntax.DID, bool, error)
}

func WithInstallations(i Installations, e WorkEmails) Option

// mergeInstallScopes is the slice a new approval leaves. chosen is what the
// approver granted. Whatever existing held that requested still asks for, and
// grantable does not cover, is kept.
func mergeInstallScopes(group syntax.DID, existing, requested, grantable, chosen []string) []string
```

`session` gains `Install bool`, `ApprovedAt time.Time` and `InstallationID string`; the token claim is `installation`. `CredentialInfo` gains `InstallationID`. The token response gains `installation_id`.

**Flow.** `authorize` handles `prompt=install` before it looks at the remembered login:
1. Group from `login_hint`: a DID or handle that is a group, or a work email through `LookupDomain`. The request's subject becomes the group. An email is also saved as the sign-in hint, `signInHint{Display: email}`, not fixed.
2. No hint → `/ui/login/install`, a form with one field, `org`, posted to `/oauth/install`. An unknown answer is a field error: `We couldn't find that organization. Check the address and try again.`
3. An unknown hint in the URL → redirect to the app with `error=org_not_found`.
4. Then the existing group sign-in page and callback, with one change. The
   sign-in form refuses anyone not yet a member, which would stop a new org's
   first admin. For an install, it also lets through an identity provisioned into
   this group (`WorkEmails.GetOrgDID`). Signing in admits them, and the callback
   still requires membership.

`HandlePAR` resolves `login_hint` too, and creates an identity for a new email.
For an install it must use step 1 instead.

- [ ] **Step 1: Write the failing test** `TestMergeInstallScopes`:

| Case | Result |
|---|---|
| no existing record | `chosen` |
| existing has A, B; requested A | A |
| requested A, B; approver may grant only A; existing had B | A, B |
| requested A, B; approver may grant only A; no existing | A |
| existing names connection X; approver may grant the provider and unticked X | X dropped |

- [ ] **Step 2: Write the failing flow tests**, built like `TestHandleOpensocialSignInE2E`:
  - `TestInstallE2E`: push with `login_hint` the group, sign in as admin, approve, redeem. The response has `sub` = group, `installation_id`, `scope`, an access token and **no** `refresh_token`. The record is stored, no `appAccess` record is, and `VerifyToken` returns an `authn.Installation`.
  - `TestInstallByWorkEmail`: a known domain, pushed or in the URL, reaches the group's sign-in page prefilled, and no identity exists for the email yet; an unknown domain → `org_not_found`.
  - `TestInstallFirstSignIn`: the org's first person, arriving by work email, becomes its admin at sign-in and can approve. Someone provisioned into another org is still refused before sign-in.
  - `TestInstallRefusals`: a plain member → 401 page; a client without the JWT bearer grant type, without a key, or registered through MCP → `invalid_request`; a request with an `rpc:` scope → `invalid_scope`, both pushed and not pushed.
  - `TestInstallRechecksAtExchange`: the approver loses the role, or the app is removed, between approval and exchange → `invalid_grant`, nothing stored.
  - `TestInstalledAppCannotSignInAsTheGroup`: an ordinary group sign-in for an installed client → `error=access_denied` with description `This app must be installed.`; its old refresh token → `invalid_grant`; both also after removal. A member's personal sign-in still works.
  - `TestInstallNamesEveryConnection`: all connections ticked → stored scopes still name each; a provider whose connections members share is granted only the org's own.
- [ ] **Step 3: Run** `go test ./internal/oauthserver -run Install` — FAIL.
- [ ] **Step 4: Implement.**
  - Run `CheckInstallationScopes` in `HandlePAR`, `retrieveAuthorizeRequest` (with the group once known) and `finishAuthorize`.
  - At exchange, call `Install` after `NewAccessRequest` succeeds and before `NewAccessResponse`, and set the session's `InstallationID`. fosite skips refresh tokens for a client without that grant type, so give the request a client that reports none. The code must still be used up.
  - `VerifyToken` checks the installation claim first. A token carrying one must never become an `Account` or a `GroupSession`.
  - Refuse installed clients in `authorize`, in `finishAuthorize`, and for `refresh_token` before `NewAccessResponse`.
- [ ] **Step 5: Pages.** `consentPage` passes `install: true` and `removed: DescribedScope[]`, the operations re-approval drops. The consent page then shows, above its buttons: `This access belongs to {org} and stays until someone removes it, even if you leave.` and, when `removed` is not empty, `This will be removed:` with the list. Test both, and that neither shows for an ordinary request. Test that `install.tsx` posts the field and shows its error.
- [ ] **Step 6: Run** `go test ./internal/oauthserver ./internal/pear/...` and `pnpm --filter pear-pages test` — PASS.
- [ ] **Step 7: Commit** "Install apps with prompt=install".

### Task 7: Tokens from signed assertions

**Files:**
- Create: `internal/clientmetadata/assertion.go`, `internal/oauthserver/installation_token.go`
- Modify: `internal/oauthserver/oauth_server.go` (keep the JWT strategy; branch in `HandleToken`), `internal/clientmetadata/attestation.go` (share the key lookup)
- Test: `internal/clientmetadata/assertion_test.go`, `internal/oauthserver/installation_token_test.go`

**Interfaces:**
- Consumes: Task 6's `Installations`, `session.InstallationID`.
- Produces:

```go
package clientmetadata

type Assertion struct {
	ClientID  string
	Subject   syntax.DID
	ID        string // jti
	Person    string // empty, a DID or an email
	ExpiresAt time.Time
}

var ErrInvalidAssertion = errors.New("invalid assertion")

// PeekAssertion reads iss and sub without verifying anything.
func PeekAssertion(raw string) (clientID string, subject syntax.DID, err error)
func VerifyAssertion(ctx context.Context, r *Resolver, raw, audience string) (Assertion, error)
```

In `HandleToken`, before fosite: when the grant type is JWT bearer and the peeked subject is a group, `installationToken(w, r)` answers the whole request. Everything else, the built-in apps included, reaches fosite as today. Handling it outside fosite avoids its rule that every matching handler must succeed.

- [ ] **Step 1: Write the failing tests** in `clientmetadata`: `TestVerifyAssertion`, a table over wrong key, unknown `kid`, `alg` none and HS256, wrong `aud`, missing `iat`, missing `jti`, `exp` 6 minutes after `iat`, `iat` 2 minutes ahead, and expired 2 minutes ago: each `ErrInvalidAssertion`. A failed metadata fetch returns the same generic error.
- [ ] **Step 2: Write the failing tests** in `oauthserver`:
  - `TestAssertionGetsAToken`: `token_type`, `expires_in`, `sub`, `scope` and `installation_id` as at exchange; no refresh token; asking for less gives less; asking for more → `invalid_scope`.
  - `TestAssertionReplay`: the same assertion twice → second is `invalid_grant`; sent concurrently, exactly one succeeds; two clients using the same `jti` both succeed.
  - `TestAssertionFetchesNothingForStrangers`: `iss` with no record on that group → bare `invalid_grant` and zero requests to the metadata server.
  - `TestAssertionReasons`: `paused` and removed (`not_installed`) appear in `reason` with a valid signature, and never with an invalid one.
  - `TestAssertionForAnotherOrg`: installed on A, `sub` B → `invalid_grant`.
  - `TestAssertionClientIDMustMatch`: a form `client_id` other than `iss` → `invalid_request`.
  - `TestBuiltinAssertionUnchanged`: a built-in client naming a person still gets a token. If an existing test has one naming a group, stop and report: that caller needs an installation.
- [ ] **Step 3: Run** `go test ./internal/clientmetadata ./internal/oauthserver -run Assertion` — FAIL.
- [ ] **Step 4: Implement** the spec's checks in its order. One-time use is `PutIfAbsent` in namespace `assertion_jti`, key hex SHA-256 of `iss + "\x00" + jti`, kept until `exp` plus 60 seconds; `ErrAlreadyExists` is a replay, and any other store error refuses. Sign with the server's `DefaultJWTStrategy.GenerateAccessToken` over a request carrying the session and granted scopes, so introspection needs no change.
- [ ] **Step 5: Run** the same command, then `go test ./internal/oauthserver` — PASS.
- [ ] **Step 6: Commit** "Exchange signed assertions for installation tokens".

### Task 8: Managing installations

**Files:**
- Create: `lexicons/network/habitat/app/{listInstallations,setInstallationPaused,removeInstallation}.json`, `internal/pear/handlers/app/{list_installations,set_installation_paused,remove_installation}.go`
- Modify: `internal/pear/routes/routes.go`, `internal/pear/services/services.go`, `internal/atgrp/login.go` (`HasAppAccess`), `typescript/internal/src/atgrp/describe.ts`, generated APIs
- Test: `internal/pear/handlers/app/app_test.go`, `describe.test.ts`

**Interfaces:**
- Consumes: Task 2's store.
- Produces: a query and two procedures, each taking `org`; the procedures also take `clientId`, and pause takes `paused: boolean`. The query returns `installations: [{clientId, scopes, status, approvedBy, approvedAt, removedAt?}]`, newest approval first, removed ones included. The store implements `credentials.ConsumerStatus`:

```go
// Paused reports whether consumer is an app group has paused or removed.
func (s *Store) Paused(ctx context.Context, group syntax.DID, consumer credentials.ConsumerID) (bool, error)
```

- [ ] **Step 1: Write the failing tests**
  - `TestManageInstallations`: an admin lists, pauses, resumes and removes; a member lists but gets 401 for the others; an outsider gets 401 for all; an unknown `clientId` → 404 `NotInstalled`.
  - `TestPauseStopsAnIssuedToken`: a token from before the pause is refused on its next read and works again after resuming; after removal it stays refused, and after reinstalling too.
  - `TestHasAppAccessCountsInstallations`: true while active, false when paused or removed, unchanged for `appAccess` records.
- [ ] **Step 2: Run** `go test ./internal/pear/handlers/app ./internal/atgrp` — FAIL.
- [ ] **Step 3: Implement** with `GroupHostCaller` and `RequireGroupMethod`, as `credential/list_clients.go` does. Pass the store to `credentials.NewStore` with `WithConsumerStatus`; if `atgrp` importing `credentials` makes a cycle, put a small adapter in `services.go`. Add the methods to `describe.ts` as "See, pause and remove apps with access" and `install` as "Install apps". Add the routes to Task 4's table as refused.
- [ ] **Step 4: Run** `go test ./internal/...` and `pnpm --filter internal test` — PASS.
- [ ] **Step 5: Commit** "List, pause and remove installed apps".

### Task 9: Asking as a person

**Files:**
- Modify: `internal/authn/caller_installation.go`, `internal/authn/credential_info.go`, `internal/oauthserver/{fosite_session,installation_token,oauth_server}.go`
- Test: `internal/authn/caller_test.go`, `internal/oauthserver/installation_token_test.go`, `internal/pear/routes/installation_test.go`

**Interfaces:**
- Produces: `Installation.Person syntax.DID`; token claim `person`; error reason `person_not_member`.

With `Person` set: `ReadSpace` needs the installation's permission, the person's membership of `Group`, and the space's policy admitting the person. `Reads` has `Reader: Person` and a limit that asks membership and the installation each time. `AsGroupActor`, writes, `ManageSpace` and `HoldAccess` refuse.

- [ ] **Step 1: Write the failing tests**
  - `TestInstallationAsPerson`: a private space the person is in → read; one they are not in → denied; one they are in but the slice does not cover → denied; their personal space → denied; after they leave the group → everything denied, an earlier `ReadGrant` included.
  - `TestAssertionForAPerson`: by DID and by email; an email of another org's member, an unknown email, and the group's own DID → `person_not_member`, with no identity created.
  - Extend the route table with a second pass as a person: only reads, `getSnapshot`, `subscribe`, `listSpaces` and search in one space succeed.
- [ ] **Step 2: Run** `go test ./internal/authn ./internal/oauthserver ./internal/pear/routes -run 'Person|Installation'` — FAIL.
- [ ] **Step 3: Implement.** Emails go through `WorkEmails.GetDID`, never `resolveLoginHint`, which creates identities.
- [ ] **Step 4: Run** `go test ./internal/...` — PASS.
- [ ] **Step 5: Commit** "Let an installed app ask as a member".

### Task 10: The "Apps with access" page

**Files:**
- Create: `typescript/apps/app/src/server/fns/installations.ts`, `typescript/apps/app/src/components/apps/InstalledApps.tsx`
- Modify: `typescript/apps/app/src/routes/_member/g.$org/settings.tsx`
- Test: `typescript/apps/app/test/installations.test.ts`, `InstalledApps.test.tsx`

**Interfaces:**
- Consumes: Task 8's methods, called as `orgClient.ts` calls `listProviders`.
- Produces: `listInstalledApps(org)`, `setAppPaused(org, clientId, paused)`, `removeApp(org, clientId)`.

- [ ] **Step 1: Write the failing tests**: a row shows the app, its access in words, who approved it and when; paused rows offer Resume; removed ones sit in a collapsed "Removed" list with no buttons; a member without the methods sees no buttons; Remove asks first; no apps → `No apps have access.`
- [ ] **Step 2: Run** `pnpm --filter app test` — FAIL.
- [ ] **Step 3: Implement** as a card on the settings page, reusing the confirm pattern of `ResetIndexCard`. The app's name comes from its client metadata through pear's existing `/client-metadata` proxy, falling back to its host name. Always show the host name too, because an app chooses its own name. Confirmation copy: `{app} loses access now. It may keep data it already copied, and anyone it shared a space with keeps that access.`
- [ ] **Step 4: Run** `pnpm --filter app test` — PASS. Open the page in a browser with one active, one paused and one removed app, and check each action.
- [ ] **Step 5: Commit** "Show and manage apps with access".

### Task 11: End to end, and how to use it

**Files:**
- Create: `e2e/tests/app-installation.spec.ts`
- Modify: `internal/oauthserver/README.md`

- [ ] **Step 1: Write the test**: a small client with its own key and hosted metadata installs on org A by work email, gets a token by assertion, copies a space with `getSnapshot`, sees a new record on `subscribe`, is refused on org B, is paused on the settings page and refused, is resumed, then removed and refused.
- [ ] **Step 2: Run** `moon run e2e:test -- tests/app-installation.spec.ts` (needs Docker) — PASS.
- [ ] **Step 3: Document** in the README: metadata an app needs, the `prompt=install` request, the assertion with an example, error reasons, that the org must be read from the token response and never the redirect, and that a changed `scope` means reading again from the start.
- [ ] **Step 4: Run** the repo's lint and format checks and `go test ./...` — PASS.
- [ ] **Step 5: Commit** "Test and document app installations".

## Shipping

Tasks 1–5 change nothing visible and can ship as they land. Tasks 6–9 are usable
only by an app an admin chooses to install; do not point an outside developer at
them until Task 10 ships.
