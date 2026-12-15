# Bridges phase 6: the Google Drive connector and `Subscriber` — Implementation Plan

Rewritten 2026-12-15 for the simplified design; the first version of this plan is in git history.

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking. Use the repo's `go-tdd` skill for every Go task.

**Goal:** A Google Workspace domain's Drive (every active user's My Drive and every shared drive) is mirrored into bridged spaces: one space per container whose sharing differs from its parent, each holding the fully expanded audience, kept current by the changes feed, with `changes.watch` notifications as hints. The host gains `Subscriber`: renewal of push subscriptions in the access lane, push health that relaxes polling, and unsubscribe on pause and removal.

**Architecture:** Two lanes (S1). The content lane (`CrawlAll`, `CrawlChanges`, `Prune`) owns the connector's `gdrive_nodes` table (the structure of the tree), creates spaces closed and writes records; a sharing change it sees only queues an access sync. The access lane (`SyncAccess`, `IdentityChanged`, `HandleEvent`, `bridge_subscribe`) owns every audience: for each space the kit holds, it reads the container's effective permissions, expands users and groups through the Directory API and sets a `MemberAudience`, a `RoleAudience` (domain-wide) or `UnknownAudience`. There are no relations and no parent links: an item inherits only by living in its parent's space. The connector speaks to Google through an interface-level `API` with `httpAPI` (standard library, httptest fixtures) and `FakeAPI`.

**Tech Stack:** Go, GORM (both dialects), `net/http`, `net/http/httptest`, `crypto/rsa` (service-account JWT), `internal/bridge/source`, River via `internal/jobs`, main's `internal/access` (through the kit), testify.

**Spec:** `docs/superpowers/specs/2026-12-07-external-bridges-design.md` ("Simplified approach" S1-S8 and "Names shared by the phase plans"; "What each connector must do"; "Policy guidance"; "Push and poll"; "Worked examples: Google Drive"; "Scale"; revised "Phasing" item 6); `docs/superpowers/specs/2026-12-11-bridge-connector-assessments.md` ("Google Drive"). Builds on phases 0-5: phase 0 `internal/access` and the closed flag, phase 1 kit and lanes, phase 2 `k.Identity`, phase 3 `source`, `k.Limiter`, settings schema, events endpoint, `EventReceiver`, kind change, phase 4 install steps, `Unreachable`, `KeepSpace`.

## Global Constraints

