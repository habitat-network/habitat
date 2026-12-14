# Syncer and the access index — design

Status: draft for approval. Date: 2026-12-09.

Items marked **(call)** are the designer's decisions, not something the owner
stated. Everything else under "Decided" came from the owner.

## Intent

OpenFGA is kept in step by hand today: `perms.Store` writes a relation record
and then writes tuples in the same call, in a second database that does not
share the record's transaction (review finding GR3). Only relationspace is in
OpenFGA, so "which spaces can this user access" cannot be answered for the
other policies, and group members are patched in with contextual tuples on
every check (GR6).

The owner wants OpenFGA to be a derived index, fed the same way search is, by
one syncer that follows the host's event log. The index should cover every
policy pear knows, and its relations should be the space scope actions rather
than a separate owner/manager/writer/reader vocabulary.

## Decided

- **Fully async.** Nothing writes tuples in the request path. A grant or a
  revoke takes effect when the syncer applies it.
- **Tail the event log, one cursor per index.** Indexes read
  `spaces.Store.ListEvents` from a saved sequence number, as a
  `network.habitat.space.subscribe` subscriber does.
- **Policy changes are a new event kind** in the same log. The subscribe
  stream and `getSnapshot` do not carry it for now.
- **All known policies are modelled** in OpenFGA, so list queries cover them.
- **Relations are the space scopes.** User relations say what access a user
  has on a space in scope terms; space relations are defined with the same
  terms.
- **Search and OpenFGA are both indexes** behind the syncer.

## Goals

1. One `Syncer` and one `Index` interface. Search and the access index are the
   two implementations.
2. Records and policy state are the only truth. Deleting an index's cursor and
   its contents and replaying the log rebuilds it exactly.
3. `ListSpaces(user, access)` returns spaces of every modelled policy.
4. The relation vocabulary is `read`, `create`, `update`, `delete`,
   `manage:update`, `manage:delete`, in records, the API and the model.
5. Less code than today: the search indexer's queue and sweep, the tuple
   writes in `perms`, the memberspace mirror and the group contextual tuples
   all go.

## Non-goals

- The review's River outbox (4.2) and indexing on River (7.2). The owner chose
  the event-log tail instead. Only 4.2's single in-process wake is taken.
  `spaces.Notifier` stays for webhooks.
- Enforcing memberspace, atgrp, personalspace or managedspace through
  OpenFGA. Their `Config.Check` stays the request-time decision **(call)**.
  Only relationspace is enforced from the index, as it is today.
- Per-collection grants. Scopes constrain writes by collection; relations do
  not.
- `read_self` and `manage:create`. Neither is a relation a user holds on an
  existing space.
- Spaces hosted elsewhere. pear does not know their policy.
- Carrying policy events on the subscribe stream.

## Anti-goals

- A second place that writes tuples "just for this one case".
- An index that can only be built incrementally and never rebuilt.
- A revoke that is lost. Late is accepted; never applied is not.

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

1. **Outbox and River jobs with per-repo cursors.** The review's
   recommendation. Durable with per-job retries, but the most plumbing, and
   policy changes still need their own channel.
2. **Tail the event log, one cursor per index.** Chosen by the owner. One
   loop and one cursor per index. Costs: a failing event blocks its index
   until it succeeds, and non-record changes must be made into events.
3. **The access index as another `Notifier` with its own queue.** Rejected:
   it copies the queue the review wants deleted.

For how the access index applies an event, re-projecting the affected object
(read its full desired tuples, diff against stored) was chosen over
translating each op into tuple writes. It is idempotent, repairs drift, and
is the review's `SyncSpace` (6.5).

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
- Written in the transaction that makes the change:
  - `spaces.Store` when a space is created or its policy is saved;
  - `memberspace.Store` on `PutMember`, `AddMemberIfMissing`, `DeleteMember`
    **(call: member-list changes are policy events)**.
- `EventFilter` gains a way to name the kinds wanted. The stream and
  `getSnapshot` ask for commits and space deletions only, so their output is
  unchanged.
- A migration writes a pending `policy` event for every existing space that
  is not deleted, so a new index sees every space.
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
	// Park puts space in a safe state when the syncer gives up on one of its
	// events. The access index removes the space's tuples; search does
	// nothing.
	Park(ctx context.Context, space habitat_syntax.SpaceURI) error
}

