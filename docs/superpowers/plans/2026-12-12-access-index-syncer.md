# Access Tables and Search Jobs Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace OpenFGA with grant tables in pear's database that are written in the same transaction as the change that causes them, cover every known space policy in the vocabulary of space scopes, and feed search from River jobs inserted in the transaction of the change.

**Architecture:** `internal/access` holds three tables, a `Projector` that runs inside write transactions as a listener, and `Queries` that answer checks and lists with one SQL statement each. `internal/spaceevents` is a typed dispatcher: the stores and the projector emit events inside their transactions. Synchronous listeners (the access projector only) run in that transaction; for asynchronous listeners the emitter inserts one River dispatch job, whose worker runs them after commit. `spaces.EventLog` is one such listener: it runs the sequencer and announces the new head with Postgres `NOTIFY`, so streams on every instance wake without polling. The event log's contents do not change. Search is three River job kinds (`IndexRepo`, `RefreshAccess`, `PurgeSpace`) queued by asynchronous listeners, with workers that converge when they run concurrently. Relation records are written by `relationspace` alone. `internal/perms`, `internal/fgastore` and OpenFGA are deleted.

**Tech Stack:** Go 1.26, gorm (Postgres and SQLite), goose + Atlas migrations, River v0.51 (`internal/jobs`), Meilisearch, testify. TypeScript app (`typescript/apps/app`) for the relationship callers.

**Spec:** `docs/superpowers/specs/2026-12-09-access-index-syncer-design.md`. Read it before any task. Background: `docs/reviews/2026-12-01-spaces-groups-app-review.md` sections 4.2, 5.1, 6.5, 7.2.

## Global Constraints

- House style is `.claude/rules/go-conventions.md`: typed IDs, no values in `context`, handle or return an error (not both), almost no type assertions, constructors take interfaces, discriminated unions use an interface with an unexported method.
- New Go APIs are written test-first with the `go-tdd` skill.
- Only `access.Projector` writes `space_grants`, `space_write_blocks` and `role_assignees`, and only inside the caller's transaction.
- `Access` values, exactly: `read`, `create`, `update`, `delete`, `manage:update`, `manage:delete`. The authority's row uses `*`.
- Every `access.Queries` method is one SQL statement that passes on SQLite and Postgres. Recursive ones use `WITH RECURSIVE … UNION` and stop at depth 25.
- The subscribe stream and `getSnapshot` output must not change.
- `Topic.Emit` is always called inside the transaction of the change. A synchronous listener (`Topic.Sync`) works through the `tx` it is given; the access projector is the only one. An asynchronous listener (`Topic.Async`) only wakes something or inserts a job of its own with `jobs.Queue.Insert`, is idempotent, and does not depend on event order. Listeners are registered in `cmd/pear` before pear serves, never later.
- Topic names and event JSON fields are stored in job rows: add fields, never rename.
- No timers for sequencing or streams.
- No `river.UniqueOpts` on any job: River requires a running job to count as a duplicate, which would drop a write that lands mid-run.
- Search workers may run concurrently and out of order. Each one re-reads its source after its last write and repeats if it moved (spec section 5).
- Schema changes: edit the GORM model, then `moon run pear:migration-diff -- <name>` (both dialects). Data changes: `moon run pear:migration-create -- <name> go`; a Go migration must not change schema. See `cmd/pear/migrations/README.md`.
- Go tests: `go test ./internal/<pkg>/...` from the repo root. Tests that must run on Postgres follow the existing dual-dialect helpers in `cmd/pear/testutil`. Lint: `golangci-lint run ./internal/<pkg>/`.
- Commit after each task. Commit messages follow the repo's `area: sentence` form (`git log --oneline`).
- `typescript/apps/app` is mid-refactor (`docs/superpowers/plans/2026-12-03-app-server-refactor.md`). Task 10 touches four of its server files; rebase onto `main` first and keep the edits to the relation values only.

## Review Focus

1. **A revoke followed at once by a request.** A relation is deleted and the same user reads or writes on the next call. Expected: denied. Pinned in Task 8 (`TestRevoke_DeniedOnNextCheck`).
2. **A write that rolls back.** A relation record write fails after the projector ran. Expected: no grant rows, no dispatch job, and so no search job. Pinned in Task 5 (`TestProjector_RollbackLeavesNothing`).
3. **A relation record in a repo that is not the authority's.** Expected: it grants nothing. Pinned in Task 5.
4. **Space deleted and recreated at the same URI while search is behind.** Expected: the old grants are gone at once, and whichever order the purge and the new space's index jobs run in, search ends with the new space's documents only. Pinned in Tasks 5 and 7.
5. **A write inside a caller-owned transaction.** A space is created through `spacepolicy.Lifecycle`, which owns the transaction. Expected: no asynchronous listener runs, and the sequencer does not look, until that transaction commits. Pinned in Tasks 2 and 3.
6. **Two search workers interleaved.** One worker puts a record's old version after another deleted it; an audience changes between a worker's read and its write. Expected: the index ends at current state. Pinned in Task 7.
7. **Two spaces that grant to each other, or a chain deeper than 25.** Expected: checks and lists return, with no error and no runaway query. Pinned in Task 6.

---

## File Structure

| Path                                                  | Responsibility                                           |
| ----------------------------------------------------- | -------------------------------------------------------- |
| `internal/spaces/eventlog.go` (new)                   | `EventLog`: wake, wait, shared sequencing                |
| `internal/spaceevents/` (new)                         | event types and the `Dispatcher`                         |
| `internal/syntax/relationship.go`                     | `Access` replaces `SpaceRole`                            |
| `internal/spacepolicy/grant.go` (new)                 | `Grant`, `Subject`                                       |
| `internal/spacepolicy/relationspace/records.go` (new) | parse and write relation records                         |
| `internal/access/models.go`, `projector.go` (new)     | tables and `access.Projector`                            |
| `internal/access/queries.go` (new)                    | `access.Queries`                                         |
| `internal/perms/`, `internal/fgastore/`               | deleted                                                  |
| `internal/search/indexer.go`                          | worker logic: `IndexRepo`, `RefreshAccess`, `PurgeSpace` |
| `internal/search/jobs.go` (new)                       | job args, `Queue`, River workers                         |

