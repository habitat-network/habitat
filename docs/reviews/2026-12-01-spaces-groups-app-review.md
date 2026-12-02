# Spaces, groups and app: review and simplification plan

Date: 2026-12-01. Scope: pear's implementation of atproto spaces (proposal 0016) and Atmosphere Groups (`org.atgrp`, the opensocial proposal), and `typescript/apps/app`, reviewed against `external/atproto-proposals`, `external/atgrp-spec`, `external/group-host`, `external/atproto` and `external/effect`.

## Summary

The code is careful and well tested, but it is carrying three generations of the same product at once, and most of the complexity found in this review is the cost of that overlap rather than of any single bad design.

| Generation | Groups | Spaces surface | Policy |
|---|---|---|---|
| 1 (legacy) | `community.opensocial.*`, `internal/opensocial`, `invite_rows` | `network.habitat.space.*` | relationspace + OpenFGA (`internal/perms`, `internal/fgastore`) |
| 2 (current spec) | `org.atgrp` records, `internal/atgrp` | `com.atproto.space.*` | `org.atgrp.policy`, memberspace, managedspace, personalspace |

Both rows are live in pear, in the app, and in the data. Every layer forks on which one it is looking at: handlers (`p.groups == nil`, `IsComAtprotoRequest`, `policy.Type == PolicyAtgrp`), the store (`remote bool`), and the app (`groupKind`, called from 20+ places).

The recommendations reduce to five moves, in this order:

1. **Fix the correctness gaps** listed in the next section. They are small and independent of everything else.
2. **Finish the migration and delete generation 1.** This removes roughly 4,000 lines of Go and 600 to 800 lines of TypeScript, and is the precondition for most other simplifications.
3. **Give pear one write path and one authorization seam.** Group write rules are currently a helper each handler must remember to call; one handler forgot.
4. **Split `spaces.Store`** (38 methods, 9 tables) along the proposal's own line between repo host and space host, and move the oplog and event log to the shape the reference implementations use.
5. **Push Effect one layer further down in the app.** The request layer is idiomatic Effect v4; the layer beneath it is Promise code bridged with `Effect.runPromise` inside effects, which is where errors, tracing and caching are lost.

### How much to trust this document

Five reviewers each read one area in full and reported with file and line evidence. I then re-read the code behind the claims marked **(verified)** below. Everything else is reported from a single read and has not been independently rechecked. No tests were run and no code was changed. Line numbers are as of commit `92ff351`.

Two reference caveats:

- The `external/atproto` submodule is pinned to a commit with no spaces code. The spaces comparison used a separate clone of the `permissioned-data` branch (`355b733`). The pin should be moved so the reference is usable in place.
- `external/effect` is at 4.1.4; the app depends on 4.1.7. API claims were checked against the checkout, not the installed version.

## Status (updated 2026-12-01, end of day)

### Decisions taken
- **relationspace stays.** It is Habitat's own policy for richer permissions across apps, so `network.habitat.relationship.*`, `spacepolicy/relationspace`, `perms` and `fgastore` stay and are no longer deletion candidates. Open decision 1 is closed.
- **`frontend/` and `brain` are set aside.** They neither drive nor block the plan.

### Done
**Correctness (section 1).**
- C1 to C11 and C13 are fixed in #1647 to #1659, plus #1666 (a flaky e2e test) and #1667 (a `listSpaces` follow-up to #1657).
- C12 needed no fix, because #1644 had already removed the code.
- C6 is only partly done: per-write revs remain (see "Still open from section 1").

**Refactors.**

| Item | PR | Result |
|---|---|---|
| §6.1 the app's `groupKind` fork | #1644 (not from this review) | Legacy group support removed from the app |
| §4.2 one write implementation | #1670 | `applyWrites` is the only write path. `WritePut` is resolved in the transaction, so handlers no longer read before writing. Clear and import are single transactions. Net −188 non-test lines |
| §4.1 interface half | #1675 | `spaces.Store` is a concrete struct, not a 38-method interface. Small consumers declare 1–4-method interfaces; pearserver and the transactional consumers take `*spaces.Store`. Net −174 lines |
| §4.1 table split | #1690 | `space_repos` is now only the writer set (always the 32-byte digest, no `Remote` column); the 2048-byte LtHash lives in `space_repo_heads`. A remote writer is a writer row with no head. Data migration included |
| §4.1 one write call | this PR | `ApplyWrites` decides from the space itself whether it is hosted here (advance the space rev, notify syncers) or elsewhere (enqueue `notifyRepoUpdate`). `ApplyRemoteWrites`, `HostedElsewhere` and `ErrSpaceHostedHere` are gone, and so are the remote/local forks in pearserver and atgrp. Still open: exporting separate `Repos`/`Authority` types (ranked item 6 below) |
| §7 E4 and E1 | #1671 | One per-request layer (`effect/layers.ts`). A `SpaceReads` service over the `spaceSync` Effect services replaces `withSpaceReader`, so credentials and identities are shared per request. An expired session while minting a delegation now signs the member out. App source net +235, mostly explicit error mapping in `spaceReads.ts` |
| §6.5 and §6.2 | #1674 | `orgInput`/`orgFn` replace ~40 hand-written `requireOrg` preambles. `GroupSnapshots` reads roles, memberships and confirmations at most once per request. Members page: confirmation reads 4N→3N, profile fetches 2N→N. App source −124 |
| §6.6, in part | #1672 (not from this review) | The app's proxy service id is `#atgrp` instead of `#habitat` |
| §4.3 `listBlobs` | this PR | `com.atproto.space.listBlobs` is registered and served by pear, paged by cid |
| §5.2 one scope package | this PR | `internal/scope` parses and compares space:, rpc: and include: scopes, on indigo's `auth.ParsePermissionString`, `Permission.ScopeString` and `lexicon.SchemaPermission`. `atgrp`'s parser, `spacescope` and Habitat's legacy `org:` scopes are gone. Malformed scopes are an error from `Parse`/`ParseSet`; `Granted` is the named lenient path for already-accepted tokens and records. Host capability (no moderation, join-request queues or direct admission for group sessions) moved out of the parser into `atgrp`. The legacy `Action` enum and OpenFGA relations remain until §2 |