// Cursors stores how far each index has read.
type Cursors interface {
	Cursor(ctx context.Context, index IndexName) (spaces.EventSeq, error)
	SetCursor(ctx context.Context, index IndexName, seq spaces.EventSeq) error
}
```

- `Syncer.Run(ctx)` runs one loop per index: wait for a wake or the poll
  interval, sequence, list a page from the cursor, `Apply`, save the cursor.
  The cursor is saved only after `Apply` returns nil. `ListEvents` is
  inclusive, so the saved cursor is the last applied seq plus one.
- Cursors live in a new table in pear's database, `index_cursors(name, seq)`.
- Indexes are given in order. An index never reads past the cursor of the
  index before it. The access index is first and search second, so search
  computes a space's audience from tuples that already include the event it
  is handling.
- Failures **(call)**:
  - Bad data is not an error. An index decides what a malformed record or an
    unparseable policy means (it grants nothing; the document is skipped) and
    returns nil. `Apply` returns an error only when it could not do its work,
    such as OpenFGA or Meilisearch being unreachable.
  - A failed `Apply` is retried with backoff and logged.
  - After a few attempts on the same page, the syncer narrows the failure to
    one event, records its space in `index_parked(index, space, error)`, and
    moves the cursor past it. A periodic pass asks the index to resync each
    parked space (`Index.Resync(ctx, space)`) and clears the row on success.
  - A space parked for the access index fails closed: its tuples are removed
    until it resyncs. A space parked for search keeps its last indexed state.
  - When a parked space resyncs in one index, the syncer also calls `Resync`
    for that space on every index after it. Search stored an empty audience
    while the access index had the space parked, and nothing else would tell
    it the tuples are back.
  - Lag (log head minus cursor) and the parked count are metrics per index.
- More than one pear instance may run the loop. `Apply` is idempotent and
  `SetCursor` only moves forward **(call)**.
- Wake and sequencing come from `spaces.EventLog` (section 1).
- `Syncer.CaughtUp(ctx)` reports whether every index is at the head. Tests
  and e2e helpers wait on it.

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
policy, used by both indexes:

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
denied) is an exclusion in the model (section 5).

### 5. OpenFGA model

```
model
  schema 1.1

type user

type role
  relations
    define assignee: [user]

