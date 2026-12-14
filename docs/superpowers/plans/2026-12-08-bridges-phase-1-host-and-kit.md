# Bridges phase 1: host state, kit and conformance suite — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking. Use the repo's `go-tdd` skill for every Go task.

**Goal:** Everything a bridge connector needs from pear except a real connector and identity records: the kit, the host's safety rules, the job workers, and a conformance suite that a fake connector passes.

**Architecture:** A new package `internal/bridge` owns host state and hands each job run a `*Kit` bound to one connection. The kit wraps the existing space, policy, group and record stores and records every space, role and grant it makes in a ledger. The space-policy enforcer gains a gate that the bridge implements (kill switch, members only). Jobs run on the existing River queue in `internal/jobs`.

**Tech Stack:** Go, GORM (Postgres and SQLite), River via `internal/jobs`, goose + Atlas migrations, lexgen, testify.

**Spec:** `docs/superpowers/specs/2026-12-07-external-bridges-design.md`. Read "The kit", "What the host still enforces", "What each connector must do", "Host state" and "Jobs" before starting.

## Global Constraints

- Authority of every bridged space is the connection's group DID. Records are written only into the group's own repo.
- Bridge space types are exactly those whose NSID starts with `network.habitat.bridge.`.
- The kit grants **read only**. No kit call may grant write.
- A grant call accepts only a `bridge.Member`, never a raw DID.
- Every kit call that writes runs in **one transaction** whose first statement is the fence check.
- Both dialects: every model needs a migration under `cmd/pear/migrations/postgres` and `.../sqlite`, generated with `moon run pear:migration-diff -- <name>`, and `moon run pear:migration-check` must pass.
- Connection ids are 16 random characters from `a-z` (they are embedded in role ids, which must match `^[a-z-]{3,512}$`).
- Role ids created by a connection are `bridge-<connectionID>-<name>`, `<name>` matching `^[a-z-]{1,64}$`.
- skey for a bridged space is lowercase base32 (no padding) of `sha256(connectionID || 0x00 || key)`.
- Record value limit 1 MiB; blob limit `spaces.MaxBlobBytes` (5 MiB).
- Default `maxAccessStaleness` is 24 h. Default cadences: access 10 min, crawl 15 min, full crawl 24 h (only for a connector with no incremental pass), prune 24 h, watchdog 5 min, schedule tick 1 min.
- Queues: `bridge_access` (10 workers), `bridge_content` (10 workers), `bridge_backfill` (4 workers; full crawls only).
- Out of scope for this phase (do not build): push (`EventReceiver`, `Subscriber`, the events endpoint, `bridge_events`; spec "Push and poll"), `k.Relations`, identity link records, the connection record lexicon, any real connector, admin UI, `bridge.listSpaces`, changing a space between atgrp and a non-atgrp policy kind (return `ErrPolicyKindChange`).
- Run `moon run :format` and `moon run :lint-check` before each commit. Commit messages follow the repo style (`bridge: ...`, `jobs: ...`).

## Review Focus

1. **A job retried after a crash.** `Spaces.Create` with a key that already exists must return the existing space and not fail, including when the ledger row exists but the space does not, and the reverse. Pinned in Task 7.
2. **Leave and rejoin.** A member who was granted, left the group, and rejoined must have no bridge access until a connector grants again. Pinned in Task 5 and Task 8.
3. **Oversized content.** A record over 1 MiB or a field over its lexicon limit must be truncated and flagged, not fail the job. A blob over 5 MiB must be skipped with a recorded failure. Pinned in Task 9.
4. **Connection removed mid-run.** A kit write from a job whose connection was deleted or whose job was rescued must fail with `ErrFenced` and change nothing. Pinned in Task 7 and Task 10.
5. **Suspended, but the group still works.** With a connection suspended, the group DID itself must still read and the kit must still write, so a sync can repair and un-suspend. Pinned in Task 5.

---

## File structure

| File | Responsibility |
| --- | --- |
| `internal/syntax/reserved.go` (modify) | `IsBridgeSpaceType` |
| `internal/jobs/jobs.go` (modify) | `WithQueue`, `WithPeriodic` options |
| `lexicons/network/habitat/bridge/{defs,document,message,scope}.json` (create) | Shared record lexicons |
| `internal/spacepolicy/gate.go` (create), `enforcer.go` (modify) | `Gate` hook in the enforcer |
| `internal/spacepolicy/lifecycle.go` (modify) | `Lifecycle.WithTx` |
| `internal/spaces/store.go` (modify) | `ListSpacesExcept` |
| `internal/atgrp/roles.go` (create) | Trusted role helpers |
| `internal/atgrp/{access,guard,writes}.go`, `internal/authn/caller_group_session.go` (modify) | Skip and deny bridge space types |
| `internal/bridge/models.go` | GORM models, `Models()` |
| `internal/bridge/store.go` | Host state queries |
| `internal/bridge/gate.go` | `spacepolicy.Gate` implementation |
| `internal/bridge/kit.go` | `Kit`, `Fence`, construction |
| `internal/bridge/kit_spaces.go`, `kit_members.go`, `kit_roles.go`, `kit_identity.go`, `kit_records.go`, `kit_items.go`, `kit_state.go` | One kit part each |
| `internal/bridge/connector.go` | Connector interfaces, `Registry` |
| `internal/bridge/jobs.go` | River args and workers, scheduler, watchdog, teardown |
| `internal/bridge/host.go` | `Host`: create/remove/suspend connections; wiring entry point |
| `internal/bridge/bridgetest/` | Fake source, fake connector, conformance suite |
| `cmd/pear/components.go`, `cmd/pear/migrations/models.go` (modify) | Wiring |

---

### Task 1: Bridge space type helper

**Files:** Modify `internal/syntax/reserved.go`; test `internal/syntax/reserved_test.go`.

**Interfaces:**
- Produces: `const BridgeSpaceTypePrefix = "network.habitat.bridge."` and `func IsBridgeSpaceType(spaceType syntax.NSID) bool`.

- [ ] **Step 1: Write the failing test** `TestIsBridgeSpaceType`:

```go
require.True(t, habitat_syntax.IsBridgeSpaceType("network.habitat.bridge.slack.channel"))
require.False(t, habitat_syntax.IsBridgeSpaceType("network.habitat.bridge"))
require.False(t, habitat_syntax.IsBridgeSpaceType("network.habitat.bridgex.a"))
require.False(t, habitat_syntax.IsBridgeSpaceType("network.habitat.docs"))
```

