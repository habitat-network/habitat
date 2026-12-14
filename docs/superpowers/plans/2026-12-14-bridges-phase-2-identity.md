# Bridges phase 2: identity links, resolution, account linking, discovery and short credentials — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking. Use the repo's `go-tdd` skill for every Go task.

**Goal:** Connectors can turn an email or an external account id into a group member through attestations the group itself holds; grants follow links and memberships as they change, without waiting for a sync; members can prove an account by signing in to the source; members and apps can find the bridged spaces they can read.

**Architecture:** A new group-owned space `network.habitat.identity/self` holds `network.habitat.identity.link` records written only by host code. A write observer on `spaces.Store`, called inside the write's transaction, keeps a derived table `identity_links` in step and enqueues bridge jobs for link and membership changes. `bridge.LinkResolver` replaces phase 1's `NewEmailDomainResolver`. Connectors may implement `bridge.AccountLinker`; a generic host flow runs the OAuth dance, asks the connector who signed in, and writes an `oauth` link. `network.habitat.bridge.listSpaces` answers from the bridge ledger (`bridge_spaces`, `bridge_grants`, a new `bridge_space_roles`) with keyset paging, then re-checks each row through the real enforcer.

**Tech Stack:** Go, GORM (Postgres and SQLite), River via `internal/jobs`, goose + Atlas migrations, `habitat-lexgen`, `golang.org/x/oauth2`, `keyval.EncryptedStore`, testify.

**Spec:** `docs/superpowers/specs/2026-12-07-external-bridges-design.md`: "Identity: mapping external accounts to members", "What the host still enforces", "How members and apps find and read bridged data", "Stated limit", "Scale". Builds on `docs/superpowers/plans/2026-12-08-bridges-phase-1-host-and-kit.md` as amended by its ledger (`.superpowers/sdd/2026-12-08-bridges-phase-1-host-and-kit/progress.md`): `Principal`/`Resolver` live in Task 7's files, `CreateConnection` takes `ConnectionOptions`, `Connection` has `SuspendRemedy`.

## Global Constraints

- **Only host code writes link records.** No XRPC method, group session or member token may create, update or delete a record in a `network.habitat.identity` space. The group's attestation is the only thing `k.Identity` trusts.
- **Only members can be granted** (host rule 2). `Resolve` returns a `Member` only for a DID that is a current member of the connection's group at the moment of the call. A link to a non-member is stored but grants nothing.
- **Unresolved grants nothing** (connector obligation 2). Every resolver failure path returns `false` or an error, never a guess.
- **No cross-org minting.** The resolver mints a DID (`ResolveEmailIdentity`) only for an email whose domain is mapped to *this* group (`emaildomain.Store.LookupDomain` returns the same group DID).
- **Methods this phase:** `oidc`, `oauth`, `domain`. A record with any other `attestation.method` (including `admin`, phase 7) is ignored by the index and logged. `network.habitat.identity.claim` is phase 7.
- **`oauth` writes `account` links only.** Emails a source reports during account linking are not linked in this phase.
- **Fail closed in `listSpaces`.** Every row returned has passed `Enforcer.Authorize(read)` for the caller (which includes the bridge gate) in the same request.
- Identity space type `network.habitat.identity`, skey `self`, policy `org.atgrp.policy` granting `read` to role `admin` only, `Unlisted: true`.
- Link record key: lowercase unpadded base32 of `sha256(principal.String())`. One link per identity; a newer attestation replaces the older one, including its subject.
- Account-link flow state lives 10 minutes in `keyval.EncryptedStore` namespace `bridge_link_flows`, consumed on first use (as `mcpgateway.FlowsNamespace`). Source tokens obtained during linking are used once for `Whoami` and never stored.
- Scale target 100,000 bridged spaces per group: no request path in this plan reads every bridged space of a group.
- Both dialects. `internal/db/testutil.NewDB` is SQLite only; tests that need a River queue use `internal/keyval/keyvaltest` and must run with `HABITAT_TEST_PGURL` set (see ENV.md); "both dialects" means run the package with and without that variable where the helper switches.
- Commands (no `moon`; `.superpowers/sdd/ENV.md`):
  - Tests: `export HABITAT_TEST_PGURL='postgres://habitat:habitat@localhost:5432/habitat_test?sslmode=disable'; go test -count=1 <pkgs>` (start Postgres with `pg_ctlcluster 16 main start`).
  - Lexicons: `habitat-lexgen`, then `git status --short api/` and commit only the files for lexicons this task added; delete the six unrelated untracked files it also emits.
  - Migrations: from `cmd/pear`, regenerate `.atlas/{postgres,sqlite}.sql` with `go run ./schema <dialect>`, then `atlas migrate diff --env sqlite <name> && atlas migrate diff --env postgres <name>`; check with the `migration-check` loop in ENV.md.
  - Before each commit: `golangci-lint fmt <changed package dirs>` and `golangci-lint run <changed packages>`. Never run fmt over the repo root (walks `external/`).
- Commit messages: `bridge: ...`, `identity: ...`, `spaces: ...`, `pearserver: ...`, `lexicons: ...`.

## Review Focus

1. **A link to someone who is not (yet) a member.** A `domain` link minted for `dee@acme.com` before Dee signs in must not grant anything; when Dee's membership is created the watching connectors must be told and grant then. Pinned in Task 4 and Task 5.
2. **An account re-linked by another member.** Ana links Slack `U1`, then Bo signs in to the same Slack account and links it. The record is replaced, Ana stops resolving for `U1` and the watching connector is told to revoke. Pinned in Task 3 and Task 6.
3. **Forged links.** An admin's group session writing a `network.habitat.identity.link` record, or anyone creating a `network.habitat.identity` space, must be refused, and a link record in a space that is not the group's own `network.habitat.identity/self` written by the group must never enter `identity_links`. Pinned in Task 2 and Task 3.
4. **Member leaves between resolve and grant.** The gate still denies at read time (phase 1), and the leave job removes grants made by a job that resolved just before the leave. Pinned in Task 5.
5. **`listSpaces` across a large group.** One role covering 50,000 spaces must page in bounded queries; a space the ledger says is readable but the enforcer denies (suspended, member left) is never returned. Pinned in Task 8.

---

## File structure

