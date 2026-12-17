# Access tables and search jobs — design

Status: draft for approval. Date: 2026-12-09, reworked 2026-12-14 (grant
tables; search on River jobs in place of a log-tailing syncer; an event
dispatcher in place of per-consumer hooks on the spaces store, with
asynchronous listeners run from a River job; 2026-12-15).

Items marked **(call)** are the designer's decisions, not something the owner
stated. Everything else under "Decided" came from the owner.

## Intent

OpenFGA is kept in step by hand today: `perms.Store` writes a relation record
and then writes tuples in the same call, in a second database that does not
share the record's transaction (review finding GR3). Only relationspace is in
OpenFGA, so "which spaces can this user access" cannot be answered for the
other policies, and group members are patched in with contextual tuples on
every check (GR6).

The owner wants access to be derived from records and policy state, to cover
every policy pear knows, and to be expressed in the space scope actions
rather than a separate owner/manager/writer/reader vocabulary. Search should
be kept in step durably, by work committed with the change that causes it,
in place of today's in-memory queue and sweep.

## Decided

- **Access lives in pear's own database, written in the same transaction as
  the change that causes it.** OpenFGA is removed. This replaces the earlier
  decision to sync OpenFGA asynchronously: no engine can join pear's
  transaction, and for a model this small a grants table is as fast or
  faster (see "Approaches").
- **Search is fed by River jobs inserted in the transaction of the change**
  (review 7.2). This replaces the earlier decision to tail the event log
  with a syncer: once access is transactional, the tail bought one cursor
  per index at the cost of a new event kind, two tables, and retry and
  parking machinery River already has.
- **The event log does not change.** No new event kind.
- **The spaces store dispatches typed events and downstream parts listen.**
  One dispatcher replaces the store's per-consumer interfaces (the webhook
  notifier, the repo-update and remote-sync queues) and the hooks this
  design would otherwise add for access and search. Built in pear, not taken
  from a framework (see "Approaches").
- **Two kinds of listener.** A synchronous listener gets the transaction and
  its changes are part of it; the access tables are the only one. Every
  other listener is asynchronous: the emitter inserts one River job in the
  transaction, and that job runs the listeners after commit. A listener
  with real work queues a job of its own.
- **The sequencer is woken by an asynchronous listener.** It has no job and
  no timer of its own, and streams no longer run it or poll.
- **More than one pear instance must work.** River gets a `LISTEN`
  connection, and the sequencer announces a new head with Postgres `NOTIFY`
  so every instance wakes its streams.
- **All known policies are modelled**, so list queries cover them.
- **Relations are the space scopes.** User relations say what access a user
  has on a space in scope terms; space relations are defined with the same
  terms.
- **Search keeps a per-document audience** and filters on it at query time.
  A permission change recomputes the audience of the space and of every
  downstream space.
- **Writer-set admission is out of scope.** pear keeps refusing a write the
  policy denies; making writes always succeed and deciding the writer set
  later is a follow-up project.

## Goals

1. Records and policy state are the only truth. The grant tables can be
   deleted and rebuilt from them exactly.
2. A grant or revoke is effective when its transaction commits.
3. `ListSpaces(user, access)` returns spaces of every modelled policy.
4. The relation vocabulary is `read`, `create`, `update`, `delete`,
   `manage:update`, `manage:delete`, in records, the API and the tables.
5. Search holds no work in memory: everything that changes the index is a
   durable job, committed or rolled back with its cause.
6. Less code than today: the store's `Notifier`, `Notifiers`,
   `RepoUpdateQueue` and `RemoteSyncQueue`, OpenFGA and `fgastore`, the tuple writes in `perms`,
   the memberspace mirror, the group contextual tuples, and the search
   indexer's queue and sweep all go.

## Non-goals

- The review's River outbox for webhooks and the stream (4.2). Only its
  single in-process wake is taken. (Webhook notification does become
  durable as a side effect: it is an asynchronous listener.)
- A general event bus: events over the network, listeners added at run
  time, or delivery to other processes. External consumers have the event
  log and the subscribe stream.
- Collapsing a burst of writes into one job. River's unique jobs must count
  a running job as a duplicate (`UniqueOpts.ByState` requires it in v0.51),
  which would drop a write that lands while its repo is being indexed. So
  there is one job per write batch, as `notifyRepoUpdate` already has, and a
  job whose work is already done costs one cursor read.
