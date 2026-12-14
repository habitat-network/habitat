# Syncer and the access tables — design

Status: draft for approval. Date: 2026-12-09, reworked 2026-12-14.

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
be fed by a syncer that follows the host's event log.

## Decided

- **Access lives in pear's own database, written in the same transaction as
  the change that causes it.** OpenFGA is removed. This replaces the earlier
  decision to sync OpenFGA asynchronously: no engine can join pear's
  transaction, and for a model this small a grants table is as fast or
  faster (see "Approaches").
- **Search is an index behind a syncer that tails the event log**, with one
  cursor per index, as a `network.habitat.space.subscribe` subscriber does.
- **Access changes are a new event kind** in the same log. The subscribe
  stream and `getSnapshot` do not carry it for now.
- **One in-process wake** for everything that reads the log (review 4.2).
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
5. One `Syncer` and one `Index` interface; search is the first index.
6. Less code than today: OpenFGA and `fgastore`, the tuple writes in `perms`,
   the memberspace mirror, the group contextual tuples, and the search
   indexer's queue and sweep all go.

## Non-goals

- The review's River outbox (4.2) and indexing on River (7.2). The owner chose
  the event-log tail instead. Only 4.2's single in-process wake is taken.
  `spaces.Notifier` stays for webhooks.
- Enforcing memberspace, atgrp, personalspace or managedspace from the grant
  tables. Their `Config.Check` stays the request-time decision **(call)**.
  Only relationspace is enforced from the tables, as it is from OpenFGA
  today.
- Per-collection grants. Scopes constrain writes by collection; relations do
  not.
- `read_self` and `manage:create`. Neither is a relation a user holds on an
  existing space.
- Spaces hosted elsewhere. pear does not know their policy.
- Carrying access events on the subscribe stream.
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

1. **Outbox and River jobs with per-repo cursors** (the review). Durable with
   per-job retries, but the most plumbing.
2. **Tail the event log, one cursor per index.** Chosen by the owner.
3. **Another `Notifier` with its own queue.** Rejected.

## Design

### 1. Event log

Add one kind, `policy`, and one event type:

```go
// PolicyEvent says who may access Space changed for a reason that is not a
// record write: its policy object was set or changed, or its member list was.
type PolicyEvent struct {
	Seq   EventSeq
	Space habitat_syntax.SpaceURI
	Time  time.Time
}
```

- One row per space, rewritten by each change, like `space_deleted`.
- Written by the access projector (section 5), in the same transaction,
  whenever it changes a space's grant rows. That covers a new space, a policy
  save, a member-list change and a relation record write with one rule, and
  a change that alters nothing logs nothing.
- `EventFilter` gains a way to name the kinds wanted. The stream and
  `getSnapshot` ask for commits and space deletions only, so their output is
  unchanged.
- The grants backfill (Migrations) logs one for every existing space.
- **Delete then recreate (call).** Today `DeleteSpace` drops the space's
  events and `CreateSpace` drops its `space_deleted` row, so an index that is
  behind never sees the deletion and would keep the old space's contents.
  The `space_deleted` row now survives recreation, at its own seq, ahead of
  the new space's events. `getSnapshot` leaves it out for a live space. The
  builder confirms the stream's behaviour for a subscriber that is behind is
  still correct (deleted, then the new records).
