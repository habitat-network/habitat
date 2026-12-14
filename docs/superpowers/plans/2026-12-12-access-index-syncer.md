# Syncer and Access Index Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make OpenFGA and search derived indexes of pear's event log, fed by one syncer, with every known space policy modelled in OpenFGA in the vocabulary of space scopes.

**Architecture:** `spaces.Store` gains a `policy` event kind and an `EventLog` handle (one wake, one shared sequencing run). `internal/syncer` tails the log with one cursor per index and calls `Index.Apply`. `internal/access` is the OpenFGA index (model, projection, queries) and replaces `internal/perms`; `search.Indexer` becomes the second index. Relation records are written by `relationspace` alone and nothing writes tuples in a request.

**Tech Stack:** Go 1.26, gorm, goose + Atlas migrations, OpenFGA v1.23 embedded server, `github.com/openfga/language/pkg/go` (DSL transformer), Meilisearch, testify. TypeScript app (`typescript/apps/app`) for the relationship callers.

**Spec:** `docs/superpowers/specs/2026-12-09-access-index-syncer-design.md`. Read it before any task. Background: `docs/reviews/2026-12-01-spaces-groups-app-review.md` sections 4.2, 5.1, 6.5, 7.2.

## Global Constraints

- House style is `.claude/rules/go-conventions.md`: typed IDs, no values in `context`, handle or return an error (not both), almost no type assertions, constructors take interfaces, discriminated unions use an interface with an unexported method.
- New Go APIs are written test-first with the `go-tdd` skill.
- Nothing writes OpenFGA tuples in a request path. Only `access.Index` writes tuples.
- `Access` values, exactly: `read`, `create`, `update`, `delete`, `manage:update`, `manage:delete`. OpenFGA relation names replace `:` with `_`.
- The subscribe stream and `getSnapshot` output must not change, except: a subscriber that is behind now receives a space's deletion before the records of a space recreated at the same URI.
- `ListEvents` is inclusive (`seq >= cursor`). A saved cursor is the last applied seq plus one.
- Schema changes: edit the GORM model, then `moon run pear:migration-diff -- <name>` (both dialects). Data changes: `moon run pear:migration-create -- <name> go`. See `cmd/pear/migrations/README.md`.
- Go tests: `go test ./internal/<pkg>/...` from the repo root. Lint: `golangci-lint run ./internal/<pkg>/`.
- Commit after each task. Commit messages follow the repo's `area: sentence` form (`git log --oneline`).
- `typescript/apps/app` is mid-refactor (`docs/superpowers/plans/2026-12-03-app-server-refactor.md`). Task 13 touches four of its server files; rebase onto `main` first and keep the edits to the relation values only.

## Review Focus

1. **Grant, then act at once.** A caller sets a user relation and immediately reads or writes as that user. Expected: the app waits for the grant rather than surfacing `NotMember`. Pinned in Task 13 (`awaitAccess`) and Task 10 (handler tests wait on `CaughtUp`).
2. **Revoke while the access index is unreachable.** OpenFGA is down when a relation is deleted. Expected: the revoke is applied when it returns, never dropped. Pinned in Task 4 (`TestSyncer_RetriesFailedPageWithoutAdvancing`).
3. **Space deleted and recreated at the same URI while an index is behind.** Expected: the index drops the old space's tuples and documents before applying the new ones. Pinned in Task 2 and Task 7.
4. **A malformed relation record or an unparseable policy in the log.** Expected: it grants nothing and the index keeps moving. Pinned in Task 5 and Task 7.
5. **A user removed from a group that another space reaches through a space relation.** Expected: they stop matching search results in that space with no recompute. Pinned in Task 12.

---

## File Structure

| Path | Responsibility |
| --- | --- |
| `internal/spaces/eventlog.go` (new) | `EventLog`: wake, wait, shared sequencing |
| `internal/spaces/events.go` | `PolicyEvent`, `EventFilter.IncludePolicy`, `Store.PolicyChanged` |
| `internal/syncer/` (new) | `Syncer`, `Index`, cursor and parked tables |
| `internal/syntax/relationship.go` | `Access` replaces `SpaceRole` |
| `internal/spacepolicy/grant.go` (new) | `Grant`, `Subject` |
| `internal/spacepolicy/relationspace/records.go` (new) | parse and write relation records |
| `internal/access/model.fga`, `engine.go`, `keys.go` (new) | OpenFGA model, engine wrapper, key encoding |
| `internal/access/index.go`, `sources.go` (new) | `access.Index` |
| `internal/access/queries.go` (new) | `access.Queries` |
| `internal/fgastore/` | shrinks to opening the datastore and server |
| `internal/perms/` | deleted |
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
- Modify: `internal/spaces/events.go`, `spaces.go` (`CreateSpace`), `policy.go` (`saveSpacePolicy`)
- Modify: `internal/spacepolicy/memberspace/store.go`, `cmd/pear/components.go`, every `memberspace.NewStore` caller
- Modify: `internal/spacestream/snapshot.go`, `stream.go` (`Source`)
- Create: Go migration `cmd/pear/migrations/<ts>_backfill_policy_events.go` + test
- Test: `internal/spaces/events_test.go`, `internal/spacepolicy/memberspace/store_test.go`, `internal/spacestream/snapshot_test.go`

