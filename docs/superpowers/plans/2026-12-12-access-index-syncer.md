# Syncer and Access Tables Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace OpenFGA with grant tables in pear's database that are written in the same transaction as the change that causes them, cover every known space policy in the vocabulary of space scopes, and feed search from one syncer that tails the event log.

**Architecture:** `internal/access` holds three tables, a `Projector` the spaces store calls inside its write transactions, and `Queries` that answer checks and lists with one SQL statement each. `spaces.Store` gains a `policy` event kind and an `EventLog` handle (one wake, one shared sequencing run). `internal/syncer` tails the log with one cursor per index; `search.Indexer` is its first index. Relation records are written by `relationspace` alone. `internal/perms`, `internal/fgastore` and OpenFGA are deleted.

**Tech Stack:** Go 1.26, gorm (Postgres and SQLite), goose + Atlas migrations, Meilisearch, testify. TypeScript app (`typescript/apps/app`) for the relationship callers.

**Spec:** `docs/superpowers/specs/2026-12-09-access-index-syncer-design.md`. Read it before any task. Background: `docs/reviews/2026-12-01-spaces-groups-app-review.md` sections 4.2, 5.1, 6.5, 7.2.

## Global Constraints

- House style is `.claude/rules/go-conventions.md`: typed IDs, no values in `context`, handle or return an error (not both), almost no type assertions, constructors take interfaces, discriminated unions use an interface with an unexported method.
- New Go APIs are written test-first with the `go-tdd` skill.
- Only `access.Projector` writes `space_grants`, `space_write_blocks` and `role_assignees`, and only inside the caller's transaction.
- `Access` values, exactly: `read`, `create`, `update`, `delete`, `manage:update`, `manage:delete`. The authority's row uses `*`.
- Every `access.Queries` method is one SQL statement that passes on SQLite and Postgres. Recursive ones use `WITH RECURSIVE … UNION` and stop at depth 25.
- The subscribe stream and `getSnapshot` output must not change, except: a subscriber that is behind now receives a space's deletion before the records of a space recreated at the same URI.
- `ListEvents` is inclusive (`seq >= cursor`). A saved cursor is the last applied seq plus one.
- Schema changes: edit the GORM model, then `moon run pear:migration-diff -- <name>` (both dialects). Data changes: `moon run pear:migration-create -- <name> go`; a Go migration must not change schema. See `cmd/pear/migrations/README.md`.
- Go tests: `go test ./internal/<pkg>/...` from the repo root. Tests that must run on Postgres follow the existing dual-dialect helpers in `cmd/pear/testutil`. Lint: `golangci-lint run ./internal/<pkg>/`.
- Commit after each task. Commit messages follow the repo's `area: sentence` form (`git log --oneline`).
- `typescript/apps/app` is mid-refactor (`docs/superpowers/plans/2026-12-03-app-server-refactor.md`). Task 11 touches four of its server files; rebase onto `main` first and keep the edits to the relation values only.

## Review Focus

1. **A revoke followed at once by a request.** A relation is deleted and the same user reads or writes on the next call. Expected: denied. Pinned in Task 8 (`TestRevoke_DeniedOnNextCheck`).
2. **A write that rolls back.** A relation record write fails after the projector ran. Expected: no grant rows and no policy event. Pinned in Task 6 (`TestProjector_RollbackLeavesNothing`).
3. **A relation record in a repo that is not the authority's.** Expected: it grants nothing. Pinned in Task 6.
4. **Space deleted and recreated at the same URI while search is behind.** Expected: the old documents are purged before the new ones are indexed, and the old grants are gone at once. Pinned in Tasks 2, 6 and 10.
5. **Two spaces that grant to each other, or a chain deeper than 25.** Expected: checks and lists return, with no error and no runaway query. Pinned in Task 7.

---

## File Structure

| Path | Responsibility |
| --- | --- |
| `internal/spaces/eventlog.go` (new) | `EventLog`: wake, wait, shared sequencing |
| `internal/spaces/events.go` | `PolicyEvent`, `EventFilter.IncludePolicy`, `Store.PolicyChanged` |
| `internal/spaces/access_hook.go` (new) | `AccessHook`, `RecordRef`, `Store.SetAccessHook` |
| `internal/syncer/` (new) | `Syncer`, `Index`, cursor and parked tables |
| `internal/syntax/relationship.go` | `Access` replaces `SpaceRole` |
| `internal/spacepolicy/grant.go` (new) | `Grant`, `Subject` |
| `internal/spacepolicy/relationspace/records.go` (new) | parse and write relation records |
| `internal/access/models.go`, `projector.go` (new) | tables and `access.Projector` |
| `internal/access/queries.go` (new) | `access.Queries` |
| `internal/perms/`, `internal/fgastore/` | deleted |
| `internal/search/indexer.go` | becomes a `syncer.Index` |

---

### Task 1: One wake on the spaces store

**Files:**
- Create: `internal/spaces/eventlog.go`, `internal/spaces/eventlog_test.go`
- Modify: `internal/spaces/store.go` (`NewStore`, delete `Notifiers`), `internal/spaces/writes.go`, `writers.go`, `spaces.go`, `remote.go` (call `Wake` after commit)
- Modify: `internal/spacestream/stream.go`, `snapshot.go` (use `EventLog`); delete `internal/spacestream/broadcaster.go`, `sequencer.go` and their tests
- Modify: `internal/remotesync/remotesync.go` (`New` loses its `notifier` argument), `cmd/pear/components.go`, `internal/pearapp/pearapp.go`, `internal/spaces/testutil/store.go`

**Interfaces:**
- Produces:
```go
// EventLog is what readers of the event log share in one process: a wake
// after each commit, and one sequencing run for everyone who asks at once.
type EventLog struct{ /* unexported */ }
func (l *EventLog) Wake()
func (l *EventLog) Wait() <-chan struct{}                       // closed on the next Wake
func (l *EventLog) Sequence(ctx context.Context) (EventSeq, error)
func (s *Store) Events() *EventLog                              // shared by every WithTx copy
func NewStore(db *gorm.DB, notifier Notifier, local LocalIdentities,
	repoUpdates RepoUpdateQueue, remoteSyncs RemoteSyncQueue) *Store // unchanged shape; nil notifier = none
func spacestream.NewServer(source Source, roles Authorizer, log *spaces.EventLog, opts ...Option) *Server
func remotesync.New(store Store, dir identity.Directory, keys OwnerKeys,
	hostKey atcrypto.PrivateKey, httpc *http.Client) (*Syncer, error)
```

