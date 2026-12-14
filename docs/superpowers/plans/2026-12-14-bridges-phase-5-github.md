# Bridges phase 5: the GitHub connector — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking. Use the repo's `go-tdd` skill for every Go task.

**Goal:** A GitHub organization, through a GitHub App the organization installs, is mirrored into group-owned bridged spaces: one space per repository, private repositories readable by exactly their collaborators, internal and public repositories readable by the group members who are organization members, issues and pull requests as `bridge.document`, comments and reviews as `bridge.message` (discussions optional), kept current by `since` polling and webhooks, with permissions re-read hourly. Collaborators are identified by their GitHub account (linked by signing in through Habitat) or, where the organization has them, by SAML or verified-domain emails.

**Architecture:** Package `internal/bridge/connectors/github` holds a `Connector` built on an interface-level client `API` with two implementations: `httpAPI` (standard library only: `net/http`, `crypto/rsa` for the App JWT, through the phase 3 `source.Requester`) and `FakeAPI` (in memory, scriptable). Installation tokens are minted from the App JWT and cached in the connection's credentials through `k.Credentials()`. Webhooks arrive through the phase 3 events endpoint (`EventReceiver`); because GitHub does not retry, the access sync also asks GitHub to redeliver failed deliveries, and the weekly prune re-lists everything.

**Tech Stack:** Go, `net/http`, `net/http/httptest`, `crypto/rsa`, `crypto/hmac`, phase 3 `internal/bridge/source`, phase 2 `AccountLinker` (`golang.org/x/oauth2`, already a direct dependency), River via `internal/jobs`, testify.

**Spec:** `docs/superpowers/specs/2026-12-07-external-bridges-design.md` ("Connector contract", "What each connector must do", "Policy guidance", "Push and poll", "Connector helpers", "Findings"); `docs/superpowers/specs/2026-12-11-bridge-connector-assessments.md` ("GitHub", "How Airbyte does it" items 4, 6, 9). Builds on phases 1–3 and on phase 4 Task 1 (install steps, admin methods, `KeepSpace`, `UnreadableScopeIsSkipped`, the `bridge_connector` flag).

## Global Constraints

- **No real GitHub organization is available.** Every behaviour is built against `type API interface` in the connector package. `httpAPI` is tested only with `httptest` servers replaying hand-written JSON fixtures under `internal/bridge/connectors/github/testdata/` that follow GitHub's documented REST and GraphQL shapes (`https://docs.github.com/en/rest`, API version `2022-11-28`). The conformance suite runs against `FakeAPI`. See "Verified only against fixtures".
- **HTTP only through `source.Requester`** with the GitHub classifier and `k.Limiter()`. No GitHub SDK; the JWT is built with `crypto/rsa` and `encoding/base64` (no new dependency).
- **Customer-created GitHub App**, one per connection (from a manifest we provide), installed on one organization. Repository permissions (read): Metadata, Issues, Pull requests, Discussions (optional); organization permission (read): Members. No Contents permission (no source code, no markdown files in this phase). Webhook URL = the connection's callback URL.
- **Scope = repository**, keyed by the numeric repository id, so a rename or transfer inside the organization is not a delete. Space type `network.habitat.bridge.github.repo`.
- **Item external ids** are GitHub's numeric ids: `issue/<id>` (issues and pull requests), `comment/<id>`, `review/<id>`, `reviewcomment/<id>`, `discussion/<id>`, `dcomment/<id>`. A transferred issue keeps its id, so its new repository's write is a move (delete-then-create, obligation 4).
- **Guests are not "everyone".** The connection role `members` is held only by resolved group members who are organization members (`role=all` of `/orgs/{org}/members`); outside collaborators never hold it.
- **REST and GraphQL are separate budgets.** GraphQL is used only for SAML identities, verified-domain emails and discussions.
- Default cadences: access **60 min** (assessments: one collaborators call per private repository is a real share of the hourly budget), crawl 15 min, prune **7 days**. With healthy webhooks (`PushCadence`): access 60 min, crawl 60 min, push window 6 h.
- Both dialects; connector tests that run jobs use `bridgetest` with `HABITAT_TEST_PGURL`.
- Commands (no `moon`; `.superpowers/sdd/ENV.md`): `pg_ctlcluster 16 main start`; `export HABITAT_TEST_PGURL='postgres://habitat:habitat@localhost:5432/habitat_test?sslmode=disable'`; `go test -count=1 ./internal/bridge/... ./cmd/pear/`; `golangci-lint fmt <changed dirs>` and `golangci-lint run <changed packages>` before each commit, never from the repo root. No migrations are expected.
- Commit messages: `github: ...`, `bridge: ...`, `pear: ...`.

## Review Focus

1. **A private repository's collaborator who has not linked.** Without SAML, a collaborator resolves only through an `account` link. Until they link, they read nothing; the moment they link, they read without waiting for a sync. Pinned in Task 4 and Task 9 (phase 2's `LinkGrantsWithoutSync`).
2. **Visibility change.** A public repository made private must move from the connection role to its collaborator list with removals first; at no committed point may an organization member who is not a collaborator read. Pinned in Task 5.
3. **A missed webhook.** GitHub does not retry, Apps are never sent `repository.deleted`, and a base-permission change emits nothing. The hourly access sync, the redelivery poll and the weekly prune must converge without events. Pinned in Task 7 and Task 9 (`DroppedEventsConverge`).
4. **Webhook signature.** A body whose `X-Hub-Signature-256` does not match, or that lacks it, is never stored. Pinned in Task 7.
5. **Installation token refresh under concurrency.** Two jobs of one connection must not mint tokens in a loop or overwrite a newer token with an older one. Pinned in Task 1.

---

## File structure

