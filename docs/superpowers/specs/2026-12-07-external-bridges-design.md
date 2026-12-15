# Bridges: external systems into group spaces with mirrored permissions — design

Status: approach settled 2026-12-08. A test implementation of phases 1-2
and most of phase 3 followed (PR #1838, not for merge); its 326 findings are
in `docs/superpowers/plans/2026-12-14-bridges-implementation-findings.md`.
**Revised 2026-12-15 with a simplified approach**, described in the next
section and applied to the sections below. Items marked **(call)** are the
designer's decisions and have not been confirmed by the owner.

**Superseded 2026-12-15** by
[the external connectors design](./2026-12-15-external-connectors-design.md):
connectors run outside pear as OAuth apps. The host, kit and job sections
below no longer apply; the source findings and worked examples still do.

## Simplified approach (revision of 2026-12-15)

The test implementation worked, but most of its difficulty came from three
choices in the first design. This revision changes those three, cuts what
depended on them, and defers features that are not needed for a first
connector.

### What made the first design hard

1. **One lock per connection for every job.** A long crawl delayed the
   access sync, so crawls were sliced and made to yield to waiting access
   work; that could starve crawls instead, so the yielding was bounded.
   Each step added state and races (findings 153, 272, 285, 286, 295, 317,
   324).
2. **"Who can read" was kept in many places**: the policy, the member list,
   authorization tuples, a grant ledger, two discovery tables, a per-space
   kill switch and a staleness state. Each feature had to keep several in
   step (findings 239-244, 273, 313).
3. **A pass said "more to do" and "finished" the same way** (returning
   nil), so the host inferred which from other state (findings 256, 320).

A wide connector contract stated in prose, and a strict fail-closed rule
for stale permissions, added to each of these.

### Changes

**S1. Two lanes per connection, each with its own lock.**
- The **access lane** runs access syncs, identity changes and push events.
  The **content lane** runs incremental crawls, full crawls, prunes and
  teardown. One job per lane per connection at a time; the two lanes run
  side by side.
- Only the access lane changes who can read. The content lane creates
  spaces **closed** (authority only) and writes records; when it creates a
  space it queues an access sync, which opens it. A new scope is therefore
  unreadable until that sync runs, normally within seconds. Confirmed by
  the owner 2026-12-15.
- This removes: slicing for the sake of access, "is access work waiting"
  checks, the gate on content starts, and the marks that bounded it.
  Slices remain only as a time budget for fairness between groups.

**S2. A pass returns an explicit result.** Every pass method returns
`(Progress, error)`, where `Progress` is `More` or `Done`. `More` means
"I saved my place; run me again"; the host snoozes the job with no delay.
`Done` means the pass covered everything; only then does the host stamp
the run, and only a `Done` full crawl that was not partial sweeps.
`k.SliceDone()` stays as a hint that the time budget is used up. It does
no database work.

**S3. One store of who can read: main's access tables.** The bridge builds
on the "Access tables and search jobs" design
(`docs/superpowers/specs/2026-12-09-access-index-syncer-design.md`), which
derives `space_grants` from each space's policy in the transaction that
changes it and removes the authorization tuples.
- Listing the bridged spaces a member can read is a query on
  `space_grants`. The bridge keeps no discovery tables.
- Search audiences follow `space_grants`, so they need no bridge code.
- That design needs one addition: a **closed** flag per space that the
  projector reads. A closed space projects only its authority row. The
  bridge sets it for a new space (S1), a paused connection and a removed
  connection. This replaces the kill switch in the enforcer and the
  special case in search.
- The bridge must not ship before that design's steps 4-6 (grants on every
  policy, the tables, the queries) **(call)**.

**S4. Two policy kinds for bridged spaces.** `org.atgrp.policy` when the
audience is a role ("everyone in the workspace"), `memberspace` when it is
a list of people. Not personalspace, relationspace or managedspace.
Nested sharing (a Drive file shared beyond its folder) becomes its own
memberspace with the expanded list. `k.Relations` is dropped. Moving a
space between the two kinds stays; with the tuples gone it is one
transaction.

**S5. Permissions are as fresh as the last access sync; changes made in
Habitat apply at once.** We learn of a change at the source only from a
push event or the next access sync. The first design also shut every
space of a connection whose access sync had not succeeded for 24 hours.
This revision does not **(call)**:
- A member leaving the group, an identity link moving, an admin pausing
  or removing a connection: applied in the same transaction, as before.
- Failing credentials or a stale access sync: jobs stop or keep retrying,
  the connection shows as unhealthy to admins with the time of the last
  good sync, and readers keep the last known permissions.
- An admin can set "close after N hours without a sync" per connection.
  It is off by default and is implemented with the same closed flag.
- This removes the watchdog's automatic suspension, the "stale" state,
  and the counter that kept an old sync from reopening a connection.

**S6. Mutable run state leaves the connection row.** Leases move to
`bridge_leases` (one row per connection and lane), credentials to
`bridge_credentials`, run stamps to `bridge_runs`. A kit write checks its
lane's lease row in its own transaction; nothing a job writes is a row
another job's check has locked. Credentials are changed only by
compare-and-swap (`k.Credentials.Refresh`); `Set` is removed.

**S7. One rule for a partial pass.** A pass is partial if it called
`k.Fail` or `k.MarkPartial`, or if recording a failure itself failed. A
partial pass never sweeps and never counts as a fresh access sync. The
touch-count and ratio thresholds are removed.

**S8. A narrower connector contract, enforced by types where possible.**
- `k.Identity.Watch` ignores a principal that does not normalize; it does
  not fail the sync.
- An audience a connector could not read is passed as `Unknown`: the kit
  keeps the space's current audience and marks the pass partial.
- A connector declares its rate policies and a closed settings schema when
  it registers; the registry refuses one that does not.
- The conformance suite runs the incremental path against the reference
  connector, not an internal variant.

### Names shared by the phase plans