- **No real Google Workspace is available.** Everything Google does is built against `type API interface`. `httpAPI` is tested only with `httptest` servers replaying hand-written JSON under `internal/bridge/connectors/gdrive/testdata/` that follow the documented Drive v3 and Admin SDK Directory v1 shapes; conformance runs against `FakeAPI`. See "Verified only against fixtures".
- **Lanes (S1).** Only access-lane code calls `SetAudience`, `Members().*`, `Roles().*`: from the content lane they return `ErrWrongLane`. Content-lane code calls `Spaces().Create` (closed; it queues an access sync), `Spaces().Delete` and `Records()`. A test per task asserts the lane boundary for what the task adds.
- **Passes return `(Progress, error)` (S2).** A pass that has used its time budget (`k.SliceDone()`) saves its place and returns `More`. It never inserts itself (findings 60, 294). `Done` means the pass covered everything it set out to.
- **Partial (S7).** A pass is partial if it called `k.Fail`/`k.MarkPartial`. A partial access pass applies removals only (narrowing audiences, never an `UnknownAudience` widening) and a partial crawl sweeps and deletes nothing.
- **An audience that cannot be read is `UnknownAudience` (S8, obligation 2):** the kit keeps the space's current audience; a space created closed and never given one stays closed, which is "nobody". A scope that is confirmed gone gets `MemberAudience{}` (nobody) at once; deletion is `Prune`'s (obligation 5).
- **Identity is verified email only.** A Drive principal is resolved by `k.Identity().ResolveAny` over a directory user's primary email and aliases. Only addresses at the connection's Workspace domains resolve: an external collaborator (another domain, a consumer address) is never granted, directly or as a group member, even if their email would resolve in Habitat. The limits to state to admins: aliases are matched only as the Directory API lists them; external collaborators get no access to the mirror.
- **Domain-wide delegation, impersonation only.** Credentials are a service-account key (writeOnly). Scopes: `https://www.googleapis.com/auth/drive.readonly`, `.../admin.directory.user.readonly`, `.../admin.directory.group.readonly`, `.../admin.directory.group.member.readonly`, `.../admin.directory.domain.readonly`. Impersonate the configured admin for Directory, `drives.list` and shared-drive `permissions.list` (`useDomainAdminAccess=true`); each active user for their My Drive; an organizer for each shared drive's files. Never `corpora=allDrives`.
- **Link sharing is not an audience.** `type=anyone`, any entry with `allowFileDiscovery=false`, any entry with `view` set (`metadata`, `published`), target audiences and other domains grant nothing. `mirrorPublic` has no effect in this phase.
- **Space types and keys.** Types `network.habitat.bridge.gdrive.drive`, `.mydrive`, `.folder`, `.file`. Keys: `drive/<driveId>`, `root/<directory user id>` (the id, not the email, which can change), `item/<fileId>`. Item external id is the Drive file id. Shortcuts are skipped.
- **Cadences.** Access 60 min (an access sync reads one permissions list per space), crawl 15 min, prune 24 h. While push is healthy: access 60, crawl 60 (`PushCadences`). Per Google quota (`LimitPolicies`): `drive` 20/s burst 40, `directory` 10/s, `token` 5/s, per connection.
- **Cost, stated.** A Drive with many individually shared files costs one space and one full audience list each; total grants is the sum of the list sizes, not the number of people. The guard is a per-connection cap on spaces, `maxSpaces` (default 10,000, at most 100,000, the spec's scale target), and a cap on one audience, `maxAudience` (default 50,000 members). At either cap the connector reports the scope as unreachable (coverage and health), writes nothing for it, and never falls back to a wider space.
- Both dialects. New tables need migrations in `cmd/pear/migrations/{postgres,sqlite}`; anything that takes a lock gets a Postgres test (finding 150); plan-shape tests assert properties, never index names (finding 277).
- Commands (no `moon`; `.superpowers/sdd/ENV.md`): `pg_ctlcluster 16 main start`; `export HABITAT_TEST_PGURL='postgres://habitat:habitat@localhost:5432/habitat_test?sslmode=disable'`; run each package with and without the variable; `go test -count=1 ./internal/bridge/... ./cmd/pear/`; migrations from `cmd/pear`: `go run ./schema <dialect> > .atlas/<dialect>.sql`, `atlas migrate diff --env sqlite <name> && atlas migrate diff --env postgres <name>`, then the ENV.md check loop; `golangci-lint fmt <changed dirs>` and `golangci-lint run <changed packages>` before each commit, never from the repo root. Docker-only tests are not runnable.
- Commit messages: `bridge: ...`, `gdrive: ...`, `pear: ...`. Do not copy code from Onyx `ee` or `external/airbyte`.

## Review Focus

1. **A file unshared from one person between syncs.** The person may keep reading until the feed or the daily prune notices (the stated limit); once noticed, the file leaves the folder's space first and sits in its own space that is closed until the access sync opens it, so nobody else loses it for longer than that sync. Pinned in Task 8 (`TestUnsharedFileLeavesFolderSpaceFirst`, `TestPruneBackstopFindsUnseenSharingChange`).
2. **A group member removed in Google Groups.** Every space depending on that group narrows in the next access sync, with no content change; a group that cannot be read leaves its spaces as they are and marks the pass partial, never widening. Pinned in Task 7 (`TestGroupMemberRemovedNarrowsEverySpace`, `TestUnreadableGroupIsUnknownForEveryDependentSpace`).
3. **A folder moved into a more widely shared folder.** Nothing becomes readable by the wider audience before an access sync has run for the destination: a move into an existing space waits for that space's own access sync, a move into a new space lands closed. Pinned in Task 8 (`TestFolderMovedIntoWiderFolderDoesNotWiden`, `TestMoveIntoExistingSpaceWaitsForItsAccessSync`).
4. **The changes feed token expires (410).** The pass clears that principal's checkpoints and returns `ErrCursorExpired`; the full crawl that follows restores every start token and loses no deletion. Pinned in Task 8 (`TestChangesTokenExpiredFallsBackToFullCrawl`).
5. **The space cap.** At `maxSpaces` no new space is created, items that need one are not written and are removed from any wider space they were in, existing spaces keep working, and the connection reports it. Pinned in Task 6 and Task 8 (`TestSpaceCapNeverFallsBackToWiderSpace`).

---

## File structure

| File | Responsibility |
| --- | --- |
| `internal/bridge/kit_tx.go` (create), `connector.go` (modify) | `k.Tx`, `ConnectorModels` |
| `internal/bridge/subscribe.go` (create) | `Subscriber`, `PushCadence`, `SubscriptionRow`, `Host.PushHealthy` |
| `internal/bridge/subscribe_jobs.go` (create), `jobs.go`, `host.go`, `events.go` (modify) | `bridge_subscribe` worker, schedule tick, pause/remove, delivery stamp |
| `internal/bridge/connectors/gdrive/api.go`, `auth.go`, `http.go`, `classify.go` | `API`, JWT auth, `httpAPI`, classifier, `LimitPolicies` |
| `.../gdrive/fake.go` | `FakeAPI` |
| `.../gdrive/connector.go`, `settings.go` | `Connector`, closed schema, install steps, `Validate`, identity |
| `.../gdrive/directory.go` | Users, groups, domains, connection role, `IdentityChanged` |
| `.../gdrive/models.go`, `structure.go` | `Node`, scope assignment, the cap |
| `.../gdrive/audience.go`, `access.go` | Permission entries to audience, `SyncAccess`, `SyncAccessScope` |
| `.../gdrive/crawl.go`, `place.go`, `content.go` | Structure listing, `CrawlAll`, `CrawlChanges`, placing and moving records, export and download |
| `.../gdrive/prune.go`, `push.go` | `Prune`, channels, `VerifyEvent`, `HandleEvent` |
| `.../gdrive/{harness,conformance}_test.go` | Harness on `FakeAPI`, `TestDriveConforms` |
| `cmd/pear/components.go`, `cmd/pear/migrations/models.go` (modify) | Registration |

Port from PR #1838 (the test branch, reference only, never merged): nothing for Drive exists there. Host files in Tasks 1-2 extend phase 1 and 3 code that is ported from `internal/bridge/{jobs,host,kit,store}.go` and `internal/bridge/source/*`.

---

### Task 1: Connector-owned tables (`k.Tx`)

**Files:** Create `internal/bridge/kit_tx.go`, `kit_tx_test.go`; modify `internal/bridge/connector.go`, `internal/bridge/jobs.go` (teardown), `cmd/pear/migrations/models.go`.

**Interfaces:**
- Consumes: phase 1 fence (`k.write`), lane leases (S6), teardown.
- Produces:

```go
// Tx runs fn in one transaction that first checks the calling lane's lease
// row, as every kit write does. fn may read and write the connector's own
// tables; every such table has a `connection` column and is listed by
// ConnectorModels. Finding 44.
func (k *Kit) Tx(ctx context.Context, fn func(tx *gorm.DB) error) error
type ConnectorModels interface{ Models() []any } // optional, on the Connector
func RegisterConnectorModels(models ...any)       // called from a connector package's init
```

- Teardown deletes `WHERE connection = ?` from every registered model. `cmd/pear/migrations/models.go` includes the registered models so migrations never depend on flags.

- [ ] **Step 1: Write failing tests** (`bridgetest.NewEnv`, a test model `thing{Connection, ID}`): `TestTxWritesUnderFence` (commits); `TestTxFencedLaneRollsBack` (lease lost → `ErrFenced`, row absent); `TestTxUsesCallingLanesLease` (an access-lane kit with a lost content lease still writes; the reverse is fenced); `TestTeardownDeletesConnectorRows`; `TestTxFenceOrderPostgres` (two concurrent `Tx` from different lanes of one connection do not deadlock; Postgres only).
- [ ] **Step 2:** Run both dialects. Expected: FAIL.
- [ ] **Step 3:** Implement `Tx`, the registry and the teardown loop.
- [ ] **Step 4:** Run both dialects. Expected: PASS.
- [ ] **Step 5:** Commit `bridge: connector-owned tables through k.Tx`.

### Task 2: `Subscriber`, the subscribe job and push health

**Files:** Create `internal/bridge/subscribe.go`, `subscribe_jobs.go`, tests alongside; modify `internal/bridge/models.go` (`SubscriptionRow` in `Models()`), `jobs.go` (schedule tick, teardown), `host.go` (`Pause`, `Resume`, `Enable`, `Disable`, `Remove` insert `SubscribeArgs`), `events.go` (`ReceiveEvents` stamps delivery), `kit.go` (`k.WebhookSecret`); migration `bridge_subscriptions`.

**Interfaces:**
- Consumes: phase 1 lanes, `bridge_schedule`, `ConfigError`, `SnoozeError`; phase 3 `Host.CallbackURL`, `Host.WebhookSecret`, `ReceiveEvents`, `bridge_events`.
- Produces:

```go
type Subscriber interface { // spec, verbatim
    Subscribe(ctx context.Context, k *Kit, callbackURL string) (expires time.Time, err error)
    Unsubscribe(ctx context.Context, k *Kit) error
}
// Optional. Without it push never changes polling.
type PushCadence interface {
    PushWindow() time.Duration                    // longest gap since a delivery that still counts as healthy
    PushCadences() (access, crawl time.Duration)  // used while healthy
}
type SubscriptionRow struct { // bridge_subscriptions; primary key connection
    Connection ConnectionID; SubscribedAt, ExpiresAt time.Time
    DeliveredAt *time.Time          // last verified delivery for this connection, challenge included
    Attempts int; LastError string; LastAttemptAt *time.Time
}
type SubscribeArgs struct{ Connection ConnectionID } // kind "bridge_subscribe", queue bridge_access, lane access, unique by connection
func (h *Host) PushHealthy(ctx context.Context, c Connection, conn Connector, now time.Time) (bool, error)
func (k *Kit) WebhookSecret(ctx context.Context) ([]byte, error) // the connection's secret, for a Subscriber to derive tokens
```

Behaviour:
- **State is a table, not `bridge_state`:** the schedule tick must find due renewals across connections with one indexed query (`expires_at`), and the health check reads one row.
- The `bridge_subscribe` worker is a reconciler under the **access** lease. Runnable connection (enabled, not paused, not removed) whose connector is a `Subscriber`: subscribe if there is no row or `now ≥ ExpiresAt − min(24h, (ExpiresAt−SubscribedAt)/4)`; on success upsert the row from one instant (finding 232); `expires` in the past or more than 30 days ahead is a system error. Failure: `Attempts++`, `LastError`, snooze by backoff (1 min doubling to 30 min); a `ConfigError` follows the phase 1 config rule. Not runnable and a row exists: call `Unsubscribe` best effort, delete the row.
- **Inserted in the same transaction as the transition** (`InsertTx`) by `Enable`, `Resume`, `Pause`, `Disable` and by the schedule tick when due. `Resume` also queues the event drain (finding 172).
- **Teardown** (`bridge_teardown`, content lane) builds the connector from the registry and calls `Unsubscribe` first, best effort, before credentials are deleted (finding 174); then deletes the row.
- `PushHealthy`: connector implements `PushCadence` and `Subscriber`; connection runnable; row exists with `ExpiresAt > now`; `DeliveredAt != nil`, `DeliveredAt ≥ SubscribedAt` and `now − DeliveredAt ≤ PushWindow()`. The schedule tick uses `PushCadences()` while healthy and the connection's own cadences otherwise; **prune cadence never changes**; only a completed untargeted `SyncAccess` stamps `access_synced_at` (events never do).
- `ReceiveEvents` sets `DeliveredAt` for every verified delivery, a `Challenge` included, in the transaction that stores events (a challenge stores no event).
- `k.WebhookSecret` decrypts the connection's `bridge_credentials`-adjacent webhook secret through phase 3's `Host.WebhookSecret`; read-only, any lane.

- [ ] **Step 1: Write failing tests** (fake connector implementing `Subscriber` and `PushCadence`): `TestEnableQueuesSubscribe`; `TestSubscribeStoresRowFromOneInstant`; `TestSubscribeRejectsAbsurdExpiry` (past, 31 days); `TestRenewalBeforeExpiry` (7-day subscription: tick at day 5 inserts nothing, at day 6 inserts one); `TestSubscribeFailureBacksOff` (`Attempts`, `LastError`, snooze, no second job inserted by the worker); `TestPauseUnsubscribes` (row gone, `Unsubscribe` called once, a second reconcile is a no-op); `TestResumeSubscribesAgain`; `TestRemoveUnsubscribesBeforeCredentialsGo` (the fake reads credentials inside `Unsubscribe` and succeeds; the failing variant does not stop teardown); `TestPushHealthyRequiresDeliveryAfterSubscribe` (no delivery → false; delivery before `SubscribedAt` → false; delivery after → true; expired row → false); `TestChallengeStampsDelivery` (no event row stored); `TestPushHealthySlowsPolling` (healthy → no access job at 11 min, one at 61; lapsed → job at 11 min); `TestPushNeverStampsAccessSynced`; `TestSubscribeJobRunsInAccessLane` (a held content lease does not block it); `TestSubscribeUnderLockPostgres` (subscribe worker vs a concurrent `Pause`, no deadlock; Postgres only).
- [ ] **Step 2:** Run both dialects. Expected: FAIL.
- [ ] **Step 3:** Implement; migration `bridge_subscriptions` (both dialects).
- [ ] **Step 4:** Run both dialects; migration check. Expected: PASS.
- [ ] **Step 5:** Commit `bridge: subscriber, renewal job and push health`.

### Task 3: The Drive `API`, service-account auth and `httpAPI`

**Files:** Create `internal/bridge/connectors/gdrive/api.go`, `auth.go`, `http.go`, `classify.go`, tests alongside, `testdata/*.json`.

**Interfaces:**
- Consumes: phase 3 `source.Requester`, `source.Rule`, `source.DefaultRules`, `source.DoJSON`, `source.Page`, `source.Budget`, `source.ErrorMapper`; `bridge.LimitPolicy`.
- Produces:

```go
type As struct{ User string; Drive string } // who to impersonate; Drive set for a shared drive's corpus
type API interface {
    Domains(ctx context.Context) ([]Domain, error)
    Users(ctx context.Context, page string) (source.Page[DirUser], error)                         // customer=my_customer
    GroupMembers(ctx context.Context, group, page string) (source.Page[GroupMember], error)       // includeDerivedMembership=true; ErrNotFound for an external group
    SharedDrives(ctx context.Context, page string) (source.Page[SharedDrive], error)              // useDomainAdminAccess=true
    SharedDrive(ctx context.Context, id string) (SharedDrive, error)
    DrivePermissions(ctx context.Context, driveID, page string) (source.Page[Permission], error)  // useDomainAdminAccess=true
    Files(ctx context.Context, as As, page string) (source.Page[File], error)                     // structure listing: no permission bodies; corpora=user ('me' in owners) or corpora=drive
    File(ctx context.Context, as As, id string) (File, error)                                     // id "root" allowed
    Permissions(ctx context.Context, as As, fileID, page string) (source.Page[Permission], error) // effective permissions, supportsAllDrives
    StartPageToken(ctx context.Context, as As) (string, error)
    Changes(ctx context.Context, as As, token string) (ChangesPage, error)                        // ErrCursorExpired
    Export(ctx context.Context, as As, id, mime string) ([]byte, error)                           // ErrExportTooLarge
    Download(ctx context.Context, as As, id string, max int64) ([]byte, error)                    // ErrTooLarge
    Watch(ctx context.Context, as As, ch Channel) (Channel, error)
    Stop(ctx context.Context, as As, ch Channel) error
}
type Domain struct{ Name string; Primary, Verified bool }
type DirUser struct{ ID, PrimaryEmail string; Aliases []string; Suspended, Archived, IsAdmin bool }
type GroupMember struct{ Email, Type, Status string } // Type USER | GROUP | CUSTOMER
type SharedDrive struct{ ID, Name string }
type File struct {
    ID, Name, MimeType, DriveID, WebViewLink string; Parents, Owners []string
    Trashed, HasAugmentedPermissions, InheritedPermissionsDisabled bool
    PermissionIDs []string; Size int64; ModifiedTime, CreatedTime time.Time; ShortcutTarget string
}
type Permission struct {
    ID, Type, Role, EmailAddress, Domain, View string; AllowFileDiscovery, Deleted bool
}
type Change struct{ Type, FileID, DriveID string; Removed bool; File *File; Time time.Time }
type ChangesPage struct{ Changes []Change; Next, NewStart string }
type Channel struct{ ID, ResourceID, Token, Address string; Expiration time.Time }
var ErrNotFound, ErrCursorExpired, ErrExportTooLarge, ErrTooLarge, ErrCannotImpersonate error

type ServiceAccount struct{ ClientEmail, PrivateKeyPEM, TokenURI string }
type TokenCache struct{ /* (connection, subject) -> token, expiry; process-wide, mutex */ }
func NewHTTPAPI(sa ServiceAccount, admin string, tokens *TokenCache, client *http.Client, budget source.Budget, errs source.ErrorMapper) API
func Rules() []source.Rule
func (c *Connector) LimitPolicies() []bridge.LimitPolicy // drive, directory, token; values in Global Constraints
```

Behaviour:
- Auth: for subject `s`, an RS256 JWT `{iss: ClientEmail, sub: s, scope, aud: TokenURI, iat: now, exp: now+1h}` exchanged at `TokenURI` with `grant_type=urn:ietf:params:oauth:grant-type:jwt-bearer`; tokens cached in memory per (connection, subject) until 5 minutes before expiry (one per user; too many to persist; this is why `k.Credentials` is only ever read, never refreshed, S6). `unauthorized_client` → config error (delegation missing); `invalid_grant` for a user → `ErrCannotImpersonate` for that subject only.
- Field masks are explicit: files `id,name,mimeType,driveId,parents,owners(emailAddress),trashed,hasAugmentedPermissions,inheritedPermissionsDisabled,permissionIds,size,modifiedTime,createdTime,webViewLink,shortcutDetails/targetId`; every shared-drive call sets `supportsAllDrives=true` and `includeItemsFromAllDrives=true`; `changes.list` uses the same file mask plus `removed,changeType,driveId,fileId`.
- Classifier: 429, and 403 with reason `userRateLimitExceeded`/`rateLimitExceeded` → rate limited; 401 → config error; 403 `insufficientPermissions`/`domainPolicy` → fail (scope-level); 403 `exportSizeLimitExceeded` → `ErrExportTooLarge`; 404 → `ErrNotFound`; **410, and 400/404 on `changes.list` naming an invalid page token → `ErrCursorExpired`**; 5xx and a body that does not parse → retry, never an empty page.
- Fixtures: `token.json`, `token_unauthorized_client.json`, `domains.json`, `users_p1.json`/`_p2.json` (active, suspended, alias), `members_derived.json` (USER, GROUP, CUSTOMER), `members_external_404.json`, `drives.json`, `drive_permissions.json`, `files_mydrive.json` (folder, doc, shortcut), `files_shared_drive.json` (`hasAugmentedPermissions`, `inheritedPermissionsDisabled`), `permissions_effective.json` (user, group, domain, anyone, `view: metadata`, `allowFileDiscovery: false`), `start_page_token.json`, `changes_p1.json` (added, trashed, removed, drive removed), `changes_gone_410.json`, `export_size_limit.json`, `watch.json`, `error_rate_limit.json`, `error_insufficient_permissions.json`.

- [ ] **Step 1: Write failing tests:** `TestServiceAccountJWT` (claims; signature verifies with the public key); `TestTokenCachedPerSubject` (two subjects, two exchanges; reuse until expiry minus 5 min); `TestUnauthorizedClientIsConfig`; `TestSuspendedUserCannotImpersonate`; `TestFilesFieldMask` (`fields` contains `permissionIds` and `inheritedPermissionsDisabled`; no request has `corpora=allDrives`); `TestSharedDriveFlags`; `TestDerivedMembershipQuery`; `TestExternalGroupNotFound`; `TestChanges410IsCursorExpired` (and the 400 `invalid page token` variant); `TestExportTooLarge`; `TestDownloadRefusesOversize`; `TestRateLimitReasons`; `TestTruncatedBodyRetried`; `TestLimitPolicies` (three policies, prefixes `/drive/v3/`, `/admin/directory/v1/`, `/token`).
- [ ] **Step 2:** `go test ./internal/bridge/connectors/gdrive/`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `gdrive: service-account auth and API client`.

### Task 4: `FakeAPI`, an in-memory domain

**Files:** Create `internal/bridge/connectors/gdrive/fake.go`, `fake_test.go`, `contract_test.go`.

**Interfaces:**
- Produces:

```go
type FakeAPI struct{ /* mutex-guarded: users, groups, drives, tree, change log per principal, channels */ }
func NewFakeAPI(domain string) *FakeAPI
var _ API = (*FakeAPI)(nil)
func (f *FakeAPI) AddUser(email string, suspended bool, aliases ...string) string // returns the directory id
func (f *FakeAPI) AddGroup(email string, members ...GroupMember)
func (f *FakeAPI) SetGroupMembers(email string, members ...GroupMember)
func (f *FakeAPI) AddSharedDrive(id, name string, perms ...Permission)
func (f *FakeAPI) SetDrivePermissions(id string, perms ...Permission)
func (f *FakeAPI) DeleteSharedDrive(id string)
func (f *FakeAPI) AddFile(file File, content []byte) // Parents decide inheritance
func (f *FakeAPI) Share(fileID string, p Permission); func (f *FakeAPI) Unshare(fileID, permID string)
func (f *FakeAPI) SetLimitedAccess(folderID string, on bool)
func (f *FakeAPI) Move(fileID, newParent string)
func (f *FakeAPI) TransferOwnership(fileID, newOwner string)
func (f *FakeAPI) Trash(fileID string); func (f *FakeAPI) Delete(fileID string)
func (f *FakeAPI) Fail(op, key string, err error) // op: "permissions", "files", "members", "changes", "download"
func (f *FakeAPI) EmptyListing(as As, on bool)
func (f *FakeAPI) ExpireChangeTokens()
func (f *FakeAPI) Notifications(on bool); func (f *FakeAPI) Pending() []Notification; func (f *FakeAPI) Deliver(n ...Notification)
type Notification struct{ Header http.Header } // X-Goog-Channel-ID, -Token, -Resource-State, -Message-Number
```

Behaviour: effective permissions as Drive computes them: an item inherits its ancestors' permissions unless a limited-access folder lies between; `permissionIds` lists effective ids; shared-drive items report `hasAugmentedPermissions` only for direct permissions; `Permissions` returns effective permissions. Every mutation appends to the change log of each principal whose view changed (the owner's corpus, or the shared drive's); a principal that can no longer see a file gets `removed: true`; tokens are log positions; `ExpireChangeTokens` makes every token return `ErrCursorExpired`. With `Notifications(true)` a change to a watched corpus queues one notification per channel with an increasing message number; creating a channel queues the `sync` notification.

**Contract test:** one scenario table run against `NewHTTPAPI` on the fixture server and a seeded `FakeAPI`; results are equal.

- [ ] **Step 1: Write failing tests:** `TestFakeInheritance`; `TestFakeLimitedAccessCutsInheritance`; `TestFakeMoveChangesPermissionIDs`; `TestFakeRemovedOnLostAccess`; `TestFakeTransferShowsInNewOwnersFeed`; `TestFakeSyncNotificationOnWatch`; `TestFakeNotificationsPerChannel`; `TestContractFakeMatchesHTTP`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `gdrive: an in-memory fake domain`.

### Task 5: Connector shell, directory, groups and the connection role

**Files:** Create `internal/bridge/connectors/gdrive/connector.go`, `settings.go`, `directory.go`, tests alongside.

**Interfaces:**
- Consumes: phase 3 `SettingsSchema` rules, `LimitPolicies`, `Validate` `Check`; phase 4 `Installer`, `InstallStep`; phase 2 `k.Identity`; phase 1 `k.Roles`.
- Produces:

```go
const Source = "gdrive"
const (DriveType syntax.NSID = "network.habitat.bridge.gdrive.drive"; MyDriveType = "network.habitat.bridge.gdrive.mydrive"
       FolderType = "network.habitat.bridge.gdrive.folder"; FileType = "network.habitat.bridge.gdrive.file")
type Options struct{ NewAPI func(k *bridge.Kit) API; Now func() time.Time }
func New(o Options) bridge.Factory
type Settings struct {
    AdminEmail string `json:"adminEmail"`
    MyDrives, SharedDrives, Push bool        // all default true
    ExcludeUsers []string `json:"excludeUsers,omitempty"`
    MaxSpaces int `json:"maxSpaces"`          // default 10000, 100..100000
    MaxAudience int `json:"maxAudience"`      // default 50000, 100..500000
}
// Closed schema (additionalProperties false); secret serviceAccountKey is writeOnly.
type directory struct{ Domains []string; Users map[string]DirUser /* by lower email, aliases included */; ByID map[string]DirUser }
func (c *Connector) loadDirectory(ctx context.Context, k *bridge.Kit, api API) (directory, error)
type groupCache struct{ /* per pass: email -> expansion or failure */ }
type expansion struct{ Emails []string; DomainWide bool; Failed error }
func (g *groupCache) expand(ctx context.Context, api API, d directory, email string) expansion
func (c *Connector) syncConnectionRole(ctx context.Context, k *bridge.Kit, d directory) (bridge.RoleID, error)
func (c *Connector) IdentityChanged(ctx context.Context, k *bridge.Kit, ch bridge.IdentityChange) error
func (c *Connector) InstallSteps(conn bridge.Connection, callbackURL string) []bridge.InstallStep
```

Behaviour:
- Install steps: (1) create a service account and download its JSON key (`Fields: serviceAccountKey`); (2) Admin console, Security, API controls, Domain-wide delegation: add the client id with the scope list (`Copy`), warning that it can take 24 hours; (3) enter a super admin's email (`Fields: adminEmail`); (4) when `Push` is on, the callback URL's domain must be registered for the service account's Google Cloud project (a Drive requirement for notification addresses).
- `Validate` (read-only, each with a remedy): `key`, `delegation` (token for `adminEmail`; remedy mentions the 24 h delay), `directory` (`Domains` and one `Users` page), `groups` (members of one group, or passes with a detail when there are none), `shared-drives`, `impersonate-user` (one `Files` page for an active non-admin user), `push` (only when `Push`: `Watch` then `Stop` on the admin's feed; failure **passes with a detail** "push unavailable, polling only", it never blocks enabling), `access-mode` (`declared` fails: phase 7).
- Obligation 10: identity is `(ClientEmail, primary domain)`; a change clears every checkpoint, truncates `gdrive_nodes` for the connection and makes `CrawlChanges` return `ErrCursorExpired`.
- `loadDirectory`: an empty or failed listing is an outage (error, no change). Suspended and archived users are kept but not active. Domains come from `Domains`; the connection's Workspace domains are all verified ones.
- `expand`: `GroupMembers` with derived membership; a `CUSTOMER` member sets `DomainWide`; `GROUP` entries not yet seen are followed (guard with `seen`, depth 10, cycles end); `USER` entries outside the Workspace domains are dropped (external members never granted); members with status other than ACTIVE are dropped; `ErrNotFound` (an external group) is an empty expansion, not a failure; any other error is `Failed`, cached for the pass so every dependent space sees it.
- `syncConnectionRole`: role `members` holds resolved, active domain users. Narrow first (all `Unassign` before `Assign`); under `k.Partial()` removals only. An unresolved active user is `Watch`ed with tag `role`.
- `IdentityChanged`: tag `role` → `syncConnectionRole`, then `k.Request(PassAccess, "")` so the person is opened on the spaces they belong to within minutes.

- [ ] **Step 1: Write failing tests:** `TestValidateAllPass`; `TestValidateDelegationMissing` (remedy mentions 24 h); `TestValidatePushFailureStillEnables`; `TestValidateRejectsDeclared`; `TestSettingsSchemaIsClosed` (an unknown key is refused; `serviceAccountKey` is writeOnly; `maxSpaces` bounds); `TestInstallStepsMentionDomainRegistration`; `TestIdentityChangeResetsEverything`; `TestSuspendedUserNotInRole`; `TestAliasResolvesToPrimary`; `TestGroupExpansionNested` (including a cycle); `TestCustomerMemberIsDomainWide`; `TestExternalMembersNeverGranted` (an external user listed directly in a group and one in a nested group); `TestExternalGroupGrantsNothing`; `TestGroupFailureIsCachedForThePass` (one API call, every caller fails); `TestEmptyDirectoryIsOutage`; `TestRoleNarrowsFirst`; `TestRoleChangeFromContentLaneIsWrongLane`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `gdrive: connector shell, directory and groups`.

### Task 6: Structure and scope assignment

**Files:** Create `internal/bridge/connectors/gdrive/models.go`, `structure.go`, tests alongside; migration `gdrive_nodes`; modify `cmd/pear/migrations/models.go`.

**Interfaces:**
- Consumes: Task 1 `k.Tx`, `RegisterConnectorModels`; Task 3 `File`.
- Produces:

```go
type Node struct { // gdrive_nodes; primary (connection, file_id); index (connection, parent); (connection, scope_key); (connection, principal)
    Connection bridge.ConnectionID
    FileID, Parent, DriveID, Owner, Principal, MimeType, Name, Link string // Principal: "drive/<id>" or "user/<dirId>"
    IsFolder, Augmented, Limited, OwnScope bool
    Fingerprint string          // sha256 of sorted permissionIds (My Drive items); "" for shared-drive items
    ScopeKey string             // where its records belong; "" = unplaced (cap reached or waiting)
    Size int64; Modified, Created time.Time
    MovedAt *time.Time          // set when ScopeKey changed for an item that has records
    Pending bool                // waiting for the destination space's access sync
}
func (c *Connector) Models() []any
func scopeKeyOf(kind, id string) string // "drive/<id>", "root/<id>", "item/<id>"
// needsOwnScope reports whether n starts a scope below parent. Roots always do.
// Shared drive item: HasAugmented || Limited. My Drive item: Limited, or the
// fingerprint differs from the parent's, or the parent is not known.
func needsOwnScope(n Node, parent *Node, sharedDrive bool) bool
// assign sets ScopeKey/OwnScope top-down over nodes and returns the keys that
// would be new spaces, in key order, and those refused by the cap.
func assign(nodes []Node, existing map[string]bool, limit int) (newKeys, refused []string, out []Node)
func spaceTypeFor(n Node) syntax.NSID // drive / mydrive / folder / file
```

Behaviour:
- **Boundary is structural, not by expanded audience** (decided): a scope starts where the permission set differs, so a Google Group's membership changing never moves records.
- A node with no known parent (the parent is not owned by a crawled principal) starts its own scope. A node under a limited-access folder is in that folder's scope if its fingerprint (or `Augmented`) equals the folder's; its own otherwise.
- `assign` orders keys, counts existing spaces first, and at `limit` marks every further new key refused: nodes of a refused scope get `ScopeKey = ""` and not a parent's key (never widen). Descendants of a refused scope inherit `""`.
- Cost, measured: `scope count` and `Σ audience sizes` are logged per access sync in the run detail.

- [ ] **Step 1: Write failing tests:** `TestSharedDriveItemsInheritUnlessAugmented`; `TestMyDriveFingerprintDecidesScope` (child equal to parent joins it; extra reader starts `item/<id>`); `TestLimitedFolderStartsScopeEvenWithEqualFingerprint`; `TestUnknownParentStartsScope`; `TestFileUnderFolderScopeJoinsIt`; `TestMovedSubtreeKeepsEqualFingerprintInFolderScope`; `TestSpaceCapNeverFallsBackToWiderSpace` (limit reached: refused keys have `ScopeKey ""`, their descendants too, existing spaces untouched); `TestAssignDeterministic` (same input in any order, same output); `TestSpaceTypeFor`; `TestNodesDeletedAtTeardown`.
- [ ] **Step 2:** Run both dialects. Expected: FAIL.
- [ ] **Step 3:** Implement; migration `gdrive_nodes`.
- [ ] **Step 4:** Run both dialects; migration check. Expected: PASS.
- [ ] **Step 5:** Commit `gdrive: tree structure and scope assignment`.

### Task 7: Audiences and `SyncAccess` (access lane)

**Files:** Create `internal/bridge/connectors/gdrive/audience.go`, `access.go`, tests alongside.

**Interfaces:**
- Consumes: Tasks 5-6; phase 1 `Spaces().List/Get/SetAudience`, `RoleAudience`, `MemberAudience`, `UnknownAudience`, `Progress`; phase 3 `k.Unreachable`, `TargetedAccessSyncer`.
- Produces:

```go
type draft struct{ Emails []string; DomainWide bool; Unknown string } // Unknown: reason, "" when readable
func readers(perms []Permission, d directory) (direct []string, groups []string, domainWide bool) // roles >= reader only
func (c *Connector) audienceOf(ctx context.Context, k *bridge.Kit, d directory, g *groupCache, perms []Permission, role bridge.RoleID, maxAudience int) bridge.Audience
func (c *Connector) SyncAccess(ctx context.Context, k *bridge.Kit) (bridge.Progress, error)
func (c *Connector) SyncAccessScope(ctx context.Context, k *bridge.Kit, scope string) (bridge.Progress, error) // scope = principal key or space key
```

Behaviour (the audience table; `accessMode: mirror`):

| Container | Audience |
| --- | --- |
| Shared drive `drive/<id>` | `DrivePermissions` expanded |
| `root/<id>` | the directory user only (no read) |
| `item/<id>` (folder or file with its own sharing) | `Permissions` of the item, which are the **effective** permissions: direct users, expanded groups, and what it inherits from its parent. A limited-access folder returns its own list only. |
| Any readable permission of `type=domain` for a Workspace domain with discovery allowed, or a group with a `CUSTOMER` member | `RoleAudience{Roles: [members]}`; if named resolved users are not holders of the role, `MemberAudience` of role holders plus them instead (never silently drop them) |
| `type=anyone`, `allowFileDiscovery=false`, `view` set, target audiences, other domains, external users | nothing |
| Permissions or any group unreadable, or audience over `maxAudience` | `UnknownAudience{Reason}` |
| Container not found (`ErrNotFound`, trashed, drive deleted) | `MemberAudience{}` (nobody now; `Prune` deletes) |
| `accessMode: org` / `admins` | every space `RoleAudience{members}` / `MemberAudience{}` |

- `SyncAccess` (access lane; the kit never creates a space here): identity check; `loadDirectory`; `syncConnectionRole`; one `groupCache` for the pass; then **every space in `k.Spaces().List()` in key order**, resumable by checkpoint `cp/access/<index>`; returns `More` when `SliceDone`, `Done` at the end. Per space: read the container's permissions as the right principal (`drive/` as admin; `item/` through its node's `Principal`; a node-less `item/` key is read as the admin and a not-found means nobody), compute the audience, call `SetAudience` (the kit skips a no-op), then write `applied/<key>` = now into `k.State`. A read that fails (`ErrCannotImpersonate`, 5xx, `Fail`) gives `UnknownAudience`, `k.Fail`, `k.Unreachable("scope", name, reason)`. Unresolved but active directory users are `Watch`ed (tag `role`); unresolvable principals are skipped, never failing the pass (S8).
- **Narrow first and partial:** within one space the kit applies removals before additions; with `k.Partial()` the pass sets only audiences that are subsets of the current one (it reads the current list through `Members(space).List()` or the role) and skips the rest.
- `SyncAccessScope`: re-syncs the spaces of one principal, or one space key; never treats other spaces as missing; never stamps `access_synced_at`.
- Everything is recomputed from the live permissions each pass: a group membership change narrows every dependent space without any content change (Review Focus 2).

- [ ] **Step 1: Write failing tests** (`FakeAPI`, `bridgetest.Env`; people ana, bo, cy are group members and directory users):
  - `TestSharedDriveAudienceExpandsGroups` (drive shared with a group containing a nested group: ana, bo read; cy does not).
  - `TestFolderWithOwnSharingHasFullList` (folder shares ana and bo, inherits the drive's cy: its space is `MemberAudience{ana, bo, cy}`, the drive space has no bo).
  - `TestLimitedFolderGetsOwnListOnly` (drive ana, bo; limited folder ana only → bo never listed on it, checked after every kit transaction).
  - `TestDomainShareIsRoleAudience`; `TestDomainShareWithExternalMemberIsMemberAudience`; `TestDomainLinkOnlyGrantsNothing` (`allowFileDiscovery=false`); `TestOtherDomainAndTargetAudienceGrantNothing`.
  - `TestAnyoneWithLinkGrantsNothing`; `TestMetadataViewNotReader`; `TestUnsharedMyDriveFileIsOwnerOnly`.
  - `TestGroupMemberRemovedNarrowsEverySpace` (remove bo from the group in `FakeAPI`; one `SyncAccess`; bo reads none of the group's spaces; no content job ran).
  - `TestUnreadableGroupIsUnknownForEveryDependentSpace` (two spaces on the group get `UnknownAudience`, a third without it is applied; bo still reads what he read; the pass is partial).
  - `TestClosedSpaceStaysClosedWhenUnknown` (a new space whose permissions fail has no audience set, `env.CanRead` false for everyone).
  - `TestPermissionsNotFoundIsNobody`; `TestAudienceOverMaxIsUnknown`.
  - `TestNarrowFirstWithinASpace` (recorded kit calls: removals before additions); `TestPartialOnlyNarrows`.
  - `TestSyncAccessResumesAcrossSlices` (cut after two spaces, `More`, second run equals one uninterrupted run).
  - `TestAccessModesOrgAndAdmins`; `TestSyncAccessScopeSpaceOnly`; `TestAccessLaneOnlyChangesAudiences` (the same call from a content-lane kit returns `ErrWrongLane`).
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run both dialects. Expected: PASS.
- [ ] **Step 5:** Commit `gdrive: mirror sharing as audiences`.

### Task 8: Content: structure listing, crawls, placing and moving records

**Files:** Create `internal/bridge/connectors/gdrive/crawl.go`, `place.go`, `content.go`, tests alongside.

**Interfaces:**
- Consumes: Tasks 5-7; phase 1 `KitRecords`, `KitItems`, checkpoints, `k.SliceDone`, `k.Fail`, `k.Retries`, `ErrCursorExpired`; phase 3 `TargetedCrawler`, `k.Request`; phase 4 `KeepSpace`, `CountInSpace`, `k.Unreachable`.
- Produces:

```go
func (c *Connector) CrawlAll(ctx context.Context, k *bridge.Kit) (bridge.Progress, error)
func (c *Connector) CrawlChanges(ctx context.Context, k *bridge.Kit) (bridge.Progress, error)
func (c *Connector) CrawlScope(ctx context.Context, k *bridge.Kit, principal string) (bridge.Progress, error) // one principal's feed (push hints)
// listStructure lists a principal's files (metadata only) into gdrive_nodes and returns whether it covered the principal.
func (c *Connector) listStructure(ctx context.Context, k *bridge.Kit, api API, p principal) (complete bool, err error)
func (c *Connector) place(ctx context.Context, k *bridge.Kit, api API, n Node) error // write or move one item's records
func exportMime(googleMime string) (mime string, ok bool) // Docs text/markdown, Sheets text/csv, Slides text/plain
```

Behaviour:
- **Records.** One `bridge.document` per file, no document for folders, shortcuts, Forms, Sites or Maps. Fields: `title`, `mimeType`, `url` (`webViewLink`), `createdAt`, `updatedAt`, `origin.author` (owner email). Google Docs/Sheets/Slides: `Export` to `exportMime`, `ErrExportTooLarge` → no text, `truncated: true`, link only. Other files: `Size` ≤ 5 MiB → `Download` and `PutBlob`, with `text/*` and JSON also filling `text`; over 5 MiB → document without blob and `k.Fail(Failure{ExternalID: id, Reason: "too-large"})` (retries skip it while the size is unchanged). No extraction from PDF or Office files (left to the builder, finding 45). Content hash includes `modifiedTime`.
- **Full crawl, two stages.** Stage `structure`: for each principal (shared drives first, then active users, sorted; `StartPageToken` saved as `cp/changes/<principal>` **before** listing), `listStructure` writes nodes through `k.Tx` and `assign`s scopes; at the end of the stage every needed space is created closed (`Spaces().Create`, which queues an access sync) up to the cap. Stage `content`: nodes by `file_id` (checkpoint `cp/full/content` = last id), `place` each; unchanged items are `Items().Touch`ed. **No record is written before the structure stage has finished** (so no file lands in a wrong space because its parent was not listed yet, and each space exists, closed, before its first record: obligation 1). Checkpoints: `cp/full/stage`, `cp/full/<principal>` (opaque page token only within one principal's listing).
- **Obligation 9.** A principal whose listing errors, or is empty while nodes exist, is skipped: `KeepSpace` on its spaces, `k.Unreachable("user"|"shared-drive", name, reason)`, its nodes untouched; a suspended user (`ErrCannotImpersonate`) the same. A full crawl that was partial sweeps nothing.
- **`place` rules (the decision this plan pins):**
  1. New item, or item already in its destination space: write.
  2. Scope changed (item has records elsewhere): **delete from the old space first** (`Records().Delete`, narrowing), set `MovedAt` if unset, then
     - destination absent: `Spaces().Create` (closed, queues an access sync) and write into it. The item is unreadable by anyone until that sync opens the space, normally within seconds;
     - destination exists: write only if `applied/<dest>` in `k.State` is newer than `MovedAt`, i.e. the destination's audience has been synced since the move was seen; otherwise `Pending = true`, `k.Request(PassAccess, dest)` and the next content pass retries. Nothing is written into an open space on the strength of the content lane alone (S1).
  3. When an item stops differing from its folder, its records move to the folder's space by rule 2, and the emptied `item/<id>` space is deleted at once if `CountInSpace == 0` and the node is no longer `OwnScope`.
  4. `ScopeKey == ""` (cap): delete the item's records, write nothing, `k.Unreachable("scope", name, "space cap reached")`.
- **Incremental (`CrawlChanges`)**: retry `k.Retries()`; per principal read `Changes(token)` through all pages from `cp/changes/<principal>`, save `Next` after each page's writes land and `NewStart` at the end; `More` on `SliceDone`. Per change:
  - `Type == "drive"` and `Removed` → request an access sync (the drive's permissions read as not found, so nobody); deletion is `Prune`'s.
  - file `Trashed` → delete its record; for a folder, its descendants (from nodes).
  - file `Removed` → delete only if `node.Principal` is this feed's principal **or** the node is unknown (a transfer or cross-drive move already processed from the new principal's feed must not be undone); in a shared-drive feed confirm with `File(id)` as the organizer: not found → delete, else keep.
  - file changed → update the node; if parent, drive or fingerprint changed, recompute its scope (and, for a folder, the subtree: pending folder ids in `k.State` `rescope/pending`, processed first in the next pass) and `place`; if the node `OwnScope` or its fingerprint or `Limited` changed in a way that changes who may read, `k.Request(PassAccess, scopeKey)`. A content pass **never calls** `SetAudience`.
  - `ErrCursorExpired` (410) for any principal → clear that principal's checkpoints (`cp/changes/*`, `rescope/pending`) and return `bridge.ErrCursorExpired` so the host schedules the full crawl.
- `CrawlScope(principal)` runs one principal's feed only, never stamps `last_crawl`.

- [ ] **Step 1: Write failing tests:** `TestDocExportedToMarkdown`; `TestExportTooLargeTruncated`; `TestBinaryUnderCapIsBlob`; `TestBinaryOverCapFailure`; `TestShortcutAndFormsSkipped`; `TestNoRecordBeforeStructureStageFinishes` (kit recorder: no `Records().Put*` before the last `Spaces().Create` of the crawl); `TestSpaceExistsClosedBeforeFirstRecord`; `TestFullCrawlResumes` (cut after one page and mid-stage; resumed equals uninterrupted); `TestStartTokenSavedBeforeListing` (a file added during the crawl arrives through the feed); `TestPrincipalListingFailureKeepsSpaces`; `TestSuspendedUserKeepsSpaces`; `TestTrashedDeletesSubtree`;
  - `TestUnsharedFileLeavesFolderSpaceFirst` (file in a folder shared with ana, bo; bo is unshared from the file; feed pass: the record leaves the folder space before any write elsewhere, `item/<id>` is created closed, `env.CanRead` for bo is false at every committed point, for ana false until the access sync, then true);
  - `TestFolderMovedIntoWiderFolderDoesNotWiden` (private folder with files moved under a folder shared with bo and cy: after the content pass bo and cy read nothing new; after `SyncAccess` its space lists exactly the effective permissions);
  - `TestMoveIntoExistingSpaceWaitsForItsAccessSync` (item merges into an existing open space: old record deleted, `Pending`, no write; after `SyncAccess` of that space and the next pass, written; readers are the space's);
  - `TestMovedBackWhenSharingStopsDiffering`; `TestEmptiedItemSpaceDeletedBeforeReuse`;
  - `TestSpaceCapNeverFallsBackToWiderSpace` (with `maxSpaces` = existing + 1: the second new scope's items are not written anywhere, a previously wider placement is deleted, coverage lists it);
  - `TestFolderMoveRescopesSubtreeAcrossSlices`; `TestOwnershipTransferNotDeleted` (new owner's feed first, then the old owner's `removed`); `TestCrossDriveMoveNotDeletedByOldFeed`; `TestSharedDriveRemovedChecksFile`;
  - `TestChangesTokenExpiredFallsBackToFullCrawl` (`ExpireChangeTokens`: returns `ErrCursorExpired`, checkpoints cleared, the next `CrawlAll` restores start tokens and a deletion made meanwhile is gone after it);
  - `TestPermissionChangeInFeedOnlyQueuesAccessSync` (`SetAudience` count zero in the content run; a targeted access job queued); `TestContentLaneCannotSetAudience` (`ErrWrongLane`).
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run both dialects. Expected: PASS.
- [ ] **Step 5:** Commit `gdrive: crawl files, follow the feed, move records without widening`.

### Task 9: Prune

**Files:** Create `internal/bridge/connectors/gdrive/prune.go`, `prune_test.go`.

**Interfaces:**
- Consumes: Task 8 `listStructure`, `place`; phase 4 `CountInSpace`.
- Produces: `func (c *Connector) Prune(ctx context.Context, k *bridge.Kit) (bridge.Progress, error)`.

Behaviour (content lane, daily; `More` on `SliceDone`):
1. **Structure backstop.** Per principal run `listStructure`, recompute scopes and `place` every node whose fingerprint, parent or drive changed since its node row; this is what finds a sharing change the feed never reported (assessments: unverified for My Drive) and bounds the "unshared file" exposure at the prune cadence. Nodes of a principal not listed, **only if the listing completed and was not empty while nodes existed**, have their records and nodes deleted.
2. Shared drives: a drive scope absent from a complete admin listing is confirmed with `SharedDrive(id)`; `ErrNotFound` at **two consecutive prunes** (finding 41) deletes its spaces.
3. Users absent from the complete directory listing at two consecutive prunes: delete their `root/<id>` and the spaces of items they alone own.
4. Delete `item/<id>` spaces with `CountInSpace == 0` whose node is gone or not `OwnScope`.
5. A principal that fails is skipped (obligation 9); under `k.Partial()` nothing is deleted.

- [ ] **Step 1: Write failing tests:** `TestPruneBackstopFindsUnseenSharingChange` (feed disabled in the fake; the daily prune moves the file out of the folder space; bo loses it); `TestPruneDeletedSharedDriveNeedsTwoPrunes`; `TestPruneDeletedUserTwice`; `TestPruneUnlistedFile`; `TestPruneSkipsFailingPrincipal`; `TestPruneEmptyListingIsOutage`; `TestPruneDropsEmptyItemSpace`; `TestPrunePartialDeletesNothing`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run both dialects. Expected: PASS.
- [ ] **Step 5:** Commit `gdrive: prune`.

### Task 10: Drive push channels

**Files:** Create `internal/bridge/connectors/gdrive/push.go`, `push_test.go`.

**Interfaces:**
- Consumes: Task 2 `Subscriber`, `PushCadence`, `k.WebhookSecret`; phase 3 `EventReceiver`, `EventReceipt`, `Challenge`, `ErrBadSignature`, `Event`, `k.Request`; Task 7-8 `SyncAccessScope`, `CrawlScope`.
- Produces:

```go
func (c *Connector) Subscribe(ctx context.Context, k *bridge.Kit, callbackURL string) (time.Time, error)
func (c *Connector) Unsubscribe(ctx context.Context, k *bridge.Kit) error
func (c *Connector) VerifyEvent(r *http.Request, body, secret []byte) (bridge.EventReceipt, error)
func (c *Connector) HandleEvent(ctx context.Context, k *bridge.Kit, e bridge.Event) error
func (c *Connector) PushWindow() time.Duration                    // 7 days: Drive sends no heartbeat, a delivery since the channels were made is the evidence
func (c *Connector) PushCadences() (access, crawl time.Duration)   // 60 min, 60 min
func channelToken(secret []byte, channelID string) string          // hex HMAC-SHA256
```

Behaviour:
- `Subscribe` (no-op returning an error when `Push` is off): one `changes.watch` channel per principal (shared drives, then active users), id random 32 chars, token `channelToken(secret, id)`, address `callbackURL`, requested expiry 7 days. Channels expiring within 24 hours are replaced (watch new, then stop old). Channel state in `k.State`: `channel/<id>` → principal, resource id, expiry; `principal/<key>` → current channel id. Returns the **earliest** expiry. At most `pushChannels` (1,000) principals are watched; if more exist, or any watch fails, channels already made are kept and `Subscribe` returns an error naming how many are missing, so the host never relaxes polling unless every principal is covered. `Unsubscribe` stops every stored channel, best effort, and clears the state.
- `VerifyEvent` (no kit): `X-Goog-Channel-Token` must equal `channelToken(secret, X-Goog-Channel-ID)` by `hmac.Equal`, else `ErrBadSignature`. `X-Goog-Resource-State: sync` → `Challenge{Status: 200}`, no event. Otherwise one event `{DedupeKey: channelID + ":" + X-Goog-Message-Number, Kind: "drive.changes", Scope: channelID}`. The body is empty: the notification carries no data.
- `HandleEvent`: channel unknown (stopped or replaced) → nothing; otherwise `k.Request(PassCrawl, principalKey)` and, **throttled to one per principal per 5 minutes** (`k.State` `lastaccess/<principal>`), `k.Request(PassAccess, principalKey)`. A notification for every edit must not become an access sync per edit. It writes no content and no audience itself.

- [ ] **Step 1: Write failing tests:** `TestSubscribeOneChannelPerPrincipal`; `TestSubscribeReturnsEarliestExpiry`; `TestRenewReplacesExpiringThenStopsOld`; `TestSubscribeOverCapReturnsErrorKeepsChannels`; `TestSubscribePushOffReturnsError`; `TestUnsubscribeStopsAll`; `TestVerifyChannelToken` (good → one event with key `<id>:<n>`; wrong token and missing token → `ErrBadSignature`); `TestSyncStateIsChallengeNotEvent`; `TestHandleEventRequestsCrawl` (a targeted crawl for the principal, no content written, no audience set); `TestEventAccessSyncThrottled` (ten events in one minute: one access request); `TestUnknownChannelIgnored`; `TestReplayedEventsHaveOneEffect` (same dedupe key stored once; same end state when delivered twice and out of order); `TestDroppedNotificationsStillConvergeByPolling`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `gdrive: push channels as hints`.

### Task 11: Conformance against the fake domain

**Files:** Create `internal/bridge/connectors/gdrive/harness_test.go`, `conformance_test.go`.

**Interfaces:**
- Consumes: phase 1 `bridgetest.Harness`, `RunConformance` (the incremental path runs against this connector, S8); phase 3 push scenarios (`PushHarness`: dropped, replayed and reordered events).
- Produces: `func TestDriveConforms(t *testing.T)`.

Harness mapping: `AddScope(id, orgWide, emails...)` → a shared drive `id` with the emails as organizers/readers and a `type=domain` permission when `orgWide`; directory users are created on first mention; `SetScopeMembers` → `SetDrivePermissions`; `BreakScopePermissions` → `Fail("permissions", id, …)`; `RemoveScope` → `DeleteSharedDrive`; `AddItem` → a text file in the drive root; `BreakItem` → `Fail("download", fileID, …)`; `MoveItem` → move to the other drive's root; `CutRunsShort` → the fake fails every second read; push → `Notifications(true)` with notifications posted to the events endpoint. Extra subtests (same `Env`): `LimitedAccessNeverInherits`, `LinkSharingNeverGrants`, `NestedGroupMembersRead`, `SharingChangeNeverWidensBeforeAccessSync`.

- [ ] **Step 1:** Write the harness and the four subtests; run with `HABITAT_TEST_PGURL`. Expected: every shared conformance subtest and the four Drive subtests PASS.
- [ ] **Step 2:** Fix the connector, never the suite, until they pass.
- [ ] **Step 3:** Commit `gdrive: passes the bridge conformance suite`.

### Task 12: Register the connector behind the flag

**Files:** Modify `cmd/pear/components.go`, `cmd/pear/migrations/models.go`; test `cmd/pear/pear_test.go`.

Behaviour: `bridge_connector` accepts `gdrive`, registering `gdrive.New(gdrive.Options{NewAPI: httpAPIOver(outboundClient, tokenCache)})` with one process-wide `TokenCache`; the registry accepts it only if `SettingsSchema` is closed and `LimitPolicies()` is non-empty (S8). Its models are always migrated. Absent flag → `ErrUnknownSource`.

- [ ] **Step 1: Write failing test** `TestBridgeConnectorFlagRegistersDrive` (flag on → source `gdrive` resolves; off → `ErrUnknownSource`; registry refuses a copy of the connector with an open schema).
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test ./internal/bridge/... ./cmd/pear/` on both dialects (Docker-only tests excluded); migration check. Expected: PASS.
- [ ] **Step 5:** Commit `pear: register the Google Drive bridge behind a flag`.

---

## Verified only against fixtures

Everything about Google is verified only against hand-written fixtures and the fake: the JWT bearer exchange and delegation errors, field masks, `permissionIds` as an inheritance fingerprint, effective permissions from `permissions.list`, `hasAugmentedPermissions` on shared-drive items, limited-access folders, Directory derived membership, change-feed semantics (`removed`, the 410), export limits, and watch channels and their headers. The fake models Drive as documented; nobody has checked it against Drive. Before enabling the flag for a customer, check against a real Workspace:

1. Whether sharing a My Drive file produces a change-feed entry or changes `modifiedTime` *(unverified)*. If not, My Drive sharing changes are seen only by the daily prune; shorten the prune cadence for that connection.
2. `inheritedPermissionsDisabled` and the limited-access behaviour (2025 change), including whether organizers of a shared drive keep access inside such a folder.
3. `permissionIds` on My Drive items as a complete fingerprint, and whether shared-drive children of a folder with direct permissions report `hasAugmentedPermissions: false`.
4. That `permissions.list` on a file returns inherited permissions as effective ones in both corpora.
5. `drives.list` and `permissions.list` with `useDomainAdminAccess=true` while impersonating a super admin; `files.list corpora=drive` while impersonating an organizer.
6. Change page token lifetime (undocumented) and the exact error for an expired token (410 versus 400/404).
7. `changes.watch` maximum expiry, the `sync` notification, header values (`X-Goog-Resource-State`, `X-Goog-Message-Number`), and the requirement that the callback domain be registered.
8. `files.export` to `text/markdown` for Docs and the `exportSizeLimitExceeded` error shape (10 MB cap).
9. Directory `members.list` with `includeDerivedMembership=true` on nested groups, member `status` values, and how `CUSTOMER` members appear.
10. Whether an internal delegated app is exempt from Google's restricted-scope assessment *(unverified)*, quota rules after 2027-04-01, and the delegation propagation delay (up to 24 h) and its error.
11. The target-audience permission shape (`…audience.googledomains.com`) and `view: published` entries.

## Open questions / assumptions

1. **Content-lane moves into an existing space wait for that space's access sync** (Task 8). The alternative, writing at once when fingerprints are equal, matches Drive's truth but lets the content lane widen who reads a record; I chose waiting. Confirm.
2. **Scope boundaries are structural** (permission set differs), not by expanded audience, so group changes never move records; the cost is a space per distinct permission set even when two sets expand to the same people.
3. **`SyncAccess` has no per-user metadata listing**: structure drift comes from the feed and the daily prune. This cuts the hourly cost the first plan worried about but makes an unseen My Drive sharing change visible only after the prune (Verification item 1).
4. **A domain-wide share with named members outside the members role becomes a `MemberAudience`** of role holders plus them, which is large and changes whenever the role does.
5. **Externally owned files shared into the domain are not crawled** (only `'me' in owners` and shared drives), and external collaborators never get access.
