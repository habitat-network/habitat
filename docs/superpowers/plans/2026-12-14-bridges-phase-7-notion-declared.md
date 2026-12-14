# Bridges phase 7: `declared` access, admin identity links, and the Notion connector — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking. Use the repo's `go-tdd` skill for every Go task.

**Goal:** First, the host gains the `declared` access mode: for sources that cannot report permissions, an admin states each root scope's audience (the connection role, an existing group role, a list of members, or nobody), a root with no declaration is readable by nobody, and the kit applies declarations narrow-first like any other policy. Second, a small identity addition: admins can attest a link (`admin` method) where no proof exists, and members can claim an external identity for an admin to approve. Third, a Notion workspace is mirrored through an internal integration: one space per declared root (a page or database the integration was granted), every page under it as a `bridge.document`, comments as `bridge.message`, kept current by a sweep of data sources and search hints, pruned by complete walks, with webhooks as optional hints. This is **not** permission mirroring and is presented to admins as declared audiences.

**Architecture:** `declared` is host data: a `declared` JSON column on `bridge_connections`, validated by the host, edited through phase 4's `updateConnection`, read through `k.Config().Declared(rootKey)`, and applied by one kit helper (`k.ApplyDeclared`) so every connector that supports it gets the same narrow-first behaviour. Admin links extend phase 2's link records and observer. Package `internal/bridge/connectors/notion` holds a `Connector` built on an interface-level client `API` with an `httpAPI` (standard library through `source.Requester`) and a `FakeAPI`.

**Tech Stack:** Go, GORM (both dialects), `habitat-lexgen`, `net/http`, `net/http/httptest`, `crypto/hmac`, phase 3 `internal/bridge/source`, River via `internal/jobs`, testify.

**Spec:** `docs/superpowers/specs/2026-12-07-external-bridges-design.md` ("Findings from the connector assessments" — `declared`; "What each connector must do" obligation 8; "Identity" — `admin` method and `network.habitat.identity.claim`); `docs/superpowers/specs/2026-12-11-bridge-connector-assessments.md` ("Notion", "How Diderot does it" items 3, 5, 6). Builds on phases 1–3, phase 2's link store and observer, phase 4 Task 1 (install steps, admin methods, `KeepSpace`, `UnreadableScopeIsSkipped`, the `bridge_connector` flag).

## Global Constraints

