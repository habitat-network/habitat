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
26. **`NotifySpaceDeleted` fires before the kit's transaction commits.**
    A `Delete` that then rolls back, or a retry that finishes a deletion
    and recreates the same space, tells syncers to purge a space that
    still exists. Notifications from kit writes need to be deferred to
    after commit.
27. **Two jobs of one connection can race on `Spaces.Create`** for the
    same key (access and content both run); the loser gets a duplicate-key
    error and recovers on retry. The plan's per-connection lock makes this
    rare, but `Create` should treat the conflict as "already exists".
28. **The fence must not take locks that invert the group lock order.**
    The real fence (Task 10) may only read `bridge_connections`.

## From writing the phase 2-7 plans

Decisions the planners had to make that the design does not settle. They
are built as written below unless changed.

29. **No phase lets an admin create a connection.** The admin XRPC
    methods and the `bridge.connection` record were homeless; they are in
    the Slack plan's first task.
30. **Space credentials are already 10 minutes** for every space
    (`utils.DefaultSpaceCredentialTTL`). Phase 2 only has to enforce it
    for bridge types; the design's "stated limit" overstates the work.
31. **Membership and link changes are caught by a write observer inside
    the write's transaction.** It does not see remote sync, repo import or
    whole-space deletes; the watchdog is the backstop.
32. **The resolver has no connection argument**, so mapping a source
    account to an email is the connector's job.
33. **One link per identity; the newest wins.** A second member who signs
    in to the same source account takes the link over.
34. **`listSpaces` refuses group sessions and space credentials.**
35. **A stream gets a read-only kit** and cannot refresh credentials; it
    only feeds the event inbox.
36. **Rate-limit pauses are shared across processes; token budgets are
    not.**
37. **Slack: the space type never changes** when a channel goes from
    public to private; only the policy does. An app that asked for one
    type will not see the other kind.
38. **"Nobody" keeps the current policy kind** (no grants, or an empty
    member list) instead of switching to personalspace as the design says.
39. **Drive uses relationspace for every scope**, not memberspace as the
    design's table says, so any scope can be a parent. Finding the spaces
    a member can read through parents is then a recursive query, which
    breaks the bounded-query promise of `listSpaces`.
40. **GitHub trusts SAML name ids as emails by default.** Access cadence
    is 60 minutes for GitHub and Drive, so a revocation with no event can
    take about 70 minutes.
41. **A scope that returns 404 is deleted only after two prunes.**
42. **Notion: undeclared roots are not ingested at all**; claims are
    written by the host into the group's identity space; an `admin` link
    cannot replace a proven one.
43. **Each customer creates their own Slack and GitHub app**, by manual
    steps.
44. **Host additions that surfaced only in connector plans:**
    `KeepSpace`, `CountInSpace`, `KitItems.Keep`, `k.Tx` with a
    connector-owned table, a webhook-secret setting, a handshake receiver,
    and a `bridge_space_parents` table. The kit in the design is too
    small for real connectors by about this much.
45. **Not planned anywhere:** the admin UI, GitHub file contents, Drive
    `mirrorPublic` and text extraction from binaries, and role maps.
46. **No connector can be tested against its real service here.** Every
    plan lists the behaviours checked only against hand-written fixtures.

## Phase 1, task 8 (who can read)

47. **The gate does not cover every read path.** pear's relationship
    endpoints (`relationship_check_user_relation`,
    `relationship_resolve_spaces`, `relationship_list_related_spaces`) and
    `authn`'s `holdsRole` ask OpenFGA directly, not the enforcer. A
    suspended connection, or a member who left, is still reported as a
    reader there until the tuple is removed. The design's kill switch
    assumes one choke point; there are at least three. The host rules need
    to list every path, and each must consult the gate.
48. **A member-list grant takes two transactions**, not one: the ledger
    row commits first, then the list entry and its tuple. This is what
    keeps a crash from leaving access wider than the ledger. The plan's
    "one transaction" constraint is wrong for grants.
49. **`Put` and `Assign` skip someone who left the group between resolve
    and grant**, silently. Correct, but connectors cannot tell; the kit
    should report who was skipped.
50. **`Roles.Delete` leaves policies that grant the role.** The connector
    must re-policy those spaces first; the kit could refuse to delete a
    role still granted in the ledger.
51. **The 100-roles-per-member cap fails a whole sync job** when one
    member is at the cap. With connection roles per public Slack workspace
    this is unlikely, but a role per repository (GitHub) would hit it.
    Role-per-scope designs do not scale; the GitHub plan must use member
    lists for private repositories.
52. **`Enforcer.Readers` now drops users the gate blocks**, at a cost of
    two queries per reader for bridged spaces. A large channel makes the
    search indexer slow; the gate needs a batch form.

## Phase 1, task 9 (records)

53. **`ApplyWrites` on a transaction-bound store notifies before the
    outer transaction commits.** The kit needed a new
    `spaces.Store.WithDeferredNotifications`. This is an existing hazard
    for any caller that composes store writes in its own transaction.
54. **A resumable full crawl needs an open generation that survives
    jobs.** `BeginGeneration` became `(gen, resumed, err)` with an
    `EndGeneration`, stored in `bridge_state`. The plan's signature could
    not support slices.
55. **Orphaned blobs are never collected.** A blob uploaded before a
    write that then fails stays in the blob store. pear has no blob GC.
56. **"Blob over 5 MiB is skipped with a recorded failure" is split.**
    The kit returns `ErrBlobTooLarge`; recording the failure is the
    connector's job. The plan read as if the kit did both.
57. **Truncating to 1 MiB must measure the JSON form too**, and text that
    inflates in JSON (`<`, `&`) is currently cut too far. The plan only
    said "truncate to fit".
58. **The idempotence check trusts the item row.** A record removed
    behind the kit's back is not rewritten while its hash matches. Fine
    while only the kit writes bridged spaces; it depends on host rule 6.
59. **Kit state keys starting `cp/` and `kit/` are reserved**; connectors
    get an error for them.

## Phase 1, task 10 (host and jobs)

60. **A running job cannot re-insert itself under a unique key.** The
    plan had `bridge_full` re-insert itself at the end of each slice;
    River's uniqueness blocks that while the job runs. A slice that ends
    snoozes with zero delay instead, which puts it behind jobs already
    waiting. The fairness section should say "snoozes", and the test
    entry point returns that snooze, so callers loop until done.
61. **River's default unique states include `completed`**, which would
    block the next job of the same kind and connection for about a day.
    The states must be set explicitly.
62. **River rescues a job after one hour by default**, shorter than the
    plan's two-hour content deadline, so a long crawl would be run twice
    at once. `internal/jobs` needed a `WithRescueStuckJobsAfter` option.
63. **The lock value is also the fence token**, which is only safe if the
    clock never goes backwards. A separate random token would be safer.
64. **The kit reads the real clock**, so a test clock on the host does
    not move kit deadlines.
65. **"Removed" has no column**; it is stored as suspended with reason
    `removed`.
66. **Reconciling stale OpenFGA tuples in the watchdog is not built**
    (finding 20 still open).
67. **"Partial run" must be judged over the whole generation, not one
    job run.** The kit counts touches and failures in memory per job
    run, so with ten-minute slices only the last slice counts. A crawl
    whose first slice failed a third of its items would still sweep
    them. The plan must keep the counts with the generation (in
    `bridge_state`, or from `bridge_failures` rows written during it).
68. **Suspend and resume must not overwrite `removed`.** A job still
    running when a connection is removed can get a credentials error
    and re-mark the connection `credentials`; teardown then does
    nothing and the connection can be resumed. Both writes need the
    same condition `Enable` already has.
