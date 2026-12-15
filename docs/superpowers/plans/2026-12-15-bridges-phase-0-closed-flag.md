# Bridges phase 0: closed spaces in the access tables — Implementation Plan

Rewritten 2026-12-15 for the simplified design; the first version of this plan is in git history.

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Give every space on this host a `closed` flag that, when set, leaves only the space's authority able to read, write or manage it, on every path: grant rows, checks, listings, search audiences and the policy enforcer.

**Architecture:** The flag is a column on the `spaces` row, beside the policy, because it is an input to access and not a projection of it. `spaces.Store.SetSpaceClosed` writes it and emits `PolicyChanged` in the same transaction, so `access.Projector` re-projects the space there: a closed space projects only its authority row, and the projector's normal diff emits `AccessChanged`, which search already follows. `spacepolicy.Enforcer.Authorize`, the one path that still asks a policy directly (memberspace, atgrp, personalspace, managedspace), reads the flag through its existing `PolicySource` and denies everyone but the authority.

**Tech Stack:** Go 1.26, gorm (Postgres and SQLite), goose + Atlas migrations, River (`internal/jobs`), testify.

**Spec:** `docs/superpowers/specs/2026-12-07-external-bridges-design.md` ("Simplified approach", S3 and S5; "What the host still enforces" rule 4; "Phasing" item 0), built on `docs/superpowers/specs/2026-12-09-access-index-syncer-design.md` (sections 1, 4, 5) and its plan `docs/superpowers/plans/2026-12-12-access-index-syncer.md`. Read all three before any task.

## Prerequisites from the access tables plan

`internal/access` does not exist yet. Its plan (`2026-12-12-access-index-syncer.md`, "the access plan" below) owns it; this plan adds to it and builds nothing it owns. The spec's "steps 4-6" are the access plan's Tasks 4, 5 and 6; they need its Task 2 first.

| Access plan task | Must have landed before | What this plan consumes, by exact name |
| --- | --- | --- |
| 2: event dispatcher | Task 1 | `spaceevents.Dispatcher`, `Topic[E].Emit(ctx, tx, e)`, `Topic[E].Sync(...)`, `spaceevents.PolicyChanged{Space}`, `spaceevents.AccessChanged{Space}`; `spaces.NewStore(db, local, events)`; the store's `PolicyChanged.Emit` in `saveSpacePolicy`; the jobs test helper `Drain(t, q)` |
| 4: `Access`, `Grant` | Task 2 | `habitat_syntax.Access`, `habitat_syntax.AllAccess`; `spacepolicy.Registry.WithTx`; `Config.Grants`; memberspace `Config.WriteBlocked` |
| 5: tables and projector | Task 2 | `access.Models()` (`space_grants`, `space_write_blocks`, `role_assignees`); `access.NewProjector(spaces, registry, groups, events)`; `(*Projector).Listen`; `(*Projector).ProjectAll(ctx, tx)`; the projector's unexported `syncSpace(tx, space)`; `memberspace.NewStore(db, events)` emitting `PolicyChanged`; task `pear run reproject-access` |
| 6: `access.Queries` | Task 2 | `access.NewQueries(db)`; `Check`, `CheckWrite`, `ListSpaces`, `ListSubjects`, `Downstream`, `Audience`; `access.Audience{Public, Users, Roles}` |
| 7: search on River jobs | Task 4 | `search.Queue.Listen` (a `search_refresh_access` job per `AccessChanged`); `search.RefreshAccessArgs`; `(*search.Indexer).RefreshAccess`; `(*testutil.TestServer).WaitForSearch` |
| 8: cut over | Task 4 | relationspace `Config.Check`, `authn` `HoldAccess`, the validator's role form and every `network.habitat.relationship.*` read answer from `access.Queries`; `Manager.IsMember` reads the member list |

Tasks 1-3 can be built and merged as soon as access Task 6 is on main. Task 4 waits for access Tasks 7 and 8, because only then does every read path but `Authorize` answer from `space_grants`. **No phase may close or reopen a space for users (phase 1 must not ship) until Task 4 has passed.** Access plan Tasks 9-11 are not needed.