| File | Responsibility |
| --- | --- |
| `internal/bridge/connectors/github/api.go` | `API` interface and GitHub types |
| `internal/bridge/connectors/github/auth.go` | App JWT, installation token minting and caching |
| `internal/bridge/connectors/github/http.go` | `httpAPI`: REST and GraphQL through `source.Requester` |
| `internal/bridge/connectors/github/classify.go` | Classifier rules, `LimitPolicies` |
| `internal/bridge/connectors/github/fake.go` | `FakeAPI`: in-memory organization, scripted changes, webhook deliveries |
| `internal/bridge/connectors/github/connector.go` | `Connector`, `New`, settings, install steps, `Validate`, credential identity |
| `internal/bridge/connectors/github/identity.go` | Members, SAML and domain emails, principals, connection role, `AccountLinker`, `IdentityChanged` |
| `internal/bridge/connectors/github/access.go` | `SyncAccess`, `SyncAccessScope`, policy mapping, redelivery poll |
| `internal/bridge/connectors/github/crawl.go` | `CrawlAll`, `CrawlChanges`, `CrawlScope`, records |
| `internal/bridge/connectors/github/webhooks.go` | `VerifyEvent`, `HandleEvent` |
| `internal/bridge/connectors/github/prune.go` | `Prune` |
| `internal/bridge/webhook_secret.go` (create), `admin.go` (modify) | Optional `WebhookSecretSetting` hook |
| `internal/bridge/connectors/github/testdata/*.json` | Hand-written fixtures |
| `internal/bridge/connectors/github/{harness,conformance}_test.go` | Harness on `FakeAPI`, `RunConformance` |
| `cmd/pear/components.go` (modify) | Register `github` under `bridge_connector` |

---

### Task 1: The GitHub `API`, App authentication and the HTTP client

**Files:** Create `internal/bridge/connectors/github/api.go`, `auth.go`, `http.go`, `classify.go`, tests alongside, `testdata/*.json`.

**Interfaces:**
- Consumes: phase 3 `source.Requester`, `source.Rule`, `source.DefaultRules`, `source.Backoff`, `source.DoJSON`, `source.Page`, `source.Pages`, `source.Budget`, `source.ErrorMapper`; `bridge.LimitPolicy`; phase 1 `KitCredentials.Get/Set`.
- Produces:

```go
type API interface {
    App(ctx context.Context) (App, error)                                         // GET /app (JWT)
    Installation(ctx context.Context) (Installation, error)                       // GET /app/installations/{id} (JWT)
    Repos(ctx context.Context, page string) (source.Page[Repo], error)            // GET /installation/repositories
    RepoByID(ctx context.Context, id int64) (Repo, error)                         // GET /repositories/{id}; ErrNotFound
    Collaborators(ctx context.Context, repo Repo, page string) (source.Page[Collaborator], error) // GET /repos/{o}/{r}/collaborators?affiliation=all
    OrgMembers(ctx context.Context, page string) (source.Page[User], error)        // GET /orgs/{org}/members?role=all
    TeamRepos(ctx context.Context, teamSlug, page string) (source.Page[Repo], error) // GET /orgs/{org}/teams/{slug}/repos
    Issues(ctx context.Context, repo Repo, since time.Time, page string) (source.Page[Issue], error)        // ?state=all&sort=updated&direction=asc&since=
    IssueComments(ctx context.Context, repo Repo, since time.Time, page string) (source.Page[Comment], error) // /issues/comments?sort=updated&direction=asc&since=
    ReviewComments(ctx context.Context, repo Repo, since time.Time, page string) (source.Page[Comment], error) // /pulls/comments?sort=updated&direction=asc&since=
    Reviews(ctx context.Context, repo Repo, number int, page string) (source.Page[Review], error)          // /pulls/{n}/reviews
    Pull(ctx context.Context, repo Repo, number int) (Pull, error)                // /pulls/{n}
    Issue(ctx context.Context, repo Repo, number int) (Issue, error)              // ErrMoved (301), ErrGone (410), ErrNotFound
    Discussions(ctx context.Context, repo Repo, after string) (source.Page[Discussion], error) // GraphQL, ordered UPDATED_AT DESC, comments inline (first 100)
    SAMLIdentities(ctx context.Context, after string) (source.Page[SAMLIdentity], bool, error) // GraphQL; bool false = org has no SAML provider
    VerifiedDomainEmails(ctx context.Context, login string) ([]string, error)     // GraphQL user.organizationVerifiedDomainEmails(login: org)
    HookConfig(ctx context.Context) (HookConfig, error)                           // GET /app/hook/config (JWT)
    HookDeliveries(ctx context.Context, cursor string) (source.Page[Delivery], error) // GET /app/hook/deliveries (JWT)
    Redeliver(ctx context.Context, deliveryID int64) error                        // POST /app/hook/deliveries/{id}/attempts (JWT)
}
var ErrNotFound, ErrMoved, ErrGone error
type Repo struct { ID int64; Owner, Name, FullName, Visibility string; Private, Archived bool; HTMLURL string }
type Collaborator struct { User; Permissions map[string]bool; RoleName string }
type User struct { ID int64; Login, Type string; SiteAdmin bool }
type Issue struct { ID int64; Number int; Title, Body, State, StateReason, HTMLURL string; User User; Labels []string; PullRequest *struct{ URL string }; CreatedAt, UpdatedAt time.Time; ClosedAt *time.Time }
type Comment struct { ID int64; Body, HTMLURL string; User User; IssueURL string; PullRequestURL string; InReplyTo int64; CreatedAt, UpdatedAt time.Time }
type Review struct { ID int64; Body, State, HTMLURL string; User User; SubmittedAt time.Time }
type Pull struct { Number int; Merged bool; MergedAt *time.Time; Draft bool; Head, Base string }
type Discussion struct { ID int64; Number int; Title, Body, URL string; Author User; CreatedAt, UpdatedAt time.Time; Comments []Comment }
type SAMLIdentity struct { NameID string; UserID int64; Login string }
type App struct { ID int64; Slug string }
type Installation struct { ID, AccountID int64; AccountLogin, AccountType, RepositorySelection string; Permissions map[string]string; Events []string; SuspendedAt *time.Time }
type HookConfig struct { URL, ContentType, InsecureSSL string }
type Delivery struct { ID int64; GUID, Status, Event string; StatusCode int; Redelivery bool; DeliveredAt time.Time }

type Credentials struct {
    AppID, InstallationID int64; Org string; PrivateKeyPEM string // from settings secrets
    Token string; TokenExpires time.Time                         // cached installation token
}
func NewHTTPAPI(k TokenSource, base, graphql string, client *http.Client, budget source.Budget, errs source.ErrorMapper) API
type TokenSource interface { AppJWT(now time.Time) (string, error); InstallationToken(ctx context.Context) (string, error) }
func NewTokenSource(k *bridge.Kit, mint func(ctx context.Context, jwt string, installationID int64) (token string, expires time.Time, err error), now func() time.Time) TokenSource
func SignAppJWT(key *rsa.PrivateKey, appID int64, now time.Time) (string, error)
func Rules() []source.Rule
func LimitPolicies() []bridge.LimitPolicy
```