69. **A cancelled teardown is never retried.** Nothing re-inserts
    `bridge_teardown` once it is cancelled or runs out of attempts. The
    schedule should re-insert it for every connection marked removed.
70. **The heartbeat gives up on the first database error**, after which
    a healthy crawl is fenced and cancelled. It should stop only when
    the lock is really lost.
71. **The longer rescue delay applies to every job in pear**, not just
    bridge jobs, because River has one setting per client. A crashed
    notify or repo-update job would wait about three hours instead of
    one. A separate River client for bridges avoids this.
72. **Identity changes that arrive while a connection is suspended are
    dropped** and not replayed on resume. Resume should re-run the
    access pass (it may already, through the stale path; unchecked).

## Phase 1, task 11 (conformance suite)

73. **A connector cannot mark its own run partial.** The kit only
    derives it from failures and the deadline. The fake returns a
    snooze error instead. The kit needs `k.MarkPartial()` or similar.
74. **A connector learns the open generation only by calling
    `BeginGeneration`**, which writes. A read-only accessor is missing.
75. **Keeping an unreadable scope's items alive through a sweep has no
    kit support.** The connector must remember their ids in its own
    state and touch them. The kit should offer "touch everything in
    this scope".
76. **The kit cannot list who holds a connection role**, so a connector
    cannot diff role holders without its own copy.
77. **"Narrow first" is only observable for member lists.** A policy
    change is not a separate event the suite can order against content
    writes, so that half of the rule is untested.
78. **The crash test cuts between transactions only.** Writes that
    memberspace makes outside the transaction (finding 20) are never
    cut half-way, so that failure is not exercised.

## Phase 1, task 12 (wiring into pear)

79. **The gate cannot be installed "where the enforcer is constructed".**
    `WithGate` returns a copy and the hosted-policies constructor takes
    no gate, so the wiring reassigns the enforcer before anything else
    is given it. Anything built from the enforcer earlier would be
    un-gated; the order is now load-bearing and nothing enforces it.
80. **Bridge secrets share the PDS credential key.** The plan named no
    key source; the wiring reuses `--pds_cred_encrypt_key`. A dedicated
    key (and rotation) is undecided.
81. **`pearapp.App` needed a `Bridge` field**, a file the plan did not
    list.
82. **No test starts the queue with the bridge workers registered**, so
    the periodic schedule tick with an empty registry is untested
    outside CI's integration run.

## Phase 2 plan, checked against phase 1 as built (before execution)

The phase 2 plan was written before phase 1 existed. A scan against the
real code found 37 places where it assumes something different; the
plan-level issues are below. Items marked **decision** need the user.

83. A River job cannot be inserted before its worker is registered. Task
    3 inserts `bridge_link_changed`, but its worker arrives only in Task 5,
    so Task 3 must register a stub.
84. `spaces.Store.WithTx` copies fields one by one. Unless the new
    observer field is copied too, every membership write (all of which go
    through `atgrp`'s transaction-scoped store) is invisible to the observer.
    The plan does not mention this.
85. The observer's rule (type, key `self`, writer = authority,
    collection) also accepts a user's own `network.habitat.identity/self`. It
    must also check that the authority is a group. The plan's own test
    expects that check.
86. `ObservedOp` uses `MarshaledRecord`, which cannot be nil and cannot
    be read as JSON outside `spaces`. It should carry JSON.
87. Link-changed jobs are unique by args, so two changes to the same
    principal before the job runs make one job, not the two the test expects.
88. Repo import and repo clear go through the observed write path,
    contrary to Open Question 7, so importing a members space fires a join
    job per member. Reserving the link collection also makes `ImportRepo`
    refuse a group's identity repo, so migrating a group that has links
    fails. When `Rebuild` runs is still undecided.
89. Task 4 deletes `NewEmailDomainResolver`, which pear's wiring still
    uses until Task 10. The deletion belongs in Task 10.
90. The resolver's mint fallback calls `ResolveEmailIdentity`, which
    returns an identity already provisioned under another org. Without an
    extra check this links another org's account, breaking the "no cross-org
    minting" constraint.
91. Nothing gives the Host a `LinkStore`, which Tasks 5 and 6 both need.
    Add it to `Deps`.
92. The bridgetest Env must own the job queue and observer, because group
    setup writes memberships before any host exists. Today the host builds
    its own queue.
93. The conformance suite has no way to run queued jobs. It needs a drain
    helper that also deletes the rows; otherwise later identical jobs are
    swallowed. Its people do not include Eve.
94. keyval has no test clock. Link-flow expiry must be checked against
    the host clock.
95. **Design deviation:** the design says `oauth` links come from
    connecting an account through `mcpgateway`. The plan builds a separate
    per-connection sign-in flow. Needs the user's decision.
96. New member methods reach existing groups only through a new Go
    migration. The plan implies `GrantBuiltinMethods` alone does it.
97. The kit refuses changes between `org.atgrp.policy` and other policy
    kinds (phase 3), so Task 8's test that switches a space to memberspace
    cannot pass as written.
98. Task 8's scope check ignores that `ReadAccess` takes a context and
    returns an error. A group session is recognised by `Reader == group`, not
    by a missing field.
99. Task 8's handler needs `App.BridgeDiscovery`, which only Task 10
    creates. The pearserver test server has no bridge host at all, so Tasks 7
    and 8 must add one.
100. Credential verification does not require `iat`, so a bridge
    credential with no `iat` would escape the new lifetime check.
101. A leave job that runs after the member has already rejoined revokes
    grants a connector made after the rejoin. The plan's "re-admit" subtest
    hides this; the worker should re-check membership or the design should
    accept it.
102. The resolver writes a `domain` link for every newly resolved email,
    one repo write plus one job each, serialised on the group's identity
    repo. The first access sync of a large workspace does thousands of these.
103. Global Constraints say River tests need Postgres. River runs on
    SQLite, and bridgetest already switches dialect, so the constraint is
    wrong.
104. Phase 1 Tasks 13 and 14 (in flight) edit the same kit and bridgetest
    files as phase 2 Tasks 5 and 8. Phase 2 must wait for them.
105. Task 5 asks for the fake connector to become an identity watcher. It
    already is one.
106. `listAccountLinks` returns a `connection` that link rows do not
    store.

## Phase 1, task 13 (hardening: access holes)

107. **Leave and rejoin within five minutes keeps bridge access.** The
    grant ledger has no per-member state; the gate checks group
    membership only, and grants are revoked by the watchdog every five
    minutes. A member who leaves and rejoins between two ticks keeps
    their old grants. Phase 2's membership observer (leave jobs) closes
    most of it; a full fix stores the membership's creation time on
    each grant and has the gate compare them.
108. **Search does not refresh readers when a space's policy changes,
    for any member-list space** (not only bridged ones). Removing a
    member does refresh it, because that deletes a relation record;
    setting a new policy does not. This is an existing gap outside the
    bridge work (`internal/search/indexer.go` `accessCollections`,
    `spacepolicy/lifecycle.go` `SetPolicy`).
109. **Search is not re-checked at query time**, so after a suspension
    bridged records stay searchable until the queued refresh runs.
110. **A bridged space with public read is indexed as public**, so
    anyone can find its records in search although the gate refuses
    non-members on read. "Public" for a bridged space has to mean "all
    members of the group" everywhere, or the kit must refuse it.
    **decision**
111. **The deferred-notification helper from task 9 only covered one
    store.** Lifecycle, groups and member lists each bind their own
    store to the transaction. It was replaced by a per-transaction
    registry.