- [ ] **Step 2:** Run `go test ./internal/syntax/ -run TestIsBridgeSpaceType`. Expected: FAIL, undefined.
- [ ] **Step 3:** Implement with `strings.HasPrefix`.
- [ ] **Step 4:** Run again. Expected: PASS.
- [ ] **Step 5:** Commit `syntax: name the bridge space types`.

### Task 2: Named queues and periodic jobs in `internal/jobs`

**Files:** Modify `internal/jobs/jobs.go`; test `internal/jobs/jobs_test.go`.

**Interfaces:**
- Produces:
  - `func WithQueue(name string, maxWorkers int) Option`
  - `func WithPeriodic(every time.Duration, args func() river.JobArgs, opts *river.InsertOpts) Option` — runs on start as well as every interval.

- [ ] **Step 1: Write failing tests**, run for both dialects like `testQueue`:
  - `testNamedQueue`: build with `WithQueue("side", 1)`, insert `pingArgs` with `&river.InsertOpts{Queue: "side"}`, assert it is worked within 5 s.
  - `testPeriodic`: build with `WithPeriodic(200*time.Millisecond, func() river.JobArgs { return pingArgs{Name: "tick"} }, nil)`, assert `worked` receives `"tick"` at least twice within 5 s.
- [ ] **Step 2:** Run `go test ./internal/jobs/`. Expected: FAIL, undefined options.
- [ ] **Step 3:** Implement. Options append to `river.Config.Queues` and `river.Config.PeriodicJobs` (`river.NewPeriodicJob(river.PeriodicInterval(every), ..., &river.PeriodicJobOpts{RunOnStart: true})`).
- [ ] **Step 4:** Run. Expected: PASS on both dialects. If River's SQLite driver does not support periodic jobs, stop and report; do not work around it.
- [ ] **Step 5:** Commit `jobs: named queues and periodic jobs`.

### Task 3: Shared bridge lexicons

**Files:** Create `lexicons/network/habitat/bridge/defs.json`, `document.json`, `message.json`, `scope.json`; regenerate `api/habitat`.

**Interfaces:**
- Produces generated Go types in `api/habitat` for `network.habitat.bridge.document`, `.message`, `.scope` and `network.habitat.bridge.defs#origin`. Field names and limits, copied from the spec's "Records" section:
  - `defs#origin` (object, required `connection`, `source`, `externalId`): `connection` string ≤64, `source` string ≤64, `externalId` string ≤1024, `url` uri, `author` object `{externalId ≤1024, name ≤256 graphemes ≤2560 bytes, did (format did, optional)}`.
  - `document` (record, key `any`; required `title`, `origin`, `createdAt`): `title` ≤512 graphemes, `text` string (no max; the 1 MiB record limit governs), `truncated` boolean, `file` blob (`*/*`, maxSize 5242880), `mimeType` ≤255, `url` uri, `createdAt`, `updatedAt` datetime, `origin` ref.
  - `message` (record, key `tid`; required `text`, `origin`, `createdAt`): `text` string, `truncated` boolean, `replyTo` string (record key), `thread` string ≤1024, `createdAt`, `editedAt` datetime, `attachments` array ≤10 of `{name ≤256, url uri, document (record key of a bridge.document, optional)}`, `origin` ref.
  - `scope` (record, key `literal:self`; required `name`, `source`): `name` ≤512 graphemes, `url` uri, `source` ≤64, `parent` string (space URI, optional).

- [ ] **Step 1:** Write the four lexicon files, following the layout of `lexicons/network/habitat/drop/file.json`.
- [ ] **Step 2:** Run `moon run api:generate`. Expected: new files under `api/habitat`, no diff elsewhere.
- [ ] **Step 3:** Run `go build ./...`. Expected: success.
- [ ] **Step 4:** Commit `lexicons: shared bridge record types`.

### Task 4: Host state models and store

**Files:** Create `internal/bridge/models.go`, `internal/bridge/store.go`, `internal/bridge/store_test.go`; modify `cmd/pear/migrations/models.go`; new migrations in both dialect dirs.

**Interfaces:**
- Produces (all in package `bridge`):

```go
type ConnectionID string            // 16 chars a-z
func NewConnectionID() ConnectionID

type Connection struct {            // table bridge_connections
    ID ConnectionID; Group syntax.DID; Source string; Name string
    CredentialsEnc []byte; Config datatypes.JSON
    Enabled, Suspended bool; SuspendReason string
    AccessMode string   // "mirror" | "declared" | "org" | "admins"; default "mirror". "declared" is stored but has no behaviour until its phase.
    MirrorPublic bool
    AccessSyncedAt *time.Time; LockedUntil *time.Time
    AccessEvery, CrawlEvery, PruneEvery time.Duration
    LastAccessAt, LastCrawlAt, LastPruneAt, LastFullAt *time.Time
    FullEvery time.Duration; FullMappingVersion int
    CreatedAt time.Time
}
type Space struct {                 // bridge_spaces; unique (connection, key) and unique (space)
    Connection ConnectionID; Key string; Space habitat_syntax.SpaceURI
    PolicyKind string; Name string; Suspended bool; State string // "creating" | "active" | "deleting"
}
type Grant struct {                 // bridge_grants; unique (connection, target, member)
    Connection ConnectionID; Target string // space URI or role id
    Member syntax.DID; Kind string         // "member" | "role"
}
type Role struct { Connection ConnectionID; RoleID string }        // bridge_roles
type Watch struct { Connection ConnectionID; Principal string; Tag string } // bridge_watches; index (principal)
type Item struct {                  // bridge_items; unique (connection, external_id, collection), unique (space, collection, rkey)
    Connection ConnectionID; ExternalID string; Space habitat_syntax.SpaceURI
    Collection syntax.NSID; Rkey syntax.RecordKey; ContentHash string; Generation int64
}
type State struct { Connection ConnectionID; Key string; Value []byte } // bridge_state
// Checkpoints are State rows too: Key is "cp/<pass>/<scope key>", so each scope has its own row.
type FailureRow struct {            // bridge_failures; unique (connection, external_id)
    Connection ConnectionID; ExternalID string; Reason string; Attempts int; LastTriedAt time.Time
}

func Models() []any
type Store struct{ /* db *gorm.DB */ }
func NewStore(db *gorm.DB) *Store
func (s *Store) WithTx(tx *gorm.DB) *Store
func (s *Store) CreateConnection(ctx, c Connection) error
func (s *Store) GetConnection(ctx, id ConnectionID) (Connection, error)   // ErrConnectionNotFound
func (s *Store) ListConnections(ctx) ([]Connection, error)
func (s *Store) DeleteConnectionRows(ctx, id ConnectionID) error           // every table
func (s *Store) SetSuspended(ctx, id ConnectionID, suspended bool, reason string) error
func (s *Store) SpaceBySpaceURI(ctx, uri habitat_syntax.SpaceURI) (Space, Connection, error) // ErrNotBridged
func (s *Store) GrantsForMember(ctx, group, member syntax.DID) ([]Grant, error)
func (s *Store) Grantees(ctx, group syntax.DID) ([]syntax.DID, error)      // distinct
```

