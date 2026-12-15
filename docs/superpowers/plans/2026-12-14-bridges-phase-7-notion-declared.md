# Bridges phase 7: Notion with `declared` access, account links by source sign-in, and `Streamer` — Implementation Plan

Rewritten 2026-12-15 for the simplified design; the first version of this plan is in git history.

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking. Use the repo's `go-tdd` skill for every Go task.

**Goal:** Three additions on the finished phase 1-6 host, each its own part of this file. **A.** A Notion workspace is mirrored through an internal integration in the `declared` access mode: Notion's API cannot say who may see a page, so the admin declares, per root page or database, which group roles (or which members) may read it, and the connector mirrors everything under each declared root into one space per root. **Habitat does not mirror Notion's permissions in this mode.** A page moved under a declared root becomes readable by that root's declared audience, whatever Notion says about it. **B.** Members link a source account by signing in to the source (deferred from phase 2); Slack and GitHub resolve a person by account link first and email second. **C.** `Streamer`: the host holds a connection open for a connector, and Slack Socket Mode uses it, so a Slack connection no longer needs the events URL to be reachable from the internet.

**Architecture:** A: `internal/bridge/connectors/notion` is a `Connector` over an interface-level client `API` (an `httpAPI` built on phase 3's `source` helpers, and an in-memory `FakeAPI`). Declarations live in the connector's own closed settings; `SyncAccess` (access lane) turns them into `RoleAudience` or `MemberAudience`; content passes (content lane) create each root's space closed and write documents. B: the test implementation's account-link flow is ported with the changes its review forced (a consent step, a guarded link write that holds the connection row, fenced teardown). C: one `bridge_stream` job per connection on its own queue calls `Stream` with a read-only kit whose only writes are `emit` into `bridge_events` and `Credentials().Refresh`; the access-lane event job does the work, as for webhooks.

**Tech Stack:** Go, GORM (both dialects), River via `internal/jobs`, `habitat-lexgen`, `golang.org/x/oauth2`, `github.com/gorilla/websocket` (already a direct dependency), `net/http/httptest`, testify.

**Spec:** `docs/superpowers/specs/2026-12-07-external-bridges-design.md` ("Simplified approach" S1-S8, "Names shared by the phase plans", "Deferred, not dropped", "Findings from the connector assessments" for `declared`, "Identity", "Push and poll", Phasing item 7); `docs/superpowers/specs/2026-12-11-bridge-connector-assessments.md` ("Notion"); findings `docs/superpowers/plans/2026-12-14-bridges-implementation-findings.md` (cited by number). Builds on phases 0-6.

## Global Constraints

- **Names are those of "Names shared by the phase plans".** `Progress` (`More`, `Done`), `Lane`, `Audience` (`RoleAudience`, `MemberAudience`, `UnknownAudience`), `k.Spaces().Create` (content lane, closed, queues an access sync) and `SetAudience` (access lane), `ErrWrongLane`, `Credentials().Refresh`, `LimitPolicies()`, `SettingsSchema()`. Passes return `(Progress, error)`; a pass that must run again returns `More` and the host snoozes; nothing inserts itself (findings 60, 294).
- **Two lanes.** Only access-lane kits (`SyncAccess`, `IdentityChanged`, `HandleEvent`) change an audience, a member list or a role. Content passes create spaces closed and write records.
- **No real Notion workspace, Slack workspace or GitHub account exists.** Everything is built against interface-level clients with `httptest` fixtures and in-memory fakes. See "Verified only against fixtures".
- **Declared audiences grant only what the admin wrote.** A root with no entry is not ingested and nobody reads it; an invalid or unresolvable declaration never widens (it is `UnknownAudience`, or nobody if the space is new). Members are granted only as `Member` values from `k.Identity()`.
- **Search never authorizes ingestion.** Notion search lists candidate roots for the admin and hints at changed pages; a page is ingested only if a walk from a declared root reaches it.
- **One connection per (group, source).** Account links are keyed by (group, source) and by normalized principal.
- Notion API: `https://api.notion.com/v1/`, `Authorization: Bearer <token>`, `Notion-Version: 2025-09-03`, about 3 requests per second per integration. Space type `network.habitat.bridge.notion.root`; space key = root id (32 hex, no dashes, lowercase). Item ids `page/<id>`, `database/<id>`, `comment/<id>`, `file/<block id>`. Default cadences: access 10 min, incremental crawl 15 min, prune 24 h.
- Stream defaults: slice 30 minutes, restart backoff 1 s doubling to 5 min, connection re-read every 30 s, queue `bridge_stream` with 50 workers.
- Tests run on SQLite and Postgres; anything that takes a lock gets a Postgres test (finding 150). Plan-shape tests assert properties, never index names (finding 277). No code from Onyx `ee` or `external/airbyte`.
- Commands (no `moon`, no Docker; `.superpowers/sdd/ENV.md`): `pg_ctlcluster 16 main start`; `export HABITAT_TEST_PGURL='postgres://habitat:habitat@localhost:5432/habitat_test?sslmode=disable'`; `go test -count=1 ./internal/bridge/... ./internal/pearserver/ ./internal/atgrp/ ./internal/jobs/`; SQLite only: `env -u HABITAT_TEST_PGURL go test -count=1 ./internal/bridge/...` (`internal/jobs` needs Postgres); lexicons: `habitat-lexgen` then `git status --short api/` (delete the six known unrelated files); migrations from `cmd/pear`: `go run ./schema <dialect> > .atlas/<dialect>.sql`, `atlas migrate diff --env sqlite <name> && atlas migrate diff --env postgres <name>`, then the ENV.md check loop; before each commit `golangci-lint fmt <changed dirs>` and `golangci-lint run <changed packages>`, never from the repo root. Docker-only tests (`TestStartup_Postgres*`, `integration/`) cannot run here.
- Commit prefixes: `bridge:`, `notion:`, `slack:`, `github:`, `identity:`, `lexicons:`, `pearserver:`, `pear:`. Commit steps `git add` only the task's files.
- **The branch starts from main, not PR #1838.** "Port" means copy from the test implementation and change what the task says; the branch is never merged.

## Review Focus

1. **A page moved into a declared root.** In declared mode Habitat does not mirror Notion's permissions: a page moved under a declared root is readable by that root's audience, and a page moved out leaves its space. Pinned in Task 5 (`TestMovedPageTakesDeclaredAudience`, `TestUndeclaredRootNeverIngested`).
2. **Linking someone else's account.** The callback must link nothing; only a POST confirm naming the source account, the member and the group writes the link (finding 213). Pinned in Task 9 (`TestCallbackLinksNothing`, `TestConfirmRequiresPost`).
3. **A link written while the connection is removed.** The confirm's write holds the connection row and teardown deletes the source's links unconditionally and fenced, so the next connection to that source inherits nothing (findings 273, 274). Pinned in Task 7 (`TestConfirmRacesRemoval`, Postgres).
4. **A root that suddenly lists nothing or answers 404.** A gone or un-shared root keeps its audience (`UnknownAudience`) and its records, shows as unhealthy, and is deleted only when two consecutive prunes agree. Pinned in Task 4 (`TestGoneRootKeepsAudience`) and Task 5 (`TestPruneRoot404TwiceDeletes`, `TestEmptyRootIsOutage`).
5. **An event stored after the connection stopped, or acknowledged before it is stored.** `emit` returns nil only after the row commits and refuses once the connection is removed; the Socket Mode ack follows `emit`; one stream per connection across processes. Pinned in Task 12 (`TestEmitAfterRemovalRefused`, `TestOneStreamAcrossClients`) and Task 13 (`TestAckAfterEmit`).

---

## File structure

| File | Responsibility |
| --- | --- |
| `internal/bridge/connectors/notion/{api,http,classify}.go`, `fake.go` | `API`, `httpAPI`, classifier, `FakeAPI` |
| `internal/bridge/connectors/notion/{connector,settings,users}.go` | Shell, closed settings with `declared`, `Validate`, users and the connection role |
| `internal/bridge/connectors/notion/{declared,access}.go` | `Declaration` to `Audience`, `SyncAccess`, `IdentityChanged`, `ListRoots` |
| `internal/bridge/connectors/notion/{walk,blocks,crawl,prune}.go` | Walks, rendering, `CrawlAll`, `CrawlChanges`, `Prune` |
| `internal/bridge/{admin,settings,roots}.go`, `lexicons/network/habitat/bridge/listRoots.json`, `internal/pearserver/bridge_roots.go` | Settings change enqueues an access job; `ListRoots`; admin endpoint |
| `internal/bridge/{links,observer,kit_identity}.go` | `MethodOAuth`/`MethodAdmin`, account principals, `PutGuarded`/`DeleteGuarded`, `ResolveAny` |
| `internal/bridge/account_link.go`, `jobs.go` (teardown) | Host account-link flow, fenced teardown of links |
| `internal/pearserver/bridge_account_link.go`, `bridge_link_callback.go`, `routes.go`, `internal/atgrp/habitat.go` | XRPC handlers, `/bridge-link/callback`, `/bridge-link/confirm`, method grants |
| `lexicons/network/habitat/bridge/{startAccountLink,unlinkAccount,listAccountLinks,attestLink,removeLink}.json` | Account-link lexicons |
| `internal/bridge/bridgetest/oauth.go` | Fake source OAuth server |
| `internal/bridge/connectors/{slack,github}/identity.go` | `AccountLinker`, account-first resolution |
| `internal/bridge/{stream,readonly}.go`, `bridgetest/{connector,conformance}.go` | `Streamer`, `bridge_stream`, read-only kit, conformance |
| `internal/bridge/connectors/slack/{socket,events}.go`, `fake.go` | Socket Mode |
| `cmd/pear/components.go` | Registration |

---

# Part A: the `declared` access mode and the Notion connector

### Task 1: The Notion `API` and its HTTP client

**Files:** Create `internal/bridge/connectors/notion/{api,http,classify}.go`, tests alongside, `testdata/*.json`.

**Interfaces:**
- Consumes: phase 3 `source.Requester`, `source.Rule`, `source.DefaultRules`, `source.DoJSON`, `source.Page[T]`, `source.Budget`, `source.ErrorMapper`; `bridge.LimitPolicy`.
- Produces:

```go
type API interface {
    Me(ctx context.Context) (Bot, error)                                       // GET users/me
    Users(ctx context.Context, cursor string) (source.Page[User], error)       // GET users
    Search(ctx context.Context, q SearchQuery) (source.Page[Object], error)    // POST search
    Page(ctx context.Context, id string) (Page, error)                         // GET pages/{id}; ErrNotFound
    Database(ctx context.Context, id string) (Database, error)                // GET databases/{id}
    Blocks(ctx context.Context, id, cursor string) (source.Page[Block], error) // GET blocks/{id}/children?page_size=100
    QueryDataSource(ctx context.Context, id string, since time.Time, cursor string) (source.Page[Page], error) // POST data_sources/{id}/query, last_edited_time on_or_after, ascending
    Comments(ctx context.Context, blockID, cursor string) (source.Page[Comment], error)
    Download(ctx context.Context, url string, max int64) ([]byte, error)      // signed URL, no auth header; ErrTooLarge
}
type SearchQuery struct{ Filter string /* page | data_source */; Cursor string }
type Bot struct{ ID, WorkspaceID, WorkspaceName string }
type User struct{ ID, Type, Name, Email string; EmailVerified *bool }
type Parent struct{ Type, PageID, DatabaseID, DataSourceID, BlockID string; Workspace bool }
type Page struct{ ID, URL, Title string; Parent Parent; Properties map[string]Property; InTrash bool; CreatedTime, LastEditedTime time.Time; CreatedBy string }
type Database struct{ ID, Title, URL string; Parent Parent; DataSources []string; InTrash bool }
type Block struct{ ID, Type string; HasChildren bool; Text []RichText; File *FileRef; ChildTitle string; Raw json.RawMessage }
type FileRef struct{ Type /* file | external */, URL, Name string }
type Comment struct{ ID, ParentPageID, DiscussionID string; Text []RichText; CreatedBy string; CreatedTime time.Time }
type Object struct{ Object string; Page *Page; DataSource *DataSourceRef }
var ErrNotFound, ErrRestricted, ErrTooLarge error
func NewHTTPAPI(token, base string, client *http.Client, budget source.Budget, errs source.ErrorMapper) API
func Rules() []source.Rule
func limitPolicies() []bridge.LimitPolicy // one: "notion", prefix /v1/, 3/s burst 6; downloads unlimited except pauses
```

Classifier (first match wins, before `source.DefaultRules`): 429 `rate_limited` → `RateLimited` with `Retry-After`; 401 `unauthorized` → `ConfigFailure`; 403 `restricted_resource` → `ErrRestricted`; 404 `object_not_found` → `ErrNotFound`; 409, 500, 502, 503, 504 → `Retry`; 400 `validation_error` → `Fail`. **No rule ignores a 4xx silently** (assessments: Airbyte ignores 400 and 404, which would hide an unreadable root). Rich text renders to markdown (bold, italic, code, strike, links; user mentions as `@name`, page mentions as links).

Fixtures follow Notion's documented shapes: `users_me`, `users_p1` (person with email, person without, bot), `search_pages`, `search_data_sources`, `page`, `page_in_trash`, `database` (two data sources), `blocks_p1`/`_p2` (every rendered type, `child_page`, `child_database`, hosted `file`, `external` file, nested toggle), `query_data_source`, `comments`, `error_{rate_limited,unauthorized,not_found,restricted}`.

- [ ] **Step 1: Write failing tests:** `TestHeadersAndVersion` (`Notion-Version: 2025-09-03`, bearer token); `TestBlocksPaging`; `TestQueryDataSourceFilter` (body has `timestamp: last_edited_time`, `on_or_after`); `TestRateLimitedRetryAfter`; `TestUnauthorizedIsConfig`; `TestNotFoundAndRestrictedAreRootLevel`; `TestNo4xxIgnored` (every 4xx is an error, never an empty page); `TestTruncatedBodyRetried`; `TestRichTextToMarkdown`; `TestDownloadHasNoAuthHeader`.
- [ ] **Step 2:** `go test ./internal/bridge/connectors/notion/` Expected: FAIL (package missing).
- [ ] **Step 3:** Implement the signatures above; new code, nothing to port.
- [ ] **Step 4:** Run the same command. Expected: PASS.
- [ ] **Step 5:** Commit `notion: API client`.

### Task 2: `FakeAPI`, an in-memory workspace

**Files:** Create `internal/bridge/connectors/notion/fake.go`, `fake_test.go`, `contract_test.go`.

**Interfaces:**
- Produces: `type FakeAPI struct{...}` (mutex-guarded workspace), `var _ API = (*FakeAPI)(nil)`, `NewFakeAPI() *FakeAPI`, and

```go
func (f *FakeAPI) AddUser(u User)
func (f *FakeAPI) AddPage(id, parent, title string, blocks ...Block)  // parent "" = workspace
func (f *FakeAPI) AddDatabase(id, parent, title string, dataSources ...string)
func (f *FakeAPI) AddRow(dataSource, id, title string, props map[string]Property)
func (f *FakeAPI) Edit(id string, blocks ...Block)                    // bumps last_edited_time
func (f *FakeAPI) Move(id, newParent string); Trash(id string); Delete(id string)
func (f *FakeAPI) Grant(id string); Revoke(id string)                  // share/unshare with the integration; children follow
func (f *FakeAPI) AddComment(page string, c Comment)
func (f *FakeAPI) Fail(op, id string, err error)                       // op: blocks, page, query, comments, users
func (f *FakeAPI) SearchLag(n int)                                     // search omits the n most recent edits
func (f *FakeAPI) Calls() []Call                                       // recorded, for "no Blocks call" assertions
```

The integration sees a page only if it or an ancestor is granted; otherwise `ErrNotFound`, as Notion answers (a revoked page and a deleted page are indistinguishable). Search never returns pages the integration cannot see and lags by `SearchLag`. The contract test runs one scenario table against `NewHTTPAPI` on the fixture server and a seeded `FakeAPI`; results must be equal.

- [ ] **Step 1: Write failing tests:** `TestFakeGrantCoversChildren`; `TestFakeRevokedIs404`; `TestFakeSearchLags`; `TestFakeQuerySince`; `TestContractFakeMatchesHTTP`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `notion: an in-memory fake workspace`.

### Task 3: Connector shell, closed settings, users and the connection role

**Files:** Create `internal/bridge/connectors/notion/{connector,settings,users}.go`, tests alongside; modify `internal/bridge/settings.go` (accept `accessMode: declared`; the four values are `mirror`, `declared`, `org`, `admins`).

**Interfaces:**
- Consumes: Task 1-2; phase 1 `k.Roles()`, `k.Identity()`, `k.State()`; phase 3 settings-schema registration; phase 4 `Installer`, install steps.
- Produces:

```go
const Source = "notion"
const RootType syntax.NSID = "network.habitat.bridge.notion.root"
type Options struct{ NewAPI func(k *bridge.Kit) API; Now func() time.Time }
func New(o Options) bridge.Factory
type Settings struct {
    MaxDepth int  `json:"maxDepth,omitempty"` // block depth, default 8, max 20
    Comments bool `json:"comments"`           // default true
    Files    bool `json:"files"`              // default true
    Declared map[string]Declaration `json:"declared,omitempty"` // key: root id; an entry is what makes a root "declared"
}
type Declaration struct {
    Workspace bool     `json:"workspace,omitempty"` // the connection role: members with a Notion account
    Roles     []string `json:"roles,omitempty"`     // existing group role ids
    Members   []string `json:"members,omitempty"`   // DIDs or emails; exclusive with the two above
}
// Secret (writeOnly, top level, finding 302): token.
func (c *Connector) Source() string; SpaceTypes() []syntax.NSID; SettingsSchema() json.RawMessage; LimitPolicies() []bridge.LimitPolicy
func (c *Connector) Validate(ctx context.Context, k *bridge.Kit) []bridge.Check
func (c *Connector) syncUsers(ctx context.Context, k *bridge.Kit, api API) (bridge.Progress, error) // access lane
```

Behaviour:
- **Closed schema (S8).** `additionalProperties: false` at every level; `declared` has `propertyNames` `^[0-9a-f]{32}$`, `maxProperties` 1000; `roles` items `^[a-z-]{3,512}$`, at most 50; `members` at most 1000, each at most 320 bytes. Mixing `members` with `workspace` or `roles` is not expressible portably, so it is checked in `Validate` and in `SyncAccess` (Task 4).
- `LimitPolicies()` returns Task 1's `notion` policy (at least one, or the registry refuses the connector).
- **Access modes.** `declared` (default; set in the schema), `org` (every root with an entry is readable by the workspace role) and `admins` (nobody) are supported; `Validate` fails `mirror` with remedy "Notion cannot report who can read a page; declare audiences".
- Install steps: (1) create an internal integration with read content, read comments, read user information including email addresses, paste its secret (`Fields: token`); (2) share each top-level page or database to mirror with the integration; (3) declare who may read each root, in the connection's settings, **stating that anything restricted further inside Notion becomes readable by the declared audience**.
- `Validate` (read-only, each check with a remedy): `token` (`Me`), `user-emails` (a person with an email exists), `roots` (each declared root answers `Page` or `Database`; remedy lists those that 404: "share it with the integration"), `access-mode`, `declared` (every entry parses; none mixes `members` with roles; detail lists search candidates with no entry).
- **Obligation 10.** Identity `(Bot.ID, Bot.WorkspaceID)` in `k.State`; a change clears every checkpoint and `CrawlChanges` returns `ErrCursorExpired`; a different workspace is a `ConfigError`.
- `syncUsers` (access lane): role `members` via `k.Roles().Ensure`; every person user with an email (`EmailVerified == false` is not offered; absent is offered, Open question 3) resolved with `k.Identity().Resolve`; unresolved are `Watch`ed with tag `role` (normalized principal, finding 258; a value that does not normalize is skipped, finding 301). An error or an empty person list is an outage: return the error, change nothing. Bots and guests never hold the role.

- [ ] **Step 1: Write failing tests:** `TestValidateAllPass`; `TestValidateMirrorRefused`; `TestValidateUnsharedRoot` (remedy names "share it with the integration"); `TestValidateMixedDeclarationFails`; `TestSchemaIsClosed` (an unknown property and a malformed root key are rejected); `TestRegistryAcceptsConnector` (has a rate policy and a closed schema); `TestIdentityChangeResetsCursors`; `TestOtherWorkspaceIsConfigError`; `TestBotsNotInRole`; `TestEmptyUserListIsOutage`; `TestBadEmailSkippedNotFatal`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `notion: connector shell, closed settings and users`.

### Task 4: Declared audiences: `SyncAccess`, the settings change, the roots endpoint

**Files:** Create `internal/bridge/connectors/notion/{declared,access}.go`, tests alongside; `internal/bridge/roots.go` (+ test); `lexicons/network/habitat/bridge/listRoots.json`; `internal/pearserver/bridge_roots.go` (+ test). Modify `internal/bridge/admin.go` (+ test), `internal/pearserver/routes.go`, `internal/atgrp/habitat.go`.

**Interfaces:**
- Consumes: Task 3; phase 1 `k.Spaces().List/SetAudience`, `k.Fail`; phase 4 `Host.UpdateConnection`, admin method list `BridgeConfigureMethods`.
- Produces:

```go
// package notion
func audienceOf(ctx context.Context, k *bridge.Kit, mode string, d Declaration, workspaceRole bridge.RoleID) (bridge.Audience, error)
func (c *Connector) SyncAccess(ctx context.Context, k *bridge.Kit) (bridge.Progress, error)
func (c *Connector) IdentityChanged(ctx context.Context, k *bridge.Kit, ch bridge.IdentityChange) error // tag "role": syncUsers; tag "declared/<root>": one root
func (c *Connector) ListRoots(ctx context.Context, k *bridge.Kit) ([]bridge.RootInfo, error)

// package bridge
type RootInfo struct{ Key, Title, Kind, URL string; Reachable, Declared bool; Problem string }
type RootLister interface{ ListRoots(ctx context.Context, k *Kit) ([]RootInfo, error) }
func (h *Host) ListRoots(ctx context.Context, group syntax.DID, id ConnectionID) ([]RootInfo, error)
var ErrReadOnlyKit error
func (h *Host) readOnlyKit(conn Connection) *Kit // Validate's and ListRoots' kit; reuse phase 4's if it already has one and rename it to this
func (k *KitIdentity) ResolveDID(ctx context.Context, did syntax.DID) (Member, bool, error) // current member only
```

Behaviour:
- **Audience mapping** (`declared` mode): `Workspace` or `Roles` → `RoleAudience{Roles: [workspaceRole] + Roles}`; `Members` → `MemberAudience`, each DID through `ResolveDID`, each email through `Resolve`, unresolved emails `Watch`ed with tag `declared/<root>` (they grant nothing now); an empty entry → `MemberAudience{}` (nobody). A mixed declaration, or a role the group does not have (`SetAudience` returns `bridge.ErrUnknownRole`), yields `UnknownAudience{Reason}` and `k.Fail(Failure{ExternalID: "root/<key>", Reason: ...})`. `org` mode: entry exists → workspace role. `admins`: nobody.
- **`SyncAccess`** iterates `k.Spaces().List()` of `RootType`, not the declarations (content creates a space closed and queues this sync, which opens it). Per space: `Page` or `Database` for its root; reachable → `SetAudience(audienceOf(...))`; no entry in settings → `MemberAudience{}` (the declaration was removed: nobody now, deleted by the next prune); `ErrNotFound`/`ErrRestricted` → `UnknownAudience{"root not shared with the integration, or deleted"}` and `k.Fail(Failure{ExternalID: "root/<key>", ...})` so the pass is partial (S7) and the root shows as unhealthy; it keeps its current audience and its records. Runs `syncUsers` first. Always returns `Done`.
- `UpdateConnection` inserts a `bridge_access` job (unique per connection) **in the transaction that stores changed settings**, so a declaration change reaches `SyncAccess` without waiting for the cadence.
- `ListRoots`: declared roots with reachability, plus search candidates not declared (`Declared: false`), for the admin to choose from; it creates and ingests nothing. The query `network.habitat.bridge.listRoots {group, connection}` → `roots[]` joins `BridgeConfigureMethods` (admins). Declarations are written through phase 4's `updateConnection` `settings`; there is no second write path.

- [ ] **Step 1: Write failing tests:** notion `TestAudienceOfEachKind` (workspace, roles, members, empty, mixed → `UnknownAudience`); `TestMemberEntryByDIDOnlyIfMember`; `TestUnresolvedEmailWatchedAndGrantsLater` (`IdentityChanged` with tag `declared/<root>` adds the member); `TestSyncAccessOpensClosedSpace`; `TestRemovedDeclarationIsNobody`; `TestGoneRootKeepsAudience` (revoked root: audience unchanged, a failure row `root/<key>`, pass partial); `TestUnknownRoleIsUnknownAudience`; `TestOrgAndAdminsModes`; bridge `TestUpdateConnectionSettingsInsertsAccessJobInTx` (settings change and job commit together; a rolled-back update leaves no job); `TestListRootsAdminOnly`; `TestListRootsCreatesNothing`; `TestReadOnlyKitWritesRefused`; pearserver `TestListRootsHandler`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement; run `habitat-lexgen`.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `notion: declared audiences and the roots endpoint`.

### Task 5: Content: walks, rendering, crawls and prune

**Files:** Create `internal/bridge/connectors/notion/{walk,blocks,crawl,prune}.go`, tests alongside.

**Interfaces:**
- Consumes: Task 4; phase 1 `k.Records()`, `k.Items()` (`BeginGeneration`, `Touch`, `EndGeneration`), `k.State()`, `k.SliceDone()`, `k.Fail`, `k.Retries`, `k.Spaces().Create/Delete`.
- Produces:

```go
func (c *Connector) CrawlAll(ctx context.Context, k *bridge.Kit) (bridge.Progress, error)
func (c *Connector) CrawlChanges(ctx context.Context, k *bridge.Kit) (bridge.Progress, error)
func (c *Connector) Prune(ctx context.Context, k *bridge.Kit) (bridge.Progress, error)
func (c *Connector) walkRoot(ctx context.Context, k *bridge.Kit, api API, rootKey string, content bool) (walkResult, error)
func (c *Connector) renderPage(ctx context.Context, api API, id string, maxDepth int) (markdown string, files []FileRef, truncated bool, err error)
func (c *Connector) rootOf(ctx context.Context, k *bridge.Kit, api API, pageID string) (rootKey string, ok bool, err error) // nearest declared root up the parent chain, at most 64 hops
func (c *Connector) ensureRoot(ctx context.Context, k *bridge.Kit, rootKey, title string) (habitat_syntax.SpaceURI, error) // content lane; Create closed; the only way a root's space is made
```

Behaviour:
- **Only declared roots are walked** (an entry in `Settings.Declared`; search never authorizes). The first walk of a root creates its space with `ensureRoot` (closed; queues an access sync) **before any record** (obligation 1); a root's records are written only after its space exists.
- **Records.** Page → `bridge.document` (`title`, `text` markdown, `url`, `createdAt`, `updatedAt`, `origin.author` DID when the creator resolves); database → document with its title and data-source property names; rows are pages (properties as a key/value list, then body). Comments (setting `Comments`) → `bridge.message` with `thread = page/<id>`. Notion-hosted files ≤ 5 MiB are copied at crawl time (URLs expire in an hour); larger → document without blob and `k.Fail(Failure{ExternalID: "file/<id>", Reason: "too-large"})`; `external` files are links only. Depth beyond `MaxDepth` and more than 5,000 blocks per page mark the page `truncated`.
- **Nearest root wins.** A walk stops at a child that is itself a declared root; a page already walked in this run is not walked twice (links make a graph).
- **Moves (obligation 4).** A page whose root changed is deleted from the old space, then written to the new one; its readers are then the new root's declared audience (this is the stated behaviour of declared mode).
- **`CrawlAll`:** each declared reachable root in turn; per-root checkpoint `cp/full/<root>` (completed page ids, compact) so a `More` resumes; a page whose `last_edited_time` equals `k.State` `seen/<id>` is `Touch`ed without fetching blocks; returns `More` when `k.SliceDone()`; `Done` only when every root is walked, then the host sweeps (S2, S7). **Obligation 9:** a root that lists no children while it has items, or whose listing errors, is an outage: its items are `Touch`ed (kept), `k.Fail` is called, nothing is swept.
- **`CrawlChanges`:** first walks any declared root with no `walked/<root>` state (so a newly declared root fills within one cadence); then, per data source recorded under a declared root, `QueryDataSource(since = cursor − 10 min)`; then `Search(page)` newest first until `last_edited_time < cursor − 10 min`, each hit ingested only if `rootOf` finds a declared root; re-render changed pages and walk their direct children for new child pages. Cursor `cp/crawl/notion` saved only after the writes. Free-form trees have no true incremental pass (assessments); the daily prune catches the rest.
- **`Prune`** (content lane, daily): per declared root a complete structural walk (`content=false`); if the root's walk completed and is non-empty, delete items no complete walk reached and items whose page is `in_trash`. A root answering 404: first time record `prune/absent/<root>`, delete nothing; at the second consecutive prune delete its space ("delete when sure"; a 404 cannot tell deleted from un-shared). A space with no declaration entry is deleted at the next prune. A partial run (`k.Partial()`) deletes nothing (S7).

- [ ] **Step 1: Write failing tests:** `TestRenderBlocks` (table); `TestDepthCapTruncates`; `TestChildPagesAreSeparateDocuments`; `TestNearestRootWins`; `TestDatabaseRowsAsDocuments`; `TestCommentsAsMessages`; `TestHostedFileCopiedAtCrawl`; `TestFileOverCapFailure`; `TestUnchangedPageNotRefetched` (second `CrawlAll` makes no `Blocks` calls for unchanged pages); `TestFullCrawlResumesAfterMore`; `TestEmptyRootIsOutage` (nothing swept, failure recorded); `TestIncrementalFromDataSource`; `TestNewDeclaredRootWalkedByCrawlChanges`; `TestUndeclaredRootNeverIngested` (granted page, no entry: no space, no record); `TestSearchHintOutsideRootsIgnored`; `TestNoRecordBeforeSpace`; `TestMovedPageTakesDeclaredAudience` (page moved from root R1, audience `{ana}`, to R2, audience `{bo}`: gone from R1's space first, then in R2's; bo reads it, ana does not); `TestContentCreatesSpaceClosed` (before `SyncAccess`, nobody reads; after, the audience reads); `TestPruneDeletesUnreachedPages`; `TestPruneKeepsPageReachedFromOtherRoot`; `TestPruneRoot404TwiceDeletes`; `TestPruneUndeclaredRootDeleted`; `TestPrunePartialDeletesNothing`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `notion: walk declared roots into documents; prune`.

### Task 6: Conformance and registration

**Files:** Create `internal/bridge/connectors/notion/{harness,conformance}_test.go`; modify `cmd/pear/components.go`, `cmd/pear/pear_test.go`.

**Interfaces:**
- Produces: `func TestNotionConforms(t *testing.T)` running phase 1's `RunConformance` with a `Harness` over `FakeAPI`. Mapping: `AddScope(id, orgWide, emails...)` → a workspace-level page granted to the integration plus a declaration written through `Host.UpdateConnection` (`workspace: true` when `orgWide`, else `members: emails`); users are created on first mention; seeded with `ana@`, `bo@`. `SetScopeMembers` → rewrite the declaration; `BreakScopePermissions` → declare `roles: ["no-such-role"]`; `RemoveScope` → `Revoke`; `AddItem` → child page; `BreakItem` → `Fail("blocks", id, ...)`; `MoveItem` → `Move` under the other root; `BreakScopeListing` → `Fail("blocks", root, ...)`. Notion has no push surface, so push subtests do not apply.
- Registration: `bridge_connector` accepts `notion` and registers `notion.New(notion.Options{NewAPI: httpAPIOver(outboundClient, "https://api.notion.com/v1/")})`; absent → `ErrUnknownSource`; a Notion connection created without `accessMode` stores `declared`.

- [ ] **Step 1:** Write the harness; run `go test ./internal/bridge/connectors/notion/ -run TestNotionConforms` with `HABITAT_TEST_PGURL`. Expected: every phase 1-4 subtest PASS (fix the connector, never the suite).
- [ ] **Step 2: Write failing tests** `TestBridgeConnectorFlagRegistersNotion`, `TestNotionDefaultsToDeclared`; run `go test ./cmd/pear/` Expected: FAIL.
- [ ] **Step 3:** Implement registration.
- [ ] **Step 4:** Run `go test ./internal/... ./cmd/pear/` (Docker tests excluded) and the migration check. Expected: PASS.
- [ ] **Step 5:** Commit `notion: conformance and flagged registration`.

---

# Part B: account links by signing in to a source

Lessons carried in as steps: the callback links nothing (finding 213); the confirm's write holds the connection row (273); teardown deletes the source's links unconditionally and fenced (273, 274); principals normalized everywhere (258, 275, 301); one connection per (group, source) and links keyed by it (260); the ensure-identity-space step is its own transaction (299); `PutGuarded`/`DeleteGuarded` exist because the link store owns its transaction (300).

### Task 7: Account principals and guarded link writes

**Files:** Modify `internal/bridge/links.go`, `observer.go`, `kit_identity.go`, `jobs.go` (teardown), `store.go` (+ tests: `links_test.go`, `observer_test.go`, `lock_order_test.go`, `kit_identity_test.go`).

**Port from PR #1838:** `links.go` (`PutGuarded`, `DeleteGuarded`, `DeleteIfSubject`, `ForSubject`, `Lookup`, `NormalizePrincipal`), `observer.go`'s account handling, `kit_identity.go`'s `ResolveAny`, and the teardown loop in `jobs.go` (account links), **changed**: the guard is the content lane's lease check (`k.checkFence`) instead of the old connection-row fence; the `indexed()` methods are `oidc`, `domain`, `oauth` and `admin`.

**Interfaces:**
- Produces:

```go
const (MethodOAuth Method = "oauth"; MethodAdmin Method = "admin")
func (s *LinkStore) PutGuarded(ctx context.Context, l Link, guard func(ctx context.Context, tx *gorm.DB) error) error
func (s *LinkStore) DeleteGuarded(ctx context.Context, group syntax.DID, p Principal, guard func(ctx context.Context, tx *gorm.DB) error) error
func (s *LinkStore) DeleteIfSubject(ctx context.Context, group syntax.DID, p Principal, subject syntax.DID) (bool, error)
func (s *LinkStore) ForSubject(ctx context.Context, group, did syntax.DID) ([]LinkRow, error)
func (i *KitIdentity) ResolveAny(ctx context.Context, ps ...Principal) (Member, Principal, bool, error) // first match in order
```

Behaviour:
- A `Principal{Kind: PrincipalAccount, Source, Value}` links only with method `oauth` or `admin` (`ErrInvalidLink` otherwise); `oidc` and `domain` carry emails only. `NormalizePrincipal` lowercases emails and sources and trims values; `LinkKey`, `Put*`, `Delete*`, `Watch`, `Unwatch`, `IdentityChange.Principal` and every lookup go through it.
- The guard runs inside the link store's transaction **before** the identity repo's lock; it takes the connection row `FOR SHARE` (Postgres; SQLite has one writer). The order is connection row, then group/identity repo; `EnsureIdentitySpace` is its own earlier transaction (finding 299). Update the lock-order table in `lock_order_test.go` accordingly.
- A link write or delete that changes who a principal resolves to (row added, removed, or subject replaced) inserts one `bridge_identity` job (access lane) in the same transaction; a re-attestation to the same subject inserts nothing. A principal moving from member A to B is one job; the connector's `IdentityChanged` re-evaluates the principal's grants as a whole, so A's access ends in the same pass that gives B's (Task 11 tests it).
- **Teardown (content lane):** list the group's account links of the connection's source from `identity_links` and `DeleteGuarded` each with the content lease check as guard, **unconditionally** (not only the removing member's), so the next connection to that source, possibly another tenant, inherits none.
- `Watch` and `Resolve` treat a principal that does not normalize the same way: `Watch` ignores it, returns nil (finding 275).

- [ ] **Step 1: Write failing tests:** `TestAccountLinkRequiresOAuthOrAdminMethod`; `TestNormalizedAcrossCase` (`email:Ana@Acme.test` link, watch and change event all meet at one key); `TestPutGuardedGuardFailureWritesNothing`; `TestDeleteIfSubjectOnlyIfStillMine`; `TestLinkMoveInsertsOneIdentityJob`; `TestSameSubjectReattestInsertsNothing`; `TestResolveAnyOrder`; `TestWatchIgnoresUnnormalizablePrincipal`; `TestTeardownDeletesAllSourceLinks` (links by two members and of another source: only this source's go; a fenced-out teardown deletes none, finding 274); `TestConfirmRacesRemoval` (**Postgres**: the guard holds the row, a concurrent `RemoveConnection` waits, then teardown finds the link and deletes it); `TestLockOrderLinkWrite`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Port and change as above.
- [ ] **Step 4:** Run (both dialects). Expected: PASS.
- [ ] **Step 5:** Commit `identity: account links, guarded writes, fenced teardown`.

### Task 8: The host's account-link flow

**Files:** Create `internal/bridge/account_link.go`, `account_link_test.go`, `internal/bridge/bridgetest/oauth.go`, `oauth_test.go`; modify `internal/bridge/connector.go` (`AccountLinker`), `host.go` (`WithAccountLinking`).

**Port from PR #1838:** `account_link.go` and `bridgetest/oauth.go` (the fake source OAuth server, finding 214) **unchanged except** the guard (`holdLinkTarget` locks the connection row `FOR SHARE` and rechecks enabled and not removed) and the lane checks.

**Interfaces:**
- Produces:

```go
type AccountLinker interface {
    LinkOAuth(ctx context.Context, env LinkEnv) (*oauth2.Config, error) // host sets RedirectURL, state, PKCE
    Whoami(ctx context.Context, env LinkEnv, client *http.Client) (LinkedAccount, error) // ExternalID is the id the connector uses in account principals
}
type LinkedAccount struct{ ExternalID, Name string }
type LinkEnv struct{ Connection ConnectionID; Group syntax.DID; Source string; Settings Settings /* + Credentials(ctx, out) */ }
func (h *Host) WithAccountLinking(o LinkFlowOptions) *Host
func (h *Host) StartAccountLink(ctx, group, member syntax.DID, conn ConnectionID) (authURL string, err error)
func (h *Host) CompleteAccountLink(ctx, state, code string) (*PendingLink, error) // writes nothing
func (h *Host) ConfirmAccountLink(ctx, token string) (LinkRow, error)
func (h *Host) CancelAccountLink(ctx, token string) error
func (h *Host) UnlinkAccount(ctx, group, member syntax.DID, conn ConnectionID) error
func (h *Host) AccountLinks(ctx, group, member syntax.DID) ([]LinkRow, error)
var ErrLinkingNotSupported, ErrLinkFlowNotFound, ErrLinkFailed, ErrNotLinked, ErrNotMember, ErrConnectionDisabled error // four distinct outcomes at least (finding 218)
```

Behaviour: the flow state (10 minutes) and the pending link (10 minutes) are in separate keyval namespaces, each consumed on first read, so a state is never a token (finding 213); `CompleteAccountLink` stores only the source's account id and name, never the source's token. `ConfirmAccountLink` re-runs every start-time check, then `PutGuarded` a `MethodOAuth` link for `(group, source, account)` to the member, **replacing any earlier link of the account whatever its method** (proof of owning the source account beats an admin's assertion and an earlier member's link). `UnlinkAccount` deletes only the member's own links of that source via `DeleteIfSubject` (finding 216); a former member may unlink. A connector's OAuth client id and secret are its own settings (finding 215), optional; without them `LinkOAuth` returns `ErrLinkingNotSupported`.

- [ ] **Step 1: Write failing tests** (against `bridgetest.OAuthServer`): `TestCompleteWritesNoLink` (after `CompleteAccountLink` `Lookup` finds nothing); `TestConfirmWritesOAuthLink`; `TestStateAndTokenSingleUse`; `TestStateNotUsableAsToken`; `TestConfirmReChecksMembership` (member left between start and confirm → `ErrNotMember`, nothing written); `TestConfirmDisabledConnection`; `TestRelinkReplacesAdminLink`; `TestUnlinkDoesNotDeleteTakenOverLink`; `TestUnlinkByFormerMember`; `TestFlowExpires`; `TestNoLinkerIsNotSupported`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Port and change as above.
- [ ] **Step 4:** Run with `HABITAT_TEST_PGURL`. Expected: PASS.
- [ ] **Step 5:** Commit `bridge: link a source account by signing in`.

### Task 9: Routes, consent page and lexicons

**Files:** Create/modify `lexicons/network/habitat/bridge/{startAccountLink,unlinkAccount,listAccountLinks}.json`, `internal/pearserver/bridge_account_link.go`, `bridge_link_callback.go` (+ tests `bridge_account_link_test.go`), `routes.go`, `internal/atgrp/habitat.go`, `internal/bridge/store.go` (`ConnectionsOfGroup`, finding 221).

**Port from PR #1838:** the three lexicons, `bridge_account_link.go` and `bridge_link_callback.go` as they stand (these already implement the consent split of finding 213), and the route table, **plus** the points below.

Behaviour:
- Routes: XRPC `network.habitat.bridge.{startAccountLink,unlinkAccount,listAccountLinks}` (member methods; added to `MemberMethods`); `GET /bridge-link/callback`; `POST /bridge-link/confirm`.
- **The callback links nothing.** It completes the sign-in and renders a consent page naming the **source account** (name and id), the **member** (handle from the hive-first directory, else the DID with wording that no name is available, finding 220) and the **group** (its name). The page is served with `X-Frame-Options: DENY`, `Content-Security-Policy: frame-ancestors 'none'`, `Cache-Control: no-store`. Code, state and token are never logged. `error=` on the callback shows a final page.
- `POST /bridge-link/confirm` takes `token` and `action` (`confirm` or `cancel`) as a form; any other method is 405; the single-use token is the CSRF proof. Errors map to distinct statuses (not a member, connection disabled, flow not found, failed; finding 218).
- Existing groups gain the three member methods **per method, only those missing** (finding 219): re-running the builtin grant must not give back a method an admin removed.
- Handler queries run on Postgres as well as SQLite (finding 222).

- [ ] **Step 1: Write failing tests:** `TestCallbackLinksNothing` (full sign-in against the fake OAuth server: no link row, page contains the source account, the member's handle and the group's name); `TestCallbackNamesDIDWhenNoHandle`; `TestConfirmRequiresPost` (GET and PUT → 405, no link); `TestConfirmPostWritesLink`; `TestConfirmPageHeaders` (frame-ancestors none, no-store); `TestCallbackProviderErrorShowsFinalPage`; `TestCodeStateTokenNotLogged` (captured logs); `TestLinkErrorStatusesDistinct`; `TestStartRequiresMember`; `TestAddedMethodsDoNotRegrantRemoved` (an admin removed `unlinkAccount` from the member role; the migration appends only the missing methods).
- [ ] **Step 2:** `go test ./internal/pearserver/ ./internal/atgrp/` with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Port, add the missing pieces; run `habitat-lexgen`.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `pearserver: account link routes with a consent step`.

### Task 10: Admin-attested links

**Files:** Create `lexicons/network/habitat/bridge/{attestLink,removeLink}.json`; modify `internal/bridge/links.go` (+ test), `internal/pearserver/bridge_account_link.go` (+ test), `internal/pearserver/routes.go`, `internal/atgrp/habitat.go`. (Member claims are not in this phase; Open question 4.)

**Interfaces:**
- Consumes: Task 7 link store; `atgrp.Store` role checks; phase 4 `BridgeConfigureMethods`.
- Produces:

```go
var ErrLinkProven, ErrNotAdmin error
func (s *LinkStore) AttestAdmin(ctx context.Context, group, admin, subject syntax.DID, p Principal) error
func (s *LinkStore) RemoveAdminLink(ctx context.Context, group syntax.DID, p Principal) error // only method admin; ErrNotLinked otherwise
```

Behaviour: `admin` must hold the group's admin role now; `subject` must be a current member; an existing link of `p` by `oidc`, `oauth` or `domain` → `ErrLinkProven` (**admin links fill gaps only**; proof beats assertion). The link records `attestedBy`; the observer indexes an `admin` link only when `attestedBy` is present. Procedures `network.habitat.bridge.attestLink {group, subject, identity}` and `removeLink {group, identity}` join `BridgeConfigureMethods`. A member-written `oauth` link later replaces an admin link (Task 8).

- [ ] **Step 1: Write failing tests:** `TestAttestAdminWritesLinkAndIdentityJob`; `TestAttestAdminRequiresAdmin`; `TestAttestAdminRefusesProvenLink` (existing `oauth` link unchanged); `TestAttestAdminSubjectMustBeMember`; `TestRemoveAdminLinkOnlyAdminMethod`; `TestObserverIgnoresAdminWithoutAttestedBy`; `TestAttestLinkRequiresConfigure` (pearserver).
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement; run `habitat-lexgen`.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `identity: admin-attested account links`.

### Task 11: Slack and GitHub resolve by account link first

**Files:** Modify `internal/bridge/connectors/slack/{identity,connector}.go`, `internal/bridge/connectors/github/{identity,connector}.go`, their settings schemas, `fake.go` files, and tests alongside.

**Interfaces:**
- Consumes: Tasks 7-8; phase 4 `principals(u)` and phase 5 `principals(p)` (account first, then emails); `k.Identity().ResolveAny`.
- Produces: `func (c *Connector) LinkOAuth(ctx, env bridge.LinkEnv) (*oauth2.Config, error)` and `Whoami(ctx, env, client)` on both connectors; Slack settings gain `clientId` (plain) and `clientSecret` (writeOnly), GitHub's `clientId` already exists with `clientSecret` writeOnly.

Behaviour:
- **Slack:** "Sign in with Slack" (OpenID Connect): `https://slack.com/openid/connect/authorize`, `https://slack.com/api/openid.connect.token`, scopes `openid profile`; `Whoami` calls `openid.connect.userInfo` and returns `ExternalID = "<team_id>:<user_id>"` (the principal value of phase 4); a `team_id` other than the connection's → `ErrLinkFailed`.
- **GitHub:** GitHub App user-to-server OAuth, no scopes; `Whoami` is `GET /user`, `ExternalID` the numeric id as a string.
- Resolution order in both: `ResolveAny(account, email...)`, so an account link wins over an email; an account principal is always `Watch`ed so a later link grants through `IdentityChanged` without a sync. Slack offers an email only when confirmed (phase 4 rule), so a hidden or unconfirmed email resolves only through a link.
- `IdentityChanged` (tag `user/<id>`) re-evaluates that user's role and channel or repository grants as a whole: a link moving from member A to B ends A's access and starts B's in the same pass, narrowing first within it.

- [ ] **Step 1: Write failing tests:** slack `TestAccountLinkResolvesHiddenEmailUser`; `TestAccountLinkBeatsEmail` (email matches ana, link says bo → bo); `TestLinkMoveRevokesOldMemberAtOnce` (private channel readable by A through the link; link moved to B; after the identity job A cannot read and B can, no sync run); `TestWhoamiOtherTeamRefused`; `TestLinkingWithoutClientIsNotSupported`; github `TestAccountLinkGrantsCollaboratorWithoutSync` (phase 5's `LinkGrantsWithoutSync` through the real flow); `TestWhoamiIsNumericID`; `TestPublicProfileEmailStillNeverUsed`; both `TestConformsWithAccountLinks` (conformance harness writes `oauth` links through `Host` instead of using emails).
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `slack, github: link source accounts and resolve by link first`.

---

# Part C: `Streamer`

### Task 12: `Streamer`, the `bridge_stream` job and the read-only kit

**Files:** Create `internal/bridge/stream.go`, `stream_test.go`, `readonly.go`; modify `internal/bridge/connector.go` (interface), `kit.go` (the read-only flag, checked in the one `write` helper), `jobs.go` (schedule, teardown), `host.go`, `bridgetest/{connector,conformance}.go`.

**Interfaces:**
- Consumes: phase 3 `Event`, `bridge_events`, `StoreEvents`, `EventArgs`, the inbox cap error `ErrInboxFull`, `Host.readOnlyKit` and `ErrReadOnlyKit` (Task 4); phase 1 `Credentials().Refresh`, `Limiter`.
- Produces:

```go
type Streamer interface {
    // Returns when ctx ends or the connection is lost. emit returns nil only after the
    // event row is committed, so the connector acknowledges to the source after it is durable.
    Stream(ctx context.Context, k *Kit, emit func(Event) error) error
}
type StreamSelector interface{ StreamEnabled(s Settings) bool } // optional: a connector that streams only when configured
type StreamArgs struct{ Connection ConnectionID } // kind "bridge_stream", queue "bridge_stream", unique by args across pending, available, running, scheduled, retryable
var ErrConnectionGone error // emit after the connection was removed, disabled or paused
```

Behaviour:
- **Own queue** `bridge_stream`, 50 workers: a stream holds a worker for its life, so on `bridge_access` a handful would starve every permission sync (finding 175). Connections beyond the limit wait in the queue and run on polling; nothing depends on a stream (polling is the baseline).
- **One per connection, across processes.** `bridge_schedule` inserts `StreamArgs` for every enabled, unpaused connection whose connector is a `Streamer` (and `StreamEnabled`); River uniqueness keeps one row. The job never inserts itself: a finished slice or a failed stream `JobSnooze`s (finding 60), so the unique row stays.
- **Read-only kit.** Every kit write (`Spaces`, `Records`, `Items`, `State` writes, `Members`, `Roles`, `Identity.Watch`, `Fail`, `MarkPartial`) returns `ErrReadOnlyKit` from the one write helper; allowed: `Credentials().Get`, `Credentials().Refresh` (compare-and-swap, never a fenced `Set`, finding 286), `Config()`, `Limiter()`, `State().Get`. A stream takes neither lane's lease and never writes the connection row.
- **`emit(e)`** validates as phase 3's endpoint does, then in **one transaction**: `FOR SHARE` on the connection row (removed, disabled or paused → `ErrConnectionGone`), `StoreEvents`, `InsertTx(EventArgs)` (the access-lane `bridge_event` job drains the inbox exactly as for a webhook). A duplicate dedupe key returns nil; a full inbox returns `ErrInboxFull`, which ends the stream (the host backs off). The event job, not the stream, does the work, in the access lane.
- **Slices and restarts.** Run `Stream` under a 30-minute child context; then snooze 0 and run again. `Stream` returning an error snoozes with backoff 1 s doubling to 5 min, the failure count in `bridge_state` key `host/stream/failures` (host bookkeeping, unfenced), reset after a stream that ran 5 minutes. A `ConfigError` snoozes 15 minutes and sets the connection's stream health to `config` for the admin. The worker's timeout exceeds the slice (River's one-minute default must not apply).
- **Pause, removal, disable, lease loss.** The worker re-reads the connection every 30 s and cancels `Stream`'s context if it is removed, disabled, paused, or no longer wants a stream; the job then completes without re-snoozing (the next schedule tick restarts it after resume). Removal's teardown deletes the connection's `bridge_events` rows after the removal commits; any `emit` after that is `ErrConnectionGone`. Losing a lane lease changes nothing for a stream (it holds none). Two streams for one connection (a worker presumed dead that is alive) are harmless: dedupe keys make the second's events no-ops.
- Reference connector: `bridgetest` fake gains a `Streamer` fed by a `StreamHarness` surface (`StreamEvent(Event)`), so the suite runs push through `emit`.

- [ ] **Step 1: Write failing tests:** `TestEmitStoresAndEnqueuesInOneTx` (rolled-back store leaves no job; returns only after commit); `TestEmitDuplicateIsNil`; `TestEmitAfterRemovalRefused` (**Postgres**: emit racing `RemoveConnection` is serialized on the row; none stored afterwards); `TestStreamKitIsReadOnly` (`Records().PutDocument`, `State().Put`, `Identity().Watch` and `Fail` from inside `Stream` → `ErrReadOnlyKit`; `Credentials().Refresh` works); `TestStreamRestartsWithBackoff` (fails twice → snooze 1 s then 2 s; a 5-minute run resets); `TestStreamSliceSnoozesNotInserts`; `TestStreamStopsOnPause` (cancelled within one re-read interval; no event after); `TestStreamStopsOnRemove`; `TestResumeRestartsStream`; `TestOneStreamAcrossClients` (**Postgres**: two queue clients, two schedule ticks, `Stream` runs once concurrently); `TestDuplicateStreamsDedupe`; `TestStreamUsesOwnQueue` (job's queue is `bridge_stream`); conformance `StreamEventHandledLikeWebhook` (an emitted event reaches `HandleEvent` once, in the access lane, and a revoked member loses access without a sync), `StreamAckAfterDurable`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement; no migration unless phase 3's `bridge_events` lacks a `connection` index for teardown (check with the migration diff).
- [ ] **Step 4:** Run (both dialects where the package allows). Expected: PASS.
- [ ] **Step 5:** Commit `bridge: held-open streams into the inbox`.

### Task 13: Slack Socket Mode

**Files:** Create `internal/bridge/connectors/slack/socket.go`, `socket_test.go`, `testdata/socket_*.json`; modify `slack/events.go` (one shared parser), `slack/connector.go`, `slack/api.go` (`OpenSocket`), `slack/http.go`, `slack/fake.go`, `slack/conformance_test.go`; the install steps and `Validate`.

**Interfaces:**
- Consumes: Task 12; phase 4 `Settings`, credentials (`botToken`, `appToken`), `HandleEvent`, `VerifyEvent`, `limitPolicies`.
- Produces:

```go
func (c *Connector) Stream(ctx context.Context, k *bridge.Kit, emit func(bridge.Event) error) error
func (c *Connector) StreamEnabled(s bridge.Settings) bool // Settings.SocketMode, default true
// API gains: OpenSocket(ctx context.Context) (wsURL string, err error)   // apps.connections.open with the app-level token (connections:write)
type Envelope struct{ EnvelopeID, Type, Reason string; Payload json.RawMessage }
type SocketConn interface{ Read(ctx context.Context) (Envelope, error); Ack(ctx context.Context, envelopeID string) error; Close() error }
type Dialer interface{ Dial(ctx context.Context, wsURL string) (SocketConn, error) }
func NewWebsocketDialer() Dialer // gorilla/websocket; Options.Dialer defaults to it
func eventsOf(body []byte) ([]bridge.Event, error) // the one parser VerifyEvent and Stream share
```

Behaviour:
- **Same events, same handler.** An `events_api` envelope's `payload` is the Events API callback body, so `eventsOf(payload)` yields the same `Event{DedupeKey: event_id, Kind: event.type, Scope: channel, Payload}` that `VerifyEvent` produces for a webhook; `HandleEvent` is unchanged. If phase 4's `VerifyEvent` builds its events inline, extract them into `eventsOf` here.
- **Loop.** `OpenSocket` → `Dial` → read envelopes. `hello`: note. `events_api`: `emit` every event, **then** `Ack` the envelope (`{"envelope_id": id}`); if `emit` errors, do not ack and return the error (Slack redelivers; dedupe makes it a no-op). `slash_commands` and `interactive`: ack, ignore. `disconnect` with reason `refresh_requested` or `warning`: open a fresh connection and carry on inside `Stream` (no host backoff); `link_disabled`: return a `ConfigError`. A read error or an `apps.connections.open` failure returns the error (the host backs off). `invalid_auth` and `token_revoked` on open are `ConfigFailure` through the classifier. The read loop sets a read deadline and answers pings (gorilla default pong handler).
- **Pacing.** `limitPolicies()` gains `slack-socket-open` (prefix `apps.connections.open`, one request per 30 s, burst 2) so a reconnect loop cannot hammer Slack.
- **Settings and install.** `Settings.SocketMode bool` (default true, schema default). When on, install step "Request URL for events" is omitted and the app manifest carries `socket_mode_enabled: true` (the app-level token step, `connections:write`, stays); when off, the events URL path of phase 4 is used and `Stream` is not run. `Validate` gains check `socket` (when on): `OpenSocket` succeeds, remedy "create an app-level token with connections:write and paste it". Webhooks keep working when both are on (dedupe by `event_id`).
- Fake: `FakeAPI.Events(on)` produces socket envelopes through a `FakeSocket` dialer, with `Disconnect(reason)` and `DropAcks()` controls.

- [ ] **Step 1: Write failing tests:** `TestDialerReadsEnvelopesAndAcks` (an `httptest` websocket server sends hello and an `events_api` envelope, receives the ack with the same id); `TestAckAfterEmit` (emit blocks on a gate; no ack is written until it returns nil; an erroring emit gets no ack); `TestSocketEventEqualsWebhookEvent` (same body through `Stream` and `VerifyEvent` gives equal events); `TestRefreshRequestedReconnectsWithoutBackoff`; `TestLinkDisabledIsConfigError`; `TestOpenInvalidAuthIsConfigFailure`; `TestOpenIsRateLimited` (policy applies); `TestInstallStepsOmitEventsURLInSocketMode`; `TestValidateSocketCheck`; `TestStreamDisabledWhenSocketModeOff`; `TestSlackConformsOverSocket` (phase 4's push subtests run through `Stream` with the events URL unreachable: edits, deletes and a member leaving a private channel converge).
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement; `go mod tidy` is known to fail on this tree (finding 284), so add no new module (`gorilla/websocket` is already required).
- [ ] **Step 4:** Run `go test ./internal/bridge/... ./cmd/pear/`. Expected: PASS.
- [ ] **Step 5:** Commit `slack: Socket Mode through the stream job`.

---

## Verified only against fixtures

**Notion** is verified only against hand-written fixtures and the fake: response shapes for API version `2025-09-03` (data sources), block types, error codes, rate limiting, search incompleteness and lag, 404 for un-shared pages, `in_trash`, file URL expiry. Before enabling for a real customer, check against a real workspace: (1) whether granting a page grants its children, and whether a whole teamspace can be granted in one step; (2) `person.email` and whether an `email_verified` flag exists; (3) `databases/{id}` lists data sources and `data_sources/{id}/query` filters on `last_edited_time`; (4) how far search lags in practice; (5) whether `last_edited_time` changes for comments and nested-block edits; (6) 404 versus 403 `restricted_resource` for a page the integration lost; (7) the 3 requests per second average and `Retry-After`.

**Slack Socket Mode** is verified only against the fake socket and recorded envelopes: the `apps.connections.open` response, envelope shapes (`hello`, `events_api`, `disconnect` reasons), the ack format and the three-second ack window, `retry_attempt` redelivery of unacked events, ping and pong timing, and the open rate limit. Check against a real app: that an event not acked is redelivered and still carries the same `event_id`, how often Slack asks for a refresh, and that two concurrent connections for one app both receive events.

The account-link flow is verified against the fake OAuth server only; Slack's OpenID claim names (`https://slack.com/team_id`, `https://slack.com/user_id`) and GitHub's user-to-server flow are unverified.

## Open questions

1. **Finding 260 (owner decision):** keep one connection per (group, source) with links keyed by (group, source), as ported, or put the tenant in the principal and allow several. This plan keeps the limit.
2. **Declared audiences live in the Notion connector's settings**, not a host column, and are exclusive: workspace role and group roles, or members, never both (two policy kinds). Mixed is refused as unknown. Confirm.
3. **Notion emails are offered to the resolver unless explicitly unverified** (no `email_verified` flag is known). Confirm that `domain` resolution should apply to them.
4. **Not in this phase:** member claims (`network.habitat.identity.claim`; the design marks them "later"), and Notion webhooks and the verification handshake (targeted runs are deferred, so a webhook could only hint at the next poll). Say if either should return.
5. **A gone root keeps its audience** (`UnknownAudience`) until a second prune confirms it is gone, per the brief; the cost is that content stays readable by the declared audience for up to two days after an admin un-shares a root in Notion.