112. **Tuple reconciliation is partial.** It covers reader tuples and
    member-list entries on active member-list spaces. Not covered:
    role assignments left without a ledger row (these give access to
    every space granting the role), tuples on spaces with no ledger
    row, and role-policy spaces. It also lists subjects for up to 50
    spaces per connection every tick; that cost was never budgeted.
113. **A batch gate needs a batch membership query**, which the groups
    store did not have; it is one query per 500 people, not constant.
114. **A gated caller gets 400 "space not found", not 403**, on the
    relationship endpoints; the plan said only "no".
115. **Most packages' "Postgres" test runs are still SQLite**; only the
    bridge test environment and the spaces package switch dialect.

## Phase 1, task 14 (kit gaps)

116. **"Public" on a bridged space now means the group's `member`
    role**, the only group-wide reader form search understands. A
    member without that role cannot find public bridged records in
    search (fails closed). A real "every member" principal in search is
    missing. **decision** (see 110)
117. **Granting access tells search nothing.** Only narrowing calls
    notify it. Someone granted later through a member list cannot find
    the space's existing records in search until something else
    refreshes the space.
118. **A partial access sync must not count as fresh.** It no longer
    stamps the synced time or lifts a stale suspension, but it does
    record that it ran, so the schedule does not retry every tick. The
    plan covered only content runs.
119. **The kit must load the saved failure count before the connector
    runs**, or `Partial()` inside a later slice ignores earlier slices.
120. **`TouchScope` needs an open generation** and fails without one
    (`ErrNoOpenGeneration`). `Generation` returns the last generation
    begun when none is open.
121. **"A partial run deletes no space" is hard to test generally.**
    The subtest only bites when the harness's failure pattern happens
    to hit the right scope.
122. **The check for stray or half-created ledger rows after a crash
    has no failing variant**: the kit repairs them on the next create,
    so no fake could be made to leave one.
123. **Harness is an interface, so new suite options must be optional
    interfaces** (`MaxCutter`), or every connector's harness breaks.
124. **Reader-change notices to search are a second deferred channel**
    beside record notifications; both are held until commit in
    `Kit.write`, separately.
125. **The pull request conflicted with main for most of phase 1**
    (main added its own `Lifecycle.WithTx`), so CI and the integration
    test did not run after the sixth task. Long-running branches need
    main merged at every task boundary.
126. **A partial full crawl must end its generation.** The plan kept the
    generation open after a partial crawl so the next one could resume,
    but the failure count was reset, so the resumed crawl could finish
    "clean" and sweep items the partial attempt never reached. A
    partial end now closes the generation without sweeping and clears
    the crawl's checkpoints; the next crawl starts over. Resuming is
    only for slices of one attempt.
127. **The periodic-job test is timing-sensitive.** It allows five
    seconds for two runs; on CI it timed out once on SQLite (River must
    win leadership before periodic jobs start). Tests of periodic jobs
    need a generous deadline or a way to force leadership.

## Phase 1, task 13 fix round (leave and rejoin)

128. **Each member grant now records the membership it was made
    under**, and the gate refuses a grant from an earlier membership.
    This closes finding 107 at read time. It needed membership records
    to carry a creation time that is never reused, so the groups store
    now stamps it from a strictly increasing clock (per process; two
    pear processes could in theory collide).
129. **Search still lists a rejoined member as a reader** of spaces
    granted under their old membership until something else changes
    those spaces' readers. The watchdog should revoke such grants and
    tell search.
130. **On a public bridged space a rejoined member is blocked by their
    own stale grant** until the connector grants again: narrower than
    intended, never wider.
131. **A group session or the group's service token could hold writer,
    manager or owner on a bridged space and set relations there.**
    Management calls were refused already; role checks now allow only
    "reader" on bridged spaces for every caller.
132. **An account can still create a space of a bridge type under its
    own DID.** Harmless (the gate blocks everyone but the owner) but it
    should be refused.
133. **Notification deferral depends on every store being built from
    one root spaces store.** Building the groups store from a second
    one silently turns deferral off; only the wiring order in pear
    guarantees it.
134. **The host must know which checkpoints belong to the full crawl**
    to clear them after a partial end, so connectors have to keep their
    full-crawl position under one host-defined name
    (`bridge.FullCrawlPass`). A connector that keeps it elsewhere is
    still resumed past what it skipped. The suite should check this.
135. **A scope that is always unreadable must be handled with
    `TouchScope`, not by marking the run partial**, or the connection
    never sweeps and re-crawls from the start every time.

## Phase 2, task 1 (identity lexicons)

136. **The lexicon generator emits no error constants**, so the error
    names declared in the new methods exist only as documentation;
    handlers must spell them by hand.
137. **The link record's schema cannot require a value per kind** (an
    email link with no address is schema-valid), and the record key
    format (a hash) cannot be expressed either. The store must
    validate both.
138. **Generated types for nested objects are untyped maps**, so later
    tasks need their own structs for a link's identity and attestation.

## Phase 2, task 2 (identity space)

139. **Importing a space bypasses "the host creates this type".** The
    space import handler creates whatever type the import names; a
    user could import an identity space (or a bridge-type space) under
    their own DID. Every "only the host creates this" rule needs the
    import path listed next to the create path.
140. **Role checks must also be closed for the identity space.** The
    group's own service token holds implicit owner on the group's
    spaces and could write relations on the identity space. The plan
    listed record, policy and space writes but not relations.
141. **The groups store's batch-write entry had no space-type guard at
    all** before this task; it now refuses the identity type, but a
    direct call on a bridge type is still accepted there (only the
    callers refuse it).

## Phase 2, task 3a (write observer)

142. **Records that arrive by remote sync are not seen by the write
    observer** (a separate write path). Fine while memberships and
    links are only written locally; a group hosted elsewhere would
    need its own hook.
143. **The observer also fires for batches written to spaces hosted
    elsewhere**, so every consumer must check the space's authority
    itself.
144. **One batch can touch the same record twice**; the observer sees
    both steps, and consumers that enqueue one job per record must
    expect that.
145. **Subagents on a different model put their own model name in the
    commit trailer** twice despite the written rule. The rule has to be
    in each dispatch, not only in the shared rules file, and the
    controller must check every commit before pushing.

## Phase 1, whole-branch review

The review found nothing that lets someone read bridged records the
source would not allow. It found six things to fix now (146-151, being
fixed) and a list to schedule before real connectors or search
indexing.

146. **Listing spaces handed every bridged space's address to any
    group session**, whatever its scopes, in one unbounded response.
    The plan closed the group-wide walks in the groups store but not
    this handler.
147. **The longer rescue delay was unnecessary.** River already leaves
    alone a job that is still inside its own timeout, so finding 62's
    premise was wrong; the override only delayed recovery of every
    other job and of a crashed connection (finding 71).
148. **The watchdog did its expensive work before its urgent work.**
    Per connection it reconciled tuples before revoking former
    members, under one five-minute deadline, so with a few hundred
    connections later ones were never checked for staleness.
149. **A slice that ends in an error or a rate-limit pause lost its
    failure count and its "partial" mark**, so a later clean slice
    could end the crawl as complete and sweep items wrongly.
150. **Role removal and member revocation took locks in opposite
    orders**; Postgres would abort one of them. All paths must take
    grant rows first.
151. **A job that had already lost its lock could still suspend the
    connection** on a credentials error from a token the new holder
    had rotated.
152. **Search needs a gate check at query time before any bridged
    collection is indexed.** Reader refreshes sit on an in-memory
    queue; a restart loses them, and nothing redoes them for a
    suspended connection. More serious than findings 13 and 109 said.
    **decision: must precede indexing bridge collections**