- Enforcing memberspace, atgrp, personalspace or managedspace from the grant
  tables. Their `Config.Check` stays the request-time decision **(call)**.
  Only relationspace is enforced from the tables, as it is from OpenFGA
  today.
- Per-collection grants. Scopes constrain writes by collection; relations do
  not.
- `read_self` and `manage:create`. Neither is a relation a user holds on an
  existing space.
- Spaces hosted elsewhere. pear does not know their policy.
- Writer-set admission (above).

## Anti-goals

- A second place that writes grant rows "just for this one case".
- Grant rows that can only be maintained incrementally and never rebuilt.
- An access change that commits without its grant rows.

## How it works today

- `spaces.Store` appends every write to a compacted event table
  (`internal/spaces/events.go`): one row per record, pending until
  `SequenceEvents` numbers it after commit. `ListEvents(filter, cursor,
limit)` reads it in order. Kinds: `commit`, `remote_commit`,
  `space_deleted`.
- `search.Indexer` is a `spaces.Notifier` with an in-memory queue, a
  per-repo `ListRepoOps` cursor stored in Meilisearch, and a five-minute
  sweep. It recomputes a space's access when a relation collection is
  written, and for spaces `perms.ListDependentSpaces` returns.
- `perms.Store` writes relation records and tuples together, and answers
  checks and lists from OpenFGA.
- A space's policy is JSON on the space row. Each `$type` is a
  `spacepolicy.Policy`; its `Config` has `Check` and `Readers`.
- memberspace members are rows in `memberspace.Store`. `manager.putMember`
  copies each into a `userRelation` record and a tuple (the "mirror").
- atgrp access comes from `atgrp.Store.MemberRoles` and the policy's grants.

## Approaches considered

**Where access is kept**

1. **OpenFGA, synced asynchronously from the event log.** The first design.
   Every policy modelled, but a grant or revoke lags, the app must wait after
   granting, a new store must catch up before pear serves, and search must be
   ordered behind it.
2. **Grant tables in pear's database, written in the change's transaction.**
   Chosen. Every input to access is already local (the policy on the space
   row, the member table, relation and membership records in repos pear
   hosts), so the projection can run where the change is made. OpenFGA's
   storage is one SQL tuple table with the same shape, evaluated with one
   query per graph step and no cache enabled; a recursive query does the
   same walk in one round trip. Cost: pear owns the recursive queries, on
   two dialects.
3. **Another engine** (SpiceDB, Keto, Casbin, Cedar, OPA). Rejected: the
   first two are separate services, Casbin evaluates an in-memory copy with
   no efficient listing, and the last two evaluate rules over data pear
   would still have to store and index.

**How search is fed**

1. **River jobs with per-repo cursors, inserted in the change's
   transaction** (the review). Chosen. Durable, retried per job, and pear
   already runs River for `notifyRepoUpdate` and remote sync.
2. **Tail the event log, one cursor per index.** The earlier choice. It
   needs access changes as a new event kind, deletions that survive
   recreation, cursor and parked tables, and its own retry loop. With access
   no longer an index, search would be its only user.
3. **Another `Notifier` with its own queue.** Rejected: that is today's
   design, and it loses work on a restart.

**How parts of pear hear about a change**

1. **One interface per consumer on the spaces store.** Today's shape
   (`Notifier`, `RepoUpdateQueue`, `RemoteSyncQueue`), which this design
   would have grown by three (`AccessHook`, `IndexQueue`, `ChangeSink`).
   Each new consumer changes the store's constructor.
2. **A typed dispatcher in pear.** Chosen. Small, no reflection, and it
   knows the one thing a library does not: which listeners must run inside
   the write's transaction.
3. **A framework's events** (Laravel for Go, which the owner pointed to).
   The same two phases, listeners inside the transaction and listeners
   after commit, but its queued listeners are pushed after commit from
   memory, so a crash in between loses the job, and it is tied to its own
   application bootstrap and transaction helper. River inserts inside the
   transaction are stronger.
4. **Watermill.** A message-broker library with an SQL outbox; it would
   duplicate River.

**How asynchronous listeners are run**

1. **Called in-process after the store's own commit.** The first version of
   this design. Not durable, and wrong when a caller owns the transaction:
   the store cannot know when the caller commits, so listeners ran early.