**Interfaces:**
- Produces:
```go
type PolicyEvent struct { Seq EventSeq; Space habitat_syntax.SpaceURI; Time time.Time }
// EventFilter gains:
IncludePolicy bool // false: ListEvents returns no PolicyEvent (the stream's default)
// PolicyChanged logs, in tx, that who may access space changed other than by a record write.
func (s *Store) PolicyChanged(ctx context.Context, tx *gorm.DB, space habitat_syntax.SpaceURI) error
// memberspace:
type ChangeLog interface {
	PolicyChanged(ctx context.Context, tx *gorm.DB, space habitat_syntax.SpaceURI) error
}
func NewStore(db *gorm.DB, log ChangeLog) *Store
```
- The event row key is `(space, kind="policy", repo="", collection="", rkey="")`; `Rev` is `s.clock.Next()`.

- [ ] **Step 1: Write failing tests** in `events_test.go`:

```go
func TestListEvents_PolicyEventOnCreateAndPolicySave(t *testing.T)
// create a space, SequenceEvents, ListEvents{IncludePolicy:true} → one PolicyEvent;
// SetSpacePolicy → still one PolicyEvent, with a higher Seq.
func TestListEvents_OmitsPolicyEventsByDefault(t *testing.T)
func TestListEvents_DeletionSurvivesRecreate(t *testing.T)
// create, put a record, delete, create again at the same URI, put a record:
// events in order are SpaceDeletedEvent, PolicyEvent, CommitEvent.
```
In `memberspace/store_test.go`: `TestStore_MemberWritesLogPolicyChange` (`PutMember`, `AddMemberIfMissing` that inserts, `DeleteMember` each call the fake `ChangeLog` once; `AddMemberIfMissing` that finds the member calls it zero times).
In `snapshot_test.go`: `TestSnapshot_OmitsDeletionOfLiveSpace`.