153. **Access sync waits behind content jobs for up to two hours.**
    One lock per connection, and only full crawls slice. Someone
    removed at the source can keep reading for the length of a prune
    or incremental crawl. Prune and incremental passes need the same
    slicing, or access must be able to preempt. This changes the
    connector contract, so decide before phase 4. **decision**
154. **Message record keys can collide** for sources with coarse
    timestamps (1 in 1024 for two messages in the same microsecond);
    the second message then fails forever.
155. **`Roles.Holders` reads the ledger, not the memberships**, so it
    can report someone who lost the role by leaving and rejoining; it
    also takes a name where its siblings take an id.
156. **Setting credentials twice in one job can deadlock against
    itself**, and the design's "refresh the token under the lock"
    helper does not exist; `Validate` runs read-only so it cannot save
    a refreshed token.
157. **The kit accepts relation-based and managed policies it has no
    ledger for.** It should refuse them until phase 6.
158. **A failure-rate "partial" can never trip in an access sync**
    (it needs 20 touched items; access syncs touch none). Connectors
    must mark partial themselves, and the suite should check it.
159. **Staleness is measured from creation**, so a connection enabled
    a day after it was created can be suspended as stale before its
    first sync.
160. **Reserving the `bridge-` role prefix freezes any existing group
    role with that prefix.** Check production data before deploying.
161. **Kit promises in the design that do not exist yet:** a generic
    record put for connector-defined collections, logging and metrics
    handles, reading existing group roles, recording job-level
    failures. The design should move them to a named phase or drop
    them.
162. **Space credentials stay valid for their ten-minute life after a
    gate closes**, including for listing relations and subscribing.
    Stated in the design as a limit; phase 2 task 9 shortens it for
    bridge types.

## Phase 2, task 3b (link store and observer)

163. **A change that commits while a job for the same thing is running
    is lost.** Jobs are unique by their arguments across waiting and
    running states (River requires "running" in the set), so the
    second insert is skipped and the running job finishes on what it
    read earlier. Every "X changed" worker must re-read at the end and
    run again if X moved. Phase 1's identity job has the same flaw.
164. **Workers had to bind their host late.** The test environment
    needs the queue (and so registered workers) before any group
    exists, but the host is built afterwards. Workers now look the
    host up when a job runs; one host per test environment.
165. **Account sources may not contain a colon**, or two different
    accounts could map to the same principal string and record key.
166. **Re-attesting a link to the same member enqueues nothing**, or
    the resolver would churn a job per email on every sync.
167. **Rebuilding the index reads the records outside the transaction
    that replaces the rows**, so a link written during a rebuild can
    be missing from the index until it is next written.
168. **Every test environment now runs River's migrations**, which
    adds log noise and time to the whole bridge suite.

## Phase 3 plan, checked against the code as built (before execution)

A scan of the phase 3 plan against phases 1-2 as built found 54 places
where it assumes something different. The plan-level issues:

169. A running River job cannot re-insert itself under its unique key
    (finding 60). Tasks 6 and 8 rely on doing that. They must snooze instead.
170. River refuses unique states without "running" and "pending", so
    `TargetedArgs` cannot be unique "while available or scheduled" only.
171. An event stored while the drain job is running does not start
    another drain, so it can sit unhandled indefinitely. The plan needs a
    backstop in the schedule tick.
172. Events of a suspended connection are never handled after it resumes.
    The job ends early for a non-runnable connection, and `Resume` does not
    queue the drain.
173. Poison events recorded as `event:<key>` failures are handed back to
    connectors by `k.Retries()` as items to retry.
174. Teardown does not delete `bridge_events` rows, and it has no
    connector to call `Unsubscribe` with.
175. Streams on the `bridge_access` queue each hold one of its 10 workers
    for 30 minutes. A handful of streaming connections starves every
    permission sync on the host. This flaw comes from the design.
176. The `bridge_crawl` fallback for a targeted crawl does nothing for a
    connector without an incremental crawl, which includes the reference
    fake. The fake's `item` events would never be crawled.
177. Moving a space from a group policy to personalspace leaves the
    published group policy record behind, because neither of those policies
    has hooks.
178. A kind change cannot be one transaction for memberspace readers,
    whose tuples are written outside it. Validating after revoking would
    leave the old readers revoked on a rejected policy, which contradicts the
    plan's rollback test.
179. Task 5 depends on phase 2 Task 8's `bridge_space_roles` and
    `public_read`, which do not exist yet.
180. Coverage entries recorded in earlier slices of a full crawl would be
    lost and then cleared, and the "job id" the plan stores does not exist.
181. The callback URL needs the public domain, which only Task 10
    provides. Task 6 must add the host option.
182. **Design deviation:** the design asks for a "dropped events still
    converge on the next poll" conformance scenario, and for every scenario
    to run again through events. The plan has neither.
183. **Decision:** the endpoint answers 404 for a connection that is not
    yet enabled, but sources send their verification handshake while the
    admin is still setting the connection up.
184. Global Constraints again say River tests need Postgres. River runs
    on SQLite, and bridgetest already switches dialect.
185. Connector state keys proposed by the plan (`limiter/pause/…`,
    `stream/failures`) are in the connector's own namespace. Host keys belong
    under the reserved `kit/` prefix.
186. Plan Open Q4 (streams cannot refresh tokens) disappears if added
    task P3-D gives the kit a compare-and-swap refresh. Without P3-D,
    `KitCredentials.Set` can deadlock against itself (finding 156).
187. The `source` error mapper loses phase 1's distinction between a
    rejected credential and other configuration errors.
188. Phase 2 Task 5 (drain helper, Eve) and Task 10 (wiring) must finish
    before phase 3 Task 10. Phase 2 Task 7 (pear server bridge field and test
    server) must finish before the events endpoint.
189. Finding 153 (access waits up to two hours behind content) applies to
    event and targeted jobs too, since they take the same lock. Push gives
    little speed-up until content passes slice or yield (added task P3-A).

## Phase 1, fix wave after the whole-branch review

190. **Excluding a space type by prefix would also hide look-alike
    types** (`…identityX`). Reserved types are now excluded by exact
    name; bridge types by their prefix. A group session that asks for
    one of those types gets an empty list, not an error.
191. **Listing spaces is still unpaginated** for everyone; nothing in
    the plans addresses it.
192. **A fair, rotating order for watchdog work needs host-wide
    state**, which does not exist (state rows are per connection). The
    rotation is kept in memory: it restarts from the lowest id on every
    restart and each pear process rotates on its own.
193. **The watchdog's time budget for reconciliation was never
    specified**; three of the five minutes was chosen.
194. **Saving the failure count of a slice that errors and is retried
    double-counts the items between its last checkpoint and the
    error.** Because "partial" is a ratio (failures over items
    touched), re-counted healthy items dilute it: a rate-limited slice
    retried twenty times can turn a partial crawl into a "complete"
    one, which then sweeps. On an abnormal exit only the mark and the
    failures may be saved, never the touches. (Found by the re-review
    of the fix; being corrected in phase 2 task 5.) More generally, a
    ratio is a poor test for "partial" across retries.
195. **"Take the grant rows first" cannot be the first statement after
    the fence everywhere**: creating and deleting a space write the
    space's ledger row first. The rule that holds is "grant rows before
    any group or repo lock". Setting a policy and deleting a space
    still touch the space's ledger row in opposite orders; only the
    per-connection lock keeps them apart.

## Phase 2, task 4 (link resolver)