2. **Each listener inserts its own job in the transaction.** Durable, but
   listener code runs inside every write, and each new listener adds a row
   to the write's transaction.
3. **One dispatch job per event, inserted in the transaction; listeners run
   in its worker.** Chosen by the owner. Durable, strictly after the
   outermost commit, and the write inserts one row however many listeners
   exist. Costs one extra job and one extra hop per event.

## Design

### 1. Events inside pear

**The dispatcher (`internal/spaceevents`).** A closed set of event structs
and one `Dispatcher` holding a topic per event. Everything that changes a
space emits through it; everything that reacts listens.

```go
// Topic is the listeners of one event type.
type Topic[E any] struct{ /* unexported */ }

// Sync registers a listener that runs inside the transaction of the change.
// Its error fails the change. It must do its database work through tx.
func (t *Topic[E]) Sync(l func(ctx context.Context, tx *gorm.DB, e E) error)
// Async registers a listener that runs after the change has committed, in a
// River job. It may run more than once and in any order relative to other
// events, so it must be idempotent and read current state.
func (t *Topic[E]) Async(l func(ctx context.Context, e E) error)

// Emit is called by the emitter inside its transaction. It runs the
// synchronous listeners in the order registered, stopping at the first
// error, then, if the topic has asynchronous listeners, inserts one
// dispatch job in tx.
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
func New(queue *jobs.Queue) *Dispatcher
```

| Event                                                                                         | Emitted by                                                                          | Means                                         |
| --------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------- | --------------------------------------------- |
| `SpaceCreated{Space}`                                                                         | `spaces.Store.CreateSpace`                                                          | a space exists                                |
| `PolicyChanged{Space}`                                                                        | the store on a policy save; `memberspace.Store` on a member-list write              | the policy object, or state it reads, changed |
| `SpaceDeleted{Space}`                                                                         | `spaces.Store.DeleteSpace`                                                          | the space is gone                             |
| `RecordsWritten{Space, Repo, Rev, Hash, SpaceRev, PrevSpaceRev, AuthorityElsewhere, Records}` | the store's local write path                                                        | a repo here advanced                          |
| `RemoteWriteReported{Space, Repo, Rev, Hash, SpaceRev, PrevSpaceRev}`                         | the store, when an external writer's host reports a write or a writer is first seen | records are held elsewhere and not yet here   |
| `RemoteRecordsSynced{Space, Repo, Rev}`                                                       | `spaces.Store.ApplyRemoteSync`                                                      | an external writer's records were stored      |
| `WriterRemoved{Space, Repo, SpaceRev, PrevSpaceRev}`                                          | `spaces.Store.RemoveWriter`                                                         | a repo left the writer set                    |
| `AccessChanged{Space}`                                                                        | `access.Projector`                                                                  | a space's grant rows changed                  |

Who listens:

| Listener                       | Synchronous                                                       | Asynchronous                                                                                                                            |
| ------------------------------ | ----------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------- |
| `access.Projector` (section 4) | `SpaceCreated`, `PolicyChanged`, `SpaceDeleted`, `RecordsWritten` |                                                                                                                                         |
| `spaces.EventLog` (below)      |                                                                   | every event that adds to the event log: `RecordsWritten`, `RemoteWriteReported`, `RemoteRecordsSynced`, `WriterRemoved`, `SpaceDeleted` |
| `search.Queue` (section 5)     |                                                                   | `RecordsWritten`, `RemoteRecordsSynced`, `SpaceDeleted`, `AccessChanged`                                                                |
| `repoupdate.Queue`             |                                                                   | `RecordsWritten` where `AuthorityElsewhere`                                                                                             |
| `remotesync` queue             |                                                                   | `RemoteWriteReported`                                                                                                                   |
| `notify.Deliverer` (webhooks)  |                                                                   | `RecordsWritten` unless `AuthorityElsewhere`, `RemoteWriteReported`, `WriterRemoved`, `SpaceDeleted`                                    |

The dispatch job:

- One job kind, `space_event`, whose arguments are the topic's name and the
  event as JSON. Its worker decodes the event and calls the topic's
  asynchronous listeners in order. A listener that fails does not fail the
  job: it is given a `space_event` job of its own, carrying its name, and
  River retries that. The listeners that succeeded are not run again, so
  one broken listener can't make the others queue their work twice. Only
  if that retry job can't be inserted does the dispatch job fail whole.