### Read paths after access Task 8, and what this plan changes

| Path | Answers from | Change here |
| --- | --- | --- |
| `Enforcer.Authorize` → `Config.Check` for memberspace, atgrp, personalspace, managedspace. Callers: `authn.Access.policy` (every `ReadSpace`/`WriteRepo`/`ManageSpace`, user callers and group sessions), the validator's action form (`EndpointOptions.authorize`), the subscribe stream (`spacestream` `accessCache.allows`), `mcpserver/tools.go`, space credential issuance (`pearserver/space_credential.go`), `space_migration.go` | the policy | **Task 3:** `Authorize` denies a closed space before `Config.Check` |
| relationspace `Config.Check` | `access.Queries` | none (projection) |
| `authn` `HoldAccess`, the validator's role form, `relationship.checkUserRelation`, `listRelatedSpaces`, `resolveRelations`, `resolveSpaces`, `checkSpaceRelation` | `access.Queries` | none (projection) |
| `memberspace/manager.Manager.IsMember` | the member list | **Task 3:** false for a closed space unless `did` is the authority |
| search audiences | `Queries.Audience`, refreshed on `AccessChanged` | none (projection + `AccessChanged`) |
| `bridge.listSpaces` (phase 2) | `space_grants` | none |
| `com.atproto.space.listSpaces` | spaces the caller has written to (URIs only, no contents) | none, stated in `doc.go` |
| an already-issued space credential (validator `ValidatorMethodSpaceCredential`) | not re-authorized | none: readable until it expires (finding 162); phase 2 shortens bridge-type credentials |

Group sessions act as the group, which is the authority of group spaces, so a closed group space still admits them. This is what "projects only its authority row" means; see Open questions in the report.

## Global Constraints