196. **Resolving a principal now writes: it can mint an identity and
    add a `domain` link, both outside the job's fence.** In phase 1
    resolving was read-only. A job whose connection was removed could
    keep minting identities for every address it meets. Resolve must
    check the fence first (being fixed); the check and the link write
    still cannot be one transaction.
197. **Members with personal email identities no longer resolve by
    email.** Phase 1 matched them by address; now only a link
    resolves them, and nothing in phase 2 writes a link for a personal
    address except account linking. They get no bridged access until
    they link an account. **decision**
198. **Every Google sign-in rewrites the member's `oidc` link** with a
    new time: one repo write per sign-in, no job.
199. **The plan and its notes disagreed on what makes an email
    mintable.** Both checks are applied: the domain is mapped to this
    group, and the identity is provisioned under this group.
200. **A sign-in's `oidc` link can be overwritten by a `domain` link**
    if the resolver looks the address up just before the sign-in lands
    (same member, weaker method). Needs put-if-absent before admin
    links exist (phase 7), which can name a different member.
201. **An address under a domain that has since been unmapped from the
    group no longer resolves** without a link, even for an identity
    the group provisioned.

## Phase 2, task 5 (identity jobs)

202. **A leave job that runs late would revoke grants made after a
    rejoin.** The plan's leave job revoked everything the member had.
    It now keeps a member grant whose stamp matches the current
    membership, and a role grant if the current membership holds the
    role (role grants carry no stamp, so this is weaker).
203. **The lost wake-up cannot be fully closed with River's unique
    keys.** Workers re-read at their end and run again if something
    changed, but a change that commits after that last read and before
    River marks the job done is still dropped. The backstops are the
    watchdog (leaves) and the next access sync (links, joins).
204. **Test scripts cannot assume the queue holds only the step's own
    jobs.** Resolving an address writes a link, whose job then hides
    whether a later join was observed. Subtests must drain first.
205. **Rebuilding the link index needs the repo write lock**, not just
    one transaction (Postgres reads committed data mid-transaction);
    the spaces store had to export its repo lock.
206. **"Local group" for a membership write only means "this members
    space exists on this host"**; there is no stronger check to make.
207. **Counting a full crawl's "partial" ratio across slices, retries
    and pauses has now been wrong three ways** (reset each slice;
    touches counted once per retry; touches dropped that were never
    redone). The count is only right if touches are recorded at each
    saved checkpoint. A ratio with a minimum-sample threshold is a
    fragile rule for something that gates deletion; the design should
    consider a simpler one (any recorded failure in the attempt keeps
    that item's scope from being swept). **decision**

## Phase 2, tasks 4 and 5 (fix rounds)

208. **Resolving an identity is a write, so it must be fenced, and the
    plan did not say so.** `Resolve` now checks the fence first on
    every call. Consequences the plan should state: a connector that
    resolves inside `Validate` always gets `ErrFenced`; each resolve
    costs one extra short transaction (access syncs resolve per
    principal); the fence check and the link write are not atomic.
209. **A link the resolver writes must never replace an existing
    one.** `LinkStore.PutIfAbsent` was added; when it loses the race
    the account the resolver just minted is orphaned. The plan has no
    clean-up for minted-but-unlinked accounts.
210. **A membership write tells connectors only if the group has a
    connection.** Without this, a user who creates a members-typed
    space under their own DID makes the host enqueue jobs. The check
    leaves a narrow race (a leave committing around a connection's
    creation survives until the next periodic access sync).
211. **Clearing the full-crawl checkpoints mid-slice would over-count
    touches** (the unsafe direction for the partial rule). Not
    reachable with the reference connector; another instance of
    finding 207.
212. **CI has a per-file coverage gate (60%), counted from each
    package's own tests.** Test helpers in `bridgetest` that are only
    used from other packages (the fake minter) fail it. Every plan
    task that adds a helper there needs a test in the same package.

## Phase 2, task 6 (account linking)

213. **The plan's account-link completion is a linking CSRF.** The
    flow binds the member who started it, but whoever's browser lands
    on the callback supplies the source account. A member can start a
    flow, send the sign-in URL to a colleague who is signed in to the
    source, and get the colleague's account linked to themselves —
    and with it everything that account can read. Pear has no browser
    session at the callback to compare against. The test
    implementation splits completion (sign-in → pending → explicit
    confirm page naming the member and the account → link). Consent
    is weaker than authentication. **decision**: require a pear
    sign-in at the callback, or drop this flow for the design's
    `mcpgateway` route (which has the same state-only shape today and
    needs the same fix).
214. **`mcpgatewaytest` cannot stand in for a source's sign-in** (no
    userinfo endpoint, insists on `resource`, cannot choose the
    account). A fake OAuth server was written in `bridgetest`.
215. **The plan does not say where a connector's OAuth client id and
    secret for the link flow come from**, and each connector needs its
    own client. A member who also uses `mcpgateway` signs in twice.
216. **Unlinking needs "delete only if still mine".** Without it a
    member's unlink could delete a link another member had just taken
    over. One unlink removes all of the member's accounts at that
    source; the plan's API cannot name a single account.
217. **Re-linking an account moves it to the new member** (the plan's
    test says so). With finding 213 this is the dangerous direction;
    once admins can link (phase 7) the precedence between `oauth`,
    `admin` and `oidc` links needs to be stated.
218. **The plan's four link errors were not enough**: "not a member"
    and "connection disabled" are distinct outcomes the handlers must
    map.

## Phase 2, task 7 (account-link handlers)

219. **Granting new member methods to existing groups by re-running
    the builtin grant gives back methods an admin removed.** The
    builtin grant is one combined permission string, so "does the
    role hold it" is false after any change to the list, and the
    whole list is appended again. Every later phase that adds a
    member method hits this. Migrations must append only the new
    methods, per method.
220. **A consent page is only as good as what it can name.** Members
    whose handle does not resolve were shown as a raw DID. The page
    needs the hive-first directory, the group's name, and explicit
    wording when no name is available.
221. **`bridge.Store` has no "connections of a group" read**, so the
    handler read the table directly. Add it to the store.
222. **Pearserver tests run on SQLite only**, so handler queries that
    touch bridge tables are never exercised on Postgres.
223. **CI's integration run fails when two pushes land seconds
    apart** (the pear container is "not running" in the later run;
    docs-only commits fail while their neighbours pass). Space out
    pushes or expect noise.

## Phase 2, task 8a (readable index)

224. **The space-role index needs the group in its key.** Role ids
    such as `member` are the same in every group.
225. **`MemberRoles` cannot tell a non-member from a member with no
    roles**; the role source needs `IsMember` too.
226. **The plan's single "candidates" query does not walk its indexes
    in order.** A role reached through a subquery forces a sort over
    every role row of the group, and on Postgres a cursor bound on
    the joined table is not pushed down to the walked index, so deep
    pages re-read everything before the cursor. The query has to be
    one ordered branch per role with the cursor on each walked
    column, and the test has to assert on query plans, not on rows
    returned.
227. **Filtering candidates through the enforcer after the query
    means pages can be short or empty while more remain.** The cursor
    must be the last candidate checked, and clients must keep paging
    while a cursor is returned. State this in the lexicon.
228. **There is no backfill of the index for spaces bridged before
    the migration.** Such spaces are not listed until their next
    policy write. Fine before first deploy; needs a backfill after.
229. **Listing uses the enforcer without a client app**, so a space
    whose policy names allowed apps is left out of discovery even for
    a reader. Narrower than read time, never wider.

## Phase 2, task 9 (short credentials)