Behaviour:
- `SignAppJWT`: RS256 over `{"iat": now−60s, "exp": now+9m, "iss": appID}` (GitHub caps `exp` at 10 minutes; 60 s back-dating for clock drift). Pure stdlib.
- `InstallationToken`: `Credentials().Get`; a token valid for more than 5 more minutes is used; otherwise mint (`POST /app/installations/{id}/access_tokens` with the JWT) and `Credentials().Set` the new token and expiry. `Set` re-reads under the row lock (phase 1): if another job stored a token that expires later, keep it and use it (never overwrite a newer token). In a read-only stream kit there is no GitHub stream, so `Set` is always allowed here.
- Paging follows the `Link` header `rel="next"` URL; the token handed to `source.Pages` is that URL (all state in the token).
- Every REST call sends `Accept: application/vnd.github+json`, `X-GitHub-Api-Version: 2022-11-28`, `Authorization: Bearer <installation token>` (JWT for `/app/...`). GraphQL is `POST /graphql` with the installation token; a GraphQL response with `errors` and no `data` is `Fail` (rule `graphql-error`), with `type: RATE_LIMITED` it is `RateLimited`.
- Classifier (`Rules()` before `DefaultRules()`): 403 or 429 with `X-RateLimit-Remaining: 0` → `RateLimited` (reset from `X-RateLimit-Reset`, unix); 403/429 whose body mentions "secondary rate limit" or with `Retry-After` → `RateLimited`; 401 → `ConfigFailure` (`bad-credentials`); 403 "Resource not accessible by integration" → `Fail` (`not-accessible`, a scope-level failure the connector inspects; not a connection-level config failure); 404 → `Fail` (`not-found`) mapped to `ErrNotFound`; 301 on an issue → `ErrMoved`; 410 → `ErrGone`; 422 → `Fail`.
- `LimitPolicies`: `github-rest` (default prefix `/`, 5000/h shaped as 1.3/s burst 50, corrected from `X-RateLimit-Remaining`/`X-RateLimit-Reset`); `github-graphql` (prefix `/graphql`, method `POST`, 5000 points/h modelled as 1 request/s burst 10, corrected from the same headers on GraphQL responses); `github-app` (prefix `/app`, 1/s).

Fixtures (documented shapes): `app.json`, `installation.json` (selected and all), `access_token.json`, `installation_repositories_p1.json`/`_p2.json` (private, internal, public, archived) with `Link` headers in a sidecar `.headers` file, `collaborators.json` (admin, write, read via team, outside collaborator), `org_members.json`, `issues.json` (issue, pull request, closed with `state_reason`), `issue_comments.json`, `pulls_comments.json`, `reviews.json`, `pull.json`, `graphql_saml.json`, `graphql_saml_none.json` (`samlIdentityProvider: null`), `graphql_verified_emails.json`, `graphql_discussions.json`, `hook_config.json`, `hook_deliveries.json`, `error_rate_limited.json`, `error_secondary.json`, `error_not_accessible.json`, `error_bad_credentials.json`, `issue_moved` (301 with `Location`), `issue_gone` (410).

- [ ] **Step 1: Write failing tests:** `TestSignAppJWT` (verifies with the public key; `iss`, `iat` = now−60, `exp` = now+9 min); `TestInstallationTokenCachedUntilFiveMinutesLeft` (two calls → one mint; at expiry−4 min → second mint); `TestTokenRefreshKeepsNewer` (a concurrent `Set` of a later token wins); `TestReposPagesFollowLinkHeader`; `TestCollaboratorsAffiliationAll` (query has `affiliation=all`); `TestRateLimitRemainingZeroPauses`; `TestSecondaryRateLimitRetryAfter`; `TestNotAccessibleIsScopeFailure` (not `ConfigFailure`); `TestBadCredentialsIsConfig`; `TestIssueMovedAndGone`; `TestGraphQLErrorsFail`; `TestSAMLAbsentReportsFalse`; `TestTruncatedBodyRetried`; `TestGraphQLUsesSeparatePolicy` (a `/graphql` pause does not delay REST).
- [ ] **Step 2:** `go test ./internal/bridge/connectors/github/`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `github: app authentication and API client`.

### Task 2: `FakeAPI`, an in-memory organization

**Files:** Create `internal/bridge/connectors/github/fake.go`, `fake_test.go`, `contract_test.go`.

**Interfaces:**
- Produces:

```go
type FakeAPI struct{ /* mutex-guarded org */ }
func NewFakeAPI(org string) *FakeAPI
var _ API = (*FakeAPI)(nil)
func (f *FakeAPI) AddUser(u User, samlNameID string)             // samlNameID "" = no SAML identity
func (f *FakeAPI) SetOrgMember(userID int64, member bool)
func (f *FakeAPI) AddRepo(r Repo, collaborators ...Collaborator)
func (f *FakeAPI) SetRepo(id int64, mutate func(*Repo))
func (f *FakeAPI) SetCollaborators(repo int64, cs ...Collaborator)
func (f *FakeAPI) RemoveFromInstallation(repo int64)
func (f *FakeAPI) DeleteRepo(repo int64)
func (f *FakeAPI) PutIssue(repo int64, i Issue) Issue           // bumps UpdatedAt on the fake clock
func (f *FakeAPI) DeleteIssue(id int64)
func (f *FakeAPI) TransferIssue(id int64, toRepo int64)
func (f *FakeAPI) PutComment(repo int64, issueNumber int, c Comment) Comment
func (f *FakeAPI) DeleteComment(id int64)
func (f *FakeAPI) SetSAML(enabled bool)
func (f *FakeAPI) Fail(path string, status int)                  // path prefix; 0 clears
func (f *FakeAPI) EmptyListing(repo int64, on bool)
func (f *FakeAPI) Webhooks(on bool); func (f *FakeAPI) Pending() []Webhook; func (f *FakeAPI) FailDeliveries(on bool)
type Webhook struct { Event, GUID string; Body []byte } // signed by the harness with the connection's secret
```

Behaviour:
- `since` filters on `UpdatedAt` (inclusive), `sort=updated&direction=asc`; Link-style page tokens; 301/410/404 for moved, deleted and unknown issues; `/installation/repositories` returns only installed repositories; a repository removed from the installation answers 404 to the installation token.
- With `Webhooks(true)`, each mutation appends the payload GitHub sends (`issues`, `issue_comment`, `pull_request`, `repository` with `privatized`/`publicized`/`archived`/`renamed`, `member`, `membership`, `organization` with `member_removed`, `installation_repositories`), with full objects. `repository.deleted` is **never** produced (Apps do not receive it), nor anything for a base-permission change. With `FailDeliveries(true)`, produced webhooks are recorded as failed deliveries (listed by `HookDeliveries`) instead of pending; `Redeliver` moves one to pending.
- **Contract test:** one scenario table run against `NewHTTPAPI` on the fixture server and against a seeded `FakeAPI`; parsed results and error sentinels must be equal.

- [ ] **Step 1: Write failing tests:** `TestFakeSinceInclusive`; `TestFakeTransferKeepsID`; `TestFakeNoRepositoryDeletedWebhook`; `TestFakeFailedDeliveryRedelivers`; `TestContractFakeMatchesHTTP`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `github: an in-memory fake organization`.

### Task 3: Connector shell: settings, install steps, `Validate`, credential identity

**Files:** Create `internal/bridge/connectors/github/connector.go`, `connector_test.go`; create `internal/bridge/webhook_secret.go` (+ test); modify `internal/bridge/admin.go` (phase 4 Task 1).

**Interfaces:**
- Consumes: phase 1 `Connector`, `Factory`, `KitState.ClearCheckpoints`, `ErrCursorExpired`, `ConfigError`, `CredentialsError`; phase 3 `SettingsSchema`, `RateLimited`, `PushCadence`, `Host.SetWebhookSecret`; phase 4 `Installer`, `Host.InstallConnection/UpdateConnection`.
- Produces:

```go
const Source = "github"
const RepoType syntax.NSID = "network.habitat.bridge.github.repo"
type Options struct { NewAPI func(k *bridge.Kit) API; Now func() time.Time }
func New(o Options) bridge.Factory
type Settings struct {
    Org string `json:"org"`; AppID int64 `json:"appId"`; InstallationID int64 `json:"installationId"`
    ClientID string `json:"clientId,omitempty"`        // for account linking
    Discussions bool `json:"discussions"`               // default false
    SAMLEmails bool `json:"samlEmails"`                 // default true: use SAML nameIds that are emails
    VerifiedDomainEmails bool `json:"verifiedDomainEmails"` // default false (unverified capability)
}
// Secrets (writeOnly): privateKey (PEM), webhookSecret, clientSecret (optional).
func (c *Connector) Validate(ctx context.Context, k *bridge.Kit) []bridge.Check
func (c *Connector) InstallSteps(conn bridge.Connection, callbackURL string) []bridge.InstallStep
func (c *Connector) WebhookSecretSetting() string // "webhookSecret"

// package bridge
// Optional: the connector names a secret setting the host copies into the
// connection's webhook secret on install and update.
type WebhookSecretSetting interface { WebhookSecretSetting() string }
```