- [ ] **Step 1: Move the tests.** Port `spacestream/sequencer_test.go` and `broadcaster_test.go` to `spaces/eventlog_test.go` against `EventLog`. Add:

```go
func TestStore_WakesAfterWrite(t *testing.T)        // take Events().Wait(), PutRecord, channel is closed
func TestStore_WakesAfterDeleteSpace(t *testing.T)
func TestStore_WakesAfterApplyRemoteSync(t *testing.T)
```

- [ ] **Step 2: Run** `go test ./internal/spaces/ -run 'EventLog|Wakes'`. Expected: FAIL, `EventLog` undefined.
- [ ] **Step 3: Implement `EventLog`** from the two deleted files (same algorithm; `Sequence` calls the root store's `SequenceEvents`). The store calls `s.events.Wake()` wherever it calls `s.notifier.Notify*` today, and after `ApplyRemoteSync`'s transaction. Rule for callers that own a transaction around store calls (`spacepolicy.Lifecycle`, `memberspace/manager`, `atgrp`): they call `spaces.Events().Wake()` after their commit. Inside someone else's transaction the store's own wake can be early; the poll interval covers it.
- [ ] **Step 4: Rewire.** `spacestream.Server` holds `*spaces.EventLog` in place of `broadcaster` and `sequencer`. Delete `spaces.Notifiers`; `components.go` passes `notifier` (the `notify.Deliverer`) alone. Remove `spaceEvents` from `pearapp.New`.
- [ ] **Step 5: Run** `go test ./internal/spaces/... ./internal/spacestream/... ./internal/remotesync/... ./internal/pearserver/... ./cmd/pear/...`. Expected: PASS.
- [ ] **Step 6: Commit** `spaces: one event-log wake shared by streams and syncers`.

---

### Task 2: Policy events

**Files:**
- Modify: `internal/spaces/events.go`, `spaces.go` (`CreateSpace`)
- Modify: `internal/spacestream/snapshot.go`, `stream.go` (`Source`)
- Test: `internal/spaces/events_test.go`, `internal/spacestream/snapshot_test.go`

**Interfaces:**
- Produces:
```go
type PolicyEvent struct { Seq EventSeq; Space habitat_syntax.SpaceURI; Time time.Time }
// EventFilter gains:
IncludePolicy bool // false: ListEvents returns no PolicyEvent (the stream's default)
// PolicyChanged logs, in tx, that who may access space changed. Task 6's projector is its only caller.
func (s *Store) PolicyChanged(ctx context.Context, tx *gorm.DB, space habitat_syntax.SpaceURI) error
```
- The event row key is `(space, kind="policy", repo="", collection="", rkey="")`; `Rev` is `s.clock.Next()`.

- [ ] **Step 1: Write failing tests** in `events_test.go`:

```go
func TestListEvents_PolicyEvent(t *testing.T)
// PolicyChanged twice for one space, SequenceEvents, ListEvents{IncludePolicy:true} → one PolicyEvent, at the later seq.
func TestListEvents_OmitsPolicyEventsByDefault(t *testing.T)
func TestListEvents_DeletionSurvivesRecreate(t *testing.T)
// create, put a record, delete, create again at the same URI, put a record:
// events in order are SpaceDeletedEvent, CommitEvent.
```
In `snapshot_test.go`: `TestSnapshot_OmitsDeletionOfLiveSpace`.

- [ ] **Step 2: Run** those tests. Expected: FAIL.
- [ ] **Step 3: Implement.** `CreateSpace` stops deleting the `space_deleted` event. `ListEvents` adds `e.kind <> 'policy'` unless `IncludePolicy`; the narrowed-filter branch treats `policy` like `space_deleted` (matched by `Spaces` alone). `Snapshot` skips a `SpaceDeletedEvent` whose space exists now (`Source` gains `CheckSpaceExists`).
- [ ] **Step 4: Run** `go test ./internal/spaces/... ./internal/spacestream/...`. Expected: PASS, including the existing stream golden tests unchanged.
- [ ] **Step 5: Commit** `spaces: a policy event kind, and deletions that survive recreation`.

---

### Task 3: Syncer storage

**Files:**
- Create: `internal/syncer/store.go`, `store_test.go`
- Modify: `cmd/pear/migrations/models.go` (add `syncer.Models()`); generated SQL in `cmd/pear/migrations/{postgres,sqlite}/`

**Interfaces:**
- Produces:
```go
package syncer
type IndexName string
type Parked struct { Index IndexName; Space habitat_syntax.SpaceURI; Error string; ParkedAt time.Time }
func Models() []any                       // index_cursors(name PK, seq), index_parked(index_name, space_owner, space_type, space_skey PK; error; parked_at)
func NewStore(db *gorm.DB) *Store
func (s *Store) Cursor(ctx context.Context, index IndexName) (spaces.EventSeq, error)       // 0 when unset
func (s *Store) SetCursor(ctx context.Context, index IndexName, seq spaces.EventSeq) error  // never moves backward
func (s *Store) ResetCursor(ctx context.Context, index IndexName, seq spaces.EventSeq) error // may move backward
func (s *Store) Park(ctx context.Context, index IndexName, space habitat_syntax.SpaceURI, cause error) error
func (s *Store) Unpark(ctx context.Context, index IndexName, space habitat_syntax.SpaceURI) error
func (s *Store) Parked(ctx context.Context, index IndexName) ([]Parked, error)
```

- [ ] **Step 1: Write failing tests:** `TestStore_CursorDefaultsToZero`, `TestStore_SetCursorNeverMovesBackward` (set 10, set 5, read 10), `TestStore_ResetCursorMovesBackward`, `TestStore_ParkIsIdempotentAndUnparkClears`.
- [ ] **Step 2: Run** `go test ./internal/syncer/`. Expected: FAIL.
- [ ] **Step 3: Implement**; `SetCursor` is one upsert with `seq = max(existing, new)`.
- [ ] **Step 4: Generate** `moon run pear:migration-diff -- index_cursors`; run `moon run pear:migration-check`. Expected: clean.
- [ ] **Step 5: Run** `go test ./internal/syncer/ ./cmd/pear/migrations/...`. Expected: PASS.
- [ ] **Step 6: Commit** `syncer: cursor and parked tables`.

---

### Task 4: Syncer loop

**Files:**
- Create: `internal/syncer/syncer.go`, `syncer_test.go`, `telemetry.go`

**Interfaces:**
- Consumes: Task 1 `EventLog`, Task 2 `PolicyEvent`, Task 3 `Store`.
- Produces:
```go
type Index interface {
	Name() IndexName
	Apply(ctx context.Context, events []spaces.Event) error
	Resync(ctx context.Context, space habitat_syntax.SpaceURI) error
}
type Events interface { // *spaces.Store
	ListEvents(ctx context.Context, filter spaces.EventFilter, cursor spaces.EventSeq, limit int) ([]spaces.Event, error)
}
type Tail interface { // *spaces.EventLog
	Sequence(ctx context.Context) (spaces.EventSeq, error)
	Wait() <-chan struct{}
}
func New(events Events, tail Tail, store *Store, indexes []Index, opts ...Option) *Syncer
func (s *Syncer) Run(ctx context.Context) error            // until ctx ends
func (s *Syncer) CaughtUp(ctx context.Context) (bool, error)
func (s *Syncer) RunUntilCaughtUp(ctx context.Context) error // the reindex task and tests
func WithPageSize(n int) Option            // default 100
func WithPollInterval(d time.Duration) Option // default 2s
func WithMaxAttempts(n int) Option         // default 5
func WithBackoff(base, max time.Duration) Option // default 1s, 1m
func WithResyncInterval(d time.Duration) Option  // default 5m
```
- Rules the tests pin: one goroutine per index, independent of the others; the cursor is read from the store every iteration (never cached); `ListEvents` is called with `IncludePolicy: true` and no other filter.

- [ ] **Step 1: Write failing tests** with a fake `Index` that records pages and can be told to fail:

```go
func TestSyncer_AppliesInOrderAndSavesCursorPastLastEvent(t *testing.T) // 3 events seq 1..3 → Cursor == 4
func TestSyncer_RetriesFailedPageWithoutAdvancing(t *testing.T)         // Apply fails twice → same page 3 times, cursor moves once
func TestSyncer_IndexesAreIndependent(t *testing.T)                     // one index blocked → the other reaches the head
func TestSyncer_ParksAfterMaxAttempts(t *testing.T)
// page [e1(A), e2(B), e3(A)], Apply fails whenever the page holds e2. After MaxAttempts:
// Apply called with [e1], [e2] (fails), [e3]; store.Parked == [B]; cursor past e3.
func TestSyncer_ResyncsParkedSpaces(t *testing.T)                       // Resync(B) succeeds → Parked empty
func TestSyncer_CaughtUp(t *testing.T)                                  // false while behind, true at head, false again after a new event
func TestSyncer_RunUntilCaughtUpReturns(t *testing.T)
func TestSyncer_WakeAppliesWithoutWaitingForPoll(t *testing.T)          // PollInterval 1h, Wake → applied within 1s
func TestSyncer_ReadsCursorEachIteration(t *testing.T)                  // ResetCursor to 1 while idle, Wake → events applied again from 1
```

- [ ] **Step 2: Run** `go test ./internal/syncer/`. Expected: FAIL.
- [ ] **Step 3: Implement `Syncer`.** Loop per index: take `tail.Wait()`, `Sequence`, page until empty, then wait for wake, poll or ctx. On an `Apply` error: log once per attempt (`slog.WarnContext`, key `"err"`), back off, retry the same page. At `MaxAttempts`, apply the page's events one at a time; for each that fails call `Store.Park`, then save the cursor past the page. A ticker at `ResyncInterval` calls `Resync` for each parked space and `Unpark` on success.
- [ ] **Step 4: Metrics** in `telemetry.go`, following `internal/search/telemetry.go`: gauges `habitat.syncer.lag` and `habitat.syncer.parked`, attribute `index`.
- [ ] **Step 5: Run** `go test ./internal/syncer/ -race`. Expected: PASS.
- [ ] **Step 6: Commit** `syncer: tail the event log into indexes`.

---

### Task 5: `Access`, `Grant`, and what each policy grants

**Files:**
- Modify: `internal/syntax/relationship.go` (add `Access`; `SpaceRole` stays until Task 8)
- Create: `internal/spacepolicy/grant.go`, `internal/spacepolicy/relationspace/records.go` + tests
- Modify: `internal/spacepolicy/policy.go` (`Policy` gains `WithTx`, `Config` gains `Grants`), `registry.go` (`WithTx`), and `personalspace`, `memberspace`, `managedspace`, `atgrp`, `relationspace`
- Modify: `internal/spacepolicy/policies/policies.go`, `cmd/pear/components.go` (relationspace needs the spaces store)

**Interfaces:**
- Produces:
```go
// internal/syntax
type Access string
const (
	AccessRead Access = "read"; AccessCreate Access = "create"; AccessUpdate Access = "update"
	AccessDelete Access = "delete"; AccessManageUpdate Access = "manage:update"; AccessManageDelete Access = "manage:delete"
)
var AllAccess = []Access{AccessRead, AccessCreate, AccessUpdate, AccessDelete, AccessManageUpdate, AccessManageDelete}
var WriteAccess = []Access{AccessCreate, AccessUpdate, AccessDelete}
func ParseAccess(s string) (Access, error) // ErrInvalidAccess

// internal/spacepolicy
type Subject interface{ isSubject() }
type UserSubject struct{ DID syntax.DID }
type PublicSubject struct{}
type SpaceSubject struct{ Space habitat_syntax.SpaceURI; Access habitat_syntax.Access }
type RoleSubject struct{ Group syntax.DID; Role string }
type Grant struct{ Subject Subject; Access []habitat_syntax.Access }
// Policy gains:
WithTx(tx *gorm.DB) Policy // reads through tx; a policy with no state returns itself
// Registry gains:
func (r *Registry) WithTx(tx *gorm.DB) *Registry
// Config gains (Readers stays until Task 10):
Grants(ctx context.Context, space habitat_syntax.SpaceURI) ([]Grant, error)
// memberspace only (for space_write_blocks):
func (c Config) WriteBlocked(ctx context.Context, space habitat_syntax.SpaceURI) ([]syntax.DID, error)

// internal/spacepolicy/relationspace
func ParseRelation(collection syntax.NSID, value map[string]any) (spacepolicy.Grant, bool) // false: not a valid relation
func LegacyRoleGrants(role string) ([]habitat_syntax.Access, bool) // reader/writer/manager/owner per spec section 3
func LegacyRoleCheck(role string) (habitat_syntax.Access, bool)    // reader→read, writer→create, manager→manage:update, owner→manage:delete
func New(roles RoleChecker, records *spaces.Store) Policy
```
- `ParseRelation` accepts the new shape (`access: [...]`, `subjectAccess`) and, until Task 9 removes it, the old one (`relation`, `subjectRole`) through the two `Legacy*` functions.
- relationspace's `Grants` lists both relation collections in the **authority's** repo of the space only.

- [ ] **Step 1: Write failing tests.** Table tests, one per policy, named `TestConfig_Grants`:

| Policy | Input | Expected `Grants` |
| --- | --- | --- |
| personalspace | any | none |
| managedspace | any | none |
| memberspace | members a(read), b(read,write), c(listed, neither) | `User a:[read]`, `User b:[read,create,update,delete]` |
| memberspace | `publicRead` | adds `Public:[read]` |
| memberspace | `publicWrite`, member d(write false) | adds `Public:[create,update,delete]`; `WriteBlocked` = [d] |
| atgrp | grants `{role: member, read}`, `{role: admin, read, write}` | `Role(group, member):[read]`, `Role(group, admin):[read,create,update,delete]` |
| atgrp | `publicRead` | adds `Public:[read]` |
| relationspace | records: userRelation(alice, access [read]), spaceRelation(space T, subjectAccess read, access [create]) | `User alice:[read]`, `Space(T, read):[create]` |
| relationspace | a userRelation in a non-authority repo | none |

  Also `TestConfig_GrantsReadsThroughTx` for memberspace and relationspace (a member or record written in an open transaction is returned by `registry.WithTx(tx)` and not by the plain registry), and in `records_test.go`: `TestParseRelation_LegacyRoles` (each of the four roles for both collections maps per the spec's two tables), `TestParseRelation_Malformed` (missing subject, bad DID, unknown access, empty access, wrong collection → `false`), `TestParseAccess`.

- [ ] **Step 2: Run** `go test ./internal/syntax/ ./internal/spacepolicy/...`. Expected: FAIL.
- [ ] **Step 3: Implement.** atgrp's `RoleSubject.Group` is `space.SpaceAuthority()`.
- [ ] **Step 4: Run** the same tests. Expected: PASS.
- [ ] **Step 5: Commit** `spacepolicy: state each policy's grants in scope terms`.

---

### Task 6: Access tables and the projector

**Files:**
- Create: `internal/access/models.go`, `projector.go`, `projector_test.go`
- Create: `internal/spaces/access_hook.go`; modify `internal/spaces/spaces.go` (`CreateSpace`, `DeleteSpace`), `policy.go` (`saveSpacePolicy`), `writes.go` (after the op loop in `applyWrites`)
- Modify: `internal/spacepolicy/memberspace/store.go`
- Modify: `cmd/pear/components.go`, `internal/pearapp/pearapp.go`, `cmd/pear/migrations/models.go`, `migrations.go` (`PearMigrationContext.Access`), `cmd/pear/tasks.go`
- Create: generated SQL migration `access_tables`; Go migration `<ts>_backfill_space_grants.go` + test

**Interfaces:**
- Consumes: Task 2 `PolicyChanged`; Task 5 `Registry.WithTx`, `Grants`, `WriteBlocked`.
- Produces:
```go
// internal/spaces
type RecordRef struct{ Collection syntax.NSID; Rkey syntax.RecordKey }
type AccessHook interface {
	Collections() []syntax.NSID
	SpaceChanged(ctx context.Context, tx *gorm.DB, space habitat_syntax.SpaceURI) error
	SpaceDeleted(ctx context.Context, tx *gorm.DB, space habitat_syntax.SpaceURI) error
	RecordsChanged(ctx context.Context, tx *gorm.DB, space habitat_syntax.SpaceURI, records []RecordRef) error
}
func (s *Store) SetAccessHook(h AccessHook) // once, at startup; shared by every WithTx copy

// internal/spacepolicy/memberspace
type AccessHook interface {
	SpaceChanged(ctx context.Context, tx *gorm.DB, space habitat_syntax.SpaceURI) error
}
func (s *Store) SetAccessHook(h AccessHook) // once, at startup; shared by every WithTx copy. Late, like the spaces store's: the projector needs the registry, which needs this store.

// internal/access
func Models() []any // space_grants, space_write_blocks, role_assignees; columns and indexes per spec section 5
type GroupRoles interface { // tx-bound: built from atgrp.Store.WithTx(tx)
	MemberRoles(ctx context.Context, group, member syntax.DID) ([]atgrp_policy.RoleID, error)
	Members(ctx context.Context, group syntax.DID) ([]syntax.DID, error)
}
func NewProjector(spaces *spaces.Store, registry *spacepolicy.Registry,
	groups func(tx *gorm.DB) GroupRoles) *Projector // implements spaces.AccessHook and memberspace.AccessHook
func (p *Projector) ProjectAll(ctx context.Context, tx *gorm.DB) error
```
- The spaces store calls the hook: `SpaceChanged` in `CreateSpace` and `saveSpacePolicy`; `SpaceDeleted` in `DeleteSpace`; `RecordsChanged` in `applyWrites` for ops in `Collections()` **when `repo == space.SpaceAuthority()`**. A nil hook is a no-op.
- `Collections()` is `UserRelationCollection`, `SpaceRelationCollection`, `atgrp.MembershipCollection`, `atgrp.RoleCollection`.
- Row rules: spec section 5. The authority row is `(space, "*", user, authority)`. `Public` with read → one `public` row with access `read`; with writes → three `public` rows. `PolicyChanged` is logged only when the diff for the space is non-empty.
- A policy that fails to parse (`ErrInvalidPolicy`, `ErrUnsupportedPolicy`) projects the authority row only.

- [ ] **Step 1: Write failing tests** (real spaces store on both dialects, real registry):

```go
func TestProjector_AuthorityRowOnCreate(t *testing.T)
func TestProjector_PolicySaveReprojects(t *testing.T)            // memberspace publicRead off → on adds the public row and logs one PolicyEvent
func TestProjector_NoChangeLogsNoEvent(t *testing.T)             // saving the same policy twice → one PolicyEvent
func TestProjector_MemberListChange(t *testing.T)                // PutMember → rows; DeleteMember → gone; write false under publicWrite → write block
func TestProjector_RelationRecordGrantsAndRevokes(t *testing.T)  // put userRelation → row in the same tx; delete → gone
func TestProjector_IgnoresNonAuthorityRelationRecords(t *testing.T)
func TestProjector_MembershipAndRoleRecords(t *testing.T)        // roles [a] → [b] moves the assignee row; deleting role b's record removes it for every member
func TestProjector_DeleteSpaceKeepsDownstreamRows(t *testing.T)  // B grants to A#read; delete A → A's rows gone, B's row naming A remains
func TestProjector_DeleteThenRecreate(t *testing.T)              // old grants gone at delete; new authority row at create
func TestProjector_BadDataGrantsNothing(t *testing.T)            // malformed relation record, unparseable policy → write succeeds, authority row only
func TestProjector_RollbackLeavesNothing(t *testing.T)           // PutRecord of a userRelation inside a tx that is rolled back → no grant row, no pending policy event
func TestProjector_ProjectAllRebuilds(t *testing.T)              // snapshot the three tables, truncate, ProjectAll → identical rows
func TestBackfillSpaceGrants(t *testing.T)                       // migration: two existing spaces → authority rows and one pending policy event each
```

- [ ] **Step 2: Run** `go test ./internal/access/ ./internal/spaces/ ./internal/spacepolicy/memberspace/`. Expected: FAIL.
- [ ] **Step 3: Implement** models, the hook calls in the spaces store, and the projector with one `syncSpace(tx, space)` (desired rows from `registry.WithTx(tx)`; diff; write; `PolicyChanged` if changed) and one `syncMember(tx, group, member)`.
- [ ] **Step 4: Schema and wiring.** `moon run pear:migration-diff -- access_tables`. In `components.go`: build the projector after the registry and `groups`, call `spacesStore.SetAccessHook(projector)` and `memberStore.SetAccessHook(projector)`. Add `Access *access.Projector` to `PearMigrationContext`. The backfill migration calls `ProjectAll`. Add task `pear run reproject-access` that runs `ProjectAll` in one transaction.
- [ ] **Step 5: Run** `go test ./internal/... ./cmd/pear/...` and `moon run pear:migration-check`. Expected: PASS. `perms` still answers every request; the tables fill beside it.
- [ ] **Step 6: Commit** `access: grant tables projected in the write's transaction`.

---

### Task 7: `access.Queries`

**Files:**
- Create: `internal/access/queries.go`, `queries_test.go`

**Interfaces:**
- Produces:
```go
type RoleRef struct{ Group syntax.DID; Role string }
type Audience struct{ Public bool; Users []syntax.DID; Roles []RoleRef }
func NewQueries(db *gorm.DB) *Queries
func (q *Queries) WithTx(tx *gorm.DB) *Queries
func (q *Queries) Check(ctx context.Context, user syntax.DID, a habitat_syntax.Access, space habitat_syntax.SpaceURI) (bool, error)
func (q *Queries) CheckWrite(ctx context.Context, user syntax.DID, space habitat_syntax.SpaceURI) (bool, error)
func (q *Queries) CheckSpace(ctx context.Context, subject habitat_syntax.SpaceURI, subjectAccess habitat_syntax.Access,
	a habitat_syntax.Access, space habitat_syntax.SpaceURI) (bool, error)
func (q *Queries) ListSpaces(ctx context.Context, user syntax.DID, a habitat_syntax.Access, spaceType *syntax.NSID) ([]habitat_syntax.SpaceURI, error)
func (q *Queries) ListSubjects(ctx context.Context, space habitat_syntax.SpaceURI, a habitat_syntax.Access) ([]syntax.DID, error)
func (q *Queries) Downstream(ctx context.Context, space habitat_syntax.SpaceURI) ([]habitat_syntax.SpaceURI, error)
func (q *Queries) Inheriting(ctx context.Context, space habitat_syntax.SpaceURI, a habitat_syntax.Access) ([]habitat_syntax.SpaceURI, error)
func (q *Queries) Audience(ctx context.Context, space habitat_syntax.SpaceURI) (Audience, error)
```
- Semantics: spec section 5 "Queries". Two shared recursive shapes:
  - **Backward** (from a space toward subjects): nodes `(space, access)` starting at the asked pair; step to `(subject space, detail)` for each `space` row at a node. A row is "at" node `(S, a)` when its space is S and its access is `a` or `*`.
  - **Forward** (from a user outward): start at every `(space, access)` the user holds directly (own row, public row not blocked, role row joined to `role_assignees`); step to `(g.space, g.access)` for each `space` row `g` whose subject is the node's space and whose `detail` is the node's access, or any detail when the node's access is `*`.
- A public write row does not match a user listed in `space_write_blocks` for that row's space.

- [ ] **Step 1: Write failing tests**, each seeding rows directly, each run on SQLite and Postgres:

```go
func TestQueries_Check(t *testing.T)
// authority (any access); direct user row; role row + assignee; space relation two levels deep;
// public read; public write allowed, and denied for a blocked member who can still read; stranger denied.
func TestQueries_CheckWrite(t *testing.T)                 // holder of only "create" → true; reader → false
func TestQueries_CyclesTerminate(t *testing.T)            // A#read←B#read, B#read←A#read: holder true, stranger false, no error
func TestQueries_DepthLimit(t *testing.T)                 // chain of 30 spaces: Check at depth 26+ is false and returns
func TestQueries_ListSpacesCoversEveryPolicy(t *testing.T) // authority-only, direct, via role, via space relation, public → all five; spaceType filter
func TestQueries_ListSpacesThroughAuthority(t *testing.T) // user is authority of T; S grants read to T#create → S listed
func TestQueries_DownstreamIsTransitive(t *testing.T)
func TestQueries_AudienceKeepsRolesUnexpanded(t *testing.T)
// docs: (read, space members#read); members: (read, role g/member); role_assignees(g, member, bob)
// → Audience(docs) = {Users: [docs authority, members authority], Roles: [{g, member}]}, bob not in Users.
func TestQueries_AudiencePublic(t *testing.T)
func TestQueries_CheckSpace(t *testing.T)
func TestQueries_ListSubjectsExpandsRoles(t *testing.T)
func TestQueries_Inheriting(t *testing.T)
func TestQueries_Parity(t *testing.T)
// With the real projector: for personalspace, memberspace (incl. publicRead, publicWrite+blocked) and atgrp
// (incl. publicRead), across users {authority, member with read, member with write, role holder, stranger}
// and actions {read, write}: Queries.Check/CheckWrite equals Enforcer.Authorize(...).Allowed with Client nil.
```

- [ ] **Step 2: Run** `go test ./internal/access/ -run Queries`. Expected: FAIL.
- [ ] **Step 3: Implement** with `db.Raw`. Keep each statement in a named constant with a comment saying what it walks.
- [ ] **Step 4: Run** `go test ./internal/access/`. Expected: PASS on both dialects.
- [ ] **Step 5: Commit** `access: checks and lists over the grant tables`.

---

### Task 8: Cut over and delete `perms` and OpenFGA

This is one change because every reader has to leave `perms` before it can be deleted.

**Files:**
- Modify: `internal/spacepolicy/relationspace/relationspace.go`, `records.go`; `internal/spacepolicy/authorities.go`, `lifecycle.go`, `policies/policies.go`
- Modify: `internal/authn/caller.go`, `caller_group_session.go`, `validator.go`
- Modify: `internal/spacepolicy/memberspace/manager/manager.go`; `internal/pearserver/relationship_*.go`, `space_migration.go`, `server.go`, `testutil/server.go`; `internal/spaces/testutil/store.go` (drop `WithFGA`)
- Modify: `cmd/pear/components.go` (delete `setupFGA`), `commands.go`, `flags.go` (any FGA flag), `migrations/migrations.go`, `migrations/20261202230000_delete_legacy_groups.go`, `go.mod`
- Create: Go migration `cmd/pear/migrations/<ts>_complete_member_lists.go` + test
- Delete: `internal/perms/`, `internal/fgastore/`, `internal/syntax` `SpaceRole`

**Interfaces:**
- Consumes: Task 7 `Queries`.
- Produces:
```go
// relationspace: records only, deterministic rkeys kept (move perms/rkey.go here)
func (p Policy) SetUserRelation(ctx context.Context, space habitat_syntax.SpaceURI, subject syntax.DID, a []habitat_syntax.Access) (habitat_syntax.SpaceRecordURI, error)
func (p Policy) SetSpaceRelation(ctx context.Context, space, subject habitat_syntax.SpaceURI, subjectAccess habitat_syntax.Access, a []habitat_syntax.Access) (habitat_syntax.SpaceRecordURI, error)
func (p Policy) DeleteRelation(ctx context.Context, uri habitat_syntax.SpaceRecordURI) error // ErrRelationNotFound
// relationspace.RoleChecker becomes:
type AccessChecker interface {
	Check(ctx context.Context, user syntax.DID, a habitat_syntax.Access, space habitat_syntax.SpaceURI) (bool, error)
	CheckWrite(ctx context.Context, user syntax.DID, space habitat_syntax.SpaceURI) (bool, error)
}
// authn.Caller: HoldRole(ctx, space, role) becomes
HoldAccess(ctx context.Context, space habitat_syntax.SpaceURI, a habitat_syntax.Access) error
// migrations.PearMigrationContext gains
LegacyFGA *gorm.DB // OpenFGA's tables: pear's own DB on Postgres, "<db>.fga.db" on SQLite; nil when absent
```
- Mappings:
  - `relationspace.Config.Check`: `ActionRead` → `Check(read)`; `ActionWrite` → `CheckWrite`; `ActionManage` → `Check(manage:update)`.
  - `HostedAuthorities.IsAuthority`: the legacy owner check becomes `Check(manage:delete)`.
  - Relationship handlers still speak roles on the wire in this task. They convert with `LegacyRoleGrants` (to write) and `LegacyRoleCheck` (to check). The owner rules in `relationship_helpers.go` become: changing relations needs `manage:update`; granting, changing or removing a grant that includes `manage:delete` needs `manage:delete`. `deleteRelation` applies the same rule to the record it deletes (review A10).
  - `manager.putMember` and `RemoveMembers` drop their `perms` calls. `Manager.IsMember` reads `memberspace.Store.GetMember` (`Read || Write`). `BackfillMembers` and its call in `commands.go` are deleted.
  - `Lifecycle` loses its cleanup argument.
  - `migrations.Relations` is implemented by a records-only adapter over `relationspace` (old migration `20261202230000` keeps compiling and deletes records; grant rows follow through the hook).
- `complete_member_lists` ports `manager.BackfillMembers` (`manager.go:272-310`): for every memberspace-policy space, read its tuples with plain SQL from `LegacyFGA`'s `tuple` table (`object_type = 'space'`, `object_id` = the URL-escaped legacy URI, `user_type = 'user'`, relations `can_read`/`can_write`/`can_manage_members`/`owner`, in the store named `habitat`) and add the members the list lacks. Nil `LegacyFGA` → no-op.

- [ ] **Step 1: Write failing tests.**

```go
// relationspace
func TestPolicy_SetUserRelationWritesOneRecordPerSubject(t *testing.T) // set twice with different access → one record, second value
func TestPolicy_SetSpaceRelationKeyedBySubjectAndSubjectAccess(t *testing.T)
func TestPolicy_DeleteRelationNotFound(t *testing.T)
func TestConfig_CheckMapsActions(t *testing.T)   // fake AccessChecker records the access asked for each Action
// pearserver
func TestSetUserRelation_AllowedOnNextCheck(t *testing.T)
func TestRevoke_DeniedOnNextCheck(t *testing.T)                         // Review Focus 1
func TestSetUserRelation_ManagerCannotGrantOwner(t *testing.T)
func TestDeleteRelation_ManagerCannotRemoveOwner(t *testing.T)          // A10
func TestManager_UpdateSpaceAllowedForManager(t *testing.T)            // the spec's stated behaviour change
func TestSpaceRelation_ReachesGroupMembers(t *testing.T)               // docs grants read to a group's members space → a role holder reads docs
// memberspace manager
func TestManager_PutMemberWritesNoRelationRecord(t *testing.T)
func TestManager_IsMemberReadsMemberList(t *testing.T)
// cmd/pear/migrations
func TestCompleteMemberLists(t *testing.T)
// seed a `tuple` table: can_read for a DID the member list lacks → row added with Read only;
// can_write → Read and Write; existing rows untouched; nil LegacyFGA → no-op.
```

- [ ] **Step 2: Run** `go test ./internal/...`. Expected: FAIL to compile, then FAIL.
- [ ] **Step 3: Implement** the mappings; switch every `CheckUserHasSpaceRole` consumer to `*access.Queries`; delete `perms`, `fgastore` and the OpenFGA requirements (`go mod tidy`).
- [ ] **Step 4: Run** `go test ./...` from the root and `golangci-lint run ./...`. Expected: PASS with existing test assertions unchanged. `grep -rn "internal/perms\|fgastore\|openfga\|SpaceRole\b" --include=*.go --include=go.mod .` prints nothing outside `cmd/pear/migrations`.
- [ ] **Step 5: Commit** `pear: authorize relationspace from the grant tables and remove OpenFGA`.

---

### Task 9: Scope vocabulary in records and lexicons

**Files:**
- Modify: `lexicons/network/habitat/relationship/*.json` (all eleven), regenerate `api/habitat/relationship_*.go` (`go run ./cmd/lexgen`, per `lexgen.json`) and the TypeScript API (see `typescript/api/moon.yml` for the task)
- Modify: `internal/pearserver/relationship_*.go`, `internal/spacepolicy/relationspace/records.go`
- Create: Go migrations `<ts>_delete_memberspace_relation_mirror.go`, `<ts>_rewrite_relation_records.go` + tests

**Interfaces:**
- Lexicon fields:

| Lexicon | Old | New |
| --- | --- | --- |
| `userRelation` record, `setUserRelation` input | `relation: string` | `access: string[]` (knownValues: the six `Access`), required, 1–6 unique items |
| `spaceRelation` record, `setSpaceRelation` input | `subjectRole`, `relation` | `subjectAccess: string`, `access: string[]` |
| `checkUserRelation`, `resolveRelations`, `resolveSpaces`, `listRelatedSpaces` params | `relation` | `access: string` (one `Access`) |
| `checkSpaceRelation` params | `subjectRole`, `relation` | `subjectAccess`, `access` |
| `listRelations` | `relation` filter and output field | `access` filter (one `Access`; matches records whose list contains it) and `access: string[]` output |

- Produces: `ParseRelation` accepts only the new shape; `LegacyRoleGrants`/`LegacyRoleCheck` move into the migration file as unexported functions.

- [ ] **Step 1: Write failing migration tests.**

```go
func TestDeleteMemberspaceRelationMirror(t *testing.T)
// userRelation records in a memberspace-policy space are deleted; those in a relationspace are kept;
// the memberspace's grant rows are unchanged (they come from the member list).
func TestRewriteRelationRecords(t *testing.T)
// userRelation{relation: manager} → {access: [read, create, update, delete, manage:update]}, same rkey;
// spaceRelation{subjectRole: writer, relation: reader} → {subjectAccess: create, access: [read]},
// written at the rkey for (subject, create), old rkey deleted; a record already in the new shape is untouched;
// the space's grant rows are the same before and after; running it twice changes nothing.
```

- [ ] **Step 2: Run** `go test ./cmd/pear/migrations/...`. Expected: FAIL.
- [ ] **Step 3: Implement the two migrations**, in that order by timestamp, both after Task 8's `complete_member_lists`. All record writes go through `spaces.Store` from `GetPearMigrationContext`, so the hook keeps the grant rows in step.
- [ ] **Step 4: Change the lexicons, regenerate, and update the handlers** to parse with `ParseAccess` and answer `InvalidRequest` for an unknown or duplicate value. Update handler tests to the new fields.
- [ ] **Step 5: Run** `go test ./...`. Expected: PASS. `grep -rn "Legacy\|subjectRole" --include=*.go internal` prints nothing.
- [ ] **Step 6: Commit** `relationship: relations are space scopes`.

---

### Task 10: Search as an index

**Files:**
- Modify: `internal/search/indexer.go` (rewrite), `search.go` (`Index` loses `Cursor`, `SetCursor`, `Cursors`; delete `RepoCursor`), `meilisearch.go` (delete the cursors index), `reindexer.go`, `telemetry.go`
- Modify: `internal/spacepolicy/policy.go` and every `Config` (delete `Readers` and `Audience`), `enforcer.go` (delete `Readers`)
- Modify: `cmd/pear/components.go`, `main.go`, `reindex.go`, `internal/pearapp/pearapp.go`, `internal/pearserver/testutil/server.go`
- Tests: `internal/search/indexer_test.go`, `reindexer_test.go`

**Interfaces:**
- Consumes: Task 4 `syncer.Index`, Task 7 `Queries.Audience`, `Queries.Downstream`.
- Produces:
```go
const IndexName syncer.IndexName = "search"
type AudienceSource interface { // *access.Queries
	Audience(ctx context.Context, space habitat_syntax.SpaceURI) (access.Audience, error)
	Downstream(ctx context.Context, space habitat_syntax.SpaceURI) ([]habitat_syntax.SpaceURI, error)
}
func NewIndexer(index Index, audience AudienceSource, opts ...IndexerOption) *Indexer // implements syncer.Index
func WithName(name syncer.IndexName) IndexerOption // default IndexName
// pearapp.App gains Syncer *syncer.Syncer; the test server gains
func (s *TestServer) Sync(t *testing.T) // RunUntilCaughtUp
```
- Event handling:
  - `CommitEvent` outside `habitat_syntax.ReservedCollections`: create/update → `Put` with the space's audience (loaded once per space per page); delete → `Delete`.
  - `SpaceDeletedEvent` → `DeleteSpace(space)`, then `SetSpaceAccess` for each `Downstream(space)`.
  - `PolicyEvent` → `SetSpaceAccess` for the space and each `Downstream(space)`.
  - `search.Access` from `access.Audience`: `Public`; `Users` → `Principals.Users`; `Roles` → `CommunityRoles{Community: Group, Role}`.
  - `Resync(space)`: `SetSpaceAccess(space)`.
- `pear` builds `syncer.New(spacesStore, spacesStore.Events(), syncer.NewStore(db), []syncer.Index{searchIndexer})` when Meilisearch is configured, and `main.go` runs it in the errgroup in place of `SearchIndexer.Run`.
- Reindex: `Reindexer` builds the new Meilisearch index with an `Indexer` named `search-reindex`, run by its own `syncer.Syncer` to `RunUntilCaughtUp`; it swaps the indexes, then `store.ResetCursor("search", <reindex cursor>)` and deletes the `search-reindex` cursor row. The serving pear replays from there; `Put` is rev-guarded.

- [ ] **Step 1: Write failing tests** (fake `Index`, fake `AudienceSource`):

```go
func TestIndexer_PutsAndDeletesDocuments(t *testing.T)
func TestIndexer_SkipsReservedCollections(t *testing.T)
func TestIndexer_PolicyEventRefreshesSpaceAndDownstream(t *testing.T) // Downstream(A) = [B, C] → SetSpaceAccess for A, B, C
func TestIndexer_SpaceDeletedPurgesAndRefreshesDownstream(t *testing.T)
func TestIndexer_DeleteThenRecreateInOnePage(t *testing.T)             // [deleted(S), policy(S), commit(S)] → DeleteSpace before Put
func TestIndexer_AccessKeepsRolesAsCommunityRoles(t *testing.T)
func TestIndexer_GroupMembershipCommitRefreshesNothing(t *testing.T)   // a membership commit → zero SetSpaceAccess calls
func TestIndexer_ApplyIsIdempotent(t *testing.T)
func TestReindexer_SwapsAndHandsCursorBack(t *testing.T)               // after Reindex: Cursor("search") == reindex cursor, no "search-reindex" row
```
  And one end-to-end test in `internal/pearserver` (Meilisearch test harness as the existing search tests use): a group member reads a doc space through a space relation and finds its record; remove their membership; the next search returns nothing, with no `Sync` in between.

- [ ] **Step 2: Run** `go test ./internal/search/...`. Expected: FAIL.
- [ ] **Step 3: Rewrite `Indexer`.** Delete the job queue, sweep, `Notify*`, `CaughtUp`, `RepoSource`, `AccessSource`, `DependentSpaces`, `ReaderSource`, `NewAccessSource`. Keep `document()`, blob text extraction and telemetry spans, fed from `CommitEvent` (`Value`, `Cid`, `Rev`, `Operation`).
- [ ] **Step 4: Drop the old cursors.** They lived in a Meilisearch index, not SQL: `OpenMeilisearch` deletes that index if it exists. The `search` cursor row starts at 0, so the first run replays the log.
- [ ] **Step 5: Delete `Readers`/`Audience`** from `spacepolicy` now that nothing calls them. Existing search tests that write and then search call `Sync` between.
- [ ] **Step 6: Run** `go test ./...`. Expected: PASS.
- [ ] **Step 7: Commit** `search: index from the event log`.

---

### Task 11: TypeScript callers

**Files:**
- Modify: `typescript/apps/app/src/server/fns/docs.ts`, `src/server/docs/comments.server.ts`, `src/server/docs/sink.ts`, `src/server/docs/docs.server.ts`, `src/db/docs.ts`, `src/db/schema.ts`
- Create: `typescript/apps/app/src/server/docs/access.ts`
- Tests: `test/comments.server.test.ts`, `test/docSink.test.ts`, `test/docAccess.test.ts`, `test/docsIndex.test.ts`

**Interfaces:**
- Produces, in `access.ts`:
```ts
export type Access = "read" | "create" | "update" | "delete" | "manage:update" | "manage:delete";
export const READ: Access[] = ["read"];
export const WRITE: Access[] = ["read", "create", "update", "delete"];
export const MANAGE: Access[] = [...WRITE, "manage:update"];
export const OWN: Access[] = [...MANAGE, "manage:delete"];
// The single access that distinguishes each level, for checks and subjectAccess.
export const holds = { read: "read", write: "create", manage: "manage:update", own: "manage:delete" } as const;
```
- Replacements: `"reader"` → `READ` / `holds.read`; `"writer"` → `WRITE` / `holds.write`; `"manager"` → `MANAGE` / `holds.manage`; `"owner"` → `holds.own`. The docs index stores a record's `access` list; `relation === "writer"` tests become `access.includes("create")`. If `schema.ts` stores `relation` as a column, add a D1 migration that rewrites stored values with the same mapping.

- [ ] **Step 1: Update the tests** to the new fields and values.
- [ ] **Step 2: Run** `pnpm --filter app test`. Expected: FAIL.
- [ ] **Step 3: Implement** the replacements.
- [ ] **Step 4: Run** `pnpm --filter app test` and the app's typecheck task. Expected: PASS. `grep -rn '"reader"\|"writer"\|"manager"\|subjectRole' typescript/apps/app/src` prints nothing.
- [ ] **Step 5: Commit** `app: relations are space scopes`.

---

### Task 12: Clean up and verify end to end

**Files:**
- Modify: `cmd/pear/tasks.go` (task `drop-legacy-fga`), `internal/access/doc.go`, `cmd/pear/migrations/README.md`
- Modify: `e2e/tests/*.spec.ts` only where a permission change is followed by a **search** (poll with the harness's existing retry helper)

- [ ] **Step 1: Write failing test** `TestDropLegacyFGA`: on Postgres, a database holding OpenFGA's tables (`tuple`, `authorization_model`, `store`, `assertion`, `changelog`, `fga_goose_db_version`) → all dropped, pear's tables untouched; running it again is a no-op. On SQLite the task removes `<db>.fga.db` if present.
- [ ] **Step 2: Implement** the task. It is run by hand after the release, never by `pear migrate`.
- [ ] **Step 3: Write `internal/access/doc.go`**: the three tables, what is and is not modelled (`allowedApps`, managedspace), that enforcement of every policy but relationspace stays in `Config.Check`, and how to rebuild (`pear run reproject-access`).
- [ ] **Step 4: Run everything.** `go test ./... -race`, `golangci-lint run ./...`, `moon run pear:migration-check`, `pnpm --filter app test`, then the e2e suite (see `e2e/moon.yml`). Expected: PASS.
- [ ] **Step 5: Manual check** with `moon run pear:dev`: create a doc, share it with a second user as viewer, confirm they can open it at once and find it in search within a few seconds; unshare, confirm they are refused at once and search stops returning it; `GET /xrpc/network.habitat.relationship.listRelatedSpaces?did=<user>&access=read` lists a memberspace, a group space and a relationspace.
- [ ] **Step 6: Commit** `pear: task to drop OpenFGA's tables`.

---

## Spec coverage

| Spec section | Task |
| --- | --- |
| 1 Event log, single wake | 1, 2 |
| 2 Syncer, failures, parking | 3, 4 |
| 3 Relations as scopes | 5, 8, 9, 11 |
| 4 What each policy grants | 5 |
| 5 Access tables, projection, queries, removals | 6, 7, 8 |
| 6 Search as an index | 10 |
| Migrations 1–6 | 3, 6, 8, 9, 10, 12 |
