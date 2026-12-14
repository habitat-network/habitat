# Bridges phase 6: `k.Relations` and the Google Drive connector — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking. Use the repo's `go-tdd` skill for every Go task.

**Goal:** First, the kit gains `k.Relations`: relationspace grants (direct user relations and a space-to-space parent relation) with the same ledger, fence, revoke-on-leave and teardown guarantees as `k.Members`, and relationspace spaces become discoverable and searchable. Then a Google Workspace domain's Drive — every user's My Drive and every shared drive — is mirrored into bridged spaces: one space per container whose sharing differs from its parent, inheritance expressed as a parent relation, limited-access folders cut off from their parent, Google Groups expanded through the Directory API, link sharing never an audience, Google Docs exported to text, binary files copied up to 5 MiB, kept current by the change feed with push notifications as hints.

**Architecture:** `internal/bridge/kit_relations.go` wraps `perms.Store` the way `kit_members.go` wraps the memberspace manager, records every user relation in `bridge_grants` and every parent relation in a new `bridge_space_parents`, and extends phase 3's kind change and phase 2's discovery to relationspace. Package `internal/bridge/connectors/gdrive` holds a `Connector` built on an interface-level client `API` with two implementations: `httpAPI` (standard library only: `net/http`, `crypto/rsa` for the service-account JWT, through `source.Requester`) and `FakeAPI` (an in-memory domain). Per-item structure (parents, owner, permission fingerprint, scope) lives in a connector-owned table written through a fenced kit transaction.

**Tech Stack:** Go, GORM (both dialects), `perms.Store` over `fgastore` (OpenFGA), `net/http`, `net/http/httptest`, `crypto/rsa`, phase 3 `internal/bridge/source`, River via `internal/jobs`, testify.

**Spec:** `docs/superpowers/specs/2026-12-07-external-bridges-design.md` ("The kit" — `k.Relations`; "Policy guidance" — relationspace row; "Worked examples: Google Drive"; "What each connector must do"; "Push and poll"; "Scale"); `docs/superpowers/specs/2026-12-11-bridge-connector-assessments.md` ("Google Drive"). Builds on phases 1–3, phase 2's discovery (`bridge_space_roles`, `ReadableCandidates`), phase 3's kind change (`ErrUnsupportedKindChange` for relationspace), and phase 4 Task 1 (install steps, admin methods, `KeepSpace`, `UnreadableScopeIsSkipped`, the `bridge_connector` flag).

## Global Constraints