230. **The plan gives group admins `read` on the identity space, which
    contradicts "host-only".** With that grant an admin's own token
    can read, list, stream and get a sync credential for every
    member's link records (emails, external account ids). Overruled
    in the test implementation: no grant, and the enforcer refuses
    everyone but the authority on the identity space type. The
    phase 7 admin-link screens must go through host handlers.
231. **The plan's lifetime option could be widened by a later
    option.** Lifetimes are now computed after all options run, and
    the verifier refuses a bridge credential with no `iat` or a
    lifetime over the limit.
232. **The webhook registration's expiry was computed after the
    confirmation round-trip**, so it could outlive the credential by
    up to ten seconds. Compute both from one instant.
233. **`RevocationDelay` is a lower bound, not "the longest".** It
    leaves out queue latency (finding 153), the sync's own run time
    and verifier leeway. The admin UI copy should say "about".
234. **Two implementers in one working tree collide on tooling, not
    just files** (`git stash`, directory-wide formatters). The
    dispatch text now forbids both.

## Phase 2, tasks 8b and 9 follow-up

235. **A `NotMember` error on a group method tells a stranger the
    group exists.** The plan's lexicon named one; the handler answers
    a non-member exactly as it answers an unknown group.
236. **A group session is the space's authority, so "deny everyone
    but the authority" does not keep an admin's app out of the
    identity space.** Group sessions are refused there explicitly
    (read, delegated read, read limits). **decision**: confirm that
    an app acting as the group must not read link records.
237. **Healing existing identity spaces needs both a migration and an
    enforcer rule**, because the self-heal only runs when a link is
    next written.
238. **Discovery is not live in pear until the wiring task**; until
    then the method answers "not supported". Any phase that ships
    handlers before wiring has this gap.

## Merging main (#1842: event-log wake, design for access tables and search jobs)

main reworked how the spaces store wakes readers and added a design
for access tables and search jobs. The merge kept both sides; the
design it adds changes ground the bridges design stands on.

239. **The planned access tables do not know the gate.** The new
    access queries are built only from each policy's grants.
    Suspension, "removing", stale-membership grants and the
    members-only rule for public bridged spaces would be ignored by
    anything that moves onto those queries. Either the gate becomes
    input to the grant rows or every consumer keeps re-checking
    through the enforcer. **decision**
240. **The planned search audience loses the gate.** The design
    replaces `Enforcer.Readers` with `Queries.Audience`. Suspended or
    public bridged spaces would become searchable by people the gate
    denies (compare finding 152). **decision**
241. **`NotifyReadersChanged` has no replacement in that design.**
    Suspension, grant revocation and orphan clean-up change no grant
    rows, so nothing would refresh a search audience. The bridge
    would have to emit the access-changed event in its own
    transaction.
242. **The bridge's write observer is a second synchronous listener
    the design does not list**, and the design's new store
    constructor drops store options. Its records-written event must
    carry the previous value for updates and deletes, which the
    observer needs.
243. **Deferred notifications become redundant** once events are
    dispatch jobs inserted in the writer's transaction. The
    wake-on-commit added in this merge goes away with it.
244. **Phase 6 (`k.Relations`) targets an API the design deletes**
    (`perms` reader/writer roles → access lists). Re-plan phase 6
    against the new relations API. **decision**
245. **`bridge.listSpaces`' maintained index duplicates the planned
    `space_grants` / `role_assignees` tables.** Decide whether
    candidates come from the new list query filtered by the gate.
246. **Managers gain `updateSpace` / `removeWriter` in that design.**
    Check what a bridged relationspace's `manager` grant would then
    allow.
247. **Long-running branches need a merge of main at every task
    boundary**; this one changed the store under the kit. The merge
    itself needed a design decision (how held notifications wake the
    event log), not just conflict resolution.

## Phase 3, task 1 (requester)

248. **The plan's Retry-After handling has no bounds.** A source can
    send a value that overflows to a negative wait (retry at once) or
    parks the job for decades. Clamp before converting, and cap.
249. **A JSON helper that returns an empty value for an ignored
    response is a trap**: a deleted item's 404 reads as an empty
    page. Ignored responses need a sentinel error.
250. **Request paths are secrets for some sources** (webhook paths,
    bot tokens in the path). The plan only said "no tokens or
    headers in logs"; errors and `suspended_reason` must not carry
    paths or queries either.
251. **The 60-second inline-wait threshold is per wait, not per job.**
    Nested retries can block a worker for minutes. The plan should
    give a per-job budget.

## Phase 3, task 2 (paginator and window)

252. **The plan's page iterator hides its cursor**, so a sliced full
    crawl cannot resume from it: each slice restarts the list. The
    helper needs a page-at-a-time form whose cursor the connector
    saves after handling each page.
253. **"Is the list finished" must be explicit, not "next token is
    empty".** An error or a detected loop also has no next token; a
    connector that saves "done" then lets the sweep delete real
    items. This is the same family as finding 207: anything that
    gates the sweep needs a positive signal.
254. **Loop detection needs a page cap**, not just "same token
    twice": sources can cycle through three or more tokens.
255. **The window helper needs bounds the plan did not give**: a
    refusal when there is no start, a cap on slices per call, a
    clamp on negative lookback, and a clean way to stop on the
    host's slice budget.
256. **"Return nil" from a full crawl means "the whole crawl is
    finished, sweep now" unless the connector marked the slice.**
    Every helper that can stop early (page cap, slice cap, clean
    stop) hands the connector a moment where returning nil deletes
    data. The helpers' docs must spell out the safe handling, and
    the design should consider making "finished" the explicit call
    and "not finished" the default (the opposite of today).
    **decision**
257. **Loop and work caps in helpers are per call, but a sliced crawl
    spans many calls.** A cap that should bound a crawl has to be
    carried in the checkpoint.

## Phase 2, whole-branch review

No path was found by which a non-member, or a member the ledger does
not grant, reads a bridged record or the identity space.

258. **The plan never says watch keys are normalized principals.**
    Watches were stored as the connector wrote them, while link and
    membership changes are matched on the normalized form. A watch on
    `email:Ana@acme.test` never fired; every change for that person
    waited for the next periodic access sync. Sources return
    mixed-case emails routinely. The kit contract must say watch keys
    and `IdentityChange.Principal` are normalized.
259. **The design's "resume inserts an access sync, which picks up
    what changed" opens access first.** Identity jobs for a suspended
    connection are dropped, not deferred, so unlinks and removals
    made during a suspension were unmirrored from resume until the
    sync finished. Resume must keep the gate closed (as "stale")
    until a fresh access sync completes. The design needs a
    "resuming" state.
260. **Account links are keyed by (group, source), not by connection,
    and nothing limited a group to one connection per source.** Two
    connections to different tenants of one source would share links.
    The test implementation enforces one connection per (group,
    source) and deletes the source's account links at teardown.
    **decision**: keep that limit, or put the tenant in the
    principal.
261. **CI never ran the bridge on Postgres.** The test environment
    switches dialect on an environment variable no workflow sets, so
    row locks, advisory locks, lock-order tests and query-plan
    assertions only ran on SQLite, where writers are serialized. Each
    phase's exit criteria should name a Postgres CI job.
262. **The link-index rebuild has no trigger** (open tail of finding
    88): nothing calls it in production.
263. **A connector source name containing ':' registered fine and
    failed only at link confirm**, after the sign-in token was
    consumed. Refuse at registration.
264. **Every link write took the group's advisory lock** (through
    "ensure the identity space"), so a first access sync of a large
    workspace contends with membership writes.
265. **Discovery costs up to three enforcer checks per requested
    row per page.** Bounded, but heavy; wants a batch gate call.

## Phase 3, added task P3-B (message keys)