---

### Task 1: One wake on the spaces store (done, PR #1842)

**Files:**

- Create: `internal/spaces/eventlog.go`, `internal/spaces/eventlog_test.go`
- Modify: `internal/spaces/store.go` (`NewStore`), `internal/spaces/writes.go`, `writers.go`, `spaces.go`, `remote.go` (call `Wake` after commit)
- Modify: `internal/spacestream/stream.go`, `snapshot.go` (use `EventLog`); delete `internal/spacestream/broadcaster.go`, `sequencer.go` and their tests
- Modify: `internal/remotesync/remotesync.go` (`New` loses its `notifier` argument), `cmd/pear/components.go`, `internal/pearapp/pearapp.go`, `internal/spaces/testutil/store.go`

**Interfaces:**

- Produces:

```go
// EventLog is what readers of the event log share in one process: a wake
// after each commit, and one sequencing run for everyone who asks at once.
type EventLog struct{ /* unexported */ }
func NewEventLog(source EventSequencer) *EventLog              // EventSequencer: SequenceEvents(ctx); the store builds its own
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

- [x] **Step 1: Move the tests.** Port `spacestream/sequencer_test.go` and `broadcaster_test.go` to `spaces/eventlog_test.go` against `EventLog`. Add:

```go
func TestStore_WakesAfterWrite(t *testing.T)        // take Events().Wait(), PutRecord, channel is closed
func TestStore_WakesAfterDeleteSpace(t *testing.T)
func TestStore_WakesAfterApplyRemoteSync(t *testing.T)
```

- [x] **Step 2: Run** `go test ./internal/spaces/ -run 'EventLog|Wakes'`. Expected: FAIL, `EventLog` undefined.
- [x] **Step 3: Implement `EventLog`** from the two deleted files (same algorithm; `Sequence` calls the root store's `SequenceEvents`). The store calls `s.events.Wake()` wherever it calls `s.notifier.Notify*` today, and after `ApplyRemoteSync`'s transaction. Inside a caller's own transaction the store's wake comes before the commit, as the broadcaster's did; the streams' poll interval covers it. Waking after those commits is not done here.
- [x] **Step 4: Rewire.** `spacestream.Server` holds `*spaces.EventLog` in place of `broadcaster` and `sequencer`. `spaces.Notifiers` stays until Task 2 replaces the notifier with the dispatcher. Remove `spaceEvents` from `pearapp.New`.
- [x] **Step 5: Run** `go test ./internal/spaces/... ./internal/spacestream/... ./internal/remotesync/... ./internal/pearserver/... ./cmd/pear/...`. Expected: PASS.
- [x] **Step 6: Commit** `spaces: one event-log wake shared by streams`.

---

### Task 2: Event dispatcher (done)

As built, where it differs from the text below: `RemoteWriteReported` carries `Advanced` (false for a stale or imported report, which webhooks skip and the fetch queue doesn't); a failed asynchronous listener is retried alone from a job naming it (`DispatchArgs.Listener`) instead of the whole dispatch job being retried; the `Deliverer` inserts its delivery jobs directly and returns errors; test recorders in `spaces/testutil` are synchronous listeners added with `WithListener`; queue-backed tests use `internal/jobs/jobstest`.

Separable from the access work: it changes how the store tells others about a change. One behaviour changes on purpose: webhook, repo-update and remote-sync work is now queued durably and strictly after the outermost commit.

**Files:**

- Create: `internal/spaceevents/events.go`, `dispatcher.go`, `dispatcher_test.go`
- Modify: `internal/spaces/store.go` (`NewStore`; delete `Notifier`, `Notifiers`), `repo_update.go` (delete `RepoUpdateQueue`, `RemoteSyncQueue` and their no-op types), `writes.go`, `writers.go`, `spaces.go`, `policy.go`, `remote.go`, `testutil/store.go`
- Modify: `internal/notify` (the `Deliverer` and `testutil.TestNotifier` become listeners), `internal/repoupdate/sender.go`, `internal/remotesync/remotesync.go` (their `Queue` types become listeners), `internal/search/indexer.go` (the three `Notify*` methods become listener functions; nothing else changes until Task 7)
- Modify: `cmd/pear/components.go`, `internal/pearserver/testutil/server.go`, every other `spaces.NewStore` caller

**Interfaces:**

- Produces:

```go
package spaceevents

type RecordRef struct{ Collection syntax.NSID; Rkey syntax.RecordKey }

type SpaceCreated struct{ Space habitat_syntax.SpaceURI }
type PolicyChanged struct{ Space habitat_syntax.SpaceURI }
type SpaceDeleted struct{ Space habitat_syntax.SpaceURI }
type RecordsWritten struct {
	Space                  habitat_syntax.SpaceURI
	Repo                   syntax.DID
	Rev                    syntax.TID
	Hash                   []byte
	SpaceRev, PrevSpaceRev syntax.TID
	AuthorityElsewhere     bool        // the space's authority is hosted on another server
	Records                []RecordRef `json:"-"` // synchronous listeners only
}
type RemoteWriteReported struct {
	Space                  habitat_syntax.SpaceURI
	Repo                   syntax.DID
	Rev                    syntax.TID
	Hash                   []byte
	SpaceRev, PrevSpaceRev syntax.TID
}
type RemoteRecordsSynced struct{ Space habitat_syntax.SpaceURI; Repo syntax.DID; Rev syntax.TID }
type WriterRemoved struct{ Space habitat_syntax.SpaceURI; Repo syntax.DID; SpaceRev, PrevSpaceRev syntax.TID }
type AccessChanged struct{ Space habitat_syntax.SpaceURI } // emitted from Task 5 on