- Listeners are registered under a name (`Async(name, fn)`). The name is
  stored in retry jobs, so like a topic's name it is never renamed.
- An asynchronous listener does only cheap, repeatable things: wake the
  sequencer, or insert a job of its own with `jobs.Queue.Insert`. Slow or
  fallible work (indexing, webhook delivery, fetching a remote repo) lives
  in that second job, with its own retries. A retried listener can insert
  the second job twice; its worker is idempotent.
- The job row is visible to workers only when the outermost transaction
  commits. This removes the earlier design's flaw for callers that own the
  transaction around store calls.
- Events are stored data. The payload is identifiers only: `Records` on
  `RecordsWritten` is for synchronous listeners and is not serialised
  (a repo import can write thousands). An event's JSON shape must stay
  readable by the previous release, because old and new instances work the
  same queue during a deploy; add fields, do not rename them.
- Jobs can run out of order and concurrently. No asynchronous listener may
  depend on the order of events.

Rules:

- The dispatcher is created first, with the job queue, and passed to the
  stores and the projector. Listeners are registered in `cmd/pear` before
  pear serves; registration is not safe once requests run. This late
  registration is what breaks the construction cycle between the stores,
  the policy registry and the projector.
- Synchronous listeners run in registration order. Only the access
  projector is one, and it stays that way unless a listener's result must
  be true at commit.
- `spaces.Notifier`, `Notifiers`, `RepoUpdateQueue` and `RemoteSyncQueue`
  are deleted. `spaces.NewStore` takes the database, the local identities
  and the dispatcher.

**Sequencing and waking streams.** The event log's contents and the
subscribe stream's output do not change. What changes is who runs the
sequencer and how streams learn the head moved.