266. **Reusing a message's stored key must be bounded to keys near
    its timestamp.** An edited timestamp has to move the message, or
    ordering by key breaks; the old record and row are removed in the
    same write.
267. **Serialising "pick a free key" needs a lock, and the obvious
    one (the space's ledger row) is taken in the opposite order by
    policy writes.** Every new lock in the kit has to be placed in
    the documented order (connection row → grant rows → group lock →
    repo lock); the repo lock the write takes anyway is the right
    one. The plan should carry the lock order as a global constraint
    for every later phase.

## Phase 2, fix wave

268. **Pear does not enforce account rpc scopes** (the switch is
    off), so an OAuth token without the method's rpc scope can call
    member methods, the bridge ones included. Pre-existing; the plan
    assumed the scope was a control. **decision**
269. **"Refuse host-reserved space types" and "refuse bridge space
    types" are different helpers on purpose** (group sessions may
    read bridged spaces but never write them); the plan used one
    name for both. Before the fix a group session could write
    records into a bridged space.
270. **A unique index on (group, source) is not usable while a
    removed connection's rows wait for teardown**; the limit is an
    in-transaction check under a lock, and tests that reconnect a
    source must tear the old connection down first.
271. **Resuming a connection that is both suspended and disabled
    just clears the suspension**, because the gate does not look at
    "enabled". Whether a disabled connection's spaces should stay
    readable at all is not stated in the design. **decision**

## Phase 2 fix wave, scoped re-review

272. **An access sync already running when a connection is suspended
    can reopen the gate after resume.** The job fence checks
    "enabled" and the lease, not "suspended"; resume's new access
    job is dropped as a duplicate of the running one; when the old
    run finishes it lifts the stale mark resume just set, using
    identity answers from before the suspension. The plan must say
    that a sync may lift a stale suspension only if it started
    after the suspension was marked stale. Carried into phase 3
    (P3-F).
273. **Confirming an account link races connection teardown.** The
    confirm step checks the connection is enabled, then writes the
    link in another transaction. A removal and teardown between
    the two leave a link behind, and the next connection to the
    same source (possibly a different tenant) inherits it. The
    plan needs the link write to hold the connection row, and
    teardown to delete links unconditionally. Carried into phase 3
    (P3-H).
274. **Teardown's link deletion is outside the fence.** Everything
    else the host writes for a connection is fenced; a stalled
    teardown could delete a newer connection's link. It only
    narrows access. Carried into P3-H.
275. **`Watch` rejects a malformed principal while `Resolve` treats
    it as nobody.** A connector that passes unresolved principals
    straight to `Watch` fails its whole access sync on one bad
    email in the source. The connector contract should say: skip
    principals that do not normalize. Carried into P3-H.
276. **No way to disable a connection without removing it** exists
    in the as-built host, so finding 271 is not reachable today.
    If a disable action is added, its resume path must go through
    "stale, then access sync" like the enabled one.
277. **The first CI run of the bridge tests on Postgres failed on a
    query-plan assertion.** `TestListSpacesBoundedQueries` requires
    the planner to pick one named index; on CI's fresh statistics
    it picked another bounded index (`bridge_spaces_public`) and
    sorted one row. Plan-shape tests must assert the property
    (no sequential scan, bounded rows) or pin statistics
    (`ANALYZE` after seeding), not an index name. Not a schema
    defect: on empty-table statistics the planner used the
    public-read index for the policy branch and sorted. Fixed in
    the test (`b0935ef`): it analyzes, then requires no sort, no
    sequential scan, and a cursor-bounded index condition.

## Phase 3, Task 3 (`k.Limiter`, `SourceErrors`)

278. **The rate budget is per process, not per connection.** With N
    pear processes working one connection (or a stream in another
    process), the source sees up to N times the declared rate. Only
    pauses are shared, through a state row, within about 30 s. The
    plan should either state this or move tokens to the database.
    **decision**
279. **The plan names no blocking limit for a limiter wait.** Built:
    60 s in total (the requester's bound); anything longer becomes
    a snooze.
280. **"Halve the rate on a 429 with no headers" is underspecified.**
    Built: each such 429 halves, floor declared/64; a 429 with
    Retry-After or reset pauses instead; an unlimited policy (the
    default when the connector declares none) cannot be halved, and
    remaining/reset headers set no rate without a declared one.
    Connectors that want pacing must declare a rate.
281. **A long pause interacts with the staleness watchdog.** Pauses
    are capped at 24 h; a source that keeps a connection paused
    that long gets it suspended as stale. Probably right, but the
    plan never connects the two.
282. **Limiter pause rows are host bookkeeping written outside the
    fence**, so one can outlive teardown as an orphan row, and two
    processes can shorten each other's pause. The plan's "everything
    is fenced" rule needs a stated exception or a fenced write.
283. **Rate policies are read once per limiter**; a config change
    waits for the 1 h idle eviction or a restart.
284. **`go mod tidy` fails on this tree** for reasons unrelated to
    the bridge, so dependencies are promoted by hand. Worth fixing
    on main.

## Phase 3, P3-D (credentials refresh)

285. **The planned fix for the credentials deadlock was wrong.**
    Dropping the row re-lock is not enough: any update of the
    connection row conflicts with another transaction's fence
    share lock, so two concurrent `Set`s of one run still deadlock
    on Postgres. Built: a per-run mutex. It is sufficient only
    because one job lock admits one run per connection at a time.
286. **New rule for push (events, streams):** nothing that holds a
    passing fence may update the connection row while another
    process can hold a passing fence on it. Two fenced `Set`s from
    different runs deadlock (reproduced). Streams must store
    rotated tokens through `Refresh` (compare-and-swap, no fence),
    never `Set`. The phase 3 stream and event tasks must be read
    against this.
287. **`Refresh` stores for a connection that is not enabled** (so
    `Validate` can persist a rotated token before enable) and
    refuses only a removed or deleted one. The plan said nothing
    either way.
288. **The test kit's fence takes no row lock**, so the shared test
    harness cannot reproduce row-lock deadlocks; each such test
    builds its own locking fence. The harness fence should lock
    like the real one on Postgres.
289. **Encrypted credentials can reach logs** through the database
    layer's default logger (slow or failed statements print
    parameters). Ciphertext only, and already true before this
    work, but the credentials statements should be parameterised
    in logs.

## Phase 3, P3-C (`Roles().Holders`) and P3-F (failed items, access partial, staleness, finding 272)

290. **`Holders` needed a batched membership read that did not
    exist.** Built `atgrp.Store.RoleHoldersAmong` (one read per
    500 members, no locks). A role id the connection never made
    returns an empty list, not an error.
291. **Setting "enabled at" on every enable would let a repeated
    enable restart the staleness clock forever** without any
    access sync. Built: set only on the disabled-to-enabled
    transition, and not on resume (the gate now stays shut until a
    sync, so it would never be read).
292. **The reference connector treated unreadable permissions as
    "nobody"**, neither failed nor partial, so an access sync with
    a broken source counted as fresh. The connector contract must
    say: permissions you could not read are a partial sync, not an
    empty reader list. Scope-level failures use `MarkPartial`, not
    `Fail`, because failure rows are item ids handed back by
    `Retries`.
293. **No conformance case covered "written once, then unreadable,
    is kept by the sweep"**; removing the fake's own touch proved
    nothing until one was added.
294. **Finding 272 is fixed with a suspension counter**: every write
    that suspends bumps it; an access run lifts a stale suspension
    only if the counter it read at its start is still current,
    otherwise it snoozes for zero and the rerun lifts. The plan
    should name the pattern for all jobs: a running job that
    learns its result is out of date snoozes; it never re-inserts.
    Cost: a run in flight when the watchdog marks the connection
    stale runs once more; if the old run errors, the fresh sync
    waits for retry backoff or the schedule (fails closed).
