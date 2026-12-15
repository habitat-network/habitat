# Bridges phase 2: identity from verified email, listing, short credentials — Implementation Plan

Rewritten 2026-12-15 for the simplified design; the first version of this plan is in git history.

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking. Use the repo's `go-tdd` skill for every Go task.

**Goal:** Connectors turn a verified email into a group member through link records the group holds; link and membership changes reach connectors through `bridge_identity` jobs without waiting for a sync; members list the bridged spaces they can read; credentials for bridged spaces live ten minutes.

**Architecture:** Link records (`network.habitat.identity.link`) live in a host-only identity space of each group. A synchronous `RecordsWritten` listener keeps the derived table `identity_links` in step and, in the same transaction, inserts `bridge_identity` jobs (lane access) for every connection watching an affected principal. `NewLinkResolver` resolves emails through links, minting a `domain` link for an email at the group's own mapped domain. `network.habitat.bridge.listSpaces` pages over `space_grants` through a new bounded `access.Queries` method and joins `bridge_spaces` for name and connection. Account links made by signing in to a source are phase 7.

**Tech Stack:** Go, GORM (Postgres and SQLite), River via `internal/jobs`, `internal/spaceevents`, `internal/access`, goose + Atlas migrations, `habitat-lexgen`, testify.

**Spec:** `docs/superpowers/specs/2026-12-07-external-bridges-design.md` — "Simplified approach" (S1, S3, S5, S8, "Names shared by the phase plans", "Deferred", "Cost"), "Identity: mapping external accounts to members", "What the host still enforces" (2, 4, 6, 8), "Stated limit", "How members and apps find and read bridged data", "Scale", revised "Phasing" item 2. Access tables: `docs/superpowers/specs/2026-12-09-access-index-syncer-design.md` sections 1 and 4. Lessons: `docs/superpowers/plans/2026-12-14-bridges-implementation-findings.md` (cited as F<n>).

## Global Constraints

- Target a fresh branch from main after phases 0 and 1. PR #1838 is a reference to port from, never merged. Each task names what it ports.
- **Only host code writes link records.** No XRPC method, group session, member token, space create or space import may create, write, read or manage a `network.habitat.identity` space. The group's attestation is the only thing `k.Identity` trusts.
- **Only members are granted** (host rule 2). `k.Identity().Resolve` returns a `Member` only for a DID that is a current member of the connection's group at the call. A link to a non-member is stored and grants nothing.
- **Nothing is linked or minted across orgs.** The resolver mints (`ResolveEmailIdentity`) only for an email whose domain `emaildomain.Store.LookupDomain` maps to this group, and only uses a DID whose `GetOrgDID` is this group (F90, F199).
- **Link methods indexed in this phase: `oidc`, `domain`.** The lexicon also knows `oauth` and `admin`; records with those methods are stored but not indexed until phase 7 adds them. `identity.kind` `account` is valid in the record, the index and `Principal`; nothing in this phase writes one.
- **Stated limit (F197):** members whose only email is personal (not at a domain mapped to the group) cannot be matched in this release. Source accounts with no matching email are shown to admins (Task 6 read; endpoint phase 4).
- Identity space: type `network.habitat.identity`, skey `self`, policy `org.atgrp.policy` with **no grants**, `Unlisted: true`. The enforcer admits only the authority; group sessions are refused there for read too (F230, F236 — owner decision, kept).
- Link record key: lowercase unpadded base32 of `sha256(NormalizePrincipal(p).String())`. One link per principal per group.
- `Watch`/`Unwatch` silently ignore a principal that does not normalize (S8, F275, F301). Watch keys and `IdentityChange.Principal` are normalized (F258).
- Identity jobs: kind `bridge_identity`, queue `bridge_access`, lane access. They never wait for the content lane.
- **Link appears → member can read, worst case:** the commit's `bridge_identity` job starts at commit (River LISTEN; else ≤ 1 s poll), waits only for an access-lane job already holding the connection's access lease (busy snooze, phase 1), runs `IdentityChanged`, whose `Members.Put`/`SetAudience` re-projects `space_grants` in its own transaction. Worst case = the rest of the running access sync (all of its slices: a `More` pass snoozes with no delay and may retake the lease first) + one busy snooze + the identity job; typically seconds. Without a watch on the principal, the next access sync (default cadence 10 min) + its run.
- Short credentials: `utils.BridgeSpaceCredentialTTL = 10 * time.Minute` for every `network.habitat.bridge.*` space type; the verifier rejects such a credential with no `iat`, or with `exp - iat > BridgeSpaceCredentialTTL + 5 s`.
- Scale: 100,000 bridged spaces per group. No request path here reads every bridged space, link or watch of a group.
- **Lock order** (F150, F195, F267): connection lease row → grant rows → group lock → repo lock. `EnsureIdentitySpace` takes the group lock only to create or heal the space, in **its own earlier transaction**, released before a link write takes the identity repo's lock (F299); on the fast path it takes no lock (F264).
- Both dialects. `internal/db/testutil.NewDB` is SQLite; `bridgetest` and `keyvaltest` switch to Postgres on `HABITAT_TEST_PGURL`. Anything that takes a lock gets a Postgres test (F150, F261). Plan-shape tests assert properties (no sequential scan, no unbounded sort, cursor-bounded index condition) after `ANALYZE`, never index names (F277).
- Commands (no `moon`, no Docker; `.superpowers/sdd/ENV.md`):
  - Postgres: `pg_ctlcluster 16 main start`; `export HABITAT_TEST_PGURL='postgres://habitat:habitat@localhost:5432/habitat_test?sslmode=disable'`.
  - Tests: `go test -count=1 <pkgs>` with the variable set, then `env -u HABITAT_TEST_PGURL go test -count=1 <pkgs>` for packages that switch.
  - Lexicons: `habitat-lexgen`; `git status --short api/`; keep only files for lexicons this task added; delete the six unrelated generated files (`api/habitat/{apps,authGroup,authMember,docs,docs_comments,drop}.go`).
  - Migrations, from `cmd/pear`: `export ATLAS_POSTGRES_DEV_URL='postgres://habitat:habitat@localhost:5432/atlas_dev?sslmode=disable&search_path=public'`; `mkdir -p .atlas && go run ./schema postgres > .atlas/postgres.sql && go run ./schema sqlite > .atlas/sqlite.sql`; `atlas migrate diff --env sqlite <name> && atlas migrate diff --env postgres <name>`; then the `migration-check` loop in ENV.md (no drift either dialect).
  - Before each commit: `golangci-lint fmt <changed package dirs>` and `golangci-lint run <changed packages>`. Never format from the repo root. Never `git stash` (F234).