type Topic[E any] struct{ /* unexported: name, listeners, the dispatcher's queue */ }
func (t *Topic[E]) Sync(l func(ctx context.Context, tx *gorm.DB, e E) error)
// name is stored in the job that retries l alone when it fails: never rename it.
func (t *Topic[E]) Async(name string, l func(ctx context.Context, e E) error)
// Emit runs the sync listeners in order (first error stops and is returned), then inserts one
// dispatch job in tx if the topic has async listeners.
func (t *Topic[E]) Emit(ctx context.Context, tx *gorm.DB, e E) error

type Dispatcher struct {
	SpaceCreated        Topic[SpaceCreated]
	PolicyChanged       Topic[PolicyChanged]
	SpaceDeleted        Topic[SpaceDeleted]
	RecordsWritten      Topic[RecordsWritten]
	RemoteWriteReported Topic[RemoteWriteReported]
	RemoteRecordsSynced Topic[RemoteRecordsSynced]
	WriterRemoved       Topic[WriterRemoved]
	AccessChanged       Topic[AccessChanged]
}
// New registers the dispatch worker on queue. A nil queue is for tests of code that
// registers no async listener: Emit with an async listener and no queue is an error.
func New(queue *jobs.Queue) *Dispatcher

// The dispatch job. Topic is the topic's fixed name ("records_written", ...).
type DispatchArgs struct{ Topic string; Event json.RawMessage } // Kind "space_event"

// internal/spaces
func NewStore(db *gorm.DB, local LocalIdentities, events *spaceevents.Dispatcher) *Store // nil = spaceevents.New(nil)

// listeners, each registering itself on the topics it needs
func (d *notify.Deliverer) Listen(events *spaceevents.Dispatcher)
func (q *repoupdate.Queue) Listen(events *spaceevents.Dispatcher)
func (q *remotesync.Queue) Listen(events *spaceevents.Dispatcher) // the type that holds QueueRemoteSync today
func (x *search.Indexer) Listen(events *spaceevents.Dispatcher)   // until Task 7
```

- The worker looks the topic up by name and calls a decode-and-run closure the topic registered when it was built; no reflection and no type assertion. An unknown topic name fails the job (it is retried, so an instance of the next release can take it).
- Topic names and JSON field names are stored data: never rename one; add fields only.
- Where the store emits (spec section 1, first table). Every `Emit` is inside the transaction of the change:

| Today                                                                                                            | Becomes                                                                                                                                                                           |
| ---------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `repoUpdates.QueueRepoUpdate` in `applyWrites` (space hosted elsewhere) and `notifier.NotifyWrite` after it      | one `RecordsWritten.Emit` for every local write, with `AuthorityElsewhere` set. `repoupdate.Queue` acts only when it is true; the deliverer and the indexer only when it is false |
| `remoteSyncs.QueueRemoteSync` (two sites in `writers.go`) and `notifier.NotifyWrite` after `RegisterRemoteWrite` | `RemoteWriteReported.Emit`                                                                                                                                                        |
| `notifier.NotifyWriterRemoved`                                                                                   | `WriterRemoved.Emit`, in the removal's transaction                                                                                                                                |
| `notifier.NotifySpaceDeleted`                                                                                    | `SpaceDeleted.Emit`, in the delete transaction                                                                                                                                    |
| (nothing)                                                                                                        | `SpaceCreated.Emit` in `CreateSpace`; `PolicyChanged.Emit` in `saveSpacePolicy`; `RemoteRecordsSynced.Emit` in `ApplyRemoteSync`. No listeners until Tasks 3, 5 and 7             |

- All four consumers register **async** listeners. Each does what its old method did, which is already "insert a job": `repoupdate.Queue` and the remote-sync queue insert their job with `jobs.Queue.Insert` (no longer `InsertTx`); the deliverer's `notifyWebhooks` already uses `Insert`.
- The store keeps its direct `EventLog.Wake()` calls from Task 1 until Task 3 replaces them.
- A `WithTx` copy of the store shares the dispatcher.

- [x] **Step 1: Write failing dispatcher tests** (real `jobs.Queue` on SQLite, as `internal/remotesync` tests build one):

```go
func TestTopic_SyncRunsInOrder(t *testing.T)
func TestTopic_SyncErrorStopsAndIsReturned(t *testing.T)   // second of three fails → third not called, no dispatch job inserted
func TestTopic_AsyncRunsAfterCommitOnly(t *testing.T)      // Emit inside an open tx, run the queue: listener not called; commit: called once with the event
func TestTopic_RollbackLeavesNoJob(t *testing.T)
func TestTopic_AsyncWaitsForOuterCommit(t *testing.T)      // Emit inside a nested gorm Transaction of a caller's tx → not called until the caller commits
func TestTopic_NoAsyncListenersInsertsNoJob(t *testing.T)
func TestTopic_AsyncErrorRetriesAllListeners(t *testing.T) // two listeners, second fails once → first called twice, second twice, job completes
func TestTopic_RecordsNotSerialised(t *testing.T)          // RecordsWritten: sync listener sees Records; async listener sees none; other fields equal
func TestDispatch_UnknownTopicFails(t *testing.T)
```

- [x] **Step 2: Run** `go test ./internal/spaceevents/`. Expected: FAIL, package does not exist.
- [x] **Step 3: Implement** the package. No locking on the listener slices (registration happens before pear serves).
- [x] **Step 4: Write failing store tests** in `internal/spaces` with sync listeners that record:

```go
func TestStore_EmitsRecordsWritten(t *testing.T)            // PutRecord → one event with Records = [{collection, rkey}], Rev = head
func TestStore_SyncListenerErrorFailsTheWrite(t *testing.T) // listener returns an error → PutRecord fails, record absent
func TestStore_EmitsSpaceLifecycle(t *testing.T)            // CreateSpace → SpaceCreated; SetSpacePolicy → PolicyChanged; DeleteSpace → SpaceDeleted
func TestStore_EmitsRemoteEvents(t *testing.T)              // RegisterRemoteWrite → RemoteWriteReported; ApplyRemoteSync → RemoteRecordsSynced
func TestStore_EmitsWriterRemoved(t *testing.T)
func TestStore_NoEventForAnEmptyWrite(t *testing.T)         // deleting a missing record emits nothing, as it notifies nothing today
```

- [x] **Step 5: Run** `go test ./internal/spaces/`. Expected: FAIL.
- [x] **Step 6: Emit from the store** per the table, and delete `Notifier`, `Notifiers`, `RepoUpdateQueue`, `RemoteSyncQueue`.
- [x] **Step 7: Move the consumers.** Add the four `Listen` methods. `components.go` creates the job queue, then the dispatcher, passes it to `spaces.NewStore`, and calls each `Listen` before the server starts. Test helpers (`TestNotifier`, `RepoUpdateLog`, the spaces test store's options) register listeners in place of implementing the interfaces; tests that assert on them run the queue first (add `jobs`' test helper `Drain(t, q)` if none exists: work until no job is available, running, retryable or scheduled).
- [x] **Step 8: Run** `go test ./...` in both modules. Expected: PASS. Existing webhook, repo-update, remote-sync and search assertions keep their values; the only edits to those tests are a `Drain` before asserting. `grep -rn "spaces.Notifier\|RepoUpdateQueue\|RemoteSyncQueue" --include=*.go .` prints nothing.
- [x] **Step 9: Commit** `spaces: dispatch typed events to listeners`.

---

### Task 3: The sequencer as a listener, and waking streams across instances (done)

As built, where it differs from the text below: the listen pool reaches River through `jobs.WithListenPool` and comes from `db.ListenPool`; pear always listens on `--db`, which must not go through a transaction-mode pooler; the log listens on `RecordsWritten`, `RemoteRecordsSynced` and `SpaceDeleted`; `Sequence` wakes local readers itself when the head moves and `Wake` stays exported; `Store.SequencePending` reports events left locked and the log's listener fails on that so it is retried.

**Files:**

- Modify: `internal/jobs/jobs.go` (`newDriver`), `internal/db/db.go` (a `pgx` pool for `LISTEN`)
- Modify: `internal/spaces/eventlog.go`, `events.go` (`SequenceEvents`), `store.go`, `writes.go`, `writers.go`, `spaces.go`, `remote.go` (remove the direct `Wake` calls)
- Modify: `internal/spacestream/stream.go` (no `Sequence` in the loop, no poll timer; delete `WithPollInterval`, `DefaultPollInterval`), `cmd/pear/components.go`, `main.go`
- Tests: `internal/jobs/jobs_test.go`, `internal/spaces/eventlog_test.go`, `eventlog_pg_test.go`, `internal/spacestream/stream_test.go`

**Interfaces:**

- Consumes: Task 2 `spaceevents`.
- Produces:

```go
// internal/db
// ListenPool returns a small pgx pool on gdb's database for LISTEN connections; nil on SQLite.
func ListenPool(ctx context.Context, dsn string) (*pgxpool.Pool, error)