295. **Snoozing alone does not guarantee the follow-up sync after
    resume.** A resume that lands after the old run's final write
    but before the job is marked complete is still deduplicated
    against it, and the old run has just stamped "last access", so
    the gate stays shut for a full access interval. The plan needs
    a schedule-side backstop: resume makes the access sync due at
    once.
296. **A failed item is kept only if recording the failure
    succeeds.** If that write fails (timeout, busy database), the
    sweep can delete the item. The plan must say: a failure that
    cannot be recorded makes the whole attempt partial.
297. **"Any `Fail` makes an access sync partial" conflicts with
    `Retries`**, which hands every failure row back to the crawl as
    an item to retry. Scope-level access failures must not be
    recorded as item failures.
298. **Content jobs run while a connection is suspended as stale.**
    Only the gate is shut; crawls continue (resume's own catch-up
    crawl after a long suspension depends on it). The design does
    not say whether a stale connection should keep writing records
    nobody can read. **decision**

## Phase 3, P3-H (findings 273–275 closed)

299. **The lock order omits a step.** Before a link write, the link
    store ensures the identity space exists, which can take the
    group lock in an earlier, separate transaction. Read literally,
    the plan's order makes a guarded link write look like "group
    lock after connection row". The plan should state that the
    ensure step is its own transaction.
300. **The link store owns its transaction**, so the host cannot
    wrap a link write in its own. Built: an optional guard that
    runs inside the link store's transaction (`PutGuarded`,
    `DeleteGuarded`). The guard reads bridge tables, so the link
    store and the bridge must share one database; if they ever
    did not, confirm and teardown fail closed.
301. **Connector contract addition:** a connector must skip
    principals that do not normalize (a malformed email in the
    source) rather than pass them to `Watch`. The conformance
    suite now checks it.

## Phase 3, Task 4a (settings schema)

302. **Secrets are recognised only as top-level `writeOnly`
    properties.** A nested secret, or one reached through `$ref`,
    is treated as plain config. The plan should either forbid
    such schemas (refuse them when the connector registers) or
    define the walk.
303. **Undeclared config keys are accepted** unless the schema
    forbids additional properties, while undeclared credential
    keys are refused. A secret typed into the wrong field under an
    unknown name is stored in plain text. The connector contract
    should require closed schemas.
304. **The schema is read from a connector built for a connection
    that does not exist yet.** Connector factories must therefore
    not touch the database or connection state when constructed.
    The plan's connector contract does not say so.
305. **There is no admin HTTP surface for connections at all**
    (create, list, settings schema, coverage). Each task adds a
    host method "for the admin UI"; no plan phase builds the
    endpoints. **decision**

## Phase 3, Task 4b (coverage report)

306. **The coverage table needs to know which pass reported a
    row.** Without it an access sync clears what a full crawl
    reported and the reverse. Built: a `pass` column; access
    clears access rows, a completed full crawl clears the rest.
307. **Coverage rows are tied to the full crawl's generation**, not
    a job id (none exists) and not memory (lost between slices).
    A failed coverage write marks the run partial so nothing is
    cleared on that attempt.
308. **The plan sets no limits on coverage.** Built: 500 rows per
    connection, name 256 bytes, reason 1024 bytes, URLs stripped
    of credentials, query and fragment. Entries over the cap are
    dropped with only a log line, so the report can then imply
    something was covered when it was not; the report needs a
    "truncated" marker.
309. **A completed full crawl clears unreachable rows that an
    incremental crawl reported while it was running.** The clear
    needs a time bound (only rows last seen before the attempt
    began).
310. **`Host.Coverage` and `Host.SettingsSchema` do not check the
    caller's group**; there is no layer that could. Whatever adds
    the admin endpoint must resolve the connection from the
    caller's group first (see 305).

## Phase 3, Task 5 (policy kind change)

311. **The plan's "validate as `CreateSpace` would" names checks
    that do not exist**, and its "remove all listed DIDs" cannot
    join the transaction. Built: role checks run inside the group
    primitive under the group lock, before anything is revoked;
    member revocation lists every member plus every ledger entry
    and removes all but the authority.
312. **Nothing exported could run only the old kind's discard
    hook.** Added `Lifecycle.DiscardBridgeKind`.
313. **A kind change is one database transaction, except for the
    member-space authorization tuples**, which are deleted outside
    it. On rollback the member list is restored but the tuples
    stay deleted. Reads use the list, so access is never wider,
    but list and tuples can drift apart with nothing to repair
    them. The plan should name a repair (rewrite on next put, or
    a reconcile step).
314. **The "never widens midway" test the plan asks for cannot be
    written as specified**: there is no hook inside the
    transaction to probe from. The built test would only catch a
    future non-atomic rewrite.
315. **Relationspace and managedspace are refused as new policies
    for bridged spaces**; a space already on relationspace cannot
    move away (a separate error), one on managedspace can. Phase 6
    (`k.Relations`, Drive) plans relation-based access and must be
    reconciled with this refusal and with main's access-tables
    work (finding 244). **decision**
316. **A kind change will need to refresh main's planned access
    tables** once they land (finding 241); nothing does today
    because they do not exist yet.

## Phase 3, P3-A (content passes slice; access preempts)

317. **"Is an access job waiting" cannot look only at available
    jobs.** An access job that finds the connection busy snoozes
    30 s, so it is almost never "available" when a check runs.
    Built: count scheduled or retryable access-class jobs due
    within 40 s. The rule that decides whether a content pass may
    *start* had the same blind spot (a slice that yielded would
    retake the lock before the snoozed access job came due) and
    now uses the same check.
318. **The planned starvation test did not test preemption**: with
    a 1 ns slice every slice ends on the deadline anyway. The
    built test injects the access job mid-run.
319. **Progress guarantee:** a slice ends early for waiting access
    work only after the run has saved a checkpoint or state value,
    so constant access work cannot stop content entirely. A
    connector that never saves progress is never preempted (and
    waits out the full slice).
320. **Finding 256 stays open.** "Slice ended" versus "finished" is
    still implicit: nil after `SliceDone` returned true means the
    slice ended; `SliceDone` stays true once true. An explicit
    signal was not added. **decision**
321. **Incremental crawls keep no tally across slices, and a
    partial prune is still stamped as done.** The plan gives the
    host no rule for a partial prune or a partial incremental
    crawl.
322. **The reference connector is not an incremental crawler**, so
    the conformance suite runs incremental-crawl cases only
    against an internal variant. A connector author has no
    full-suite reference for the incremental path.
323. **`SliceDone` takes no context** and now does a database
    check (at most 5 s, at most every 30 s). Preemption latency is
    therefore up to 30 s plus one item, not "one item".
324. **Letting access work preempt content opens the opposite
    starvation.** The gate that stops a content pass from starting
    while access work waits has no bound: identity jobs are one
    per principal, and push events will join the same class, so a
    steady stream stops content from ever starting a slice. The
    plan must bound the gate (content is guaranteed a slice after
    N deferrals). Found in review; the planned test deleted the
    waiting jobs between slices and so could not see it.
325. **A job left "running" by a crashed process counts as waiting
    access work** until the queue rescues it (about 35 minutes),
    slowing every content pass of that connection. The waiting
    check must ignore running rows older than the job timeout.
326. **The waiting check filters jobs by a JSON field the queue's
    index cannot serve** as written; it must use containment on
    Postgres. It runs every 30 s per running content job.