The phase plans are written separately. These names are fixed here so they
agree. Where the test implementation (PR #1838) already has a type under
the same name, the plan ports it and changes only what this section says.

```go
// internal/bridge

type Lane string
const (
    LaneAccess  Lane = "access"  // SyncAccess, IdentityChanged, HandleEvent
    LaneContent Lane = "content" // CrawlChanges, CrawlAll, Prune, teardown
)

// Progress is what a pass returns when it returns no error.
type Progress int
const (
    Done Progress = iota // the pass covered everything it set out to
    More                 // place saved; run again with no delay
)

type FullCrawler interface        { CrawlAll(ctx context.Context, k *Kit) (Progress, error) }
type IncrementalCrawler interface { CrawlChanges(ctx context.Context, k *Kit) (Progress, error) }
type AccessSyncer interface       { SyncAccess(ctx context.Context, k *Kit) (Progress, error) }
type Pruner interface             { Prune(ctx context.Context, k *Kit) (Progress, error) }
type IdentityWatcher interface    { IdentityChanged(ctx context.Context, k *Kit, c IdentityChange) error }
type EventReceiver interface {
    VerifyEvent(r *http.Request, body, secret []byte) (EventReceipt, error)
    HandleEvent(ctx context.Context, k *Kit, e Event) error
}

// Registered with the connector; the registry refuses a connector whose
// schema is open or that declares no rate policy.
type Connector interface {
    Source() string
    SpaceTypes() []syntax.NSID
    SettingsSchema() json.RawMessage // closed: additionalProperties false
    LimitPolicies() []LimitPolicy    // at least one
    Validate(ctx context.Context, k *Kit) []Check
}

// Audience is what the access lane sets on a space.
type Audience interface{ isAudience() }
type RoleAudience struct{ Roles []RoleID; Public bool }   // org.atgrp.policy
type MemberAudience struct{ Members []Member; Public bool } // memberspace
type UnknownAudience struct{ Reason string }               // keep current, mark partial

// k.Spaces()
Create(ctx, spaceType syntax.NSID, key, name string) (SpaceURI, error) // content lane; closed; queues an access sync
SetAudience(ctx, space SpaceURI, a Audience) error                     // access lane only; opens the space
Delete(ctx, space SpaceURI) error
Get(ctx, key string) (BridgedSpace, bool, error)
List(ctx) ([]BridgedSpace, error)

// k.Credentials()
Get(ctx, out any) error
Refresh(ctx, out any, refresh func(ctx context.Context, current []byte) (next any, err error)) error

// Kit, unchanged in meaning: Records, Items, State (incl. checkpoints),
// Roles, Identity (Resolve, Watch, Unwatch), Limiter, Config, Fail,
// MarkPartial, Partial, Retries, SliceDone (time budget only), Deadline.

// Sentinel errors a lane-restricted call returns.
var ErrWrongLane = errors.New("bridge: not allowed in this lane")
```

Tables: `bridge_connections` (id, group, source, settings, enabled,
paused, pause_reason, cadences, close_after_hours), `bridge_leases`
(connection, lane, holder, until; primary key connection+lane),
`bridge_credentials` (connection, credentials_enc), `bridge_runs`
(connection, pass, started_at, done_at, health, detail; plus
`access_synced_at` on the access row), `bridge_spaces` (connection, key,
space, policy_kind, closed, name), `bridge_grants`, `bridge_roles`,
`bridge_watches`, `bridge_items`, `bridge_state`, `bridge_failures`,
`bridge_events`, `identity_links`. No `bridge_space_roles`, no
`public_read`, no `suspended`, no `suspend_epoch`, no `locked_until`.

From main's access design, with the phase 0 addition: package
`internal/access`; `access.Projector`; `access.Queries`; table
`space_grants`; and `access.SetClosed(ctx, tx, space, closed bool) error`,
which re-projects the space in that transaction. A closed space projects
only its authority row.

Job kinds and queues: `bridge_access`, `bridge_identity`, `bridge_event`
on queue `bridge_access` (lane access); `bridge_crawl`, `bridge_prune`,
`bridge_teardown` on `bridge_content` and `bridge_full` on
`bridge_backfill` (lane content); `bridge_schedule` and `bridge_watchdog`
are host jobs with no lane.

### Deferred, not dropped **(call)**

| Feature | Until |
| --- | --- |
| Account links made by signing in to a source. Identity in the first release is verified email only (sign-in and domain attestations). Source accounts with no matching email are listed for admins. | A connector needs it (Slack guests, personal emails) |
| `Streamer` (held-open connections) and `Subscriber` (renewed subscriptions). Push in the first release is webhooks behind polling. | Slack Socket Mode; Drive |
| The coverage report | With the first real connector and its admin UI |
| Targeted runs | With push |

### What stays

The kit as the only way a connector writes; connection namespacing; only
members can be granted; no write grants; fenced writes; teardown from the
host's own records; ten-minute credentials for bridged space types; the
item map and generation sweep; the `source` helpers (requester, pages,
windows); `k.Limiter`; the settings schema; identity links in a host-only
space; one connection per group and source.

### Cost of the simplification

- A person removed at the source keeps access until the next event or
  access sync, and for as long as syncs keep failing unless the admin has
  set a close-after time. The first design bounded the second case at 24
  hours.
- A new scope is unreadable until its first access sync.
- Members whose source account has no verified email cannot be matched in
  the first release.
- Drive's nested sharing costs more spaces and longer member lists than
  relations would.

## Intent

A group's data lives in many systems (Slack, Google Drive, Gmail, Notion, ...).
We want **bridges** that crawl those systems into atproto records in spaces
owned by the group, so that members can build apps on top with ordinary atproto
space sync. Each member must see through Habitat exactly what they could see in
the source system, and that must stay true as source permissions change.

To do that, Habitat has to know which group member an external identity
(an email, a Slack user id) belongs to.

## Goals

1. A connector contract that a new source can implement without knowing how
   spaces, policies or sync work.
2. Source permissions are mirrored into **space policies**, and re-synced on
   their own schedule, apart from content.
3. Each connector picks its space policies directly, from the semantics of
   its data.
4. External identities map to member DIDs through records and attestations.
5. A durable job runner (River) for crawl, prune and permission sync.
6. Bridged records appear in the existing sync stream and search with no
   special casing.

## Non-goals (this design)

- Writing back to the source system. Bridges are one-way, source to Habitat.
- Live relay of chat in both directions (what Colibri's bridge does).
- A connector SDK for third parties running outside pear.
- Replacing `mcpsearch`'s live search. Both stay.

## Anti-goals

These make the system a failure even if it otherwise works:

- A member can read something through Habitat that they could not read in
  the source as of the last successful access sync. A scope or audience the
  connector could not read must never widen access (S5, S8). Revised: the
  first design said every uncertain case fails closed, including a stale
  sync; see S5.
- A person who is not a member of the group gains access because their email
  is on a source ACL.
- Bridge spaces and roles flood the group's own role list and space index.

## References

| Reference | What we take from it |
| --- | --- |
| `external/atproto-proposals/0016-permissioned-data` | The rules we must live inside. Access is all-or-nothing per space (L721). A write is attributed to the repo's owner (L730), so a bridge can only write into the authority's own repo. The authority is always a reader and writer (L865, L664). The protocol carries no member list (L65). Revocation is by short credential expiry (L344-348); synced copies are purged only on space deletion (L624-628). Space type is the OAuth consent boundary (L105-107). Record value max 1 MiB (L540-546). |
| `external/onyx/backend/onyx/connectors` (MIT) | The connector contract: `interfaces.py` (load, poll, checkpointed, slim listing), `models.py` (`Document`, `SlimDocument`, `HierarchyNode`, `ConnectorFailure`, checkpoints), `access/models.py` (`ExternalAccess`: emails, group ids, public flag), `credentials_provider.py`, `registry.py`. |
| `external/onyx/backend/ee/onyx/external_permissions`, `ee/onyx/db/external_perm.py` (**enterprise licence, not MIT**) | Read for ideas only; no code is copied or ported. See "Ideas taken from Onyx's permission sync" below. |
| `external/diderot` `internal/source`, `internal/connector`, `docs/adding-a-source.md` | A Go system with the same sources. Test-before-enable with remedies, an idempotent sink that makes full re-walks cheap, "an empty listing is an outage", Slack over Socket Mode with a sweep behind it, Notion by declared roots. Its permission model (one scope string per item, resolved when a reader asks) does not fit us; see the assessments doc. |
| `external/airbyte` `docs/platform/connector-development`, `airbyte-integrations/connectors/source-{slack,notion,github,google-drive}` | Elastic License 2.0: patterns only, no code copied. Error classes, an ordered response classifier, request budgets keyed by method and path, per-partition checkpoints, time-window cursors with lookback, replay tests. Its permission model (a flat stream of file → emails, Drive only) and its lack of deletes and push are counter-examples; see the assessments doc. |
| `colibri-social/api` `packages/bridge-core`, `packages/community/src/bridges.ts` | The space owner writes; the remote author is an attribution field, trusted only on records the owner wrote. The bridge's authorization is a record in the owner's config space. Deterministic rkeys plus a durable remote↔record map. Optional capability interfaces. Backfill as a bounded, resumable job. Colibri does not mirror permissions at all, so that part has no precedent there. |

## Constraints found in Habitat today

- **Permissions are per space.** No per-record ACLs exist anywhere.
- **Five policies** (`internal/spacepolicy/*`): `personalspace` (authority
  only), `memberspace` (host-kept list of DIDs with read/write),
  `relationspace` (OpenFGA relations, can inherit from another space or from a
  group's members space), `org.atgrp.policy` (grants per group role), and
  `managedspace` (asks an external app on every check).
- **atgrp limits:** at most 100 role grants per space and 100 roles per
  member, role ids match `^[a-z-]{3,512}$`, roles are group-wide, and every
  group mutation takes the per-group lock (`WithGroupTx`).
- **Discovery gap:** `listSpaces` returns only spaces the caller has written
  to. A read-only member cannot find a bridged space that way.
- **Email mapping today:** `emaildomain.member_emails` holds one email per
  DID, only for the org's mapped domain.
- **Credentials today:** `mcpgateway` holds third-party OAuth tokens per
  member for MCP endpoints. No org-level source credential exists.
- **Jobs today:** `internal/jobs` wraps River on pear's own database
  (Postgres in production, SQLite for development and tests, where River's
  support is experimental). It has one default queue, `AddWorker`,
  `Insert` / `InsertTx` on a GORM transaction, and a UI at `/riverui`.
  `repoupdate` and `notify` already run on it. It does not yet expose named
  queues or periodic jobs.
- **Storage:** GORM on Postgres and SQLite, both required. Blobs max 5 MiB.

## Approaches

**A. One fixed mapping.** Every permission scope becomes a group-owned
`memberspace` with an explicit reader list. Simple, no caps. But it throws away
semantics: "everyone in the org" becomes a list to maintain per space, a
folder's inheritance is flattened, and nothing is expressed in group roles.

**B. Connectors declare an access shape; an engine applies the policy.** A
connector tags each scope with one of a small closed set of shapes, and an
engine owns space creation, policy writes and ordering. The fail-closed rules
live in one place, but every source's permissions must fit the shapes, and a
connector cannot use a policy feature the shapes do not cover.

**C. Connectors create spaces and write policies themselves.** (chosen) A
connector is handed a toolkit scoped to its connection and calls it directly:
create a space with the policy it wants, change that policy, grant and revoke,
write records. Each source models its permissions in whatever way is exact
for it. The cost is that ordering and fail-closed behaviour are each
connector's responsibility, so one connector bug can be a leak.

Chosen: **C**, decided in conversation: each connector represents permissions
its own way and picks its policy directly. To contain C's cost, this design
keeps three things outside the connector: guard rails in the toolkit that do
not depend on policy choice, a host-level kill switch per connection and per
space, and a conformance test suite every connector must pass. See "What the
host still enforces".

`managedspace` is available to connectors like any other policy, but is not
recommended: its audience is invisible to search (`Readers()` is empty) and
every read depends on the source being up.

## Design

### Vocabulary

- **Connector**: code for one source type (`slack`, `gdrive`).
- **Connection**: one installed, credentialed instance of a connector for one
  group. Example: "Acme's Slack workspace".
- **Scope**: the connector's own unit of permission; everything in one scope
  has the same audience. In practice one scope is one space, but that is the
  connector's choice. Examples: a Slack channel, a Drive shared folder, a
  Drive file with its own sharing.
- **Item**: one piece of content. One item is one or more records.
- **Principal**: who a source ACL names: an email, an external account id, an
  external group id, or "the whole organization".
- **Kit**: the toolkit a connector is handed, scoped to its connection.

### Where data lives

- The **authority** of every bridged space is the group DID. pear hosts it.
- Every bridged record is written into **the group's own repo** in that
  space, through `spaces.Store.ApplyWrites` as trusted host code.
- The original author is an **attribution field** on the record (below), with
  the member's DID filled in when the identity resolves.
- **Space type** is a per-connector, per-kind NSID, for example
  `network.habitat.bridge.slack.channel` or
  `network.habitat.bridge.gdrive.folder`. Because type is the consent
  boundary, an app can ask for "this group's Slack channels" and nothing else.
- **skey** is derived by the kit from the connection and a key the connector
  supplies (normally the scope's external id): base32 of
  `sha256(connectionID || 0x00 || key)`. It never changes when the scope is
  renamed or its permissions change, and two connections cannot collide.

### Connector contract

Go, in-process, under `internal/bridge`. A connector does its own work
against the kit; it does not hand events to an engine. The method set is
modeled on Onyx's MIT interfaces (content, slim listing, permissions and
groups as separate passes), with Colibri's optional-capability pattern.

```go
// Every connector.
type Connector interface {
    Source() string                            // "slack"
    SpaceTypes() []syntax.NSID                 // space types it may create
    // Read-only checks of credentials, reach and settings, each with a
    // remedy an admin can act on. A connection is enabled only if all pass.
    Validate(ctx context.Context, k *Kit) []Check
}

// Content, everything the connection can see. Resumable. Creates spaces as
// it meets new scopes, writes records. Every content connector has this.
type FullCrawler interface {
    CrawlAll(ctx context.Context, k *Kit) error
}

// Content changed since the connector's own cursor. Optional: only for
// sources that can answer "what changed since X". See "Full and incremental".
type IncrementalCrawler interface {
    CrawlChanges(ctx context.Context, k *Kit) error
}

// Permissions only, no content. Runs more often than Crawl. Reads source
// ACLs, groups and accounts and updates the policies of its spaces.
type AccessSyncer interface {
    SyncAccess(ctx context.Context, k *Kit) error
}

// Full listing. Deletes records and spaces that are gone, moves items whose
// scope changed.
type Pruner interface {
    Prune(ctx context.Context, k *Kit) error
}

// Called when an identity the connector asked to watch resolves, stops
// resolving, or the member joins or leaves the group.
type IdentityWatcher interface {
    IdentityChanged(ctx context.Context, k *Kit, c IdentityChange) error
}

// Push from the source (webhooks, event APIs). See "Push and poll".
type EventReceiver interface {
    // Runs in the HTTP handler, with no kit: check the signature, answer a
    // handshake, and say which events the body carries.
    VerifyEvent(r *http.Request, body []byte, secret []byte) (EventReceipt, error)
    // Runs in a job, with the kit, once per stored event.
    HandleEvent(ctx context.Context, k *Kit, e Event) error
}

// A long-lived connection the connector holds open (Slack Socket Mode, a
// Discord gateway). Returns when ctx ends or the connection is lost.
type Streamer interface {
    Stream(ctx context.Context, k *Kit, emit func(Event) error) error
}

// For sources whose push subscription must be created and renewed.
type Subscriber interface {
    Subscribe(ctx context.Context, k *Kit, callbackURL string) (expires time.Time, err error)
    Unsubscribe(ctx context.Context, k *Kit) error
}
```

Revised (S2): `CrawlAll`, `CrawlChanges`, `SyncAccess` and `Prune` return
`(Progress, error)`, with `Progress` either `More` or `Done`. `Streamer`
and `Subscriber` are deferred.

Each method is one job run (see Jobs). A method may return a "snooze until"
error for a source rate limit, and reports per-item failures through
`k.Fail(...)` so one bad item does not stop a run (Onyx's
`ConnectorFailure`).

### The kit

One `*Kit` per job run, bound to one connection and one group.

| Part | What it gives the connector |
| --- | --- |
| `k.Spaces` | `Create(type, key)` (content lane; the space starts closed), `SetPolicy(space, policy)` (access lane only), `Delete(space)`, `Get(key)`, `List()`. `policy` is `org.atgrp.policy` or memberspace (S4), or `Unknown` to keep the current audience and mark the pass partial (S8). |
| `k.Members(space)` | memberspace list: `Put(members, read)`, `Remove(members)`, `List()`. Wraps `memberspace/manager`. |
| `k.Roles` | Group roles the connection owns: `Ensure(name)`, `Assign(member, role)`, `Unassign`, `Delete`. Role ids are namespaced `bridge-<connection>-<name>`, letters and hyphens only. Existing group roles can be read and granted, not changed. |
| `k.Records(space)` | `Put`, `Delete`, `PutBlob` in the group's repo. Stamps `origin`, derives deterministic rkeys, clamps field sizes. |
| `k.Identity` | `Resolve(principal) (Member, bool)`, `Watch(principal, tag)`, `Unwatch`. |
| `k.Items` | Durable map external id ↔ (space, collection, rkey, content hash, generation), for idempotent re-crawls, moves and pruning. |
| `k.State` | A small key/value store per connection, and checkpoints keyed by pass and scope: one row per channel, repository or drive, saved after each slice of work once its writes have landed. |
| `k.Credentials` | The connection's credentials. `Get`, and `Refresh`, which stores a rotated token by compare-and-swap and works from any job (S6). |
| `k.Limiter` | A request budget shared by the connection's jobs in one process (pauses are shared across processes; token counts are not): policies keyed by method and path (Slack's tiers, GitHub's separate REST and GraphQL pools), corrected from the source's remaining and reset headers, pausing on `Retry-After`. |
| `k.Config`, `k.Log`, `k.Metrics`, `k.Fail` | Connection settings, including `accessMode`, `mirrorPublic` and the admin's role map. |

`Lifecycle.SetPolicy` must support moving a group-owned space between policy
kinds from trusted code; today it rejects atgrp. `k.Spaces.SetPolicy` validates the new policy, then drops what the old kind
granted (member list, published member records), then applies the new one,
in one transaction. With the access tables (S3) there are no tuples outside
that transaction to drift.

### What the host still enforces

These hold whatever a connector does. None of them limits which policy a
connector picks.

1. **Authority and namespace.** The kit creates spaces only under the
   connection's group, only with types the connector declared, and with
   skeys in the connection's namespace. A connector cannot touch a space it
   did not create.
2. **Only members can be granted.** Every grant call takes a `Member`, a
   value only `k.Identity.Resolve` returns, and only for a current member of
   the group. A raw DID cannot be granted. When a member leaves the group,
   the host removes every grant the kit made for them, without asking the
   connector.
3. **No write grants.** The kit grants read only. Members cannot write in
   bridged spaces.
4. **Closed spaces.** A bridged space has a `closed` flag that the access
   projector reads (S3): a closed space grants only its authority, so
   reads, listings and search all follow. The host closes a new space
   until its first access sync, every space of a connection an admin has
   paused or removed, and, only if the admin set a close-after time, every
   space of a connection whose access sync is older than that (S5).
   Opening a space restores access with no data change.
5. **Fenced writes.** Every kit write checks its lane's lease row in the
   same transaction, so a worker that lost its job cannot write stale
   permissions. Only the access lane may change a policy, a member list or
   a role assignment (S1).
6. **Admin is not a reader.** The atgrp spec separates two kinds of grant
   (`external/atgrp-spec/spec.md` L60-63, L103-112). A space's policy gives
   each role `read` and `write` for members acting as themselves. Role
   records give permissions for acting as the group, such as `space:*`,
   and those apply only to group sessions. So an admin's own token reads a
   bridged space only if that space's policy makes them a reader, and the
   kit never adds the admin role to a policy on its own. Group sessions
   read bridged spaces as they read any other group space, limited as
   always to the session's scopes and the authorizing member's roles. An
   admin can therefore authorize a session that reads every bridged space;
   that is the spec's shared application session, and the application is
   responsible for checking each member's access. Writes and policy
   changes on bridged spaces are refused for group sessions: only the kit
   makes them.
7. **Teardown.** Removing a connection deletes every space, role and state
   row it created, from the host's own records of what the kit did.
8. **Short credentials.** See "Stated limit".

### What each connector must do

These are obligations, checked by the conformance suite, not by the kit.

1. **Policy before content.** Create a space with its final policy before
   writing a record into it.
2. **Unknown means nobody.** If a scope's permissions cannot be read, create
   or leave it readable by no member. An unresolved principal grants
   nothing; `Watch` it so the grant can be made later.
3. **Narrow first.** On an access change, apply removals before additions.
4. **Moves are delete-then-create.** When an item's scope changes, delete it
   from the old space, then write it to the new one.
5. **Revoke at once, delete when sure.** A scope missing from an access sync
   loses its grants in that run; its space is deleted only when a full
   `Prune` confirms it is gone.
6. **Partial runs never widen.** A run that hit its deadline or lost more
   than a set fraction of its reads applies removals only and sweeps
   nothing.
7. **Link sharing is not an audience.** "Anyone with the link" does not
   widen access. Internet-public data is mirrored as public only when
   `mirrorPublic` is on.
8. **Honour `accessMode`.** `mirror` is the connector's own mapping;
   `declared` takes each root scope's audience from the admin's settings;
   `org` makes everything readable by the connection's members; `admins`
   makes everything readable by nobody (a dry run).
9. **An unreadable scope is skipped, and an empty listing is an outage.**
   If a scope cannot be read during a prune or a full crawl, leave its
   space and records alone. A listing that returns nothing for a scope
   that had items is treated as a failed read, not as "all deleted".
10. **Reset cursors when the credential's identity changes.** A different
    bot or integration sees a different slice of the source; the next run
    is a full crawl.

**Conformance suite.** `internal/bridge/bridgetest` provides a fake source
harness and a recording kit. A connector's tests drive scripted source
changes (member removed, channel made private, file moved, permissions
endpoint failing, run cut short) and the suite asserts the obligations above
on the recorded kit calls and on what each test member can then read. A
connector is not registered in pear until it passes.

### Policy guidance for connectors

Not a rule; the starting point each connector adapts.

| Source semantics | Fitting policy | Notes |
| --- | --- | --- |
| An explicit set of people (private channel, DM, a file shared with named people) | `memberspace` | No caps on list size. External groups are expanded to members by the connector. |
| Everyone with an account in the source (public channel, "anyone at acme.com") | `org.atgrp.policy` granting a connection role | The group's default `member` role includes people with no account in the source, so do not grant it. Create one role with `k.Roles` and assign it to members with an active, non-guest account. One role covers every such space with no per-space fan-out. |
| An external group an admin has mapped to an existing group role | `org.atgrp.policy` granting that role | From the connection's role map. |
| Same audience as a parent container, plus extras (file in a shared folder) | `memberspace` of its own | The parent's expanded list plus the extras (S4). Relations are not used for bridged spaces. |
| Nobody (unshared, unknown, quarantined) | `personalspace` | Authority only. |

Limits to design around: an atgrp space takes at most 100 role grants, a
member at most 100 roles, and each role change takes the group lock. A
connector that creates a role per external group will hit these; expanding
groups to members in a memberspace will not.

### Identity: mapping external accounts to members

Two record types, both written by the group into a group-owned space
`network.habitat.identity/self`. The space uses `org.atgrp.policy` with read
for the group's admin role only, because it holds emails.

- **`network.habitat.identity.link`** — an attestation by the group that an
  external identity belongs to a member.

  ```json
  {
    "subject": "did:web:...member",
    "identity": { "kind": "email", "value": "ana@acme.com" },
    "attestation": {
      "method": "oidc | oauth | domain | admin",
      "issuer": "https://accounts.google.com",
      "attestedBy": "did:...admin (admin method only)",
      "at": "2026-12-07T00:00:00Z"
    }
  }
  ```

  `identity.kind` is `email` or `account`; an account carries `source` and
  `externalId` (`slack`, `U123`). Methods:

  | Method | Evidence |
  | --- | --- |
  | `oidc` | The member signed in with an IdP that returned this verified email. Written on every Google sign-in. |
  | `oauth` | The member connected this account through `mcpgateway` and the provider reported it as theirs. |
  | `domain` | The email is in the org's mapped domain and the DID was minted for it by `identity.EmailResolver`. Lets us grant access before first sign-in. |
  | `admin` | A group admin asserted the mapping. Recorded with the admin's DID. |

- **`network.habitat.identity.claim`** — optional, written by the member in
  their own repo in the same space once write is granted to them for that
  collection. It lets a member with their own atproto account propose a link
  that an admin then attests. Later phase.

A member may have many links. The group's attestation is the only thing
`k.Identity` trusts. A table `identity_links (group, kind, source, value, did)` is a
derived index of these records, rebuilt from them, used for lookups in both
directions. `emaildomain.member_emails` stays as is and feeds `domain` links.

**Resolving a principal:**

1. `account` → email through the connection's synced accounts, when the
   source reports a verified email; otherwise only a direct `account` link.
2. `email` or `account` → DID through `identity_links`.
3. For an unlinked email in the mapped domain, mint the DID
   (`ResolveEmailIdentity`) and write a `domain` link.
4. Anything still unresolved returns `false`. It grants nothing.
5. A DID resolves to a `Member` only while it is a **member of the group**.

A connector calls `k.Identity.Watch(principal, tag)` for each principal it
could not resolve, or whose grant it must later undo. When a link is written
or removed, or a membership is created, a `bridge.identity` job calls the
connector's `IdentityChanged` with the principal and its tags, and the
connector grants or revokes. A member leaving the group is handled by the
host directly (rule 2 above) and the connector is told afterwards.

### Records

Shared lexicons under `network.habitat.bridge`, so apps can read any source
without knowing it; a connector may also emit its own collections.

- `network.habitat.bridge.document` — `title`, `text` (markdown, may be
  truncated), `truncated`, `file` (blob, optional), `mimeType`, `url`,
  `createdAt`, `updatedAt`, `origin`.
- `network.habitat.bridge.message` — `text`, `replyTo`, `thread`,
  `createdAt`, `editedAt`, `attachments`, `origin`.
- `network.habitat.bridge.defs#origin` — on every bridged record:
  `connection` (rkey of the connection record), `source`, `externalId`,
  `url`, `author { externalId, name, did? }`. Consumers must honour `origin`
  only on records in the group's own repo, as Colibri does.
- `network.habitat.bridge.scope` — one record with rkey `self` in each
  bridged space, written by `k.Spaces.Create`: `name`, `url`, `source`,
  `parent`. Lets an app label a space after syncing it.

Record keys are deterministic: messages use a TID derived from the creation
time with clock id seeded by `sha256(connection, externalId)` (Colibri's
`tidAt`), so they sort by time; documents use base32 of the same hash.
Re-crawling writes the same key.

Size: record values over the 1 MiB limit have `text` truncated and
`truncated: true`; the `url` points at the source. Files over 5 MiB are not
copied; the record carries extracted text and the link. `k.Records` clamps
field lengths to the lexicon limits (Colibri's `fit`).

### Connection record and credentials

- `network.habitat.bridge.connection` — written by the group into its members
  space when an admin installs a connector: `source`, `name`, `config`
  (non-secret), `enabled`, `accessMode`, `mirrorPublic`, `roleMap`,
  `createdBy`. It is the
  visible, revocable authorization. Deleting it or setting `enabled: false`
  stops the connection; deleting it also deletes every space it created.
- Secrets never go in records. Table `bridge_connections` holds
  `credentials_enc` (`encrypt.EncryptCBOR`), status and schedule.
- Org-level credentials are obtained by an admin install flow per connector
  (OAuth app install for Slack; a service account with domain-wide delegation
  or an admin OAuth grant for Google). The OAuth client plumbing in
  `mcpgateway` presets is reused where the provider is the same.

### Host state

Under `internal/bridge`, GORM, both dialects. All of it is written through
the kit.

| Table | Purpose |
| --- | --- |
| `bridge_connections` | Connection id, group, source, settings, enabled, paused, schedule, close-after. Not written by jobs (S6). |
| `bridge_leases` | Connection, lane, holder, until. The per-lane lock and the fence. |
| `bridge_credentials` | Connection, encrypted credentials. Changed by compare-and-swap only. |
| `bridge_runs` | Connection, pass, last started, last done, `access_synced_at`, health. |
| `bridge_spaces` | Connection, key, space URI, policy kind, `closed`, name. Every space the kit created. Drives teardown and the closed flag. Listing for members comes from `space_grants` (S3). |
| `bridge_grants` | Space or role, member DID, how granted. Every grant the kit made. Drives "member left the group" and teardown. |
| `bridge_roles` | Roles the connection created. |
| `bridge_watches` | Connection, principal, tag. Indexed by principal. |
| `bridge_items` | Connection, external id, space, collection, rkey, content hash, generation. Unique on (connection, external id) and on (space, collection, rkey). |
| `bridge_state` | Connection, key, value: checkpoints and connector key/value. |
| `bridge_failures` | Connection, external id or scope and time range, reason, attempts, last tried. |
| `bridge_events` | Connection, dedupe key (unique per connection), received time, payload, handled time. The push inbox. |
| `identity_links` | Derived index of link records. |

Connectors that need to remember source groups or accounts between runs
(group id → members, Slack user id → email) keep them in `k.State` or in
tables of their own.

**Stated limit.** A revocation at the source reaches a member's apps within
one access-sync interval (or the push event's delay) plus the space
credential lifetime, provided syncs are succeeding. While they are failing,
readers keep the last known permissions unless the admin set a close-after
time (S5). Habitat can revoke a credential
only by `(space, jti)` and keeps no map from a reader to their issued
credentials, so there is no per-reader revocation; building one is out of
scope. Instead, credentials for `network.habitat.bridge.*` space types are
issued with the proposal's 10-minute default lifetime rather than the
60-minute maximum. Worst case is therefore about 20 minutes at default
cadence. Data an app has already synced is not recalled, which is the
proposal's own stance (0016 L1009-1013). Admins see this in the connection's
settings.

### Scale

One space per DM and per individually shared file means a group can own very
many bridged spaces. The design target is **100,000 bridged spaces per
group**. Two existing paths walk every space the
group has written to and must be changed in phase 1 so they skip or index
bridge space types: `AuthorizeGroupScopes` at group-token issuance
(`atgrp/access.go:222-237`) and writer reconciliation on a role change under
the group lock (`atgrp/writes.go:47-57`). Bridged spaces have no member
writers, so reconciliation has nothing to do there. Connectors should also
prefer the coarsest scope that is still exact.

### Ideas taken from Onyx's permission sync

Onyx's permission sync is under its enterprise licence. We read it for how
it is shaped and wrote our own design; nothing is copied. What we adopt, and
where we differ:

| Onyx does | Here |
| --- | --- |
| Permissions sync on their own schedule through a slim listing, apart from content (`DocSyncConfig.doc_sync_frequency`). | `AccessSyncer`, on its own job and queue. |
| Some sources also read access on every content run, because new content can change who may read it (`every_index_should_sync`). | Connector obligation 1: a crawl creates or updates a space's policy before writing into it. |
| A document already stored but missing from the new listing is set to private at once (`generic_doc_sync`); deletion is the pruning job's work. | Connector obligation 5. |
| External groups are stored as "group id → member emails" and replaced by mark-stale, upsert, delete-stale (`upsert_external_groups`). | Left to each connector, with a generation column in `k.Items` as the model. The sweep runs only after a run that completed. |
| A group sync has a hard deadline and fails as a whole when more than a set fraction of groups could not be read (`MAX_FAILED_ENTITY_FRACTION`), instead of applying a partial picture. | Connector obligation 6. The kit carries the run's deadline and failure count and exposes `k.Partial()`. |
| Writes from a sync attempt are fenced by the attempt's lease, so a worker that lost its lease cannot write stale permissions. | Host rule 5. |
| When the API returns no permissions for a Drive file, access falls back to the crawling user only. | Stricter: obligation 2, nobody. |
| Each connection has an access type: public to all users, private to chosen groups, or synced from the source. | `accessMode` on the connection: `mirror`, `org`, or `admins` (obligation 8). |
| Drive inheritance is modelled by using the parent folder id and the shared drive id as group ids on the document. | The Drive connector's choice: relationspace with a relation to the parent. |
| An "anyone" share makes a document public, through groups flagged `gives_anyone_access`. | Differs: obligation 7. |
| Sources that cannot list permissions are filtered after the search by asking the source (`CensoringConfig`). | Not recommended, for the same reason as `managedspace`: sync consumers hold the data, so there is no query to filter. Such sources use `accessMode: admins` or are not bridged. |
| Unknown emails on an ACL get placeholder users, so access is ready when they sign up. | The `domain` link method and `k.Identity.Watch`. |

### Findings from the connector assessments

`2026-12-11-bridge-connector-assessments.md` checks Slack, GitHub, Google
Drive and Notion against this design. It changed the design in these ways:

- **`declared` access mode.** Some sources cannot report permissions
  (Notion has no page ACL API). In `declared` mode an admin states the
  audience of each root scope in the connection's settings: the connection
  role, an existing group role, a list of members, or nobody. A root with
  no declared audience is readable by nobody. `accessMode` is now one of
  `mirror`, `declared`, `org`, `admins`.
- **Account links come early.** GitHub has no verified email without SAML
  or a verified domain. The `account` identity kind with the `oauth` method
  (the member signs in to the source through Habitat) moves from phase 5 to
  phase 2.
- **Push comes before Slack.** Slack polling cannot see edits, deletes or
  late thread replies. Push moves from phase 5 to phase 3, ahead of the
  Slack connector.
- **New connector obligation: an unreadable scope is skipped.** A scope
  that could not be read during a prune or a full crawl is left as it is,
  never treated as empty.
- **Coverage is reported.** A connection records what it could not reach
  (`k.Unreachable(kind, name, reason)`: a private channel the bot is not
  in, a repository outside the install), and the admin UI lists it.
- **Install can have manual steps.** A connector declares its install
  steps; some are a link and a field to paste into (a Slack app manifest,
  a Google delegation client id, a Notion webhook token).
- **Prune cadence is per connector.** Sources with no id-only listing
  (Slack, GitHub) prune weekly, not daily.


Four passes exist, and they are different things:

| Pass | Reads | Catches | Cost |
| --- | --- | --- | --- |
| **Full crawl** (`CrawlAll`) | Every item, with content. | Everything, including what earlier runs missed. | High. Hours for a large source. |
| **Incremental crawl** (`CrawlChanges`) | Items changed since the connector's cursor. | New and edited items. Usually **not** deletions, and not permission changes. | Low. |
| **Prune** (`Prune`) | Every item id and its scope, no content. | Deletions and moves. | Medium. |
| **Access sync** (`SyncAccess`) | Every scope's permissions, no content. | Permission changes. Always full, never incremental. | Medium. |

Permissions are never synced incrementally. A missed permission change is a
leak, so that pass always reads the whole picture, under a deadline.

**Sources that cannot do incremental.** Some have no "modified since" filter
or change feed. Such a connector implements only `FullCrawler`. The host
then runs a full crawl at the connection's crawl cadence, with a long
default (24 h instead of 15 min). This is affordable because `k.Records`
skips an item whose content hash is unchanged, so a full crawl that finds
nothing new writes nothing.

**Cursors belong to the connector.** A time window does not fit every
source: Drive has a change-feed page token, Slack a latest timestamp per
channel. The connector keeps whatever cursor it needs in `k.State` and
saves it only after the batch it covers is written. The host tracks only
when each pass last completed.

**When a full crawl runs:**

1. **Backfill**, once, when a connection is installed. Admin-started,
   lower priority, reports progress.
2. **Cursor lost.** `CrawlChanges` returns `ErrCursorExpired` (Drive page
   tokens and Slack history both age out); the host schedules a full crawl.
3. **Mapping changed.** A connector reports a `MappingVersion() int`. When
   it is higher than the version the connection last completed a full crawl
   with, the host schedules one, so a connector upgrade that changes how
   records are shaped re-writes them.
4. **After a long suspension**, longer than the connector's stated cursor
   lifetime.
5. **On an admin's request**, as a repair.
6. **On the crawl cadence**, for a connector with no incremental pass.

A full crawl is resumable: its position is a checkpoint in `k.State`, so a
restart continues and does not begin again. It also runs in an item
generation (`k.Items.BeginGeneration`). When a full crawl **completes**,
every item not touched in its generation is gone from the source, so a
completed full crawl does the prune's work too. A full crawl that was cut
short or was partial sweeps nothing.

**Items that failed.** One unreadable file must not stop a run or hold the
cursor back, or the run would retry the same window for ever. `k.Fail`
records the item (or the scope and time range) in `bridge_failures`. The
cursor moves on. The next incremental run first retries what
`k.Retries()` returns, as Onyx's `ConnectorFailure` and resolver do. An
item that keeps failing is shown in the admin UI after five attempts and
retried daily.


Sources differ. Some push changes (Slack Events API, Google Drive change
notifications, Gmail through Pub/Sub, Notion webhooks); some only answer
when asked. Even among those that push, what arrives differs: Slack sends
the message itself, Drive sends only "something changed, go read the change
feed", and Drive subscriptions expire within days and must be renewed.

The rule: **polling is the baseline every connector has, and is what
correctness rests on. Push is an optional speed-up on top.** Webhooks get
dropped, arrive out of order, and stop silently when a subscription lapses,
so nothing may depend on receiving one.

- **Poll-only connector:** implements `FullCrawler`, `AccessSyncer`,
  `Pruner`, and `IncrementalCrawler` where the source allows.
  Freshness is the job cadence (10 minutes for permissions by default).
- **Push-capable connector:** also implements `EventReceiver` (the source
  calls us), with `Subscriber` if the source needs it, or `Streamer` (we
  hold a connection open to the source).

A stream needs no public endpoint and no signature check. A
`bridge.stream` job, one per connection, calls `Stream` and restarts it
with backoff when it drops. `emit` stores each event in the same
`bridge_events` inbox and returns only once it is stored, so the connector
acknowledges to the source after the event is durable and the source
redelivers anything lost. From the inbox on, a streamed event and a
webhook event are handled identically. Slack uses a stream.

How an event travels:

1. The source calls `POST /bridge/events/{source}/{connectionID}`.
2. The handler loads the connection's webhook secret and calls
   `VerifyEvent`. A bad signature is a 401. A handshake (Slack's
   `url_verification`) is answered directly. Nothing else happens in the
   request.
3. Each event in the receipt is stored in `bridge_events` (connection,
   dedupe key from the source's event id, received time, payload) and the
   handler returns 200. A repeated dedupe key is dropped. This is Onyx's
   event-inbox pattern.
4. A `bridge.event` job, unique per connection, on the `bridge_access`
   queue, drains the inbox in order through `HandleEvent`. It runs under the
   same per-connection lock and fence as every other job, and the connector
   obligations apply unchanged: an event that adds a reader and removes
   another applies the removal first.
5. `HandleEvent` either applies the change through the kit, or, when the
   event is only a hint, asks for a targeted run with
   `k.Request(AccessSync | CrawlChanges, scopeKey)`. That enqueues the ordinary
   job narrowed to one scope, so the hint path and the poll path share one
   implementation.

What push does not change:

- **Staleness.** Only a completed `SyncAccess` stamps `access_synced_at`.
  Events never do, so a connection whose webhooks keep flowing but whose
  full permission sync keeps failing still shows as unhealthy, and is
  closed if the admin set a close-after time (S5).
- **Polling continues**, at a slower cadence while push is healthy. A
  connector declares two sets of cadences: without push (10 min access,
  15 min crawl) and with push (60 min access, 60 min crawl). Push counts as
  healthy while the subscription is live and an event or a source heartbeat
  arrived within the connector's stated window; otherwise the host falls
  back to the faster cadence on its own.
- **Pruning** stays a full listing every 24 h. It is what catches a missed
  delete event.

Subscriptions: a `bridge.subscribe` job calls `Subscribe` when a connection
is created and again before `expires`. Teardown calls `Unsubscribe`. The
callback URL and a per-connection webhook secret are made by the host; the
secret is stored encrypted beside the credentials.

The conformance suite runs every scenario a second time through events for
a harness that supports push, and adds two: **dropped events** (the source
changes, no event is delivered, and the next poll still converges) and
**replayed and reordered events** (the end state is the same).

### Connector helpers, after Airbyte

Airbyte builds most API connectors from a few composable parts. We do not
adopt its declarative manifests: we have four connectors, and their hard
part is permission logic. We take the parts as a small optional Go package,
`internal/bridge/source`, that connectors call from ordinary code:

| Helper | What it does |
| --- | --- |
| Response classifier | An ordered list of rules per source: status, body predicate or header → success, retry, ignore, fail, rate-limited. First match wins. "Ignore" is always a named rule and is logged; anything unmatched fails. |
| Backoff chain | `Retry-After`, then a reset-at header with a floor and a ceiling, then exponential. Applies only to responses classed as rate-limited or retry. A body that does not parse is retried, never read as an empty page. |
| Budget | `k.Limiter`, above. |
| Paginator | Token in, token out. All paging state is in the token, so concurrent scopes share nothing. |
| Window cursor | Start, end, step, lookback; slices come oldest first, and the checkpoint moves after each slice. A newest-first mode stops paging once records are older than the cursor. |

A connector's terminal errors fall into three classes, which decide what
the job runner does:

| Class | Examples | Runner |
| --- | --- | --- |
| Config | Credentials rejected, scope revoked, app uninstalled, a declared root gone. | Pause the connection's jobs and show the remedy to admins. No retry. Readers keep the last known permissions unless a close-after time is set (S5). |
| Transient | Rate limit, source outage. | Snooze until the time given. Does not consume a retry. |
| System | Anything else. | Retry, then record in `bridge_failures`. |

Two rules for cursors follow from Airbyte's Slack and GitHub sources. A
parent's cursor never stands in for its children's (a reply on an old
thread does not move the thread's message), so child changes need push, a
child cursor or a sweep. A closed scope (an archived channel, an archived
repository) leaves the incremental partitions, and full crawls and prune
still visit it.

Each connector declares its settings as a JSON Schema with secrets marked.
The admin form and `CreateConnection` validation come from it.

### Jobs

Bridge jobs run on the existing `internal/jobs` queue (River). Each job kind
is a `river.JobArgs` with a `river.Worker`, registered with `jobs.AddWorker`
where pear builds its queue, as `repoupdate` and `notify` do. Jobs caused by
a write (a link record, a membership change) are inserted with
`Queue.InsertTx` in that write's transaction.

`internal/jobs` needs two small additions, as options on `jobs.New`:

- **Named queues** with their own worker limits: `bridge_access` (permission
  and identity work), `bridge_content` (incremental crawl, prune, teardown)
  and `bridge_backfill` (full crawls only). A backfill cannot starve a
  permission sync, an incremental crawl, or pear's existing jobs on the
  default queue.
- **Periodic jobs** (`river.PeriodicJob`), for the scheduler tick.

What River gives us that the design needs:

- Durable jobs with leases, retries with backoff, and a rescuer for jobs
  whose worker died.
- **Unique jobs**, for de-duplication (one `bridge.access` per connection).
- **Snooze**, for a source rate limit (`Retry-After`), without spending an
  attempt.
- **Periodic jobs** with leader election, so the schedule runs once however
  many pear processes there are.
- **Enqueue inside the caller's transaction**, so "link written" and
  "`bridge.identity` enqueued" commit together.
- Queues with their own concurrency, so access jobs are not starved by a
  backfill.

What we add on top (revised, S1): two lanes per connection, access and
content, each with its own lease row in `bridge_leases`. A job takes its
lane's lease before calling the connector and snoozes if it is held. The
lanes do not wait for each other. A job that needs to run again snoozes;
it never inserts itself, because a running job cannot be inserted again
under its unique key.

**Fairness between groups.** Workers are shared by every group on the
host, so the queues are what keeps one group's work from delaying
another's:

- Each connection runs at most one job per queue at a time, so no group
  takes more than one worker of a queue per connection.
- Full crawls have their own queue with a small worker limit. However many
  groups install or re-walk at once, they wait for each other and never
  for a worker that incremental crawls or permission syncs need.
- A full crawl runs in slices. After about ten minutes it saves its
  checkpoint and re-enqueues itself at the back of `bridge_backfill`, so
  waiting backfills take turns and one large group does not hold a worker
  for hours.
- A full crawl and an incremental crawl of the same connection do not run
  together (both are in the content lane). A content pass returns `More`
  after about ten minutes, so between slices the other content job gets
  its turn. Access work is in its own lane and never waits for either.
- Rate limits are per connection, so a group that exhausts its source
  quota slows only itself.

Scheduling: one periodic job, `bridge.schedule`, runs every minute and
inserts whatever is due for each connection as a unique job, from the
cadence and last-run columns in `bridge_connections`. Cadences therefore
live in our table, per connection, and not in River's static periodic list.

Workers run inside pear with the rest of the queue. Jobs and failures are
visible in `/riverui`; the admin UI shows the per-connection view.

Onyx, for comparison, uses Celery with a Redis broker: a beat process
enqueues "check for X" tasks every 15-30 seconds, several worker pools
(`light`, `heavy`, `docfetching`, ...) run them, Redis holds locks and
fences, and Postgres holds attempt rows. We get the same roles from River
with no broker and no second datastore.

**Database.** Production is Postgres. On SQLite (development and tests)
the per-connection lock has no advisory locks, so it falls back to a
conditional update on a `locked_until` column in `bridge_connections`; the
builder may use that one mechanism on both dialects. If SQLite is later
removed from pear, the bridge needs one migration set instead of two and no
dialect branches.

Alternatives not chosen: a hand-rolled queue generalising
`space_repo_updates` (we would rebuild what River has), and Temporal or
similar (a service to operate).

| Job kind | Runs | Queue | Default cadence |
| --- | --- | --- | --- |
| `bridge.access` | `AccessSyncer.SyncAccess`. On success the host stamps `access_synced_at`. | `bridge_access` | 10 min |
| `bridge.identity` | `IdentityWatcher.IdentityChanged` for one principal or member. | `bridge_access` | on event |
| `bridge.crawl` | `IncrementalCrawler.CrawlChanges`, after retrying recorded failures. | `bridge_content` | 15 min |
| `bridge.full` | `FullCrawler.CrawlAll`, one slice at a time; re-enqueues itself until done. Reports progress. Sweeps untouched items when it completes. | `bridge_backfill` | on install, and on the triggers in "Full and incremental"; every 24 h for a connector with no incremental pass |
| `bridge.prune` | `Pruner.Prune`. | `bridge_content` | 24 h |
| `bridge.event` | `EventReceiver.HandleEvent` for each stored event of one connection, in order. | `bridge_access` | on event |
| `bridge.stream`, `bridge.subscribe` | Deferred (see "Deferred, not dropped"). | | |
| `bridge.watchdog` | Host only: mark connections unhealthy when their access sync is stale or their credentials fail; close their spaces only where the admin set a close-after time (S5). | `bridge_access` | 5 min |
| `bridge.teardown` | Host only: delete all spaces, roles and state for a removed connection. | `bridge_content` | on event |

Cadences are per connector defaults, overridable per connection.

### How members and apps find and read bridged data

- **Read path is unchanged.** Apps get a space credential and sync, or
  subscribe to `network.habitat.space.subscribe` filtered by collection. The
  stream already authorizes each event per subscriber.
- **Discovery.** New query `network.habitat.bridge.listSpaces` returns the
  bridged spaces the caller can read, filterable by connection and space
  type, with name and URL. It is answered from `space_grants` (S3) for the caller
  and their group roles, joined to `bridge_spaces` for the name and URL.
  This closes the gap that `listSpaces` only shows spaces the caller has
  written to.
- **Scopes.** An app asks for
  `space:network.habitat.bridge.slack.channel?authority=<group>&action=read`.
- **Search.** Writes go through `spaces.Store`, so the search indexer sees
  them through `Notifier`. Audiences come from `space_grants`, so results are
  filtered correctly and a closed space has none (S3). The bridge collections are added to the default indexed set
  in `searchconfig`.
- **Admin UI.** Install a connector, see connection health, last runs,
  failures, watched principals (source identities that match no member), and
  closed spaces.

### Worked examples

How the first two connectors would use the kit. These are those connectors'
choices, not rules of the system.

**Slack.** One space per channel or conversation.

| Slack | Policy | How |
| --- | --- | --- |
| Public channel | `org.atgrp.policy` | Grant read to the role `bridge-<conn>-members`, assigned to members with an active, non-guest Slack account. |
| Private channel, group DM, DM | `memberspace` | Members resolved from Slack user ids. |
| Slack Connect channel | `memberspace` | Our workspace's members only. |

The connector maps Slack user ids to emails from `users.list` and keeps the
map in `k.State`. Messages are `bridge.message` records; files are
`bridge.document`.

**Google Drive.** One space per container whose sharing differs from its
parent.

| Drive | Policy | How |
| --- | --- | --- |
| Shared drive, or a folder with its own sharing | `memberspace` | Each resolved user and each expanded Google Group member (S4). |
| File or folder with no sharing of its own | none | Its records go in the container's space. |
| File with extra people beyond its folder | `memberspace` | Its own space: the folder's expanded list plus the extras. |
| Unshared file in someone's My Drive | `memberspace` | The owner only. |
| "Anyone at acme.com" | `org.atgrp.policy` | The connection's members role. |
| "Anyone with the link" | no effect | — |

## Decided in review

1. **Admins and bridged spaces.** An admin's own token does not read
   bridged spaces unless a space's policy makes them a reader. Group
   sessions read them like any other space (host rule 6).
2. **Scale target.** 100,000 bridged spaces per group. The two paths that
   walk every group space are reworked in phase 1 (see Scale).

## Phasing

Revised for the simplified approach. The first list is the new order; the
second is the original, kept for reference to the test implementation's
plans.

0. Main's access tables, steps 4-6, with the per-space closed flag (S3).
1. Jobs with two lanes and `bridge_leases`; host state as revised; the kit
   (`Spaces`, `Members`, `Roles`, `Records`, `Items`, `State`,
   `Credentials.Refresh`); explicit pass results; the closed flag; the
   conformance suite and a reference connector with full and incremental
   paths.
2. Identity from verified email: link records, the derived index,
   `k.Identity` with `Watch`; `bridge.listSpaces` on `space_grants`; short
   credentials.
3. The `source` helpers, `k.Limiter`, the settings schema, policy-kind
   change, and webhook push (`bridge_events`, the events endpoint,
   `EventReceiver`).
4. Slack connector by polling and webhooks; admin endpoints and UI,
   including health and the coverage report.
5. GitHub connector.
6. Google Drive connector with memberspace per container; `Subscriber`.
7. Notion and the `declared` access mode; account links by source sign-in;
   `Streamer`.

Much of the test implementation carries over: the kit, item map, sweep,
identity links, `source` helpers, limiter, settings schema, kind change
and the conformance suite. The parts to rebuild are the job runner (lanes,
leases, pass results), the suspension and staleness code (replaced by the
closed flag), discovery (replaced by `space_grants`) and credentials
storage.

Original phasing:

1. The `internal/jobs` additions, host state, the kit (`Spaces`, `Members`,
   `Roles`, `Records`, `Items`, `State`), host rules 1-7 including the kill
   switch, the conformance suite, and a fake in-memory connector that passes
   it.
2. Identity link records, the derived index, `k.Identity` with `Watch`;
   the `oidc`, `domain` and `oauth` methods, including `account` links made
   by signing in to a source; `bridge.listSpaces`; short credentials.
3. Push: the `internal/bridge/source` helpers and `k.Limiter`, `bridge_events`, `Streamer` and the stream job, the events
   endpoint, `EventReceiver` and `Subscriber`, and the two extra conformance scenarios. Policy-kind
   changes across the group policy.
4. Slack connector, connection record, admin install flow with manual
   steps, coverage report, admin UI.
5. GitHub connector.
6. `k.Relations`, Google Drive connector.
7. `declared` access mode and its settings UI, Notion connector. The
   `admin` link method and member claims.

## Left to the builder

- Exact Go type names and package split under `internal/bridge`.
- The shape of the named-queue and periodic-job options on `jobs.New`.
- How `Lifecycle.SetPolicy` is opened up for policy-kind changes.
- Whether group-owned `memberspace` spaces are created
  through `spacepolicy.Lifecycle` directly or through a new trusted method on
  `atgrp.Store` (today `atgrp.Store.CreateSpace` accepts only atgrp policy).
  Either way they must stay out of the `org.atgrp.space` index.
- Text extraction for Drive file types.
- Metrics and log fields, following `internal/telemetry`.