- House style is `.claude/rules/go-conventions.md`: typed IDs, no values in `context`, handle or return an error (not both), no type assertions, constructors take interfaces.
- New Go APIs are written test-first with the `go-tdd` skill.
- The flag is general: no bridge type, table or package is named in any code this plan writes. It lives on the `spaces` row, never in `bridge_spaces`.
- A closed space's grant rows are exactly `(space, "*", user, <authority>)`; no other `space_grants` row and no `space_write_blocks` row. `role_assignees` is not touched by closing.
- Only `access.Projector` writes grant rows (access plan constraint). `spaces.Store.SetSpaceClosed` is called only by `(*access.Projector).SetClosed`; that method is called only by trusted host Go code. No XRPC method, lexicon field or `pear run` task sets or exposes the flag.
- Opening and closing change no record, policy, member list, space `Rev` or event-log row.
- A space deleted while closed and recreated at the same URI is a new space and starts open.
- `ProjectAll` truncates the three access tables only; the flag is an input and survives a rebuild.
- Anything that takes a lock gets a Postgres test; SQLite hides lock-order bugs (finding 150). Tests assert behaviour, never index or constraint names (finding 277).
- Start Postgres: `pg_ctlcluster 16 main start`. Postgres runs: `export HABITAT_TEST_PGURL='postgres://habitat:habitat@localhost:5432/habitat_test?sslmode=disable'` then `go test -count=1 ./internal/<pkg>/`; SQLite runs: `env -u HABITAT_TEST_PGURL go test -count=1 ./internal/<pkg>/`. Postgres tests use `keyvaltest.NewDB(t)` and skip under `testing.Short()`.
- Migrations, from `cmd/pear`: `export ATLAS_POSTGRES_DEV_URL='postgres://habitat:habitat@localhost:5432/atlas_dev?sslmode=disable&search_path=public'`; `mkdir -p .atlas && go run ./schema postgres > .atlas/postgres.sql && go run ./schema sqlite > .atlas/sqlite.sql`; `atlas migrate diff --env sqlite space_closed && atlas migrate diff --env postgres space_closed`. Check: for each env, `atlas migrate validate --env $env` and `atlas schema diff --env $env --from "file://migrations/$env?format=goose" --to "file://.atlas/$env.sql"` prints nothing.
- Format: `golangci-lint fmt -d ./internal/... ./cmd/...` exits 0. Lint: `golangci-lint run ./internal/spaces/... ./internal/access/... ./internal/spacepolicy/... ./internal/search/... ./internal/pearserver/...`.
- Commit after each task, `area: sentence` form. This plan targets a fresh branch from main; the bridges test branch (PR #1838) is a reference only and nothing is merged from it.

## Review Focus

1. **A member-list write racing a close on Postgres.** A memberspace member write does not touch the `spaces` row, so without a lock the projector in that transaction can read "open" and insert member rows after the close deleted them. Expected: whichever commits last, the stored rows equal a fresh rebuild. Pinned in Task 2 (`TestProjectorPostgres_CloseRacesMemberWrite`).
2. **A rebuild after closing.** An operator runs `pear run reproject-access`. Expected: closed spaces stay closed. Pinned in Task 2 (`TestProjector_ProjectAllKeepsClosed`).
3. **Access changes made while a space is closed.** A policy save, member write or relation record lands while closed. Expected: no grant leaks while closed, and every change is there on reopen. Pinned in Task 2 (`TestProjector_ChangesWhileClosedApplyOnReopen`).
4. **A member of a memberspace or atgrp space reads after the close**, including over an open subscribe stream and an anonymous read of a public space. Expected: denied, the same answer a stranger gets. Pinned in Task 3 (`TestAuthorize_ClosedDeniesAllButAuthority`) and Task 4 (`TestClosedSpace_EveryReadPathDenies`).
5. **Search after a close.** Expected: the close commits a refresh job with it, and once it runs the space's documents have no audience but the authority; a space that grants to the closed space is refreshed too. Pinned in Task 4 (`TestClosedSpace_SearchAudienceFollows`).

---

## File Structure

| Path | Responsibility |
| --- | --- |
| `internal/spaces/store.go` | `space` model gains `Closed` |
| `internal/spaces/closed.go` (new) | `SetSpaceClosed`, `IsSpaceClosed` |
| `internal/spaces/closed_test.go` (new) | store behaviour of the flag |
| `cmd/pear/migrations/{sqlite,postgres}/<ts>_space_closed.sql` (generated) | the column, both dialects |
| `internal/access/projector.go` | `syncSpace` reads the flag under a row lock; `(*Projector).SetClosed` |
| `internal/access/closed_test.go`, `closed_pg_test.go` (new) | projector and queries on closed spaces; Postgres races |
| `internal/spacepolicy/policy.go`, `enforcer.go` | `DenyClosed`; `PolicySource.IsSpaceClosed`; the check in `Authorize` |
| `internal/spacepolicy/memberspace/manager/manager.go` | `IsMember` honours the flag |
| `internal/pearserver/closed_space_test.go` (new) | every read path, and search, on a closed space |
| `internal/pearserver/testutil/server.go` | exposes the server's projector |
| `internal/access/doc.go` | the closed rule, who may set it, the stated limits |

Nothing is ported from PR #1838: its gate (`internal/spacepolicy/gate.go`, `internal/bridge/gate.go`) is replaced, not carried over.

---

### Task 1: The `closed` column on the spaces row

**Files:**
- Modify: `internal/spaces/store.go` (`space` model)
- Create: `internal/spaces/closed.go`, `internal/spaces/closed_test.go`
- Create: generated `cmd/pear/migrations/sqlite/<ts>_space_closed.sql`, `cmd/pear/migrations/postgres/<ts>_space_closed.sql`, updated `atlas.sum` in both

**Interfaces:**
- Consumes: access Task 2 `spaceevents.Dispatcher`, `PolicyChanged{Space}`.
- Produces:
```go
// internal/spaces, on the space model:
Closed bool `gorm:"not null;default:false"`

// SetSpaceClosed sets the space's closed flag. It locks the space row
// (SELECT ... FOR UPDATE) before reading it, and when the value changes it
// emits PolicyChanged in the same transaction, so the access projector
// re-projects the space there. Setting the current value emits nothing.
// Missing or deleted space: ErrSpaceNotFound. Call it only through
// access.Projector.SetClosed.
func (s *Store) SetSpaceClosed(ctx context.Context, uri habitat_syntax.SpaceURI, closed bool) error

// IsSpaceClosed reports the flag; ErrSpaceNotFound for a missing space.
func (s *Store) IsSpaceClosed(ctx context.Context, uri habitat_syntax.SpaceURI) (bool, error)
```

- [ ] **Step 1: Write the failing tests** in `closed_test.go`, with a sync listener on `PolicyChanged` that records events:

```go
func TestStore_NewSpaceIsOpen(t *testing.T)            // CreateSpace → IsSpaceClosed false
func TestStore_SetSpaceClosedRoundTrip(t *testing.T)   // true → IsSpaceClosed true; false → false
func TestStore_SetSpaceClosedEmitsOnChangeOnly(t *testing.T)
// close → 1 PolicyChanged{Space}; close again → still 1; open → 2
func TestStore_SetSpaceClosedChangesNoData(t *testing.T)
// space with records in two repos: close and reopen → policy JSON, space Rev, ListRepoOps pages
// and ListEvents rows all equal to before
func TestStore_SetSpaceClosedNotFound(t *testing.T)    // never-created URI and a deleted space → errors.Is ErrSpaceNotFound
func TestStore_RecreatedSpaceIsOpen(t *testing.T)      // create, close, DeleteSpace, CreateSpace same URI → false
func TestStore_SetSpaceClosedRollsBack(t *testing.T)   // SetSpaceClosed through WithTx(tx), tx rolled back → false, no event committed
```

- [ ] **Step 2: Run** `env -u HABITAT_TEST_PGURL go test -count=1 ./internal/spaces/ -run 'SpaceClosed|NewSpaceIsOpen|RecreatedSpaceIsOpen'`. Expected: FAIL, `SetSpaceClosed` undefined.
- [ ] **Step 3: Implement** the field and both methods in `closed.go`. `SetSpaceClosed` runs in `s.db.Transaction` (a nested savepoint inside a caller's transaction), locks with `clause.Locking{Strength: "UPDATE"}` as `getSpacePolicy(lock=true)` does, and emits through the store's dispatcher. It does not touch `Rev`.
- [ ] **Step 4: Run** the same tests on SQLite and with `HABITAT_TEST_PGURL` set. Expected: PASS both.
- [ ] **Step 5: Generate the migration** with the Global Constraints commands (name `space_closed`). Expected: one `ALTER TABLE` adding `closed` boolean not null default false per dialect; existing rows read false. Run the migration check. Expected: validate OK, no drift either dialect.
- [ ] **Step 6: Run** `go test -count=1 ./cmd/pear/migrations/` (SQLite). Expected: PASS.
- [ ] **Step 7: Commit** `spaces: a closed flag on each space`.

---

### Task 2: The projector honours the flag

**Files:**
- Modify: `internal/access/projector.go`
- Create: `internal/access/closed_test.go`, `internal/access/closed_pg_test.go`

**Interfaces:**
- Consumes: Task 1 `SetSpaceClosed`, `IsSpaceClosed`; access Task 5 `Projector`, `syncSpace`, `ProjectAll`, `Listen`; access Task 6 `Queries`; access Task 4 `Registry.WithTx`, `Grants`, `WriteBlocked`.
- Produces:
```go
// SetClosed closes or opens space inside tx and re-projects it there: a
// closed space projects only its authority row. AccessChanged is emitted in
// tx when the space's rows changed. Missing or deleted space:
// spaces.ErrSpaceNotFound. Trusted host code only; no XRPC reaches it.
func (p *Projector) SetClosed(ctx context.Context, tx *gorm.DB, space habitat_syntax.SpaceURI, closed bool) error
```
- `SetClosed` is `p.spaces.WithTx(tx).SetSpaceClosed(ctx, space, closed)`; the projection follows through the projector's own `PolicyChanged` listener. It is the spec's `access.SetClosed` with the projector as receiver, since it needs the projector's store.
- `syncSpace` changes in two ways. First, before reading any input it reads the space row's `closed` with `SELECT ... FOR UPDATE` (Postgres; SQLite has one writer). Every re-projection of a space then runs one at a time, including the member-list write, which does not otherwise touch the `spaces` row (Review Focus 1). Lock order: repo lock, then space row, then member rows and grant rows. This matches `setGroupSpacePolicy` and the write path. Second, when the space is closed the desired rows are the authority row alone, with no write blocks, and `Grants` is not called.
- `ProjectAll` goes through `syncSpace`, so it keeps closed spaces closed. It never writes `spaces.closed`.

- [ ] **Step 1: Write the failing tests** in `closed_test.go`, using a real spaces store, registry, memberspace store and projector. Each test runs on SQLite, and on Postgres when `HABITAT_TEST_PGURL` is set. `AccessChanged` is counted by a sync listener.

```go
func TestProjector_ClosedProjectsAuthorityOnly(t *testing.T)
// memberspace {a: read, b: read+write, d: write false}, publicRead, publicWrite; atgrp space granting
// role member read and publicRead: SetClosed(true) → each space's space_grants rows are exactly
// [(space, "*", user, authority)]; space_write_blocks empty for the memberspace; role_assignees unchanged
func TestProjector_SetClosedEmitsAccessChanged(t *testing.T)
// memberspace with a member: close → 1; close again → 1; open → 2. personalspace: close → 0 (rows unchanged)
func TestProjector_ReopenRestoresExactly(t *testing.T)
// snapshot rows of both spaces above; close; open → rows equal the snapshot; policy, member list,
// space Rev and ListEvents unchanged
func TestProjector_ChangesWhileClosedApplyOnReopen(t *testing.T)
// closed memberspace: PutMember(e), SetSpacePolicy(publicRead on), a userRelation in a closed
// relationspace → rows stay authority-only and AccessChanged count unchanged; open → rows include
// e, the public row and the relation's row
func TestProjector_ProjectAllKeepsClosed(t *testing.T)
// one open and one closed memberspace; snapshot; truncate the three tables; ProjectAll →
// rows equal the snapshot (closed one authority-only); IsSpaceClosed still true
func TestProjector_CreateAndCloseInOneTx(t *testing.T)
// CreateSpace and SetClosed(true) in one tx; before commit, Queries (no tx) sees no rows;
// after commit, authority row only
func TestProjector_SetClosedRollsBack(t *testing.T)
// SetClosed(true) in a tx that is rolled back → rows and flag unchanged; Drain → no search/dispatch job for it
func TestProjector_SetClosedNotFound(t *testing.T)    // errors.Is spaces.ErrSpaceNotFound
func TestQueries_ClosedSpace(t *testing.T)
// closed memberspace with member a and publicRead: Check(a, read) false; Check(stranger, read) false;
// Check(authority, manage:delete) true; ListSpaces(a, read, nil) excludes it; ListSpaces(authority, read, nil)
// includes it; ListSubjects(space, read) = [authority]; Audience = {Public: false, Users: [authority], Roles: none}
func TestQueries_ClosedSubjectSpace(t *testing.T)
// relationspace B grants read to S#read; S is a closed memberspace with member a: Check(a, read, B) false;
// Check(S's authority, read, B) true; Downstream(S) contains B; Audience(B) has no a
```

- [ ] **Step 2: Write the failing Postgres tests** in `closed_pg_test.go` (skip under `-short` or with no `HABITAT_TEST_PGURL`). Each runs 20 rounds. In each round two goroutines start together on a barrier, and each round asserts that both calls returned nil (no deadlock, `40P01`) and that the space's stored rows equal what a rebuild produces (copy the rows, truncate and `ProjectAll` in a scratch transaction that is rolled back, compare).

```go
func TestProjectorPostgres_CloseRacesMemberWrite(t *testing.T)
// A: memberspace.Store PutMember(new DID); B: SetClosed(true) → rows == [authority]; then
// A: PutMember(new DID) racing B: SetClosed(false) → rows contain every member put so far
func TestProjectorPostgres_CloseRacesPolicyChange(t *testing.T)
// A: SetSpacePolicy toggling publicRead; B: SetClosed toggling → rows equal the rebuild
func TestProjectorPostgres_CloseRacesRelationWrite(t *testing.T)
// relationspace: A: PutRecord userRelation(new DID) by the authority; B: SetClosed toggling
```

- [ ] **Step 3: Run** `env -u HABITAT_TEST_PGURL go test -count=1 ./internal/access/ -run 'Closed'` and the same with `HABITAT_TEST_PGURL` set. Expected: FAIL, `SetClosed` undefined.
- [ ] **Step 4: Implement** `SetClosed` and the two `syncSpace` changes.
- [ ] **Step 5: Run** both commands again, then the whole package on both dialects. Expected: PASS. The access plan's existing projector and query tests are unchanged and pass.
- [ ] **Step 6: Commit** `access: a closed space projects only its authority row`.

---

### Task 3: The enforcer denies a closed space

**Files:**
- Modify: `internal/spacepolicy/policy.go` (`DenyClosed`), `internal/spacepolicy/enforcer.go` (`PolicySource`, `Authorize`), `internal/spacepolicy/enforcer_test.go` (its fake source)
- Modify: `internal/spacepolicy/memberspace/manager/manager.go` (`IsMember`), its test
- Modify: every other `PolicySource` fake (`grep -rn "GetRawSpacePolicy(ctx" --include=*_test.go internal`)

**Interfaces:**
- Consumes: Task 1 `IsSpaceClosed`.
- Produces:
```go
// internal/spacepolicy
const DenyClosed DenyReason = "Closed"

type PolicySource interface {
	GetRawSpacePolicy(ctx context.Context, uri habitat_syntax.SpaceURI) (json.RawMessage, error)
	IsSpaceDeleted(ctx context.Context, uri habitat_syntax.SpaceURI) (bool, error)
	// IsSpaceClosed reports whether only the space's authority may act on it.
	IsSpaceClosed(ctx context.Context, uri habitat_syntax.SpaceURI) (bool, error)
}
```
- `Authorize` order becomes: (1) deleted/missing as today; (2) authority allowed; (3) host-only denied; (4) **closed → `Deny(DenyClosed)` for every action and every actor, anonymous included**; (5) `Config.Check`. The flag is read through the `PolicySource` the enforcer already holds, so nothing is wired and there is no construction-order hazard (finding 79). A read error is returned (fails closed).
- `Manager.IsMember` returns false for a closed space unless `did` is the authority. The manager's `Spaces` interface (`manager.go`) gains `IsSpaceClosed(ctx, uri habitat_syntax.SpaceURI) (bool, error)`, which `*spaces.Store` already satisfies.
- Handlers already map a denied decision to the stranger's answer, so the reason is not shown to callers. Do not add a distinct status (finding 114).

- [ ] **Step 1: Write the failing tests.**

```go
// internal/spacepolicy
func TestAuthorize_ClosedDeniesAllButAuthority(t *testing.T)
// real policies, fake source with closed = true. Table: memberspace member (read, write), memberspace
// publicRead with AnonymousActor, atgrp role holder (read), managedspace, relationspace → Allowed false,
// Reason DenyClosed, err nil. Authority: read, write, manage → Allowed true
func TestAuthorize_ClosedSourceErrorFailsClosed(t *testing.T) // IsSpaceClosed error → error returned, no decision
func TestAuthorize_DeletedBeatsClosed(t *testing.T)           // deleted and closed → ErrSpaceDeleted
func TestAuthorize_OpenUnchanged(t *testing.T)                // closed = false → the existing table's decisions unchanged
// internal/spacepolicy/memberspace/manager
func TestManager_IsMemberFalseWhenClosed(t *testing.T)        // member b: true; close; false; authority still true; reopen; true
// internal/access (extends the access plan's parity test)
func TestQueries_ParityClosed(t *testing.T)
// TestQueries_Parity's table with every space closed: Queries.Check/CheckWrite == Enforcer.Authorize(...).Allowed
```

- [ ] **Step 2: Run** `env -u HABITAT_TEST_PGURL go test -count=1 ./internal/spacepolicy/... ./internal/access/`. Expected: FAIL, `DenyClosed` and `IsSpaceClosed` undefined on the fakes.
- [ ] **Step 3: Implement** the constant, the interface method, the check in `Authorize`, `IsMember`, and the fakes (return false unless the test sets it).
- [ ] **Step 4: Run** `go test -count=1 ./internal/spacepolicy/... ./internal/access/ ./internal/authn/... ./internal/spacestream/... ./internal/pearserver/...` on SQLite. Expected: PASS, with existing assertions unchanged.
- [ ] **Step 5: Commit** `spacepolicy: a closed space admits only its authority`.

---

### Task 4: Every read path and search follow a close

Runs after access Tasks 7 and 8 are on main.

**Files:**
- Create: `internal/pearserver/closed_space_test.go`
- Modify: `internal/pearserver/testutil/server.go` (field `Access *access.Projector`, the projector `cmd/pear/components.go` builds)
- Modify: `internal/access/doc.go`

**Interfaces:**
- Consumes: Task 2 `(*Projector).SetClosed`; access Task 7 `WaitForSearch`, `search_refresh_access`; access Task 8 handlers on `Queries`.
- Produces: `TestServer.Access *access.Projector` (tests close spaces through it inside `db.Transaction`).

- [ ] **Step 1: Write the failing path test.** Seed a memberspace M (authority alice, member bob read, publicRead) holding one record and one blob, and an atgrp space G that grants the `member` role read, where bob holds `member`. Bob opens a subscribe stream on M before the close. Close M and G via `Access.SetClosed` in one transaction each. For each row of the table, assert that bob's response equals the response of a stranger (carol) on an open private space: same status and same error name. Assert alice's response succeeds.

```go
func TestClosedSpace_EveryReadPathDenies(t *testing.T)
// table, each on M and G:
//   com.atproto.space.getRecord, listRecords, getBlob, listBlobs, getRepo, getLatestCommit, listRepoOps,
//   getSpace, listWriters, exportSpaceMeta, authorizeSpaceSync
//   network.habitat.space.getSnapshot
//   space credential issuance (the handler in space_credential.go), with bob's delegation token and with none
//   network.habitat.relationship.checkUserRelation (access read) → false
//   network.habitat.relationship.listRelatedSpaces (bob, read) → M and G absent; alice → present
//   network.habitat.relationship.resolveRelations (M, read) → [alice]
//   com.atproto.memberspace.listMembers on M, as bob
//   the MCP read tool (mcpserver tools.go) on M
// stream: a record written to M by alice after the close is not delivered to bob's open stream;
// one written to an open space is
func TestClosedSpace_ReopenRestoresEveryPath(t *testing.T)
// reopen M and G → the same table answers as before the close; records and blob unchanged
func TestClosedSpace_GroupSessionStillReads(t *testing.T)
// a group session for G's group (authorized by an admin) reads G while closed: the authority is admitted
```

- [ ] **Step 2: Write the failing search tests** in the same file, using the Meilisearch harness the existing pearserver search tests use; they skip as those do without `HABITAT_TEST_MEILISEARCH_URL`. Also add a harness-free test in `internal/search/jobs_test.go` that uses the real dispatcher, projector and `Queries`, and a fake `Index`:

```go
// internal/pearserver
func TestClosedSpace_SearchAudienceFollows(t *testing.T)
// bob finds M's record through searchRecords; close M; WaitForSearch → bob finds nothing, alice
// finds it; relationspace B granting read to M#read: its record is gone for bob too; reopen;
// WaitForSearch → bob finds both again
// internal/search
func TestQueue_CloseRefreshesAudience(t *testing.T)
// close a memberspace; Drain → one search_refresh_access job for it; run RefreshAccess → the fake index's
// SetSpaceAccess got Access{Public: false, Users: [authority], no CommunityRoles} for the space
```

- [ ] **Step 3: Run** `env -u HABITAT_TEST_PGURL go test -count=1 ./internal/pearserver/ ./internal/search/ -run 'Closed'`. Expected: FAIL to compile, `TestServer.Access` undefined.
- [ ] **Step 4: Add `TestServer.Access`.** Run again. Expected: PASS. A row that still answers for bob is a path missing from the "Read paths" table. Route it through `Enforcer.Authorize` or `Queries` and add it to the table; never special-case closed in a handler.
- [ ] **Step 5: Write `doc.go`.** Add a paragraph with four points. A closed space projects only its authority row, and `Authorize` denies everyone else. The flag lives on the `spaces` row and survives `reproject-access`. Only trusted host code calls `Projector.SetClosed`. The stated limits are issued space credentials until expiry, `listSpaces` URIs, and group sessions acting as the authority.
- [ ] **Step 6: Verify who can set the flag.** `grep -rn "SetClosed\|SetSpaceClosed" --include=*.go internal cmd | grep -v _test.go` prints only `internal/spaces/closed.go` and `internal/access/projector.go`. `grep -rln '"closed"' lexicons/` prints nothing.
- [ ] **Step 7: Run everything.** `go test -count=1 ./internal/... ./cmd/pear/...` on SQLite, then `./internal/spaces/ ./internal/access/ ./internal/jobs/` with `HABITAT_TEST_PGURL`, then the migration check, format and lint from Global Constraints. Expected: PASS, no drift, 0 lint issues.
- [ ] **Step 8: Commit** `access: closed spaces on every read path and in search`.

---

## If the access tables are not ready

If the bridge has to start before access Tasks 4-8 land, the fallback is the test implementation's enforcer gate. It is described here so the owner can choose; this plan has no tasks for it.

- **What it is (PR #1838).** `internal/spacepolicy/gate.go` defines `Gate` (`Blocked`, `Closed`, `BlockedAmong`, `PublicReaders`), `DenyGated`, and `(*Enforcer).WithGate(g) *Enforcer`. `Enforcer.Authorize` asks `Gate.Blocked` after the authority and host-only rules. `Enforcer.Readers` returns the authority alone when `Gate.Closed` is true, and drops the users `BlockedAmong` returns. `Enforcer.Gated` and `Ungated` serve the read paths that bypass `Authorize`. `internal/bridge/gate.go` implements the gate from `bridge_spaces` and the connection row (suspended, state not active), from group membership, and from membership-stamped member grants.
- **What the simplified design would keep of it.** Only `Closed`: no members-only rule, no membership stamps, and no `PublicReaders`, since S3-S5 drop them. Task 1's column and Task 3's `Authorize` check do not depend on the access tables and could serve as that `Closed`.
- **What it costs, from the findings.**
  - Every OpenFGA-backed path has to ask the gate separately: `authn` `holdsRole`, `relationship.checkUserRelation`, `listRelatedSpaces`, `resolveRelations` and `resolveSpaces` (findings 47, 114).
  - Search reads `Enforcer.Readers` but is refreshed only by relation-record writes and an in-memory queue. A close therefore needs its own re-index trigger, and search needs a check at query time (findings 13, 109, 152, 240, 241).
  - `WithGate` returns a copy, so wiring order becomes load-bearing (finding 79).
  - Listing readers needs a batch form (findings 52, 113).
  - When the access tables do land, every one of these paths has to be revisited (finding 239).
- **When to choose it.** Only if access Tasks 4-8 are far off. Every path listed above would then also have to be pinned by a test like Task 4's.