- [ ] **Step 2: Run** those tests. Expected: FAIL.
- [ ] **Step 3: Implement.** `CreateSpace` stops deleting the `space_deleted` event and calls `PolicyChanged`. `saveSpacePolicy` calls it. `ListEvents` adds `e.kind <> 'policy'` unless `IncludePolicy`; the narrowed-filter branch treats `policy` like `space_deleted` (matched by `Spaces` alone). `Snapshot` skips a `SpaceDeletedEvent` whose space exists now (`Source` gains `CheckSpaceExists`).
- [ ] **Step 4: Backfill migration.** For every row of `spaces`, insert a pending (`seq = 0`) `policy` event if none exists. Test: two spaces, one already holding a policy event → exactly two policy rows afterwards.
- [ ] **Step 5: Run** `go test ./internal/spaces/... ./internal/spacestream/... ./internal/spacepolicy/... ./cmd/pear/migrations/...`. Expected: PASS, including the existing stream golden tests unchanged.
- [ ] **Step 6: Commit** `spaces: log policy and member-list changes as events`.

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
	Park(ctx context.Context, space habitat_syntax.SpaceURI) error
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
func (s *Syncer) RunUntilCaughtUp(ctx context.Context) error // migrate cutover and tests
func WithPageSize(n int) Option            // default 100
func WithPollInterval(d time.Duration) Option // default 2s
func WithMaxAttempts(n int) Option         // default 5
func WithBackoff(base, max time.Duration) Option // default 1s, 1m
func WithResyncInterval(d time.Duration) Option  // default 5m
```
- Rules the tests pin: one goroutine per index; the cursor is read from the store every iteration (never cached); index `i` is given only events with `Seq < Cursor(indexes[i-1])` (index 0: up to head); `ListEvents` is called with `IncludePolicy: true` and no other filter.

- [ ] **Step 1: Write failing tests** with a fake `Index` that records pages and can be told to fail:

```go
func TestSyncer_AppliesInOrderAndSavesCursorPastLastEvent(t *testing.T) // 3 events seq 1..3 → Cursor == 4
func TestSyncer_RetriesFailedPageWithoutAdvancing(t *testing.T)         // Apply fails twice → same page 3 times, cursor moves once
func TestSyncer_SecondIndexNeverPassesFirst(t *testing.T)               // first index blocked at seq 2 → second sees only seq 1
func TestSyncer_ParksAfterMaxAttempts(t *testing.T)
// page [e1(A), e2(B), e3(A)], Apply fails whenever the page holds e2. After MaxAttempts:
// Apply called with [e1], [e2] (fails), [e3]; Park(B) called once; store.Parked == [B]; cursor past e3.
func TestSyncer_ResyncsParkedSpaces(t *testing.T)                       // Resync(B) succeeds → Parked empty
func TestSyncer_ResyncCascadesToLaterIndexes(t *testing.T)
// indexes [first, second]; B parked for first. When first.Resync(B) succeeds, second.Resync(B) is called once.
// A space parked for second alone never calls first.Resync.
func TestSyncer_CaughtUp(t *testing.T)                                  // false while behind, true at head, false again after a new event
func TestSyncer_RunUntilCaughtUpReturns(t *testing.T)
func TestSyncer_WakeAppliesWithoutWaitingForPoll(t *testing.T)          // PollInterval 1h, Wake → applied within 1s
```

- [ ] **Step 2: Run** `go test ./internal/syncer/`. Expected: FAIL.
- [ ] **Step 3: Implement `Syncer`.** Loop per index: take `tail.Wait()`, `Sequence`, page until empty, then wait for wake, poll or ctx. On an `Apply` error: log once per attempt (`slog.WarnContext`, key `"err"`), back off, retry the same page. At `MaxAttempts`, apply the page's events one at a time; for each that fails call `Index.Park` (its error is logged, not retried) and `Store.Park`, then save the cursor past the page. A ticker at `ResyncInterval` calls `Resync` for each parked space and `Unpark` on success. After a successful resync it calls `Resync` for the same space on every later index; a failure there parks the space for that index.
- [ ] **Step 4: Metrics** in `telemetry.go`, following `internal/search/telemetry.go`: gauges `habitat.syncer.lag` and `habitat.syncer.parked`, attribute `index`.
- [ ] **Step 5: Run** `go test ./internal/syncer/ -race`. Expected: PASS.
- [ ] **Step 6: Commit** `syncer: tail the event log into indexes`.

---

### Task 5: `Access`, `Grant`, and what each policy grants

**Files:**
- Modify: `internal/syntax/relationship.go` (add `Access`; `SpaceRole` stays until Task 10)
- Create: `internal/spacepolicy/grant.go`, `internal/spacepolicy/relationspace/records.go` + tests
- Modify: `internal/spacepolicy/policy.go` (`Config` gains `Grants`), and `Config` in `personalspace`, `memberspace`, `managedspace`, `atgrp`, `relationspace`
- Modify: `internal/spacepolicy/policies/policies.go`, `cmd/pear/components.go` (relationspace needs a record reader)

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
// Config gains (Readers stays until Task 12):
Grants(ctx context.Context, space habitat_syntax.SpaceURI) ([]Grant, error)
// memberspace only, alongside Grants (for write_blocked):
func (c Config) WriteBlocked(ctx context.Context, space habitat_syntax.SpaceURI) ([]syntax.DID, error)

// internal/spacepolicy/relationspace
type Records interface { // *spaces.Store
	ListRecords(...) // the existing spaces.Store.ListRecords signature
}
func ParseRelation(collection syntax.NSID, value map[string]any) (spacepolicy.Grant, bool) // false: not a valid relation
func LegacyRoleGrants(role string) ([]habitat_syntax.Access, bool) // reader/writer/manager/owner per spec section 3
func LegacyRoleCheck(role string) (habitat_syntax.Access, bool)    // reader→read, writer→create, manager→manage:update, owner→manage:delete
func New(roles RoleChecker, records Records) Policy
```
- `ParseRelation` accepts the new shape (`access: [...]`, `subjectAccess`) and, until Task 11 removes it, the old one (`relation`, `subjectRole`) through the two `Legacy*` functions.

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

  And in `records_test.go`: `TestParseRelation_LegacyRoles` (each of the four roles for both collections maps per the spec's two tables), `TestParseRelation_Malformed` (missing subject, bad DID, unknown access, empty access, wrong collection → `false`), `TestParseAccess`.

- [ ] **Step 2: Run** `go test ./internal/syntax/ ./internal/spacepolicy/...`. Expected: FAIL.
- [ ] **Step 3: Implement.** atgrp's `RoleSubject.Group` is `space.SpaceAuthority()`. relationspace lists both relation collections in the authority's repo of `space` and keeps what `ParseRelation` accepts.
- [ ] **Step 4: Run** the same tests. Expected: PASS.
- [ ] **Step 5: Commit** `spacepolicy: state each policy's grants in scope terms`.

---

### Task 6: OpenFGA model and engine

**Files:**
- Create: `internal/access/model.fga` (the model in spec section 5, verbatim), `engine.go`, `keys.go`, `engine_test.go`
- Modify: `internal/fgastore/fgastore.go` (add `Server()`), `go.mod` (`github.com/openfga/language/pkg/go` becomes a direct dependency)

**Interfaces:**
- Produces:
```go
package access
type Tuple struct{ Object, Relation, User string }
const StoreName = "habitat-access"
// OpenEngine finds or creates StoreName on fga's server, writes model.fga
// only if it differs from the store's latest model, and pins that model id
// on every call.
func OpenEngine(ctx context.Context, fga *fgastore.FGA) (*Engine, error)
func (e *Engine) Check(ctx context.Context, user, relation, object string) (bool, error)
func (e *Engine) ListObjects(ctx context.Context, user, relation, objectType string) ([]string, error)
func (e *Engine) ListUsers(ctx context.Context, object, relation, userType string) ([]string, error)
func (e *Engine) Read(ctx context.Context, filter Tuple) ([]Tuple, error) // every page
func (e *Engine) Write(ctx context.Context, writes, deletes []Tuple) error // batched; duplicates and missing ignored
// keys.go
func SpaceObject(uri habitat_syntax.SpaceURI) string         // "space:" + QueryEscape(uri.Legacy())
func UserString(did syntax.DID) string                       // "user:" + QueryEscape(did)
func RoleObject(group syntax.DID, role string) string        // "role:" + QueryEscape(group + "/" + role)
func Relation(a habitat_syntax.Access) string                // ":" → "_"
const PublicUser = "user:*"
// and the inverse parsers ParseSpaceObject, ParseUser, ParseRoleObject
// fgastore
func (f *FGA) Server() *server.Server
```

- [ ] **Step 1: Write failing tests** in `engine_test.go` over `fgastore.NewMemory`:

```go
func TestEngine_Model(t *testing.T)
// the scenarios the spec lists as checked: authority-only space; role grant; space relation two
// levels deep; public read; public_write with a write_blocked member; two spaces granting to each
// other (Check true for a holder, false for a stranger, no error); ListObjects and ListUsers.
func TestEngine_ReadPagesPastFifty(t *testing.T)   // write 120 tuples on one object → Read returns 120
func TestEngine_WriteBatches(t *testing.T)         // 250 writes in one call succeed
func TestEngine_WriteIgnoresDuplicatesAndMissing(t *testing.T)
func TestOpenEngine_ReusesModel(t *testing.T)      // open twice → same model id, one model in the store
func TestKeys_RoundTrip(t *testing.T)
```

- [ ] **Step 2: Run** `go test ./internal/access/`. Expected: FAIL.
- [ ] **Step 3: Implement.** Embed `model.fga` and convert with `transformer.TransformDSLToProto`. Compare with the latest stored model by `proto.Equal` on type definitions.
- [ ] **Step 4: Run** `go test ./internal/access/`. Expected: PASS.
- [ ] **Step 5: Commit** `access: OpenFGA model for space scopes`.

---

### Task 7: The access index

**Files:**
- Create: `internal/access/index.go`, `sources.go`, `index_test.go`

**Interfaces:**
- Consumes: Task 4 `syncer.Index`; Task 5 `Grants`, `WriteBlocked`; Task 6 `Engine`.
- Produces:
```go
const IndexName syncer.IndexName = "access"
type Policies interface { // *spacepolicy.Enforcer
	Config(ctx context.Context, space habitat_syntax.SpaceURI) (spacepolicy.Config, error)
}
type GroupRoles interface { // *atgrp.Store
	MemberRoles(ctx context.Context, group, member syntax.DID) ([]atgrp_policy.RoleID, error)
}
func NewIndex(engine *Engine, policies Policies, groups GroupRoles) *Index // implements syncer.Index
```
- Projection rules:
  - Space S: `authority@user:<S authority>`, plus the tuple table in spec section 5 for each `Grant`, plus `write_blocked` for memberspace. `Config` returning `spaces.ErrSpaceNotFound`, `spacepolicy.ErrSpaceDeleted`, `ErrInvalidPolicy` or `ErrUnsupportedPolicy` means **no tuples** and is not an error.
  - Group member (G, M): `role:G/r#assignee@user:M` for each role `MemberRoles` returns. Stored tuples are found with `Read{User: user:M, Object: "role:"}` filtered to G.
  - Affected by event: `PolicyEvent`, `SpaceDeletedEvent`, and a `CommitEvent` in `UserRelationCollection` or `SpaceRelationCollection` → the event's space. A `CommitEvent` in `atgrp.MembershipCollection` → (space authority, rkey as member DID); an rkey that is not a DID is skipped.
  - `Apply` resyncs each affected object once per page. `Resync(space)` resyncs the space object. `Park(space)` deletes every tuple whose object is the space.
  - Tuples on other spaces that name S as a subject are never touched when S is deleted.

- [ ] **Step 1: Write failing tests** with a real spaces store (`internal/spaces/testutil`), a memory engine and the real policy registry:

```go
func TestIndex_Parity(t *testing.T)
// For personalspace, memberspace (incl. publicRead, publicWrite+blocked) and atgrp (incl. publicRead),
// across users {authority, member with read, member with write, role holder, stranger} and
// actions {read, write}: after Apply of the log, engine.Check(user, "read"|"write", space)
// equals Enforcer.Authorize(...).Allowed with Client nil. allowedApps policies are excluded.
func TestIndex_RelationRecordGrantsAndRevokes(t *testing.T)   // put userRelation → Check true; delete it → false
func TestIndex_SpaceRelationReachesGroupMembers(t *testing.T) // docs space: spaceRelation(members space, read → read); a role holder reads docs
func TestIndex_MembershipChangeMovesAssignee(t *testing.T)    // roles [a] → [b]: assignee of a gone, of b present
func TestIndex_DeleteThenRecreate(t *testing.T)               // old grants gone, new ones present, applied from one page
func TestIndex_DeletedSubjectKeepsDownstreamTuple(t *testing.T) // B grants to A#read; delete A → B's tuple remains, A's holders can't read B
func TestIndex_BadDataGrantsNothing(t *testing.T)             // malformed relation record, unparseable policy JSON → Apply nil, no tuples beyond authority
func TestIndex_ApplyIsIdempotent(t *testing.T)                // Apply the same page twice → Read unchanged
func TestIndex_RebuildFromZero(t *testing.T)                  // new engine store, replay whole log → identical tuple set
func TestIndex_Park(t *testing.T)                             // Park(space) → no tuples with that object
```

- [ ] **Step 2: Run** `go test ./internal/access/ -run Index`. Expected: FAIL.
- [ ] **Step 3: Implement** `Index` with two unexported sources (`spaceGrants`, `groupRoles`) behind the `source` interface in the spec, and one `sync(object)` that reads stored tuples for the object, diffs, and calls `Engine.Write`.
- [ ] **Step 4: Run** `go test ./internal/access/`. Expected: PASS.
- [ ] **Step 5: Commit** `access: project policies and relations into OpenFGA`.

---

### Task 8: `access.Queries`

**Files:**
- Create: `internal/access/queries.go`, `queries_test.go`

**Interfaces:**
- Produces:
```go
type RoleRef struct{ Group syntax.DID; Role string }
type Audience struct{ Public bool; Users []syntax.DID; Roles []RoleRef }
func NewQueries(engine *Engine) *Queries
func (q *Queries) Check(ctx context.Context, user syntax.DID, a habitat_syntax.Access, space habitat_syntax.SpaceURI) (bool, error)
func (q *Queries) CheckWrite(ctx context.Context, user syntax.DID, space habitat_syntax.SpaceURI) (bool, error) // the computed "write"
func (q *Queries) CheckSpace(ctx context.Context, subject habitat_syntax.SpaceURI, subjectAccess habitat_syntax.Access,
	a habitat_syntax.Access, space habitat_syntax.SpaceURI) (bool, error)
func (q *Queries) ListSpaces(ctx context.Context, user syntax.DID, a habitat_syntax.Access, spaceType *syntax.NSID) ([]habitat_syntax.SpaceURI, error)
func (q *Queries) ListSubjects(ctx context.Context, space habitat_syntax.SpaceURI, a habitat_syntax.Access) ([]syntax.DID, error)
func (q *Queries) Downstream(ctx context.Context, space habitat_syntax.SpaceURI) ([]habitat_syntax.SpaceURI, error)
func (q *Queries) Inheriting(ctx context.Context, space habitat_syntax.SpaceURI, a habitat_syntax.Access) ([]habitat_syntax.SpaceURI, error)
func (q *Queries) Audience(ctx context.Context, space habitat_syntax.SpaceURI) (Audience, error)
```
- `Downstream`: breadth-first over `Read{User: space:S#<each relation>, Object: "space:"}`, visited set, S excluded.
- `Audience`: walk `read` tuples of the space. `user:*` → `Public`; `user:` → `Users`; `role:…#assignee` → `Roles`; `space:T#r` → recurse into T's relation `r` (the `authority` tuple of every visited space counts as a user). Visited set on (space, relation).

- [ ] **Step 1: Write failing tests**, each seeding tuples through `Engine.Write`:

```go
func TestQueries_ListSpacesCoversEveryPolicy(t *testing.T) // one authority-only, one direct, one via role, one via space relation, one public → all five, filtered by spaceType
func TestQueries_DownstreamIsTransitiveAndTerminatesOnCycles(t *testing.T)
func TestQueries_AudienceKeepsRolesUnexpanded(t *testing.T)
// docs#read@members#read, members#read@role:g/member#assignee, role:g/member#assignee@bob
// → Audience(docs) = {Users: [docs authority, members authority], Roles: [{g, member}]}, bob not in Users.
func TestQueries_AudiencePublic(t *testing.T)
func TestQueries_CheckSpace(t *testing.T)
func TestQueries_ListSubjects(t *testing.T)
func TestQueries_Inheriting(t *testing.T)
```

- [ ] **Step 2: Run**, expect FAIL. **Step 3: Implement.** **Step 4: Run** `go test ./internal/access/`, expect PASS.
- [ ] **Step 5: Commit** `access: queries over the index`.

---

### Task 9: Run the syncer in pear

**Files:**
- Modify: `cmd/pear/components.go`, `cmd/pear/main.go`, `cmd/pear/commands.go` (`migrate`), `internal/pearapp/pearapp.go`
- Modify: `internal/pearserver/testutil/server.go`, `cmd/pear/testutil/testutil.go`
- Test: `cmd/pear/pear_test.go`

**Interfaces:**
- Produces: `pearapp.App.Syncer *syncer.Syncer`, `App.Access *access.Queries`; test server field `Syncer` and helper `func (s *TestServer) Sync(t *testing.T)` which calls `RunUntilCaughtUp`.

- [ ] **Step 1: Write failing test** `TestServe_AccessIndexFollowsRelations`: start pear's components, create a relationspace, `SetUserRelation` through the existing `perms` store, `Sync`, assert `App.Access.Check(user, read, space)` is true.
- [ ] **Step 2: Run** `go test ./cmd/pear/ -run AccessIndex`. Expected: FAIL.
- [ ] **Step 3: Wire.** `setupFGA` returns `*fgastore.FGA`. Build `access.OpenEngine(fgaStore)`, `access.NewIndex`, `syncer.New(spacesStore, spacesStore.Events(), syncer.NewStore(db), []syncer.Index{accessIndex})`; `main.go` runs `app.Syncer.Run` in the errgroup. `migrate` calls `app.Syncer.RunUntilCaughtUp(ctx)` after `migrations.Run` (the cutover step: pear must not serve an empty access index).
- [ ] **Step 4: Run** `go test ./cmd/pear/...`. Expected: PASS. The old `perms` path still answers every request; the index runs beside it.
- [ ] **Step 5: Commit** `pear: run the access index beside perms`.

---

### Task 10: Cut over to the access index and delete `perms`

This is one change because the readers and the writer of tuples must switch together.

**Files:**
- Modify: `internal/spacepolicy/relationspace/relationspace.go`, `records.go`; `internal/spacepolicy/authorities.go`, `lifecycle.go`, `policies/policies.go`
- Modify: `internal/authn/caller.go`, `caller_group_session.go`, `validator.go`
- Modify: `internal/spacepolicy/memberspace/manager/manager.go`; `internal/pearserver/relationship_*.go`, `space_migration.go`, `server.go`, `testutil/server.go`
- Modify: `cmd/pear/components.go`, `commands.go`, `migrations/migrations.go`, `migrations/20261202230000_delete_legacy_groups.go`
- Create: Go migration `cmd/pear/migrations/<ts>_complete_member_lists.go` + test
- Delete: `internal/perms/`; from `internal/fgastore`: `model.go`, `encoding.go`, the `Store` interface and every method but the constructors, `Server` and `Close`; `internal/syntax` `SpaceRole`
- Tests: every `_test.go` that grants then checks calls `Sync` between them

**Interfaces:**
- Consumes: Task 8 `Queries`.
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
```
- Mappings:
  - `relationspace.Config.Check`: `ActionRead` → `Check(read)`; `ActionWrite` → `CheckWrite`; `ActionManage` → `Check(manage:update)`.
  - `HostedAuthorities.IsAuthority`: the legacy owner check becomes `Check(manage:delete)`.
  - Relationship handlers still speak roles on the wire in this task. They convert with `LegacyRoleGrants` (to write) and `LegacyRoleCheck` (to check). The owner rules in `relationship_helpers.go` become: changing relations needs `manage:update`; granting, changing or removing a grant that includes `manage:delete` needs `manage:delete`. `deleteRelation` applies the same rule to the record it deletes (review A10).
  - `manager.putMember` and `RemoveMembers` drop their `perms` calls. `Manager.IsMember` reads `memberspace.Store.GetMember` (`Read || Write`). `BackfillMembers` and its call in `commands.go` are deleted; the `complete_member_lists` migration below does its job one last time.
  - `Lifecycle` loses its cleanup argument.
  - `migrations.Relations` is implemented by a records-only adapter over `relationspace` (old migration `20261202230000` keeps compiling and deletes records; tuples follow).

- [ ] **Step 1: Write failing tests.**

```go
// relationspace
func TestPolicy_SetUserRelationWritesOneRecordPerSubject(t *testing.T) // set twice with different access → one record, second value
func TestPolicy_SetSpaceRelationKeyedBySubjectAndSubjectAccess(t *testing.T)
func TestPolicy_DeleteRelationNotFound(t *testing.T)
func TestConfig_CheckMapsActions(t *testing.T)   // fake AccessChecker records the access asked for each Action
// pearserver
func TestSetUserRelation_ManagerCannotGrantOwner(t *testing.T)
func TestDeleteRelation_ManagerCannotRemoveOwner(t *testing.T)          // A10
func TestSetUserRelation_TakesEffectAfterSync(t *testing.T)            // denied before Sync, allowed after
func TestRevoke_TakesEffectAfterSync(t *testing.T)
func TestManager_UpdateSpaceAllowedForManager(t *testing.T)            // the spec's stated behaviour change
// memberspace manager
func TestManager_PutMemberWritesNoRelationRecord(t *testing.T)
func TestManager_IsMemberReadsMemberList(t *testing.T)
// cmd/pear/migrations
func TestCompleteMemberLists(t *testing.T)
// a memberspace whose member list lacks a DID that the old store holds as can_read → row added with Read only;
// can_write → Read and Write; existing rows untouched; no old store → no-op.
```

  `complete_member_lists` reads the old OpenFGA store (name `habitat`) with a raw `server.Read` loop over `fgastore.FGA.Server()`; it does not use the deleted `perms` or `fgastore` helpers.

- [ ] **Step 2: Run** `go test ./internal/...`. Expected: FAIL to compile, then FAIL.
- [ ] **Step 3: Implement** the mappings above; switch every `CheckUserHasSpaceRole` consumer to `*access.Queries`; delete `perms` and the dead `fgastore` code.
- [ ] **Step 4: Fix existing tests** by inserting `Sync` after grants and revokes. Do not change what they assert.
- [ ] **Step 5: Run** `go test ./... ` from the root and `golangci-lint run ./...`. Expected: PASS. `grep -rn "internal/perms\|SpaceRole\b\|WriteRaw\|ContextualTuple" --include=*.go .` prints nothing outside `cmd/pear/migrations`.
- [ ] **Step 6: Commit** `pear: authorize relationspace from the access index and delete perms`.

---

### Task 11: Scope vocabulary in records and lexicons

**Files:**
- Modify: `lexicons/network/habitat/relationship/*.json` (all eleven), regenerate `api/habitat/relationship_*.go` (`go run ./cmd/lexgen`, per `lexgen.json`) and the TypeScript API (`moon run api:build`; check `typescript/api/moon.yml` for the task name)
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
// userRelation records in a memberspace-policy space are deleted; those in a relationspace are kept.
func TestRewriteRelationRecords(t *testing.T)
// userRelation{relation: manager} → {access: [read, create, update, delete, manage:update]}, same rkey;
// spaceRelation{subjectRole: writer, relation: reader} → {subjectAccess: create, access: [read]},
// written at the rkey for (subject, create), old rkey deleted; a record already in the new shape is untouched;
// running it twice changes nothing.
```

- [ ] **Step 2: Run** `go test ./cmd/pear/migrations/...`. Expected: FAIL.
- [ ] **Step 3: Implement the two migrations**, in that order by timestamp, both after Task 10's `complete_member_lists`. All record writes go through `spaces.Store` from `GetPearMigrationContext`.
- [ ] **Step 4: Change the lexicons, regenerate, and update the handlers** to parse with `ParseAccess` and answer `InvalidRequest` for an unknown or duplicate value. Update handler tests to the new fields.
- [ ] **Step 5: Run** `go test ./...`. Expected: PASS. `grep -rn "Legacy\|subjectRole" --include=*.go internal` prints nothing.
- [ ] **Step 6: Commit** `relationship: relations are space scopes`.

---

### Task 12: Search as an index

**Files:**
- Modify: `internal/search/indexer.go` (rewrite), `search.go` (`Index` loses `Cursor`, `SetCursor`, `Cursors`; delete `RepoCursor`), `meilisearch.go` (delete the cursors index), `reindexer.go`, `telemetry.go`
- Modify: `internal/spacepolicy/policy.go` and every `Config` (delete `Readers` and `Audience`), `enforcer.go` (delete `Readers`)
- Modify: `cmd/pear/components.go`, `main.go`, `reindex.go`
- Tests: `internal/search/indexer_test.go`, `reindexer_test.go`

**Interfaces:**
- Consumes: Task 4 `syncer.Index`, Task 8 `Queries.Audience`, `Queries.Downstream`.
- Produces:
```go
const IndexName syncer.IndexName = "search"
type AudienceSource interface { // *access.Queries
	Audience(ctx context.Context, space habitat_syntax.SpaceURI) (access.Audience, error)
	Downstream(ctx context.Context, space habitat_syntax.SpaceURI) ([]habitat_syntax.SpaceURI, error)
}
func NewIndexer(index Index, audience AudienceSource, opts ...IndexerOption) *Indexer // implements syncer.Index
func (x *Indexer) Name() syncer.IndexName // IndexName unless WithName
func WithName(name syncer.IndexName) IndexerOption
```
- Event handling:
  - `CommitEvent` outside `habitat_syntax.ReservedCollections`: create/update → `Put` with the space's audience (loaded once per space per page); delete → `Delete`.
  - `SpaceDeletedEvent` → `DeleteSpace(space)`, then `SetSpaceAccess` for each `Downstream(space)`.
  - `PolicyEvent`, or a `CommitEvent` in a relation collection → `SetSpaceAccess` for the space and each `Downstream(space)`.
  - `search.Access` from `access.Audience`: `Public`; `Users` → `Principals.Users`; `Roles` → `CommunityRoles{Community: Group, Role}`.
  - `Resync(space)`: `SetSpaceAccess(space)`. `Park` is a no-op.
- `pear` wires `[]syncer.Index{accessIndex, searchIndexer}`; search is second.
- Reindex: `Reindexer` builds the new Meilisearch index with an `Indexer` named `search-reindex`, run by its own `syncer.Syncer` (that one index only) to `RunUntilCaughtUp`; it swaps the indexes, then `store.ResetCursor("search", <reindex cursor>)` and deletes the `search-reindex` cursor row. The serving pear replays from there; `Put` is rev-guarded.

- [ ] **Step 1: Write failing tests** (fake `Index`, fake `AudienceSource`):

```go
func TestIndexer_PutsAndDeletesDocuments(t *testing.T)
func TestIndexer_SkipsReservedCollections(t *testing.T)
func TestIndexer_PolicyEventRefreshesSpaceAndDownstream(t *testing.T) // Downstream(A) = [B, C] → SetSpaceAccess for A, B, C
func TestIndexer_RelationCommitRefreshesAccess(t *testing.T)
func TestIndexer_SpaceDeletedPurgesAndRefreshesDownstream(t *testing.T)
func TestIndexer_AccessKeepsRolesAsCommunityRoles(t *testing.T)
func TestIndexer_GroupMembershipCommitRefreshesNothing(t *testing.T)   // Review Focus 5: a membership commit → zero SetSpaceAccess calls
func TestIndexer_ApplyIsIdempotent(t *testing.T)
func TestReindexer_SwapsAndHandsCursorBack(t *testing.T)               // after Reindex: Cursor("search") == reindex cursor, no "search-reindex" row
```
  And one end-to-end test in `internal/pearserver` (Meilisearch test harness as the existing search tests use): member of a group reads a doc space through a space relation, finds its record; remove their membership, `Sync`; the search returns nothing.

- [ ] **Step 2: Run** `go test ./internal/search/...`. Expected: FAIL.
- [ ] **Step 3: Rewrite `Indexer`.** Delete the job queue, sweep, `Notify*`, `CaughtUp`, `RepoSource`, `AccessSource`, `DependentSpaces`, `ReaderSource`, `NewAccessSource`. Keep `document()`, blob text extraction and telemetry spans, fed from `CommitEvent` (`Value`, `Cid`, `Rev`, `Operation`).
- [ ] **Step 4: Drop the old cursors.** They lived in a Meilisearch index, not SQL: `OpenMeilisearch` deletes that index if it exists. The `search` cursor row starts at 0, so the first run replays the log; `Put` is rev-guarded, so documents already indexed are rewritten in place.
- [ ] **Step 5: Delete `Readers`/`Audience`** from `spacepolicy` now that nothing calls them.
- [ ] **Step 6: Run** `go test ./...`. Expected: PASS.
- [ ] **Step 7: Commit** `search: index from the event log behind the access index`.

---

### Task 13: TypeScript callers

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
// Polls checkUserRelation until `access` is held or 5s pass; resolves false on timeout.
export function awaitAccess(client, args: { subject: string; space: string; access: Access }): Effect<boolean, ...>;
```
- Replacements: `"reader"` → `READ` / `holds.read`; `"writer"` → `WRITE` / `holds.write`; `"manager"` → `MANAGE` / `holds.manage`; `"owner"` → `holds.own`. The docs index stores a record's `access` list; `relation === "writer"` tests become `access.includes("create")`. If `schema.ts` stores `relation` as a column, add a D1 migration that rewrites stored values with the same mapping.

- [ ] **Step 1: Update the tests** to the new fields and values; add `awaitAccess resolves true once granted` and `awaitAccess resolves false after 5s` (fake timers).
- [ ] **Step 2: Run** `pnpm --filter app test`. Expected: FAIL.
- [ ] **Step 3: Implement.** After `createDoc` grants its creator (`docs.ts`, the `setUserRelation` calls near lines 182 and 210), call `awaitAccess` before returning, so the creator's first write is not refused.
- [ ] **Step 4: Run** `pnpm --filter app test` and `pnpm --filter app typecheck`. Expected: PASS. `grep -rn '"reader"\|"writer"\|"manager"\|subjectRole' typescript/apps/app/src` prints nothing.
- [ ] **Step 5: Commit** `app: relations are space scopes`.

---

### Task 14: Remove the old store and verify end to end

**Files:**
- Create: Go migration `<ts>_delete_legacy_fga_store.go` + test
- Modify: `e2e/tests/*.spec.ts` where a grant is followed by a read (poll with the harness's existing retry helper)
- Modify: `internal/access/doc.go` (package doc: what is and is not modelled), `external/README.md` is untouched

- [ ] **Step 1: Write failing test** `TestDeleteLegacyFGAStore`: a datastore holding stores `habitat` and `habitat-access` → only `habitat-access` remains; running it again is a no-op.
- [ ] **Step 2: Implement** the migration. It must sort after Task 10's `complete_member_lists`.
- [ ] **Step 3: Write `internal/access/doc.go`**: the model's relations, that `allowedApps` and managedspace are not modelled, that enforcement of every policy but relationspace stays in `Config.Check`, and how to rebuild (delete the `habitat-access` store and the `access` cursor row, run `pear migrate`).
- [ ] **Step 4: Run everything.** `go test ./... -race`, `golangci-lint run ./...`, `moon run pear:migration-check`, `pnpm --filter app test`, then the e2e suite (`moon run e2e:test`; see `e2e/moon.yml`). Expected: PASS.
- [ ] **Step 5: Manual check** with `moon run pear:dev`: create a doc, share it with a second user as viewer, confirm they can open it and find it in search; unshare, confirm both stop within a few seconds; `GET /xrpc/network.habitat.relationship.listRelatedSpaces?did=<user>&access=read` lists a memberspace, a group space and a relationspace.
- [ ] **Step 6: Commit** `pear: drop the legacy OpenFGA store`.

---

## Spec coverage

| Spec section | Task |
| --- | --- |
| 1 Event log, single wake | 1, 2 |
| 2 Syncer, failures, parking | 3, 4 |
| 3 Relations as scopes | 5, 10, 11, 13 |
| 4 What each policy grants | 5 |
| 5 OpenFGA model | 6 |
| 6 Access index, queries, removals | 7, 8, 10 |
| 7 Search as an index | 12 |
| 8 Async consequences | 9 (`Sync`), 10, 13 (`awaitAccess`) |
| Migrations 1–7 | 2, 3, 9 (cutover), 10, 11, 12, 14 |