- [ ] **Step 1: Write failing tests** on `testutil.NewDB(t, bridge.Models())`:
  - `TestNewConnectionID`: 100 ids each match `^[a-z]{16}$` and are distinct.
  - `TestStoreConnectionRoundTrip`: create, get, list; get of unknown id returns `ErrConnectionNotFound`.
  - `TestStoreSpaceUniqueness`: second `Space` with the same (connection, key) fails; same key under another connection succeeds.
  - `TestStoreDeleteConnectionRows`: after it, no row for that connection remains in any of the eight tables, and another connection's rows are untouched.
  - `TestStoreSpaceBySpaceURI`: returns the space and its connection; an unknown URI returns `ErrNotBridged`.
- [ ] **Step 2:** Run `go test ./internal/bridge/`. Expected: FAIL, package does not exist.
- [ ] **Step 3:** Implement models and store. Add `bridge.Models()` to `cmd/pear/migrations/models.go`.
- [ ] **Step 4:** Run `moon run pear:migration-diff -- bridge_host_state`, then `moon run pear:migration-check`. Expected: one new SQL file per dialect; check passes.
- [ ] **Step 5:** Run tests. Expected: PASS.
- [ ] **Step 6:** Commit `bridge: host state`.

### Task 5: The gate (kill switch and members only)

**Files:** Create `internal/spacepolicy/gate.go`; modify `internal/spacepolicy/enforcer.go`; create `internal/bridge/gate.go`; tests `internal/spacepolicy/enforcer_test.go`, `internal/bridge/gate_test.go`.

**Interfaces:**
- Consumes: `bridge.Store.SpaceBySpaceURI`; `atgrp.Store.GetMembership(ctx, group, member)`.
- Produces:

```go
// package spacepolicy
type Gate interface {
    // Blocked reports whether actor must be denied read on space whatever
    // its policy says. Never called for the space's authority.
    Blocked(ctx context.Context, space habitat_syntax.SpaceURI, actor Actor) (bool, error)
    // Closed reports whether space currently has no readers but its authority.
    Closed(ctx context.Context, space habitat_syntax.SpaceURI) (bool, error)
}
func (e *Enforcer) WithGate(g Gate) *Enforcer
const DenyGated DenyReason = "gated"

// package bridge
type Memberships interface { IsMember(ctx context.Context, group, did syntax.DID) (bool, error) }
func NewGate(store *Store, members Memberships) spacepolicy.Gate
```

Behaviour:
- `Enforcer.Authorize`: after the authority check and before `cfg.Check`, if a gate is set and `Blocked` is true, return `Deny(DenyGated)`. A gate error is returned as an error (fail closed).
- `Enforcer.Readers`: if a gate is set and `Closed` is true, return an audience of the authority only.
- Bridge gate, for a space whose type is not a bridge type: `false` without touching the database. For a bridge type: blocked if the space row or its connection is `Suspended`, if the space is not in `bridge_spaces` (`ErrNotBridged`), if the actor is anonymous, or if the actor is not a current member of the group. `Closed` is true for a suspended space or connection.

- [ ] **Step 1: Write failing tests.**
  - `spacepolicy`: `TestAuthorizeGateBlocks` (policy allows, gate blocks → `Allowed == false`, `Reason == DenyGated`); `TestAuthorizeGateSkipsAuthority` (gate that always blocks; the authority is still allowed and the gate is not called); `TestAuthorizeGateErrorFailsClosed`; `TestReadersClosedIsAuthorityOnly`.
  - `bridge`: `TestGateIgnoresOtherTypes`; `TestGateBlocksSuspendedSpace`; `TestGateBlocksSuspendedConnection`; `TestGateBlocksNonMember`; `TestGateBlocksUnknownBridgeSpace`; `TestGateAllowsMemberOfActiveSpace`; `TestGateLeaveAndRejoin` (member blocked after leaving; after rejoining the gate no longer blocks, which is why Task 8 must also remove the grants).
- [ ] **Step 2:** Run both packages. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `spacepolicy: a gate the bridge uses as its kill switch`.

### Task 6: Keep group-session writes and group-wide walks off bridged spaces

**Files:** Modify `internal/spaces/store.go` (+ test), `internal/atgrp/access.go`, `guard.go`, `writes.go` (+ tests), `internal/authn/caller_group_session.go` (+ test).

**Interfaces:**
- Produces: `func (s *Store) ListSpacesExcept(ctx context.Context, member syntax.DID, filterOwner *syntax.DID, exceptTypePrefix string) ([]habitat_syntax.SpaceURI, error)` on `spaces.Store`: as `ListSpaces`, with the prefix filter pushed into SQL (escaped `LIKE`).

Changes:
- `atgrp/access.go:224`, `atgrp/guard.go:49`, `atgrp/writes.go:526`: call `ListSpacesExcept(ctx, group, &group, habitat_syntax.BridgeSpaceTypePrefix)`.
- `atgrp.Store.CreateSpaceAs`, `UpdateSpacePolicyAs`, `DeleteSpaceAs`: return `spaces.ErrReservedSpace` for a bridge space type.
- `authn.GroupSession.WriteRepo` and its manage check: for a bridge space type, return `denied("bridged spaces are written only by their connection")`.

- [ ] **Step 1: Write failing tests.**
  - `TestListSpacesExcept`: group writes into `network.habitat.docs/a` and `network.habitat.bridge.fake.room/b`; result contains only the first.
  - `TestAuthorizeGroupScopesSkipsBridgedSpaces`: with a bridged space present, an admin requesting `space:*` still gets the wildcard, and no scope naming the bridged space is added. Skipping is safe because the walk only collects per-space "acting as the group" permissions from `org.atgrp.policy` grants, and the kit never writes those (its grants are `read` only). The wildcard is matched against the space at request time in `SessionPermissions`.
  - `TestGroupSessionOnBridgedSpace`: a group session whose scopes and authorizer's roles allow it reads a bridged space, as it would an ordinary group space; `WriteRepo` and manage are denied.
  - `TestAdminTokenDoesNotReadBridgedSpace`: an admin who is not a reader under the bridged space's policy is denied with their own token (the role record's `space:*` applies only to group sessions).
  - `TestCreateSpaceAsRejectsBridgeType`.