- **No real Notion workspace is available.** Every Notion behaviour is built against `type API interface` in the connector package. `httpAPI` is tested only with `httptest` servers replaying hand-written JSON fixtures under `internal/bridge/connectors/notion/testdata/` that follow Notion's documented shapes for API version `2025-09-03` (data sources). The conformance suite runs against `FakeAPI`. See "Verified only against fixtures".
- **Declared audiences grant only what the admin wrote.** A root with no declaration, an invalid declaration, or a declaration naming a role that does not exist is readable by nobody. Member entries resolve through `k.Identity` (host rule 2); a DID entry grants only while it is a current member. The kit never adds a role or member the declaration did not name.
- **Search never authorizes ingestion** (Diderot). Notion search is used only to list candidate roots for the admin and as a hint of changed pages; a page is ingested only when a walk from a declared root reaches it, or its parent chain leads to one.
- **A page belongs to its nearest declared root.** A walk stops at a child page or database that is itself a declared root.
- **Notion cannot report permissions.** `accessMode: mirror` is refused by `Validate` for Notion; `declared` (default for Notion), `org` (every declared root readable by the connection role) and `admins` are supported.
- **Admin links fill gaps only.** An `admin` attestation is refused when the identity already has an `oidc`, `oauth` or `domain` link; proof beats assertion.
- Notion API: `https://api.notion.com/v1/`, headers `Authorization: Bearer <token>`, `Notion-Version: 2025-09-03`. Average 3 requests per second per integration.
- Space type `network.habitat.bridge.notion.root`; space key = the root's Notion id (32 hex, dashes removed, lowercase). Item external ids: `page/<id>`, `database/<id>`, `comment/<id>`, `file/<block id>`.
- Default cadences: access 10 min, crawl 15 min, prune **24 h** (the daily complete walk, Task 8). Webhooks, when configured, do not change cadences (they are hints with a delay of minutes).
- Both dialects; new columns need migrations.
- Commands (no `moon`; `.superpowers/sdd/ENV.md`): `pg_ctlcluster 16 main start`; `export HABITAT_TEST_PGURL='postgres://habitat:habitat@localhost:5432/habitat_test?sslmode=disable'`; `go test -count=1 ./internal/bridge/... ./internal/pearserver/ ./cmd/pear/`; lexicons with `habitat-lexgen` then `git status --short api/` (commit only this task's files; delete the six known unrelated ones); migrations from `cmd/pear` with `go run ./schema <dialect>` into `.atlas/` and `atlas migrate diff --env sqlite <name> && atlas migrate diff --env postgres <name>`, then the ENV.md check loop; `golangci-lint fmt <changed dirs>` and `golangci-lint run <changed packages>` before each commit, never from the repo root.
- Commit messages: `bridge: ...`, `identity: ...`, `notion: ...`, `lexicons: ...`, `pearserver: ...`, `pear: ...`.

## Review Focus

1. **A new root nobody declared.** The integration is granted a new page; until an admin declares it, it is not ingested and nobody reads anything under it. Pinned in Task 1 and Task 6.
2. **An admin narrows a declaration.** Changing a root from the connection role to a member list must revoke before it grants, with no committed point where a non-listed member reads. Pinned in Task 1 (`DeclaredChangeNarrowsFirst`).
3. **An admin maps someone else's account to themselves.** An `admin` link may not replace a proven link, records who attested it, and is visible to all admins. Pinned in Task 2.
4. **A root that suddenly lists nothing.** A Notion outage or an un-shared root returns 404 or an empty child list; nothing may be deleted until a later complete walk confirms. Pinned in Task 8.
5. **A page moved from one root to another.** It must leave the first root's space before it enters the second (obligation 4), and must not stay readable by the first root's audience. Pinned in Task 7.

---

## File structure

| File | Responsibility |
| --- | --- |
| `internal/bridge/declared.go` (create), `models.go`, `kit.go`, `admin.go` (modify) | Declared settings, validation, `Settings.Declared`, `k.ApplyDeclared`, `KitIdentity.MemberByDID` |
| `lexicons/network/habitat/bridge/{createConnection,updateConnection,getConnection}.json` (modify) | `declared` field |
| `internal/bridge/bridgetest/{connector,conformance}.go` (modify) | Fake connector supports `declared`; declared subtests |
| `lexicons/network/habitat/identity/claim.json`, `lexicons/network/habitat/bridge/{attestLink,removeLink,claimIdentity,listClaims}.json` (create) | Admin links and claims |
| `internal/bridge/links.go`, `observer.go` (modify), `internal/bridge/claims.go` (create) | `admin` method, claims |
| `internal/pearserver/bridge_links.go` (create), `routes.go`, `internal/atgrp/habitat.go` (modify) | Handlers and method permissions |
| `internal/bridge/handshake.go` (create), `events.go` (modify) | Optional webhook handshake capture |
| `internal/bridge/kit_items.go` (modify) | `KitItems.Keep` |
| `internal/bridge/connectors/notion/api.go`, `http.go`, `classify.go` | `API`, `httpAPI`, classifier, limits |
| `internal/bridge/connectors/notion/fake.go` | `FakeAPI` |
| `internal/bridge/connectors/notion/connector.go`, `users.go` | Shell, settings, install steps, `Validate`, users and connection role |
| `internal/bridge/connectors/notion/roots.go`, `access.go` | Roots, candidates, `SyncAccess` |
| `internal/bridge/connectors/notion/walk.go`, `blocks.go`, `crawl.go` | Walks, block rendering, `CrawlAll`, `CrawlChanges` |
| `internal/bridge/connectors/notion/prune.go`, `webhooks.go` | `Prune`, `VerifyEvent`, `HandleEvent` |
| `internal/bridge/connectors/notion/{harness,conformance}_test.go` | Harness on `FakeAPI` |
| `cmd/pear/components.go` (modify) | Registration |

---

### Task 1: The `declared` access mode in the host and kit

**Files:** Create `internal/bridge/declared.go`, `declared_test.go`; modify `internal/bridge/models.go` (`Connection.Declared datatypes.JSON`), `internal/bridge/kit.go` (`Settings`), `internal/bridge/kit_identity.go`, `internal/bridge/admin.go` (phase 4), the three connection lexicons, `internal/pearserver/bridge_connections.go`, `internal/bridge/bridgetest/{connector,conformance}.go`; migration `bridge_declared`.

**Interfaces:**
- Consumes: phase 1 `KitSpaces`, `KitMembers`, `KitRoles`, `KitIdentity`; phase 3 kind change; phase 4 `Host.UpdateConnection`, `ConnectionUpdate`.
- Produces:

```go
type AudienceKind string
const (AudienceConnection AudienceKind = "connection"; AudienceRole = "role"; AudienceMembers = "members"; AudienceNobody = "nobody")
type Audience struct {
    Kind    AudienceKind `json:"kind"`
    Role    string       `json:"role,omitempty"`    // existing group role id (AudienceRole)
    Members []string     `json:"members,omitempty"` // DIDs or emails (AudienceMembers), ≤ 1000
}
type DeclaredRoot struct { Key string `json:"key"`; Name string `json:"name,omitempty"`; Audience Audience `json:"audience"` }
type Declared struct { Roots []DeclaredRoot `json:"roots"` } // ≤ 1000 roots; keys unique, ≤ 1024 bytes
func ParseDeclared(raw json.RawMessage) (Declared, error) // ErrInvalidDeclared

// Settings (phase 1) gains:
func (s Settings) Declared(rootKey string) (Audience, bool) // false: no valid declaration → nobody
func (s Settings) DeclaredRoots() []DeclaredRoot

// Optional connector interface: the connector supports declared mode.
type DeclaredSource interface { SupportsDeclared() bool }

func (i *KitIdentity) MemberByDID(ctx context.Context, did syntax.DID) (Member, bool, error) // current member only

// ApplyDeclared creates or updates the space for a root from its declaration:
// final policy first, narrow first, unresolved entries watched with tag "declared/<rootKey>".
// connectionRole is the role id the connector assigns to people with a source account.
func (k *Kit) ApplyDeclared(ctx context.Context, spaceType syntax.NSID, rootKey string, info SpaceInfo, connectionRole string) (habitat_syntax.SpaceURI, error)

// ConnectionUpdate (phase 4) gains: Declared json.RawMessage
```

Behaviour (obligation 8, "honour `accessMode`"; design "`declared` access mode"):
- `ParseDeclared` rejects unknown kinds, a `role` that does not match `^[a-z-]{3,512}$`, member entries that are neither a DID nor an email, duplicate keys, and the size limits. `UpdateConnection` with `declared` validates, stores, rewrites the connection record (the record gains `declared`), and inserts a `bridge_access` job. `createConnection` accepts it too.
- `Settings.Declared(key)`: the audience when the connection's `AccessMode` is `declared` and a valid entry exists; otherwise `(Audience{Kind: nobody}, false)`. In `org` mode it returns `{connection}` for every listed root; in `admins` mode `{nobody}`.
- `ApplyDeclared` mapping:

| Audience | Policy |
| --- | --- |
| `connection` | `org.atgrp.policy` granting `read` to `connectionRole` |
| `role` | `org.atgrp.policy` granting `read` to the named group role if it exists in the group; a missing role → nobody and `k.Unreachable("declared-role", role, "no such group role")` |
| `members` | `memberspace`: DIDs through `MemberByDID`, emails through `Identity().Resolve`; unresolved emails watched |
| `nobody`, absent, invalid | `memberspace` with no members |

  Absent space → `Create` with the final policy (**obligation 1**). Existing space: kind change through phase 3 `SetPolicy` (revokes first); same kind: memberspace `RemoveDIDs` of everyone not listed **before** `Put` of the listed (**obligation 3**); atgrp grants replaced by `SetPolicy`. With `k.Partial()`: removals and nobody-transitions only (obligation 6).
- The phase 1 fake connector implements `DeclaredSource`: in `declared` mode each room's audience comes from the declaration (room id = root key) instead of its members.
- New `RunConformance` subtests, run for a connector whose `SupportsDeclared()` is true, against the harness's `DeclaredHarness` surface (`Declare(scope string, a bridge.Audience)`):

| Subtest | Script | Assert |
| --- | --- | --- |
| `DeclaredUndeclaredRootIsNobody` | `declared` mode; scope with items, no declaration; sync. | Nobody reads (the connector may also not ingest it). |
| `DeclaredMembersOnly` | Declare `members: [ana@, dee@]`; sync. | ana reads; bo and dee do not; a watch exists for dee. |
| `DeclaredRoleAudience` | Declare `role: <a group role held by bo>`; sync. | bo reads; ana does not. |
| `DeclaredChangeNarrowsFirst` | Declare `connection` (ana, bo hold it); sync; declare `members: [ana@]`; run access only. | bo cannot read; recorded calls show the role grant removed before ana is listed; at no committed point does a non-listed member read. |
| `DeclaredMissingRoleIsNobody` | Declare `role: no-such-role`. | Nobody reads; coverage lists it. |

- [ ] **Step 1: Write failing tests:** `TestParseDeclaredRejects` (table: bad kind, bad role id, duplicate key, bad member entry); `TestSettingsDeclaredModes` (`declared`, `org`, `admins`, `mirror`); `TestMemberByDIDNonMember`; `TestApplyDeclaredEachKind`; `TestUpdateConnectionDeclaredEnqueuesAccess`; `TestDeclaredInConnectionRecord`; the five subtests via `TestFakeConnectorConforms`.
- [ ] **Step 2:** `go test ./internal/bridge/... ./internal/pearserver/` with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement; regenerate lexicons; migration `bridge_declared`.
- [ ] **Step 4:** Run; migration check. Expected: PASS. Extend `TestConformanceCatchesBadConnectors` with a variant that grants before revoking on a declaration change (fails `DeclaredChangeNarrowsFirst`).
- [ ] **Step 5:** Commit `bridge: declared audiences for sources that cannot report permissions`.

### Task 2: `admin` identity links and member claims

**Files:** Create `lexicons/network/habitat/identity/claim.json`, `lexicons/network/habitat/bridge/{attestLink,removeLink,claimIdentity,listClaims}.json`; generated files; create `internal/bridge/claims.go`, `claims_test.go`, `internal/pearserver/bridge_links.go`, `bridge_links_test.go`; modify `internal/bridge/links.go`, `observer.go` (+ tests), `internal/pearserver/routes.go`, `internal/atgrp/habitat.go`, `internal/syntax/reserved.go`.

**Interfaces:**
- Consumes: phase 2 `LinkStore`, `Link`, `Method`, observer, `IdentitySpace`, `EnsureIdentitySpace`; `atgrp.Store` role checks; phase 4 `BridgeConfigureMethods`.
- Produces:

```go
const MethodAdmin Method = "admin"
var ErrLinkProven, ErrNotAdmin error
func (s *LinkStore) AttestAdmin(ctx context.Context, group, admin, subject syntax.DID, p Principal) error
func (s *LinkStore) RemoveAdminLink(ctx context.Context, group, admin syntax.DID, p Principal) error // only admin-method links

type Claim struct { Group syntax.DID; Principal Principal; ClaimedBy syntax.DID; At time.Time; Note string }
func ClaimKey(p Principal, member syntax.DID) syntax.RecordKey // base32 sha256(principal, 0x00, did)
func (s *LinkStore) PutClaim(ctx context.Context, c Claim) error      // a member claims for themselves
func (s *LinkStore) Claims(ctx context.Context, group syntax.DID) ([]Claim, error)
func (s *LinkStore) DeleteClaim(ctx context.Context, group syntax.DID, p Principal, member syntax.DID) error
```

- Lexicons: `network.habitat.identity.claim` (record, key `any`; `identity` as in the link record, `claimedBy` did, `createdAt` datetime, `note` ≤ 512). Procedures `network.habitat.bridge.attestLink {group, subject, identity}`, `removeLink {group, identity}`, `claimIdentity {group, identity, note?}`; query `listClaims {group}` → `{claims[] {identity, claimedBy, createdAt, note?}}`. `attestLink`, `removeLink`, `listClaims` join `BridgeConfigureMethods` (admins); `claimIdentity` joins `MemberMethods`. `IdentityClaimCollection` joins `ReservedCollections`.

Behaviour (keep small):
- `AttestAdmin`: `admin` must hold the group's admin role now (`ErrNotAdmin`); `subject` must be a current member; an existing link for `p` with method `oidc`, `oauth` or `domain` → `ErrLinkProven`; otherwise writes a link with `method: admin`, `attestedBy: admin`, `at: now`, and deletes any claims for `p`. The phase 2 observer now indexes `admin` links only when `attestedBy` is present; everything else about the index and the `bridge_link_changed` job is unchanged, so watching connectors grant without a sync.
- `RemoveAdminLink` deletes only an `admin`-method link (`ErrNotLinked` otherwise).
- Claims are written by the host into the group's identity space on the member's behalf (the member does not need write access to it), carry `claimedBy`, and **grant nothing**; the observer ignores the claim collection. `listClaims` lets an admin review; approving is `attestLink`.
- Handlers authenticate as phase 4's admin methods (configure permission) and phase 2's member methods (member permission); a member can claim only for themselves.

- [ ] **Step 1: Write failing tests:** `TestAttestAdminWritesLink` (row with method `admin`; a watching connector is told); `TestAttestAdminRequiresAdmin`; `TestAttestAdminRefusesProvenLink` (existing `oauth` link → `ErrLinkProven`, link unchanged); `TestAttestAdminSubjectMustBeMember`; `TestRemoveAdminLinkOnlyAdminMethod`; `TestObserverIgnoresAdminWithoutAttestedBy`; `TestClaimGrantsNothing`; `TestAttestClearsClaims`; pearserver `TestClaimIdentityOwnOnly`, `TestAttestLinkRequiresConfigure`.
- [ ] **Step 2:** `go test ./internal/bridge/ ./internal/pearserver/ ./internal/syntax/`. Expected: FAIL.
- [ ] **Step 3:** Implement; lexicons.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `identity: admin-attested links and member claims`.

### Task 3: The Notion `API` and its HTTP client

**Files:** Create `internal/bridge/connectors/notion/api.go`, `http.go`, `classify.go`, tests alongside, `testdata/*.json`.

**Interfaces:**
- Consumes: phase 3 `source.Requester`, `source.Rule`, `source.DefaultRules`, `source.DoJSON`, `source.Page`, `source.Budget`, `source.ErrorMapper`; `bridge.LimitPolicy`.
- Produces:

```go
type API interface {
    Me(ctx context.Context) (Bot, error)                                         // GET users/me
    Users(ctx context.Context, cursor string) (source.Page[User], error)         // GET users
    Search(ctx context.Context, q SearchQuery) (source.Page[Object], error)      // POST search
    Page(ctx context.Context, id string) (Page, error)                           // GET pages/{id}; ErrNotFound
    Database(ctx context.Context, id string) (Database, error)                   // GET databases/{id}
    Blocks(ctx context.Context, id, cursor string) (source.Page[Block], error)   // GET blocks/{id}/children?page_size=100
    QueryDataSource(ctx context.Context, id string, since time.Time, cursor string) (source.Page[Page], error) // POST data_sources/{id}/query, filter last_edited_time on_or_after, sort ascending
    Comments(ctx context.Context, blockID, cursor string) (source.Page[Comment], error) // GET comments?block_id=
    Download(ctx context.Context, url string, max int64) ([]byte, error)          // signed file URL, no auth header; ErrTooLarge
}
type SearchQuery struct { Filter string /* "page" | "data_source" */; SortDesc bool; Cursor string }
type Bot struct { ID, WorkspaceID, WorkspaceName string }
type User struct { ID, Type, Name, Email string; EmailVerified *bool } // Type person | bot
type Parent struct { Type, PageID, DatabaseID, DataSourceID, BlockID string; Workspace bool }
type Page struct { ID, URL, PublicURL string; Parent Parent; Title string; Properties map[string]Property; InTrash bool; CreatedTime, LastEditedTime time.Time; CreatedBy string }
type Database struct { ID, Title, URL string; Parent Parent; DataSources []string; InTrash bool; LastEditedTime time.Time }
type Block struct { ID, Type string; HasChildren bool; Text []RichText; Checked *bool; Language string; File *FileRef; ChildTitle string; LinkTo string; Raw json.RawMessage }
type FileRef struct { Type /* file | external */, URL, Name string; Expiry *time.Time }
type Comment struct { ID, ParentPageID, ParentBlockID, DiscussionID string; Text []RichText; CreatedBy string; CreatedTime time.Time }
type Object struct { Object string; Page *Page; DataSource *struct{ ID string; Parent Parent } }
var ErrNotFound, ErrRestricted, ErrTooLarge error
func NewHTTPAPI(token, base string, client *http.Client, budget source.Budget, errs source.ErrorMapper) API
func Rules() []source.Rule
func LimitPolicies() []bridge.LimitPolicy
```

Behaviour:
- Classifier: 429 `rate_limited` → `RateLimited` (`Retry-After`); 401 `unauthorized` → `ConfigFailure`; 403 `restricted_resource` → `ErrRestricted` (scope-level); 404 `object_not_found` → `ErrNotFound`; 409 `conflict_error`, 500, 502, 503 `service_unavailable`, 504 → `Retry`; 400 `validation_error` → `Fail`. No rule ignores a 4xx silently (assessments: Airbyte's Notion source ignores 400 and 404, which would hide an unreadable scope).
- `LimitPolicies`: `notion` (prefix `/v1/`, 3/s burst 6); downloads unlimited except pauses.
- Rich text is rendered to markdown (annotations bold, italic, code, strikethrough, links; mentions of users as `@name`, of pages as links).

Fixtures: `users_me.json`, `users_p1.json` (persons with and without email, a bot), `search_pages.json`, `search_data_sources.json`, `page.json`, `page_in_trash.json`, `database.json` (two data sources), `blocks_p1.json`/`_p2.json` (every rendered block type, `child_page`, `child_database`, a Notion-hosted `file`, an `external` file, a nested toggle with `has_children`), `query_data_source.json`, `comments.json`, `error_rate_limited.json`, `error_unauthorized.json`, `error_not_found.json`, `error_restricted.json`.

- [ ] **Step 1: Write failing tests:** `TestHeadersAndVersion` (`Notion-Version: 2025-09-03`, bearer token); `TestBlocksPaging`; `TestSearchFilterAndSort`; `TestQueryDataSourceFilter` (body has `timestamp: last_edited_time`, `on_or_after`); `TestRateLimitedRetryAfter`; `TestUnauthorizedIsConfig`; `TestNotFoundAndRestrictedAreScopeLevel`; `TestNo4xxIgnored` (every 4xx produces an error, never an empty page); `TestTruncatedBodyRetried`; `TestRichTextToMarkdown`; `TestDownloadHasNoAuthHeader`.
- [ ] **Step 2:** `go test ./internal/bridge/connectors/notion/`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `notion: API client`.

### Task 4: `FakeAPI`, an in-memory workspace

**Files:** Create `internal/bridge/connectors/notion/fake.go`, `fake_test.go`, `contract_test.go`.

**Interfaces:**
- Produces:

```go
type FakeAPI struct{ /* mutex-guarded workspace: users, page tree, databases, data sources, comments, grants to the integration */ }
func NewFakeAPI() *FakeAPI
var _ API = (*FakeAPI)(nil)
func (f *FakeAPI) AddUser(u User)
func (f *FakeAPI) AddPage(id, parent, title string, blocks ...Block)    // parent "" = workspace
func (f *FakeAPI) AddDatabase(id, parent, title string, dataSources ...string)
func (f *FakeAPI) AddRow(dataSource, id, title string, props map[string]Property)
func (f *FakeAPI) Edit(id string, blocks ...Block)                     // bumps last_edited_time
func (f *FakeAPI) Move(id, newParent string); func (f *FakeAPI) Trash(id string); func (f *FakeAPI) Delete(id string)
func (f *FakeAPI) Grant(id string); func (f *FakeAPI) Revoke(id string) // share/unshare with the integration (children follow)
func (f *FakeAPI) AddComment(page string, c Comment)
func (f *FakeAPI) Fail(op, id string, err error)                       // op: "blocks", "page", "query", "comments", "users"
func (f *FakeAPI) SearchLag(n int)                                     // search omits the n most recent edits
func (f *FakeAPI) Webhooks(on bool); func (f *FakeAPI) Pending() []WebhookDelivery
type WebhookDelivery struct { Body []byte } // signed by the harness with the verification token
```

Behaviour: the integration sees a page only if it or an ancestor is granted (`ErrNotFound` otherwise, as Notion answers for un-shared pages); a revoked or deleted page answers 404 (indistinguishable, as in Notion); trashed pages have `in_trash`; search returns granted pages and data sources, lagging by `SearchLag`, and never pages the integration cannot see. With `Webhooks(true)`, mutations append payloads `{id, type: page.created | page.content_updated | page.moved | page.deleted | page.properties_updated | page.permissions_updated | comment.created, entity: {id, type}, timestamp, ...}`; `Grant`/`Revoke` produce `page.permissions_updated` without saying what changed.

**Contract test:** the scenario table runs against `NewHTTPAPI` on the fixture server and a seeded `FakeAPI`; parsed results must be equal.

- [ ] **Step 1: Write failing tests:** `TestFakeGrantCoversChildren`; `TestFakeRevokedIs404`; `TestFakeSearchLags`; `TestFakeQuerySince`; `TestFakePermissionsEventSaysNothing`; `TestContractFakeMatchesHTTP`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `notion: an in-memory fake workspace`.

### Task 5: Connector shell, users and the connection role

**Files:** Create `internal/bridge/connectors/notion/connector.go`, `users.go`, tests alongside.

**Interfaces:**
- Consumes: Task 1 `DeclaredSource`, `Settings.DeclaredRoots`; phase 1–3 connector surface; phase 4 `Installer`.
- Produces:

```go
const Source = "notion"
const RootType syntax.NSID = "network.habitat.bridge.notion.root"
type Options struct { NewAPI func(k *bridge.Kit) API; Now func() time.Time }
func New(o Options) bridge.Factory
type Settings struct {
    MaxDepth    int  `json:"maxDepth,omitempty"`    // nested block depth, default 8, max 20
    Comments    bool `json:"comments"`              // default true
    Files       bool `json:"files"`                 // default true
    Webhooks    bool `json:"webhooks"`              // default false
}
// Secret (writeOnly): token (internal integration secret).
func (c *Connector) SupportsDeclared() bool // true
func (c *Connector) Validate(ctx context.Context, k *bridge.Kit) []bridge.Check
func (c *Connector) syncUsers(ctx context.Context, k *bridge.Kit, api API) error // the connection role
func (c *Connector) IdentityChanged(ctx context.Context, k *bridge.Kit, ch bridge.IdentityChange) error
```

Behaviour:
- Install steps: (1) "Create an internal integration in the workspace (Settings → Connections → Develop integrations) with read content, read comments and read user information including email; paste its secret" (`Fields: token`). (2) "Share each top-level page or database to mirror with the integration (page menu → Connections)." (3) "Declare who may read each root in this connection's settings. Grant only roots whose whole subtree has one audience: anything restricted further inside Notion will be visible to the declared audience." (4) optional "Webhooks" (Task 8).
- `Validate` checks: `token` (`Me` succeeds); `user-emails` (`Users` returns at least one person with an email, else remedy "enable user information including email addresses"); `roots` (at least one declared root reachable with `Page` or `Database`; remedy lists roots that answer 404: "share it with the integration"); `access-mode` (`mirror` fails: "Notion cannot report who can read a page; use declared audiences"); `declared` (passes, detail lists candidate roots found by search that have no declaration). Read-only.
- **Obligation 10:** identity = `(Bot.ID, Bot.WorkspaceID)` in `k.State`; a change clears every checkpoint and `CrawlChanges` returns `ErrCursorExpired`; a different workspace is a `ConfigError`.
- `syncUsers`: all `Users` pages (an error or no person is an outage: error, no change); role `members` = resolved current members among `Type == "person"` users with an email (`EmailVerified` false → not offered; absent → offered, Open questions 4). Guests are not returned by Notion and never hold the role. Unresolved emails are watched with tag `role`. Narrow first; `k.Partial()` removals only.
- `IdentityChanged`: tag `role` → role re-evaluation; tag `declared/<root>` → `SyncAccessScope(root)`.

- [ ] **Step 1: Write failing tests:** `TestValidateAllPass`; `TestValidateMirrorRefused`; `TestValidateUnsharedRoot`; `TestValidateNoEmails`; `TestIdentityChangeResetsCursors`; `TestOtherWorkspaceIsConfigError`; `TestBotsNotInRole`; `TestRoleNarrowsFirst`; `TestEmptyUserListIsOutage`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `notion: connector shell, users and the members role`.

### Task 6: Roots and access sync

**Files:** Create `internal/bridge/connectors/notion/roots.go`, `access.go`, tests alongside.

**Interfaces:**
- Consumes: Task 1 `k.ApplyDeclared`, `Settings.Declared`; Task 5; phase 3 `k.Unreachable`, `TargetedAccessSyncer`.
- Produces:

```go
type root struct { Key, Kind /* page | database */, Title, URL string; Reachable bool }
func NormalizeID(id string) string
func (c *Connector) candidateRoots(ctx context.Context, api API) ([]root, error) // search: granted objects whose parent is the workspace or not visible
func (c *Connector) SyncAccess(ctx context.Context, k *bridge.Kit) error
func (c *Connector) SyncAccessScope(ctx context.Context, k *bridge.Kit, rootKey string) error
func (c *Connector) ensureRoot(ctx context.Context, k *bridge.Kit, r root) (habitat_syntax.SpaceURI, error) // the only way a root's space is made
```

Behaviour (assessments, Notion "How it can still be bridged"):
- `SyncAccess`: identity check; `syncUsers`; for each root in `k.Config().DeclaredRoots()`: `Page`/`Database` (by trying page, then database); reachable → `ensureRoot` → `k.ApplyDeclared(RootType, key, info, roleID)` (**obligations 1, 2, 3, 8**); `ErrNotFound`/`ErrRestricted` → if a space exists, set it to nobody now (`ApplyDeclared` with a nobody override; obligation 5) and `k.Unreachable("root", title-or-key, "not shared with the integration, or deleted")`; deletion waits for Prune.
- Candidates: `candidateRoots` (search; Diderot: search fills an audit list only) → each candidate not declared → `k.Unreachable("undeclared-root", key, title)` so admins can declare it; **nothing is created or ingested for it** (search never authorizes ingestion; Review Focus 1).
- Sharing-changed notices: a `page.permissions_updated` webhook (Task 8) stores `k.State` `notice/<root>` with a time; while it is under 7 days old, every access sync reports `k.Unreachable("sharing-changed", rootTitle, "sharing changed inside this root in Notion; check that its declared audience is still right")`. The connector cannot do more (assessments).
- Access sync reads no ACLs and always completes when Notion answers, so the staleness clock reflects only users and root reachability (assessments); this is stated in the install steps.
- `SyncAccessScope(root)` does the same for one root.

- [ ] **Step 1: Write failing tests:** `TestDeclaredRootGetsSpace`; `TestUndeclaredCandidateNotIngested` (granted page with no declaration: no space, no record, a coverage row `undeclared-root`); `TestUnsharedRootRevokedNotDeleted`; `TestDeclarationChangeAppliedNarrowFirst`; `TestRoleAudienceUsesGroupRole`; `TestOrgModeUsesConnectionRole`; `TestNoticeShownForSevenDays`; `TestSyncAccessScopeOneRoot`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `notion: declared roots and access sync`.

### Task 7: Content: walks, blocks, databases, comments and files

**Files:** Create `internal/bridge/connectors/notion/walk.go`, `blocks.go`, `crawl.go`, tests alongside; modify `internal/bridge/kit_items.go` (+ test).

**Interfaces:**
- Consumes: Task 6 `ensureRoot`; phase 1 `KitRecords`, `KitItems`, checkpoints, `k.SliceDone`, `k.Fail`, `k.Retries`; phase 4 `KeepSpace`, `CountInSpace`.
- Produces:

```go
// package bridge: Keep marks one item touched in the running full crawl's generation (no-op otherwise).
func (i *KitItems) Keep(ctx context.Context, externalID string) error

type walkResult struct { Pages map[string]time.Time /* id → last_edited_time */; DataSources []string; Complete bool }
func (c *Connector) walkRoot(ctx context.Context, k *bridge.Kit, api API, r root, declared map[string]bool, content bool) (walkResult, error)
func (c *Connector) renderPage(ctx context.Context, api API, id string, maxDepth int) (markdown string, files []FileRef, truncated bool, err error)
func (c *Connector) CrawlAll(ctx context.Context, k *bridge.Kit) error
func (c *Connector) CrawlChanges(ctx context.Context, k *bridge.Kit) error
func (c *Connector) CrawlScope(ctx context.Context, k *bridge.Kit, rootKey string) error
func (c *Connector) rootOf(ctx context.Context, k *bridge.Kit, api API, pageID string) (rootKey string, ok bool, err error) // nearest declared root up the parent chain, ≤ 64 hops
```

Behaviour:
- **Records.** Page → `bridge.document`: `title`, `text` = rendered markdown, `url`, `createdAt`, `updatedAt` = `last_edited_time`, `origin.author` = creator (DID when the user resolves). Database → document with its title and data-source property names; database rows are pages (title plus properties rendered as a key/value list, then body). Comments (`Comments` setting) → `bridge.message` with `thread = page/<id>`, `replyTo` = the page's document key. Notion-hosted files (`file`, `pdf`, `image`, `video`, `audio` blocks of type `file`) → `bridge.document` with blob ≤ 5 MiB copied **at crawl time** (URLs expire after an hour); larger → document without blob and `k.Fail(Failure{Reason: "too-large"})`; `external` files → link only.
- **Rendering:** blocks children recursively up to `MaxDepth` levels (default 8); deeper children are not fetched and the page is marked `truncated`; at most 5,000 blocks per page (`truncated` beyond). `child_page` and `child_database` blocks become links in the text and separate items.
- **Walks:** breadth-first from a declared root through `Blocks` (`child_page`, `child_database`) and data source queries (rows); a child that is itself a declared root is not entered (**nearest root**). A page already walked in this run is not walked twice (graph of links, not a tree, guard by id).
- **Obligation 1:** every root's space comes from `ensureRoot` (Task 6) before any record; an undeclared root is never walked.
- **Full crawl:** each declared, reachable root in turn; per root checkpoint `cp/full/<root>` = the set of page ids completed (bounded list stored compactly) so a restart resumes. A page whose `last_edited_time` equals the one recorded in `k.State` `seen/<id>` is `Keep`ed without fetching blocks (**idempotent re-walks are cheap**). **Obligation 9:** a root whose listing fails or returns no children while `CountInSpace > 1` → `KeepSpace` and `k.Unreachable`. Item failures are `k.Fail`ed; the walk continues. Yields on `k.SliceDone()` between pages.
- **Moves (obligation 4):** a page whose root changed is written into the new root's space; `KitRecords.Put*` deletes it from the old space first.
- **Incremental (`CrawlChanges`):** retry `k.Retries()`; (1) for each data source recorded under a declared root (`k.State` `ds/<id>` → root), `QueryDataSource(since = cursor − 10 min)`; (2) `Search(page, newest first)` until `last_edited_time < cursor − 10 min` (a hint only: each hit is ingested only if `rootOf` finds a declared root); (3) re-render each changed page and walk its direct children for new child pages. Cursor `cp/crawl/notion` = start time of the run, saved only after the writes. Free-form page trees have no true incremental pass (assessments); the daily walk in Task 8 is what catches everything else.
- `CrawlScope(root)` walks one root with content (used by webhooks and by admins).

- [ ] **Step 1: Write failing tests:** `TestKeepTouchesItem` (bridge); `TestRenderBlocks` (table of block types to markdown); `TestDepthCapTruncates`; `TestChildPagesAreSeparateDocuments`; `TestNearestRootWins` (root R1 contains declared root R2: R2's pages are in R2's space only); `TestDatabaseRowsAsDocuments`; `TestCommentsAsMessages`; `TestHostedFileCopiedAtCrawl`; `TestFileOverCapFailure`; `TestUnchangedPageNotRefetched` (second full crawl makes no `Blocks` calls for unchanged pages); `TestFullCrawlResumes`; `TestEmptyRootIsOutage`; `TestIncrementalFromDataSource`; `TestSearchHintOutsideRootsIgnored` (a granted but undeclared page edited → not ingested); `TestMoveBetweenRootsDeletesFirst`; `TestNoRecordBeforePolicy`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `notion: walk declared roots into documents`.

### Task 8: Prune and optional webhooks

**Files:** Create `internal/bridge/connectors/notion/prune.go`, `webhooks.go`, tests alongside; create `internal/bridge/handshake.go` (+ test); modify `internal/bridge/events.go`, `internal/bridge/admin.go` (`ConnectionStatus` gains `PendingWebhookToken`), `getConnection` lexicon, `updateConnection` lexicon (`startWebhookSetup` boolean).

**Interfaces:**
- Consumes: phase 3 `EventReceiver`, `ReceiveEvents`, `SetWebhookSecret`, `k.Request`; Task 6, Task 7.
- Produces:

```go
// package bridge — optional: a source that sends its signing secret to the endpoint once.
type HandshakeReceiver interface { HandshakeSecret(body []byte) (secret []byte, ok bool) }
// ConnectionUpdate gains StartWebhookSetup bool: opens a one-hour window in which a handshake is accepted.

// package notion
func (c *Connector) Prune(ctx context.Context, k *bridge.Kit) error
func (c *Connector) HandshakeSecret(body []byte) ([]byte, bool) // {"verification_token": "..."}
func (c *Connector) VerifyEvent(r *http.Request, body []byte, secret []byte) (bridge.EventReceipt, error)
func (c *Connector) HandleEvent(ctx context.Context, k *bridge.Kit, e bridge.StoredEvent) error
```

Behaviour:
- **Prune** (daily; Diderot: "a page is removed only when no fully walked root still reaches it"): for each declared root, a complete structural walk (`walkRoot(content: false)`, which also re-renders pages whose `last_edited_time` changed). **Only if the root's walk completed and was not empty while it had items**: delete records of items in the root's space that no complete walk of any root reached in this run (pages, their comments and files), and items whose page has `in_trash`. A root that answers 404 → nothing deleted on the first prune; `k.State` `prune/absent/<root>` records it; at the second consecutive prune the root's space is deleted ("delete when sure": Notion's 404 means deleted, un-shared or moved out, and they cannot be told apart). A root whose declaration was removed by the admin is deleted at the next prune (the admin's removal is certain). Under `k.Partial()` nothing is deleted.
- **Webhooks** (only when `Webhooks` is on). Handshake: Notion posts `{"verification_token": …}` once to the callback URL; the host, when the connection implements `HandshakeReceiver`, has no webhook secret, and is inside a `StartWebhookSetup` window, stores it with `SetWebhookSecret` and shows it once in `getConnection` (`pendingWebhookToken`) for the admin to paste back into Notion; outside the window it is answered 404 and not stored. `VerifyEvent`: `X-Notion-Signature` must be `sha256=` + hex HMAC-SHA256 of the body with the token (`hmac.Equal`), else `ErrBadSignature`; one event `{DedupeKey: payload.id, Kind: payload.type, Scope: entity id}`.
- `HandleEvent` (hints; Notion payloads carry ids only): `page.*` and `comment.created` → `rootOf(entity)`; found → `k.Request(PassCrawl, root)`; not found → nothing (search never authorizes; neither do webhooks). `page.deleted` → nothing beyond the crawl request (deletion is Prune's). `page.permissions_updated` → `k.State` `notice/<root>` = now and `k.Request(PassAccess, root)`.

- [ ] **Step 1: Write failing tests:** `TestPruneDeletesUnreachedPages`; `TestPruneKeepsPageStillReachedFromAnotherRoot`; `TestPruneRoot404TwiceDeletes`; `TestPruneUndeclaredRootDeleted`; `TestPruneEmptyRootIsOutage`; `TestPrunePartialDeletesNothing`; `TestHandshakeOnlyInWindow` (outside the window → 404, no secret stored; inside → secret stored, shown once); `TestVerifyNotionSignature`; `TestWebhookRequestsCrawlForDeclaredRootOnly`; `TestPermissionsUpdatedRaisesNotice`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement; regenerate the two lexicons.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `notion: prune by complete walks, optional webhooks`.

### Task 9: Conformance against the fake workspace

**Files:** Create `internal/bridge/connectors/notion/harness_test.go`, `conformance_test.go`.

**Interfaces:**
- Produces: `func TestNotionConforms(t *testing.T)` with a harness implementing `Harness`, `PushHarness`, `ScopeListingBreaker` and Task 1's `DeclaredHarness`; the connection runs in `declared` mode (except the suite's own `org`/`admins` subtests).

Harness mapping: `AddScope(id, orgWide, emails...)` → a workspace-level page granted to the integration, and a declaration for it (`connection` when `orgWide`, else `members` with the emails) through `Host.UpdateConnection`; Notion users are created on first mention (person with the email); the workspace is seeded with `ana@` and `bo@`. `SetScopeMembers` → update the declaration; `BreakScopePermissions` → declare `role: no-such-role` together with the requested members (Notion's only "permission read" is the declaration, so a broken one must mean nobody); `RemoveScope` → `Revoke` the page; `AddItem` → child page; `BreakItem` → `Fail("blocks", id, …)`; `MoveItem` → `Move` under the other root; `CutRunsShort`; `BreakScopeListing` → `Fail("blocks", root, …)`; `Declare` → update the declaration; push → `Webhooks(true)` with the handshake completed in setup.

- [ ] **Step 1:** Write the harness; run `go test ./internal/bridge/connectors/notion/ -run TestNotionConforms` with `HABITAT_TEST_PGURL`. Expected: every phase 1–4 subtest and the five declared subtests PASS.
- [ ] **Step 2:** Fix the connector (never the suite) until they pass.
- [ ] **Step 3:** Commit `notion: passes the bridge conformance suite`.

### Task 10: Register the connector behind the flag

**Files:** Modify `cmd/pear/components.go`; test `cmd/pear/pear_test.go`.

Behaviour: `bridge_connector` accepts `notion`; registers `notion.New(notion.Options{NewAPI: httpAPIOver(outboundClient, "https://api.notion.com/v1/")})`. Absent → `ErrUnknownSource`. A Notion connection created without `accessMode` defaults to `declared` (the connector's settings schema sets it; `createConnection` takes the connector's default).

- [ ] **Step 1: Write failing tests:** `TestBridgeConnectorFlagRegistersNotion`; `TestNotionDefaultsToDeclared`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test ./internal/... ./cmd/pear/` (Docker-only tests excluded); migration check. Expected: PASS.
- [ ] **Step 5:** Commit `pear: register the Notion bridge behind a flag`.

---

## Verified only against fixtures

`declared` mode and admin links (Tasks 1–2) are verified against pear's real stores and enforcer. Everything about Notion is verified only against hand-written fixtures and the fake: response shapes for API version `2025-09-03`, data sources, block types, error codes, rate limiting, search behaviour, 404 for un-shared pages, `in_trash`, file URL expiry, webhook payloads, the verification handshake and the signature format. Before enabling the flag for a real customer, verify against a real workspace:

1. Whether a connection can be granted a whole teamspace in one step *(unverified)*, and that granting a page grants its children.
2. The webhook setup flow: the verification token posted to the endpoint, pasted back into Notion, then used as the HMAC key for `X-Notion-Signature` (exact header format), delivery delay and retries for a day.
3. `page.permissions_updated` (2026-11) exists, fires for sharing changes inside a granted root, and says nothing about what changed.
4. `person.email` and whether an `email_verified` flag exists on user objects *(we treat absent as offered; Open questions 4)*.
5. The `2025-09-03` data sources model: `databases/{id}` lists data sources, `data_sources/{id}/query` filters on `last_edited_time`.
6. Search: documented as incomplete and lagging; how far behind it is in practice.
7. Whether `last_edited_time` on a page changes for comment additions and for edits in nested blocks.
8. 404 versus 403 `restricted_resource` for a page the integration lost access to.
9. Average rate limit (3 requests per second) and `Retry-After` on 429.
10. A page markdown endpoint (the assessments mention one that truncates near 20,000 blocks); this plan renders blocks itself and does not depend on it.

## Open questions / assumptions

1. **Declared audiences live in a host column**, not in each connector's settings schema, so any connector can support `declared` later through `DeclaredSource`. Slack, GitHub and Drive still refuse `declared` in `Validate`.
2. **Undeclared roots are not ingested at all** (stronger than "readable by nobody"). Declaring one later starts its crawl through the access job's targeted crawl request. The alternative is to ingest into a nobody space so declaring is instant.
3. **Claims are written by the host into the group's identity space** on the member's behalf, not into the member's own repo as the design sketches; this avoids granting members write in a host-reserved space. Ruling wanted.
4. **Notion emails are offered to the resolver unless explicitly unverified.** If Notion has no `email_verified` flag, a Notion member's email is trusted as the workspace reports it (Notion verifies member emails at sign-up). Ruling wanted on whether `domain` resolution should apply to Notion emails.
5. **A declared `role` audience may name any existing group role, including `admin`.** That is the admin's explicit choice; the kit still never adds a role on its own (host rule 6).
6. **The handshake window** (one hour after an admin starts webhook setup) is how an unauthenticated first POST is allowed to set the signing secret. An attacker who knows the callback URL during that hour can set a wrong secret, which breaks webhooks (polling still converges) but leaks nothing; the admin sees the token they must paste and can restart.
7. **Prune is the daily full walk** and the incremental pass is a data-source sweep plus search hints; Notion therefore does not use the host's full-crawl cadence. Content changes in free-form pages that search misses wait up to a day.
8. **Admin links cannot override proven links**; an admin who believes a proven link is wrong must ask the member to unlink (phase 2) first.
