# Bridges: findings from the test implementation

Issues found while building the bridges design, to fold back into the
plans. Each entry: what we found, where, and what the plan should say.

## Before any code

1. **The plan assumes `moon` and Docker.** Neither is needed for the Go
   work, but the plan's commands (`moon run :format`, `pear:migration-diff`)
   need plain equivalents for an environment without them.
2. **`ConfigError` has a remedy and nowhere to store it.** Task 4's
   `Connection` needs a `SuspendRemedy` column.
3. **Task order.** Task 7's `Deps` names `Resolver`, which Task 8 defines.
   The type moves to Task 7.
4. **`k.SliceDone()` has no input.** `NewKit` takes one deadline; a full
   crawl needs a second, shorter one. Added `Kit.WithSliceDeadline`.
5. **`CreateConnection` cannot set the access mode.** The conformance
   suite needs it; added an options argument.
6. **`TestAdminTokenDoesNotReadBridgedSpace` pins existing behaviour**, so
   it does not fail first.
7. **`testutil.NewDB` is SQLite only.** The plan says to run store tests
   on both dialects through it. Only `keyvaltest` (used by `internal/jobs`)
   switches to Postgres, by `HABITAT_TEST_PGURL`; everything else that
   wants Postgres starts a container. Tasks that say "both dialects" need
   to name the helper they mean.
8. **Lexicon codegen is not clean on main.** Running it writes six
   untracked files under `api/habitat` for lexicons whose Go was never
   committed, so Task 3's "no diff elsewhere" cannot hold. Commit only the
   bridge files.
9. **Format from the repo root walks `external/`.** With the new
   submodules it reports a large unrelated diff; pass explicit paths.

## Phase 1, tasks 1-4

10. **Task 3 left lexicon details open**: byte limits beside grapheme
    limits (`title`, `name`), whether `author` is inline or a ref, and
    which of its fields are required. Built as: 5120-byte limits,
    `defs#author` with `externalId` and `name` required. A source with no
    display name then cannot stamp an author, so the kit must omit the
    author in that case or `name` must become optional.
11. **Task 4 did not give primary keys**, or say that `GrantsForMember`
    and `Grantees` filter by group through a join on `bridge_connections`
    (grant rows carry no group). Built with composite keys and the join.
12. **Store queries have no Postgres test.** With `testutil.NewDB` SQLite
    only, the bridge store's raw SQL (a quoted `"group"` column) is checked
    on Postgres by inspection and by the migration alone. The plan should
    add a Postgres-capable test helper for `internal/bridge`.

## Phase 1, tasks 5-6

13. **The search index is a second copy of who can read.**
    `internal/search/indexer.go` stores `Enforcer.Readers` on each indexed
    document and recomputes it only when a permission record is written.
    The gate changes the answer without any write: suspending or resuming
    a connection, and a member leaving the group, do not re-index. The
    design never mentions search. It needs a decision: keep bridged spaces
    out of pear's search index, or have the host re-index a connection's
    spaces on suspend, resume and membership change, and check that search
    results are authorized again at query time.
14. **`Readers` is gated only when a space is closed.** For an open
    bridged space it returns the policy audience with no membership
    filter, so a leaver's grants stay in the audience until the watchdog
    removes them (up to 5 minutes). `Authorize` does block them at once.
15. **The gate ignores the ledger state.** A space still `creating` or
    already `deleting` is not blocked. Ruled: block anything not `active`.
16. **`atgrp.Store.IsMember` already fits** the gate's `Memberships`
    interface; the plan named `GetMembership`, which returns a record.
17. **Skipping bridged spaces in the group-wide walks removes two
    checks.** `visitGroupPolicies` also backs `ErrRoleInUse` and the
    default-role grant check. With bridged spaces skipped, an admin could
    delete a connection's role while a bridged policy still names it, then
    recreate the id and inherit read. More directly: nothing in the plan
    stopped an admin from assigning a `bridge-…` role to a member through
    an ordinary membership write, which grants read on every space that
    role covers. Fix: the `bridge-` role-id prefix is reserved for the
    host. Group sessions cannot create, change or delete such roles, add
    or remove them on memberships, list them in `canAssign`, or grant
    them in other spaces' policies. This belongs in the design's host
    rules.
18. **Task 6 also had to deny `RemoveFromRepo`** for group sessions on
    bridged spaces; the plan listed only `WriteRepo` and manage.
19. **Per-member writer reconciliation still walks bridged spaces**
    (`ReconcileMemberWriters`). It is correct but is a third group-wide
    walk the scale section missed.

## Phase 1, task 7 (kit core)

20. **Not every write can join the kit's transaction.** The plan's rule
    "every writing call is one transaction whose first statement is the
    fence check" holds for the SQL stores but not for OpenFGA tuples
    (`perms.Store`) or the spaces notifiers. A grant that rolls back can
    leave a reader tuple behind. The design must say how the kit handles
    this: write tuples last, and reconcile tuples against `bridge_grants`
    in the watchdog.
21. **`manager.WithTx` did not rebind its spaces store**, so a member-list
    write inside another transaction deadlocked on SQLite. Fixed in its
    own commit; this was an existing bug the kit exposed.
22. **`Deps.Members *manager.Manager` is an import cycle**
    (migrations → bridge → manager → perms). It became a function that
    returns a small `MemberLists` interface for a transaction.
23. **The plan did not stop a connector passing a policy that grants
    write** (a public-write policy, or a role grant with write). The kit
    now refuses these with `ErrWriteGrant`; the "read only" constraint
    needs to name policies as well as grant calls.
24. **One key, two space types.** The plan did not say what happens when
    a connector reuses a key with a different space type. Built: refused.
25. **`Delete` goes through `Lifecycle` and `atgrp.Store`**, not
    `spaces.Store.DeleteSpace`, so policy state is discarded too.