- `spaces.EventLog` is an asynchronous listener of the three events that
  add to the log (`RecordsWritten`, `RemoteRecordsSynced`, `SpaceDeleted`).
  On an event it runs the sequencer (`Sequence`, one shared run for callers that ask together).
  Because the dispatch job exists only after commit, the sequencer never
  looks before the event is visible. The store no longer wakes the log
  itself (this replaces the direct wake in PR #1842).
- When a sequencing run numbers at least one event, it announces the new
  head **(call)**:
  - On Postgres, with `pg_notify('space_events', head)` inside the
    sequencing transaction, so it is delivered at commit to every pear
    instance. Each instance's `EventLog.Run(ctx, pool)` holds a `LISTEN`
    connection and wakes its waiting streams.
  - The run also wakes the streams of its own process directly. That is
    all there is on SQLite, and on Postgres it covers an instance whose
    `LISTEN` connection hears nothing.
- Streams wait on `EventLog.Wait()` and read the log. They no longer call
  `Sequence` in their loop and have no poll timer. Sequencing load is one
  run per burst of events, whatever the number of subscribers.
- No timer anywhere. What a timer used to cover:
  - a crash between commit and sequencing: the dispatch job is durable;
  - a caller-owned transaction: the job waits for the caller's commit;
  - another instance's writes: `NOTIFY` reaches every instance;
  - an event left pending because another write to the same record held
    its row (the sequencer skips locked rows): the run reports it and the
    log's listener fails, so River retries that listener until a run
    leaves nothing locked. This matters when the holding write rolls back.
- If the `LISTEN` connection drops, `EventLog.Run` reconnects and wakes
  every stream once, since a notification may have been missed. A stream
  also reads the log when it connects.
- `getSnapshot` still calls `Sequence` before pinning its tip, so a write
  committed a moment earlier is in the snapshot.

**River gets a `LISTEN` connection.** pear builds River's Postgres driver
without one today, so a job inserted in a transaction waits for the fetch
poll (one second by default). `jobs.New` builds it with
`riverdatabasesql.NewWithPgxListener` and a small `pgx` pool on the same
database (`db.ListenPool`, passed with `jobs.WithListenPool`), so dispatch
jobs start at commit. The SQLite driver already reports listener support.
The `EventLog`'s own `LISTEN` uses a connection from the same pool.

"At commit" has a limit: a River client announces at most one insert per
queue per fetch cooldown (100ms). A job inserted within that window of an
earlier one, and committed after the fetch the earlier one caused, waits
for the next poll (one second by default). So writes in a burst can reach
streams up to a poll interval late; they are never lost.

`LISTEN` needs a session, so it hears nothing through a transaction-mode
pooler such as PgBouncer. pear always listens, on `--db`, and there is no
separate setting: `--db` must reach Postgres directly or through a
session-mode pooler. Behind a transaction-mode pooler jobs would start on
River's poll and other instances' streams would not be woken.

**Deploying.** A release that adds a topic or listener is worked by old
instances too during a rolling deploy; they fail jobs they don't know and
River retries them, with backoff, until a new instance takes them.

### 2. Relations as scopes

One vocabulary, `Access`:

| Access          | Meaning (0016 "OAuth scopes")                             |
| --------------- | --------------------------------------------------------- |
| `read`          | read the space                                            |
| `create`        | create records (in the writer set)                        |
| `update`        | update records                                            |
| `delete`        | delete records                                            |
| `manage:update` | `updateSpace`, `removeWriter`, the policy's admin methods |
| `manage:delete` | `deleteSpace`                                             |

Records change shape. `relation` (one role) becomes `access` (a list):

- `userRelation`: `{subject: did, access: [...]}`. One record per subject.
- `spaceRelation`: `{subject: spaceURI, subjectAccess: <one Access>,
access: [...]}`. "Everyone holding `subjectAccess` on `subject` holds
  `access` here." One record per `(subject, subjectAccess)`.

Old roles map to **(call)**:

| Role    | Access                               |
| ------- | ------------------------------------ |
| reader  | `read`                               |
| writer  | `read`, `create`, `update`, `delete` |
| manager | writer's, plus `manage:update`       |
| owner   | manager's, plus `manage:delete`      |

There is no implied hierarchy in the model; a record lists what it grants.

A migrated `spaceRelation` needs one `subjectAccess`. `reader` becomes
`read`, `writer` becomes `create`, `manager` becomes `manage:update` and
`owner` becomes `manage:delete` **(call)**. Each is the access that only that
role and the ones above it held, so the same users are selected.

`spacepolicy.Action` maps to **(call)**: `ActionRead` → `read`; `ActionWrite`
→ any of `create`, `update`, `delete`; `ActionManage` → `manage:update`.
Deleting a space needs `manage:delete`. The relationship endpoints need
`manage:update` to change relations, and `manage:delete` to grant or remove
`manage:delete`, which keeps today's owner rule.

**Behaviour change:** a manager can now call `updateSpace` and
`removeWriter`. Today only an owner can. This follows from 0016, where
`manage=update` covers both the lifecycle method and the policy's admin
methods.

The `network.habitat.relationship.*` lexicons and handlers take and return
`access` in place of roles. `typescript/` callers are updated to match. No
alias for the old role names is kept **(call)**.

### 3. What each policy grants

`spacepolicy.Config.Readers` is replaced by one method that states the whole
policy. The access projector stores what it returns:

```go
// Grants lists who the policy gives access to space, apart from the
// authority.
Grants(ctx context.Context, space habitat_syntax.SpaceURI) ([]Grant, error)

type Grant struct {
	Subject Subject  // UserSubject, PublicSubject, SpaceSubject, RoleSubject
	Access  []Access
}
```

`Subject` is a closed set (interface with an unexported method):
`UserSubject{DID}`, `PublicSubject{}`, `SpaceSubject{Space, Access}`,
`RoleSubject{Group, Role}`.

| Policy        | Grants                                                                                                                                                                     |
| ------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| personalspace | none                                                                                                                                                                       |
| memberspace   | per member: `read` if read; `create`,`update`,`delete` if write. `publicRead` → public `read`. `publicWrite` → public write access, except members listed with write false |
| atgrp         | per grant: role subject with `read` and/or write access. `publicRead` → public `read`                                                                                      |
| relationspace | one per `userRelation` and `spaceRelation` record in the space                                                                                                             |
| managedspace  | none. Access is an external call per request, so it cannot be listed                                                                                                       |

`allowedApps` is not modelled. It depends on the request's client, as
`Readers` already notes.

The memberspace `publicWrite` exception (a listed member with write false is
denied) is stored as write blocks (section 4).

`Grants` is evaluated inside the transaction that changed its inputs, so it
must read through that transaction. `spacepolicy.Policy` gains
`WithTx(tx) Policy` and `Registry` gains `WithTx(tx)`, following the stores'
existing `WithTx`; a policy with no state returns itself.

### 4. Access tables and projection (`internal/access`, replaces `internal/perms`)

**Tables**, in pear's database:

- `space_grants`: one row per (space, access, subject).
  - `space_owner, space_type, space_skey`: the space.
  - `access`: one `Access`, or `*` for the authority's row, which stands for
    all six.
  - `subject_kind`: `user`, `public`, `role` or `space`.
  - `subject`: the user's DID, the role's group DID, or the subject space's
    authority. Empty for `public`.
  - `subject_type, subject_skey`: the rest of a subject space. Empty
    otherwise.
  - `detail`: the role ID for `role`; the subject access for `space`. Empty
    otherwise.
  - Primary key: every column. Second index: (`subject_kind`, `subject`,
    `subject_type`, `subject_skey`, `detail`).
- `space_write_blocks(space…, did)`: members a `publicWrite` memberspace
  lists with write false. A public write grant does not reach them.
- `role_assignees(group_did, role, member)`, with an index on `member`.

Every space has one authority row: `(space, *, user, <authority>)`. It
replaces the owner contextual tuple and is all a personalspace has.

**Projection.** `access.Projector` keeps the tables in step. It is a
synchronous listener (section 1), so it runs inside the transaction of
every change that can alter access:

- `SpaceCreated`, `PolicyChanged`, or a `RecordsWritten` holding a relation
  record → re-project the space: parse its policy through the transaction
  (`Registry.WithTx(tx)`), take `Grants` and write blocks, diff against the
  stored rows, write the difference. If any row changed, emit
  `AccessChanged`.
- `SpaceDeleted` → delete the space's grant rows and write blocks, and emit
  `AccessChanged`. Rows on other spaces that name it as a subject stay: the
  relation record that produced them still exists, they grant nobody once
  the subject has no rows, and search uses them to find downstream spaces.
- A `RecordsWritten` holding an `org.atgrp.membership` record → re-project
  that member's rows in `role_assignees` from
  `atgrp.Store.WithTx(tx).MemberRoles`.
- A `RecordsWritten` holding an `org.atgrp.role` record → re-project every
  member of the group, since `MemberRoles` only counts roles whose record
  exists.
- The projector does its own filtering. It acts on `RecordsWritten` only
  when `Repo` is the space's **authority** and a record is in one of its
  four collections. A relation record in anyone else's repo grants nothing,
  as today.
- A policy that does not parse, or a malformed relation record, grants
  nothing. It is not an error and does not fail the write.
- A failure to write grant rows fails the transaction.
- A change to `role_assignees` alone emits nothing: nothing downstream
  stores expanded roles.
- `Projector.ProjectAll(ctx, tx)` rebuilds all three tables from current
  state. The backfill migration and a `pear run reproject-access` task use
  it.

**Queries.** `access.Queries` is a concrete type (review 6.5) over the same
database. Each method is one SQL statement; those that follow space
subjects use `WITH RECURSIVE`, with `UNION` for cycles and a depth limit of 25.

- `Check(user, access, space)` walks from the space toward the user: the
  set of (space, access) nodes reachable through space subjects, then
  whether the user matches a row at any node (their own row, a public row
  not blocked for them, or a role they are an assignee of).
- `CheckWrite(user, space)`: any of `create`, `update`, `delete`.
- `CheckSpace(subject, subjectAccess, access, space)`: whether (subject,
  subjectAccess) is one of those nodes.
- `ListSpaces(user, access, spaceType)` walks from the user outward.
  Spaces with a public grant are included.
- `ListSubjects(space, access)`: the users, with roles expanded to
  assignees.
- `Downstream(space)`: every space whose access depends on who holds access
  to space, transitively.
- `Inheriting(space, access)`: spaces on which holders of access on space
  hold it too.
- `Audience(space)`: who can read space, down to users, public and roles.
  Roles are returned as roles, not expanded.

Relation **records** are written by relationspace: it gains
`SetUserRelation`, `SetSpaceRelation` and `DeleteRelation`, which write
records through `spaces.Store`. The grant rows follow in the same
transaction through the projector. Deterministic rkeys stay.

Removed:

- `internal/perms`, `internal/fgastore`, and the OpenFGA dependencies.
- The memberspace mirror: `manager.putMember`'s relation writes,
  `BackfillMembers`, and the call in `space_migration.go`. This settles the
  review's open decision 8. `Manager.IsMember` answers from OpenFGA today;
  it reads the member list instead.
- `perms.SpaceCleanup` in `Lifecycle`. Deletion goes through the projector.
- The `CheckUserHasSpaceRole` interfaces redeclared in `authn`,
  `spacepolicy`, `relationspace` and `policies`; they take `Queries.Check`.
- Review findings GR3 to GR6 no longer apply.

**Behaviour change:** today a `spaceRelation` naming a group's members space
reaches a member only if they hold a repo in that space, and only for reader
and writer checks. With real rows it reaches anyone holding a role the
members space's policy grants, for any access.

### 5. Search on River jobs

`search.Indexer` stops being a `spaces.Notifier` with a queue of its own.
Three job kinds replace it, each queued by a listener on the event that
causes it:

| Job                           | Inserted                                      | Work                                                                                             |
| ----------------------------- | --------------------------------------------- | ------------------------------------------------------------------------------------------------ |
| `IndexRepo{space, repo, rev}` | on `RecordsWritten` and `RemoteRecordsSynced` | index the repo's ops after its cursor                                                            |
| `RefreshAccess{space}`        | on `AccessChanged`                            | rewrite the audience of the space's documents, and of every space in `Queries.Downstream(space)` |
| `PurgeSpace{space}`           | on `SpaceDeleted`                             | delete the space's documents and cursors                                                         |

`search.Queue` inserts them from asynchronous listeners (section 1), with
`jobs.Queue.Insert`. It is not registered when Meilisearch is not
configured.

- Each document keeps its space's audience, and a query filters on it, as
  today. The audience is `access.Queries.Audience(space)`: public, users,
  and roles as `CommunityRoles`.
- Roles stay unexpanded all the way through space subjects, and are resolved
  for the caller at query time as today. So a group membership change needs
  no job.
- Search no longer needs to know which collections are relation records.
  The projector says when access changed.
- Per-repo cursors stay where they are, in Meilisearch beside the documents,
  so the `Reindexer`'s atomic swap carries them.

**Jobs may run at the same time and in any order (call).** Nothing
serialises two jobs for one repo or one space, on one pear or several, and
River cannot be asked to (see Non-goals). Each worker is written to converge
anyway, by one rule: _after its last write, a worker reads its source again,
and repeats if the source moved._

- `IndexRepo` returns at once if the stored cursor is at or past the job's
  `rev`. Otherwise it pages `ListRepoOps` from the stored cursor, keeping its
  own position from then on, until a page comes back **empty**. A worker
  that wrote a stale version of a record therefore sees the newer op on its
  next page and applies it. Superseded ops carry no value, as today, so a
  re-read never applies old content. `ErrRevTooFar` restarts the repo from
  the beginning, as today.
- Setting a space's audience is: read `Audience`, `SetSpaceAccess`, read
  `Audience` again, and repeat if it differs. `RefreshAccess` does this for
  the space and each downstream space. `IndexRepo` writes documents with the
  audience it read, then compares once more after its last page and sets
  the space's audience if it changed.
- `PurgeSpace` deletes the space's documents and cursors. If the space
  exists again by then (deleted and recreated at the same URI), it then
  indexes every repo of the space from the beginning, ignoring stored
  cursors, so documents of the new space that it removed come back.
- Grant rows commit with the dispatch job that reports them, so a worker
  always reads an audience at least as new as the change it was queued for.

**Failures.** Bad data is not an error: a record that cannot be turned into
a document is skipped, as today. A worker returns an error only when it
could not do its work, such as Meilisearch being unreachable, and River
retries it with its default backoff and attempt limit (25 attempts, about
three weeks) **(call)**. A discarded job is logged and counted. `IndexRepo`
heals on the repo's next write; a discarded `RefreshAccess` or `PurgeSpace`
needs `pear run reindex`.

Removed from search: the in-memory queue, the sweep, `NotifyWrite` and the
other `Notifier` methods, `Indexer.Run` and `CaughtUp`, `Cursors` on
`search.Index`, and `AccessSource`/`DependentSpaces`/`ReaderSource`.
`spacepolicy`'s `Readers` and `Audience` go with them.

Kept: rev-guarded `Put`, role principals resolved at query time, the
per-repo cursor, and the `Reindexer`. After its swap the `Reindexer` makes
one catch-up pass with the same worker code, called directly: every repo
from its cursor, and every space's audience. That covers writes and access
changes whose jobs ran against the old index while the new one was built.

### 6. Consequences

- Access is exact at commit. No waiting in the app, in tests or at deploy.
- Permission changes do slightly more work in their transaction: a
  re-projection of one space, or of one member's roles.
- Every event inserts one dispatch job in its transaction, and most then
  cause one more job (search) after commit. On SQLite, where River is used
  for development and tests, each insert and completion is a write on a
  single-writer database.
- Stream delivery now goes through one job: commit, dispatch job, sequence,
  notify. With River's `LISTEN` connection that is a few round trips, not a
  poll interval. Search goes through two jobs.
- pear holds a small `pgx` pool beside its `database/sql` pool on Postgres.
- Go tests and e2e tests that write or change access and then **search**
  must wait for the search jobs to finish, or poll.

## Migrations

1. Schema: `space_grants`, `space_write_blocks`, `role_assignees`. Atlas
   plus goose, per dialect. River's tables already exist.
2. Data: complete every memberspace member list from the old OpenFGA tuples
   (what `BackfillMembers` does on every start), reading OpenFGA's `tuple`
   table with plain SQL. Then delete the mirrored `userRelation` records in
   memberspaces **(call)**.
3. Data: rewrite every remaining `userRelation` and `spaceRelation` record to
   the new shape through `spaces.Store`, so the repo's commit and the oplog
   stay right. Where the rkey depends on the role, delete the old record.
4. Data: `Projector.ProjectAll`, which fills the tables.
5. Search: nothing is migrated; the per-repo cursors stay valid. Run
   `pear run reindex` once after the release **(call)**. It picks up
   notifications the old in-memory queue lost at shutdown and the audiences
   that the wider group reach (section 4) changes.
6. OpenFGA's own tables (Postgres) and its database file (SQLite) are
   removed by a one-off `pear run drop-legacy-fga` task after the release,
   not by a migration: Atlas does not know them, and Go migrations must not
   change schema.

## Order of work

Each step leaves pear working.

1. One wake on the spaces store (done, PR #1842).
2. The dispatcher and its dispatch job; webhooks, repo updates and remote
   sync move onto it.
3. River's `LISTEN` connection; the event log as a listener with `NOTIFY`;
   streams only listen.
4. `Access`, `Grants` and `WithTx` on every policy.
5. Access tables and the projector as a synchronous listener; backfill.
6. `access.Queries`.
7. Search onto River jobs, queued by listeners.
8. Cut over: relationspace writes records only; every reader of `perms`
   moves to `Queries`; delete `perms`, `fgastore`, the mirror.
9. Scope vocabulary: lexicons, records migration, handlers, TypeScript.

## Testing

- Go TDD per the repo's `go-tdd` skill. Query tests run on SQLite and
  Postgres.
- **Parity:** for memberspace, atgrp and personalspace, across a table of
  policies and members, `Queries.Check(user, access, space)` equals
  `Config.Check`. Known exceptions: `allowedApps` and managedspace.
- **Same transaction:** a write that is rolled back leaves no grant rows and
  no search job; a committed revoke is denied by the very next check.
- **Rebuild:** empty the three tables, run `ProjectAll`, and get the same
  rows.
- Cycles terminate; depth is bounded.
- Search workers converge when interleaved: a stale put followed by a
  delete, an audience that changes during a write, a purge that lands after
  the space was recreated. Each is a test that drives two workers by hand.
- Dispatcher: synchronous listeners run in order and an error fails the
  write; a rolled-back write leaves no dispatch job; an asynchronous
  listener does not run before the outermost commit, including when a
  caller owns the transaction; a failed listener is retried.
- Streams: a write is delivered with no poll timer configured; on Postgres,
  a write made through one `EventLog` wakes a stream waiting on another
  (two instances in one test).
- Webhook, repo-update and remote-sync behaviour is unchanged by the move:
  their existing tests pass with listeners in place of the interfaces.
- Stream output is byte-for-byte unchanged.

## Left to the builder

- Names and file layout inside the new packages.
- Page size, job timeouts, and how tests wait for search jobs.
- The exact SQL, provided it is one statement per query and passes on both
  dialects.
- Whether `ProjectAll` batches by space or streams.