type space
  relations
    define authority: [user]
    define public_write: [user:*]
    define write_blocked: [user]

    define read: [user, user:*, role#assignee, space#read, space#create, space#update, space#delete, space#manage_update, space#manage_delete] or authority
    define create: [user, role#assignee, space#read, space#create, space#update, space#delete, space#manage_update, space#manage_delete] or authority or (public_write but not write_blocked)
    define update: [user, role#assignee, space#read, space#create, space#update, space#delete, space#manage_update, space#manage_delete] or authority or (public_write but not write_blocked)
    define delete: [user, role#assignee, space#read, space#create, space#update, space#delete, space#manage_update, space#manage_delete] or authority or (public_write but not write_blocked)
    define manage_update: [user, role#assignee, space#read, space#create, space#update, space#delete, space#manage_update, space#manage_delete] or authority
    define manage_delete: [user, role#assignee, space#read, space#create, space#update, space#delete, space#manage_update, space#manage_delete] or authority

    define write: create or update or delete
```

Objects:

- `user:<did>`, `space:<space URI>`, `role:<group DID>/<role ID>`, each
  URL-encoded as `fgastore/encoding.go` does today.
- `manage:update` and `manage:delete` are spelled `manage_update` and
  `manage_delete`, since a relation name cannot hold a colon.

Relations on `space`:

- **The six access relations** are what a `Grant` writes. Each takes a user,
  the assignees of a role, or the holders of any access relation on another
  space. None implies another.
- **`authority`** is the space's authority, written for every space. It is
  unioned into all six, which replaces the owner contextual tuple and is the
  whole of personalspace.
- **`user:*` on `read`** is public read. Only `read` accepts it.
- **`public_write` and `write_blocked`** carry memberspace's `publicWrite`:
  anyone may write except a member listed with write false. They are kept
  apart from the direct grants so the exclusion cannot cancel a grant made
  another way.
- **`write`** is computed and never written. It is `ActionWrite`: in the
  writer set.

What each `Grant` subject becomes, for `access` A on space S:

| Subject                     | Tuple                                             |
| --------------------------- | ------------------------------------------------- |
| `UserSubject{did}`          | `space:S#A@user:did`                              |
| `RoleSubject{group, role}`  | `space:S#A@role:group/role#assignee`              |
| `SpaceSubject{T, B}`        | `space:S#A@space:T#B`                             |
| `PublicSubject{}`, A = read | `space:S#read@user:*`                             |
| `PublicSubject{}`, A writes | `space:S#public_write@user:*`, once               |

memberspace also writes `space:S#write_blocked@user:did` for each member
listed with write false, when `publicWrite` is set. That settles the
question section 4 left open: the exclusion is in the model.

Checked against an in-memory OpenFGA 1.23 store: the model is accepted, and
`Check`, `ListObjects` and `ListUsers` give the expected answers for an
authority-only space, a role grant, a space relation two levels deep, public
read, public write with a blocked member, and two spaces that grant to each
other (a cycle resolves; it does not error).

The model is new and incompatible with the old one. It goes in a new OpenFGA
store; the old store is deleted **(call)**. No tuples are migrated: the index
builds from cursor 0. While touching `fgastore`, fix `Read` paging (GR4) and
pin the model id on every call (GR5). Drop the `organization` type and
`Store.Write`/`Delete`.

### 6. The access index (`internal/access`, replaces `internal/perms`)

Two halves over one `fgastore`:

**`access.Index`** implements `syncer.Index`. It is built from sources:

```go
// source owns the tuples of some objects.
type source interface {
	// affected returns the objects whose tuples ev may change.
	affected(ev spaces.Event) []object
	// tuples returns every tuple object should have now.
	tuples(ctx context.Context, o object) ([]fgastore.Tuple, error)
}
```

For each affected object the index reads the stored tuples, diffs them
against `tuples`, and writes the difference.

- **Space grants.** Affected by a `PolicyEvent`, a `SpaceDeletedEvent`, and a
  commit in a relation collection. Desired tuples are the space's authority
  plus its policy's `Grants`. A deleted or missing space has none. Tuples
  on other spaces that name a deleted space as their subject are left
  alone: the relation record that produced them still exists, they grant
  nobody once the subject has no tuples, and search needs them to find the
  downstream spaces (section 7).
- **Group roles.** Affected by a commit to a group's membership records. The
  unit is one member in one group; desired tuples are `assignee` on each role
  `atgrp.Store.MemberRoles` returns for them.

**Behaviour change:** today a `spaceRelation` naming a group's members space
reaches a member only if they hold a repo in that space, and only for reader
and writer checks. With real tuples it reaches anyone holding a role the
members space's policy grants, for any access.

**`access.Queries`** is a concrete type (review 6.5) with the read side:
`Check(user, access, space)`, `ListSpaces(user, access, spaceType)`,
`ListSubjects(space, access)`, `Downstream(space)`, `Inheriting(space,
access)`, and `Audience(space)`.

- `Downstream(space)` is every space whose access depends on who holds
  access to space: those with a tuple naming it as subject, transitively.
- `Audience(space)` is who can read space, expanded through space subjects
  down to users, public and roles. Roles are returned as roles, not expanded
  to their assignees. No contextual tuples: the authority and group members are real
tuples now.

Relation **records** are written by relationspace, not by this package:
`relationspace` gains `SetUserRelation`, `SetSpaceRelation` and
`DeleteRelation`, which only write records through `spaces.Store`.
Deterministic rkeys stay.

Removed:
- `internal/perms`.
- The memberspace mirror: `manager.putMember`'s relation writes,
  `BackfillMembers`, and the call in `space_migration.go`. This settles the
  review's open decision 8. `Manager.IsMember` answers from OpenFGA today;
  it reads the member list instead.
- `perms.SpaceCleanup` in `Lifecycle`. Deletion is an event.
- The `CheckUserHasSpaceRole` interfaces redeclared in `authn`,
  `spacepolicy`, `relationspace` and `policies`; they take `Queries.Check`.

### 7. Search as an index

`search.Indexer` becomes a `syncer.Index`:

- `CommitEvent` → put or delete the document. Blob text as today.
- `SpaceDeletedEvent` → `DeleteSpace`.
- A permission change recomputes stored audiences. A permission change is a
  `PolicyEvent`, a `SpaceDeletedEvent`, or a commit in a relation
  collection. Search calls `SetSpaceAccess` for the event's space and for
  every space in `access.Queries.Downstream(space)`.
- Each document keeps its space's audience, and a query filters on it, as
  today. The audience is `access.Queries.Audience(space)`: public, users,
  and roles as `CommunityRoles`.
- Roles stay unexpanded all the way through space subjects, and are resolved
  for the caller at query time as today. So a group membership change needs
  no recompute anywhere, including for spaces that reach the group through a
  space relation.
- Search runs behind the access index (section 2), so `Downstream` and
  `Audience` already reflect the event being handled.

Removed from search: the job queue, the sweep, `NotifyWrite` and the other
`Notifier` methods, the per-repo cursor methods on `search.Index`, and
`AccessSource`/`DependentSpaces`/`ReaderSource`.

Kept: rev-guarded `Put`, role principals resolved at query time, and the
`Reindexer`'s atomic swap. How a reindex is expressed with a log cursor (a
second index name read from 0, swapped when caught up) is the builder's.

### 8. Consequences of async, accepted

- `setUserRelation` then an immediate read can be denied. A revoke can be
  honoured for a short time after it returns.
- The relationship handlers' own checks ("is the subject currently an
  owner") read the index and can be stale by the same amount.
- Go tests and e2e tests that grant and then read must wait for
  `Syncer.CaughtUp`, or poll.

## Migrations

1. Schema: `index_cursors`; whatever the `policy` event kind needs. Atlas plus
   goose, per dialect, as the repo does now.
2. Data: a pending `policy` event per existing space.
3. Data: run `BackfillMembers` one last time, so every memberspace member
   list is complete before the old tuples go. Then delete the mirrored
   `userRelation` records in memberspaces **(call)**.
4. Data: rewrite every remaining `userRelation` and `spaceRelation` record to
   the new shape through `spaces.Store`, so the repo's commit and the oplog
   stay right. Where the rkey depends on the role, delete the old record.
5. OpenFGA: new store. Delete the old one after the new index has caught up.
6. **Cutover (call).** The new store starts empty and relationspace is
   enforced from it, so pear must not serve until the access index has read
   the log to its head. The deploy's migrate step runs the syncer to
   `CaughtUp` before the new version takes traffic. The same applies to any
   later wipe and rebuild.
7. Search: clear the per-repo cursors; the index is rebuilt from the log on
   first run.

## Order of work

Each step leaves pear working.

1. Event log: `PolicyEvent`, the kind filter, emit sites, backfill.
2. `internal/syncer` with its cursor table, tested against a fake index.
3. `Grants` on every policy, replacing `Readers`.
4. New model and `internal/access`; relationspace writes records only;
   switch every reader of `perms` to `access.Queries`; delete `perms` and the
   mirror.
5. Scope vocabulary: lexicons, records migration, handlers, TypeScript
   callers. (Steps 4 and 5 may be one change if splitting them means writing
   a throwaway role mapping.)
6. Search onto the syncer.

## Testing

- Go TDD per the repo's `go-tdd` skill.
- Syncer: order, resume after a failed `Apply`, cursor never ahead of an
  applied page, the ordering rule between indexes.
- **Parity:** for memberspace, atgrp and personalspace, across a table of
  policies and members, once the index has caught up
  `Queries.Check(user, access, space)` equals `Config.Check`. Document the
  known exceptions (`allowedApps`, managedspace, and `publicWrite` exclusion
  if left out).
- Rebuild: wipe the store and cursor, replay, and get the same tuples.
- Stream output is byte-for-byte unchanged when policy events are present.

## Left to the builder

- Names and file layout inside the new packages.
- How `memberspace.Store` reaches the event writer.
- Poll interval, page size, backoff.
- Whether the access index resyncs an object once per page or once per event.
- The reindex mechanism in section 7.