- [ ] **Step 2:** Run `go test ./internal/spaces/ ./internal/atgrp/ ./internal/authn/`. Expected: the new tests FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the three packages in full. Expected: PASS, no regressions.
- [ ] **Step 5:** Commit `atgrp: keep group-session writes and group-wide walks off bridged spaces`.

### Task 7: Kit core and `k.Spaces`

**Files:** Modify `internal/spacepolicy/lifecycle.go` (add `WithTx`); create `internal/bridge/kit.go`, `kit_spaces.go`, `kit_spaces_test.go`, `internal/bridge/bridgetest/env.go`.

**Interfaces:**
- Consumes: `spacepolicy.Lifecycle.Create/SetPolicy/Delete`; `atgrp.Store.CreateSpace/SetSpacePolicy`; `spaces.Store.DeleteSpace`; `bridge.Store`.
- Produces:

```go
// package spacepolicy
func (l *Lifecycle) WithTx(tx *gorm.DB) *Lifecycle

// package bridge
var ErrFenced, ErrNotOwned, ErrSpaceTypeNotDeclared, ErrPolicyKindChange error

type Fence interface { Check(ctx context.Context, tx *gorm.DB) error } // ErrFenced when the job no longer owns the run
type Deps struct {
    DB *gorm.DB; Store *Store; Spaces *spaces.Store; Lifecycle *spacepolicy.Lifecycle
    Groups *atgrp.Store; Members *manager.Manager; Resolver Resolver; Blobs spaces.BlobStore
    SecretKey [32]byte   // for encrypt.EncryptCBOR on connection credentials
}
func NewKit(deps Deps, conn Connection, spaceTypes []syntax.NSID, fence Fence, deadline time.Time) *Kit

func SpaceKey(conn ConnectionID, key string) habitat_syntax.SpaceKey

type SpaceInfo struct { Name, URL, Parent string }
func (k *Kit) Spaces() *KitSpaces
func (s *KitSpaces) Create(ctx, spaceType syntax.NSID, key string, policy spaces.Policy, info SpaceInfo) (habitat_syntax.SpaceURI, error)
func (s *KitSpaces) SetPolicy(ctx, space habitat_syntax.SpaceURI, policy spaces.Policy) error
func (s *KitSpaces) Delete(ctx, space habitat_syntax.SpaceURI) error
func (s *KitSpaces) Get(ctx, key string) (habitat_syntax.SpaceURI, bool, error)
func (s *KitSpaces) List(ctx) ([]Space, error)

type Settings struct { AccessMode string; MirrorPublic bool; Raw json.RawMessage }
func (k *Kit) Config() Settings
func (k *Kit) Credentials() *KitCredentials
func (c *KitCredentials) Get(ctx, out any) error      // decrypts Connection.CredentialsEnc
func (c *KitCredentials) Set(ctx, value any) error    // re-reads under a row lock, encrypts, stores (token refresh)

// package bridgetest
func NewEnv(t *testing.T) *Env   // real stores on a test DB, one group with members, a connection, an open fence
func (e *Env) Kit() *bridge.Kit
func (e *Env) CanRead(member syntax.DID, space habitat_syntax.SpaceURI) bool // through the real Enforcer with the bridge gate
func (e *Env) CloseFence()
```

Behaviour:
- Every writing call opens one transaction; its first statement is `fence.Check(ctx, tx)`.
- `Create`: rejects a type not in `spaceTypes` (`ErrSpaceTypeNotDeclared`). Writes the `bridge_spaces` row (`creating`), creates the space, writes the `network.habitat.bridge.scope/self` record from `info`, marks `active`. An `org.atgrp.policy` goes through `atgrp.Store` with `Unlisted` forced to true; every other kind goes through `Lifecycle`. If the key already exists and is `active`, return its URI and apply `policy` as `SetPolicy` would. If it is `creating`, finish the creation.
- `SetPolicy`: `ErrNotOwned` for a space not in this connection's ledger. Same kind, or between two non-atgrp kinds: apply (for a non-atgrp kind change, first remove every `bridge_grants` row and underlying grant for that space). Between atgrp and a non-atgrp kind: `ErrPolicyKindChange`.
- `Delete`: `ErrNotOwned` if not owned; mark `deleting`, delete the space, delete its ledger, grant and item rows.

- [ ] **Step 1: Write failing tests** using `bridgetest.NewEnv`:
  - `TestSpaceKeyStableAndNamespaced`: same inputs → same key; different connection → different key; result parses with `habitat_syntax.ParseSkey`.
  - `TestCreateSpaceUnderGroup`: authority is the group, type as given, `scope/self` record present with `info.Name`.
  - `TestCreateRejectsUndeclaredType`.
  - `TestCreateIsIdempotent`: second `Create` with the same key returns the same URI; exactly one ledger row.
  - `TestCreateResumesHalfCreated`: seed a `creating` row with no space; `Create` succeeds and the row is `active`.
  - `TestCreateAtgrpIsUnlisted`: the space is not in the group's `org.atgrp.space` index.
  - `TestSetPolicyNotOwned`: a space created by another connection → `ErrNotOwned`.
  - `TestSetPolicyKindChangeAcrossAtgrp`: → `ErrPolicyKindChange`, policy unchanged.
  - `TestDeleteRemovesLedger`.
  - `TestCredentialsRoundTrip`: `Set` then `Get` returns the value; the stored column is not the plaintext.
  - `TestFencedWriteChangesNothing`: after `env.CloseFence()`, `Create`, `SetPolicy` and `Delete` each return `ErrFenced` and the database is unchanged.
- [ ] **Step 2:** Run `go test ./internal/bridge/...`. Expected: FAIL.
- [ ] **Step 3:** Implement `Lifecycle.WithTx`, the kit core, `KitSpaces` and `bridgetest.Env`.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `bridge: the kit and its spaces`.

### Task 8: Identity, memberspace grants and roles

**Files:** Create `internal/atgrp/roles.go` (+ test), `internal/bridge/kit_identity.go`, `kit_members.go`, `kit_roles.go`, tests alongside.

**Interfaces:**
- Consumes: Task 7 kit; `manager.Manager.PutMembers/RemoveMembers/ListMembers`.
- Produces:

```go
// package atgrp — trusted, each inside WithGroupTx, validating the existing caps
func (s *Store) PutRole(ctx, group syntax.DID, roleID string, role atgrp_api.OrgAtgrpRole) error
func (s *Store) DeleteRole(ctx, group syntax.DID, roleID string) error      // also drops it from every membership
func (s *Store) AddMemberRole(ctx, group, member syntax.DID, roleID string) error    // no-op if held
func (s *Store) RemoveMemberRole(ctx, group, member syntax.DID, roleID string) error // no-op if not held

// package bridge
type Principal struct { Kind string; Source string; Value string } // Kind: "email" | "account"
func (p Principal) String() string
type Member struct{ /* did syntax.DID, unexported */ }
func (m Member) DID() syntax.DID
type Resolver interface { // phase 1 implementation: emails through emaildomain.Store.GetDID; accounts never resolve
    Resolve(ctx context.Context, group syntax.DID, p Principal) (syntax.DID, bool, error)
}
func NewEmailDomainResolver(emails *emaildomain.Store) Resolver

func (k *Kit) Identity() *KitIdentity
func (i *KitIdentity) Resolve(ctx, p Principal) (Member, bool, error)   // false unless a current group member
func (i *KitIdentity) Watch(ctx, p Principal, tag string) error
func (i *KitIdentity) Unwatch(ctx, p Principal, tag string) error

func (k *Kit) Members(space habitat_syntax.SpaceURI) *KitMembers          // memberspace only
func (m *KitMembers) Put(ctx, members []Member) error                      // read: true, write: false
func (m *KitMembers) Remove(ctx, members []Member) error
func (m *KitMembers) RemoveDIDs(ctx, dids []syntax.DID) error              // for people who no longer resolve
func (m *KitMembers) List(ctx) ([]syntax.DID, error)

func RoleID(conn ConnectionID, name string) string                         // "bridge-<conn>-<name>"
func (k *Kit) Roles() *KitRoles
func (r *KitRoles) Ensure(ctx, name string) (string, error)                // role with no permissions, not default
func (r *KitRoles) Assign(ctx, m Member, roleID string) error              // ErrNotOwned unless a connection role
func (r *KitRoles) Unassign(ctx, did syntax.DID, roleID string) error
func (r *KitRoles) Delete(ctx, roleID string) error

func (s *Store) RevokeMemberGrants(ctx, deps Deps, group, member syntax.DID) error // host rule 2
```

Behaviour: every grant writes its `bridge_grants` row in the same transaction; every revoke deletes it. `RevokeMemberGrants` walks `GrantsForMember`, removes each memberspace entry and role assignment, and deletes the rows. It needs no fence (the host calls it).