// internal/jobs
func New(gdb *gorm.DB, listen *pgxpool.Pool, opts ...Option) (*Queue, error) // Postgres: riverdatabasesql.NewWithPgxListener; nil pool = poll only, as today

// internal/spaces
const eventsChannel = "space_events"
// Listen registers the log as an async listener of RecordsWritten, RemoteWriteReported,
// RemoteRecordsSynced, WriterRemoved and SpaceDeleted: each runs Sequence.
func (l *EventLog) Listen(events *spaceevents.Dispatcher)
// Run holds a LISTEN on eventsChannel and wakes waiters on each notification, and once after
// every reconnect. With a nil pool (SQLite) it only waits for ctx.
func (l *EventLog) Run(ctx context.Context, listen *pgxpool.Pool) error
// Wake stays, unexported use only: Sequence calls it on SQLite when it numbered an event.
```

- `SequenceEvents` on Postgres runs `SELECT pg_notify('space_events', <head>)` inside its transaction when it numbered at least one event. On SQLite the `EventLog` wakes its waiters itself after such a run.
- The stream loop becomes: take `Wait()`, scan the log to its end, wait for the wake or ctx. It calls `Sequence` once when it starts (for the head a new subscriber begins at) and never again. `Snapshot` keeps its `Sequence` call.
- `main.go` runs `EventLog.Run` in the errgroup.

- [x] **Step 1: Write failing tests.**

```go
// internal/jobs (Postgres)
func TestQueuePostgres_TxInsertStartsWithoutPoll(t *testing.T) // poll interval 1h, InsertTx + commit → worked within 2s
// internal/spaces
func TestEventLog_ListenerSequencesAfterCommit(t *testing.T)   // PutRecord, drain jobs → the event has a seq and Wait() was closed
func TestEventLog_CallerOwnedTransaction(t *testing.T)         // PutRecord through store.WithTx(tx): no seq before the caller commits; after commit and drain, numbered
func TestEventLog_NoWakeWhenNothingNumbered(t *testing.T)
// internal/spaces (Postgres)
func TestEventLogPostgres_WakesAnotherInstance(t *testing.T)   // two stores, two EventLogs, one database: a write through A closes B's Wait()
func TestEventLogPostgres_WakesAfterReconnect(t *testing.T)    // close B's listen connection → B's waiters are woken once it reconnects
// internal/spacestream
func TestStream_DeliversWithoutPolling(t *testing.T)           // no timer in the server: an event sequenced after the stream is at the head is delivered on wake
func TestStream_DoesNotSequenceInLoop(t *testing.T)            // fake log counts Sequence calls: 1 for a stream that then receives 3 wakes
```

- [x] **Step 2: Run** those packages. Expected: FAIL.
- [x] **Step 3: River's listener.** `ListenPool`, `jobs.New`, and `components.go` passing the pool. Confirm `riverdatabasesql.NewWithPgxListener`'s signature in v0.51.2 before writing.
- [x] **Step 4: `EventLog`** `Listen` and `Run`; `pg_notify` in `SequenceEvents`; remove the store's direct `Wake` calls and the Task 1 tests that pinned them (`TestStoreWakesAfter*` become the listener tests above).
- [x] **Step 5: Streams** drop the poll timer and the in-loop `Sequence`. Update the synctest stream tests: `notify` now sequences through the `EventLog` and wakes.
- [x] **Step 6: Run** `go test ./... -race` in both modules. Expected: PASS. The Postgres tests need Docker; run them in CI if not available locally.
- [x] **Step 7: Commit** `spaces: sequence on events and wake streams on every instance`.

---

### Task 4: `Access`, `Grant`, and what each policy grants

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
// Config gains (Readers stays until Task 7):
Grants(ctx context.Context, space habitat_syntax.SpaceURI) ([]Grant, error)
// memberspace only (for space_write_blocks):
func (c Config) WriteBlocked(ctx context.Context, space habitat_syntax.SpaceURI) ([]syntax.DID, error)

// internal/spacepolicy/relationspace
func ParseRelation(collection syntax.NSID, value map[string]any) (spacepolicy.Grant, bool) // false: not a valid relation
func LegacyRoleGrants(role string) ([]habitat_syntax.Access, bool) // reader/writer/manager/owner per spec section 2
func LegacyRoleCheck(role string) (habitat_syntax.Access, bool)    // reader→read, writer→create, manager→manage:update, owner→manage:delete
func New(roles RoleChecker, records *spaces.Store) Policy
```