| File | Responsibility |
| --- | --- |
| `lexicons/network/habitat/identity/link.json` (create) | Link record |
| `lexicons/network/habitat/bridge/{listSpaces,startAccountLink,unlinkAccount,listAccountLinks}.json` (create) | Member-facing methods |
| `internal/syntax/reserved.go` (modify) | Identity space type and collection, `IsHostReservedSpaceType` |
| `internal/spaces/observer.go` (create), `store.go`, `writes.go` (modify) | `WriteObserver` called in the write transaction; `StoreOption` |
| `internal/atgrp/identity.go` (create), `guard.go`, `writes.go` (modify) | `EnsureIdentitySpace`; refuse group writes to the identity space |
| `internal/authn/caller_group_session.go` (modify) | Refuse group-session writes to host-reserved spaces |
| `internal/pearserver/space_create_space.go` (modify) | Refuse creating host-reserved space types |
| `internal/bridge/links.go` | `Link`, `LinkStore`, `identity_links` model, rkey |
| `internal/bridge/observer.go` | `spaces.WriteObserver` for links and memberships |
| `internal/bridge/resolver.go` | `LinkResolver` (replaces `NewEmailDomainResolver`) |
| `internal/bridge/identity_jobs.go` | `bridge_link_changed`, `bridge_member_changed` workers |
| `internal/bridge/account_link.go` | `AccountLinker`, `LinkEnv`, host flow |
| `internal/bridge/discovery.go` | `bridge_space_roles` model, `ReadableSpaces` query |
| `internal/bridge/kit_spaces.go`, `kit_identity.go`, `models.go` (modify) | Maintain discovery columns; `ResolveAny` |
| `internal/login/router.go` (modify) | Write `oidc` links after Google sign-in |
| `internal/pearserver/bridge_*.go` (create), `routes.go` (modify) | Handlers and the link callback |
| `internal/atgrp/habitat.go` (modify) | Member methods for bridge account links |
| `internal/utils/jwt.go`, `internal/authn/space_credential.go` (modify) | Bridge credential lifetime rule |
| `cmd/pear/components.go`, `internal/pearapp/pearapp.go` (modify) | Wiring |

---

### Task 1: Lexicons and reserved names

**Files:** Create `lexicons/network/habitat/identity/link.json`, `lexicons/network/habitat/bridge/listSpaces.json`, `startAccountLink.json`, `unlinkAccount.json`, `listAccountLinks.json`; generated files under `api/habitat`; modify `internal/syntax/reserved.go`, test `internal/syntax/reserved_test.go`.