- [ ] **Step 1: Write failing tests.**
  - `atgrp`: `TestPutRoleAndAddMemberRole` (member's `MemberRoles` includes it); `TestAddMemberRoleIdempotent`; `TestAddMemberRoleRespectsCap` (a member holding 100 roles → error); `TestDeleteRoleDropsFromMemberships`.
  - `bridge`: `TestResolveNonMemberIsFalse` (an email that maps to a DID that is not in the group); `TestResolveMember`; `TestMembersPutGrantsReadOnly` (`env.CanRead` true; the member cannot write; a `bridge_grants` row exists); `TestMembersRemove` (`CanRead` false; row gone); `TestRoleIDFormat` (`atgrp.ValidRoleID(bridge.RoleID(id, "members"))`); `TestRolesAssignOnlyOwnRoles` (assigning the group's `admin` role → `ErrNotOwned`); `TestOrgSpaceViaConnectionRole` (atgrp space granting the connection role: holder reads, other member does not); `TestRevokeMemberGrantsThenRejoin` (grant via member list and via role; member leaves; `RevokeMemberGrants`; member rejoins; `CanRead` false for both spaces).
- [ ] **Step 2:** Run `go test ./internal/atgrp/ ./internal/bridge/...`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `bridge: identity, member lists and connection roles in the kit`.

### Task 9: Records, items and state

**Files:** Create `internal/bridge/kit_records.go`, `kit_items.go`, `kit_state.go`, `rkey.go`, tests alongside.

**Interfaces:**
- Consumes: `spaces.Store.ApplyWrites`, `spaces.MarshalRecord`, `spaces.BlobStore`; generated bridge types from Task 3.
- Produces:

```go
func DocumentKey(conn ConnectionID, externalID string) syntax.RecordKey          // base32 of sha256, 32 chars
func MessageKey(conn ConnectionID, externalID string, createdAt time.Time) syntax.RecordKey // TID at createdAt micros; clock id = first 10 bits of sha256(conn, 0x00, externalID)

type Origin struct { ExternalID, URL, AuthorExternalID, AuthorName string; AuthorDID syntax.DID }
type Failure struct { ExternalID, Reason string }

func (k *Kit) Records(space habitat_syntax.SpaceURI) *KitRecords
func (r *KitRecords) PutDocument(ctx, externalID string, doc habitat.NetworkHabitatBridgeDocument, o Origin) (changed bool, err error)
func (r *KitRecords) PutMessage(ctx, externalID string, msg habitat.NetworkHabitatBridgeMessage, o Origin) (changed bool, err error)
func (r *KitRecords) PutBlob(ctx, mimeType string, body io.Reader, size int64) (*lexutil.LexBlob, error) // ErrBlobTooLarge over spaces.MaxBlobBytes
func (r *KitRecords) Delete(ctx, externalID string) error

func (k *Kit) Items() *KitItems
func (i *KitItems) Get(ctx, externalID string) ([]Item, error)
func (i *KitItems) BeginGeneration(ctx) (int64, error)
func (i *KitItems) Touch(ctx, externalID string, generation int64) error
func (i *KitItems) Stale(ctx, generation int64) iter.Seq2[Item, error] // items not touched in this generation

func (k *Kit) State() *KitState
func (s *KitState) Get(ctx, key string, out any) (bool, error)
func (s *KitState) Set(ctx, key string, value any) error
func (s *KitState) Checkpoint(ctx, pass, scope string, out any) (bool, error) // Get on "cp/<pass>/<scope>"
func (s *KitState) SetCheckpoint(ctx, pass, scope string, value any) error
func (s *KitState) ClearCheckpoints(ctx, pass string) error                  // prefix delete; used when cursors reset

func (k *Kit) Fail(f Failure)             // also upserts bridge_failures, attempts+1
func (k *Kit) Retries(ctx) ([]Failure, error) // recorded failures due a retry: under 5 attempts, or last tried over 24 h ago
func (k *Kit) Resolved(ctx, externalID string) error // a Put for a failed item clears its row automatically; this is for items that no longer exist
func (k *Kit) Failures() []Failure
func (k *Kit) Partial() bool   // deadline passed, or failures exceed 10% of Touch calls (minimum 20 touches)
func (k *Kit) SliceDone() bool // a full crawl's slice time is up: save the checkpoint and return nil. Not a partial run.
```

Behaviour:
- `Put*` stamps `origin` (`connection`, `source` from the kit), clamps every string field to its lexicon limit (bytes and graphemes), and if the marshaled record exceeds 1 MiB truncates `text` to fit and sets `truncated: true`.
- `Put*` is idempotent: same content hash → no write, `changed == false`.
- **Move:** if the item is recorded in another space, delete it there first, then write here, in that order.
- `Put*` refuses (`ErrNotOwned`) a space not in this connection's ledger or not `active`.

- [ ] **Step 1: Write failing tests.**
  - `TestDocumentKeyDeterministic`; `TestMessageKeySortsByTime` (two messages one second apart sort in order; same inputs give the same key).
  - `TestPutDocumentStampsOrigin`: stored record's `origin.connection` and `origin.source` come from the kit, whatever the caller passed.
  - `TestPutIsIdempotent`: second identical put → `changed == false`, repo rev unchanged.
  - `TestPutTruncatesOversizedText`: a 2 MiB `text` is stored, under 1 MiB, with `truncated == true`.
  - `TestPutClampsTitle`: a 5,000-character title is stored at ≤512 graphemes.
  - `TestPutBlobTooLarge`: 5 MiB + 1 byte → `ErrBlobTooLarge`, nothing stored.
  - `TestPutMovesItemDeleteFirst`: put in space A then space B; record absent from A, present in B; a recording `spaces.Notifier` saw the delete before the create.
  - `TestPutIntoForeignSpace` → `ErrNotOwned`.
  - `TestItemsStale`: three items, touch two in a new generation, `Stale` yields the third.
  - `TestFailureIsRecordedAndRetried`: `Fail` for item x → a later kit's `Retries` returns x; a successful `PutDocument` for x clears it; after 5 `Fail`s it is not returned until 24 h later.
  - `TestPartialOnFailureFraction`: 100 touches and 11 failures → `Partial()` true; 100 and 10 → false.
  - `TestFencedPutChangesNothing`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `bridge: records, the item map and connector state in the kit`.

### Task 10: Connector interfaces, host and job workers

**Files:** Create `internal/bridge/connector.go`, `host.go`, `jobs.go`, tests alongside.

**Interfaces:**
- Consumes: `jobs.Queue`, `jobs.AddWorker`, `jobs.WithQueue`, `jobs.WithPeriodic`; the kit.
- Produces:

```go
var ErrCursorExpired error   // CrawlChanges returns it; the host schedules a full crawl
type IdentityChange struct { Principal Principal; Tags []string; Member syntax.DID; Resolved bool }

type Check struct { Name string; OK bool; Detail, Remedy string }
type Connector interface { Source() string; SpaceTypes() []syntax.NSID; MappingVersion() int; Validate(ctx context.Context, k *Kit) []Check }
type FullCrawler interface { CrawlAll(ctx context.Context, k *Kit) error }
type IncrementalCrawler interface { CrawlChanges(ctx context.Context, k *Kit) error }
type AccessSyncer interface { SyncAccess(ctx context.Context, k *Kit) error }
type Pruner interface { Prune(ctx context.Context, k *Kit) error }
type IdentityWatcher interface { IdentityChanged(ctx context.Context, k *Kit, c IdentityChange) error }
type Factory func(conn Connection) (Connector, error)   // credentials are read through k.Credentials()

type Registry struct{ /* source -> Factory */ }
func NewRegistry() *Registry
func (r *Registry) Register(source string, f Factory)

type SnoozeError struct{ Until time.Time }   // a connector returns it for a transient source error: rate limit or outage
type ConfigError struct{ Reason, Remedy string; Err error } // someone must fix the connection: scope revoked, app uninstalled
type CredentialsError struct{ Err error }     // a connector returns it when the source rejects its credentials (a ConfigError with reason "credentials")

type Host struct{ /* deps, registry, queue */ }
func NewHost(deps Deps, registry *Registry, queue *jobs.Queue) *Host
func (h *Host) RegisterWorkers()                       // jobs.AddWorker for every kind below
func QueueOptions() []jobs.Option                      // the three queues and the schedule tick
func (h *Host) CreateConnection(ctx, group syntax.DID, source, name string, creds any, config any) (Connection, error) // encrypts creds
func (h *Host) RemoveConnection(ctx, id ConnectionID) error   // disables, enqueues teardown
func (h *Host) Suspend(ctx, id ConnectionID, reason string) error
func (h *Host) Resume(ctx, id ConnectionID) error
func (h *Host) Enable(ctx, id ConnectionID) ([]Check, error)  // runs Validate; sets Enabled only if every check is OK. CreateConnection leaves a connection disabled.
func (h *Host) IdentityChanged(ctx, tx *gorm.DB, group syntax.DID, p Principal) error // enqueues bridge.identity per watching connection
```

Job kinds (River `Kind()` strings) and queues:

| Kind | Queue | Unique by | Does |
| --- | --- | --- | --- |
| `bridge_schedule` | `bridge_access` | kind | For each enabled connection, insert whichever of access / crawl / prune is due by its `*Every` and `Last*At`. |
| `bridge_access` | `bridge_access` | connection | `SyncAccess`; on success set `AccessSyncedAt` and `LastAccessAt`, and `Resume` if the suspend reason was staleness. |
| `bridge_identity` | `bridge_access` | connection + principal | `IdentityChanged`. |
| `bridge_crawl` | `bridge_content` | connection | `CrawlChanges`. On `ErrCursorExpired`, insert `bridge_full` and complete. Skipped for a connector that is not an `IncrementalCrawler`. |
| `bridge_full` | `bridge_backfill` | connection | `CrawlAll` inside `BeginGeneration`, with a 10-minute slice deadline on the kit's context: when it passes, the connector returns at its next checkpoint (`k.SliceDone()` reports true), the generation stays open, and the worker re-inserts `bridge_full` and completes. On success with `!k.Partial()`: delete every `Stale` item's record, set `LastFullAt` and `FullMappingVersion`. Inserted by `Enable`, by the schedule when `MappingVersion() > FullMappingVersion`, when the connection was suspended longer than 7 days, and every `FullEvery` (24 h) for a connector that is not an `IncrementalCrawler`. |
| `bridge_prune` | `bridge_content` | connection | `Prune`. |
| `bridge_watchdog` | `bridge_access` | kind | Suspend connections with `AccessSyncedAt` older than 24 h (reason `stale`); for each group with connections, call `RevokeMemberGrants` for every grantee who is no longer a member. Inserted by the schedule tick every 5 min. |
| `bridge_teardown` | `bridge_content` | connection | Delete every space and role in the ledger, then `DeleteConnectionRows`. |

Worker rules:
- **Per-connection lock.** Before calling a connector, set `LockedUntil = now + 5 min` with a conditional update (`WHERE locked_until IS NULL OR locked_until < now`); if no row changed, `river.JobSnooze(30s)`. Extend it every minute while running; clear it on return. Use this one mechanism on both dialects.
- **Access first.** A content or backfill job snoozes 30 s if a `bridge_access` job for its connection is available or running.
- **Backfill yields.** `bridge_full` takes the same per-connection lock as `bridge_crawl`, so the two never overlap; between slices a due `bridge_crawl` runs.
- **Fence.** The job's `Fence.Check` fails with `ErrFenced` unless, in the given transaction, the connection row exists and is enabled, and its `LockedUntil` is still the value this worker set.
- **Deadline.** The kit's deadline is job start + 30 min for access, + 2 h for content.
- `SnoozeError` → `river.JobSnooze`. `CredentialsError` → `Host.Suspend(id, "credentials")` and `river.JobCancel`. `ConfigError` → `Host.Suspend(id, reason)` with the remedy stored, and `river.JobCancel`. Any other error → returned (River retries, max 5 attempts).
- A connector lacking the interface a job needs → the job completes as a no-op.

- [ ] **Step 1: Write failing tests** with a stub connector that records calls, run on SQLite and Postgres:
  - `TestFullCrawlRunsInSlices`: a fake full crawl that needs three slices finishes after three `bridge_full` runs on `bridge_backfill`; the generation sweep happens only after the last; a `bridge_crawl` due meanwhile runs between slices.
  - `TestScheduleInsertsDueJobs`: a connection with `LastAccessAt` 11 min ago and `LastCrawlAt` 1 min ago gets a `bridge_access` job and no `bridge_crawl` job.
  - `TestAccessJobStampsAndResumes`: connection suspended with reason `stale`; after a successful access job, `Suspended == false` and `AccessSyncedAt` is set.
  - `TestAccessJobDoesNotResumeCredentialSuspension`.
  - `TestOneJobPerConnection`: a crawl started while an access job holds the lock does not call the connector until the access job returns.
  - `TestCredentialsErrorSuspends`.
  - `TestConfigErrorSuspendsWithRemedy`.
  - `TestEnableRequiresPassingChecks`: a connector whose `Validate` returns one failing check stays disabled and gets no jobs; the checks are returned. With all checks OK it is enabled and a `bridge_full` job is inserted.
  - `TestCursorExpiredSchedulesFull`: `CrawlChanges` returns `ErrCursorExpired` → a `bridge_full` job exists and the crawl job is completed, not retried.
  - `TestFullCrawlSweepsOnlyWhenComplete`: three items; a full crawl touching two deletes the third's record; the same crawl with `k.Partial()` true deletes nothing and leaves `LastFullAt` unset.
  - `TestMappingVersionBumpSchedulesFull`.
  - `TestFullOnlyConnectorIsCrawledOnFullCadence`: a connector without `CrawlChanges` gets no `bridge_crawl` job and a `bridge_full` job once `LastFullAt` is over 24 h old.
  - `TestSnoozeErrorSnoozes`: the job is rescheduled and its attempt count does not consume a retry.
  - `TestWatchdogSuspendsStale`: `AccessSyncedAt` 25 h ago → suspended, reason `stale`; 23 h ago → untouched.
  - `TestWatchdogRevokesFormerMembers`.
  - `TestRemoveConnectionFencesRunningJob`: `RemoveConnection` during a run; the run's next kit write returns `ErrFenced`; after teardown no space or row of the connection remains.
  - `TestIdentityChangedEnqueuesForWatchers`: two connections watch a principal, a third does not; two jobs.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS on both dialects.
- [ ] **Step 5:** Commit `bridge: connectors, the host and its jobs`.

### Task 11: Conformance suite and the fake connector

**Files:** Create `internal/bridge/bridgetest/source.go`, `connector.go`, `conformance.go`, `conformance_test.go`.

**Interfaces:**
- Consumes: everything above.
- Produces:

```go
// A scriptable in-memory source: rooms with members (by email), an "org-wide" flag, items; knobs to fail.
type Source struct{ /* ... */ }
func NewSource() *Source
func (s *Source) AddRoom(id, name string, orgWide bool, memberEmails ...string)
func (s *Source) SetMembers(room string, memberEmails ...string)
func (s *Source) SetOrgWide(room string, orgWide bool)
func (s *Source) RemoveRoom(room string)
func (s *Source) AddItem(room, id, text string)
func (s *Source) MoveItem(id, toRoom string)
func (s *Source) RemoveItem(id string)
func (s *Source) FailPermissions(room string, fail bool)
func (s *Source) FailFraction(f float64)
func (s *Source) RevokeCredentials()

// The reference connector. Space type "network.habitat.bridge.fake.room".
// Org-wide room -> org.atgrp.policy granting the connection's "members" role;
// other rooms -> memberspace; a room whose permissions cannot be read -> personalspace.
func NewFakeConnector(src *Source) bridge.Connector

// Harness: what a connector's own tests implement to be driven by the suite.
type Harness interface {
    Connector() bridge.Connector
    SpaceFor(scope string) string        // the kit key the connector uses for a scope
    // Scripted source changes, each a no-op if the source has no such notion:
    AddScope(id string, orgWide bool, memberEmails ...string)
    SetScopeMembers(id string, memberEmails ...string)
    BreakScopePermissions(id string, broken bool)
    RemoveScope(id string)
    AddItem(scope, id string)
    BreakItem(id string, broken bool)
    MoveItem(id, toScope string)
    CutRunsShort(bool)
}
func RunConformance(t *testing.T, newHarness func(t *testing.T) Harness)
```

`RunConformance` runs these subtests, each on a fresh `Env` (members `ana@`, `bo@`, `cy@` in the group; `dee@` has a DID in the mapped domain but is not in the group). "Sync" means run access, then a full crawl the first time and an incremental crawl after (full again if the connector has no incremental pass), through the real job workers.

| Subtest | Script | Assert |
| --- | --- | --- |
| `FailedItemDoesNotBlock` | Two items, one unreadable; sync; make it readable; sync. | First sync writes the good item and completes; second writes the other. |
| `PolicyBeforeContent` | Add scope with ana and an item; sync. | The recorded kit calls show the space created with a policy before the first record write; ana reads the item. |
| `OnlyListedMembersRead` | Scope with ana, bo. | ana and bo read; cy does not. |
| `NonMemberNeverReads` | Scope with ana and dee. | dee cannot read; a watch exists for dee's principal. |
| `RemovalRevokes` | Scope with ana, bo; sync; drop bo; run access only. | bo cannot read after the access job, before any crawl. |
| `NarrowFirst` | ana, bo → ana, cy in one change. | In the recorded calls the removal of bo precedes the grant to cy. |
| `UnknownMeansNobody` | New scope whose permissions fail. | Space exists; ana, bo, cy cannot read. |
| `BrokenPermissionsDoNotWiden` | Scope with ana; sync; add bo and break permissions; sync. | bo cannot read. |
| `MoveIsDeleteThenCreate` | Item in scope A (ana) moved to B (bo). | Delete from A precedes create in B; ana no longer reads it. |
| `MissingScopeRevokedThenDeleted` | Remove scope; run access; then prune. | After access nobody reads; after prune the space is deleted. |
| `PartialRunNeverWidens` | Scope with ana; sync; add bo and cut runs short; sync. | bo cannot read; no space deleted. |
| `ResumesFromAnyStop` | Three scopes with items; for n = 1…(writes in a clean full crawl), cut the full crawl after n writes, then sync again. | Spaces, policies, readers and records equal those of an uninterrupted run; no record is written twice with a different rkey. |
| `OrgWideExcludesNonAccounts` | Org-wide scope; ana and bo have source accounts, cy does not. | ana and bo read; cy does not. |
| `IdempotentResync` | Sync twice with no source change. | Second sync makes no record write and no grant change. |
| `SuspendedBlocksEveryone` | Scope with ana; sync; `Host.Suspend`. | ana cannot read; the group DID still can; `Resume` restores ana. |
| `MemberLeavesGroup` | Scope with ana; sync; remove ana from the group; run watchdog; re-add ana. | ana cannot read at any point after leaving, including after rejoining. |
| `AdminsModeNobodyReads` | Connection with `AccessMode: "admins"`; scope with ana; sync. | The space and item exist; ana cannot read. |
| `OrgModeEveryAccountReads` | Connection with `AccessMode: "org"`; scope with ana only; bo has a source account. | ana and bo read; cy does not. |
| `TeardownLeavesNothing` | Sync; `RemoveConnection`; run teardown. | No space, role, grant or row of the connection remains. |

- [ ] **Step 1:** Write `Source`, the `Harness` for it, and `RunConformance` with all nineteen subtests.
- [ ] **Step 2:** Write `conformance_test.go`: `func TestFakeConnectorConforms(t *testing.T) { RunConformance(t, newFakeHarness) }`. Run. Expected: FAIL (no fake connector).
- [ ] **Step 3:** Implement `NewFakeConnector` using only the public kit API.
- [ ] **Step 4:** Run `go test ./internal/bridge/...`. Expected: all nineteen PASS.
- [ ] **Step 5: Prove the suite bites.** Add `TestConformanceCatchesBadConnectors` with three deliberately wrong variants of the fake connector (writes records before creating the policy; applies additions before removals; ignores a permissions failure and keeps the last known members plus the new one) and assert, with a recording `testing.TB`, that `RunConformance` fails `PolicyBeforeContent`, `NarrowFirst` and `BrokenPermissionsDoNotWiden` respectively.
- [ ] **Step 6:** Commit `bridge: conformance suite and a fake connector that passes it`.

### Task 12: Wire into pear

**Files:** Modify `cmd/pear/components.go`; test `cmd/pear/pear_test.go`.

**Interfaces:**
- Consumes: `bridge.NewStore`, `bridge.NewGate`, `Enforcer.WithGate`, `bridge.NewHost`, `bridge.QueueOptions`, `Host.RegisterWorkers`, `bridge.NewRegistry`, `bridge.NewEmailDomainResolver`.

Changes:
- Pass `bridge.QueueOptions()...` to `jobs.New(database, ...)` at `components.go:230`.
- Build the bridge store and install `bridge.NewGate(store, groups)` on the enforcer where it is constructed.
- Build `bridge.NewHost` with an **empty** registry and call `RegisterWorkers()` before the queue runs. Expose the host on pear's app struct for phase 2 and 3.

- [ ] **Step 1: Write the failing test** `TestPearStartsWithBridgeHost`: pear's components build on a test database; a member's read of an ordinary memberspace space still succeeds; a read of a hand-inserted space of type `network.habitat.bridge.fake.room` that is not in the ledger is denied with reason `gated`.
- [ ] **Step 2:** Run `go test ./cmd/pear/ -run TestPearStartsWithBridgeHost`. Expected: FAIL.
- [ ] **Step 3:** Wire.
- [ ] **Step 4:** Run `go test ./...` and `moon run pear:migration-check`. Expected: PASS.
- [ ] **Step 5:** Commit `pear: run the bridge host`.

---

## Carried to later phases

Phases are renumbered in the spec after the connector assessments
(`docs/superpowers/specs/2026-12-11-bridge-connector-assessments.md`).

- **Phase 2:** identity link records replace `NewEmailDomainResolver`, including `account` links by signing in to a source; `Host.IdentityChanged` gets its callers; `bridge.listSpaces`; 10-minute space credentials for bridge space types.
- **Phase 3:** push (including `Streamer`, `k.Limiter` and the `internal/bridge/source` helpers: response classifier, backoff chain, paginator, window cursor), and changing a space between `org.atgrp.policy` and a non-atgrp kind (this plan returns `ErrPolicyKindChange`). Events run as one more job kind under the same lock, fence and kit; `CrawlChanges` and `SyncAccess` gain an optional scope argument for targeted runs.
- **Phase 4 (Slack) adds to the kit:** `k.Unreachable(kind, name, reason)` for the coverage report, and connector-declared install steps.
- **Phase 6:** `k.Relations`.
- **Phase 7:** behaviour for `AccessMode: "declared"`.
- The conformance suite gains `UnreadableScopeIsSkipped` with the first real connector; the fake source in this plan has no way to fail a whole scope's listing.