- `ParseRelation` accepts the new shape (`access: [...]`, `subjectAccess`) and, until Task 9 removes it, the old one (`relation`, `subjectRole`) through the two `Legacy*` functions.
- relationspace's `Grants` lists both relation collections in the **authority's** repo of the space only.

- [ ] **Step 1: Write failing tests.** Table tests, one per policy, named `TestConfig_Grants`:

| Policy        | Input                                                                                                    | Expected `Grants`                                                              |
| ------------- | -------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------ |
| personalspace | any                                                                                                      | none                                                                           |
| managedspace  | any                                                                                                      | none                                                                           |
| memberspace   | members a(read), b(read,write), c(listed, neither)                                                       | `User a:[read]`, `User b:[read,create,update,delete]`                          |
| memberspace   | `publicRead`                                                                                             | adds `Public:[read]`                                                           |
| memberspace   | `publicWrite`, member d(write false)                                                                     | adds `Public:[create,update,delete]`; `WriteBlocked` = [d]                     |
| atgrp         | grants `{role: member, read}`, `{role: admin, read, write}`                                              | `Role(group, member):[read]`, `Role(group, admin):[read,create,update,delete]` |
| atgrp         | `publicRead`                                                                                             | adds `Public:[read]`                                                           |
| relationspace | records: userRelation(alice, access [read]), spaceRelation(space T, subjectAccess read, access [create]) | `User alice:[read]`, `Space(T, read):[create]`                                 |
| relationspace | a userRelation in a non-authority repo                                                                   | none                                                                           |