**Current sizes on main.**
- Go, non-test lines: `spaces` 4,079 (was 4,302), `pearserver` 7,336 (was 7,376), `atgrp` 3,772, `spacepolicy` 2,143, `opensocial` 1,536.
- App: `requireOrg(` appears 5 times (was ~50).

### In review
- **§6.3 typed `spaceRepo` and §7 E2, docs helpers to Effect: #1679.**
  - Group and doc writes go through a typed `spaceRepo` over the generated schemas, and every relationship call is typed.
  - The docs and comments helpers are `Effect.fn` over `Habitat`.
  - `attempt`, `promiseClient` and `habitat.client` are removed.
  - Durable Objects run Effects through one `objectRuntime` each.
  - App source net −105.
- **Its follow-ups:**
  - A named `LastAdmin` error from pear's `leaveGroup`, since the app still matches on message text.
  - Fix the crdt lexicon's `blob` type.
  - Move `getSpaceBlob` and the apps runner onto `objectRuntime`.

### Still open from section 1
- **Invites skip the authorizer check.** A group session's invites written to an inbox are not checked against the authorizer's live invite rights.
- **`getSpace` uses `ActionRead`.** Any reader sees the policy, the same problem C13 fixed for `listMembers`.
- **`org.atgrp.leaveGroup` leaves the legacy membership.** The LLM API, MCP gateway and search keep granting access.
- **The app's `listMyInvites` swallows `SessionExpired`.**
- **No escalation check on a new group space's initial policy** (from #1649; group-host doesn't check this either).
- **Per-write revs.** Writes in one `applyWrites` batch get separate revs; fixing it needs the oplog change in §4.3.

### Who still holds the legacy model in place
`relationspace` is no longer on this list; it stays.

| Caller | Uses |
|---|---|
| `frontend/` (home.habitat.network, set aside) | All of `community.opensocial.*` |
| `brain` (set aside) | `community.opensocial.createSpace`, legacy member and profile records |
| pear's own LLM API, MCP gateway, search indexer, email sign-in and OAuth | Read legacy memberships |
| `pkg/sap` | `network.habitat.space.*` aliases |

### Next steps, ranked
None of these depend on an open decision. Items 1 and 2 are the highest payoff.

1. **Move pear's legacy-membership consumers to atgrp (part of §2, step 2).**
   - Today the LLM API (`llm_openai.go`), MCP gateway (`mcpgateway/store.go`), search (`search/indexer.go`, `searchconfig`), email sign-in and OAuth app-access read `opensocial` memberships.
   - Moving them onto one consumer-declared membership interface implemented by `atgrp` fixes the `leaveGroup` gap and gives `org.atgrp.requestJoin` members LLM, MCP and search access.
   - After this, `internal/opensocial` is used only by the legacy HTTP endpoints for `frontend/` and `brain`.
   - Medium effort; this is the next real correctness win.
2. **pear handler layer (§3.1, §3.2).**
   - A typed `xrpc.Query`/`Procedure` adapter, one error table, a pure `Authenticate`, and auth methods declared per route.
   - Today there are 76 `validator.Request(` calls and 448 `httpx.Write*` calls across ~80 handler files. Estimated 40–50% fewer handler lines.
   - Do it API group by API group, starting with the space handlers. Split `PearServer` into per-area APIs as you go, which also narrows pearserver's dependency on `*spaces.Store`.
   - The single write seam taking a `Session` closes the invite-authorizer gap structurally.
3. **atgrp (§5.1–5.3).**
   - Split into `rbac` (pure), `records` and `service`; type `RoleID` and `Action`. (The one `scope` package, §5.2, is done.)
   - Settle how transactional consumers take the store: pass a transaction-scoped store, or use adapters. That resolves #1675's follow-up.
4. **Small correctness follow-ups (each a small PR).**
   - `getSpace` authorization.
   - `listMyInvites` catch-all.
   - Save roles in one `applyWrites` instead of one request per role.
   - Merge the members page's queries into one server function, so the snapshot is shared across them.
5. **App Effect tail (§7).**
   - E5: a `Database` query helper with `DatabaseError` (40 `Effect.promise` call sites remain).
   - E8: decode `habitat.call` responses with a schema.
   - E9: retries and timeouts on idempotent reads.
6. **`pkg/sap` onto `com.atproto.space.*` (§4.4, §9).**
   - Then remove the `network.habitat.space.*` aliases and the `IsComAtprotoRequest` output forks in pearserver.
   - Fold `remotesync` and sap's syncer into one protocol package (§4.4).

Afterwards, or decision-dependent:
- **Deleting the legacy opensocial model (§2, step 6).** Blocked only by `frontend/` and `brain`, once item 1 is done.
- **`spacepolicy` owns all policy types (§3.3).** Five kinds now, since relationspace stays.
- **Storage schema (§4.3 oplog and event tables).** This also fixes per-write revs. Best done after item 1 and §2, with a data migration.

## 1. Correctness issues to fix first

These are behaviours that look wrong today, independent of any refactor. Each needs a failing test before the fix, since none was confirmed by running the code.