- **One wake (review 4.2, folded in at the owner's request).** The store
  owns a `spaces.EventLog`: `Wake()`, `Wait()` and `Sequence(ctx)`. Whatever
  commits a change that adds an event calls `Wake()` after commit: record
  writes, remote syncs, space deletion, policy saves and member-list writes.
  Streams and the syncer both wait on it and share its sequencing run. This
  removes `spaces.Notifiers`, the three `Notifier` methods on
  `spacestream.Broadcaster` (and the type), the stream's private sequencer,
  and `remotesync`'s notifier argument. `spaces.Notifier` stays, with one
  implementation: the webhook `notify.Deliverer`.

### 2. Syncer (`internal/syncer`)

```go
// Index is something derived from the event log.
type Index interface {
	Name() IndexName
	// Apply applies a page of events, in order. It must be idempotent: a
	// page is applied again after a crash or a failure.
	Apply(ctx context.Context, events []spaces.Event) error
	// Resync rebuilds everything the index holds for space from current
	// state. The syncer calls it for a space it parked.
	Resync(ctx context.Context, space habitat_syntax.SpaceURI) error
}
```

- `Syncer.Run(ctx)` runs one loop per index: wait for a wake or the poll
  interval, sequence, list a page from the cursor, `Apply`, save the cursor.
  The cursor is saved only after `Apply` returns nil. `ListEvents` is
  inclusive, so the saved cursor is the last applied seq plus one.
- Cursors live in a new table in pear's database, `index_cursors(name, seq)`.
- Indexes are independent of each other. Search is the only one for now.
- Failures **(call)**:
  - Bad data is not an error. An index decides what a malformed record means
    (the document is skipped) and returns nil. `Apply` returns an error only
    when it could not do its work, such as Meilisearch being unreachable.
  - A failed `Apply` is retried with backoff and logged.
  - After a few attempts on the same page, the syncer narrows the failure to
    one event, records its space in `index_parked(index, space, error)`, and
    moves the cursor past it. A periodic pass calls `Index.Resync` for each
    parked space and clears the row on success. A parked space keeps its
    last indexed state.
  - Lag (log head minus cursor) and the parked count are metrics per index.
- More than one pear instance may run the loop. `Apply` is idempotent and
  `SetCursor` only moves forward **(call)**.
- Wake and sequencing come from `spaces.EventLog` (section 1).
- `Syncer.CaughtUp(ctx)` reports whether every index is at the head. Tests
  and the reindex task wait on it.

### 3. Relations as scopes

One vocabulary, `Access`:

| Access          | Meaning (0016 "OAuth scopes")                              |
| --------------- | ---------------------------------------------------------- |
| `read`          | read the space                                             |
| `create`        | create records (in the writer set)                         |
| `update`        | update records                                             |
| `delete`        | delete records                                             |
| `manage:update` | `updateSpace`, `removeWriter`, the policy's admin methods  |
| `manage:delete` | `deleteSpace`                                              |

Records change shape. `relation` (one role) becomes `access` (a list):

- `userRelation`: `{subject: did, access: [...]}`. One record per subject.
- `spaceRelation`: `{subject: spaceURI, subjectAccess: <one Access>,
  access: [...]}`. "Everyone holding `subjectAccess` on `subject` holds
  `access` here." One record per `(subject, subjectAccess)`.

Old roles map to **(call)**:

| Role    | Access                                                   |
| ------- | -------------------------------------------------------- |
| reader  | `read`                                                   |
| writer  | `read`, `create`, `update`, `delete`                     |
| manager | writer's, plus `manage:update`                           |
| owner   | manager's, plus `manage:delete`                          |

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

### 4. What each policy grants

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

| Policy        | Grants                                                                                         |
| ------------- | ---------------------------------------------------------------------------------------------- |
| personalspace | none                                                                                           |
| memberspace   | per member: `read` if read; `create`,`update`,`delete` if write. `publicRead` → public `read`. `publicWrite` → public write access, except members listed with write false |
| atgrp         | per grant: role subject with `read` and/or write access. `publicRead` → public `read`           |
| relationspace | one per `userRelation` and `spaceRelation` record in the space                                  |
| managedspace  | none. Access is an external call per request, so it cannot be listed                            |

`allowedApps` is not modelled. It depends on the request's client, as
`Readers` already notes.

The memberspace `publicWrite` exception (a listed member with write false is
denied) is stored as write blocks (section 5).

`Grants` is evaluated inside the transaction that changed its inputs, so it
must read through that transaction. `spacepolicy.Policy` gains
`WithTx(tx) Policy` and `Registry` gains `WithTx(tx)`, following the stores'
existing `WithTx`; a policy with no state returns itself.

### 5. Access tables and projection (`internal/access`, replaces `internal/perms`)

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

**Projection.** `access.Projector` keeps the tables in step. It is called
inside the transaction of every change that can alter access:

```go
// spaces.AccessHook is implemented by access.Projector. The spaces store
// calls it in the write's transaction.
type AccessHook interface {
	// Collections are the record collections whose writes are reported.
	Collections() []syntax.NSID
	// SpaceChanged: space was created, or its policy was saved.
	SpaceChanged(ctx context.Context, tx *gorm.DB, space habitat_syntax.SpaceURI) error
	// SpaceDeleted: space was deleted.
	SpaceDeleted(ctx context.Context, tx *gorm.DB, space habitat_syntax.SpaceURI) error
	// RecordsChanged: the space's authority wrote records in Collections.
	RecordsChanged(ctx context.Context, tx *gorm.DB, space habitat_syntax.SpaceURI, records []RecordRef) error
}
```

- `memberspace.Store` calls `SpaceChanged` on `PutMember`, an
  `AddMemberIfMissing` that inserts, and `DeleteMember`.
- Only records in the **authority's** repo are reported. A relation record
  in anyone else's repo grants nothing, as today.
- What the projector does:
  - `SpaceChanged`, or a relation record → re-project the space: parse its
    policy through the transaction (`Registry.WithTx(tx)`), take `Grants`
    and write blocks, diff against the stored rows, write the difference. If
    any row changed, log a `PolicyEvent` (section 1).
  - `SpaceDeleted` → delete the space's grant rows and write blocks. Rows on
    other spaces that name it as a subject stay: the relation record that
    produced them still exists, they grant nobody once the subject has no
    rows, and search uses them to find downstream spaces.
  - An `org.atgrp.membership` record → re-project that member's rows in
    `role_assignees` from `atgrp.Store.WithTx(tx).MemberRoles`.
  - An `org.atgrp.role` record → re-project every member of the group, since
    `MemberRoles` only counts roles whose record exists.
- A policy that does not parse, or a malformed relation record, grants
  nothing. It is not an error and does not fail the write.
- A failure to write grant rows fails the transaction.
- The hook is set once at startup (`spaces.Store.SetAccessHook`), because
  the projector needs the policy registry and the group store, which need
  the spaces store. This is the same late registration `jobs.AddWorker`
  uses.
- `Projector.ProjectAll(ctx, tx)` rebuilds all three tables from current
  state. The backfill migration and a `pear run reproject-access` task use
  it.

**Queries.** `access.Queries` is a concrete type (review 6.5) over the same
database. Each method is one SQL statement; those that follow space
subjects use `WITH RECURSIVE`, with `UNION` for cycles and a depth limit of
25.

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
transaction through the hook. Deterministic rkeys stay.

Removed:
- `internal/perms`, `internal/fgastore`, and the OpenFGA dependencies.
- The memberspace mirror: `manager.putMember`'s relation writes,
  `BackfillMembers`, and the call in `space_migration.go`. This settles the
  review's open decision 8. `Manager.IsMember` answers from OpenFGA today;
  it reads the member list instead.
- `perms.SpaceCleanup` in `Lifecycle`. Deletion goes through the hook.
- The `CheckUserHasSpaceRole` interfaces redeclared in `authn`,
  `spacepolicy`, `relationspace` and `policies`; they take `Queries.Check`.
- Review findings GR3 to GR6 no longer apply.

**Behaviour change:** today a `spaceRelation` naming a group's members space
reaches a member only if they hold a repo in that space, and only for reader
and writer checks. With real rows it reaches anyone holding a role the
members space's policy grants, for any access.

### 6. Search as an index

`search.Indexer` becomes a `syncer.Index`:

- `CommitEvent` → put or delete the document. Blob text as today.
- `SpaceDeletedEvent` → `DeleteSpace`, then `SetSpaceAccess` for every space
  in `access.Queries.Downstream(space)`.
- `PolicyEvent` → `SetSpaceAccess` for the space and for every space in
  `Downstream(space)`. Search does not need to know which collections are
  relation records: the projector logs the event.
- Each document keeps its space's audience, and a query filters on it, as
  today. The audience is `access.Queries.Audience(space)`: public, users,
  and roles as `CommunityRoles`.
- Roles stay unexpanded all the way through space subjects, and are resolved
  for the caller at query time as today. So a group membership change needs
  no recompute anywhere.
- Grant rows are committed before their event is visible, so search always
  reads an audience at least as new as the event it is handling.

Removed from search: the job queue, the sweep, `NotifyWrite` and the other
`Notifier` methods, the per-repo cursor methods on `search.Index`, and
`AccessSource`/`DependentSpaces`/`ReaderSource`.

Kept: rev-guarded `Put`, role principals resolved at query time, and the
`Reindexer`'s atomic swap. A reindex is a second index name read from 0 and
swapped in when caught up.

### 7. Consequences

- Access is exact at commit. No waiting in the app, in tests or at deploy.
- Permission changes do slightly more work in their transaction: a
  re-projection of one space, or of one member's roles.
- Search audiences lag by the syncer, as search itself does today.
- Go tests and e2e tests that change access and then **search** must wait
  for `Syncer.CaughtUp`, or poll.

## Migrations

1. Schema: `space_grants`, `space_write_blocks`, `role_assignees`,
   `index_cursors`, `index_parked`. Atlas plus goose, per dialect.
2. Data: complete every memberspace member list from the old OpenFGA tuples
   (what `BackfillMembers` does on every start), reading OpenFGA's `tuple`
   table with plain SQL. Then delete the mirrored `userRelation` records in
   memberspaces **(call)**.
3. Data: rewrite every remaining `userRelation` and `spaceRelation` record to
   the new shape through `spaces.Store`, so the repo's commit and the oplog
   stay right. Where the rkey depends on the role, delete the old record.
4. Data: `Projector.ProjectAll`, which fills the tables and logs a `policy`
   event per space.
5. Search: the old per-repo cursors are dropped. The `search` cursor starts
   at 0, so the first run replays the log; `Put` is rev-guarded.
6. OpenFGA's own tables (Postgres) and its database file (SQLite) are
   removed by a one-off `pear run drop-legacy-fga` task after the release,
   not by a migration: Atlas does not know them, and Go migrations must not
   change schema.

## Order of work

Each step leaves pear working.

1. One wake on the spaces store.
2. `PolicyEvent` and the kind filter; deletion survives recreation.
3. `internal/syncer`.
4. `Access`, `Grants` and `WithTx` on every policy.
5. Access tables, projector and hook; backfill.
6. `access.Queries`.
7. Cut over: relationspace writes records only; every reader of `perms`
   moves to `Queries`; delete `perms`, `fgastore`, the mirror.
8. Scope vocabulary: lexicons, records migration, handlers, TypeScript.
9. Search onto the syncer.

## Testing

- Go TDD per the repo's `go-tdd` skill. Query tests run on SQLite and
  Postgres.
- **Parity:** for memberspace, atgrp and personalspace, across a table of
  policies and members, `Queries.Check(user, access, space)` equals
  `Config.Check`. Known exceptions: `allowedApps` and managedspace.
- **Same transaction:** a write that is rolled back leaves no grant rows; a
  committed revoke is denied by the very next check.
- **Rebuild:** empty the three tables, run `ProjectAll`, and get the same
  rows.
- Cycles terminate; depth is bounded.
- Syncer: order, resume after a failed `Apply`, cursor never ahead of an
  applied page, parking and resync.
- Stream output is byte-for-byte unchanged when policy events are present.

## Left to the builder

- Names and file layout inside the new packages.
- Poll interval, page size, backoff.
- The exact SQL, provided it is one statement per query and passes on both
  dialects.
- Whether `ProjectAll` batches by space or streams.