**Interfaces:**
- Produces (package `habitat_syntax`):
  - `const IdentitySpaceType syntax.NSID = "network.habitat.identity"`
  - `const IdentityLinkCollection syntax.NSID = "network.habitat.identity.link"`
  - `func IsHostReservedSpaceType(t syntax.NSID) bool` — true for `IdentitySpaceType` only (bridge types are guarded by phase 1's own checks).
  - `IdentityLinkCollection` added to `ReservedCollections`.
- Produces generated types:
  - `network.habitat.identity.link` (record, key `any`; required `subject`, `identity`, `attestation`): `subject` did; `identity` object `{kind` (knownValues `email`, `account`) required, `value` ≤320 (email), `source` ≤64, `externalId` ≤1024`}`; `attestation` object `{method` (knownValues `oidc`, `oauth`, `domain`, `admin`) required, `issuer` uri, `attestedBy` did, `at` datetime required`}`.
  - `network.habitat.bridge.listSpaces` (query): params `group` did required, `connection` string ≤16, `spaceType` nsid, `limit` integer 1–100 default 50, `cursor` string; output `{cursor?, spaces[] {space (at-space URI string), spaceType, connection, source, name, url?}}`. Errors: `NotMember`.
  - `network.habitat.bridge.startAccountLink` (procedure): input `{group did, connection string}`; output `{authorizationUrl uri}`. Errors: `ConnectionNotFound`, `LinkingNotSupported`.
  - `network.habitat.bridge.unlinkAccount` (procedure): input `{group did, connection string}`; output `{}`. Errors: `NotLinked`.
  - `network.habitat.bridge.listAccountLinks` (query): params `group`; output `links[] {source, externalId, connection?, at}`.

- [ ] **Step 1:** Write `TestIsHostReservedSpaceType`: true for `network.habitat.identity`; false for `network.habitat.identityx`, `network.habitat.bridge.fake.room`, `org.atgrp.members`. And `TestIdentityLinkCollectionReserved`: `ReservedCollections` contains it.
- [ ] **Step 2:** `go test ./internal/syntax/`. Expected: FAIL, undefined.
- [ ] **Step 3:** Implement the constants. Write the five lexicon files following `lexicons/network/habitat/mcp/startAuthorization.json` (procedure) and `lexicons/network/habitat/drop/file.json` (record).
- [ ] **Step 4:** Run `habitat-lexgen`; `git status --short api/` shows the new `api/habitat` files plus the six known unrelated ones; delete those six. `go build ./...` succeeds. Tests PASS.
- [ ] **Step 5:** Commit `lexicons: identity links and bridge member methods`.

### Task 2: Reserve the identity space

**Files:** Create `internal/atgrp/identity.go`, `identity_test.go`; modify `internal/atgrp/guard.go`, `internal/atgrp/writes.go`, `internal/authn/caller_group_session.go` (+ test), `internal/pearserver/space_create_space.go` (+ test).

**Interfaces:**
- Consumes: `atgrp.Store.createSpace` (unexported, runs in `WithGroupTx`), `habitat_syntax.IsHostReservedSpaceType`.
- Produces:
  - `func IdentitySpace(group syntax.DID) habitat_syntax.SpaceURI` — `ConstructSpaceURI(group, IdentitySpaceType, "self")`.
  - `func (s *Store) EnsureIdentitySpace(ctx context.Context, group syntax.DID) (habitat_syntax.SpaceURI, error)` — trusted; creates the space if missing with policy `{Type: PolicyAtgrp, Grants: [{Role: AdminRole, Read: true}], Unlisted: true}`; idempotent; a concurrent creator's `spaces.ErrSpaceAlreadyExists` is success.

Behaviour (host rule 1 and the "only host code writes links" constraint):
- `atgrp.Store.CreateSpaceAs`, `UpdateSpacePolicyAs`, `DeleteSpaceAs` and `ApplyGroupWrites`: a space whose type `IsHostReservedSpaceType` → `spaces.ErrReservedSpace`.
- `authn.GroupSession.WriteRepo`, `RemoveFromRepo` and `ManageSpace` on such a space → `denied("identity links are written only by the host")`.
- `pearserver.CreateSpace`: a reserved type answers `InvalidRequest` with `spaces.ErrReservedSpace`, as configuration types do today (`space_create_space.go:59`).
- The trusted `atgrp.Store.CreateSpace` is not changed; `EnsureIdentitySpace` uses the unexported `createSpace` inside `WithGroupTx`.

- [ ] **Step 1: Write failing tests.**
  - `TestEnsureIdentitySpaceCreatesOnce`: two calls return the same URI; one space row; the space is not in the `org.atgrp.space` index.
  - `TestIdentitySpaceReadableByAdminsOnly`: through the real `Enforcer`, an admin reads, a plain member does not, the group DID does.
  - `TestGroupSessionCannotWriteIdentitySpace`: a group session authorized by an admin with `space:*` gets `ErrDenied` from `WriteRepo` on `IdentitySpace(group)`.
  - `TestApplyGroupWritesRefusesIdentitySpace` → `spaces.ErrReservedSpace`.
  - `TestCreateSpaceRefusesIdentityType` (pearserver): a user creating `network.habitat.identity/x` under their own DID gets `InvalidRequest`.
- [ ] **Step 2:** `go test ./internal/atgrp/ ./internal/authn/ ./internal/pearserver/`. Expected: new tests FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the three packages in full. Expected: PASS, no regressions.
- [ ] **Step 5:** Commit `atgrp: a host-only identity space per group`.

### Task 3: Write observer, link records and the derived index

**Files:** Create `internal/spaces/observer.go`, `observer_test.go`; modify `internal/spaces/store.go` (`NewStore` gains variadic options), `internal/spaces/writes.go`; create `internal/bridge/links.go`, `links_test.go`, `internal/bridge/observer.go`, `observer_test.go`; modify `internal/bridge/models.go` (`Models()`), `cmd/pear/migrations/models.go` is unchanged (it already calls `bridge.Models()`); new migrations.

**Interfaces:**
- Produces (package `spaces`):

```go
// ObservedOp is one applied op of a batch, as stored.
type ObservedOp struct {
    Action     WriteAction        // WriteCreate | WriteUpdate | WriteDelete (puts resolved)
    Collection syntax.NSID
    Rkey       syntax.RecordKey
    Value      MarshaledRecord    // nil for deletes
    Prev       MarshaledRecord    // the value replaced or deleted; nil for creates
}
// WriteObserver sees every batch applied by applyWrites, inside its
// transaction, after the ops are stored and before commit. An error rolls the
// batch back.
type WriteObserver interface {
    ObserveWrites(ctx context.Context, tx *gorm.DB, space habitat_syntax.SpaceURI,
        repo syntax.DID, ops []ObservedOp) error
}
type StoreOption func(*Store)
func WithWriteObserver(o WriteObserver) StoreOption
func NewStore(db *gorm.DB, notifier Notifier, local LocalIdentities,
    repoUpdates RepoUpdateQueue, remoteSyncs RemoteSyncQueue, opts ...StoreOption) *Store
```

- Produces (package `bridge`):

```go
type Method string
const (MethodOIDC Method = "oidc"; MethodOAuth Method = "oauth"; MethodDomain Method = "domain")
type Link struct {
    Group syntax.DID; Principal Principal; Subject syntax.DID
    Method Method; Issuer string; At time.Time
}
type LinkRow struct { // table identity_links; unique (group, kind, source, value); index (group, did); unique (group, rkey)
    Group syntax.DID; Rkey syntax.RecordKey; Kind, Source, Value string
    DID syntax.DID; Method Method; Issuer string; At time.Time
}
func LinkKey(p Principal) syntax.RecordKey
func NormalizePrincipal(p Principal) (Principal, error) // email lowercased and parsed by emaildomain.ParseEmail; account needs Source and Value

type LinkStore struct{ /* db, spaces *spaces.Store, groups *atgrp.Store */ }
func NewLinkStore(db *gorm.DB, sp *spaces.Store, groups *atgrp.Store) *LinkStore
func (s *LinkStore) Put(ctx context.Context, l Link) error          // EnsureIdentitySpace, then PutRecord in the group's repo
func (s *LinkStore) Delete(ctx context.Context, group syntax.DID, p Principal) error // no-op if absent
func (s *LinkStore) Lookup(ctx context.Context, group syntax.DID, p Principal) (LinkRow, bool, error)
func (s *LinkStore) ForSubject(ctx context.Context, group, did syntax.DID) ([]LinkRow, error)
func (s *LinkStore) Rebuild(ctx context.Context, group syntax.DID) error // replace the group's rows from the records

// Observer is the spaces.WriteObserver pear installs. Phase 2 handles links
// here and memberships in Task 5.
type Observer struct{ /* queue *jobs.Queue */ }
func NewObserver(queue *jobs.Queue) *Observer
func (o *Observer) ObserveWrites(ctx, tx *gorm.DB, space habitat_syntax.SpaceURI, repo syntax.DID, ops []spaces.ObservedOp) error
```

Behaviour:
- `applyWrites` builds `ObservedOp`s from the ops it logged (the existing `spaceOp`s), reading `Prev` from the record row it replaced, and calls the observer only when at least one op applied. `ApplyRemoteSync` is not observed (external writers never write the group's own repo).
- The observer acts on links only when **all** hold: `space.SpaceType() == IdentitySpaceType`, `space.SpaceKey() == "self"`, `repo == space.SpaceAuthority()`, collection is `IdentityLinkCollection`. Anything else is ignored without error.
- Put/update: decode with the generated type; skip (log, no error) a record that fails validation, whose `method` is not one of the three, whose rkey is not `LinkKey` of its principal, or whose principal does not normalize. Upsert the row keyed by `(group, rkey)` in `tx`. If the row's previous `DID` differs, the change concerns both subjects.
- Delete: read the row by `(group, rkey)` in `tx`, delete it.
- Every indexed change inserts, with `Queue.InsertTx` in `tx`, a `bridge_link_changed` job (Task 5 defines the worker; this task defines `LinkChangedArgs{Group syntax.DID; Principal Principal}` with `Kind() = "bridge_link_changed"`, queue `bridge_access`, unique by args).
- `Rebuild` lists the group's link records (`spaces.Store.ListRecords` on `IdentitySpace(group)`, repo = group), applies the same validation, and replaces the group's rows in one transaction. It enqueues nothing.

- [ ] **Step 1: Write failing tests.**
  - `spaces`: `TestWriteObserverSeesBatchInTx` (observer records ops; create/update/delete arrive with `Prev` set for update and delete); `TestWriteObserverErrorRollsBack` (observer returns an error → `ApplyWrites` fails and the record is absent); `TestWriteObserverNotCalledForNoop` (deleting an absent record).
  - `bridge`: `TestLinkKeyStable`; `TestNormalizePrincipal` (`Ana@Acme.com` → `ana@acme.com`; account without source → error); `TestPutIndexesLink` (`Lookup` finds the subject; `ForSubject` lists it); `TestPutReplacesSubject` (link `U1` to ana then bo: one row, subject bo, two `bridge_link_changed` jobs); `TestDeleteRemovesRow`; `TestObserverIgnoresForeignSpaces` (a link record put by the group into `network.habitat.docs/x`, by a member into `IdentitySpace(group)`, and by a user into their own `network.habitat.identity/self` created directly with `spaces.Store.CreateSpace`: no row); `TestObserverSkipsAdminMethod` (record with `method: admin` → no row, no job, write succeeds); `TestObserverSkipsWrongRkey`; `TestRebuildMatchesIncremental` (put three, delete one, truncate the table, `Rebuild` → same rows).
- [ ] **Step 2:** `go test ./internal/spaces/ ./internal/bridge/`. Expected: FAIL.
- [ ] **Step 3:** Implement. Add `LinkRow` to `bridge.Models()`.
- [ ] **Step 4:** Migration `bridge_identity_links`; migration check passes on both dialects.
- [ ] **Step 5:** Run with and without `HABITAT_TEST_PGURL`. Expected: PASS.
- [ ] **Step 6:** Commit `bridge: identity link records and their index`.

### Task 4: The link resolver and `oidc` and `domain` links

**Files:** Create `internal/bridge/resolver.go`, `resolver_test.go`; modify `internal/bridge/kit_identity.go` (+ test); modify `internal/login/router.go` (+ `router_test.go`). Remove `NewEmailDomainResolver` and its test (its callers move to `NewLinkResolver`).

**Interfaces:**
- Consumes: `LinkStore` (Task 3); `emaildomain.Store.LookupDomain/GetDID/GetOrgDID`; `identity.EmailResolver.ResolveEmailIdentity`; phase 1 `Resolver`, `KitIdentity`, `Member`.
- Produces:

```go
// EmailMinter is identity.EmailResolver's minting call.
type EmailMinter interface {
    ResolveEmailIdentity(ctx context.Context, email emaildomain.Email) (*identity.Identity, error)
}
func NewLinkResolver(links *LinkStore, emails *emaildomain.Store, minter EmailMinter) Resolver
// Resolve (phase 1 signature): Resolve(ctx, group, p) (syntax.DID, bool, error)

func (i *KitIdentity) ResolveAny(ctx context.Context, ps ...Principal) (Member, Principal, bool, error)

// package login
type LinkWriter interface {
    AttestOIDC(ctx context.Context, group, member syntax.DID, email emaildomain.Email, issuer string) error
}
// Router gains: Links LinkWriter (optional)
func (s *LinkStore) AttestOIDC(ctx, group, member syntax.DID, email emaildomain.Email, issuer string) error
```

Behaviour (spec "Resolving a principal"; host rule 2; obligation 2):
- `Resolve` normalizes `p`; on failure returns `false`.
- `account` → `Lookup`; found → its DID; otherwise `false`. Mapping an account to an email through the connection's synced accounts is the connector's job: it resolves the email principal itself (`ResolveAny`).
- `email` → `Lookup`; found → its DID. Not found: if `LookupDomain(email.Domain())` returns this `group`: use `GetDID` if `GetOrgDID` of that DID is this group, otherwise `minter.ResolveEmailIdentity`; then `Put` a `domain` link (`Issuer` empty, `At` now) and return the DID. A domain mapped to another org, or not mapped → `false` and no write.
- The kit's `Resolve` (phase 1) still applies the membership check; `Resolver` returns DIDs, not members. Unchanged: a non-member DID resolves `false` in the kit.
- `ResolveAny` tries each principal in order and returns the first that resolves to a current member, with the principal that did.
- `login.Router.Exchange`, email branch: after `provisionEmailMember` succeeds and when `Links` is set, call `AttestOIDC(group from GetOrgDID, did, email, "https://accounts.google.com")`. A failure here is returned (sign-in fails closed rather than leaving a stale link set; the next sign-in retries). Only the Google provider path writes `oidc`; passthrough and PDS sign-ins write nothing.

- [ ] **Step 1: Write failing tests.**
  - `TestResolveEmailByLink`; `TestResolveAccountByLink`; `TestResolveUnlinkedAccountIsFalse`.
  - `TestResolveDomainEmailMintsAndLinks`: unlinked `new@acme.com` in the group's domain → DID returned, minter called once, a `domain` link row exists; second call does not mint.
  - `TestResolveExistingMemberEmailWritesDomainLink`: a `member_emails` row exists → no mint, `domain` link written.
  - `TestResolveOtherOrgsDomainIsFalse`: `x@other.com` mapped to another group → `false`, minter not called, no row.
  - `TestKitResolveNonMemberLinkIsFalse`: a link to a DID not in the group → `KitIdentity.Resolve` false.
  - `TestResolveAnyPrefersFirst`: account link to ana, email principal to bo → returns ana and the account principal.
  - `login`: `TestGoogleSignInWritesOIDCLink` (fake `LinkWriter` sees group, DID, email, issuer); `TestPDSSignInWritesNoLink`; `TestOIDCLinkFailureFailsSignIn`.
- [ ] **Step 2:** `go test ./internal/bridge/ ./internal/login/`. Expected: FAIL.
- [ ] **Step 3:** Implement; update `bridgetest.Env` to build `NewLinkResolver` with a fake minter.
- [ ] **Step 4:** Run `go test ./internal/bridge/... ./internal/login/`. Expected: PASS, including phase 1 conformance.
- [ ] **Step 5:** Commit `bridge: resolve principals through identity links`.

### Task 5: Identity jobs: links and memberships tell connectors

**Files:** Create `internal/bridge/identity_jobs.go`, `identity_jobs_test.go`; modify `internal/bridge/observer.go`, `internal/bridge/host.go` (`RegisterWorkers`), `internal/bridge/bridgetest/{connector,conformance}.go`.

**Interfaces:**
- Consumes: phase 1 `Host.IdentityChanged(ctx, tx, group, p)`, `Store.RevokeMemberGrants`, `IdentityChange`, `IdentityWatcher`; `LinkStore.ForSubject`; `atgrp.MembershipCollection`, `atgrp.MembersSpace`.
- Produces:

```go
type LinkChangedArgs struct{ Group syntax.DID; Principal Principal }       // Task 3
type MemberChangedArgs struct{ Group, Member syntax.DID; Joined bool }     // kind "bridge_member_changed", queue bridge_access, unique by args
func (h *Host) MemberLeft(ctx context.Context, group, member syntax.DID) error
func (h *Host) MemberJoined(ctx context.Context, group, member syntax.DID) error
```

Behaviour (host rule 2; spec: "When a link is written or removed, or a membership is created, a `bridge.identity` job calls the connector's `IdentityChanged` … A member leaving the group is handled by the host directly and the connector is told afterwards"):
- Observer, membership branch: `space == atgrp.MembersSpace(repo)` and collection `org.atgrp.membership`. A create (no `Prev`) → `MemberChangedArgs{Joined: true}`; a delete → `{Joined: false}`; an update (role change) → nothing. The member DID is the record key (`atgrp.memberKey` uses the member's DID as the rkey). Inserted with `InsertTx` in the write's transaction, so it commits with the membership. This covers `Admit`, `Join`, `CreateMembership`, `DeleteMembership`, `Leave` and admin group-session writes, which all go through `applyWrites`.
- `bridge_link_changed` worker: `Host.IdentityChanged(ctx, tx, group, principal)` in a transaction the worker opens, which enqueues one phase 1 `bridge_identity` job per watching connection. The `bridge_identity` worker computes `Resolved` and `Member` at run time through the resolver and the membership check, never from the job's arguments.
- `bridge_member_changed` worker, `Joined == false`: `RevokeMemberGrants(group, member)` first, then `IdentityChanged` for every principal in `ForSubject(group, member)`. Idempotent.
- `Joined == true`: `IdentityChanged` for every principal in `ForSubject(group, member)`. Grants nothing itself; a connector watching one of those principals decides.
- The phase 1 watchdog sweep stays as the backstop for anything missed.
- `bridgetest`: the fake connector implements `IdentityWatcher`: on a change for a watched principal it re-applies the access of each room tagged in the watch, through the same code as `SyncAccess` for one room.

New conformance subtests (`RunConformance`; skipped for a connector that is not an `IdentityWatcher`):

| Subtest | Script | Assert |
| --- | --- | --- |
| `LinkGrantsWithoutSync` | Scope with `eve@elsewhere.org` (a group member with no link); sync; `LinkStore.Put` an `oidc` link eve@ → eve; drain jobs; no access or crawl job runs. | eve reads. |
| `UnlinkRevokesWithoutSync` | Continue: `LinkStore.Delete`; drain. | eve cannot read. |
| `JoinGrantsWithoutSync` | dee (domain-minted, not a member) on a scope; sync; admit dee; drain. | dee reads. |
| `LeaveRevokesImmediately` | ana on a scope; sync; `DeleteMembership(ana)`; drain only `bridge_member_changed`; re-admit ana; drain only `bridge_member_changed`. | No `bridge_grants` row for ana after the leave job; ana cannot read after rejoining until the connector grants again. |

- [ ] **Step 1: Write failing tests**: the four subtests above, and unit tests `TestObserverEnqueuesMemberChangedInTx` (rolled-back membership write → no job), `TestObserverIgnoresRoleChange`, `TestMemberLeftRevokesThenTells` (recorded order: revoke, then `IdentityChanged`), `TestIdentityJobComputesResolutionAtRunTime` (link deleted between enqueue and run → `Resolved == false`).
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL` set. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run `go test ./internal/bridge/...` with and without the variable where it applies. Expected: PASS.
- [ ] **Step 5:** Commit `bridge: links and memberships tell connectors`.

### Task 6: Account linking in the host

**Files:** Create `internal/bridge/account_link.go`, `account_link_test.go`; modify `internal/bridge/connector.go`, `internal/bridge/host.go`, `internal/bridge/bridgetest/connector.go`.

**Interfaces:**
- Consumes: `Registry`, `Store.GetConnection`, `KitCredentials` decryption logic (phase 1 Task 7), `LinkStore`, `keyval.EncryptedStore`, `oauth2.Config`, `Memberships.IsMember`.
- Produces:

```go
// LinkEnv is what an AccountLinker sees: read-only, no kit, no writes.
type LinkEnv struct { Connection ConnectionID; Group syntax.DID; Source string; Settings Settings }
func (e LinkEnv) Credentials(ctx context.Context, out any) error

type LinkedAccount struct { ExternalID string; Name string }
// Optional. A connector whose source can tell who signed in implements it.
type AccountLinker interface {
    // LinkOAuth returns the OAuth client members sign in with. The host sets
    // RedirectURL, state and PKCE.
    LinkOAuth(ctx context.Context, env LinkEnv) (*oauth2.Config, error)
    // Whoami asks the source who the token belongs to. ExternalID must be the
    // same id the connector uses in account principals (qualified by tenant
    // where the source's ids are per tenant).
    Whoami(ctx context.Context, env LinkEnv, client *http.Client) (LinkedAccount, error)
}

var ErrLinkingNotSupported, ErrLinkFlowNotFound, ErrLinkFailed, ErrNotLinked error
type LinkFlowOptions struct { Flows keyval.EncryptedStore; CallbackURL string; HTTPClient *http.Client }
func (h *Host) WithAccountLinking(o LinkFlowOptions) *Host
func (h *Host) StartAccountLink(ctx context.Context, group, member syntax.DID, conn ConnectionID) (authURL string, err error)
func (h *Host) CompleteAccountLink(ctx context.Context, state, code string) (LinkRow, error)
func (h *Host) UnlinkAccount(ctx context.Context, group, member syntax.DID, conn ConnectionID) error
func (h *Host) AccountLinks(ctx context.Context, group, member syntax.DID) ([]LinkRow, error) // kind account only
```

Behaviour:
- Start: the connection must exist, belong to `group`, be enabled; the member must be a current member; the connector (from `Registry`) must implement `AccountLinker`, else `ErrLinkingNotSupported`. Store `{group, member, connection, verifier}` under a random state for 10 minutes; return `cfg.AuthCodeURL(state, S256 challenge)`.
- Complete: `ConsumeEncrypted` the state first (no replay). Re-check that the connection is still enabled in the same group and the member is still a member. Exchange with the verifier; build `cfg.Client(ctx, token)` over `HTTPClient`; `Whoami`; an empty `ExternalID` → `ErrLinkFailed`. `LinkStore.Put(Link{Principal: {account, connector.Source(), ExternalID}, Subject: member, Method: oauth, Issuer: cfg.Endpoint.AuthURL's origin, At: now})`. The token is dropped.
- Unlink: deletes the account link for `(connector.Source(), *)` whose subject is the member. `ErrNotLinked` if none. Only the subject may unlink their own link through this call.
- The observer (Task 3) and Task 5 jobs then tell the watching connectors; nothing here calls connectors beyond `LinkOAuth`/`Whoami`.
- `bridgetest`: the fake connector implements `AccountLinker` against an `httptest` OAuth server (`mcpgatewaytest` shows the shape) whose userinfo returns a scripted id.

- [ ] **Step 1: Write failing tests.**
  - `TestAccountLinkRoundTrip`: start → follow the URL to the fake server → complete → an `oauth` link `account/fake/<id>` with subject ana; `AccountLinks(ana)` lists it.
  - `TestAccountLinkStateSingleUse`: completing twice → second `ErrLinkFlowNotFound`.
  - `TestAccountLinkExpired`: after 10 minutes (fake clock on the keyval TTL) → `ErrLinkFlowNotFound`.
  - `TestAccountLinkNonMember`: start by a non-member → error; member removed between start and complete → error and no link.
  - `TestAccountLinkDisabledConnection` → error.
  - `TestAccountLinkUnsupported`: a connector without `AccountLinker` → `ErrLinkingNotSupported`.
  - `TestAccountRelinkMovesSubject`: ana links id 7, bo links id 7 → one row, subject bo.
  - `TestUnlinkOwnOnly`: bo cannot unlink ana's link (`ErrNotLinked`).
  - `TestAccountLinkTokenNotStored`: no keyval key and no table row holds the access token after completion.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `bridge: members link source accounts by signing in`.

### Task 7: Account-link XRPC methods and callback

**Files:** Create `internal/pearserver/bridge_account_link.go`, `bridge_link_callback.go`, `bridge_account_link_test.go`; modify `internal/pearserver/routes.go`, `internal/pearserver/server.go` (`bridge *bridge.Host` from `app.Bridge`), `internal/atgrp/habitat.go` (+ test).

**Interfaces:**
- Consumes: Task 6 host methods; `groupHostCaller`, `requireGroupMethod` (`internal/pearserver/group_auth.go`); the callback page template in `mcp_oauth_callback.go`.
- Produces:
  - Routes `/xrpc/network.habitat.bridge.startAccountLink`, `.unlinkAccount`, `.listAccountLinks`; `const BridgeLinkCallbackPath = "/bridge-link/callback"` (GET).
  - `atgrp.MemberMethods` gains `network.habitat.bridge.startAccountLink`, `network.habitat.bridge.unlinkAccount`, `network.habitat.bridge.listAccountLinks`; `GrantBuiltinMethods` adds them to existing groups as it does for other methods.

Behaviour:
- Each method authenticates with `groupHostCaller` (service auth, as the MCP methods) and `requireGroupMethod(org, <method>)`. The member is the service-auth subject; a group session is refused by `groupHostCaller` already.
- Errors: `ErrLinkingNotSupported` → `LinkingNotSupported` 400; unknown or foreign connection → `ConnectionNotFound` 400; `ErrNotLinked` → `NotLinked` 400.
- The callback renders the same page as `McpOAuthCallback` with message type `habitat-bridge-link`; `error` query → 400 page; `ErrLinkFlowNotFound` → 400 "expired"; `ErrLinkFailed` → 400; anything else → 500. `Cache-Control: no-store`, `Referrer-Policy: no-referrer`. Factor the template into a shared helper rather than copying it.

- [ ] **Step 1: Write failing tests** with `pearserver/testutil`: `TestStartAccountLinkReturnsURL`; `TestStartAccountLinkRequiresMemberMethod` (a member whose roles lack the rpc permission → 401); `TestLinkCallbackCompletes` (end to end with the fake connector and fake OAuth server; a link row exists; page says connected); `TestLinkCallbackExpired`; `TestUnlinkAccount`; `TestListAccountLinksOwnOnly`; `atgrp`: `TestGrantBuiltinMethodsAddsBridgeMethods`.
- [ ] **Step 2:** `go test ./internal/pearserver/ ./internal/atgrp/`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `pearserver: members link source accounts`.

### Task 8: `network.habitat.bridge.listSpaces`

**Files:** Create `internal/bridge/discovery.go`, `discovery_test.go`; modify `internal/bridge/models.go` (`Space` gains `URL string`, `PublicRead bool`; new `SpaceRole`), `internal/bridge/kit_spaces.go`; create `internal/pearserver/bridge_list_spaces.go`, `bridge_list_spaces_test.go`; modify `routes.go`; migration.

**Interfaces:**
- Consumes: phase 1 `Space`, `Grant`, `Connection`, `KitSpaces.Create/SetPolicy/Delete`; `atgrp.Store.MemberRoles`; `spacepolicy.Enforcer.Authorize`; `authn.Caller.Reads` and `ReadGrant.Limit`.
- Produces:

```go
type SpaceRole struct { Space habitat_syntax.SpaceURI; RoleID string } // bridge_space_roles; primary (space, role_id); index (role_id, space)
type ListFilter struct { Connection ConnectionID; SpaceType syntax.NSID }
type ReadableSpace struct { Space Space; Source string }
type RoleSource interface { MemberRoles(ctx context.Context, group, member syntax.DID) ([]atgrp_policy.RoleID, error) }
func (s *Store) ReadableCandidates(ctx context.Context, group, member syntax.DID, roles []string,
    f ListFilter, after habitat_syntax.SpaceURI, limit int) ([]ReadableSpace, error)
type Discovery struct{ /* store, roles RoleSource, enforcer *spacepolicy.Enforcer */ }
func NewDiscovery(store *Store, roles RoleSource, enforcer *spacepolicy.Enforcer) *Discovery
func (d *Discovery) List(ctx context.Context, group, member syntax.DID, f ListFilter,
    allow func(habitat_syntax.SpaceURI) bool, cursor string, limit int) (spaces []ReadableSpace, next string, err error)
```

Behaviour:
- Kit maintenance (in the same fenced transaction as the policy write): `Create`/`SetPolicy` with an `org.atgrp.policy` replace the space's `bridge_space_roles` rows with the roles granted `read`, and set `PublicRead` from the policy; any other kind deletes them and sets `PublicRead` from the policy. `Delete` removes them. `Create` stores `info.URL`.
- `ReadableCandidates` is one SQL statement over the group's connections (`bridge_connections.group = ?`), returning spaces with `state = 'active'`, neither space nor connection suspended, matching the filter, with `space > after`, ordered by `space`, `LIMIT limit`, where **any** of:
  1. a `bridge_grants` row `(kind = 'member', target = space, member = ?)`;
  2. a `bridge_space_roles` row whose `role_id` is in `roles ∪ {roles granted to the member through bridge_grants kind 'role'}`;
  3. `public_read`;
  4. `policy_kind = spaces.PolicyManagedSpace` (`com.atproto.managedspace.policy`) (the enforcer decides below).
  Written as a `UNION` of indexed sub-selects, each with its own `ORDER BY space LIMIT`, so no branch scans the group's spaces.
- `Discovery.List`: reject a non-member (`ErrNotMember`); fetch `roles` once from `RoleSource` (≤100); loop: fetch `limit` candidates after the cursor; for each, require `allow(space)` (the token's read scope) and `Enforcer.Authorize(Read, UserActor{member})` allowed; stop when `limit` rows are kept or 3 × `limit` candidates have been checked; the next cursor is the last candidate *checked*, so a page may hold fewer than `limit` rows while a cursor is still returned. A cursor is the space URI, base64url-encoded; a malformed one → `ErrInvalidCursor`.
- Handler: authenticate with `authn.ValidatorMethodOAuth` and `authn.ValidatorMethodServiceAuth`; `caller.Reads(ctx)`; a space credential (`grant.Space != ""`) or a group session → `InvalidRequest` ("listSpaces lists a member's own access"); `allow` = `grant.Limit.ReadAccess(space) == scope.ReadAll`. `NotMember` → 401. Output fields from `Space`, `Connection.Source`.

- [ ] **Step 1: Write failing tests.**
  - `TestListSpacesMemberList`: ana granted on A, bo on B → ana sees A only.
  - `TestListSpacesConnectionRole`: org-wide space granting the connection role; holder sees it, non-holder does not.
  - `TestListSpacesGroupRole`: an atgrp space granting an existing group role (from a role map); holders see it.
  - `TestListSpacesSkipsSuspended`: suspended space and suspended connection are absent.
  - `TestListSpacesDropsEnforcerDenials`: hand-insert a `bridge_grants` row for a member the enforcer denies → not returned.
  - `TestListSpacesFilters`: by connection and by type.
  - `TestListSpacesPaging`: 250 readable spaces, limit 100 → three pages, no duplicates, no gaps.
  - `TestListSpacesBoundedQueries` (SQLite, `testutil.NewDB` with a GORM callback counting statements): 5,000 spaces granted to one role, 50,000 bridged spaces in the group overall; one page of 100 issues a constant number of statements, independent of group size, and each candidate statement returns ≤ `limit` rows.
  - `TestKitMaintainsSpaceRoles`: `SetPolicy` from role A to role B updates `bridge_space_roles`; switching to memberspace removes them.
  - pearserver: `TestBridgeListSpacesScopeFilter` (an app token whose scope allows only `network.habitat.bridge.fake.room` does not see `network.habitat.bridge.fake.other`); `TestBridgeListSpacesRejectsSpaceCredential`; `TestBridgeListSpacesNonMember` (401 `NotMember`).
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement; migration `bridge_discovery`.
- [ ] **Step 4:** Run both packages; migration check. Expected: PASS.
- [ ] **Step 5:** Commit `bridge: list the bridged spaces a member can read`.

### Task 9: Ten-minute credentials for bridge space types

**Files:** Modify `internal/utils/jwt.go` (+ test), `internal/authn/space_credential.go` (+ test), `internal/pearserver/space_credential.go`, `internal/bridge/host.go`.

Today every credential is minted with `utils.DefaultSpaceCredentialTTL` (10 min) by `utils.SpaceCredential`, called from `pearserver.issueCredential` and `remotesync`. Nothing yet issues longer ones. This task makes the bridge rule explicit and enforced, so a later longer-lived option cannot reach bridged spaces.

**Interfaces:**
- Produces:
  - `const BridgeSpaceCredentialTTL = DefaultSpaceCredentialTTL` and `func SpaceCredentialTTL(spaceType syntax.NSID, requested time.Duration) time.Duration` in `utils`: bridge types → `min(requested, BridgeSpaceCredentialTTL)`; others → `min(requested, MaxSpaceCredentialTTL)`; `requested <= 0` → default.
  - `func WithTTL(d time.Duration) SpaceCredentialOpt` — `SpaceCredential` applies `SpaceCredentialTTL(space.SpaceType(), d)`, so the clamp holds for every caller.
  - `authn.SpaceCredentialAuthMethod.verify`: a credential for a bridge space type with `exp - iat > BridgeSpaceCredentialTTL + 5 s` is rejected (`rejectInvalidRequest`), whoever signed it.
  - `func RevocationDelay(c Connection) time.Duration` in `bridge`: `c.AccessEvery + utils.BridgeSpaceCredentialTTL`, for the admin UI (phase 4).

Behaviour: the notify webhook registration in `AuthorizeSpaceSync` keeps using the credential's own lifetime (read it from the minted credential rather than the constant), so a bridged space's registration also ends at 10 minutes.

- [ ] **Step 1: Write failing tests.** `TestSpaceCredentialTTLClampsBridge` (`WithTTL(60m)` on a bridge space → `exp - iat == 600`); `TestSpaceCredentialTTLAllowsLongerElsewhere` (60 min on `network.habitat.docs`); `TestVerifyRejectsLongBridgeCredential` (hand-signed 30-minute credential for a bridge space → rejected; same for a docs space → accepted); `TestRevocationDelay`.
- [ ] **Step 2:** `go test ./internal/utils/ ./internal/authn/ ./internal/bridge/`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run, plus `./internal/pearserver/`. Expected: PASS.
- [ ] **Step 5:** Commit `utils: bridge space credentials never outlive ten minutes`.

### Task 10: Wire into pear

**Files:** Modify `cmd/pear/components.go`, `internal/pearapp/pearapp.go`; test `cmd/pear/pear_test.go` (SQLite path only; the Postgres startup tests need Docker).

Changes:
- Build `bridge.NewObserver(jobQueue)` before `spaces.NewStore` (`components.go:283`) and pass `spaces.WithWriteObserver(observer)`. The observer needs only the queue.
- After the stores exist: `links := bridge.NewLinkStore(db, spacesStore, groups)`; `resolver := bridge.NewLinkResolver(links, emailDomainStore, emailResolver)` replaces `bridge.NewEmailDomainResolver` in the host's `Deps`; `loginRouter.Links = links`.
- `host.WithAccountLinking(bridge.LinkFlowOptions{Flows: encryptedKV.Namespace("bridge_link_flows"), CallbackURL: "https://" + domain + pearserver.BridgeLinkCallbackPath, HTTPClient: outboundClient})`.
- `app.Bridge` and a `app.BridgeDiscovery` (`bridge.NewDiscovery(store, groups, enforcer)`) for the handlers.
- Register the new job workers through `host.RegisterWorkers()`.

- [ ] **Step 1: Write the failing test** `TestPearStartsWithIdentityLinks`: components build on a test database; admitting a member through `atgrp.Store.Admit` inserts a `bridge_member_changed` job; a Google-free email sign-in path is not exercised.
- [ ] **Step 2:** `go test ./cmd/pear/ -run TestPearStartsWithIdentityLinks`. Expected: FAIL.
- [ ] **Step 3:** Wire.
- [ ] **Step 4:** `go test ./internal/... ./cmd/pear/` (with `HABITAT_TEST_PGURL`), migration check. Expected: PASS except the known Docker-only tests.
- [ ] **Step 5:** Commit `pear: identity links, account linking and bridge discovery`.

---

## Carried to later phases

- **Phase 3** builds on `Host` workers and the observer; nothing here changes.
- **Phase 4 (Slack)** maps Slack user ids to emails in `k.State` and calls `ResolveAny(account, email)`; its `AccountLinker` uses Slack's OpenID Connect sign-in. Admin UI shows `RevocationDelay`, watched principals and account links.
- **Phase 5 (GitHub)** is the first real `AccountLinker` that matters (no verified email without SAML).
- **Phase 6:** `k.Relations` must write `bridge_grants` rows (kind `member`) for each direct user relation so `listSpaces` finds relationspace spaces.
- **Phase 7:** `admin` method (with `attestedBy`), `network.habitat.identity.claim` written by members, and an admin view of the identity space.

## Open questions / assumptions

1. **Account → email lives in the connector, not the resolver.** The spec's step 1 ("account → email through the connection's synced accounts") is done by the connector with `ResolveAny(accountPrincipal, emailPrincipal)`, because phase 1's `Resolver.Resolve(ctx, group, p)` has no connection. If the controller wants it in the resolver, `Resolve` needs a connection argument and a per-connection account table.
2. **One link per identity, newest wins.** Link rkey is derived from the principal only, so a re-link by another member replaces the subject. Alternative: refuse a second subject and require an unlink first.
3. **`oauth` writes no email links**, even when the source reports a verified email. Conservative; revisit for Slack, whose OpenID response carries `email_verified`.
4. **Tenant-scoped account ids are the connector's job** (`ExternalID` must include the workspace or org where ids are per tenant). Not enforced by the host.
5. **The resolver writes `domain` links as a side effect of `Resolve`**, outside the kit's fenced transaction. A fenced-out job can therefore still leave a `domain` link behind. Assumed harmless (a link alone grants nothing).
6. **Sign-in fails if the `oidc` link cannot be written.** Chosen fail-closed; the alternative is to log and continue, since a missing `oidc` link is recoverable through `domain`.
7. **Membership changes are observed only through `applyWrites`.** `ApplyRemoteSync`, `ImportRepo` of a group's own members space during migration, and `DeleteSpace` of a whole group are not observed; the phase 1 watchdog sweep covers leaves within 5 minutes. A migrated group's `identity_links` need `LinkStore.Rebuild`; when to run it is not decided.
8. **Group sessions cannot call `listSpaces`.** A group session can read every bridged space its scopes allow; listing them for it would need a different query (all spaces of the group filtered by scope) and is left out.
9. **`managedspace` spaces are candidates in every `listSpaces` call** and are filtered by asking the managing app per row, bounded by 3 × `limit` checks per page. A connector that uses managedspace heavily makes pages sparse.
10. **`network.habitat.identity` is not an atgrp configuration type**, so `atgrp` index and writer reconciliation treat it as an ordinary unlisted group space; only the new `IsHostReservedSpaceType` guards protect it.
11. **The rpc permission string for member methods changes** when the bridge methods are appended to `MemberMethods`; `GrantBuiltinMethods` adds the new string beside the old one, as it already does for any addition. Assumed acceptable.
12. **Credential TTL enforcement in `verify` applies to credentials signed by any host** for a bridge space type. Only pear signs for its groups today, so this only guards future code.