Also `TestConfig_GrantsReadsThroughTx` for memberspace and relationspace (a member or record written in an open transaction is returned by `registry.WithTx(tx)` and not by the plain registry), and in `records_test.go`: `TestParseRelation_LegacyRoles` (each of the four roles for both collections maps per the spec's two tables), `TestParseRelation_Malformed` (missing subject, bad DID, unknown access, empty access, wrong collection → `false`), `TestParseAccess`.

- [ ] **Step 2: Run** `go test ./internal/syntax/ ./internal/spacepolicy/...`. Expected: FAIL.
- [ ] **Step 3: Implement.** atgrp's `RoleSubject.Group` is `space.SpaceAuthority()`.
- [ ] **Step 4: Run** the same tests. Expected: PASS.
- [ ] **Step 5: Commit** `spacepolicy: state each policy's grants in scope terms`.

---

### Task 5: Access tables and the projector

**Files:**

- Create: `internal/access/models.go`, `projector.go`, `projector_test.go`
- Modify: `internal/spacepolicy/memberspace/store.go`
- Modify: `cmd/pear/components.go`, `internal/pearapp/pearapp.go`, `cmd/pear/migrations/models.go`, `migrations.go` (`PearMigrationContext.Access`), `cmd/pear/tasks.go`
- Create: generated SQL migration `access_tables`; Go migration `<ts>_backfill_space_grants.go` + test

**Interfaces:**

- Consumes: Task 4 `Registry.WithTx`, `Grants`, `WriteBlocked`.
- Produces:

```go
// internal/spacepolicy/memberspace
func NewStore(db *gorm.DB, events *spaceevents.Dispatcher) *Store // emits PolicyChanged in the transaction of PutMember, an inserting AddMemberIfMissing, and DeleteMember

// internal/access
func Models() []any // space_grants, space_write_blocks, role_assignees; columns and indexes per spec section 4
type GroupRoles interface { // tx-bound: built from atgrp.Store.WithTx(tx)
	MemberRoles(ctx context.Context, group, member syntax.DID) ([]atgrp_policy.RoleID, error)
	Members(ctx context.Context, group syntax.DID) ([]syntax.DID, error)
}
func NewProjector(spaces *spaces.Store, registry *spacepolicy.Registry,
	groups func(tx *gorm.DB) GroupRoles, events *spaceevents.Dispatcher) *Projector
// Listen registers the projector's synchronous listeners on SpaceCreated,
// PolicyChanged, SpaceDeleted and RecordsWritten.
func (p *Projector) Listen(events *spaceevents.Dispatcher)
func (p *Projector) ProjectAll(ctx context.Context, tx *gorm.DB) error
```

- Consumes: Task 2 `spaceevents`. The projector filters `RecordsWritten` itself: it acts only when `Repo == Space.SpaceAuthority()` and a record's collection is `UserRelationCollection`, `SpaceRelationCollection`, `atgrp.MembershipCollection` or `atgrp.RoleCollection`.
- The memberspace store's member writes must run in a transaction so the projection is atomic with them; wrap them in one where the store's handle is not already a transaction.
- Row rules: spec section 4. The authority row is `(space, "*", user, authority)`. `Public` with read → one `public` row with access `read`; with writes → three `public` rows. `AccessChanged.Emit` is called (in the same transaction) only when the diff for the space is non-empty, and on `SpaceDeleted`. A change to `role_assignees` alone emits nothing.
- A policy that fails to parse (`ErrInvalidPolicy`, `ErrUnsupportedPolicy`) projects the authority row only.

- [ ] **Step 1: Write failing tests** (real spaces store on both dialects, real registry):

```go
func TestProjector_AuthorityRowOnCreate(t *testing.T)
func TestProjector_PolicySaveReprojects(t *testing.T)            // memberspace publicRead off → on adds the public row and emits AccessChanged once
func TestProjector_NoChangeEmitsNothing(t *testing.T)            // saving the same policy twice → one AccessChanged
func TestProjector_RoleAssigneeChangeEmitsNothing(t *testing.T)
func TestProjector_MemberListChange(t *testing.T)                // PutMember → rows; DeleteMember → gone; write false under publicWrite → write block
func TestProjector_RelationRecordGrantsAndRevokes(t *testing.T)  // put userRelation → row in the same tx; delete → gone
func TestProjector_IgnoresNonAuthorityRelationRecords(t *testing.T)
func TestProjector_MembershipAndRoleRecords(t *testing.T)        // roles [a] → [b] moves the assignee row; deleting role b's record removes it for every member
func TestProjector_DeleteSpaceKeepsDownstreamRows(t *testing.T)  // B grants to A#read; delete A → A's rows gone, B's row naming A remains
func TestProjector_DeleteThenRecreate(t *testing.T)              // old grants gone at delete; new authority row at create
func TestProjector_BadDataGrantsNothing(t *testing.T)            // malformed relation record, unparseable policy → write succeeds, authority row only
func TestProjector_RollbackLeavesNothing(t *testing.T)           // PutRecord of a userRelation inside a tx that is rolled back → no grant row (nor a dispatch job for AccessChanged)
func TestProjector_ProjectAllRebuilds(t *testing.T)              // snapshot the three tables, truncate, ProjectAll → identical rows
func TestBackfillSpaceGrants(t *testing.T)                       // migration: two existing spaces → authority rows for both
```

- [ ] **Step 2: Run** `go test ./internal/access/ ./internal/spaces/ ./internal/spacepolicy/memberspace/`. Expected: FAIL.
- [ ] **Step 3: Implement** models, the memberspace store's `PolicyChanged`, and the projector with one `syncSpace(tx, space)` (desired rows from `registry.WithTx(tx)`; diff; write; emit `AccessChanged` if changed) and one `syncMember(tx, group, member)`.
- [ ] **Step 4: Schema and wiring.** `moon run pear:migration-diff -- access_tables`. In `components.go`: build the projector after the registry and `groups`, and call `projector.Listen(events)`. Add `Access *access.Projector` to `PearMigrationContext`. The backfill migration calls `ProjectAll`. Add task `pear run reproject-access` that runs `ProjectAll` in one transaction.
- [ ] **Step 5: Run** `go test ./internal/... ./cmd/pear/...` and `moon run pear:migration-check`. Expected: PASS. `perms` still answers every request; the tables fill beside it.
- [ ] **Step 6: Commit** `access: grant tables projected in the write's transaction`.

---

### Task 6: `access.Queries`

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

- Semantics: spec section 4 "Queries". Two shared recursive shapes:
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

### Task 7: Search on River jobs

**Files:**

- Create: `internal/search/jobs.go`, `jobs_test.go`
- Modify: `internal/search/indexer.go` (rewrite), `search.go` (`Index` loses `Cursors`), `meilisearch.go`, `reindexer.go`, `telemetry.go`
- Modify: `internal/spacepolicy/policy.go` and every `Config` (delete `Readers` and `Audience`), `enforcer.go` (delete `Readers`)
- Modify: `cmd/pear/components.go`, `main.go`, `reindex.go`, `internal/pearapp/pearapp.go`, `internal/pearserver/testutil/server.go`
- Tests: `internal/search/indexer_test.go`, `reindexer_test.go`

**Interfaces:**

- Consumes: Task 2 `spaceevents` (`RecordsWritten`, `RemoteRecordsSynced`, `SpaceDeleted`); Task 5 `AccessChanged`; Task 6 `Queries.Audience`, `Queries.Downstream`; `jobs.Queue.Insert`, `jobs.AddWorker`.
- Produces:

```go
// internal/search
type IndexRepoArgs struct{ Space habitat_syntax.SpaceURI; Repo syntax.DID; Rev syntax.TID } // Kind "search_index_repo"
type RefreshAccessArgs struct{ Space habitat_syntax.SpaceURI }                               // Kind "search_refresh_access"
type PurgeSpaceArgs struct{ Space habitat_syntax.SpaceURI }                                  // Kind "search_purge_space"

type Queue struct{ /* *jobs.Queue */ }
func NewQueue(q *jobs.Queue) *Queue
// Listen registers async listeners that insert the jobs with jobs.Queue.Insert: IndexRepo on
// RecordsWritten and RemoteRecordsSynced, PurgeSpace on SpaceDeleted, RefreshAccess on AccessChanged.
func (q *Queue) Listen(events *spaceevents.Dispatcher)

type RepoSource interface { // *spaces.Store
	ListRepoOps(ctx context.Context, space habitat_syntax.SpaceURI, repo syntax.DID, after spaces.OpCursor, limit int) (spaces.OpsPage, error)
	ListSpaceRepos(ctx context.Context, space habitat_syntax.SpaceURI) ([]syntax.DID, error) // add to the store if absent
	ListRepoHeads(ctx context.Context) ([]spaces.RepoHead, error)
	CheckSpaceExists(ctx context.Context, uri habitat_syntax.SpaceString) (bool, error)
}
type AudienceSource interface { // *access.Queries
	Audience(ctx context.Context, space habitat_syntax.SpaceURI) (access.Audience, error)
	Downstream(ctx context.Context, space habitat_syntax.SpaceURI) ([]habitat_syntax.SpaceURI, error)
}
func NewIndexer(index Index, source RepoSource, audience AudienceSource, opts ...IndexerOption) *Indexer
func (x *Indexer) IndexRepo(ctx context.Context, space habitat_syntax.SpaceURI, repo syntax.DID, rev syntax.TID) error // rev "" = no early return
func (x *Indexer) RefreshAccess(ctx context.Context, space habitat_syntax.SpaceURI) error
func (x *Indexer) PurgeSpace(ctx context.Context, space habitat_syntax.SpaceURI) error
func (x *Indexer) CatchUp(ctx context.Context) error // every repo from its cursor, every space's audience; the Reindexer calls it after its swap
func AddWorkers(q *jobs.Queue, x *Indexer) // one river.Worker per job kind, each calling the method above

// internal/pearserver/testutil
func (s *TestServer) WaitForSearch(t *testing.T) // Task 2's jobs Drain: returns when no job, dispatch or search, is available, running, retryable or scheduled
```

- One `IndexRepo` job per `RecordsWritten` and per `RemoteRecordsSynced`, with the event's `Rev`. That includes writes to spaces hosted elsewhere (`AuthorityElsewhere`): today the notifier skips them and the sweep indexes them later, and with the sweep gone the job is the only path.
- Worker rules (spec section 5, "Jobs may run at the same time"):
  - `IndexRepo`: return nil if the stored cursor is at or past `rev`. Page `ListRepoOps` from the stored cursor, then from its own position, until a page is **empty** (not merely short). `ErrRevTooFar` → start the repo over. Documents are written with the audience read before the first page that has documents; after the last page, read the audience again and, if it differs, set the space's audience.
  - Setting a space's audience (`setAccess`, unexported): read `Audience`, `SetSpaceAccess`, read `Audience` again; repeat while it differs, at most 3 rounds, then return an error so River retries.
  - `RefreshAccess`: `setAccess` for the space and each `Downstream(space)`.
  - `PurgeSpace`: `index.DeleteSpace(space)`. If `CheckSpaceExists`, then `IndexRepo` every `ListSpaceRepos(space)` from the beginning, ignoring stored cursors.
  - `search.Access` from `access.Audience`: `Public`; `Users` → `Principals.Users`; `Roles` → `CommunityRoles{Community: Group, Role}`.
  - Reserved collections are skipped, as today. A record that cannot become a document is skipped, not an error.
- Jobs use River's default attempts and backoff. No `UniqueOpts`.
- `pear` builds `search.NewQueue(jobQueue)` when Meilisearch is configured, calls its `Listen(events)` and `search.AddWorkers`, and no longer calls `Indexer.Listen` (deleted with the `Notify*` code). `main.go` no longer runs `SearchIndexer.Run`.
- `WaitForSearch` is the `Drain` helper from Task 2 on the server's queue; a dispatch job can insert a search job, so it waits for all kinds.

- [ ] **Step 1: Write failing tests.** Indexer tests use a fake `Index` and fake sources whose hooks let a test run code between a worker's read and its write.

```go
// internal/search
func TestQueue_ListensAndInsertsJobs(t *testing.T)        // real jobs.Queue and dispatcher: each of the four events → its job kind, with the event's space, repo and rev
func TestQueue_NothingQueuedForARolledBackChange(t *testing.T) // AccessChanged emitted in a rolled-back tx, drain → no search job
func TestIndexRepo_PutsAndDeletesDocuments(t *testing.T)
func TestIndexRepo_SkipsReservedCollections(t *testing.T)
func TestIndexRepo_ReturnsEarlyWhenCursorPastRev(t *testing.T) // no ListRepoOps call
func TestIndexRepo_ReadsUntilEmptyPage(t *testing.T)      // a short page is followed by another read
func TestIndexRepo_StalePutThenDelete(t *testing.T)
// worker A reads X@5; before A writes, X is deleted@6 and worker B runs to completion; A finishes → X absent.
func TestIndexRepo_AudienceChangedDuringWrite(t *testing.T)
// audience changes after A's read; a RefreshAccess runs; A puts with the old one → the document ends with the new audience.
func TestIndexRepo_RevTooFarStartsOver(t *testing.T)
func TestRefreshAccess_SpaceAndDownstream(t *testing.T)   // Downstream(A) = [B, C] → SetSpaceAccess for A, B, C
func TestRefreshAccess_RepeatsWhenAudienceMoves(t *testing.T)
func TestRefreshAccess_KeepsRolesAsCommunityRoles(t *testing.T)
func TestPurgeSpace_DeletesDocumentsAndCursors(t *testing.T)
func TestPurgeSpace_AfterRecreateRestoresNewDocuments(t *testing.T) // Review Focus 4: new space indexed, then the old purge runs → new documents present
func TestReindexer_CatchesUpAfterSwap(t *testing.T)       // a write and an access change made during the rebuild are in the new index after Reindex returns
```

And one end-to-end test in `internal/pearserver` (Meilisearch test harness as the existing search tests use): a group member reads a doc space through a space relation and finds its record; remove their membership; the next search returns nothing, with no `WaitForSearch` in between (roles resolve at query time). Then remove the space relation, `WaitForSearch`, and a second member finds nothing.

- [ ] **Step 2: Run** `go test ./internal/search/...`. Expected: FAIL.
- [ ] **Step 4: Rewrite `Indexer`.** Delete the in-memory queue, sweep, `Listen` and the notify functions, `Run`, `CaughtUp`, `AccessSource`, `DependentSpaces`, `ReaderSource`, `NewAccessSource`, `accessCollections` and `changesAccess`. Keep `apply`, `document()`, blob text extraction and telemetry spans.
- [ ] **Step 5: Add `jobs.go`:** args, `Queue`, the three workers, `AddWorkers`. Count discarded jobs in `telemetry.go` (`habitat.search.jobs_discarded`, attribute `kind`).
- [ ] **Step 6: Reindexer.** After the swap it calls `CatchUp` on an `Indexer` over the new index. `Index.Cursors` is deleted if nothing else uses it.
- [ ] **Step 7: Wire** `components.go` and `main.go`; delete `Readers`/`Audience` from `spacepolicy`. Existing search tests that write and then search call `WaitForSearch` between.
- [ ] **Step 8: Run** `go test ./... -race`. Expected: PASS.
- [ ] **Step 9: Commit** `search: index from River jobs committed with each change`.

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

- Consumes: Task 6 `Queries`.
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
  - `migrations.Relations` is implemented by a records-only adapter over `relationspace` (old migration `20261202230000` keeps compiling and deletes records; grant rows follow through the projector).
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

| Lexicon                                                                              | Old                                | New                                                                                                  |
| ------------------------------------------------------------------------------------ | ---------------------------------- | ---------------------------------------------------------------------------------------------------- |
| `userRelation` record, `setUserRelation` input                                       | `relation: string`                 | `access: string[]` (knownValues: the six `Access`), required, 1–6 unique items                       |
| `spaceRelation` record, `setSpaceRelation` input                                     | `subjectRole`, `relation`          | `subjectAccess: string`, `access: string[]`                                                          |
| `checkUserRelation`, `resolveRelations`, `resolveSpaces`, `listRelatedSpaces` params | `relation`                         | `access: string` (one `Access`)                                                                      |
| `checkSpaceRelation` params                                                          | `subjectRole`, `relation`          | `subjectAccess`, `access`                                                                            |
| `listRelations`                                                                      | `relation` filter and output field | `access` filter (one `Access`; matches records whose list contains it) and `access: string[]` output |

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

### Task 10: TypeScript callers

**Files:**

- Modify: `typescript/apps/app/src/server/fns/docs.ts`, `src/server/docs/comments.server.ts`, `src/server/docs/sink.ts`, `src/server/docs/docs.server.ts`, `src/db/docs.ts`, `src/db/schema.ts`
- Create: `typescript/apps/app/src/server/docs/access.ts`
- Tests: `test/comments.server.test.ts`, `test/docSink.test.ts`, `test/docAccess.test.ts`, `test/docsIndex.test.ts`

**Interfaces:**

- Produces, in `access.ts`:

```ts
export type Access =
  "read" | "create" | "update" | "delete" | "manage:update" | "manage:delete";
export const READ: Access[] = ["read"];
export const WRITE: Access[] = ["read", "create", "update", "delete"];
export const MANAGE: Access[] = [...WRITE, "manage:update"];
export const OWN: Access[] = [...MANAGE, "manage:delete"];
// The single access that distinguishes each level, for checks and subjectAccess.
export const holds = {
  read: "read",
  write: "create",
  manage: "manage:update",
  own: "manage:delete",
} as const;
```

- Replacements: `"reader"` → `READ` / `holds.read`; `"writer"` → `WRITE` / `holds.write`; `"manager"` → `MANAGE` / `holds.manage`; `"owner"` → `holds.own`. The docs index stores a record's `access` list; `relation === "writer"` tests become `access.includes("create")`. If `schema.ts` stores `relation` as a column, add a D1 migration that rewrites stored values with the same mapping.

- [ ] **Step 1: Update the tests** to the new fields and values.
- [ ] **Step 2: Run** `pnpm --filter app test`. Expected: FAIL.
- [ ] **Step 3: Implement** the replacements.
- [ ] **Step 4: Run** `pnpm --filter app test` and the app's typecheck task. Expected: PASS. `grep -rn '"reader"\|"writer"\|"manager"\|subjectRole' typescript/apps/app/src` prints nothing.
- [ ] **Step 5: Commit** `app: relations are space scopes`.

---

### Task 11: Clean up and verify end to end

**Files:**

- Modify: `cmd/pear/tasks.go` (task `drop-legacy-fga`), `internal/access/doc.go`, `cmd/pear/migrations/README.md`
- Modify: `e2e/tests/*.spec.ts` only where a permission change is followed by a **search** (poll with the harness's existing retry helper)

- [ ] **Step 1: Write failing test** `TestDropLegacyFGA`: on Postgres, a database holding OpenFGA's tables (`tuple`, `authorization_model`, `store`, `assertion`, `changelog`, `fga_goose_db_version`) → all dropped, pear's tables untouched; running it again is a no-op. On SQLite the task removes `<db>.fga.db` if present.
- [ ] **Step 2: Implement** the task. It is run by hand after the release, never by `pear migrate`.
- [ ] **Step 3: Release note** in `cmd/pear/migrations/README.md`: after this release, run `pear run reindex` once (spec, Migrations 5), then `pear run drop-legacy-fga`.
- [ ] **Step 3b: Write `internal/access/doc.go`**: the three tables, what is and is not modelled (`allowedApps`, managedspace), that enforcement of every policy but relationspace stays in `Config.Check`, and how to rebuild (`pear run reproject-access`).
- [ ] **Step 4: Run everything.** `go test ./... -race`, `golangci-lint run ./...`, `moon run pear:migration-check`, `pnpm --filter app test`, then the e2e suite (see `e2e/moon.yml`). Expected: PASS.
- [ ] **Step 5: Manual check** with `moon run pear:dev`: create a doc, share it with a second user as viewer, confirm they can open it at once and find it in search within a few seconds; unshare, confirm they are refused at once and search stops returning it; `GET /xrpc/network.habitat.relationship.listRelatedSpaces?did=<user>&access=read` lists a memberspace, a group space and a relationspace.
- [ ] **Step 6: Commit** `pear: task to drop OpenFGA's tables`.

---

## Spec coverage

| Spec section                                                                                    | Task        |
| ----------------------------------------------------------------------------------------------- | ----------- |
| 1 Events inside pear: dispatcher, dispatch job, sequencing and waking streams, River's listener | 1, 2, 3     |
| 2 Relations as scopes                                                                           | 4, 8, 9, 10 |
| 3 What each policy grants                                                                       | 4           |
| 4 Access tables, projection, queries, removals                                                  | 5, 6, 8     |
| 5 Search on River jobs                                                                          | 7           |
| Migrations 1–6                                                                                  | 5, 8, 9, 11 |