Behaviour:
- `InstallConnection`/`UpdateConnection` (phase 4) call `SetWebhookSecret` with the named secret when the connector implements `WebhookSecretSetting` and the secret is present; the value stays in the encrypted credentials too.
- Install steps: (1) "Create the GitHub App" — `Copy` is the App manifest (name, `hook_attributes.url = callbackURL`, `hook_attributes.active = true`, `default_permissions` metadata/issues/pull_requests/discussions/members read, `default_events` issues, issue_comment, pull_request, pull_request_review, pull_request_review_comment, discussion, discussion_comment, repository, member, membership, team, organization, installation_repositories, `public: false`, `callback_urls` = pear's phase 2 link callback); `Link` `https://github.com/organizations/<org>/settings/apps/new`. (2) "Generate a private key; paste it with the App id" (`Fields: privateKey, appId`). (3) "Set a webhook secret in the App and paste the same value" (`Fields: webhookSecret`). (4) "Install the App on the organization — all repositories, or the ones to mirror; paste the installation id" (`Fields: installationId, org`). (5) optional "For account linking, paste the App's client id and secret" (`Fields: clientId, clientSecret`).
- `Validate` checks (read-only, each with a remedy): `app-key` (`App` with the JWT succeeds); `installation` (`Installation` succeeds, `AccountLogin == Org`, not suspended); `permissions` (installation `Permissions` include `metadata`, `issues`, `pull_requests`, `members` at `read` or above; `discussions` when enabled); `events` (installation `Events` include the manifest's list); `webhook` (`HookConfig.URL` equals the callback URL and content type is `json`); `collaborators` (if any private repository is installed, one `Collaborators` call succeeds — the assessments leave open whether Metadata read is enough; on 403 the remedy names the permission to add); `identity` (passes; detail says whether SAML identities are readable and that, without them, members must link their GitHub accounts); `access-mode` (`declared` fails); `selection` (passes; detail says when `RepositorySelection == "selected"`: only the chosen repositories are mirrored).
- **Obligation 10:** every pass first compares `(AppID, InstallationID, AccountID)` with `k.State` `identity`; on a change, `ClearCheckpoints("crawl")`, `ClearCheckpoints("full")`, store the new identity, and `CrawlChanges` returns `ErrCursorExpired`. A different organization (`AccountLogin`) on an existing connection is a `ConfigError`.
- `installation.suspended_at` set, or 401 on minting, → `CredentialsError` (the host suspends).

- [ ] **Step 1: Write failing tests:** `TestValidateAllPass`; `TestValidateWrongOrg`; `TestValidateMissingMembersPermission`; `TestValidateWebhookURLMismatch`; `TestValidateCollaboratorsForbidden` (remedy names the permission); `TestValidateRejectsDeclared`; `TestInstallStepsManifest` (manifest JSON has the callback URL, no `contents` permission); `TestWebhookSecretCopiedOnInstall` (bridge: after `InstallConnection`, `Host.WebhookSecret` equals the setting); `TestIdentityChangeResetsCursors`; `TestSuspendedInstallationIsCredentialsError`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `github: connector settings, install steps and checks`.

### Task 4: Identity: members, SAML and domain emails, account links, the connection role

**Files:** Create `internal/bridge/connectors/github/identity.go`, `identity_test.go`.

**Interfaces:**
- Consumes: phase 1 `KitIdentity.Resolve/Watch/Unwatch`, `KitRoles`, `KitState`; phase 2 `ResolveAny`, `AccountLinker`, `LinkEnv`, `LinkedAccount`, `IdentityWatcher`.
- Produces:

```go
type person struct { ID int64; Login string; Emails []string; OrgMember bool } // k.State "user/<id>"
func accountPrincipal(userID int64) bridge.Principal // {account, "github", strconv(id)}: GitHub user ids are global
func (c *Connector) people(ctx context.Context, k *bridge.Kit, api API) (map[int64]person, error)
func (c *Connector) principals(p person) []bridge.Principal // account first, then each email
func (c *Connector) resolve(ctx context.Context, k *bridge.Kit, p person, tag string) (bridge.Member, bool, error)
func (c *Connector) syncConnectionRole(ctx context.Context, k *bridge.Kit, people map[int64]person) error
func (c *Connector) IdentityChanged(ctx context.Context, k *bridge.Kit, ch bridge.IdentityChange) error
func (c *Connector) LinkOAuth(ctx context.Context, env bridge.LinkEnv) (*oauth2.Config, error)
func (c *Connector) Whoami(ctx context.Context, env bridge.LinkEnv, client *http.Client) (bridge.LinkedAccount, error)
```

Behaviour (assessments, "Identity is the hard part"):
- `people`: org members (all pages; **empty or failed listing is an outage**: error, no change), plus collaborators met during access sync. Emails, in order of trust: SAML `nameId` when `SAMLEmails` is on, the org has a SAML provider, and the value parses as an email (`emaildomain.ParseEmail`); verified-domain emails when `VerifiedDomainEmails` is on (one GraphQL call per person, cached in `k.State` for 24 h). The public profile email is **never** used (not proof of anything).
- `resolve`: `ResolveAny(account, emails...)`; unresolved → `Watch` every principal with `tag` (**obligation 2**). The account principal is always watched, so a later account link grants without a sync (phase 2).
- `syncConnectionRole`: role `members` for resolved org members only. **Narrow first (obligation 3):** all `Unassign` before any `Assign`; under `k.Partial()` removals only (obligation 6).
- `IdentityChanged`: tag `role` → re-evaluate role assignment for that person; tag `repo/<id>` → `SyncAccessScope(ctx, k, id)`.
- `AccountLinker`: GitHub App user-to-server OAuth with the App's `clientId`/`clientSecret` (`https://github.com/login/oauth/authorize`, `https://github.com/login/oauth/access_token`); no scopes needed. `Whoami`: `GET https://api.github.com/user` → `ExternalID = strconv(id)`. Missing client id or secret → `bridge.ErrLinkingNotSupported`.

- [ ] **Step 1: Write failing tests** (`FakeAPI`, `bridgetest.Env`):
  - `TestOutsideCollaboratorNotInRole`.
  - `TestSAMLEmailResolves`; `TestSAMLNameIDNotEmailIgnored`; `TestNoSAMLNeedsAccountLink` (SAML off: collaborator unresolved, account principal watched; after phase 2 `LinkStore.Put` of an `oauth` link and the identity job, the role is assigned).
  - `TestPublicProfileEmailNeverUsed` (user with a public email matching a member, no SAML, no link → nothing).
  - `TestRoleNarrowsFirst`; `TestEmptyMemberListIsOutage`.
  - `TestWhoami` (hand-written `user.json` fixture through `httptest`); `TestLinkWithoutClientUnsupported`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `github: identities, the members role and account linking`.

### Task 5: Access sync: repositories to policies, and the redelivery poll

**Files:** Create `internal/bridge/connectors/github/access.go`, `access_test.go`.

**Interfaces:**
- Consumes: Task 4; phase 1 `KitSpaces`, `KitMembers`, `k.Partial`; phase 2 `PublicRead` maintenance; phase 3 kind change, `k.Unreachable`, `TargetedAccessSyncer`.
- Produces:

```go
func (c *Connector) SyncAccess(ctx context.Context, k *bridge.Kit) error
func (c *Connector) SyncAccessScope(ctx context.Context, k *bridge.Kit, repoID string) error
func (c *Connector) policyFor(k *bridge.Kit, r Repo, collaboratorsOK bool) (spaces.Policy, error)
func (c *Connector) ensureScope(ctx context.Context, k *bridge.Kit, api API, r Repo, people map[int64]person) (habitat_syntax.SpaceURI, error)
func (c *Connector) redeliverFailed(ctx context.Context, k *bridge.Kit, api API) error
```

Behaviour — mapping (assessments, GitHub table), `accessMode: mirror`:

| Repository | Policy |
| --- | --- |
| Private | `memberspace`: `collaborators?affiliation=all` (includes team access, base permission and owners), resolved |
| Internal | `org.atgrp.policy` granting `read` to the connection role (organization members; narrower than the enterprise, and therefore safe) |
| Public | `org.atgrp.policy` granting the connection role; `publicRead: true` **only** when `mirrorPublic` is on (obligation 7) |
| Archived | as its visibility; still visited by access sync and prune, left out of incremental crawls |
| Collaborators unreadable (403, error) | nobody (obligation 2) |
| `accessMode: org` | every repository: connection role |
| `accessMode: admins` | nobody |

- `SyncAccess`: identity check (Task 3); `people`; `syncConnectionRole`; list installed repositories (all pages; **an error or an empty listing while spaces exist is an outage**: return an error, change nothing; obligation 9); `RepositorySelection == "selected"` → `k.Unreachable("installation", org, "the App is installed on selected repositories only")`. For each repository, `ensureScope`. For each existing space whose repository is absent from the complete listing → nobody now (obligation 5); deletion is Prune's. Then `redeliverFailed`.
- `ensureScope` (**obligation 1**): creates the space with its final policy before any content; on change applies **removals before additions** (obligation 3); a visibility change public/internal ↔ private is a kind change through phase 3 `SetPolicy` (old grants revoked first), then grants. Unresolved collaborators are watched with tag `repo/<id>`.
- **Partial runs never widen (obligation 6):** with `k.Partial()` only removals and nobody-transitions.
- `SyncAccessScope(repoID)`: `RepoByID` (404 → nobody now) and the same `ensureScope`; never treats other repositories as missing.
- `redeliverFailed`: page `HookDeliveries` newest first back to `k.State` `hooks/checked` (minus 1 h overlap); for each delivery with `Status != "OK"` and `!Redelivery`, `Redeliver` once (record the id in `k.State` `hooks/redelivered/<id>` for 3 days so it is not asked twice). Failures here are logged and do not fail the access sync. The inbox dedupes redeliveries by `X-GitHub-Delivery`.

- [ ] **Step 1: Write failing tests:** `TestPrivateRepoCollaborators` (ana collaborator reads; bo org member does not); `TestInternalRepoOrgMembers` (bo reads; outside collaborator who is a group member does not); `TestPublicRepoNotPublicByDefault` and `TestPublicRepoMirrorPublic` (`PublicRead` true only with the setting); `TestPublicToPrivateNarrowsFirst` (bo never reads at a committed point; reader probe after each kit transaction); `TestCollaboratorsForbiddenMeansNobody`; `TestRepoLeftInstallationRevokedNotDeleted`; `TestEmptyInstallationListingIsOutage`; `TestSelectedInstallReportsCoverage`; `TestPartialAccessOnlyRemoves`; `TestSyncAccessScopeOneRepo`; `TestRedeliversFailedOnce` (two failed deliveries → two `Redeliver` calls; next run → none).
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `github: mirror repository permissions`.

### Task 6: Content: issues, pull requests, comments, reviews and discussions

**Files:** Create `internal/bridge/connectors/github/crawl.go`, `crawl_test.go`.

**Interfaces:**
- Consumes: Task 5 `ensureScope`; phase 1 `KitRecords.PutDocument/PutMessage/Delete`, `KitItems`, `KitState` checkpoints, `k.SliceDone`, `k.Fail`, `k.Retries`; phase 3 `source.Window`, `source.RunWindow`, `source.StopAt`, `TargetedCrawler`; phase 4 `KeepSpace`, `CountInSpace`.
- Produces:

```go
func (c *Connector) CrawlAll(ctx context.Context, k *bridge.Kit) error
func (c *Connector) CrawlChanges(ctx context.Context, k *bridge.Kit) error
func (c *Connector) CrawlScope(ctx context.Context, k *bridge.Kit, repoID string) error
func (c *Connector) crawlRepo(ctx context.Context, k *bridge.Kit, api API, r Repo, since time.Time) (newest time.Time, err error)
const rewind = 3 * time.Hour
```

Behaviour:
- **Records.** Issue or pull request → `bridge.document` (`title` "`#<n> <title>`", `text` = markdown header with state, `state_reason`, labels, author login, for pull requests draft/merged from `Pull`, then the body; `url` html URL; `createdAt`, `updatedAt`). Issue comment, review (non-empty body or state other than `COMMENTED`), review comment → `bridge.message` with `thread` = `issue/<id>`, `replyTo` = the issue's document key (a review comment with `in_reply_to_id` replies to that comment's message key). Discussion → document, its comments → messages (only when `Discussions` is on). `origin.author` = GitHub login and numeric id, DID only when the author resolves to a member.
- **Obligation 1:** each repository's space comes from `ensureScope` before its first record.
- `crawlRepo(since)`: issues with `since` (ascending by update; issues and pull requests together); for each pull request updated in the window, `Pull` and all `Reviews` (no `since` exists); issue comments and review comments with `since`; discussions newest first, stopping with `source.StopAt(since, 0)`. A comment whose issue is not yet written is written anyway (the message carries the thread id).
- **Full crawl** (`CrawlAll`): every installed repository, archived included, `crawlRepo(since = zero)`; checkpoint per repository `cp/full/<id>` = `updated_at` of the last item written (resume with that `since`; items are re-put idempotently). Before a repository, set `cp/crawl/<id>` to the run's start time if absent. **Obligation 9:** a repository whose listing fails (`not-accessible`, repeated errors), or whose issue listing is empty while `CountInSpace > 0`, is skipped with `KeepSpace` and `k.Unreachable("repository", fullName, reason)`. Yields on `k.SliceDone()` between pages.
- **Incremental** (`CrawlChanges`): retry `k.Retries()`; for each non-archived installed repository with a cursor, `crawlRepo(since = cursor − 3 h)` (assessments: recently updated items are otherwise dropped); save the cursor (the newest `updated_at` seen, never later than the run's start) only after the repository's writes. A repository without a cursor is left to the full crawl (`ErrCursorExpired` if none has one).
- Deletions are not visible here; they come from webhooks (Task 7) and prune (Task 8).
- Item failures (`k.Fail`) never hold back the cursor.

- [ ] **Step 1: Write failing tests:** `TestIssueAndPullAsDocuments` (pull request text contains merged state); `TestCommentsThreadToIssue`; `TestReviewCommentReplyChain`; `TestDiscussionsOnlyWhenEnabled`; `TestIncrementalRewindsThreeHours` (an issue updated 2 h before the cursor is re-read); `TestIncrementalSkipsArchived`; `TestFullCrawlResumes` (cut after one page; resumed equals uninterrupted); `TestEmptyIssueListingIsOutage` (`EmptyListing` → `KeepSpace`, no sweep deletion); `TestNoRecordBeforePolicy`; `TestTransferredIssueMoves` (transfer within the org → deleted from A before written in B; obligation 4); `TestAuthorDIDOnlyWhenMember`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `github: crawl issues, pull requests and comments`.

### Task 7: Webhooks

**Files:** Create `internal/bridge/connectors/github/webhooks.go`, `webhooks_test.go`, `testdata/webhooks/*.json`.

**Interfaces:**
- Consumes: phase 3 `EventReceiver`, `EventReceipt`, `Challenge`, `ErrBadSignature`, `StoredEvent`, `k.Request`; Tasks 5–6.
- Produces:

```go
func (c *Connector) VerifyEvent(r *http.Request, body []byte, secret []byte) (bridge.EventReceipt, error)
func (c *Connector) HandleEvent(ctx context.Context, k *bridge.Kit, e bridge.StoredEvent) error
```

Behaviour:
- `VerifyEvent` (no kit, no database): `X-Hub-Signature-256` must be `sha256=` + hex HMAC-SHA256 of the raw body with `secret`, compared with `hmac.Equal`; missing or wrong → `ErrBadSignature`. `X-GitHub-Event: ping` → `Challenge{Status: 200}` with nothing stored. Otherwise one `Event{DedupeKey: X-GitHub-Delivery, Kind: event[+"."+action], Scope: repository id if any, Payload: body}`. An event for another installation id (`installation.id` in the body) → `ErrBadSignature` (no hint to the caller).
- `HandleEvent` (under lock and fence; idempotent; out of order is allowed):

| Event | Action |
| --- | --- |
| `issues.*` (not deleted/transferred), `pull_request.*` | If the repository's space exists, re-put the document from the payload's full object when its `updated_at` is not older than the stored one; else `k.Request(PassAccess, repo)` and `k.Request(PassCrawl, repo)` (never create a space from an event without the access mapping; obligation 1). |
| `issues.deleted` | Delete the document and every message with `thread == issue/<id>`. |
| `issues.transferred` | Delete here; `k.Request(PassCrawl, newRepo)` when the new repository is installed. |
| `issue_comment.*`, `pull_request_review.*`, `pull_request_review_comment.*`, `discussion*` | Put or delete the message (deleted actions delete). |
| `repository.privatized/publicized/archived/unarchived/renamed/transferred/created`, `member.*`, `installation_repositories.*` | `k.Request(PassAccess, repo)`: permission events re-read the scope (removals first in `SyncAccessScope`). |
| `membership.*`, `team.*` | `TeamRepos(team)` then `k.Request(PassAccess, repo)` for each; on failure `k.Request(PassAccess, "")` (whole pass). |
| `organization.member_removed`, `organization.member_added` | `k.Request(PassAccess, "")`. |
| `installation.deleted`, `installation.suspend` | `bridge.ConfigError{Reason: "app uninstalled or suspended"}` (the host suspends). |

- [ ] **Step 1: Write failing tests:** `TestVerifySignature` (good → one event; flipped byte → `ErrBadSignature`; missing header → `ErrBadSignature`); `TestPingIsChallenge`; `TestOtherInstallationRejected`; `TestIssueEditedUpdatesDocument`; `TestStaleIssueEventIgnored`; `TestIssueDeletedRemovesThread`; `TestEventForUnknownRepoRequestsAccessFirst` (no space created by `HandleEvent`; access targeted job precedes crawl); `TestMemberRemovedRevokesViaTargetedAccess` (after the targeted job bo cannot read; `access_synced_at` unchanged); `TestInstallationDeletedSuspends`. Payload fixtures follow GitHub's webhook docs.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `github: webhooks`.

### Task 8: Prune

**Files:** Create `internal/bridge/connectors/github/prune.go`, `prune_test.go`.

**Interfaces:**
- Produces: `func (c *Connector) Prune(ctx context.Context, k *bridge.Kit) error`.

Behaviour (assessments: "No id-only listing. Re-list at 100 per page and compare ids"; weekly):
1. Repositories: complete installed listing (error or empty while spaces exist → outage, return error). An existing space whose repository is absent → `RepoByID`: 404 → delete the space (Apps never receive `repository.deleted`); exists but not installed → delete only if the same was seen at the previous prune (`k.State` `prune/absent/<id>`; "delete when sure").
2. Items, per installed repository: list every issue (`state=all`, ids only kept), every issue comment, review comment and (when enabled) discussion; **only if every listing for that repository completed and none was empty while it had items**, for each recorded item of that space not listed: issues → `Issue(number)`: `ErrMoved` or `ErrGone` → delete; `ErrNotFound` → delete; any other error → keep. Comments not listed → delete. A repository whose listing fails is skipped (obligation 9).
3. Under `k.Partial()` nothing is deleted.

- [ ] **Step 1: Write failing tests:** `TestPruneDeletesDeletedRepo`; `TestPruneUninstalledRepoTwice`; `TestPruneDeletedIssueAndComments`; `TestPruneTransferredIssue`; `TestPruneSkipsFailingRepo`; `TestPruneEmptyListingIsOutage`; `TestPrunePartialDeletesNothing`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `github: prune`.

### Task 9: Conformance against the fake organization

**Files:** Create `internal/bridge/connectors/github/harness_test.go`, `conformance_test.go`.

**Interfaces:**
- Consumes: `bridgetest.Harness`, `PushHarness`, `ScopeListingBreaker`, `RunConformance`.
- Produces: `func TestGitHubConforms(t *testing.T)`, and `TestGitHubConformsWithAccountLinks` (SAML off; the harness writes phase 2 `oauth` links for every created user instead).

Harness mapping: `AddScope(id, orgWide, emails...)` → an internal repository when `orgWide`, otherwise a private repository whose collaborators are the emails' users; a GitHub user is created on first mention as an org member with a SAML `nameId` equal to the email; the org is seeded with `ana@` and `bo@` only. `SetScopeMembers` → `SetCollaborators`; `BreakScopePermissions` → `Fail(".../collaborators", 500)`; `RemoveScope` → `DeleteRepo`; `AddItem` → `PutIssue`; `BreakItem` → `Fail` on that issue's comments; `MoveItem` → `TransferIssue`; `CutRunsShort`; `BreakScopeListing` → `Fail(".../issues", 500)`; push surface → `Webhooks(true)`, pending webhooks signed with the connection's secret and posted to pear's events endpoint.

- [ ] **Step 1:** Write the harness; run both tests with `HABITAT_TEST_PGURL`. Expected: every phase 1–4 subtest PASS (including `UnreadableScopeIsSkipped`, `DroppedEventsConverge`, and phase 2's `LinkGrantsWithoutSync` in the account-link variant).
- [ ] **Step 2:** Fix the connector (never the suite) until both pass.
- [ ] **Step 3:** Commit `github: passes the bridge conformance suite`.

### Task 10: Register the connector behind the flag

**Files:** Modify `cmd/pear/components.go`; test `cmd/pear/pear_test.go`.

Behaviour: `bridge_connector` (phase 4) accepts `github`; registers `github.New(github.Options{NewAPI: httpAPIOver(outboundClient, "https://api.github.com/", "https://api.github.com/graphql")})`. Absent → `createConnection` for `github` answers `ErrUnknownSource`.

- [ ] **Step 1: Write failing test** `TestBridgeConnectorFlagRegistersGitHub`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test ./internal/... ./cmd/pear/` (Docker-only tests excluded). Expected: PASS.
- [ ] **Step 5:** Commit `pear: register the GitHub bridge behind a flag`.

---

## Verified only against fixtures

All GitHub wire behaviour here is verified against hand-written fixtures and the fake, never against GitHub: JWT acceptance, token minting and expiry, Link-header paging, `since` semantics, error statuses and bodies (including secondary rate limits and "Resource not accessible by integration"), GraphQL shapes, webhook payloads and signature format, hook delivery listing and redelivery. Before enabling the flag for a real customer, verify against a real organization:

1. Whether `GET /repos/{o}/{r}/collaborators?affiliation=all` works with an installation token holding only Metadata read *(unverified; the docs also say the caller needs push access)*.
2. SAML `externalIdentities` readable with an installation token that has organization Members read (Enterprise Cloud); how often `nameId` is not an email.
3. Whether an installation token can read `organizationVerifiedDomainEmails` *(unverified)*; the setting stays off by default until then.
4. Apps are never sent `repository.deleted`; a base-permission change emits nothing; which of `member`, `membership`, `team`, `organization` an App receives with Members read.
5. `/app/hook/deliveries` and `/attempts` behaviour with an App JWT, and whether a redelivery keeps the original `X-GitHub-Delivery` GUID (our dedupe assumes it does; if not, a redelivered event is handled twice, which is harmless because handlers are idempotent).
6. `since` on `/issues/comments` and `/pulls/comments` filters on `updated_at`; the 3-hour rewind is enough in practice.
7. 301 for a transferred issue and 410 for a deleted one on `GET /repos/{o}/{r}/issues/{n}` with an installation token.
8. Internal repositories appear in `/installation/repositories` with `visibility: "internal"`.
9. Rate limits for installation tokens (5,000/h, up to 12,500/h on Enterprise Cloud) and GraphQL point costs of our queries.
10. User-to-server OAuth for an App with no requested scopes returns a token that can call `GET /user`.

## Open questions / assumptions

1. **One customer-created App per connection** (like Slack), not one Habitat-wide App. This gives a webhook URL and secret per connection and keeps the customer in control; the cost is a manual install. A Habitat-wide App would need a shared webhook endpoint that routes by installation id.
2. **Webhook secret flows through a settings field** copied into the host's webhook secret (`WebhookSecretSetting`), a small host addition; the alternative is a host-generated secret displayed by `getConnection`.
3. **No Contents permission and no repository markdown** in this phase (the assessments list markdown files; the brief does not).
4. **SAML nameIds are trusted as emails** when they parse as one and the setting is on (default on). The IdP is the organization's own; a wrong nameId maps a GitHub user to the wrong member. Ruling wanted on the default.
5. **Teams are not expanded for audiences** (`affiliation=all` already includes team access); teams are read only to target access syncs after `team`/`membership` events. A `roleMap` from GitHub teams to group roles is not planned.
6. **Internal repositories are mirrored to organization members only**, narrower than the enterprise (assessments).
7. **Access cadence defaults to 60 minutes** to stay inside the hourly REST budget for large organizations; revocation can then take up to 70 minutes without events. Phase 2's `RevocationDelay` shows this to admins.
8. **An uninstalled repository is deleted after two weekly prunes** (up to 14 days with an empty audience).