- Every helper added to `bridgetest` has a test in `bridgetest` (CI's 60 % per-file coverage gate, F212).
- Commit messages: `lexicons: …`, `atgrp: …`, `bridge: …`, `access: …`, `pearserver: …`, `utils: …`, `pear: …`. No model name anywhere, trailers included (F145).

## Review Focus

1. **A source returns `Ana@Acme.com` or a malformed address.** The mixed-case watch fires when ana's link changes; the malformed one is skipped without failing the access sync. Pinned in Task 5 (`TestWatchNormalizes`, `TestWatchIgnoresMalformed`).
2. **A link lands while the connection's access sync is running, or changes again while its identity job runs.** The identity job snoozes behind the access lease (never behind content), and a change committed during its run makes it run again rather than finish on stale reads (F163). Pinned in Task 6 (`TestIdentityJobWaitsOnlyForAccessLane`, `TestIdentityJobRerunsWhenViewMoves`).
3. **A member leaves and rejoins within a minute.** Grants are gone at the leave's commit (phase 1 hook); after rejoin the member reads nothing until the connector grants again, which the rejoin's identity job triggers. Pinned in Task 6 (`LeaveRevokesAtCommit`, `RejoinGrantsViaIdentityJob`).
4. **Forged links.** A link record written by a group session, by a member, under a user's own `network.habitat.identity/self`, by import, or into a space hosted elsewhere never enters `identity_links`, and a group session cannot read the identity space. Pinned in Task 2 and Task 4.
5. **`listSpaces` for a member of a group with 50,000 bridged spaces, a closed space, and a token scoped to one space type.** Bounded statements per page, closed spaces absent, out-of-scope types absent, pages may be short while a cursor is returned. Pinned in Task 7 and Task 8.

---

## File structure

| File | Responsibility | From PR #1838 |
| --- | --- | --- |
| `lexicons/network/habitat/identity/link.json` | Link record | unchanged |
| `lexicons/network/habitat/bridge/listSpaces.json` | Listing query | changed (description, errors) |
| `internal/syntax/reserved.go` | `IdentitySpaceType`, `IdentityLinkCollection`, `IsHostReservedSpaceType` | unchanged |
| `internal/atgrp/identity.go`, `guard.go`, `writes.go` | Identity space, refusals | unchanged |
| `internal/spacepolicy/enforcer.go` | `hostOnly` rule | unchanged |
| `internal/authn/caller_group_session.go`, `caller.go` | Group-session refusals incl. read | unchanged |
| `internal/pearserver/space_create_space.go`, `space_migration.go`, `space_list_spaces.go` | Create, import, list refusals | unchanged |
| `internal/spaces/store.go` | Export `LockRepo` | unchanged |
| `internal/bridge/links.go` | `Link`, `LinkRow`, `LinkStore`, principals | port and change (no guarded writes, no `oauth`) |
| `internal/bridge/identity_listener.go` | `RecordsWritten` listener | new (replaces `observer.go`) |
| `internal/bridge/resolver.go` | `NewLinkResolver` | unchanged |
| `internal/bridge/kit_identity.go` | `Resolve` fence, `ResolveAny`, `Watch`, `Unwatch` | port and change (`Watch` ignores) |
| `internal/bridge/identity_jobs.go` | `bridge_identity` run-time view, re-run | new, from the view half of the old file |
| `internal/bridge/unmatched.go` | Admin read over `bridge_watches` | new |
| `internal/access/queries_page.go` | `ListSpacesDirect` | new |
| `internal/bridge/discovery.go`, `internal/pearserver/bridge_list_spaces.go` | Listing | rewrite / port and change |
| `internal/utils/jwt.go`, `internal/authn/space_credential.go`, `internal/pearserver/space_credential.go` | Short credentials | unchanged |
| `internal/login/router.go` | `oidc` links on sign-in | port and change (skip unchanged) |
| `cmd/pear/components.go`, `cmd/pear/rebuild_links.go`, `cmd/pear/tasks.go` | Wiring, rebuild task | new |

Not ported (phase 7): `account_link.go`, `bridge_account_link.go`, `bridge_link_callback.go`, the `bridgetest` OAuth server, `startAccountLink`/`unlinkAccount`/`listAccountLinks` lexicons, `LinkStore.PutGuarded`/`DeleteGuarded`/`DeleteIfSubject`, teardown's account-link deletion. Not ported at all: `bridge_link_changed`, `bridge_member_changed`, `bridge_space_roles`, `Store.ReadableCandidates`.

---

### Task 1: Lexicons and reserved names

**Files:** Create `lexicons/network/habitat/identity/link.json`, `lexicons/network/habitat/bridge/listSpaces.json`, generated `api/habitat/*`; modify `internal/syntax/reserved.go`; test `internal/syntax/reserved_test.go`.

**Interfaces:**
- Produces (package `habitat_syntax`): `const IdentitySpaceType syntax.NSID = "network.habitat.identity"`; `const IdentityLinkCollection syntax.NSID = "network.habitat.identity.link"`, added to `ReservedCollections`; `func IsHostReservedSpaceType(t syntax.NSID) bool` (exact match on `IdentitySpaceType`; bridge types use phase 1's `IsBridgeSpaceType`, a different helper on purpose, F269).
- Produces lexicons:
  - `network.habitat.identity.link` (record, key `any`; required `subject` did, `identity`, `attestation`): `identity {kind` knownValues `email`,`account` required; `value` ≤ 1024; `source` ≤ 64`}`; `attestation {method` knownValues `oidc`,`oauth`,`domain`,`admin` required; `issuer` uri; `attestedBy` did; `at` datetime required`}`. The schema cannot require a value per kind or the key format; the store validates both (F137).
  - `network.habitat.bridge.listSpaces` (query): params `group` did required, `connection` ≤ 16, `spaceType` nsid, `limit` 1–100 default 50, `cursor`; output `{cursor?, spaces[] {space, spaceType, connection, source, name}}`; errors `InvalidCursor`, `TooManyRoles`. Description states: answered from the group's access tables for the caller's own access; a page may hold fewer spaces than `limit`, or none, while a cursor is returned — keep paging until none is returned (F227). No `NotMember` error (F235).

- [ ] **Step 1:** Write `TestIsHostReservedSpaceType` (true for `network.habitat.identity`; false for `network.habitat.identityx`, `network.habitat.bridge.fake.room`, `org.atgrp.members`) and `TestIdentityLinkCollectionReserved`.
- [ ] **Step 2:** `go test ./internal/syntax/` → FAIL, undefined.
- [ ] **Step 3:** Port `reserved.go` additions and both lexicons from PR #1838; edit `listSpaces.json` as above (drop `url` from `#space`, see open questions).
- [ ] **Step 4:** `habitat-lexgen`; clean `api/` per Global Constraints; `go build ./...`; tests PASS.
- [ ] **Step 5:** Commit `lexicons: identity links and bridge.listSpaces`.

### Task 2: The host-only identity space

**Files:** Create `internal/atgrp/identity.go`, `identity_test.go`; modify `internal/atgrp/guard.go`, `writes.go`, `internal/spacepolicy/enforcer.go` (+ test), `internal/authn/caller_group_session.go`, `caller.go` (+ tests), `internal/pearserver/space_create_space.go`, `space_migration.go`, `space_list_spaces.go` (+ tests). Port all unchanged from PR #1838.

**Interfaces:**
- Consumes: `habitat_syntax.IsHostReservedSpaceType`; `atgrp.Store.WithGroupTx`, unexported `createSpace`, `applySpacePolicy`.
- Produces:
  - `func IdentitySpace(group syntax.DID) habitat_syntax.SpaceURI`
  - `func (s *Store) EnsureIdentitySpace(ctx context.Context, group syntax.DID) (habitat_syntax.SpaceURI, error)` — fast path: space exists with the host-only policy → return, no lock. Otherwise, in its own `WithGroupTx`: create it, or re-apply the host-only policy to one stored with any other (self-heal). `spaces.ErrSpaceAlreadyExists` from a concurrent creator is success.

Refusals (F139, F140, F141, F190, F230, F236): `atgrp.Store.CreateSpaceAs`, `UpdateSpacePolicyAs`, `DeleteSpaceAs`, `ApplyGroupWrites` → `spaces.ErrReservedSpace`; group session `WriteRepo`, `RemoveFromRepo`, `ManageSpace` (except `ManageGetSpace`) → denied "identity links are written only by the host"; group session reads, delegated reads and read limits → denied "identity links are read only by the host"; `pearserver.CreateSpace` and space import → `InvalidRequest`; listing spaces excludes the type by exact name; enforcer `hostOnly(space)` admits only the authority whatever the stored policy says.

- [ ] **Step 1: Write failing tests.**
  - `TestEnsureIdentitySpaceCreatesOnce`: two calls, same URI, one space row, not in the `org.atgrp.space` index, `space_grants` holds only the authority row.
  - `TestEnsureIdentitySpaceHealsPolicy`: space stored with `{Grants: [{Role: admin, Read: true}]}` → after the call, no grants.
  - `TestEnsureIdentitySpaceFastPathTakesNoGroupLock` (Postgres): another transaction holds the group lock; `EnsureIdentitySpace` on a ready space returns within 1 s (F264).
  - `TestIdentitySpaceAuthorityOnly` (real enforcer): admin, member and a group session all denied read; the group DID through host code reads.
  - `TestGroupSessionCannotWriteOrReadIdentitySpace`: admin-authorized session with `space:*` → `ErrDenied` for `WriteRepo`, a relation write, and a read.
  - `TestApplyGroupWritesRefusesIdentitySpace` → `spaces.ErrReservedSpace`.
  - pearserver: `TestCreateSpaceRefusesIdentityType`, `TestImportRefusesIdentityType`, `TestListSpacesHidesIdentitySpace` (group session asking for that type gets an empty list).
- [ ] **Step 2:** `go test ./internal/atgrp/ ./internal/spacepolicy/ ./internal/authn/ ./internal/pearserver/` → new tests FAIL.
- [ ] **Step 3:** Port.
- [ ] **Step 4:** Run the four packages in full, both dialects where they switch → PASS.
- [ ] **Step 5:** Commit `atgrp: a host-only identity space per group`.

### Task 3: Principals, link records and the link store

**Files:** Create `internal/bridge/links.go`, `links_test.go`; modify `internal/bridge/models.go` (`Models()` gains `LinkRow`), `internal/spaces/store.go` (export `LockRepo`, F205); migration `bridge_identity_links`.

**Interfaces:**
- Consumes (phase 1): `Principal{Kind, Source, Value}`, `PrincipalEmail`, `PrincipalAccount`, `Principal.String()`; `atgrp.Store.EnsureIdentitySpace`, `IsMember`; `spaces.Store.PutRecord`, `DeleteRecord`, `ListRecords`, `LockRepo`.
- Produces:

```go
type Method string
const (MethodOIDC Method = "oidc"; MethodDomain Method = "domain") // indexed this phase; phase 7 adds MethodOAuth
var ErrInvalidPrincipal, ErrInvalidLink error
type Link struct { Group syntax.DID; Principal Principal; Subject syntax.DID; Method Method; Issuer string; At time.Time }
type LinkRow struct { // identity_links; PK (group, rkey); unique (group, kind, source, value); index (group, did)
    Group syntax.DID; Rkey syntax.RecordKey; Kind, Source, Value string
    DID syntax.DID; Method Method; Issuer string; At time.Time
}
func (r LinkRow) Principal() Principal
func LinkKey(p Principal) syntax.RecordKey
func NormalizePrincipal(p Principal) (Principal, error) // email: emaildomain.ParseEmail, lowercased, no source, ≤ 320; account: source and value required, source without ':' (F165), source ≤ 64, value ≤ 1024
func ParsePrincipal(s string) (Principal, error)        // inverse of String() for a normalized principal

type LinkStore struct{ /* db, spaces, groups */ }
func NewLinkStore(db *gorm.DB, sp *spaces.Store, groups *atgrp.Store) *LinkStore
func (s *LinkStore) Put(ctx context.Context, l Link) error                 // replaces any link for l.Principal
func (s *LinkStore) PutIfAbsent(ctx context.Context, l Link) (bool, error) // false when a link exists (F200, F209)
func (s *LinkStore) AttestOIDC(ctx context.Context, group, member syntax.DID, email emaildomain.Email, issuer string) error
func (s *LinkStore) Delete(ctx context.Context, group syntax.DID, p Principal) error // no-op when absent
func (s *LinkStore) Lookup(ctx context.Context, group syntax.DID, p Principal) (LinkRow, bool, error)
func (s *LinkStore) ForSubject(ctx context.Context, group, did syntax.DID) ([]LinkRow, error)
func (s *LinkStore) Rebuild(ctx context.Context, group syntax.DID) error
func (s *LinkStore) WithTx(tx *gorm.DB) *LinkStore // reads only; used by the listener
```

Behaviour:
- Every write: `requireGroup` (the DID is a group here), `EnsureIdentitySpace` (own transaction, F299), then one `spaces.Store` write in the group's repo at `LinkKey`. The index row is written by the listener (Task 4) in that write's transaction, not here.
- `AttestOIDC` writes only when no link exists, or the existing link's method is not `oidc` or its subject differs; a repeat sign-in writes nothing (F198). It replaces a `domain` link for the same subject.
- `Rebuild` takes `LockRepo(IdentitySpace(group), group)` in its transaction, reads the group's link records, validates each as the listener does, and replaces the group's rows (F167, F205). It inserts no jobs.

- [ ] **Step 1: Write failing tests:** `TestLinkKeyStable`; `TestNormalizePrincipal` (`Ana@Acme.com` → `ana@acme.com`; account without source, source `a:b`, 1025-char id → `ErrInvalidPrincipal`); `TestParsePrincipalRoundTrip` (email and account); `TestPutIfAbsentKeepsExisting`; `TestAttestOIDCSkipsUnchanged` (second call: identity repo rev unchanged); `TestAttestOIDCReplacesDomain`; `TestPutRefusesNonGroup`; `TestRebuildMatchesIncremental` (put three, delete one, truncate `identity_links`, `Rebuild` → same rows); `TestRebuildSkipsUnindexedMethods` (an `oauth` and an `admin` record present → no rows for them).
- [ ] **Step 2:** `go test ./internal/bridge/ -run 'Link|Principal|Rebuild|AttestOIDC'` → FAIL.
- [ ] **Step 3:** Port `links.go` from PR #1838 without `PutGuarded`, `DeleteGuarded`, `DeleteIfSubject`, `MethodOAuth`; add `ParsePrincipal`, the `AttestOIDC` skip and `WithTx`. Export `spaces.Store.LockRepo`. Add the migration.
- [ ] **Step 4:** Tests PASS on both dialects; migration check clean.
- [ ] **Step 5:** Commit `bridge: identity link records and their store`.

### Task 4: The identity listener

**Files:** Create `internal/bridge/identity_listener.go`, `identity_listener_test.go`.

**Interfaces:**
- Consumes: phase 0/main `spaceevents.Dispatcher`, `spaceevents.RecordsWritten{Space, Repo, AuthorityElsewhere, Records []RecordRef}`, `Topic.Sync`; phase 1 `Host.IdentityChanged(ctx, tx, group, p) error` (one `bridge_identity` job per enabled connection of `group` watching `p`), `Connection`; Task 3 `LinkStore.WithTx`, `LinkKey`; `atgrp.MembersSpace`, `atgrp.MembershipCollection`, `atgrp.IdentitySpace`.
- Produces:

```go
// IdentityNotifier is the host's half: Host implements it (phase 1).
type IdentityNotifier interface {
    IdentityChanged(ctx context.Context, tx *gorm.DB, group syntax.DID, p Principal) error
}
type IdentityListener struct{ /* notifier, spaces, links */ }
func NewIdentityListener(n IdentityNotifier, sp *spaces.Store, links *LinkStore) *IdentityListener
func (l *IdentityListener) Register(d *spaceevents.Dispatcher) // RecordsWritten.Sync, after the access projector and phase 1's leave hook
func (l *IdentityListener) OnRecordsWritten(ctx context.Context, tx *gorm.DB, e spaceevents.RecordsWritten) error
```

Behaviour (spec "Identity"; F85, F142–F144, F166, F206, F210, F242):
- Ignore the event unless `!e.AuthorityElsewhere`, `e.Repo == e.Space.SpaceAuthority()`, the space and the group's members space exist in this store (read through `tx`), and at least one ref is in a watched collection. Remote syncs are not listened to (`RemoteRecordsSynced`); a group hosted elsewhere is out of scope.
- `RecordRef` carries no value, so the listener reads each referenced record's **current** value through `spaces.Store.WithTx(tx)`; present means put, absent means deleted. Duplicate refs are processed once.
- **Links** (`Space == atgrp.IdentitySpace(group)`, collection `IdentityLinkCollection`): parse and validate (method `oidc`/`domain`, key == `LinkKey` of its normalized principal, subject a DID); invalid → log, treat as absent (the write stands). Upsert or delete the `(group, rkey)` row in `tx`. If the row was added, removed, or its `DID` changed → `IdentityChanged(group, principal)`; a re-attestation to the same subject calls nothing (F166).
- **Memberships** (`Space == atgrp.MembersSpace(group)`, collection `org.atgrp.membership`, rkey = member DID): if the group has no bridge connection in any state, stop (F210). Otherwise, for each row of `ForSubject(group, member)` read through `tx` → `IdentityChanged(group, row.Principal())`. Join, leave and role change are handled alike: the job resolves at run time. Revoking a leaver's grants is **phase 1's** hook in the same transaction; this listener only tells connectors (phase 2's half).
- An error from the listener fails the write.

- [ ] **Step 1: Write failing tests** (with a recording `IdentityNotifier`):
  - `TestListenerIndexesLinkInTx`: put → row; rolled-back outer transaction → no row, no call.
  - `TestListenerRelinkTellsOnce`: link `ana@acme.test` → ana, then → bo: one row (subject bo), two calls; same subject again → no third call.
  - `TestListenerDeleteRemovesRow`.
  - `TestListenerIgnoresForgeries`: a link record in `network.habitat.docs/x` by the group, in `IdentitySpace(group)` by a member's repo, in a user's own `network.habitat.identity/self` made with `spaces.Store.CreateSpace` directly, and an event with `AuthorityElsewhere` → no rows, no calls.
  - `TestListenerSkipsUnindexedMethod`: `method: oauth` record → write succeeds, no row.
  - `TestListenerSkipsWrongKey`.
  - `TestListenerMembershipTellsLinkedPrincipals`: ana has two links; admit ana → two calls; delete membership → two calls; group without a connection → none.
  - `TestListenerUserMembersSpaceIgnored`: a members-typed space under a user DID → no calls.
- [ ] **Step 2:** `go test ./internal/bridge/ -run Listener` → FAIL.
- [ ] **Step 3:** Implement, porting the filtering and link-row logic from PR #1838 `observer.go`.
- [ ] **Step 4:** PASS on both dialects.
- [ ] **Step 5:** Commit `bridge: index link records and tell connectors in the write's transaction`.

### Task 5: The resolver, `k.Identity`, and `oidc` links at sign-in

**Files:** Create `internal/bridge/resolver.go`, `resolver_test.go`; modify `internal/bridge/kit_identity.go` (+ test); `internal/bridge/bridgetest/env.go` (fake minter, + test); `internal/login/router.go` (+ `router_test.go`).

**Interfaces:**
- Consumes: phase 1 `Resolver` (`Resolve(ctx, group, p) (syntax.DID, bool, error)`), `KitIdentity`, `Member`, `Watch` model (`bridge_watches`, PK connection+principal+tag), the kit's lane fence (`ErrFenced`); Task 3 `LinkStore`; `emaildomain.Store.LookupDomain/GetDID/GetOrgDID`.
- Produces:

```go
type EmailMinter interface {
    ResolveEmailIdentity(ctx context.Context, email emaildomain.Email) (*identity.Identity, error)
}
func NewLinkResolver(links *LinkStore, emails *emaildomain.Store, minter EmailMinter) Resolver
func (i *KitIdentity) Resolve(ctx context.Context, p Principal) (Member, bool, error)
func (i *KitIdentity) ResolveAny(ctx context.Context, ps ...Principal) (Member, Principal, bool, error)
func (i *KitIdentity) Watch(ctx context.Context, p Principal, tag string) error   // nil and no row for a principal that does not normalize
func (i *KitIdentity) Unwatch(ctx context.Context, p Principal, tag string) error // same
// package login
type LinkWriter interface { AttestOIDC(ctx context.Context, group, member syntax.DID, email emaildomain.Email, issuer string) error }
// Router gains: Links LinkWriter (optional)
```

Behaviour (spec "Resolving a principal", steps 2–5; step 1 for accounts is phase 7):
- `Resolve` normalizes; failure → false, no error. Link hit → its DID. Account without link → false. Email without link: `LookupDomain(domain)` must be this group; `GetDID` or mint; `GetOrgDID` must be this group; then `PutIfAbsent` a `domain` link; on losing the race, return the winning link's DID (the orphaned mint is accepted, F209). Any other case → false, no write.
- `KitIdentity.Resolve` checks the kit's lane fence first, in its own short transaction, on every call (F196, F208): resolving can write. Either lane may resolve; writing a link changes no audience. Then the membership check. `Validate` (read-only) therefore cannot resolve.
- `Watch`/`Unwatch` write through the kit's fenced write, keyed by `NormalizePrincipal(p).String()`.
- `login.Router.provisionEmailMember`: after provisioning an org email (not a personal one) and when `Links` is set, `AttestOIDC(org, did, email, issuer)`; an error fails the sign-in (port unchanged). Passthrough and PDS sign-ins write nothing.

- [ ] **Step 1: Write failing tests:**
  - `TestResolveEmailByLink`; `TestResolveAccountWithoutLinkIsFalse`.
  - `TestResolveDomainEmailMintsAndLinks`: unlinked `new@acme.test` at the group's domain → DID, minter called once, a `domain` row; second call mints nothing.
  - `TestResolveOtherOrgsDomainIsFalse`: domain mapped to another group → false, no mint, no row.
  - `TestResolveIdentityOfOtherOrgIsFalse`: minter returns a DID provisioned under another org → false, no row (F90).
  - `TestResolvePersonalEmailIsFalse`: a member signed in with `x@gmail.com` → false (F197, stated limit).
  - `TestKitResolveNonMemberIsFalse`; `TestKitResolveFencedWritesNothing` (lost lease → `ErrFenced`, no mint, no row).
  - `TestResolveAnyPrefersFirst`.
  - `TestWatchNormalizes`: `Watch(email "Ana@Acme.test")`; a link for `ana@acme.test` is written → one `bridge_identity` job for the connection (F258).
  - `TestWatchIgnoresMalformed`: `Watch(email "not an email")` and `Watch(account with source "a:b")` → nil, no row; `Unwatch` likewise.
  - login: `TestGoogleSignInWritesOIDCLink`, `TestPersonalSignInWritesNoLink`, `TestPDSSignInWritesNoLink`, `TestOIDCLinkFailureFailsSignIn`.
  - bridgetest: `TestFakeMinterMintsOnce`.
- [ ] **Step 2:** `go test ./internal/bridge/... ./internal/login/` → FAIL.
- [ ] **Step 3:** Port `resolver.go` unchanged; port `kit_identity.go` changing `Watch`/`Unwatch` to ignore; port the router change; `bridgetest.Env` builds `NewLinkResolver` with the fake minter.
- [ ] **Step 4:** PASS, phase 1 conformance included, both dialects.
- [ ] **Step 5:** Commit `bridge: resolve principals through identity links`.

### Task 6: Identity jobs, conformance, and unmatched principals

**Files:** Create `internal/bridge/identity_jobs.go`, `identity_jobs_test.go`, `internal/bridge/unmatched.go`, `unmatched_test.go`; modify phase 1's `bridge_identity` worker (`internal/bridge/jobs.go`), `internal/bridge/bridgetest/conformance.go`.

**Interfaces:**
- Consumes: phase 1 `IdentityArgs{Connection ConnectionID; Principal Principal}` (kind `bridge_identity`, queue `bridge_access`, unique by args across waiting and running), its worker, the access lease and busy snooze, `IdentityChange{Principal, Tags, Member, Resolved}`, `IdentityWatcher`, the leave hook, teardown; `atgrp.Store.GetMembership`.
- Produces:

```go
// identityView is what p names for the connection's group at one instant.
type identityView struct { member syntax.DID; resolved bool; stamp string } // stamp: the membership's CreatedAt
type UnmatchReason string
const (UnmatchUnlinked UnmatchReason = "unlinked"; UnmatchNotMember UnmatchReason = "not_member")
type UnmatchedPrincipal struct { Principal Principal; Tags []string; Reason UnmatchReason }
func (s *Store) UnmatchedPrincipals(ctx context.Context, conn ConnectionID, group syntax.DID,
    after string, limit int) (_ []UnmatchedPrincipal, next string, _ error)
```

Behaviour:
- `bridge_identity` worker (change to phase 1's): compute `identityView` through `k.Identity().Resolve` and the membership read; build `IdentityChange` from it (never from job args); call `IdentityChanged`; compute the view again; if it moved, `river.JobSnooze(0)` so the job runs again (F163, S2: never insert itself). A change committed after that last read and before River completes the job is lost; the next access sync is the backstop (F203). Lease held by another access-lane job → phase 1's busy snooze; the content lease is never consulted.
- `UnmatchedPrincipals`: one page of distinct watched principals of `conn` ordered by principal after `after` (walks `bridge_watches` PK), then one `identity_links` read by `(group, rkey IN LinkKey(...))`, then one batched membership read for linked DIDs. No link → `unlinked`; link to a non-member → `not_member`; members are omitted (pages may be short; `next` = last principal read). It mints and writes nothing. The admin endpoint is phase 4.
- Teardown (phase 1) deletes no link records and no `identity_links` rows: email links belong to the group, not the connection.

New `RunConformance` subtests (skipped for a connector that is not an `IdentityWatcher`); each drains the queue first (F204):

| Subtest | Script | Assert |
| --- | --- | --- |
| `LinkGrantsWithoutSync` | Scope with `eve@elsewhere.test` (a member, no link); access sync; `LinkStore.Put` an `oidc` link eve@ → eve; drain access-lane jobs only. | eve reads; no access-sync or content job ran. |
| `UnlinkRevokesWithoutSync` | Continue: `LinkStore.Delete`; drain. | eve cannot read. |
| `JoinGrantsWithoutSync` | dee (domain-minted, not a member) on a scope; sync; admit dee; drain. | dee reads. |
| `LeaveRevokesAtCommit` | ana on a scope; sync; delete ana's membership; **no drain**. | ana cannot read; no `bridge_grants` row for ana. |
| `RejoinGrantsViaIdentityJob` | Continue: re-admit ana; check; drain. | Before drain ana cannot read; after, ana reads. |

- [ ] **Step 1: Write failing tests:** the five subtests; `TestIdentityJobComputesAtRunTime` (link deleted between insert and run → `Resolved == false`); `TestIdentityJobRerunsWhenViewMoves` (connector hook writes a new link during `IdentityChanged` → job snoozed with zero delay, then runs again); `TestIdentityJobWaitsOnlyForAccessLane` (content lease held → job runs and the member reads; access lease held → job snoozed, runs after release); `TestTeardownKeepsEmailLinks`; `TestUnmatchedPrincipals` (three watched: unlinked, linked to a non-member, linked to a member → first two with their reasons and tags); `TestUnmatchedPrincipalsPaging` (250 watches, limit 100 → no gaps, no duplicates).
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL` set → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test ./internal/bridge/...` both dialects → PASS.
- [ ] **Step 5:** Commit `bridge: identity jobs resolve at run time; unmatched principals`.

### Task 7: A bounded, paged space listing in `access.Queries`

**Files:** Create `internal/access/queries_page.go`, `queries_page_test.go`; modify `internal/access` models (one index on `space_grants`); migration `access_space_grants_subject_space`.

**Interfaces:**
- Consumes (phase 0): `access.Queries`, tables `space_grants` (columns as in the access design, section 4), `role_assignees(group_did, role, member)`.
- Produces:

```go
type SpacePage struct {
    Owner      syntax.DID              // required: only spaces of this authority
    Types      []syntax.NSID           // exact types; when empty, TypePrefix applies
    TypePrefix string                  // e.g. habitat_syntax.BridgeSpaceTypePrefix
    After      habitat_syntax.SpaceURI // exclusive; "" for the first page
    Limit      int                     // 1..100
}
var ErrTooManyRoles error // the user holds more than 200 roles in Owner
// ListSpacesDirect lists, in space order, spaces on which user holds a through a
// row naming the user, a role the user is an assignee of in Owner, or public.
// It does not follow space subjects; use it only for space families that have
// none (bridged spaces). Authority rows are excluded, so a closed space is
// never listed for anyone but its authority.
func (q *Queries) ListSpacesDirect(ctx context.Context, user syntax.DID, a habitat_syntax.Access, p SpacePage) ([]habitat_syntax.SpaceURI, error)
```

Behaviour (F226): two statements. First the user's roles in `Owner` from `role_assignees`. Then one `UNION ALL` statement with one branch for the user's rows, one for public rows, and one per role; each branch is `subject_kind/subject/detail/access` equalities plus `space_owner = Owner`, the type condition, `(space_owner, space_type, space_skey) > After`, its own `ORDER BY … LIMIT Limit`; the outer query de-duplicates, orders and limits. The new index is (`subject_kind`, `subject`, `subject_type`, `subject_skey`, `detail`, `access`, `space_owner`, `space_type`, `space_skey`), so each branch walks in cursor order.

- [ ] **Step 1: Write failing tests:**
  - `TestListSpacesDirectBranches`: user row, role row, public row, authority-only (closed via `access.SetClosed`) → first three listed, closed absent; reopen → listed.
  - `TestListSpacesDirectFilters`: `Types` and `TypePrefix`; another owner's spaces absent.
  - `TestListSpacesDirectPaging`: 250 spaces through mixed branches, limit 100 → three pages, no gaps, no duplicates (a space reached by two branches appears once).
  - `TestListSpacesDirectTooManyRoles` → `ErrTooManyRoles`.
  - `TestListSpacesDirectPlanBounded` (Postgres only): 50,000 bridged spaces in the group, 5,000 granted to one role the user holds, 2,000 to the user, cursor in the middle; `ANALYZE`; `EXPLAIN (FORMAT JSON)` the second statement: no `Seq Scan` on `space_grants`; every scan of `space_grants` has an index condition on the space columns; every `Sort` node's input estimate ≤ (branches × `Limit`) (F226, F277).
  - `TestListSpacesDirectStatementCount` (SQLite, GORM statement-counting callback): one page issues exactly 2 statements for 1,000 and for 20,000 spaces.
- [ ] **Step 2:** `go test ./internal/access/` both dialects → FAIL.
- [ ] **Step 3:** Implement; add the index and migration (if phase 0's second index already ends in the space columns, reuse it and skip the migration).
- [ ] **Step 4:** PASS both dialects; migration check clean.
- [ ] **Step 5:** Commit `access: a bounded, paged listing of directly granted spaces`.

### Task 8: `network.habitat.bridge.listSpaces`

**Files:** Create `internal/bridge/discovery.go`, `discovery_test.go`, `internal/pearserver/bridge_list_spaces.go`, `bridge_list_spaces_test.go`; modify `internal/pearserver/routes.go`, `server.go`, `internal/pearserver/testutil/server.go` (a bridge `Discovery`, F99).

**Interfaces:**
- Consumes: Task 7 `ListSpacesDirect`, `SpacePage`, `ErrTooManyRoles`; phase 1 `bridge_spaces` (`Space` model: connection, key, space, name), `Connection.Source`, `Registry`; `atgrp.Store.IsMember`; `authn.Caller.Reads` and `ReadGrant.Limit.ReadAccess(ctx, space) (level, error)` (F98).
- Produces:

```go
type ListFilter struct { Connection ConnectionID; SpaceType syntax.NSID }
type ReadableSpace struct { Space habitat_syntax.SpaceURI; SpaceType syntax.NSID; Connection ConnectionID; Source string; Name string }
var ErrInvalidCursor, ErrNotMember error
type Members interface { IsMember(ctx context.Context, group, did syntax.DID) (bool, error) }
type Discovery struct{ /* db, queries *access.Queries, members Members, registry *Registry */ }
func NewDiscovery(db *gorm.DB, q *access.Queries, members Members, registry *Registry) *Discovery
func (d *Discovery) List(ctx context.Context, group, member syntax.DID, f ListFilter,
    allow func(context.Context, habitat_syntax.SpaceURI) (bool, error),
    cursor string, limit int) ([]ReadableSpace, string, error)
```

Behaviour:
- Non-member or unknown group → `ErrNotMember`; the handler answers both with the identical response (F235).
- Page: `SpacePage{Owner: group, After: decoded cursor, Limit: limit}` with `Types = [f.SpaceType]` when set, else `Types` = the connection's connector's `SpaceTypes()` when `f.Connection` is set (connection must belong to `group`, else empty result), else `TypePrefix = BridgeSpaceTypePrefix`; access `read`. Then one `bridge_spaces` read `WHERE space IN (…)` (≤ `limit`) joined to `bridge_connections` for `source`; rows not in `bridge_spaces`, or of another connection when filtered, and rows `allow` rejects are dropped. `next` = the last URI `ListSpacesDirect` returned when it returned `limit` rows, else empty. Cursor: base64url of the space URI; malformed → `ErrInvalidCursor`.
- No enforcer call per row: `space_grants` is the one store of who can read (S3). Closed spaces have no rows. `allowedApps` is not modelled, so listing can be wider than a read by an app the policy excludes; bridged policies set no `allowedApps`.
- Handler: `authn.ValidatorMethodOAuth`, `authn.ValidatorMethodServiceAuth`; a space credential or a group session → `InvalidRequest` "listSpaces lists a member's own access"; `allow` = `ReadAccess(space) == scope.ReadAll`; limit default 50, 1–100; `ErrInvalidCursor` → `InvalidCursor`; `ErrTooManyRoles` → `TooManyRoles`. Membership is the only group check: no member-method entry is added (avoids the builtin-grant migration, F96, F219). Pear does not enforce account rpc scopes today (F268, owner decision); this handler does not add that check.

- [ ] **Step 1: Write failing tests:**
  - `TestDiscoveryMemberList`: ana on A, bo on B (memberspace) → ana sees A only.
  - `TestDiscoveryRole`: `RoleAudience` on the connection role; holder sees it, non-holder does not.
  - `TestDiscoveryClosedNeverListed`: a space created by the content lane (closed) and a paused connection's spaces → absent.
  - `TestDiscoveryFilters`: by connection, by type, a connection of another group → empty.
  - `TestDiscoveryNonMember` → `ErrNotMember`, also for an unknown group.
  - `TestDiscoveryShortPageKeepsCursor`: `allow` rejects every row of a full page → zero spaces and a non-empty cursor.
  - pearserver: `TestBridgeListSpacesScopeFilter` (scope allows only `network.habitat.bridge.fake.room`; `…fake.other` absent); `TestBridgeListSpacesRejectsSpaceCredential`; `TestBridgeListSpacesRejectsGroupSession`; `TestBridgeListSpacesNonMemberSameAsUnknownGroup` (status and body equal).
- [ ] **Step 2:** `go test ./internal/bridge/ ./internal/pearserver/` → FAIL.
- [ ] **Step 3:** Implement; port the handler from PR #1838 changing the backend.
- [ ] **Step 4:** PASS (bridge both dialects; pearserver SQLite, F222).
- [ ] **Step 5:** Commit `bridge: list the bridged spaces a member can read`.

### Task 9: Ten-minute credentials for bridged space types

**Files:** Modify `internal/utils/jwt.go` (+ test), `internal/authn/space_credential.go` (+ test), `internal/pearserver/space_credential.go` (+ test). Port unchanged from PR #1838.

**Interfaces:**
- Consumes: phase 1 `habitat_syntax.IsBridgeSpaceType`.
- Produces: `const BridgeSpaceCredentialTTL = DefaultSpaceCredentialTTL` (10 min); `func SpaceCredentialTTL(spaceType syntax.NSID, requested time.Duration) time.Duration` (≤ 0 → default; bridge types `min(requested, BridgeSpaceCredentialTTL)`; others `min(requested, MaxSpaceCredentialTTL)`); `func WithTTL(d time.Duration) SpaceCredentialOpt`. `SpaceCredential` computes the lifetime after all options run (F231).
- Verifier: for a bridge space type, a credential with no `iat` → rejected; `exp - iat > BridgeSpaceCredentialTTL + 5*time.Second` → rejected, whoever signed it.
- `AuthorizeSpaceSync`'s webhook registration expiry and the credential's `exp` come from one `now` (F232).

- [ ] **Step 1: Write failing tests:** `TestSpaceCredentialTTLClampsBridge` (`WithTTL(60m)` on a bridge space → `exp - iat == 600`); `TestSpaceCredentialTTLAllowsLongerElsewhere`; `TestWithTTLCannotBeWidenedByLaterOption`; `TestVerifyRejectsLongBridgeCredential` (hand-signed 30 min → rejected; same for `network.habitat.docs` → accepted); `TestVerifyRejectsBridgeCredentialWithoutIat`; `TestVerifyAcceptsBridgeCredentialWithinLeeway` (`exp - iat == 604 s` → accepted); `TestWebhookExpiryNotAfterCredential`.
- [ ] **Step 2:** `go test ./internal/utils/ ./internal/authn/ ./internal/pearserver/` → FAIL.
- [ ] **Step 3:** Port.
- [ ] **Step 4:** PASS.
- [ ] **Step 5:** Commit `utils: bridged space credentials never outlive ten minutes`.

### Task 10: Wire into pear, and the rebuild task

**Files:** Modify `cmd/pear/components.go`, `internal/pearapp/pearapp.go`, `cmd/pear/tasks.go`; create `cmd/pear/rebuild_links.go`; test `cmd/pear/bridge_identity_test.go` (SQLite path; the Postgres startup tests need Docker).

Changes:
- `links := bridge.NewLinkStore(db, spacesStore, groups)`; `bridge.NewLinkResolver(links, emailDomainStore, emailResolver)` replaces `bridge.NewEmailDomainResolver` in the host's deps (deleted here, not earlier, F89); `loginRouter.Links = links`.
- After the host is built and before serving: `bridge.NewIdentityListener(host, spacesStore, links).Register(dispatcher)`, after the access projector and phase 1's leave hook.
- `app.BridgeDiscovery = bridge.NewDiscovery(db, accessQueries, groups, registry)`; route `/xrpc/network.habitat.bridge.listSpaces`.
- `pear run rebuild-identity-links [--group <did>]`: `LinkStore.Rebuild` for one group or every group with an identity space (F262). Run it after restoring a database or after a change to link validation.

- [ ] **Step 1: Write the failing test** `TestPearIdentityLinksWired`: components build on a test database with a connection whose fake connector watches `email:dee@acme.test`; admitting dee through `atgrp.Store.Admit` inserts one `bridge_identity` job; a Google-style sign-in through the router writes an `oidc` link row; `listSpaces` answers (not "not supported", F238).
- [ ] **Step 2:** `go test ./cmd/pear/ -run TestPearIdentityLinksWired` → FAIL.
- [ ] **Step 3:** Wire; add the task.
- [ ] **Step 4:** `go test ./internal/... ./cmd/pear/` with and without `HABITAT_TEST_PGURL` → PASS except the known Docker-only tests; migration check clean on both dialects.
- [ ] **Step 5:** Commit `pear: identity links and bridge listing`.

---

## Carried to later phases

- **Phase 4:** the admin endpoint over `Store.UnmatchedPrincipals`; the revocation-delay copy ("about" access cadence + 10 min, F233); Slack maps user ids to emails in `k.State` and calls `ResolveAny(account, email)`.
- **Phase 7:** account links by signing in to a source: `MethodOAuth` indexed; `AccountLinker`, `StartAccountLink`/`CompleteAccountLink`/`ConfirmAccountLink` with a pear sign-in at the callback (F213); `/bridge-link/*` routes and the `bridgetest` OAuth server (F214); `bridge.unlinkAccount`/`listAccountLinks` with "delete only if still mine" (F216); guarded link writes holding the connection row (F273, F300); teardown deleting the source's `account` links under the fence (F274); precedence between `oauth`, `admin` and `oidc` links (F217); the spec's resolution step 1 (account → email through synced accounts).
- Group migration between hosts with link records is not supported: import refuses the identity space (F88, F139).

## Open questions / assumptions

1. `listSpaces` returns no `url`: the shared `bridge_spaces` columns carry none and `k.Spaces().Create` takes no URL. Apps read it from the space's `network.habitat.bridge.scope` record; adding a `url` column later is a compatible change.
2. Group sessions are refused reads of the identity space (F236), and `listSpaces` refuses group sessions; confirm an app acting as the group must not read link records.
3. `listSpaces` checks membership only and adds no member-method permission; account rpc scopes stay unenforced (F268).
4. `ListSpacesDirect` lives in `internal/access` and adds one index to `space_grants`; phase 0 may prefer to shape its second index this way instead.
5. A failed `oidc` link write fails the sign-in (fail closed); the alternative is to log and let the `domain` path recover.