- **No real Google Workspace is available.** Every Drive and Directory behaviour is built against `type API interface` in the connector package. `httpAPI` is tested only with `httptest` servers replaying hand-written JSON fixtures under `internal/bridge/connectors/gdrive/testdata/` that follow the documented Drive v3 and Admin SDK Directory v1 shapes. The conformance suite runs against `FakeAPI`. See "Verified only against fixtures".
- **`k.Relations` grants read only** (host rule 3): the only relation it writes for a user is `reader`; a parent relation is `reader → reader`. It accepts only `bridge.Member` (host rule 2).
- **Fail narrow across the FGA boundary.** OpenFGA tuples are not in the database transaction. Additions write the ledger and relation record in the fenced transaction and the tuple last; if the transaction does not commit, the kit deletes the tuple it wrote before returning the error. Removals delete the tuple first. A crash between the two leaves the source of truth narrower than or equal to the ledger, and the next access sync repairs it (`Relations.Reconcile`).
- **Parent chains are short.** A parent relation may only point to a relationspace space of the same connection, never form a cycle, and a chain may be at most 16 spaces long (OpenFGA's default resolution depth is 25); beyond that the kit refuses with `ErrParentTooDeep` and the connector flattens (direct relations for the effective audience).
- **Domain-wide delegation, impersonation only.** Credentials are a service-account key (writeOnly). Scopes: `https://www.googleapis.com/auth/drive.readonly`, `.../admin.directory.user.readonly`, `.../admin.directory.group.readonly`, `.../admin.directory.group.member.readonly`, `.../admin.directory.domain.readonly`. The connector impersonates the configured admin for Directory and `drives.list`/`permissions.list` with `useDomainAdminAccess=true`, each active user for their My Drive, and an organizer for each shared drive's files. Never `corpora=allDrives` (can return incomplete results).
- **Link sharing is not an audience** (obligation 7): `type=anyone` permissions, `allowFileDiscovery=false` entries and `view` set (`metadata`, `published`) entries grant nothing. `mirrorPublic` has no effect in this phase.
- **Space types:** `network.habitat.bridge.gdrive.drive` (shared drive roots), `network.habitat.bridge.gdrive.mydrive` (a user's My Drive root), `network.habitat.bridge.gdrive.folder`, `network.habitat.bridge.gdrive.file` (a file with its own sharing). Space key = the Drive id of the container (`drive/<id>`, `root/<user email>`, `item/<fileId>`).
- **Item external id** = Drive file id. Shortcuts are skipped (they grant nothing on their target).
- Default cadences: access **60 min** (one metadata listing per impersonated user is expensive; Open questions 3), crawl 15 min, prune 24 h. With healthy push (`PushCadence`): access 60 min, crawl 60 min, push window 24 h.
- Both dialects. Every new model needs migrations (`cmd/pear/migrations/{postgres,sqlite}`).
- Commands (no `moon`; `.superpowers/sdd/ENV.md`): `pg_ctlcluster 16 main start`; `export HABITAT_TEST_PGURL='postgres://habitat:habitat@localhost:5432/habitat_test?sslmode=disable'`; `go test -count=1 ./internal/bridge/... ./internal/perms/ ./internal/pearserver/ ./cmd/pear/`; migrations from `cmd/pear`: `go run ./schema <dialect>` into `.atlas/`, `atlas migrate diff --env sqlite <name> && atlas migrate diff --env postgres <name>`, then the ENV.md check loop; `golangci-lint fmt <changed dirs>` and `golangci-lint run <changed packages>` before each commit, never from the repo root.
- Commit messages: `bridge: ...`, `gdrive: ...`, `perms: ...`, `pear: ...`.

## Review Focus

1. **A file moved out of a shared folder into a private one.** Its readers must shrink at once: delete from the old space before writing into the new (obligation 4), and the new scope's relations narrow first. Pinned in Task 7 (`TestMoveNarrowsReaders`).
2. **A limited-access folder inside a widely shared folder.** Its children must not inherit the parent's readers: no parent relation, ever, even for one committed revision. Pinned in Task 6.
3. **A crash between the database and OpenFGA.** A relation added in a transaction that does not commit must not leave a tuple that grants read. Pinned in Task 1 (`TestFailedCommitRemovesTuple`).
4. **"Removed" in the change feed is deletion or loss of access.** An ownership transfer seen in the new owner's feed before the old owner's `removed` must not delete the item. Pinned in Task 7.
5. **Group expansion that fails half way.** A Google Group whose members cannot be listed must not leave its previous members in place (unknown means nobody for that entry) nor widen. Pinned in Task 5 and Task 6.

---

## File structure

| File | Responsibility |
| --- | --- |
| `internal/bridge/kit_relations.go` (create), `models.go` (modify) | `KitRelations`, `SpaceParent` model |
| `internal/bridge/store.go`, `kit_members.go` (modify) | `RevokeMemberGrants` and teardown dispatch by policy kind |
| `internal/bridge/kit_spaces.go` (modify) | Kind change to and from relationspace; parent cleanup on delete |
| `internal/bridge/discovery.go` (modify) | Candidates reached through parents |
| `internal/bridge/kit_tx.go` (create), `connector.go` (modify) | `k.Tx` for connector-owned tables, `ConnectorModels` |
| `internal/bridge/bridgetest/env.go` (modify) | Env builds `perms.Store` on an in-memory FGA |
| `internal/bridge/connectors/gdrive/api.go` | `API` interface and Drive/Directory types |
| `internal/bridge/connectors/gdrive/auth.go` | Service-account JWT, per-subject token cache |
| `internal/bridge/connectors/gdrive/http.go`, `classify.go` | `httpAPI`, classifier, `LimitPolicies` |
| `internal/bridge/connectors/gdrive/fake.go` | `FakeAPI` |
| `internal/bridge/connectors/gdrive/models.go` | `Node` table (connector-owned) |
| `internal/bridge/connectors/gdrive/connector.go` | `Connector`, settings, install steps, `Validate`, credential identity |
| `internal/bridge/connectors/gdrive/directory.go` | Users, groups, domains, connection role, `IdentityChanged` |
| `internal/bridge/connectors/gdrive/scope.go`, `access.go` | Scope resolution, policy mapping, `SyncAccess`, `SyncAccessScope` |
| `internal/bridge/connectors/gdrive/crawl.go`, `content.go` | `CrawlAll`, `CrawlChanges`, `CrawlScope`, export and download |
| `internal/bridge/connectors/gdrive/push.go`, `prune.go` | `Subscriber`, `EventReceiver`, `Prune` |
| `internal/bridge/connectors/gdrive/{harness,conformance}_test.go` | Harness on `FakeAPI`, `RunConformance` |
| `cmd/pear/components.go`, `cmd/pear/migrations/models.go` (modify) | Registration, connector models |

---

### Task 1: `k.Relations`

**Files:** Create `internal/bridge/kit_relations.go`, `kit_relations_test.go`; modify `internal/bridge/models.go` (`SpaceParent`, `Models()`), `internal/bridge/store.go` (`RevokeMemberGrants`), `internal/bridge/kit.go` (`Deps.Perms perms.Store`), `internal/bridge/jobs.go` (teardown), `internal/bridge/bridgetest/env.go`; migration `bridge_space_parents`.

**Interfaces:**
- Consumes: `perms.Store.WithTx/SetUserRelation/RevokeUser/SetSpaceRoleRelation/RevokeSpaceRole/ListUserSubjects/CheckUserHasSpaceRole`; `fgastore.Store`; phase 1 `Member`, fence, `bridge_grants`; `relationspace.Type`.
- Produces:

```go
type SpaceParent struct { // bridge_space_parents; primary (space); index (parent)
    Connection ConnectionID; Space habitat_syntax.SpaceURI; Parent habitat_syntax.SpaceURI
}
var ErrWrongPolicyKind, ErrParentTooDeep, ErrParentCycle error
func (k *Kit) Relations(space habitat_syntax.SpaceURI) *KitRelations
func (r *KitRelations) Put(ctx context.Context, members []Member) error        // reader user relations
func (r *KitRelations) Remove(ctx context.Context, members []Member) error
func (r *KitRelations) RemoveDIDs(ctx context.Context, dids []syntax.DID) error
func (r *KitRelations) List(ctx context.Context) ([]syntax.DID, error)           // direct relations, from the ledger
func (r *KitRelations) SetParent(ctx context.Context, parent habitat_syntax.SpaceURI) error // replaces any previous parent
func (r *KitRelations) ClearParent(ctx context.Context) error
func (r *KitRelations) Parent(ctx context.Context) (habitat_syntax.SpaceURI, bool, error)
func (r *KitRelations) Readers(ctx context.Context) ([]syntax.DID, error)        // expanded through parents (ListUserSubjects reader)
func (r *KitRelations) Reconcile(ctx context.Context) error                      // make FGA tuples equal the ledger for this space
```

Behaviour:
- Every call: `ErrNotOwned` for a space not in this connection's ledger; `ErrWrongPolicyKind` unless its `policy_kind` is relationspace. Each writing call is one fenced transaction (fence check first).
- `Put`: for each member, `bridge_grants` row (kind `member`, target = space; phase 2 discovery finds it) and `perms.WithTx(tx).SetUserRelation(did, space, reader)`. If the transaction then fails (fence, error), `RevokeUser` each tuple written before returning (Global Constraints: fail narrow).
- `Remove`/`RemoveDIDs`: `RevokeUser` and delete the rows. Removing someone not related is a no-op.
- `SetParent(parent)`: parent must be an `active` relationspace space of the same connection; walking `bridge_space_parents` from `parent` must not reach `space` (`ErrParentCycle`) and must be shorter than 16 (`ErrParentTooDeep`). Removes any previous parent relation first (narrow first), then `SetSpaceRoleRelation(parent, reader, space, reader)` and the row.
- `ClearParent`: `RevokeSpaceRole(parent, reader, space)` and delete the row.
- `Reconcile`: compare FGA direct user tuples and the space relation for the space with the ledger; delete extras first, then add missing ones. Called by connectors at the start of each scope in `SyncAccess`.
- **Host rule 2:** `RevokeMemberGrants` dispatches by the space's policy kind: memberspace → manager, relationspace → `RevokeUser`. Teardown and `KitSpaces.Delete` of a relationspace: first `ClearParent` on every space whose parent it is (children lose those readers; the connector re-scopes them), then revoke its own relations, then delete.
- `bridgetest.NewEnv` builds `perms.NewStore` on `fgastore.NewMemory` and passes it in `Deps` and to the relationspace policy used by the real `Enforcer`.

- [ ] **Step 1: Write failing tests** (`bridgetest.NewEnv`):
  - `TestRelationsPutGrantsRead` (`env.CanRead` true; member cannot write; a `bridge_grants` row exists).
  - `TestRelationsRemove`; `TestRelationsOnlyOnRelationspace` (`ErrWrongPolicyKind` for a memberspace space); `TestRelationsNotOwned`.
  - `TestParentGrantsInheritedRead` (parent P with ana; child C with parent P → ana reads C; `Readers(C)` includes ana).
  - `TestSetParentReplacesNarrowFirst` (recorded order: old relation revoked before new written).
  - `TestParentCycleRefused`; `TestParentTooDeep` (chain of 16 → 17th refused); `TestParentMustBeSameConnection`.
  - `TestFailedCommitRemovesTuple` (force the fence to fail after `SetUserRelation` → no FGA tuple, `CheckUserHasSpaceRole` false).
  - `TestReconcileRemovesStrayTuple` (write a tuple directly to FGA → `Reconcile` deletes it).
  - `TestRevokeMemberGrantsRelationspace` (member leaves; `RevokeMemberGrants`; rejoins → cannot read).
  - `TestDeleteParentClearsChildren` (delete P → C's parent row and space relation gone; ana cannot read C).
  - `TestFencedRelationsChangeNothing`.
- [ ] **Step 2:** `go test ./internal/bridge/...` with and without `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement; migration `bridge_space_parents`.
- [ ] **Step 4:** Run; migration check. Expected: PASS.
- [ ] **Step 5:** Commit `bridge: relationspace grants in the kit`.

### Task 2: Host support: relationspace kind changes, discovery through parents, connector-owned tables

**Files:** Modify `internal/bridge/kit_spaces.go` (+ test), `internal/bridge/discovery.go` (+ test), `internal/bridge/connector.go`; create `internal/bridge/kit_tx.go` (+ test); modify `cmd/pear/migrations/models.go`, `internal/bridge/jobs.go` (teardown).

**Interfaces:**
- Consumes: Task 1; phase 3 `KitSpaces.SetPolicy` kind change, `ErrUnsupportedKindChange`; phase 2 `ReadableCandidates`, `Discovery.List`.
- Produces:

```go
// Tx runs fn in one fenced transaction for a connector's own tables. Rows must
// carry the connection id; teardown deletes them.
func (k *Kit) Tx(ctx context.Context, fn func(tx *gorm.DB) error) error
// Optional connector-package interface: models whose rows have a `connection` column.
type ConnectorModels interface { Models() []any }
func RegisterConnectorModels(models ...any) // called from a connector package's init; migrations/models.go includes them
```

Behaviour:
- **Kind change from relationspace** (to memberspace, atgrp, personalspace): in the fenced transaction, `ClearParent` on every child that points at this space, `ClearParent` on the space, `RemoveDIDs` of every related member, then phase 3's apply step. **To relationspace**: phase 3's revoke step for the old kind, then the relationspace policy with no relations. `ErrUnsupportedKindChange` is removed. Grants for the new kind are the connector's next calls (narrow first).
- **Discovery:** `ReadableCandidates` gains a fifth branch: spaces reachable from the member's direct grants through `bridge_space_parents` (a recursive CTE, depth ≤ 16, both dialects), still keyset-paged by space URI. Every candidate is still re-checked through the real enforcer.
- `k.Tx` is the only way a connector writes its own tables; fenced like every kit write. Teardown deletes, for each registered connector model, rows `WHERE connection = ?`.

- [ ] **Step 1: Write failing tests:** `TestKindChangeRelationspaceToAtgrp` (ana via relation, bo via a child's parent; move parent to atgrp with the connection role held by cy → ana and bo cannot read parent or child; no tuple remains); `TestKindChangeToRelationspace` (memberspace ana → relationspace with nobody → ana cannot read); `TestKindChangeRelationspaceNeverWidens` (reader probe after each transaction); `TestDiscoveryThroughParent` (ana related on P; C with parent P → `listSpaces` returns P and C); `TestDiscoveryParentDepthBounded`; `TestKitTxFenced` (closed fence → fn's write rolled back, `ErrFenced`); `TestTeardownDeletesConnectorRows`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL` and without. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `bridge: relationspace kind changes, discovery through parents, connector tables`.

### Task 3: The Drive `API`, service-account auth and the HTTP client

**Files:** Create `internal/bridge/connectors/gdrive/api.go`, `auth.go`, `http.go`, `classify.go`, tests alongside, `testdata/*.json`.

**Interfaces:**
- Consumes: phase 3 `source.Requester`, `source.Rule`, `source.DefaultRules`, `source.DoJSON`, `source.Page`, `source.Budget`, `source.ErrorMapper`; `bridge.LimitPolicy`.
- Produces:

```go
type As struct { User string; Drive string } // who to impersonate; Drive set for a shared drive's corpus
type API interface {
    Domains(ctx context.Context) ([]Domain, error)                                       // directory domains.list (admin)
    Users(ctx context.Context, page string) (source.Page[DirUser], error)                 // directory users.list customer=my_customer
    GroupMembers(ctx context.Context, group, page string) (source.Page[GroupMember], error) // members.list includeDerivedMembership=true; ErrNotFound for external groups
    SharedDrives(ctx context.Context, page string) (source.Page[SharedDrive], error)      // drives.list useDomainAdminAccess=true
    SharedDrive(ctx context.Context, id string) (SharedDrive, error)                      // drives.get useDomainAdminAccess=true
    DrivePermissions(ctx context.Context, driveID, page string) (source.Page[Permission], error) // permissions.list on the drive id, useDomainAdminAccess
    Files(ctx context.Context, as As, page string, metadataOnly bool) (source.Page[File], error)  // files.list corpora=user ('me' in owners) or corpora=drive
    File(ctx context.Context, as As, id string) (File, error)
    Permissions(ctx context.Context, as As, fileID, page string) (source.Page[Permission], error) // supportsAllDrives
    StartPageToken(ctx context.Context, as As) (string, error)
    Changes(ctx context.Context, as As, token string) (ChangesPage, error)                // ErrCursorExpired on an invalid token
    Export(ctx context.Context, as As, id, mime string) ([]byte, error)                   // ErrExportTooLarge
    Download(ctx context.Context, as As, id string, max int64) ([]byte, error)            // ErrTooLarge
    Watch(ctx context.Context, as As, ch Channel) (Channel, error)                        // changes.watch
    Stop(ctx context.Context, as As, ch Channel) error                                    // channels.stop
}
type Domain struct { Name string; Primary, Verified bool }
type DirUser struct { ID, PrimaryEmail string; Aliases []string; Suspended, Archived, IsAdmin bool }
type GroupMember struct { Email, Type, Status string } // Type USER | GROUP | CUSTOMER
type SharedDrive struct { ID, Name string }
type File struct {
    ID, Name, MimeType, DriveID, WebViewLink string; Parents []string; Owners []string
    Trashed, OwnedByMe, HasAugmentedPermissions, InheritedPermissionsDisabled bool
    PermissionIDs []string; Permissions []Permission; Size int64; ModifiedTime, CreatedTime time.Time
    ShortcutTarget string
}
type Permission struct {
    ID, Type, Role, EmailAddress, Domain, View string; AllowFileDiscovery bool; Deleted bool
    Details []PermissionDetail // shared drives only
}
type PermissionDetail struct { PermissionType, Role, InheritedFrom string; Inherited bool }
type Change struct { Type string; FileID, DriveID string; Removed bool; File *File; Time time.Time }
type ChangesPage struct { Changes []Change; Next, NewStart string }
type Channel struct { ID, ResourceID, Token, Address string; Expiration time.Time }
var ErrNotFound, ErrCursorExpired, ErrExportTooLarge, ErrTooLarge, ErrCannotImpersonate error

type ServiceAccount struct { ClientEmail, PrivateKeyPEM, TokenURI string } // from the key JSON
type TokenCache struct{ /* (connection, subject) → token, expiry; process-wide, mutex */ }
func NewHTTPAPI(sa ServiceAccount, admin string, tokens *TokenCache, client *http.Client, budget source.Budget, errs source.ErrorMapper) API
func Rules() []source.Rule
func LimitPolicies() []bridge.LimitPolicy
```

Behaviour:
- Auth: for subject `s`, an RS256 JWT `{iss: ClientEmail, sub: s, scope: <scopes>, aud: TokenURI, iat: now, exp: now+1h}` exchanged at `TokenURI` with `grant_type=urn:ietf:params:oauth:grant-type:jwt-bearer`. Tokens are cached per (connection, subject) until 5 minutes before expiry, in memory only (one per impersonated user; too many to persist). `unauthorized_client` → `ConfigFailure` (delegation not configured); `invalid_grant` for a user (suspended, deleted) → `ErrCannotImpersonate` for that subject only.
- Field masks are explicit: files `id,name,mimeType,driveId,parents,owners(emailAddress),trashed,ownedByMe,hasAugmentedPermissions,inheritedPermissionsDisabled,permissionIds,permissions(id,type,role,emailAddress,domain,view,allowFileDiscovery,deleted),size,modifiedTime,createdTime,webViewLink,shortcutDetails/targetId`; metadata-only listing drops `permissions`, `size`, times. Shared-drive calls always set `supportsAllDrives=true` and `includeItemsFromAllDrives=true`.
- Classifier: 429, and 403 with `reason` `userRateLimitExceeded`/`rateLimitExceeded` → `RateLimited`; 401 → `ConfigFailure`; 403 `insufficientPermissions`/`domainPolicy` → `Fail` (scope-level); 403 `exportSizeLimitExceeded` → `ErrExportTooLarge`; 404 → `ErrNotFound`; 400 or 404 on `changes.list` with `invalid`/`notFound` page token → `ErrCursorExpired`; 5xx → retry.
- `LimitPolicies`: `drive` (prefix `/drive/v3/`, 10/s burst 20 per connection), `directory` (prefix `/admin/directory/v1/`, 5/s), `token` (prefix `/token`, 5/s).

Fixtures: `token.json`, `token_unauthorized_client.json`, `domains.json`, `users_p1.json`/`_p2.json` (active, suspended, alias), `members_derived.json` (USER, nested GROUP flattened, CUSTOMER), `members_external_404.json`, `drives.json`, `drive_permissions.json` (organizer, fileOrganizer, reader, group, domain), `files_mydrive.json` (folder, doc, shortcut, file shared with anyone-with-link, `view: metadata` entry, target audience domain), `files_shared_drive.json` (`hasAugmentedPermissions`, `inheritedPermissionsDisabled`), `permissions_details.json` (`inherited` true/false), `start_page_token.json`, `changes_p1.json` (added, trashed, removed, drive change), `changes_invalid_token.json`, `export_size_limit.json`, `watch.json`, `error_rate_limit.json`, `error_insufficient_permissions.json`.

- [ ] **Step 1: Write failing tests:** `TestServiceAccountJWT` (claims; signature verifies with the public key); `TestTokenCachedPerSubject` (two subjects → two exchanges; reuse until expiry−5 min); `TestUnauthorizedClientIsConfig`; `TestSuspendedUserCannotImpersonate`; `TestFilesFieldMask` (request `fields` contains `permissionIds` and `inheritedPermissionsDisabled`; never `corpora=allDrives`); `TestSharedDriveFlags`; `TestDerivedMembershipQuery`; `TestExternalGroupNotFound`; `TestChangesInvalidTokenIsCursorExpired`; `TestExportTooLarge`; `TestDownloadRefusesOversize`; `TestRateLimitReasons`; `TestTruncatedBodyRetried`.
- [ ] **Step 2:** `go test ./internal/bridge/connectors/gdrive/`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `gdrive: service-account auth and API client`.

### Task 4: `FakeAPI`, an in-memory domain

**Files:** Create `internal/bridge/connectors/gdrive/fake.go`, `fake_test.go`, `contract_test.go`.

**Interfaces:**
- Produces:

```go
type FakeAPI struct{ /* mutex-guarded domain: users, groups, drives, file tree, change log, channels */ }
func NewFakeAPI(domain string) *FakeAPI
var _ API = (*FakeAPI)(nil)
func (f *FakeAPI) AddUser(email string, suspended bool)
func (f *FakeAPI) AddGroup(email string, members ...GroupMember)
func (f *FakeAPI) AddSharedDrive(id, name string, perms ...Permission)
func (f *FakeAPI) SetDrivePermissions(id string, perms ...Permission)
func (f *FakeAPI) DeleteSharedDrive(id string)
func (f *FakeAPI) AddFile(file File, content []byte) // parents decide inheritance; inline perms are the item's own
func (f *FakeAPI) Share(fileID string, p Permission); func (f *FakeAPI) Unshare(fileID, permID string)
func (f *FakeAPI) SetLimitedAccess(folderID string, on bool)
func (f *FakeAPI) Move(fileID, newParent string)
func (f *FakeAPI) TransferOwnership(fileID, newOwner string)
func (f *FakeAPI) Trash(fileID string); func (f *FakeAPI) Delete(fileID string)
func (f *FakeAPI) Fail(op, key string, err error) // op: "permissions", "files", "members", "changes"; key: drive, user, group or file id
func (f *FakeAPI) EmptyListing(as As, on bool)
func (f *FakeAPI) ExpireChangeTokens()
func (f *FakeAPI) Notifications(on bool); func (f *FakeAPI) Pending() []Notification; func (f *FakeAPI) Deliver(n ...Notification)
type Notification struct { Header http.Header } // X-Goog-Channel-ID, -Token, -Resource-State, -Message-Number
```

Behaviour: the fake computes effective permissions like Drive: a child inherits its ancestors' permissions unless an ancestor between them has limited access; `permissionIds` lists effective ids; shared-drive items report `hasAugmentedPermissions` and `permissionDetails` (inherited flags) instead of inline permissions; My Drive items carry inline effective permissions. Every mutation appends to the change log of each principal whose view changed (owner's corpus, or the shared drive's), with `removed: true` when the principal can no longer see the file; tokens are positions in the log; `ExpireChangeTokens` invalidates all. With `Notifications(true)`, a change to a watched corpus queues one notification per channel.

**Contract test:** one scenario table run against `NewHTTPAPI` on the fixture server and a seeded `FakeAPI`; results must be equal.

- [ ] **Step 1: Write failing tests:** `TestFakeInheritance`; `TestFakeLimitedAccessCutsInheritance`; `TestFakeMoveChangesPermissionIDs`; `TestFakeRemovedOnLostAccess`; `TestFakeTransferShowsInNewOwnersFeed`; `TestFakeNotificationsPerChannel`; `TestContractFakeMatchesHTTP`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `gdrive: an in-memory fake domain`.

### Task 5: Connector shell, directory identity, groups and the connection role

**Files:** Create `internal/bridge/connectors/gdrive/connector.go`, `directory.go`, `models.go`, tests alongside; modify `cmd/pear/migrations/models.go`; migration `gdrive_nodes`.

**Interfaces:**
- Consumes: Task 2 `ConnectorModels`, `k.Tx`; phase 1–3 connector surface; phase 4 `Installer`.
- Produces:

```go
const Source = "gdrive"
const (DriveType syntax.NSID = "network.habitat.bridge.gdrive.drive"; MyDriveType = "network.habitat.bridge.gdrive.mydrive"
       FolderType = "network.habitat.bridge.gdrive.folder"; FileType = "network.habitat.bridge.gdrive.file")
type Options struct { NewAPI func(k *bridge.Kit) API; Now func() time.Time }
func New(o Options) bridge.Factory
type Settings struct {
    AdminEmail string `json:"adminEmail"`; MyDrives bool `json:"myDrives"`; SharedDrives bool `json:"sharedDrives"` // both default true
    Push bool `json:"push"`                     // default true
    ExcludeUsers []string `json:"excludeUsers,omitempty"`
}
// Secret (writeOnly): serviceAccountKey (the JSON key file).
type Node struct { // gdrive_nodes; primary (connection, file_id); index (connection, parent); index (connection, scope_key)
    Connection bridge.ConnectionID; FileID, Parent, DriveID, Owner, MimeType string
    IsFolder bool; Fingerprint string; ScopeKey string; OwnScope bool; Limited bool
}
func (c *Connector) Models() []any
type directory struct { Domains []string; Users map[string]DirUser /* by lower email, incl. aliases */ }
func (c *Connector) loadDirectory(ctx context.Context, k *bridge.Kit, api API) (directory, error)
func (c *Connector) expandGroup(ctx context.Context, api API, email string, seen map[string]bool) (emails []string, domainWide bool, ok bool, err error)
func (c *Connector) syncConnectionRole(ctx context.Context, k *bridge.Kit, d directory) error
func (c *Connector) IdentityChanged(ctx context.Context, k *bridge.Kit, ch bridge.IdentityChange) error
```

Behaviour:
- Install steps: (1) "Create a service account and download its JSON key" (`Fields: serviceAccountKey`). (2) "In the Admin console, Security → API controls → Domain-wide delegation, add the client id with these scopes" — `Copy` is the scope list; body warns propagation can take up to 24 hours. (3) "Enter a super admin's email to impersonate for directory reads" (`Fields: adminEmail`).
- `Validate` checks: `key` (parses, RS256 key); `delegation` (token for `adminEmail` → remedy step 2, mentioning the 24 h delay); `directory` (`Domains` and one `Users` page); `groups` (`GroupMembers` on one group, or passes with a detail when there are none); `shared-drives` (`SharedDrives` succeeds); `impersonate-user` (`Files` for one active non-admin user, metadata only); `access-mode` (`declared` fails). Read-only.
- **Obligation 10:** the identity is `(ClientEmail, customer id from Domains/primary)`; a change clears every checkpoint and change token, empties `gdrive_nodes` for the connection, and `CrawlChanges` returns `ErrCursorExpired`.
- `loadDirectory`: all users (an empty or failed listing is an outage: error, no change); suspended and archived users are kept but not active.
- `expandGroup`: `GroupMembers` with derived membership; `CUSTOMER` → `domainWide`; nested `GROUP` entries already flattened by the API are followed only if returned as groups (guard with `seen`); external groups (`ErrNotFound`) → `ok = true` with no emails (their members never resolve); any other error → `ok = false` (**unknown means nobody** for this entry; the caller treats the scope as unreadable).
- Principals are email only: primary email, then aliases, through `ResolveAny`; unresolved → `Watch(email, tag)`. Workspace emails are authoritative.
- `syncConnectionRole`: role `members` = resolved, active (not suspended, not archived) domain users. Narrow first (all `Unassign` before `Assign`); under `k.Partial()` removals only.
- `IdentityChanged`: tag `role` → role re-evaluation for that user; tag `scope/<key>` → `SyncAccessScope(key)`.

- [ ] **Step 1: Write failing tests:** `TestValidateAllPass`; `TestValidateDelegationMissing` (remedy mentions 24 h); `TestValidateRejectsDeclared`; `TestIdentityChangeResetsEverything`; `TestSuspendedUserNotInRole`; `TestAliasResolves`; `TestGroupExpansionNested`; `TestCustomerMemberIsDomainWide`; `TestExternalGroupGrantsNothing`; `TestGroupFailureIsUnknown`; `TestEmptyDirectoryIsOutage`; `TestRoleNarrowsFirst`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement; migration `gdrive_nodes`.
- [ ] **Step 4:** Run; migration check. Expected: PASS.
- [ ] **Step 5:** Commit `gdrive: connector shell, directory and groups`.

### Task 6: Scopes and access sync

**Files:** Create `internal/bridge/connectors/gdrive/scope.go`, `access.go`, tests alongside.

**Interfaces:**
- Consumes: Tasks 1, 2, 5; phase 1 `KitSpaces`, `KitRoles`; phase 3 kind change, `k.Unreachable`, `TargetedAccessSyncer`.
- Produces:

```go
type audience struct { Users []string; DomainWide bool; Unknown bool } // emails
func (c *Connector) ownAudience(ctx context.Context, api API, d directory, perms []Permission) audience
func needsOwnScope(f File, parent Node, details []PermissionDetail) bool
type scopePlan struct { Key string; Type syntax.NSID; Name, URL string; Parent string /* scope key */; Limited bool; Own audience }
func (c *Connector) planScopes(ctx context.Context, k *bridge.Kit, api API, d directory, as As, root scopePlan) ([]scopePlan, error) // top-down
func (c *Connector) applyScope(ctx context.Context, k *bridge.Kit, p scopePlan, parentPolicy string) error
func (c *Connector) SyncAccess(ctx context.Context, k *bridge.Kit) error
func (c *Connector) SyncAccessScope(ctx context.Context, k *bridge.Kit, key string) error
```

Behaviour — mapping (assessments, Drive table; design worked example), `accessMode: mirror`:

| Drive | Scope and policy |
| --- | --- |
| Shared drive | `drive/<id>`, relationspace, direct relations for resolved users and expanded group members of the drive's permissions |
| My Drive root of a user | `root/<email>`, relationspace with the owner only |
| Folder or file whose sharing differs from its parent (shared drive: `hasAugmentedPermissions` or a `permissionDetails` entry with `inherited=false`; My Drive: a `permissionIds` set different from the parent's) | `item/<id>`, relationspace, parent relation to the parent's scope plus direct relations for its own extra readers |
| Limited-access folder (`inheritedPermissionsDisabled`) | `item/<id>`, relationspace, direct relations for its full permission list, **no parent relation** |
| Any scope whose audience (own or inherited, not cut by a limited-access folder) includes `type=domain` for a Workspace domain, or a group with a `CUSTOMER` member | `org.atgrp.policy` granting the connection role |
| Folder or file with no sharing of its own | no scope: its records go in the nearest scope above it |
| `type=anyone`, `allowFileDiscovery=false`, any entry with `view` set, target audiences, other domains, external users | nothing (obligation 7; unresolved) |
| Permissions or group expansion unreadable | relationspace with no relations and no parent: **nobody** (obligation 2) |
| `accessMode: org` | every scope atgrp with the connection role |
| `accessMode: admins` | every scope relationspace with nobody |

All Drive scopes use relationspace (never memberspace) so any scope can be a parent; this is a deliberate variation on the design's table for "unshared My Drive file" (Open questions 1). A child of an atgrp (domain-wide) scope that is not limited-access is atgrp too (its audience includes the domain).

- `SyncAccess`: identity check; `loadDirectory`; `syncConnectionRole`; principals = shared drives (admin listing; organizer = first active domain user with role `organizer` from `DrivePermissions`; none → `k.Unreachable("shared-drive", name, "no organizer in the domain")` and nobody) and active users (`MyDrives` on, not excluded). Per principal: metadata-only `Files` listing (**an error, or an empty listing while nodes exist for that principal, is an outage: skip the principal, change nothing**; obligation 9); build the tree; for items whose `permissionIds` fingerprint changed (or new), read their permissions (shared drives: `Permissions` only where `hasAugmentedPermissions`); write nodes through `k.Tx`; `planScopes` top-down; `applyScope` each, parents before children.
- `applyScope` (**obligation 1** for the crawl, which calls the same function; **obligation 3**): `Spaces().Get`; absent → `Create(type, key, policy)`; present and kind differs → `SetPolicy` (Task 2: revoke first); then for relationspace: `Reconcile`, `RemoveDIDs` of readers no longer listed, `ClearParent` if the plan has none or another, then `Put` new readers and `SetParent`. A depth over 16 (`ErrParentTooDeep`) → flatten: direct relations for the union of the ancestors' own readers.
- A scope that disappeared from a complete principal listing → nobody now (obligation 5); deletion is Prune's.
- **Partial (obligation 6):** with `k.Partial()`, only removals, `ClearParent` and nobody-transitions; no create, no `Put`, no `SetParent`.
- `SyncAccessScope(key)`: re-plans that scope and its descendants from `gdrive_nodes` and a fresh `File`/`Permissions` read of the scope's item; never treats others as missing.

- [ ] **Step 1: Write failing tests** (`FakeAPI`, `bridgetest.Env`):
  - `TestSharedDriveMembersRead`; `TestGroupMembersExpanded`.
  - `TestFolderWithExtrasInheritsAndAdds` (drive ana; folder adds bo → bo reads folder, not the drive; ana reads both).
  - `TestLimitedAccessFolderNoParent` (drive ana, bo; limited folder with ana only → bo never reads it, checked after each kit transaction).
  - `TestDomainShareIsConnectionRole`; `TestOtherDomainShareGrantsNothing`; `TestTargetAudienceIsNobody`.
  - `TestAnyoneWithLinkGrantsNothing`; `TestMetadataViewNotReader`.
  - `TestUnshareNarrowsFirst` (recorded order: `RemoveDIDs` before any `Put`).
  - `TestDrivePermissionsFailureIsNobody`; `TestGroupFailureDoesNotWiden`.
  - `TestEmptyPrincipalListingIsOutage`; `TestNoOrganizerUnreachable`.
  - `TestParentChainTooDeepFlattens`.
  - `TestOrgAndAdminsModes`; `TestPartialOnlyNarrows`; `TestSyncAccessScopeSubtree`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `gdrive: mirror sharing as scopes and relations`.

### Task 7: Content: full crawl, the change feed, export and download

**Files:** Create `internal/bridge/connectors/gdrive/crawl.go`, `content.go`, tests alongside.

**Interfaces:**
- Consumes: Task 6 `applyScope`, `planScopes`; phase 1 `KitRecords`, `KitItems`, checkpoints, `k.SliceDone`, `k.Fail`, `k.Retries`, `ErrCursorExpired`; phase 3 `TargetedCrawler`; phase 4 `KeepSpace`, `CountInSpace`.
- Produces:

```go
func (c *Connector) CrawlAll(ctx context.Context, k *bridge.Kit) error
func (c *Connector) CrawlChanges(ctx context.Context, k *bridge.Kit) error
func (c *Connector) CrawlScope(ctx context.Context, k *bridge.Kit, principalKey string) error // one principal's change feed
func (c *Connector) putFile(ctx context.Context, k *bridge.Kit, api API, as As, f File, scope habitat_syntax.SpaceURI) error
func exportMime(googleMime string) (mime string, ok bool) // Docs → text/markdown, Sheets → text/csv, Slides → text/plain
```

Behaviour:
- **Records.** One `bridge.document` per file (folders have none): `title`, `mimeType`, `url` (`webViewLink`), `createdAt`, `updatedAt`, `origin.author` = owner email (DID when the owner resolves). Google Docs/Sheets/Slides: `Export` to `exportMime`; `ErrExportTooLarge` → no text, `truncated: true`, link only. Other files: `Size` ≤ 5 MiB → `Download` and `PutBlob`; `text/*` and JSON also fill `text`; over 5 MiB → document without blob and `k.Fail(Failure{ExternalID: id, Reason: "too-large"})` (retries skip it while the size is unchanged). Shortcuts, Forms, Sites, Maps, folders: no document. Content hash includes `modifiedTime` so unchanged files cost one metadata read.
- **Full crawl:** per principal (shared drives first, then users), save `StartPageToken(as)` as `cp/changes/<principal>` before listing (so nothing between listing and feed is lost); full `Files` listing with permissions; nodes and scopes as in Task 6 (`applyScope` before any record of that scope — **obligation 1**); `putFile` into the nearest scope; checkpoint `cp/full/<principal>` = the page token of the current principal's listing and the index of the principal (Drive page tokens are opaque; they live only within one principal's resumable listing). Only files owned by the principal are crawled in My Drive (`'me' in owners`), so each My Drive file has one crawl principal. **Obligation 9:** a principal whose listing errors or is empty while nodes exist → `KeepSpace` on every space of that principal, `k.Unreachable("user"|"shared-drive", name, reason)`; `ErrCannotImpersonate` (suspended user) the same.
- **Incremental (`CrawlChanges`):** retry `k.Retries()`; per principal, `Changes(token)` through all pages, then save `NewStart`. For each change:
  - `Type == "drive"` and `Removed` → the shared drive's scope to nobody now; deletion is Prune's.
  - file `Trashed` → `Records().Delete(id)` and, for a folder, its descendants (from `gdrive_nodes`).
  - file `Removed` in a My Drive feed → delete only if `gdrive_nodes.Owner` is still this principal (an ownership transfer already processed from the new owner's feed is not undone; Review Focus 4). In a shared-drive feed → `File(id)` as the organizer: `ErrNotFound` → delete; otherwise keep.
  - file changed → update its node; if `Parent`, `DriveID` or the permission fingerprint changed, re-plan the affected scope subtree (`SyncAccessScope`-equivalent narrowing first), then `putFile` into the (possibly new) scope. A move is delete-then-create (**obligation 4**, enforced by `KitRecords.Put*`), and for a folder every descendant record moves.
  - `ErrCursorExpired` for any principal → clear that principal's checkpoints and return `ErrCursorExpired` (host schedules a full crawl).
- `CrawlScope(principalKey)` runs the change feed of one principal (push hints).

- [ ] **Step 1: Write failing tests:** `TestDocExportedToMarkdown`; `TestExportTooLargeTruncated`; `TestBinaryUnderCapIsBlob`; `TestBinaryOverCapFailure`; `TestShortcutSkipped`; `TestNoRecordBeforePolicy`; `TestFullCrawlResumes` (cut after one page; resumed equals uninterrupted); `TestStartTokenSavedBeforeListing` (a file added during the full crawl appears via the feed); `TestTrashedDeletesSubtree`; `TestMoveNarrowsReaders` (file from a folder shared with bo into ana's private folder: deleted from the old space first; bo cannot read it at any committed point); `TestFolderMoveRescopesSubtree`; `TestOwnershipTransferNotDeleted` (new owner's feed first, then old owner's `removed` → record still present, in the new owner's scope); `TestSharedDriveRemovedChecksFile`; `TestCursorExpiredFallsBack`; `TestSuspendedUserKeepsSpaces`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `gdrive: crawl files and follow the change feed`.

### Task 8: Push channels and prune

**Files:** Create `internal/bridge/connectors/gdrive/push.go`, `prune.go`, tests alongside.

**Interfaces:**
- Consumes: phase 3 `Subscriber`, `EventReceiver`, `PushCadence`, `k.Request`, `PassCrawl`, `ErrBadSignature`, `Challenge`.
- Produces:

```go
func (c *Connector) Subscribe(ctx context.Context, k *bridge.Kit, callbackURL string) (time.Time, error)
func (c *Connector) Unsubscribe(ctx context.Context, k *bridge.Kit) error
func (c *Connector) VerifyEvent(r *http.Request, body []byte, secret []byte) (bridge.EventReceipt, error)
func (c *Connector) HandleEvent(ctx context.Context, k *bridge.Kit, e bridge.StoredEvent) error
func (c *Connector) PushWindow() time.Duration; func (c *Connector) PushCadences() (time.Duration, time.Duration)
func channelToken(secret []byte, channelID string) string // hex HMAC-SHA256
func (c *Connector) Prune(ctx context.Context, k *bridge.Kit) error
```

Behaviour:
- `Subscribe` (when `Push` is on): one `changes.watch` channel per principal (each active user with My Drive crawled, each shared drive), id = random 32-char, token = `channelToken(webhookSecret, id)`, requested expiration 7 days; channels expiring within 24 h are replaced (watch new, then stop old). Channel id → principal kept in `k.State` `channel/<id>`. Returns the earliest expiration. Failure for one principal is logged and that principal is left to polling; all failing → error. `Unsubscribe` stops every stored channel (best effort).
- `VerifyEvent` (no kit): `X-Goog-Channel-Token` must equal `channelToken(secret, X-Goog-Channel-ID)` (`hmac.Equal`), else `ErrBadSignature`. `X-Goog-Resource-State: sync` → `Challenge{Status: 200}`, nothing stored. Otherwise one event `{DedupeKey: channelID+":"+X-Goog-Message-Number, Kind: "drive.changes", Scope: channelID}`. Bodies are empty (a hint, assessments).
- `HandleEvent`: look up the channel's principal; unknown (stopped channel) → nothing; else `k.Request(PassCrawl, principalKey)`. Never writes content or grants itself.
- **Prune** (daily): (1) shared drives: complete admin listing (outage rule); a drive scope absent → `SharedDrive(id)`: `ErrNotFound` → delete the drive's spaces (children first: `KitSpaces.Delete` clears parents, Task 1). (2) users: a user absent from the complete directory listing at two consecutive prunes → delete their `root/<email>` and owned spaces. (3) per principal, metadata-only listing; **only if it completed and was not empty while nodes existed**, delete records and nodes of files not listed, and delete `item/<id>` scopes whose item is gone or no longer has its own sharing (its records were already moved by the crawl). A principal that fails is skipped (obligation 9). (4) Under `k.Partial()` nothing is deleted.

- [ ] **Step 1: Write failing tests:** `TestSubscribeOneChannelPerPrincipal`; `TestRenewReplacesExpiring`; `TestUnsubscribeStopsAll`; `TestVerifyChannelToken` (good → event; wrong token → `ErrBadSignature`); `TestSyncStateIsChallenge`; `TestHandleEventRequestsCrawl` (a `bridge_targeted` crawl job for the principal; no content written by the handler); `TestPruneDeletedSharedDrive`; `TestPruneDeletedUserTwice`; `TestPruneUnlistedFile`; `TestPruneSkipsFailingPrincipal`; `TestPruneEmptyListingIsOutage`; `TestPruneDropsScopeThatLostOwnSharing`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `gdrive: push channels and prune`.

### Task 9: Conformance against the fake domain

**Files:** Create `internal/bridge/connectors/gdrive/harness_test.go`, `conformance_test.go`.

**Interfaces:**
- Produces: `func TestDriveConforms(t *testing.T)` with a harness implementing `Harness`, `PushHarness`, `ScopeListingBreaker`.

Harness mapping: `AddScope(id, orgWide, emails...)` → a shared drive `id` whose permissions are the emails as `organizer`/`reader` users, plus a `type=domain` permission when `orgWide`; directory users are created on first mention (domain = the env's mapped domain); the directory is seeded with `ana@` and `bo@` only. `SetScopeMembers` → `SetDrivePermissions`; `BreakScopePermissions` → `Fail("permissions", id, …)`; `RemoveScope` → `DeleteSharedDrive`; `AddItem` → a text file in the drive root; `BreakItem` → `Fail("download", fileID, …)`; `MoveItem` → move to the other drive's root; `CutRunsShort`; `BreakScopeListing` → `Fail("files", drive, …)`; push → `Notifications(true)`, notifications posted to pear's events endpoint with the channel headers.

Additional Drive-specific subtests in `conformance_test.go` (beside `RunConformance`, same `Env`): `LimitedAccessNeverInherits`, `LinkSharingNeverGrants`, `NestedGroupMembersRead`.

- [ ] **Step 1:** Write the harness and the three subtests; run with `HABITAT_TEST_PGURL`. Expected: every phase 1–4 subtest and the three Drive subtests PASS.
- [ ] **Step 2:** Fix the connector (never the suite) until they pass.
- [ ] **Step 3:** Commit `gdrive: passes the bridge conformance suite`.

### Task 10: Register the connector behind the flag

**Files:** Modify `cmd/pear/components.go`, `cmd/pear/migrations/models.go`; test `cmd/pear/pear_test.go`.

Behaviour: `bridge_connector` accepts `gdrive`; registers `gdrive.New(gdrive.Options{NewAPI: httpAPIOver(outboundClient, tokenCache)})` with one process-wide `TokenCache`. The connector's models are always migrated (migrations do not depend on flags). Absent flag → `ErrUnknownSource`.

- [ ] **Step 1: Write failing test** `TestBridgeConnectorFlagRegistersDrive`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test ./internal/... ./cmd/pear/` (Docker-only tests excluded); migration check. Expected: PASS.
- [ ] **Step 5:** Commit `pear: register the Google Drive bridge behind a flag`.

---

## Verified only against fixtures

`k.Relations` (Tasks 1–2) is verified against the real `perms.Store` and an in-memory OpenFGA, the same code pear runs. Everything about Google is verified only against hand-written fixtures and the fake: JWT bearer exchange and delegation errors, field masks, inheritance and `permissionIds` semantics, shared-drive `permissionDetails`, limited-access flags, Directory derived membership, change-feed semantics (`removed`, token expiry), export limits, watch channels and notification headers. The fake models Drive's behaviour as the documentation describes it; nobody has checked it against Drive. Before enabling the flag for a real customer, verify against a real Workspace:

1. Whether sharing a My Drive file produces a change-feed entry or changes `modifiedTime` *(unverified)*; if not, My Drive sharing changes are seen only by the hourly access sync.
2. `inheritedPermissionsDisabled` and the limited-access folder behaviour (2025 change), including whether organizers of a shared drive keep access inside such a folder.
3. `permissionIds` on My Drive items as an inheritance fingerprint, and `permissionDetails.inherited` on shared-drive items.
4. `drives.list` and `permissions.list` with `useDomainAdminAccess=true` while impersonating a super admin; `files.list corpora=drive` while impersonating an organizer.
5. Change page token lifetime (undocumented) and the exact error for an expired token.
6. `changes.watch` maximum expiration for the changes resource and the notification headers (`X-Goog-Resource-State` values, `X-Goog-Message-Number`).
7. `files.export` to `text/markdown` for Docs and the `exportSizeLimitExceeded` error shape (10 MB cap).
8. Directory `members.list` with `includeDerivedMembership=true` on nested groups, and how `CUSTOMER` members appear.
9. Whether an internal domain-wide-delegated app is exempt from Google's restricted-scope security assessment *(unverified)*, and Drive quota rules after 2027-04-01.
10. Domain-wide delegation propagation delay (up to 24 h), and the error while it propagates.
11. The target-audience permission shape (`…audience.googledomains.com`) and `view: published` entries.

## Open questions / assumptions

1. **Every Drive scope is a relationspace (or atgrp when domain-wide).** The design's table uses memberspace for an unshared or named-people My Drive file; relationspace is chosen so any scope can be a parent and kinds change less. Ruling wanted.
2. **Discovery through parents uses a recursive query** over `bridge_space_parents`. With one member related to a shared drive of 50,000 item scopes, a page still computes the reachable set; phase 2's "bounded queries" test only holds for direct grants. The alternative is to materialise inherited readers as `bridge_grants` rows (large fan-out on every parent change).
3. **Access cadence is 60 minutes** by default, because a full permission sync lists every user's My Drive metadata. For a 10,000-user domain this may still exceed quota; a per-connection override and a shared-drives-only mode (`myDrives: false`) are the levers.
4. **`mirrorPublic` is ignored for Drive**: internet-public files cannot be expressed in a relationspace; they are mirrored to their named and domain audiences only.
5. **Externally owned files shared into the domain are not crawled** (we crawl only `'me' in owners` and shared drives). They are content our members can read in Drive but Habitat will not have.
6. **The FGA write is outside the database transaction**; the kit compensates on a failed commit and `Reconcile` repairs drift. The same gap exists for phase 1's `k.Members` (the memberspace manager also writes FGA tuples); it should get the same compensation.
7. **Binary text extraction** (PDF, Office) is not done; only Google-native exports and `text/*` get text. The design leaves extraction to the builder.
8. **Connector-owned table (`gdrive_nodes`)** is introduced through `k.Tx`; it is the design's "tables of their own" and the first such table. Ruling wanted that connectors may own migrations.
9. **Parent chains deeper than 16** are flattened to direct relations; this loses live inheritance for those scopes (a parent change needs a re-plan of the subtree, which the access sync does).