| # | Issue | Evidence | Status |
|---|---|---|---|
| C1 | `com.atproto.space.deleteRecord` skips the group write rules. `guardAtgrpWrites` is called from `applyWrites` and `putRecord` only. A group session can delete a role or membership record with no scope check, no check of the authorizer's live roles, no last-admin check and no role-in-use check. | `internal/pearserver/space_delete_record.go:17-70`; guard call sites at `space_apply_writes.go:86`, `space_put_record.go:172` | verified at handler level |
| C2 | Group-session `createSpace` and `deleteSpace` do not check the `manage` scope or the authorizer's live roles. `cred.Authorizer` is read in only two places. The spec requires the check on every write. | `space_create_space.go:38-78`, `space_delete_space.go:30-60`; `Authorizer` used at `atgrp_guard.go:53`, `space_policy.go:175` | verified that `Authorizer` has only those two readers |
| C3 | Ejecting a member of a migrated group does not revoke access. The legacy handler deletes only the legacy membership; migrated spaces read the atgrp membership. The same divergence applies to `assignRoles`, `putRole`, `deleteRole`, `updatePermissions`. | `opensocial_eject_member.go:66`; migration is additive per `internal/atgrp/legacy.go:22-26` | verified the handler and the migration's stated scope; not the end-to-end effect |
| C4 | New orgs are still created in the legacy model after the migration has run: `createOrg`, `emaildomain.createOrg`, and email sign-in provisioning. | `opensocial_create_org.go:40`, `emaildomain_create_org.go:50`, `internal/login/router.go:91` | `emaildomain` verified |
| C5 | Deleting a repo's last record deletes the repo row, so the writer vanishes from `listWriters` and `getLatestCommit` answers `RepoNotFound`. The proposal says a cleared repo stays in the writer set with the empty-hash commit. | `internal/spaces/store.go:1782-1794`, `2061-2073` | verified |
| C6 | `listRepoOps` returns the commit only on the last page. The proposal says every response carries it. Each write in a batch also gets its own `rev`; the proposal says an atomic batch shares one. | `store.go:1663-1665`, `store.go:369`, `1962` | verified |
| C7 | `createRecord`'s existence check is not atomic with the write (the comment says so). `PutMembers` loops without a transaction. Email-domain org creation can leave an orphan org. | `space_put_record.go:88-98`, `memberspace_members.go:54-64`, `emaildomain_create_org.go:50-66` | first verified |
| C8 | `remotesync` rebuilds a repo by replaying `listRepoOps` from the start and folds using `op.Prev`. Against a compacted oplog (pear's own keeps only the latest op per record) this gives a wrong hash. The proposal's recovery path is `getRepo`. | `internal/remotesync/remotesync.go:264-271`, `370-372` | reported |
| C9 | A local write to a repo that has a `Remote` row starts from a zero hash and overwrites the row. | `store.go:824-830`, `843-849` | reported |
| C10 | App: `getOrgMcpUrl` builds `/mcp/<member DID>`. pear serves `/mcp/<org DID or handle>`. | `typescript/apps/app/src/server/fns/mcp.ts:69-71`; `internal/mcpserver/mcpserver.go:34` | verified |
| C11 | App: catch-alls turn an expired session or a pear 5xx into "no access" or empty data, instead of a sign-out or an error. | `docs/docs.server.ts:79-88, 100-109`; `groups.ts:117-119, 133`; `fns/groups.ts:157, 197` | first verified |
| C12 | App: `putMyGroupProfile` writes a legacy `memberProfile` regardless of group kind, and the atgrp profile reader never reads it. | `fns/groups.ts:535-552`, `settings.tsx:63` | reported |
| C13 | `memberspace.listMembers` authorizes with `ActionRead`, so any reader can list members. 0016 makes the list visible only to the authority unless published. | `memberspace_list_members.go:27` | reported, reviewer unsure |

C1 and C2 share a root cause and a fix (section 3.2). C3 and C4 need an interim shim if section 2 cannot land quickly: have the legacy handlers also write the atgrp side, and point the three creation paths at `atgrp.Provisioner`.

## 2. Finish the migration, delete generation 1

This is the highest-payoff change in the review and mostly deletion.

### What is still holding the legacy model in place

- **Routes.** 14 `community.opensocial.*`, 2 `network.habitat.opensocial.*`, 9 `network.habitat.relationship.*`, and 14 `network.habitat.space.*` aliases of spec methods (`internal/pearserver/routes.go:8-50, 83-97`).
- **Go callers of `internal/opensocial`.** The opensocial handlers; `llm_helpers.go`, `mcp_*_server.go`, `search_config.go` (membership checks); `oauthserver/oauth_server.go:723, 732, 1116`; `login/router.go:91, 193`; `perms/store.go:442, 457`; `search/indexer.go`; `searchconfig/store.go`.
- **Clients.** `typescript/apps/app` (13 legacy methods across `fns/manage.ts`, `fns/groups.ts`, `groupSpaces.ts`, `docs/*`), `frontend/`, chalk, and `pkg/sap` (still calls `network.habitat.space.getRepo` at `pkg/sap/syncer/recover.go:78`).
- **Habitat features with no atgrp home yet.** Member profiles, image upload, app-access records, the search indexer's membership source, and docs sharing (entirely `network.habitat.relationship`).

### Plan

1. **Stop new legacy data** (C4): `createOrg`, `emaildomain.createOrg` and email sign-in go through `atgrp.Provisioner`. Add `Groups.Admit(ctx, group, member)` under `WithGroupTx` to replace `opensocial.ProvisionMember`, which also closes its documented first-admin race (`opensocial/provision.go:29-31`).
2. **Move the non-handler Go callers** (llm, mcp, search, oauth, login, perms) onto one consumer-defined membership interface implemented by atgrp.
3. **Port the Habitat-only features.** The one that needs a design decision is docs sharing: either a per-doc memberspace, or an atgrp-policy space per doc. See open decisions.
4. **Move clients** to `com.atproto.space.*` writes plus `org.atgrp.requestJoin` / `leaveGroup`. In the app this is the removal of the `groupKind` fork (section 5.1).
5. **Gate on metrics.** Count requests per NSID; remove a route when it reaches zero.
6. **Run the migrator once more, then delete**: `internal/opensocial`, the opensocial and relationship handlers, `lexicons/community/opensocial`, `invite_rows`, `spacepolicy/relationspace`, `HostedAuthorities`, `perms.OpenSocialStore` / `WithGroups`, the `organization` type in the FGA model, the memberspace manager's FGA dual-write and `BackfillMembers`, the `p.groups == nil` branches, `specAuth`, the `IsComAtprotoRequest` output forks, and finally `atgrp/legacy.go`.

After step 6, ask whether `internal/perms` and `internal/fgastore` (1,350 lines, an embedded OpenFGA) still have a job. For groups they already carry almost nothing: membership is injected as contextual tuples on each check (`perms/store.go:441-468`).

### Spec gaps to close while here

Things `org.atgrp` specifies that pear does not do, as far as the review found:

- Ejection and admission by a group session. Membership create and delete are refused (`atgrp/writes.go:401-406`) and stripped from tokens (`permissions.go:425-431`); the app refuses `removeMember` for atgrp groups (`fns/manage.ts:375-381`). group-host maps membership create / update / delete to admit / assign / eject.
- Join policy. `CreateGroup` accepts `open` and `approval`, but `Join` is invite-only regardless (`group.go:85-89`, `join.go:28-30`).
- Join requests, moderation and labels are absent and not advertised as unsupported.
- A host-side list of sent invites. The app reconstructs pending invites from `listSpaces` minus current members (`fns/manage.ts:125-179`), which depends on pear's `listSpaces` semantics.

## 3. pear: handler and policy layer

### 3.1 A typed XRPC adapter and one error table

The 83 handler files repeat decode, parse, authenticate, authorize, call, map errors by hand: 72 body decodes, 76 `validator.Request(` calls, 102 `httpx.Parse*Input` calls, 459 `httpx.Write*` calls, and 31 copies of `errors.Is(err, spaces.ErrSpaceNotFound)`. Helpers return `(result, handled, ok bool)` and write the response as a side effect.

The inconsistencies this produces:

- The same condition is `InvalidRequest` in one handler and `PolicyMismatch` in another (`space_policy.go:145-148`, `memberspace_members.go:133-138`).
- `SpaceNotFound` is 400; `RepoNotFound` and `RecordNotFound` are 404.
- Legacy denials are 401 `Unauthorized`; atgrp denials are 403 `NotAuthorized`.
- `WriteServerError` returns `err.Error()` to clients (`httpx/utils.go:74-81`).
- Only six routes pin an HTTP method, so procedures answer GET.

Both references use the shape proposed here: group-host handlers return `Result<_, XrpcError>`; the TS PDS uses `server.add(lexicon, {auth, handler})`.

```go
package xrpc

type Error struct{ Status int; Name, Message string; cause error }

func Query[P, O any](auth Auth, h func(context.Context, *authn.Credential, P) (O, error)) http.Handler
func Procedure[I, O any](auth Auth, h func(context.Context, *authn.Credential, I) (O, error)) http.Handler

// ErrorFor is the only place a domain error becomes an HTTP status.
func ErrorFor(err error) *Error
```

`RemoveWriter` today is 30 lines (`space_writers.go:65-94`). With the adapter:

```go
// routes: r.Procedure("com.atproto.space.removeWriter", oauth, s.removeWriter)
func (s *spaceAPI) removeWriter(ctx context.Context, cred *authn.Credential, in removeWriterInput) (xrpc.Empty, error) {
	if err := s.spaces.Authorize(ctx, cred, in.Space, spacepolicy.ActionManage); err != nil {
		return xrpc.Empty{}, err
	}
	return xrpc.Empty{}, s.spaces.RemoveWriter(ctx, in.Space, in.Repo)
}
```

Supporting changes:

- **Authentication stops writing responses.** `Validator.Validate(w, r)` authenticates, authorizes and writes the error (`authn/validator.go:156-202`), and `authn` imports `spacepolicy`, `spaces` and `httpx`. Replace with `Authenticate(r) (*Credential, error)`; authorization becomes an explicit call returning typed errors. The variadic `scopes` parameter has no callers and can go.
- **Accepted auth methods are declared at route registration**, not derived from the URL prefix (`space_auth.go:16-24`).
- **Split `PearServer`** (32 fields, about 90 exported methods) into `spaceAPI`, `groupAPI`, `mcpAPI`, `llmAPI`, `searchAPI`, each taking three to six dependencies and exposing `Register(*xrpc.Router)`.
- **Delete `pearapp`**, a 42-field bag whose constructor takes 41 positional arguments and copies them (`cmd/pear/components.go:452-494`).

Estimated effect: the handler files shrink by 40 to 50 percent. Build the adapter first, then migrate one API group at a time; the existing HTTP tests stay valid.

### 3.2 One write seam, so policy cannot be skipped

C1 and C2 exist because the group rules are opt-in per handler. Route every record write and every space lifecycle call through one domain service, and let that service dispatch on policy type.

```go
// internal/spaces (or a new spacehost package)
type Session struct {
	Subject, Authorizer syntax.DID
	Scopes              []scope.Scope
}

type Writer interface {
	ApplyWrites(ctx context.Context, by Session, space SpaceRef, repo syntax.DID, w []Write) ([]WriteResult, error)
}
```

`putRecord`, `createRecord`, `deleteRecord` and `applyWrites` all become one call into this. `createSpace`, `deleteSpace` and `updateSpace` take the same `Session`. The handler-level logic that belongs in this service moves with it: credential minting (`space_get_space_credential.go:60-161`, about 100 lines), space-meta import and export (`space_migration.go:160-335`), and `PutMembers`.

### 3.3 Make the policy abstraction own the group policy too

`spacepolicy` promises that "a new policy plugs in without changing any caller" (`policy.go:4-6`). The group policy needed six handler branches, because `atgrp.Policy` embeds `NoHooks` and the real logic lives in `internal/atgrp`, called directly from handlers. Group spaces are created with a throwaway memberspace policy and then overwritten (`atgrp/spaces.go:45-50`).

There are also two representations of a policy: the flat union struct `spaces.Policy` with a custom marshaller (`internal/spaces/policy.go:48-90`), and the per-type `spacepolicy.Config`. Validation and error sentinels are duplicated between them and translated in `lifecycle.go:170-185`.

Proposal: keep per-`$type` policies, which is the proposal's own concept, but make it one closed abstraction that owns the lifecycle.

```go
package spacepolicy

type Policy interface { // parsed, typed, immutable
	Type() syntax.NSID
	json.Marshaler
	isPolicy()
}

type Kind interface { // one per $type
	Parse(json.RawMessage) (Policy, error)
	Check(ctx context.Context, s SpaceRef, p Policy, req Request) (Decision, error)
	Readers(ctx context.Context, s SpaceRef, p Policy) (Audience, error)
	OnSet(ctx context.Context, tx Tx, s SpaceRef, old, new Policy) error
	OnDelete(ctx context.Context, tx Tx, s SpaceRef) error
	CanTransition(from, to syntax.NSID) error
}
```

- `spaces` stores policy as `json.RawMessage` only. `spaces.Policy`, `spaces.ParsePolicy` and `setGroupSpacePolicy` are deleted, and the storage layer stops knowing about atgrp (`store.go:1499`, `policy.go:249-297`).
- atgrp's index sync and writer reconciliation move into its `OnSet` / `OnDelete`.
- `Hooks` stops taking `*gorm.DB` (`lifecycle.go:20-28`).
- `spacepolicy/policies` (assembly glue) folds into the composition root.

After section 2, four kinds remain: personalspace, memberspace, managedspace (the three 0016 baselines) and atgrp.

### 3.4 Wiring

No import cycles, but several things are bound late or built twice:

- `login.Router` is a struct literal mutated field by field; `OpensocialStore` is assigned twice (`components.go:187-196, 210, 276, 280`).
- `atgrp.NewProvisioner` is built in `components.go:309` and again in `server.go:132`; `memberspace.NewPublisher` in `policies.go:83` and `components.go:357`.
- `NewTestHive` and `NewTestDirectory` wrap the production hive and directory in the production path, switching behaviour on a `.test` DID rather than a flag (`components.go:148-162`).
- `CheckUserHasSpaceRole` is declared as an interface three times.

Build each component once, pass required dependencies through constructors, and gate the test wrappers behind explicit config.

## 4. pear: spaces storage and sync

### 4.1 Split the store along the proposal's line

`spaces.Store` is one interface with 38 methods over 9 GORM models (`store.go:171-476`, verified at 37 to 38). It is the repo host, the space host, a syncer's copy of remote repos, the `notifyRepoUpdate` outbox, the subscribe event log, and the STAR codec. It contains an unexported method (`store.go:205`, verified), so no other package can implement it, and about 20 packages take the whole thing.

The proposal separates two roles: a repo host writes, then notifies; the space host records the writer. pear stores both in one `spaceRepo` table, with a `Remote` flag and a `Hash` column that holds 2048 bytes for local rows and 32 for remote ones. That flag is what threads `remote bool` through `applyWrites`, `HostedElsewhere`, `RegisterRemoteWrite`, `ErrSpaceHostedHere` and the handler forks. Both references use one write path and a separate writer table.

```go
// repo host
type Repos struct{ /* concrete, exported */ }
func (r *Repos) ApplyWrites(ctx context.Context, space SpaceRef, repo syntax.DID, ws []Write) (Commit, []WriteResult, error)
func (r *Repos) Head(ctx context.Context, space SpaceRef, repo syntax.DID) (Commit, error)

// space host
type Authority struct{ /* concrete, exported */ }
func (a *Authority) RecordWriter(ctx context.Context, space SpaceRef, repo syntax.DID, rev syntax.TID, digest []byte) (Seq, error)
func (a *Authority) RemoveWriter(ctx context.Context, space SpaceRef, repo syntax.DID) (Seq, error)
func (a *Authority) ListWriters(ctx context.Context, space SpaceRef, since syntax.TID) (syntax.TID, []Writer, error)
```

The `Writer` from 3.2 does `commit := repos.ApplyWrites(...)`, then `authority.RecordWriter` if the space is hosted here, otherwise enqueues to the outbox. A local write and an inbound `notifyRepoUpdate` become the same call. This removes `ApplyRemoteWrites`, `HostedElsewhere`, the `Remote` column and C9.

Export the concrete types and delete the `Store` interface. Each consumer declares the two to four methods it needs, as `remotesync`, `repoupdate` and `spacestream` already do.

### 4.2 One write implementation

`PutRecord` (`store.go:1157-1265`), `DeleteRecord` (`1724-1807`) and `applyWrites` (`1919-2098`) each re-implement lock, load hash, fold, blob refs, space rev, save, notify. Because `Write` has no put action, handlers read then choose create or update (C7). `ClearRepo` and `ImportRepo` list then apply in separate transactions.

Add `WritePut`, resolved inside the transaction as group-host does. `PutRecord` and `DeleteRecord` become wrappers. `Clear` and `Import` become transactional. Roughly 350 lines removed, and C7 goes with it.

### 4.3 A real oplog table, and one event table

`spaceRecord` doubles as the oplog through a unique `Rev`, `PrevCid` and soft delete. That design is what forces C5 and C6, the N-deletes-for-a-clear behaviour, and the unpaginated `listRecords`. Adopt the reference schema: `space_record` for current state, `space_record_oplog(space, repo, rev, idx, collection, rkey, cid, prev)`, and a `space_repo` row that persists when empty.

Separately, the subscribe event log is spread across three tables. `sequenceBatch` repeats one block three times (`events.go:181-239`), `ListEvents` runs three queries and merge-sorts (`271-345`), and `spaceRemoteRecord` is a shadow of `spaceRecord` that stores CBOR where the other stores JSON. One append-only `space_events` table, written in the same transaction, plus one records table with a `hosted` discriminator storing CBOR, takes `events.go` from 431 lines to about 150. Keep the pending-seq sequencer design; it is good.

Also register `com.atproto.space.listBlobs` (lexicon present, no route) and add a limit and cursor to `listRecords` (done: `listRecords` now pages by `(collection, rkey)`, honours `limit`/`cursor`, and `reverse` on the habitat route).

### 4.4 One protocol package, one syncer

`internal/remotesync` (519 lines) and `pkg/sap/syncer` (about 2,100 lines) both implement `listRepoOps` with KEM, MAC and LtHash verification. STAR repo reading exists twice. sap recovers through `getRepo`; `remotesync` does not (C8).

Extract a protocol package with no database, mirroring the TS `packages/space`: today's `spacecommit`, `httpsig`, the space credential, the STAR repo and meta codecs, and a `RepoClient` with `ListRepoOps`, `GetRepo`, `GetLatestCommit`. Both syncers use it; `remotesync` shrinks to queue and store glue.

### 4.5 Types and vocabulary

- `SpaceURI` parses three formats; its doc names one canonical form and the constructor emits another; `Canonical()` and `AtSpace()` are equivalent and both called throughout (`syntax/space.go:29-148`). Use indigo's `syntax.SpaceRef` as the only in-memory type, parsed once at the edge.
- `SpaceRefModel` and `InSpace` put GORM in the syntax package (`syntax/space.go:291-322`). Move them into `spaces`.
- Columns say `owner` where the proposal says `authority`.
- `habitat_uri.go` (172 lines) has no users outside its own file.
- `Record.Rev`, `Prev`, `since`, `rkey` and `Commit.Rev` are raw strings, against the repo's typedef convention. `Record` doubles as an oplog op; introduce `Op{Rev, Idx, Path, Cid, Prev}`.
- `cid.MustParse` on database data in five places (`store.go:1309, 1365, 1423, 1482, 1659`).
- Two hand-rolled outboxes with lease, attempts and backoff (`spaces/repo_update.go`, `notify/store.go:188-199`).

## 5. pear: groups

### 5.1 Break up `atgrp.Store`

29 exported methods on one struct across nine files: record CRUD, locking, the RBAC model, authorization, space lifecycle, join, OAuth scope narrowing, and Habitat RPC checks. Callers must sequence `AuthorizeGroupRecordWrites`, apply, `ValidateGroupWriteResult`, reconcile, guided by comments such as "Call within WithGroupTx". Eleven of the exported methods have no caller outside the package.

group-host's `rbac.rs` describes itself as "pure functions over those records", and its write check is a map lookup. Target layout:

```
internal/atgrp/
  rbac/        pure, no I/O: RoleID, Role, Membership, Policy, Access,
               CanAssign, CheckRoleWrite(before, after, actor), CheckPolicyChange
  records.go   typed reads: GetMembership, ListMemberships, GetRole, ListRoles
  service.go   Groups: Create, Join, Leave, Admit, ApplyWrites(Session, …),
               CreateSpace / UpdatePolicy / DeleteSpace(Session, …)
  oauth.go     NarrowScopes, IsGroup, About
  habitat.go   Habitat extensions: rpc permissions for MCP, LLM, search
```

The anti-escalation logic in `writes.go` and `policy.go` is correct and well tested. Move it; do not rewrite it. group-host applies a batch one write at a time under a lock, checking each against the records as earlier writes left them, which would replace pear's plan, apply, post-validate sequence and its `createdRoles` bookkeeping (`writes.go:63-66, 197-218`).

`hasRecoveryMember` lists every membership and loads roles per member, and runs before and after every role or membership write (`store.go:434-464`). Cache roles per transaction.

### 5.2 One scope package

> Done: `internal/scope` (see "Status").

There are three scope parsers and four permission vocabularies:

- `internal/atgrp/permissions.go` (477 lines) flattens space, rpc and include scopes into one struct of six untyped strings with fields named `primary` and `secondary`.
- `internal/spacescope` (201 lines) has its own `Parse` and `Subsumes`.
- `internal/oauthserver/permission.go` parses `org:<nsid>?action=`; `ResourceOrg` has no user outside that file.
- The legacy `Action` enum and the OpenFGA relations.

`ParsePermissions` drops invalid scopes silently (`permissions.go:93-102`), and host capability is hard-coded inside the parser (`408-431`).

```go
package scope

type Scope interface{ isScope() }

type Space struct {
	Type, Authority, Skey Selector
	Collections           []syntax.NSID
	Actions, Manage       ActionSet
}
type RPC struct{ Method, Aud Selector }

func Parse(string) (Scope, error)
func Covers(granted, wanted Scope) bool
func Intersect(a, b []Scope) []Scope
```

Scope semantics are security-sensitive: port the tests first.

### 5.3 Typed domain values

Roles are `[]string` and actions are `string` throughout, while `spacepolicy/atgrp.RoleID` exists and is converted in a loop. Records are decoded by a JSON round-trip of `map[string]any` (`store.go:396-408`) or by hand-walking a map (`invite.go:54-75`), although generated lexicon types exist. Use `type RoleID string` with a parser, a typed `Action`, and the generated record types.

Pick "group" as the Go vocabulary and leave "org" to the UI.

## 6. App: domain structure

### 6.1 Remove the `groupKind` fork

Every group is `atgrp` or `legacy`, decided per call by a network read of the about record. `groupKind(` appears at 20+ call sites (verified: 22 in six files), and every function in `fns/manage.ts` is "if atgrp, else `community.opensocial.*`". Legacy shapes leak into atgrp code: `atgrpActions` maps atgrp capabilities onto legacy action strings "the pages already check" (`groups.ts:531-549`), and `listAtgrpRoster` reshapes memberships to look like legacy records.

Once section 2 lands this is deletion: `readPermissions`, `assignableWith`, `makeAssignable`, `updatePermissions`, `legacyProfiles`, `listLegacyInvites`, `lib/roles.tsx`, 13 entries of `RPC_METHODS`, and half of `roles.tsx`. If the migration cannot come first, introduce a `GroupHost` interface with two implementations resolved once per request, so the fork lives in one file.

### 6.2 One group snapshot per request

The members page is N+1 and fetches the roster four to five times:

- `withSpaceReader` builds a new `ManagedRuntime`, five layers and an OAuth client on every read (verified, `spaceReads.ts:76-109`). The credential cache lives in that runtime, so each of the N per-member confirmation reads mints its own delegation token and credential for the same space.
- The roster is fetched independently by `getGroupMemberCount`, `listGroupMembers`, `listAtgrpInvites`, `getRolesAndPermissions` and `assignAtgrpRoles`.
- `getRolesAndPermissions` loads every member's profile only to count members per role (`fns/manage.ts:441-449`).
- Saving roles loops sequential `putRole` server fns from the browser, each re-listing roles, and the set is not atomic (`roles.tsx:163-175`).

group-host's `read-a-group` example reads the members space once and derives everything from it. Do the same: one `GroupSnapshot` loader per request (roles, memberships, confirmations), with roster, counts and access derived from it; profiles as a separate cached query; role saves as one `applyWrites`.

### 6.3 A typed pear client

- The generated `org.atgrp.*` schemas are never imported by the app. `typescript/internal/src/atgrp` hand-writes NSID constants and parsers instead.
- Typed schemas exist for the `com.atproto.space.*` writes, but most call sites use the untyped `call("…")` form.
- 40 `as …String` casts; record URIs built by interpolation and parsed with `uri.split("/").pop()`.
- Errors matched on message text: `e.detail?.includes("last administrator")` (`fns/groups.ts:588`).
- `typescript/internal/src/atgrp/permissions.ts` (300 lines) is a hand port of `permissions.go`, and `declarations.ts` (200 lines) is copied from the lexicons.

Add `server/pear/spaceRepo.ts` with typed `get` / `list` / `put` / `create` / `delete` over a generated schema, branded `Did` and `SpaceRef` decoded at the server-fn validator, and generate `declarations.ts` from `lexicons/org/atgrp/auth*.json`.

Worth a spike: `@atproto/lex-space` (`SpaceClient`, `SpaceReader`) is what both group-host examples use, at the same alpha tag the app already pins for `@atproto/oauth-client`. It may replace `spaceReads.ts` and the 678-line `typescript/internal/src/spaceSync/SpaceClient.ts`. Not verified; it is not in the local checkout.

### 6.4 Mirrors

Four D1 mirrors are fed by one `OrgStream` Durable Object per org over the Habitat-private `network.habitat.space.subscribe`.

| Mirror | Size | Verdict |
|---|---|---|
| docs | `docs/sink.ts` 470 + `db/docs.ts` 410 | Keep. "Shared with me" is a join across spaces. |
| apps | `apps/sink.ts` 108 | Keep. The runner needs a lookup with no session. |
| files | `files/sink.ts` 90 | Exists because each upload gets its own space (`api.upload.ts:50`). One drop space per group would make the list a single `listRecords`. A data-model change. |
| memberships | `members/sink.ts` 89 + `db/memberships.ts` 88 + `effect/member.ts:46-165` | Used only as an authorization cache. `requireOrg` has three states, each falling back to a full refresh. A short per-(member, org) cache of "membership record exists" would replace the sink and remove the stream dependency from every request. |

The mirrors use three consistency strategies: files and apps await the stream, docs dual-write optimistically, and `removeMember` uses `awaitIndexed` directly. Pick await-indexed. A generic `recordMirror({ schema, table, toRow })` reduces the files and apps sinks to about 15 lines each. `LENIENT` and `CRDT_COLLECTION` are each defined three times.

### 6.5 Layering

- `requireOrg(` is hand-repeated about 50 times (verified); `createMiddleware` is not used anywhere; `OrgInput` is redeclared in five files.
- `fns/manage.ts` and `fns/groups.ts` hold domain functions inline; `groups.ts` mixes naming, profile HTTP, a pure algorithm, D1 access and view types.
- Lazy `await import` is used to break import cycles (`effect/member.ts:103, 147`, verified).

Target layout:

```
server/
  context/   orgFn.ts (middleware), session.ts
  pear/      client.ts (Habitat), spaceRepo.ts, errors.ts
  groups/    host.ts, atgrp.ts, snapshot.ts, profiles.ts, views.ts
  mirror/    orgStream.ts, recordMirror.ts, domains/{docs,files,apps}.ts
  docs/ files/ apps/ mcp/    domain services, no createServerFn
  fns/       thin: validate → context → one domain call
```

`assignRoles` is about 70 lines today (`fns/manage.ts:292-362`). In the target:

```ts
export const assignRoles = orgFn("members.assignRoles", AssignInput,
  ({ group }, { member, roles }) => group.setMemberRoles(member, roles));
```

### 6.6 Interoperability

Atgrp group management in the app is coded against the spec. What stops it running against another group host: the proxy service id is hard-coded as `#habitat` where the reference client discovers `<host did>#atgrp`; all mirrors depend on the private subscribe stream; docs access is `network.habitat.relationship`; and one `APP_HABITAT_URL` is the host for everything. Whether this matters is a product decision (see open decisions).

### 6.7 Dead code

`startLogin`, `EmailDomainNotFoundError` and `isDidNotFound` in `habitatClient.ts:6-61` (test-only duplicates of `fns/auth.ts`); `listOrgFileSpaces`; `upsertMembership`; `runBackground` (`run.ts:175`, verified no callers); the stub `OrgStream.alarm()`; `memberships.roles` (written, never read); `AppLayer` (used by one test).

## 7. App: Effect usage

**Verdict.** The request layer is idiomatic Effect v4: `Context.Service` classes with static layers, one `ManagedRuntime` per isolate, `Schema.TaggedError`, `Effect.fn`, `catchTag`, bounded `forEach`, spans and structured logs. Adoption stops one layer down. Of 46 server, db and route files, about 23 are Effect-native, 5 are an Effect shell over Promise bodies, and about 15 are pure Promise. The seams are bridged with `Effect.runPromise` inside effects, which drops the tracer, logger, span parent and interruption.

Ranked by payoff:

| # | Finding | Recommendation |
|---|---|---|
| E1 | Space reads go Effect → Promise facade → Effect. `withSpaceReader` builds a runtime per call and re-enters with a bare `Effect.runPromise`; errors are recovered by duck-typing `_tag` through cause chains (`spaceReads.ts:30-109`). | `internal/spaceSync` already exports Effect services (`SpaceClient`, `Credentials`, `Identity`, `DelegationSource`). Compose them once per (request, did), with `DelegationSource` implemented by `Habitat`. `LayerMap` keyed by did fits (`external/effect/packages/effect/src/LayerMap.ts`). Deletes `withSpaceReader` and `toSpaceReadError`, and fixes the N+1 credential minting in 6.2. |
| E2 | Two Habitat clients. `promiseClient` turns each service method back into a Promise; `attempt()` re-wraps and re-classifies what it threw (`services.ts:308-321, 456-465`, verified). 27 call sites. About 700 lines of `docs.server.ts` and `comments.server.ts` are try/catch Promise code. | Port the helpers to `Effect.fn` over `Habitat` and recover by tag. Keep one Promise adapter for the Durable Objects only, run through a DO-level `ManagedRuntime`. |
| E3 | Catch-alls swallow `SessionExpired` (C11). | Narrow to `Effect.catchTag("HabitatError", …)`. Add a `PayloadTooLarge` error in place of a `HabitatError` with a fabricated 413. |
| E4 | Request-scoped DI is hand-rolled (`withRequestServices` with manual `Exclude` typing, `services.ts:432-442`) and bypassed: `createOAuthClient(env)` and `makeHabitat(env, member)` are called directly in eight places, which is why tests need `vi.mock`. | One `RequestLayer = Layer.mergeAll(Habitat.layer, OAuth.layer)` provided per run. Add `identityResolver` and `forManager(member)` to the services. An `OrgStreams` service removes the lazy-import cycle. |
| E5 | About 30 `Effect.promise(() => query(db))` call sites; D1 failures become untraced defects. | Keep drizzle. There is no drizzle integration in Effect v4, and `@effect/sql-d1` is marked unstable with no transactions. Add one `query(name, f)` helper over `Database` with `tryPromise`, a span and a `DatabaseError`. |
| E7 | `run.ts` passes no `AbortSignal`, logs an interrupt as an unexpected failure, and repeats the error-tag switch in `runEffect` and `runHandler`. | Pass `{ signal }` to `runPromiseExit`; check `Cause.hasInterruptsOnly`; one `AppError → {status, message, redirect?}` table. |
| E8 | Schema covers server-fn inputs (about 50 validators) but not outputs: `habitat.call<T>` casts JSON to `T`; OAuth state is `JSON.parse(…) as`; record values are probed with `typeof` at 17 sites. | `call` takes a schema and decodes with `Schema.decodeUnknownEffect`; `Schema.fromJsonString` for OAuth state. Keep `@atproto/lex` `$safeParse` for lexicon records. |
| E9 | No retry or timeout on Habitat calls. `groupKind` is a remote read repeated within a request. | `Effect.retry` with a `Schedule` on idempotent GETs for status 0 and 5xx; `Effect.timeout`; memoise per request with `Cache` or `Effect.cached`. |
| E10 | `OrgStream` uses the Promise `Jetstream` facade wrapped back into Effect, though `@habitat-network/jetstream/effect` exists. | Use the Effect entry point directly. |
| E11 | Tests run Effect through plain vitest with `as never` fakes and string matching on `JSON.stringify(exit)`. | `Layer.mock` and a shared `TestLayer` work today once E4 lands. `@effect/vitest` in the checkout wants vitest 5; the app is on 4 under the Workers pool. Check before adopting. |

Not recommended: replacing the lex-typed XRPC transport with Effect's `HttpClient` wholesale, porting `docRoom.ts` (hibernation and alarms; low payoff), or `RequestResolver` batching (the one batch endpoint is already chunked).

Style, low priority: functions that only return `Effect.gen` should be `Effect.fn` (`services.ts:182-292`); `services.ts` (465 lines) mixes tags, the Habitat implementation, error classification, layers and Promise adapters and should split.

## 8. Order of work

> Superseded: see "Status" at the top for what is done and the current ranked next steps. The table below is the original plan.

Phases are ordered so each one makes the next smaller. Sizes are rough.

| Phase | What | Size | Unblocks |
|---|---|---|---|
| 0 | Correctness fixes C1, C2, C5, C6, C10, C11, each with a regression test. Interim dual-write for C3 and C4. Dead code in 6.7. Move the `external/atproto` pin. | days | — |
| 1 | `xrpc` adapter and error table (3.1). Pure `Authenticate`. Migrate the space handlers first. | 1 week | 2, 3 |
| 2 | Single write seam with `Session` (3.2). `WritePut` and one write implementation (4.2). | 1 week | closes C1, C2, C7 structurally |
| 3 | App: `orgFn` middleware, `GroupSnapshot`, typed `spaceRepo` (6.2, 6.3, 6.5). Effect E1, E3, E4. | 1 to 2 weeks | 4 |
| 4 | Finish the migration and delete generation 1 (section 2), including the app's `groupKind` fork (6.1). | 2 to 3 weeks, mostly client migration | 5, 6 |
| 5 | `spacepolicy` owns all policy types; `spaces` stores raw policy (3.3). `atgrp` split into `rbac` / `records` / `service`; one `scope` package (5.1, 5.2). | 2 weeks | — |
| 6 | Split `spaces.Store` into `Repos` / `Authority` / `EventLog`; oplog and event tables (4.1, 4.3). Protocol package and one syncer (4.4). | 2 to 3 weeks, with data migrations | — |
| 7 | App: Effect E2, E5 to E11; generic `recordMirror` and one consistency strategy (6.4). | 1 to 2 weeks | — |

Phases 3 and 7 are independent of the Go work and can run in parallel with it. Phase 6 carries the most risk because it changes tables; it is last so that it happens after the legacy columns and branches are gone.

## 9. Keep

Things that are right and should survive the changes above.

- **Spaces.** `spacecommit` (LtHash, KEM, MAC): small and spec-faithful. `spacescope` value types. `spacestream`'s pull design, small consumer interfaces and README. The pending-seq sequencer. `repoupdate.Sender` with transactional enqueue. `MarshaledRecord`. Space-credential verification. Per-repo advisory locks.
- **Policy.** `spacepolicy.Request` / `Decision` / `Actor`, and the rule that the authority is always admitted. Per-`$type` packages for the three baseline policies. `Lifecycle` running hooks in one transaction.
- **Groups.** `Provisioner.CreateGroup` (one transaction, matches the spec). `WithGroupTx` serialisation. Swap-CID invite consumption. The anti-escalation rules. Writer-set reconciliation. The existing consumer-side interfaces (`oauthserver.Groups`, `GroupCreator`).
- **Go generally.** Sentinel errors with `errors.Is`, consistent `%w` wrapping, generated lexicon types, thorough doc comments.
- **App.** One XRPC choke point with typed `HabitatError` / `SessionExpired`. `SessionHost`, one Durable Object per session so refresh rotation never races. Per-flow minimal OAuth scopes. Group writes through per-member group sessions. Idempotent URI-keyed sinks validated with generated `$safeParse`. Shared React Query options. `Context.Service` classes with one per-isolate runtime. The tagged-error union with exhaustive status and message tables.

## 10. Open decisions

These change the shape of the plan and need an owner's call.

1. **Docs sharing after relationspace.** Docs access is entirely `network.habitat.relationship` over OpenFGA. Options: a memberspace per doc; an atgrp-policy space per doc with roles; or keep relationspace as a Habitat extension and keep `perms` / `fgastore` for it alone. The third keeps about 2,000 lines of Go for one feature.
2. **Host view endpoints or pure-spec derivation.** group-host's own console calls host-private view endpoints (`org.atgrp.internal.getGroup` returning viewer actions and member count, paged `listMembers`, `listInvites`). Adding pear equivalents would delete the app's client-side permission port and the invite reconstruction, at the cost of the app depending on Habitat-private endpoints. Deriving from space records keeps the app portable but keeps that logic in TypeScript.
3. **Should the app run against other group hosts?** If yes, 6.6 becomes work: service discovery, a spec'd sync path instead of the private stream, and per-group hosts. If no, say so and stop paying for partial portability.
4. **Which atgrp features does Habitat intend to support?** Join requests, approval and open join policies, moderation, labels. Either implement them or advertise them as unsupported; today `CreateGroup` accepts join policies `Join` ignores.
5. **Files data model.** One space per upload, or one drop space per group. The second removes a mirror.
