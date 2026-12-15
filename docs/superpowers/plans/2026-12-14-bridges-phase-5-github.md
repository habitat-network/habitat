# Bridges phase 5: the GitHub connector — Implementation Plan

Rewritten 2026-12-15 for the simplified design; the first version of this plan is in git history.

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking. Use the repo's `go-tdd` skill for every Go task.

**Goal:** A GitHub organization, through a GitHub App the organization installs, is mirrored into group-owned bridged spaces: one space per repository; issues and pull requests as `bridge.document`, comments and reviews as `bridge.message` (discussions optional). The access lane sets every repository's audience from GitHub's own permission data (organization membership, teams, collaborators); the content lane creates spaces closed and writes records. GitHub webhooks keep both lanes current; polling and a weekly prune converge without them. **The biggest limit: identity is verified email only.** GitHub exposes no verified email for most people. The only trusted sources are the SAML identity `nameId` (organizations with SAML SSO) and organization-verified-domain emails. Everyone else is unmatched and reads nothing until phase 7's account links (sign in to GitHub through Habitat) exist. A Free or Team organization without SSO or a verified domain therefore mirrors no private audience at all in this phase.

**Architecture:** Package `internal/bridge/connectors/github`: a `Connector` over an interface-level client `API` with two implementations, `httpAPI` (standard library through phase 3's `source.Requester`; `crypto/rsa` for the App JWT) and `FakeAPI` (in memory, scriptable). `SyncAccess` (access lane) owns every audience, using `RoleAudience` over connection-owned roles (organization members, organization owners, one role per large team) and `MemberAudience` for explicit collaborator lists; an unreadable repository is `UnknownAudience`. `CrawlAll`/`CrawlChanges`/`Prune` (content lane) create spaces closed and write records. Push is GitHub webhooks through phase 3's events endpoint: `HandleEvent` runs in the access lane and changes audiences or asks for a crawl. No `Subscriber`: the admin configures the webhook.

**Tech Stack:** Go, `net/http`, `net/http/httptest`, `crypto/rsa`, `crypto/hmac`, phase 3 `internal/bridge/source`, River via `internal/jobs`, testify.

**Spec:** `docs/superpowers/specs/2026-12-07-external-bridges-design.md` ("Simplified approach" S1–S8 and "Names shared by the phase plans", "What each connector must do", "Policy guidance for connectors", "Identity: mapping external accounts to members"); `docs/superpowers/specs/2026-12-11-bridge-connector-assessments.md` ("GitHub"). Findings: `docs/superpowers/plans/2026-12-14-bridges-implementation-findings.md`. Builds on phases 0–4.

## Global Constraints

- **No real GitHub organization is available.** All behaviour is built against `type API interface`. `httpAPI` is tested with `httptest` servers replaying hand-written JSON fixtures in `internal/bridge/connectors/github/testdata/` that follow GitHub's documented REST and GraphQL shapes (API version `2022-11-28`). The conformance suite runs against `FakeAPI`. See "Verified only against fixtures".
- **The plan targets a fresh branch from main.** PR #1838 has no GitHub code; every file in this plan is written new. Kit, `source` helpers, limiter and `bridgetest` come from phases 1–3.
- **Lanes (S1).** Access lane: `SyncAccess`, `IdentityChanged`, `HandleEvent`; the only code that calls `k.Spaces().SetAudience`, `k.Roles().Assign/Unassign`. Content lane: `CrawlAll`, `CrawlChanges`, `Prune`; calls `k.Spaces().Create` (closed; queues an access sync) and `k.Records`. A wrong-lane call returns `bridge.ErrWrongLane`; no code here catches it.
- **Passes return `(bridge.Progress, error)`** (S2). A pass that saved its place returns `bridge.More`; a job never inserts itself (findings 60, 294). `k.SliceDone()` is only a time hint.
- **Partial (S7):** a pass is partial after `k.Fail` or `k.MarkPartial`. Partial passes never sweep, never delete in prune, and never widen an audience. An unreadable repository's access is `UnknownAudience`, not `k.Fail` (finding 297).
- **HTTP only through `source.Requester`** with the GitHub classifier and `k.Limiter()` as its `Budget`. No GitHub SDK, no new dependency.
- **Customer-created GitHub App**, one per connection, installed on one organization (one connection per group and source). Repository permissions (read): Metadata, Issues, Pull requests, Discussions (optional); organization permission (read): Members. No Contents permission.
- **Scope = repository**, key = the numeric repository id (string), so a rename or transfer inside the organization is not a delete. Space type `network.habitat.bridge.github.repo`.
- **Item external ids** are GitHub's numeric ids: `issue/<id>` (issues and pull requests), `comment/<id>`, `review/<id>`, `reviewcomment/<id>`, `discussion/<id>`, `dcomment/<id>`. A transferred issue keeps its id, so writing it into the new repository moves it (the kit deletes it from the old space first; obligation 4).
- **Rate budgets are separate pools:** REST core, search and GraphQL (Task 1). GraphQL is used only for SAML identities, verified-domain emails and discussions.
- **Credentials:** the installation token is stored with `k.Credentials().Refresh` only (compare-and-swap, no fence; finding 286). `Set` does not exist.
- **Default cadences:** access 60 min (a collaborators call per private repository is a real share of the 5,000/h REST budget), crawl 15 min, prune 7 days; with healthy webhooks (`PushCadence`): crawl 60 min.
- **Tests run on SQLite and Postgres.** Anything that takes a lock gets a Postgres test (finding 150). Plan-shape tests assert properties, never index names (finding 277).
- **Commands** (no `moon`, no Docker; `.superpowers/sdd/ENV.md`): `pg_ctlcluster 16 main start`; `export HABITAT_TEST_PGURL='postgres://habitat:habitat@localhost:5432/habitat_test?sslmode=disable'`; `go test -count=1 ./internal/bridge/... ./cmd/pear/`; SQLite only: `env -u HABITAT_TEST_PGURL go test -count=1 ./internal/bridge/connectors/github/`; before each commit `golangci-lint fmt <changed dirs>` and `golangci-lint run <changed packages>`, never from the repo root. No migration, no lexicon change.
- **Go rules** (`.claude/rules/go-conventions.md`): wrap errors with `%w`, no panics, table tests, exported names documented.
- No code is copied from Onyx `ee` directories or `external/airbyte`.
- Commit messages: `github: ...`, `bridge: ...`, `pear: ...`.

## Review Focus

1. **A repository made private between two access syncs.** Moving from the org-members role to a collaborator list (or to team roles) must apply removals first; at no committed point may an organization member who is not a collaborator read it. Pinned in Task 5 (`TestPublicToPrivateNarrowsFirst`, reader probe after every kit transaction).
2. **A member removed from the organization.** The `organization.member_removed` event unassigns every connection role at once; the explicit collaborator lists lose them on the access sync the event requests; with no event, the next access sync does both. Pinned in Task 7 (`TestMemberRemovedUnassignsRolesOnEvent`) and Task 5 (`TestRemovedMemberLeavesEverythingOnSync`).
3. **An outside collaborator.** Never in an organization role; read only a repository whose collaborator list names them, and only when they resolve to a group member. Pinned in Task 5 (`TestOutsideCollaboratorNeverInOrgRole`).
4. **Unreadable collaborators or teams.** A 403 or 5xx while reading a private repository's audience is `UnknownAudience`: a new space stays closed, an existing one keeps its audience, the pass is partial. Pinned in Task 5 (`TestUnreadableCollaboratorsIsUnknown`).
5. **A forged or replayed webhook.** A body whose `X-Hub-Signature-256` does not match, or that lacks it, is never stored; a repeated `X-GitHub-Delivery` is handled once. Pinned in Task 7 (`TestVerifySignature`, `TestDuplicateDeliveryHandledOnce`).

---

## File structure

| File | Responsibility |
| --- | --- |
| `internal/bridge/connectors/github/api.go` | `API` interface and GitHub types |
| `internal/bridge/connectors/github/auth.go` | App JWT, installation token minting and caching |
| `internal/bridge/connectors/github/http.go` | `httpAPI`: REST and GraphQL through `source.Requester` |
| `internal/bridge/connectors/github/classify.go` | Classifier rules, `LimitPolicies` |
| `internal/bridge/connectors/github/fake.go` | `FakeAPI`: in-memory organization, scripted changes, signed webhook deliveries |
| `internal/bridge/connectors/github/connector.go` | `Connector`, `New`, settings schema, install steps, `Validate`, credential identity |
| `internal/bridge/connectors/github/identity.go` | People, trusted email fields, principals, connection roles, `IdentityChanged` |
| `internal/bridge/connectors/github/audience.go` | The audience decision table, pure functions |
| `internal/bridge/connectors/github/access.go` | `SyncAccess`, `syncRepo`, `syncRoles`, redelivery poll |
| `internal/bridge/connectors/github/crawl.go` | `CrawlAll`, `CrawlChanges`, records |
| `internal/bridge/connectors/github/webhooks.go` | `VerifyEvent`, `HandleEvent` |
| `internal/bridge/connectors/github/prune.go` | `Prune` |
| `internal/bridge/webhook_secret.go` (create), `admin.go` (modify) | Optional `WebhookSecretSetting` hook |
| `internal/bridge/connectors/github/testdata/` | Hand-written fixtures |
| `internal/bridge/connectors/github/{harness,conformance}_test.go` | Harness on `FakeAPI`, `RunConformance` |
| `cmd/pear/components.go` (modify) | Register `github` under `bridge_connector` |

`source.Window` is not used: GitHub's `since` parameter is the native window and is not bounded above, so slicing by time would filter client-side for nothing. `source.StopAt` is used for newest-first discussions.

---

### Task 1: The GitHub `API`, App authentication, the HTTP client and rate pools

**Files:** Create `api.go`, `auth.go`, `http.go`, `classify.go`, tests alongside, `testdata/*.json`.

**Interfaces:**
- Consumes: phase 3 `source.Requester`, `source.Rule`, `source.DefaultRules`, `source.DoJSON`, `source.Page`, `source.EachPage`, `source.Pages`, `source.Budget`, `source.ErrorMapper`; `bridge.LimitPolicy`; phase 1 `KitCredentials.Get/Refresh`.
- Produces:

```go
type API interface {
    App(ctx context.Context) (App, error)                                    // GET /app (JWT)
    Installation(ctx context.Context) (Installation, error)                  // GET /app/installations/{id} (JWT)
    Org(ctx context.Context) (Org, error)                                    // GET /orgs/{org}: DefaultRepositoryPermission, "" when not returned
    Repos(ctx context.Context, token string) (source.Page[Repo], error)      // GET /installation/repositories
    RepoByID(ctx context.Context, id int64) (Repo, error)                    // GET /repositories/{id}; ErrNotFound
    Collaborators(ctx context.Context, r Repo, token string) (source.Page[Collaborator], error) // ?affiliation=all
    OrgMembers(ctx context.Context, role, token string) (source.Page[User], error)              // role "all" | "admin"
    OutsideCollaborators(ctx context.Context, token string) (source.Page[User], error)          // /orgs/{org}/outside_collaborators
    Teams(ctx context.Context, token string) (source.Page[Team], error)                         // /orgs/{org}/teams
    TeamMembers(ctx context.Context, slug, token string) (source.Page[User], error)
    TeamRepos(ctx context.Context, slug, token string) (source.Page[Repo], error)
    Issues(ctx context.Context, r Repo, since time.Time, token string) (source.Page[Issue], error)          // state=all&sort=updated&direction=asc
    IssueComments(ctx context.Context, r Repo, since time.Time, token string) (source.Page[Comment], error)
    ReviewComments(ctx context.Context, r Repo, since time.Time, token string) (source.Page[Comment], error)
    Reviews(ctx context.Context, r Repo, number int, token string) (source.Page[Review], error)
    Pull(ctx context.Context, r Repo, number int) (Pull, error)
    Issue(ctx context.Context, r Repo, number int) (Issue, error)            // ErrMoved (301), ErrGone (410), ErrNotFound
    Discussions(ctx context.Context, r Repo, after string) (source.Page[Discussion], error) // GraphQL, UPDATED_AT DESC, first 100 comments inline
    SAMLIdentities(ctx context.Context, after string) (source.Page[SAMLIdentity], bool, error) // GraphQL; false = org has no SAML provider
    VerifiedDomainEmails(ctx context.Context, login string) ([]string, error)   // GraphQL user.organizationVerifiedDomainEmails(login: org)
    HookConfig(ctx context.Context) (HookConfig, error)                      // GET /app/hook/config (JWT)
    HookDeliveries(ctx context.Context, token string) (source.Page[Delivery], error) // GET /app/hook/deliveries (JWT)
    Redeliver(ctx context.Context, deliveryID int64) error                   // POST /app/hook/deliveries/{id}/attempts (JWT)
}
var ErrNotFound, ErrMoved, ErrGone error
type Repo struct { ID int64; Owner, Name, FullName, Visibility string; Private, Archived bool; HTMLURL string }
type User struct { ID int64; Login, Type string }
type Collaborator struct { User; Permissions map[string]bool; RoleName string }
type Team struct { ID int64; Slug string; Privacy string }
type Org struct { ID int64; Login, DefaultRepositoryPermission string }
type SAMLIdentity struct { UserID int64; Login, NameID, SCIMUsername string }
type Installation struct { ID, AccountID int64; AccountLogin, RepositorySelection string; Permissions map[string]string; Events []string; SuspendedAt *time.Time }
// Issue, Comment, Review, Pull, Discussion, App, HookConfig, Delivery: as GitHub's documented JSON, trimmed to the fields Tasks 6-7 read.
type Credentials struct {
    AppID, InstallationID int64; Org, PrivateKeyPEM, WebhookSecret string // from the settings secrets
    Token string; TokenExpires time.Time                                  // cached installation token
}
type TokenSource interface { AppJWT(now time.Time) (string, error); InstallationToken(ctx context.Context) (string, error) }
func NewTokenSource(k *bridge.Kit, mint func(ctx context.Context, jwt string, installationID int64) (token string, expires time.Time, err error), now func() time.Time) TokenSource
func SignAppJWT(key *rsa.PrivateKey, appID int64, now time.Time) (string, error)
func NewHTTPAPI(ts TokenSource, org, restBase, graphqlURL string, client *http.Client, budget source.Budget, errs source.ErrorMapper) API
func Rules() []source.Rule
func LimitPolicies() []bridge.LimitPolicy
```

Behaviour:
- `SignAppJWT`: RS256, claims `iss` = app id, `iat` = now − 60 s, `exp` = now + 9 min (GitHub caps `exp` at 10 min). Stdlib only.
- `InstallationToken`: `Credentials().Get`; a token with more than 5 min left is used. Otherwise `Credentials().Refresh(ctx, &creds, fn)` where `fn` returns the current token unchanged if another job already stored one with more than 5 min left, else mints (`POST /app/installations/{id}/access_tokens` with the JWT) and returns the new `Credentials`. Two jobs never loop minting and an older token never replaces a newer one (finding 286).
- Paging: the page token handed to `source.EachPage` is the `Link rel="next"` URL; REST list calls send `per_page=100`. Every REST call sends `Accept: application/vnd.github+json`, `X-GitHub-Api-Version: 2022-11-28`, `Authorization: Bearer` (JWT for `/app/...`, installation token otherwise). GraphQL is `POST /graphql`; a response with `errors` and no `data` is a failure, `type: RATE_LIMITED` is `RateLimited`.
- `Rules()` (before `source.DefaultRules()`): 403/429 with `X-RateLimit-Remaining: 0` → `RateLimited` until `X-RateLimit-Reset`; 403/429 whose body says "secondary rate limit", or with `Retry-After` → `RateLimited`; 401 → `ConfigFailure` (`bad-credentials`); 403 "Resource not accessible by integration" → `Fail` (`not-accessible`, a scope-level failure, not a connection config failure); 404 → `Fail` mapped to `ErrNotFound`; 301 on an issue → `ErrMoved`; 410 → `ErrGone`; 422 → `Fail`.
- `LimitPolicies()` (the registry refuses a connector without them): `github-rest` (prefix `/`, 1.3 req/s burst 50, corrected from `X-RateLimit-Remaining`/`X-RateLimit-Reset`), `github-search` (prefix `/search/`, 0.5 req/s burst 5; no endpoint uses it yet, declared so the pool exists before a search fallback needs it), `github-graphql` (prefix `/graphql`, method `POST`, 1 req/s burst 10, corrected from the same headers), `github-app` (prefix `/app`, 1 req/s).
- Request paths contain organization and repository names, never tokens; errors and logs carry no query strings (finding 250).

Fixtures (`testdata/`): `app.json`, `installation.json` (all and selected), `access_token.json`, `repos_p1.json`/`repos_p2.json` with a `.headers` sidecar for `Link` (private, internal, public, archived), `collaborators.json` (admin, write, read via team, outside), `org_members.json`, `org_admins.json`, `outside_collaborators.json`, `teams.json`, `team_members.json`, `team_repos.json`, `org.json`, `issues.json` (issue, pull request, closed with `state_reason`), `issue_comments.json`, `pulls_comments.json`, `reviews.json`, `pull.json`, `graphql_saml.json`, `graphql_saml_none.json` (`samlIdentityProvider: null`), `graphql_verified_emails.json`, `graphql_discussions.json`, `hook_config.json`, `hook_deliveries.json`, `error_rate_limited.json`, `error_secondary.json`, `error_not_accessible.json`, `error_bad_credentials.json`, `issue_moved` (301 with `Location`), `issue_gone` (410).

- [ ] **Step 1: Write failing tests:**
  - `TestSignAppJWT`: verifies with the public key; `iss` = app id, `iat` = now−60 s, `exp` = now+9 min.
  - `TestInstallationTokenCachedUntilFiveMinutesLeft`: two calls → one mint; at expiry−4 min a second mint.
  - `TestTokenRefreshKeepsNewer`: two concurrent callers mint; the stored token is the one expiring later and neither caller loops.
  - `TestReposPagesFollowLinkHeader`; `TestCollaboratorsAffiliationAll` (query has `affiliation=all`).
  - `TestRateLimitRemainingZeroPauses`; `TestSecondaryRateLimitRetryAfter`; `TestNotAccessibleIsScopeFailure` (not `ConfigFailure`); `TestBadCredentialsIsConfig`; `TestIssueMovedAndGone`; `TestGraphQLErrorsFail`; `TestSAMLAbsentReportsFalse`; `TestTruncatedBodyRetried`.
  - `TestGraphQLPauseDoesNotDelayREST`; `TestLimitPoliciesDeclared` (four names; the registry accepts them).
- [ ] **Step 2:** `go test ./internal/bridge/connectors/github/`. Expected: FAIL.
- [ ] **Step 3:** Implement the files above.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `github: app authentication, API client and rate pools`.

### Task 2: `FakeAPI`, an in-memory organization

**Files:** Create `fake.go`, `fake_test.go`, `contract_test.go`.

**Interfaces:**
- Produces:

```go
type FakeAPI struct{ /* mutex-guarded organization */ }
func NewFakeAPI(org string) *FakeAPI
var _ API = (*FakeAPI)(nil)
func (f *FakeAPI) AddUser(u User, samlNameID, verifiedEmail string)   // "" = none
func (f *FakeAPI) SetOrgMember(userID int64, member, owner bool)
func (f *FakeAPI) SetOutsideCollaborator(userID int64, on bool)
func (f *FakeAPI) SetBasePermission(p string)                         // "none" | "read" | "write" | "admin" | "" (not returned)
func (f *FakeAPI) AddTeam(t Team, members []int64, repos ...int64)
func (f *FakeAPI) SetTeamMembers(slug string, members ...int64); func (f *FakeAPI) SetTeamRepos(slug string, repos ...int64)
func (f *FakeAPI) AddRepo(r Repo, collaborators ...Collaborator)
func (f *FakeAPI) SetRepo(id int64, mutate func(*Repo)); func (f *FakeAPI) SetCollaborators(repo int64, cs ...Collaborator)
func (f *FakeAPI) RemoveFromInstallation(repo int64); func (f *FakeAPI) DeleteRepo(repo int64)
func (f *FakeAPI) PutIssue(repo int64, i Issue) Issue; func (f *FakeAPI) DeleteIssue(id int64); func (f *FakeAPI) TransferIssue(id, toRepo int64)
func (f *FakeAPI) PutComment(repo int64, issueNumber int, c Comment) Comment; func (f *FakeAPI) DeleteComment(id int64)
func (f *FakeAPI) SetSAML(enabled bool)
func (f *FakeAPI) Fail(pathPrefix string, status int)                 // 0 clears
func (f *FakeAPI) EmptyListing(repo int64, on bool)
func (f *FakeAPI) Webhooks(on bool); func (f *FakeAPI) FailDeliveries(on bool)
func (f *FakeAPI) Deliveries() []Webhook                              // produced, in order
type Webhook struct { Event, GUID string; Body []byte }                // the harness signs and posts it
```

Behaviour:
- `since` filters on `UpdatedAt` (inclusive), ascending, Link-style tokens; 301/410/404 for moved, deleted and unknown issues; `/installation/repositories` lists only installed repositories, a removed one answers 404 to the installation token. `collaborators?affiliation=all` returns direct collaborators, outside collaborators, owners, and, when the base permission is `read` or above, every organization member (as GitHub does).
- With `Webhooks(true)` each mutation appends GitHub's payload (`issues`, `issue_comment`, `pull_request`, `repository` with `privatized`/`publicized`/`archived`/`renamed`, `member`, `membership`, `team`, `organization` with `member_removed`/`member_added`, `installation_repositories`) with full objects. It **never** produces `repository.deleted` (Apps are not sent it) or anything for a base-permission change. A `ping` is produced by `Ping()`. With `FailDeliveries(true)` produced hooks are listed by `HookDeliveries` as failed instead of pending; `Redeliver` moves one back, keeping its GUID.
- **Contract test:** one scenario table run against `NewHTTPAPI` on the fixture server and against a seeded `FakeAPI`; parsed results and error sentinels must be equal.

- [ ] **Step 1: Write failing tests:** `TestFakeSinceInclusive`; `TestFakeTransferKeepsID`; `TestFakeNoRepositoryDeletedWebhook`; `TestFakeNoWebhookForBasePermission`; `TestFakeFailedDeliveryRedelivers`; `TestFakeBaseReadListsAllMembers`; `TestContractFakeMatchesHTTP`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `github: an in-memory fake organization`.

### Task 3: Connector shell: closed settings schema, install steps, `Validate`, credential identity

**Files:** Create `connector.go`, `connector_test.go`; create `internal/bridge/webhook_secret.go` (+ test); modify `internal/bridge/admin.go` (phase 4).

**Interfaces:**
- Consumes: phase 1 `Connector`, `Factory`, `KitState.ClearCheckpoints`, `ErrCursorExpired`, `ConfigError`, `CredentialsError`; phase 3 `SettingsSchema`, `PushCadence`, `Host.SetWebhookSecret`; phase 4 `Installer`, `InstallStep`, `Host.InstallConnection/UpdateConnection`.
- Produces:

```go
const Source = "github"
const RepoType syntax.NSID = "network.habitat.bridge.github.repo"
type Options struct { NewAPI func(k *bridge.Kit) API; Now func() time.Time }
func New(o Options) bridge.Factory
type Settings struct {
    Org string `json:"org"`; AppID int64 `json:"appId"`; InstallationID int64 `json:"installationId"`
    Discussions bool `json:"discussions"`                    // default false
    SAMLEmails bool `json:"samlEmails"`                      // default true
    VerifiedDomainEmails bool `json:"verifiedDomainEmails"`  // default false
    TeamRoles bool `json:"teamRoles"`                        // default true
}
// Secrets (writeOnly): privateKey (PEM), webhookSecret.
func (c *Connector) Source() string
func (c *Connector) SpaceTypes() []syntax.NSID                 // {RepoType}
func (c *Connector) MappingVersion() int                       // 1
func (c *Connector) SettingsSchema() json.RawMessage           // closed: additionalProperties false
func (c *Connector) LimitPolicies() []bridge.LimitPolicy       // Task 1
func (c *Connector) Validate(ctx context.Context, k *bridge.Kit) []bridge.Check
func (c *Connector) InstallSteps(conn bridge.Connection, callbackURL string) []bridge.InstallStep
func (c *Connector) WebhookSecretSetting() string              // "webhookSecret"

// package bridge: optional; the host copies the named secret into the
// connection's webhook secret on install and update.
type WebhookSecretSetting interface{ WebhookSecretSetting() string }
```

Behaviour:
- The schema is closed (`additionalProperties: false`, every field typed, `org` a GitHub login pattern, `appId`/`installationId` positive integers); `privateKey` and `webhookSecret` are `writeOnly`. The registry refuses an open schema (S8); a test pins that this one is accepted and an unknown field is rejected.
- `InstallConnection`/`UpdateConnection` call `SetWebhookSecret` with the named secret when the connector implements `WebhookSecretSetting` and the secret is present (the value stays in the encrypted credentials too).
- Install steps (the admin endpoints are phase 4's; this phase adds only these steps): (1) "Create the GitHub App": `Copy` is the App manifest (`hook_attributes.url` = callback URL, `active: true`, `default_permissions` metadata/issues/pull_requests/discussions/members read, `default_events` issues, issue_comment, pull_request, pull_request_review, pull_request_review_comment, discussion, discussion_comment, repository, member, membership, team, organization, installation_repositories, `public: false`), `Link` `https://github.com/organizations/<org>/settings/apps/new`. (2) "Generate a private key; paste it with the App id" (`Fields: privateKey, appId`). (3) "**Configure the webhook**: GitHub only sends events to the URL in step 1 once the App's webhook is active; set a secret in the App and paste the same value here" (`Fields: webhookSecret`). Habitat cannot subscribe for you; without the webhook the connection still works by polling (access hourly, crawl every 15 min). (4) "Install the App on the organization (all repositories, or the ones to mirror); paste the installation id" (`Fields: installationId, org`). (5) "Click Redeliver on the `ping` GitHub sent, or ask Habitat to validate" (no fields).
- `Validate` (read-only, each check with a remedy): `app-key` (`App` succeeds); `installation` (`AccountLogin == Org`, not suspended); `permissions` (`metadata`, `issues`, `pull_requests`, `members` at `read` or above; `discussions` when enabled); `events` (installation `Events` include the manifest's list); `webhook` (`HookConfig.URL` equals the callback URL, content type `json`; a failing check is a warning in the detail, it does not block enabling: polling still works); `collaborators` (if a private repository is installed, one `Collaborators` call succeeds; the remedy on 403 names the permission to add); `identity` (see Task 4: detail states whether SAML identities are readable, how many organization members have a trusted email, and that the rest read nothing until account links exist); `access-mode` (`declared` fails: phase 7); `selection` (passes; detail says when `RepositorySelection == "selected"` that only the chosen repositories are mirrored).
- **Obligation 10:** every pass compares `(AppID, InstallationID, AccountID)` with `k.State` key `identity`; on a change: `ClearCheckpoints("crawl")`, `ClearCheckpoints("full")`, store the new identity, and `CrawlChanges` returns `ErrCursorExpired` (the next run is a full crawl). A different `AccountLogin` on an existing connection is a `bridge.ConfigError`.
- `installation.suspended_at` set, or 401 while minting → `bridge.CredentialsError` (the host stops the jobs and shows the connection unhealthy; readers keep the last known permissions, S5).

- [ ] **Step 1: Write failing tests:** `TestValidateAllPass`; `TestValidateWrongOrg`; `TestValidateMissingMembersPermission`; `TestValidateWebhookURLMismatchDoesNotBlock`; `TestValidateCollaboratorsForbidden` (remedy names the permission); `TestValidateRejectsDeclared`; `TestSettingsSchemaClosed`; `TestInstallStepsManifest` (JSON has the callback URL and no `contents` permission; step 3 mentions that the webhook is configured by the admin); `TestWebhookSecretCopiedOnInstall` (bridge: after `InstallConnection`, `Host.WebhookSecret` equals the setting); `TestIdentityChangeResetsCursors`; `TestSuspendedInstallationIsCredentialsError`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `github: connector settings, install steps and checks`.

### Task 4: Identity: trusted email fields and the connection roles

**Files:** Create `identity.go`, `identity_test.go`.

**Interfaces:**
- Consumes: phase 1 `KitIdentity.Resolve/ResolveAny/Watch/Unwatch`, `KitRoles` (`Ensure`, `Assign`, `Unassign`, `Holders`), `KitState`; phase 2 `IdentityWatcher`, `bridge.Principal`.
- Produces:

```go
// person is one GitHub user the connector knows. k.State key "user/<id>".
type person struct { ID int64; Login string; Emails []string; OrgMember, Owner, Outside bool }
type roleSet struct { // the connection's roles; ids from k.Roles().Ensure
    OrgMembers, OrgOwners bridge.RoleID
    Teams map[string]bridge.RoleID // team slug -> role
}
func emailPrincipal(email string) bridge.Principal
func (c *Connector) people(ctx context.Context, k *bridge.Kit, api API) (map[int64]person, error)
func (c *Connector) resolve(ctx context.Context, k *bridge.Kit, p person, tag string) (bridge.Member, bool, error)
func teamRoleName(teamID int64) string // "team-" + id digits mapped to letters a-j (role names are letters and hyphens only)
func (c *Connector) IdentityChanged(ctx context.Context, k *bridge.Kit, ch bridge.IdentityChange) error // access lane
```

Behaviour:
- **Trusted email fields, exactly these, in this order.** (1) SAML identity `nameId` from GraphQL `organization.samlIdentityProvider.externalIdentities`, when `SAMLEmails` is on, the organization has a SAML provider, and the value parses as an email (`emaildomain.ParseEmail`); the SCIM `username` is used the same way when it parses as an email and `nameId` does not. (2) The organization-verified-domain emails from `user.organizationVerifiedDomainEmails(login: org)` when `VerifiedDomainEmails` is on (one GraphQL call per person, cached in `k.State` for 24 h). Nothing else. **Never** used: the public profile email, commit emails, the `email` of a webhook payload, a user's login. A person with no trusted email is **unmatched**: stored with an empty `Emails`, never resolved, counted in `k.State` `identity/unmatched` for the `identity` check; phase 7's account links are the only way in.
- `people`: organization members (`role=all`), owners (`role=admin`), outside collaborators, and SAML identities. **An empty or failed member listing is an outage**: return an error, change nothing (obligation 9).
- `resolve`: `ResolveAny` over the person's trusted emails; unresolved → `Watch` each email with `tag` (a principal that does not normalize is ignored by the kit, S8). A person with no emails watches nothing.
- Connection roles (all owned by the connection, all created with `k.Roles().Ensure`): `org-members` (resolved organization members, **not** outside collaborators), `org-owners` (resolved owners), and `team-<encoded id>` for each team with at least `teamRoleMinRepos = 3` installed repositories, capped at `maxTeamRoles = 40` by descending repository count (a member may hold at most 100 roles, finding 51; beyond the cap a team is handled as direct collaborators). `TeamRoles` off → no team roles.
- `IdentityChanged` (access lane): tag `person/<id>` → `syncRoles` for that person only; tag `repo/<id>` → `syncRepo(id)` (Task 5). A link made after the fact therefore grants without waiting for the hourly sync.

- [ ] **Step 1: Write failing tests** (`FakeAPI`, `bridgetest.Env`):
  - `TestSAMLEmailResolves` (nameId `ana@acme.com` → the person resolves; role assigned in Task 5).
  - `TestSAMLNameIDNotEmailIgnored` (nameId `ana.smith` → unmatched, nothing watched).
  - `TestVerifiedDomainEmailWhenEnabled`; `TestVerifiedDomainEmailOffByDefault` (no GraphQL call).
  - `TestPublicProfileEmailNeverUsed` (a user whose public email equals a member's, no SAML, no domain email → unmatched; `Resolve` never called).
  - `TestUnmatchedCounted` (`identity/unmatched` equals the number of members with no trusted email).
  - `TestEmptyMemberListIsOutage`; `TestEmailPrincipalWatchedWithTag`.
  - `TestTeamRoleNameLettersOnly`; `TestTeamRolesCapped` (41 eligible teams → 40 roles, the smallest team handled as direct collaborators).
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `github: trusted identities and connection roles`.

### Task 5: Access lane: the audience table, `SyncAccess` and the redelivery poll

**Files:** Create `audience.go`, `audience_test.go`, `access.go`, `access_test.go`.

**Interfaces:**
- Consumes: Task 4; phase 1 `Kit.Spaces().List/Get/SetAudience`, `bridge.RoleAudience/MemberAudience/UnknownAudience`, `k.Partial()`, `k.SliceDone()`, `k.State`; phase 3 `source.EachPage`, `PageCursor`.
- Produces:

```go
// audienceInput is everything the table reads about one repository.
type audienceInput struct {
    Repo Repo; Mode string; MirrorPublic bool
    Installed bool; Base string                       // Org.DefaultRepositoryPermission, "" unknown
    Collaborators []Collaborator; CollaboratorsErr error
    TeamsOnRepo []string                              // slugs of teams that have this repo
    Outside map[int64]bool; Roles roleSet
    Resolve func(User) (bridge.Member, bool)
}
func audienceFor(in audienceInput) bridge.Audience     // pure; the table below
func (c *Connector) SyncAccess(ctx context.Context, k *bridge.Kit) (bridge.Progress, error)
func (c *Connector) syncRepo(ctx context.Context, k *bridge.Kit, api API, repoID int64) error // one repository, used by HandleEvent
func (c *Connector) syncRoles(ctx context.Context, k *bridge.Kit, api API, removeOnly bool) error
func (c *Connector) redeliverFailed(ctx context.Context, k *bridge.Kit, api API) error
```

**The audience table** (`accessMode: mirror`; first matching row wins; every audience is a `bridge.Audience` for `k.Spaces().SetAudience`):

| # | Repository state | Audience | Why |
| --- | --- | --- | --- |
| 1 | Not in the installation listing, or `RepoByID` 404 | `MemberAudience{}` (nobody) | Revoke at once, delete when sure (obligation 5); `Prune` deletes |
| 2 | Private, collaborators / teams / base permission read failed (403, 5xx, empty org listing) | `UnknownAudience{Reason}` | Keep current; a new space stays closed; pass partial |
| 3 | Internal | `RoleAudience{OrgMembers}` | The true audience (the enterprise) cannot be listed; org members is narrower and safe |
| 4 | Public | `RoleAudience{OrgMembers}`, `Public = MirrorPublic` | Public to the world only when the connection's `mirrorPublic` is on |
| 5 | Private, base permission `read`, `write` or `admin` | `RoleAudience{OrgMembers}` | Every organization member can read it; outside collaborators are narrower on purpose |
| 6 | Private, base `none` or unknown, no outside collaborator resolves to a group member, and every non-outside collaborator is an owner or a member of a team with a role | `RoleAudience{OrgOwners, team roles of the repository's teams}` | Short audience with no per-person list |
| 7 | Private, otherwise | `MemberAudience{resolved collaborators}` | `affiliation=all` already includes team access, base permission, owners and outside collaborators; unresolved ones are watched with tag `repo/<id>` and get nothing |

`accessMode: org` → every repository row 3; `admins` → row 1 for all. Archived repositories use their visibility's row. **Outside collaborators are never in `OrgMembers`, `OrgOwners` or a team role; an outside collaborator reads a repository only when row 7 lists them and they resolve to a group member. A GitHub user who is not a group member is never granted** (the kit refuses non-members; `Resolve` returns false first).

Behaviour of `SyncAccess` (access lane, `(Progress, error)`):
1. Identity check (Task 3). `people`. List installed repositories with `source.Pages`; **an error or an empty listing while spaces exist is an outage**: return the error, change nothing. `RepositorySelection == "selected"` is shown by `Validate`, not repeated here.
2. **Narrow first, in this order:** (a) `syncRoles(removeOnly=true)`: every `Unassign` for people who left a role (left the organization, became outside collaborators, left a team) across all connection roles; (b) per repository, `audienceFor` then `SetAudience` (the kit applies its own removals before additions on a kind change; finding 77); (c) at the end only, `syncRoles(removeOnly=false)`: the `Assign`s. Under `k.Partial()` step (c) is skipped (S7).
3. Only repositories that have a space are processed; a repository without one is the content lane's to create (Task 6), which queues an access sync that opens it.
4. Slicing: between repositories, `k.SliceDone()` true → save `access/cursor` (the last repository id handled) and return `bridge.More`. The next slice resumes after it. The `Done` return (and only that) is what stamps `access_synced_at`.
5. A repository whose read fails does not fail the pass: its audience is row 2, `k.MarkPartial()` is called, and the run continues (finding 297: no `k.Fail`).
6. `redeliverFailed` runs after the repositories: page `HookDeliveries` newest first back to `k.State` `hooks/checked` minus 1 h; for each delivery with `Status != "OK"` and `!Redelivery`, `Redeliver` once (recorded in `k.State` `hooks/redelivered/<id>` for 3 days). A failure here is logged and never fails the sync. The events inbox dedupes redeliveries by `X-GitHub-Delivery` (Task 7).
- `syncRepo(repoID)`: `RepoByID` (404 → row 1), the same `audienceFor`, `SetAudience`. It never treats other repositories as missing.

- [ ] **Step 1: Write failing tests.** Pure table first (`audienceFor`, one subtest per row, asserting the `Audience` type and members):
  - `TestAudienceTable`: rows 1–7 as above, including row 4 with and without `MirrorPublic` (`Public` equals the setting), row 5 with an outside collaborator who resolves (not in the audience), row 6 with a collaborator not covered by any team role (falls to row 7).
  - `TestOutsideCollaboratorNeverInOrgRole`: after `SyncAccess` an outside collaborator who is a group member is not held in `org-members`; they read only the private repository that lists them (row 7) and no internal or public one.
  - `TestUnresolvedCollaboratorGetsNothingAndIsWatched`.
  Then `SyncAccess` with `FakeAPI` and `bridgetest.Env` (group members ana@, bo@, cy@; SAML nameIds set):
  - `TestPrivateRepoCollaborators` (ana collaborator reads; bo, an org member with base `none`, does not).
  - `TestInternalRepoOrgMembers`; `TestPublicRepoNotPublicByDefault`; `TestPublicRepoMirrorPublic`.
  - `TestPublicToPrivateNarrowsFirst`: the repository goes private between two syncs with bo (org member, not collaborator) holding `org-members`; after `SyncAccess` a reader probe run after every kit transaction never sees bo able to read; ana still can.
  - `TestRemovedMemberLeavesEverythingOnSync`: `SetOrgMember(bo, false)` with no event; one `SyncAccess` and bo holds no role and is in no member list.
  - `TestUnreadableCollaboratorsIsUnknown`: `Fail(".../collaborators", 403)` → an existing space keeps its audience, a new space stays closed, the run is partial and does not stamp `access_synced_at`.
  - `TestRepoLeftInstallationRevokedNotDeleted`; `TestEmptyInstallationListingIsOutage` (error, no audience changes).
  - `TestPartialAccessSkipsAssign` (partial pass: no `Assign` made, `Unassign`s made).
  - `TestSyncSlicesResume` (`SliceDone` true after one repository → `More`; the resumed run finishes; uninterrupted result equals sliced result; `access_synced_at` stamped once).
  - `TestAccessLaneOnly` (a content-lane kit calling `SetAudience` gets `ErrWrongLane`; sanity on the wiring).
  - `TestRedeliversFailedOnce` (two failed deliveries → two `Redeliver` calls; the next run none); `TestRedeliveryFailureDoesNotFailSync`.
  - `TestTeamRoleAudience` (a private repository whose only access is two teams with roles and the owners → `RoleAudience`; adding a direct collaborator outside both → `MemberAudience`).
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement `audienceFor` as a pure function (no kit, no API) and the pass around it.
- [ ] **Step 4:** Run, then repeat without `HABITAT_TEST_PGURL`. Expected: PASS both.
- [ ] **Step 5:** Commit `github: mirror repository permissions in the access lane`.

### Task 6: Content lane: crawl, records and spaces created closed

**Files:** Create `crawl.go`, `crawl_test.go`.

**Interfaces:**
- Consumes: phase 1 `k.Spaces().Create(ctx, RepoType, key, name)` (closed, queues an access sync), `Records().PutDocument/PutMessage/Delete`, `k.Items()` (`BeginGeneration`, `Touch`, `TouchScope`, `Stale`, `EndGeneration`), `k.State` checkpoints, `k.Retries`, `k.Fail`, `k.MarkPartial`; phase 3 `source.EachPage`, `PageCursor`, `source.StopAt`; phase 4 `KitItems.CountInSpace(ctx, spaceKey) (int, error)`.
- Produces:

```go
func (c *Connector) CrawlAll(ctx context.Context, k *bridge.Kit) (bridge.Progress, error)
func (c *Connector) CrawlChanges(ctx context.Context, k *bridge.Kit) (bridge.Progress, error)
func (c *Connector) crawlRepo(ctx context.Context, k *bridge.Kit, api API, r Repo, since time.Time) (newest time.Time, p bridge.Progress, err error)
func (c *Connector) ensureSpace(ctx context.Context, k *bridge.Kit, r Repo) (habitat_syntax.SpaceURI, error) // Create only; never sets an audience
const rewind = 3 * time.Hour
```

Behaviour:
- **Records.** Issue or pull request → `bridge.document` (title `#<n> <title>`; `text` = a markdown header with state, `state_reason`, labels, author login, and for pull requests draft/merged from `Pull`, then the body; `url` = html URL). Issue comment, review (non-empty body or state other than `COMMENTED`) and review comment → `bridge.message` with `thread` = `issue/<id>`; a review comment with `in_reply_to_id` replies to that comment's message. Discussion → document, its comments → messages (only when `Discussions` is on). `origin.author` = the GitHub login and numeric id; no DID is written (the connector does not resolve in the content lane).
- **A new repository** (no space): `ensureSpace` creates it (closed, the kit queues an access sync) and the crawl then writes records into it. No audience is ever set here; until the sync runs nobody reads it (S1). `ensureSpace` also passes the current `FullName` so a rename updates the space's name.
- `crawlRepo(since)`: issues with `since` (ascending by update, issues and pull requests together); for each pull request updated in the window, `Pull` and all `Reviews` (no `since` exists); issue comments and review comments with `since`; discussions newest first stopping with `source.StopAt(since, 0)`. A comment whose issue is not yet written is written anyway. Pages go through `source.EachPage`; the `PageCursor` is saved after each page's items are handled.
- **Full crawl** (`CrawlAll`): every installed repository, archived included, `since` zero; checkpoint `cp/full/<id>` per repository; `Items().BeginGeneration` first and, if the whole run is clean (not partial), `EndGeneration` and the stale sweep. Slicing: `k.SliceDone()` between pages → `More` with the checkpoint saved. A partial crawl ends its generation without a sweep and clears the crawl's checkpoints (findings 126, 149).
- **Incremental** (`CrawlChanges`): `k.Retries()` first; list installed repositories (`source.Pages`; an error or empty listing while spaces exist is an outage: return the error). A repository with no space gets one now and a first full read (`cp/full/<id>`); every other non-archived repository with a cursor reads `since = cursor − rewind` (recently updated items are otherwise dropped); the cursor (the newest `updated_at` seen, never later than the run's start) is saved only after that repository's writes. No cursor anywhere → `bridge.ErrCursorExpired`.
- **Obligation 9:** a repository whose listing fails (`not-accessible`, repeated errors) is skipped: `k.Items().TouchScope(spaceKey)`, `k.MarkPartial()`, the rest continue. A repository whose issue listing is empty while `CountInSpace > 0` is the same. Item failures use `k.Fail` and never hold back the cursor.
- Deletions are not visible here; they come from `Prune` (Task 8). `issues.deleted` and `issues.transferred` events only request a crawl (Task 7); a transferred issue reappears in its new repository on that crawl, where the kit moves it.

- [ ] **Step 1: Write failing tests:**
  - `TestIssueAndPullAsDocuments` (pull request text contains `merged`); `TestCommentsThreadToIssue`; `TestReviewCommentReplyChain`; `TestDiscussionsOnlyWhenEnabled`; `TestNoDIDInOrigin`.
  - `TestNewRepoSpaceCreatedClosed`: after `CrawlAll` the space exists, `k.Spaces().Get(...).Closed` is true, an access sync is queued, and **no reader can read it**; after `SyncAccess` the collaborators can (S1).
  - `TestCrawlNeverSetsAudience` (the content-lane kit records zero `SetAudience` calls).
  - `TestIncrementalRewindsThreeHours` (an issue updated 2 h before the cursor is re-read); `TestIncrementalSkipsArchived`; `TestIncrementalCreatesSpaceForNewRepo`.
  - `TestFullCrawlResumes` (cut after one page → `More`; resumed equals uninterrupted; snoozed, never self-inserted).
  - `TestPartialFullCrawlNeverSweeps` (one repository's listing failing → items of every repository kept, generation ended, checkpoints cleared).
  - `TestEmptyIssueListingIsOutage` (`EmptyListing` with items present → `TouchScope`, no deletion).
  - `TestTransferredIssueMoves` (transfer within the organization; after both repositories crawl the document exists only in the new space).
  - `TestRenameUpdatesSpaceName`; `TestCursorSavedAfterWrites`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `github: crawl issues, pull requests and comments`.

### Task 7: Webhooks through the events endpoint

**Files:** Create `webhooks.go`, `webhooks_test.go`, `testdata/webhooks/*.json`.

**Interfaces:**
- Consumes: phase 3 `bridge.EventReceiver`, `bridge.EventReceipt`, `bridge.Event` (`DedupeKey`, `Kind`, `Scope`, `Payload`), `bridge.Challenge`, `bridge.ErrBadSignature`; Task 5 `syncRepo`, `syncRoles`; a content-crawl request from an event (see Needs).
- Produces:

```go
func (c *Connector) VerifyEvent(r *http.Request, body, secret []byte) (bridge.EventReceipt, error)
func (c *Connector) HandleEvent(ctx context.Context, k *bridge.Kit, e bridge.Event) error // access lane
```

Behaviour:
- `VerifyEvent` (no kit, no database): `X-Hub-Signature-256` must be `sha256=` + hex HMAC-SHA256 of the raw body with `secret`, compared with `hmac.Equal`; missing, malformed or wrong → `ErrBadSignature`. `X-GitHub-Event: ping` (signed) → `EventReceipt{Challenge: &Challenge{Status: 200}}`, nothing stored; this is the handshake GitHub sends when the webhook is saved. Otherwise one `Event{DedupeKey: X-GitHub-Delivery, Kind: event + "." + action (or event), Scope: repository id when present, Payload: body}`. A body whose `installation.id` differs from the connection's → `ErrBadSignature` (no hint to the caller). Redeliveries carry the original GUID, so the inbox drops them.
- `HandleEvent` runs in the access lane under its lock, is idempotent and tolerates any order. It never writes records and never creates a space.

| Event | Action |
| --- | --- |
| `repository.privatized`, `.publicized`, `.archived`, `.unarchived`, `.renamed`, `.transferred`; `member.*` (collaborator added, removed, edited); `installation_repositories.*` | `syncRepo(repo)` (removals first). A repository with no space yet: `k.RequestCrawl(ctx, repoID)` (the crawl creates it closed). |
| `repository.created` | `k.RequestCrawl(ctx, repoID)` |
| `team.*` (created, deleted, edited, added_to_repository, removed_from_repository), `membership.*` (team member added or removed) | `syncRoles(removeOnly=true)`, then `syncRepo` for each repository of the team when it has at most `maxEventRepos = 25`, else `k.RequestAccessSync(ctx)`; then `syncRoles(removeOnly=false)` unless `k.Partial()`. |
| `organization.member_removed` | Unassign that user from every connection role at once (the person is found by the payload's `membership.user.id` and their stored trusted email), then `k.RequestAccessSync(ctx)` to drop them from collaborator lists. |
| `organization.member_added`, `organization.member_invited` | `k.RequestAccessSync(ctx)` |
| `issues.*`, `issue_comment.*`, `pull_request.*`, `pull_request_review.*`, `pull_request_review_comment.*`, `discussion.*`, `discussion_comment.*`, `push` | `k.RequestCrawl(ctx, repoID)` only. Content events never change an audience. |
| `installation.deleted`, `installation.suspend` | return `bridge.ConfigError{Reason: "app uninstalled or suspended"}` (the host stops the jobs; readers keep the last known permissions, S5) |
| `ping`, anything else | ignored |

- Push-event rules (finding 286): `HandleEvent` holds no fence beyond its own lane and updates no connection row.

- [ ] **Step 1: Write failing tests:**
  - `TestVerifySignature`: good → one event; flipped byte, missing header, `sha1=` header → `ErrBadSignature`.
  - `TestPingIsChallenge` (signed `ping` → challenge 200, no events); `TestUnsignedPingRejected`.
  - `TestOtherInstallationRejected`; `TestDeliveryGUIDIsDedupeKey`.
  - `TestDuplicateDeliveryHandledOnce` (host-level: the same GUID posted twice → one `syncRepo`).
  - `TestPrivatizedEventNarrows`: the `repository.privatized` payload → `syncRepo`; bo (org member, not collaborator) can no longer read; no sync of other repositories.
  - `TestMemberEventUpdatesCollaboratorList`.
  - `TestMemberRemovedUnassignsRolesOnEvent`: after `organization.member_removed` for bo, `Holders` of every connection role excludes bo before any sync runs; an access sync is requested; after it, bo is in no collaborator list.
  - `TestTeamMembershipRemovesFromTeamRole`; `TestLargeTeamRequestsFullAccessSync` (26 repositories → `RequestAccessSync`, no per-repository calls).
  - `TestContentEventsOnlyRequestCrawl` (an `issues.edited` payload for a repository changes no audience, writes no record, requests one crawl for that repository).
  - `TestEventForRepoWithoutSpaceRequestsCrawl` (`HandleEvent` creates no space).
  - `TestInstallationDeletedIsConfigError`; `TestEventNeverStampsAccessSynced`.
  Payload fixtures follow GitHub's webhook documentation.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `github: webhooks`.

### Task 8: Prune

**Files:** Create `prune.go`, `prune_test.go`.

**Interfaces:**
- Produces: `func (c *Connector) Prune(ctx context.Context, k *bridge.Kit) (bridge.Progress, error)` (content lane).

Behaviour (no id-only listing on GitHub; weekly):
1. Repositories: complete installed listing (error or empty while spaces exist → outage, return the error). A space whose repository is absent → `RepoByID`: 404 → delete the space (Apps never receive `repository.deleted`); it exists but is not installed → delete only if the same was seen at the previous prune (`k.State` `prune/absent/<id>`; finding 41, "delete when sure"). The access lane already emptied its audience (row 1).
2. Items per installed repository: list every issue (`state=all`, ids kept), issue comment, review comment, and discussion when enabled. **Only if every listing for that repository completed and none was empty while it held items**, for each recorded item not listed: issues → `Issue(number)`: `ErrMoved`, `ErrGone`, `ErrNotFound` → `Records().Delete`; any other error → keep. Comments not listed → delete. A repository whose listing fails is skipped (`TouchScope`, `MarkPartial`).
3. Under `k.Partial()` nothing is deleted. `k.SliceDone()` between repositories → checkpoint `prune/cursor`, `More`.

- [ ] **Step 1: Write failing tests:** `TestPruneDeletesDeletedRepo`; `TestPruneUninstalledRepoTwice`; `TestPruneDeletedIssueAndComments`; `TestPruneTransferredIssue`; `TestPruneSkipsFailingRepo`; `TestPruneEmptyListingIsOutage`; `TestPrunePartialDeletesNothing`; `TestPruneSlicesResume`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `github: prune`.

### Task 9: Conformance against the fake organization

**Files:** Create `harness_test.go`, `conformance_test.go`.

**Interfaces:**
- Consumes: `bridgetest.Harness`, `PushHarness`, `ScopeListingBreaker`, `RunConformance` (phases 1–3, including the reference-connector incremental path, S8).
- Produces: `func TestGitHubConforms(t *testing.T)`.

Harness mapping: `AddScope(id, orgWide, emails...)` → an internal repository when `orgWide`, else a private repository (base permission `none`) whose collaborators are the emails' users; a GitHub user is created on first mention as an organization member with a SAML `nameId` equal to the email; `SetScopeMembers` → `SetCollaborators`; `BreakScopePermissions` → `Fail(".../collaborators", 403)`; `RemoveScope` → `DeleteRepo`; `AddItem` → `PutIssue`; `BreakItem` → `Fail` on that issue's comments; `MoveItem` → `TransferIssue`; `BreakScopeListing` → `Fail(".../issues", 500)`; push surface → `Webhooks(true)`, pending webhooks signed with the connection's secret and posted to pear's events endpoint (`/bridge/events/github/<id>`).

- [ ] **Step 1:** Write the harness; run `TestGitHubConforms` with `HABITAT_TEST_PGURL`. Expected: every subtest passes, including `UnreadableScopeIsSkipped`, `DroppedEventsConverge`, the closed-until-synced scenario, and the incremental path.
- [ ] **Step 2:** Fix the connector, never the suite, until it passes on SQLite and Postgres.
- [ ] **Step 3:** Commit `github: passes the bridge conformance suite`.

### Task 10: Register the connector behind the flag

**Files:** Modify `cmd/pear/components.go`; test `cmd/pear/pear_test.go`.

Behaviour: the `bridge_connector` flag (phase 4) accepts `github` and registers `github.New(github.Options{NewAPI: ...})` with the outbound client over `https://api.github.com/` and `https://api.github.com/graphql`; the registry accepts the connector only because its schema is closed and it declares limit policies. Flag absent → creating a `github` connection answers `ErrUnknownSource`.

- [ ] **Step 1: Write failing test** `TestBridgeConnectorFlagRegistersGitHub` (flag on → registered; off → `ErrUnknownSource`).
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test -count=1 ./internal/... ./cmd/pear/` (Docker-only tests excluded). Expected: PASS.
- [ ] **Step 5:** Commit `pear: register the GitHub bridge behind a flag`.

---

## Verified only against fixtures

All GitHub wire behaviour is verified against hand-written fixtures and the fake, never against GitHub. Before enabling the flag for a real customer, verify against a real organization:

1. Whether `GET /repos/{o}/{r}/collaborators?affiliation=all` works with an installation token holding only Metadata read *(the docs also say the caller needs push access)*.
2. SAML `externalIdentities` readable with an installation token that has organization Members read (Enterprise Cloud only); how often `nameId` is not an email.
3. Whether an installation token can read `organizationVerifiedDomainEmails`; the setting stays off by default until then.
4. Whether `GET /orgs/{org}` returns `default_repository_permission` to an App (unknown → table row 7, correct but longer lists).
5. Apps are never sent `repository.deleted`; a base-permission change emits nothing; which of `member`, `membership`, `team`, `organization` an App receives with Members read.
6. `/app/hook/deliveries` and `/attempts` with an App JWT, and whether a redelivery keeps the original `X-GitHub-Delivery` GUID (the inbox dedupe assumes so; if not, the event is handled twice, which is harmless: handlers are idempotent).
7. `since` on `/issues/comments` and `/pulls/comments` filters on `updated_at`; the 3-hour rewind is enough.
8. 301 for a transferred issue and 410 for a deleted one on `GET /repos/{o}/{r}/issues/{n}` with an installation token.
9. Internal repositories appear in `/installation/repositories` with `visibility: "internal"`.
10. Rate limits for installation tokens (5,000/h, up to 12,500/h on Enterprise Cloud) and GraphQL point costs.

## Needs from other phases

- Phase 0: `access.SetClosed`; a closed space readable by nobody; `space_grants` projection for both policy kinds.
- Phase 1: lanes and `ErrWrongLane`; `Progress`/`More`/`Done`; `k.Spaces().Create/SetAudience`; `k.Roles` with `RoleID`; `k.Credentials().Refresh`; `k.MarkPartial`; `KitItems.TouchScope`.
- Phase 2: `IdentityWatcher`; `k.Identity.ResolveAny/Watch` ignoring non-normalizing principals.
- Phase 3: `EventReceiver`, `EventReceipt`, `Challenge`, `ErrBadSignature`, `Event`; `Host.SetWebhookSecret`; `source.EachPage/Pages/StopAt`; the events endpoint accepting the signed `ping` of a connection not yet enabled (finding 183); the kit call for an event to request a content crawl, assumed `k.RequestCrawl(ctx, scopeKey string) error` (if phase 3 names it differently, rename here).
- Phase 4: `Installer`/`InstallStep`; `Host.InstallConnection/UpdateConnection`; `KitItems.CountInSpace`; the `bridge_connector` flag.
- Phase 7: account links by source sign-in (the only identity path beyond SAML and verified domains).

## New shared names

- `bridge.WebhookSecretSetting` (optional connector interface, `webhook_secret.go`; used by connectors whose source dictates the secret the admin types, here GitHub).
- `k.RequestAccessSync(ctx context.Context) error`: an access-lane event handler asks for a whole access pass (coalesced, queue `bridge_access`). Needed from phase 3 if its kit has no equivalent.
- `KitItems.CountInSpace` (from the test branch's phase 4 plan, restated here as consumed).

## Open questions

1. **Identity is verified email only.** A GitHub organization without SAML SSO or a verified domain has every person unmatched, so no private repository is readable by anyone until phase 7's account links. The first release thus fits Enterprise Cloud organizations with SAML best. Confirm this is acceptable for the first GitHub customer.
2. **SAML `nameId` is trusted as an email** when it parses as one and `samlEmails` is on (default on; finding 40). A wrong `nameId` maps a GitHub user to the wrong member.
3. **Issue and comment deletions wait for the weekly prune.** The access lane cannot delete records and the content lane cannot see deletions, so `issues.deleted` only requests a crawl. A deleted issue stays readable in its repository for up to 7 days.
4. **Outside collaborators and base permission.** In an organization whose base permission is `read` or higher, a private repository's audience is all organization members (row 5); an outside collaborator who is a group member does not read it. This is narrower than GitHub, never wider. `teamRoleMinRepos = 3` and `maxTeamRoles = 40` are guesses.
5. **The webhook secret is a setting** copied into the host's webhook secret (`WebhookSecretSetting`), a small host addition; the alternative is a host-generated secret shown by the admin API.
