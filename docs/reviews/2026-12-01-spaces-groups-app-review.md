# Spaces, groups and app: review, current state and remaining work

First written 2026-12-01 at `92ff351`. Fully refreshed 2026-12-02 from a re-audit of main at `5b39b49`, then reconciled with `9b218a5` (#1702).

Scope: pear's implementation of atproto spaces (proposal 0016) and Atmosphere Groups (`org.atgrp`), and `typescript/apps/app`. It was reviewed against `external/atproto-proposals`, `external/opensocial-proposal`, `external/group-host`, `external/effect` and the bluesky `permissioned-data` branch.

This document lists only what is still open. Finished work has been removed; the last section names the PRs that did it.

## Summary

The original review found the code carrying two generations of the product at once and recommended finishing the migration, giving pear one write path, and pushing Effect one layer further down in the app. Most of that has landed. What is left falls into three groups, in this order of importance:

1. **Authorization is attached to the wrong thing.** A group OAuth session is checked against the member who authorized it only on four code paths, all keyed on the *space's policy* being `org.atgrp.policy`. Everything else a group session does is unchecked. This includes every read and two record-write endpoints. Section 2 lists the consequences; section 3 is the structural fix.
2. **Sync is correct only by falling back.** pear keeps one op per record, so incremental sync breaks whenever a record changes twice between syncs. Both syncers then recover with a full `getRepo`. This is safe since #1647, but not cheap, and wrong for third-party syncers. The fix is the oplog table (section 4).
3. **Simplification that is now unblocked.** Roughly 20,000 lines can be deleted (chalk, drop, the unused half of `spaceSync`, dead methods). pear's authentication and authorization are still fused with response writing and spread over a dozen handler helpers. The app still fetches the group roster five times per page.

### How much to trust this document

Five reviewers each re-read one area of main in full and reported with file and line evidence. Claims marked **(verified)** were re-read by a second pass. Everything else comes from a single read. No tests were run for this refresh, so each correctness item needs a failing test before its fix.

Line numbers are as of `5b39b49`. #1702 landed afterwards and shifted lines in `internal/atgrp`. The group-session findings were re-confirmed against `9b218a5`.

## 1. Decisions in force

- **relationspace stays.** It is Habitat's own policy for richer permissions across apps. `network.habitat.relationship.*`, `spacepolicy/relationspace`, `internal/perms` and `internal/fgastore` are kept. They are reviewed here for quality, not for deletion.
- **`frontend/` and `typescript/apps/brain` are set aside.** They neither drive nor block the plan, but they are the only remaining users of the legacy model (section 5.4).
- **chalk and drop are retired.** Their hostnames redirect to the app (#1661). Their code is still in the repo (section 8).
- **Handlers stay explicit; no typed XRPC adapter (decided 2026-12-02).** Each pear handler keeps its own visible decode, authenticate, authorize, call and respond steps. The earlier proposal to hide those behind a generic `xrpc.Procedure[I, O]` adapter is dropped. The simplification effort goes into making authentication and authorization explicit, separate and well abstracted (3.1, 3.2).

## 2. Correctness and security issues

These are behaviours that look wrong today. Items marked *regression* were introduced by work done from this review.

### 2.1 pear: authorization

| # | Issue | Evidence |
|---|---|---|
| A1 | **A group session is checked only when the space has an atgrp policy and the call is a write (verified).** The validator authorizes a group token as the group's own DID, and the enforcer always admits a space's authority. `cred.Authorizer` is read in four handlers only. A group session can therefore do all of the following unchecked: read every record in every group space, including admin-only ones; create a memberspace or relationspace space under the group DID; delete or re-policy any non-atgrp group space; put and remove members on those; remove writers. | `authn/validator.go:204-215`, `spacepolicy/enforcer.go:93-100`; readers at `atgrp_guard.go:53`, `space_create_space.go:80`, `space_delete_space.go:65`, `space_policy.go:175`; unchecked paths at `space_create_space.go:92`, `space_writers.go:93-103`, `memberspace_members.go:98-130` |
| A2 | **Any member can get a group session (verified).** A member whose roles grant nothing still gets `["atproto"]`, which passes the "grants nothing" refusal. Combined with A1, any member reads everything. | `atgrp/access.go:240-241`, `oauthserver/group_login.go:70` |
| A3 | **`clearRecords` and `importRepo` skip the group write rules (verified).** They authenticate, compare repo to subject, and call the store. A group session can clear the members space or replace it with an archive of arbitrary roles and memberships, with no scope, live-role, last-admin or role-in-use check. Role and membership collections are not in the reserved set. This is the same class as the `deleteRecord` bug fixed in #1648. `importRepo` also lets any account become a writer in any local space without `ActionWrite`. | `pearserver/space_migration.go:36-111`, `syntax/reserved.go:28-35` |
| A4 | **Nobody can be removed from an atgrp group (verified).** Group sessions may only update memberships, and legacy eject is refused on migrated groups. Stripping roles is not a workaround: a membership with no roles still passes `IsMember`, which is all the LLM API and group sign-in need. | `atgrp/writes.go:443-447`, `atgrp/access.go:16-18`, `llm_openai.go:77`, `oauth_server.go:1097` |
| A5 | **Invites written as the group skip the authorizer check.** An inbox is a memberspace, so the guard returns unhandled; remote inboxes bypass it entirely. Any member with a group session can invite. | `atgrp_guard.go:44-46`, `space_remote_write.go:53-54`, `atgrp/invite.go:92-128` |
| A6 | **No narrowing after leaving.** Nothing re-checks the authorizer on reads, so a former member's group session keeps reading. The spec requires narrowing on every request. Whether token refresh re-validates was not confirmed. | `spec.md:112` |
| A7 | **`getSpace` lets any reader see the policy.** 0016 and the TS reference restrict it to the authority unless the policy is published. | `space_policy.go:111-114` |
| A8 | **No escalation check on a new group space's initial policy,** and role IDs in its grants are not checked to exist. group-host checks the second but not the first. | `atgrp/guard.go:150-167` |
| A9 | **Legacy membership still grants access after `leaveGroup`.** `perms` asks the legacy access record first, then adds a reader tuple for every legacy members space the user ever wrote to. Docs shared with the group and legacy relationspace spaces stay readable. `community.opensocial.createSpace` on a migrated group is open to any member and creates a non-atgrp space under the group DID. | `perms/legacy.go:36-48`, `opensocial/store.go:487-552`, `opensocial_helpers.go:150` |
| A10 | **Two definitions of "member" inside atgrp.** `IsMember` needs only the group's membership record. `MemberSpaces` also needs the member's confirmation. The LLM API, space policy and group sign-in use the first; MCP servers, search and `perms` use the second. An invited member who has not confirmed, or a migrated member on another PDS, can read a space but gets no MCP servers and no search results. | `atgrp/store.go:521-548`, `mcpgateway/store.go:522`, `search/searcher.go:237`, `perms/store.go:444` |
| A11 | **Email sign-in re-admits on every login.** `Admit` recreates a missing membership, so a member who leaves, or is ejected once A4 is fixed, is back at the next sign-in. Needs a product decision. | `login/router.go:149`, `atgrp/store.go:314-329` |
| A12 | **`network.habitat.opensocial.createOrg` still creates legacy-only orgs,** which are now stranded: every pear reader is atgrp-only since #1699, and the migrator ran once. Conversely, new email-domain orgs have no legacy side, so `frontend/` and `brain` cannot see them. | `opensocial_create_org.go:40` |
| A13 | **`deleteRelation` has no owner protection.** It needs only the manager role, while `setUserRelation` forbids a manager changing an owner. A manager can remove an owner. Not confirmed by test. | `relationship_delete_relation.go:32-36`, `relationship_helpers.go:54-61` |
| A14 | **Personal puts are authorized outside the write transaction.** `atgrp.resolvePuts` reads, picks create or update, checks the token against that, and the handler then applies the original `WritePut`. A put can be authorized as an update and land as a create. The group path runs inside `WithGroupTx` and is fine. *Regression risk carried by #1670.* | `atgrp_guard.go:60`, `atgrp/writes.go:160` |

A1, A3, A5 and A6 share a root cause and one fix (3.1). A4 is small and independent: allow membership delete gated on `CanChangeRoles`, as group-host does (`member_writes.rs:351-354`), and revoke the member's space credentials. A2 is a one-line fix: do not count a bare `atproto` as a grant.

### 2.2 pear: storage and sync

| # | Issue | Evidence |
|---|---|---|
| S1 | **Incremental sync only works for records written once since `since` (verified).** A row keeps its latest op, with `prev` set to the version just before it. Both syncers fold out `op.Prev`. If a record is updated twice, or created then changed, between two syncs, the fold removes a CID the syncer never added, and the syncer falls into full recovery. sap starts every new repo at `since=""`, so any repo with update or delete history fails its first pass, after already emitting that page's events. Third-party syncers get a `prev` that is wrong for them and no `RevNotFound`. | `spaces/store.go:1468-1480, 1893, 1924`; `remotesync/remotesync.go:364-366, 384-389`; `pkg/sap/syncer/sync.go:79-86, 147-152`; `engine.go:186-194` |
| S2 | **Each write in a batch still gets its own rev.** 0016 says a batch shares one. The unique index on `spaceRecord.Rev` forces it. | `spaces/store.go:68, 1785` |
| S3 | **Both syncers ignore the `listRepoOps` cursor value** and re-page with `since = last op rev`. The reference cursor is `rev/idx`, because a batch shares a rev. This must be fixed before S2, or a batch split across pages loses its tail. | `remotesync.go:375, 399`; `sap/syncer/sync.go:92, 100` |
| S4 | **`importRepo` cannot target a space hosted elsewhere.** It hard-codes local, so 0016 migration step 3 fails for those repos. put, apply, delete and clear all support remote spaces. | `spaces/repo_import.go:224` |
| S5 | **Soft-delete leftovers.** `DeleteSpace` soft-deletes records and writer rows but hard-deletes heads. After the space is recreated, `ListRepoOps`, `ListRepoHeads` and `ListEvents` still serve the old incarnation. A deleted record's value is never cleared. Both references hard-delete. | `spaces/store.go:1320-1352, 1440, 1524`; `events.go:286` |
| S6 | **`ListSpaces` answers three different questions** and is not paged. It serves the lexicon's `listSpaces`, "this group's spaces" (correct only because the group publishes a policy record in every space) and "spaces this member writes in" (which now skips members whose repo is empty). The lexicon says "written to or is the authority for"; pear omits unwritten authority spaces. A write to a remote-hosted space still inserts a writer row only so `ListSpaces` can find it. | `spaces/store.go:405-451, 1816`; `atgrp/guard.go:48`, `access.go:221`, `spaces.go:165` |
| S7 | **Whether a repo is remote is implicit and one-way.** `notifyRepoUpdate` for a repo with a local head overwrites the writer digest so it disagrees with the head. When a remote writer writes locally, its remote records are orphaned in the event log. No test covers a remote write after a local one. | `space_notify_write.go:67`, `spaces/store.go:869` |
| S8 | **Delete of a missing record is 200 locally and 404 remotely and for group sessions.** The TS reference is idempotent everywhere. *Regression from #1670.* | `spaces/store.go:1558-1572`, `space_remote_write.go:68-69`, `atgrp_guard.go:82-83` |
| S9 | **Old `Remote` rows that also held local records got no head** in the #1690 migration. The rebuild branch is therefore a legacy repair path, and `ListRepoOps` returns those rows with a nil commit. A one-off "create head from live records" migration would let the branch go. Unconfirmed: a rolling deploy with old instances writing between the data copy and the column drop would diverge heads. | `spaces/store.go:589-600`, migration `20261201220100` |

### 2.3 App

| # | Issue | Evidence |
|---|---|---|
| P1 | **A transient failure silently removes members from the roster (verified).** The confirmation read catches everything, including a 5xx, a timeout and `SessionExpired`, and returns "unconfirmed". The roster filters those members out, so the member list, the member count and role counts shrink. Retries are switched off, and `Effect.cached` keeps the failure for the request. *Regression: #1674 preserved the catch-all inside the new snapshot.* | `groupSnapshot.ts:109-127`, `groups.ts:78-82`, `spaceReads.ts:168` |
| P2 | **The "you're the last admin" message is unreachable (verified).** `leaveGroup` matches on `e.detail`, but the typed client's error path never sets `detail`. The last admin sees the raw client error. *Regression from #1679.* | `fns/groups.ts:359-363`, `effect/services.ts:403-415` |
| P3 | **Role editing is gated on the wrong capability (verified).** The roles page checks `community.configure`, which maps to editing the group profile. The real `editRoles` capability is computed but never exposed. A profile-only role holder gets live controls that pear then refuses. | `routes/_member/g.$org/roles.tsx:108`, `groups.ts:246`, `typescript/internal/src/atgrp/index.ts:219` |
| P4 | **`deleteComment` and `deleteReply` skip the membership check (verified).** They validate `org` and never call `requireOrg`. Only the author check gates them. | `fns/docs.ts:555-575` |
| P5 | **Doc server functions check inconsistently.** `revokeDocOrgAccess`, `getDocRole` and `listComments` skip `requireDocInGroup`. `getDocOrgAccess` checks neither the doc's group nor the caller's role, and reads with the group's session. The "only editors" block is written out four times. | `fns/docs.ts:200-208, 281, 332, 375-387, 400, 431-451, 462` |
| P6 | **`SessionExpired` is still swallowed in several places.** | `fns/groups.ts:194-200` (`listMyInvites`), `fns/auth.ts:184, 189, 202`, `docs/comments.server.ts:140, 162`, `routes/api.download.ts:36-43` |
| P7 | **A failed pending-state read finishes a "manage" sign-in with the wrong client.** A D1 or decrypt failure becomes `undefined`. | `fns/auth.ts:135-137` |
| P8 | **The docs indexer claims every space type no other domain claims.** A `userRelation` in any other relationspace space lands in `doc_access`. | `stream/appIndexer.ts:28-35`, `docs/sink.ts:148-151` |
| P9 | **The DocRoom alarm retries permanent failures.** A `SessionExpired` or 4xx from one entry throws, so later entries are not flushed and the alarm is not re-armed. | `docs/rooms/docRoom.ts:471-499` |
| P10 | **An invalid space ref is a 502 in `spaceReads` and a 400 in `blobs`.** As a 502 it is not a refusal, so `readRepoRecordIfReadable` fails where it should return `undefined`. | `spaceReads.ts:280-285`, `blobs.ts:17-24` |
| P11 | **Wasted calls on hot paths.** Every comment runs one `createSpace` and four `setSpaceRelation` calls that `createDoc` already made. `listMyInvites` runs `createSpace` on every Organizations load. `listWriters` follows pear's since-cursor as a page cursor and makes a second, empty call. | `docs/comments.server.ts:136-174, 318`; `fns/groups.ts:225`; `spaceReads.ts:135-142` |

## 3. pear: handlers, authorization and policy

`internal/pearserver` today is 82 files and 7,021 non-test lines, with 75 `validator.Request(` calls and a `PearServer` of 33 fields and 84 exported methods. The handlers are explicit by design and stay that way (section 1). What needs work is what they call for authentication and authorization.

### 3.1 Authentication and authorization: explicit, separate, well abstracted

This is the most urgent refactor. It closes A1, A3, A5 and A6, and it replaces the dropped adapter as the way the handler layer gets simpler. Handlers keep their shape; what changes is what they call.

**What is wrong today.**

- **One call does three jobs.** `p.validator.Request(opts…).Validate(w, r)` authenticates, authorizes against the space policy, and writes the error response (`authn/validator.go:156-202`). `authn` therefore imports `httpx`, `spacepolicy` and `spaces`.
- **The credential is one struct whose empty fields mean "not applicable".** `CredentialInfo` has `Subject`, `Space`, `Audience`, `Scopes` and `Authorizer` (`authn/auth_methods.go:11-37`). A group session is "an OAuth credential where `Authorizer` happens to be set", which is why only four handlers remember to look at it (A1). Authorization is skipped when a credential has neither subject nor space, a fail-open shape.
- **Authorization lives in a dozen handler helpers,** each writing its own response with its own status: `requireMember`, `requireConfigure`, `requireAdmin`, `requireLegacyMember`, `requireSpaceAuthority`, `requireAction`, `requireMemberspace`, `authorizeMemberChange`, `authorizeCanWrite`, `guardAtgrpWrites`, plus the inline `credInfo.Subject != repo` checks. They are called from 34 sites.
- **A denial has four spellings:** 401 `Unauthorized`, 403 `NotAuthorized`, 400 `SpaceNotFound` and 400 `AccountNotAuthorized`.
- **Token scopes of personal sessions are read only by `subscribe`.** Record handlers never consult them.

**The design.** Three small pieces, each called visibly from the handler.

*1. `Authenticate`: who is calling. Pure; it writes no response.*

```go
package authn

// Authenticate verifies the request's credential using one of the accepted
// methods. It returns ErrNoCredential or ErrInvalidCredential and writes nothing.
func (a *Authenticator) Authenticate(r *http.Request, accept ...Method) (Caller, error)
```

*2. `Caller`: what they may do. Each kind of credential is its own type and answers every question itself.*

```go
// Caller is who a request authenticated as, and answers what they may do.
// A nil error means allowed; a refusal wraps ErrDenied with the reason.
type Caller interface {
	ReadSpace(ctx context.Context, space SpaceURI) error
	WriteRepo(ctx context.Context, space SpaceURI, repo syntax.DID) error
	ManageSpace(ctx context.Context, space SpaceURI, op ManageOp) error // create, update, delete, removeWriter, members, getSpace
	HoldRole(ctx context.Context, space SpaceURI, role SpaceRole) error // relationspace
	GroupMember(ctx context.Context, group syntax.DID) error
	GroupMethod(ctx context.Context, group syntax.DID, method syntax.NSID) error
	isCaller()
}

type Account struct {         // a person's own OAuth session
	DID    syntax.DID
	Scopes scope.Set
	// unexported: the policy enforcer, group access and relationship roles it asks
}
type GroupSession struct {    // a group's OAuth session, authorized by a member
	Group      syntax.DID
	Authorizer syntax.DID
	Scopes     scope.Set
}
type Service struct {         // atproto service auth
	DID syntax.DID
}
type SpaceCredential struct { // a space credential: reads one space
	Space     habitat_syntax.SpaceURI
	Audience  string
	ExpiresAt time.Time
}
```

The four types implement `Caller`, one file per type. This was chosen over a separate checker that type-switches on the caller, for three reasons:

- **The compiler enforces completeness.** A new caller type cannot compile until it answers every question, and a new question must be answered for every type. A type switch lets a forgotten case fall through to `default`, which is the shape of bug A1.
- **"What can a group session do?" is one file,** which is the question a security review asks.
- **It follows the repo's rule against type assertions.**

The cost is that a credential value carries an unexported pointer to what it needs to answer, so it is built by the authenticator or a constructor. A zero-value literal denies everything.

The rules each type implements:

- **`Account`:** the space's policy decides, as today, and the token's scopes must cover the action.
- **`GroupSession`:** the authorizer must be a live member, and both the token's scopes and the authorizer's current roles must allow the action. This applies to every method, reads included, whatever the space's policy type. This is the fix for A1, A5 and A6.
- **`Service`:** only what service auth is trusted for today.
- **`SpaceCredential`:** `ReadSpace` on its own space, and nothing else.

*3. Writes carry the caller.* Some group rules can only be checked atomically with the write: last admin, role in use, a put that resolves to a create. Those stay in the domain write path, which takes the caller as a required argument, so there is no way to write without one:

```go
func (h *Host) ApplyWrites(ctx context.Context, by authn.Caller, space SpaceURI, repo syntax.DID, plan Plan) ([]spaces.WriteResult, error)
```

`Plan` covers explicit writes, clear and import (the store already has `planWrites`, `spaces/store.go:1723`), which closes A3. `Host` also takes over credential minting (`space_credential.go:32-133`) and space-meta import and export (`space_migration.go:152-327`), which are multi-step domain operations sitting in handlers today.

**What a handler looks like.** Still a plain `http.HandlerFunc` with every step on the page:

```go
func (p *PearServer) DeleteRecord(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, err := p.authn.Authenticate(r, authn.OAuth)
	if err != nil {
		p.fail(w, r, err)
		return
	}
	var input comatproto.ComAtprotoSpaceDeleteRecordInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode request body", err)
		return
	}
	space, ok := httpx.ParseSpaceURIInput(ctx, w, input.Space, "space uri")
	if !ok {
		return
	}
	repo, ok := httpx.ParseDIDInput(ctx, w, input.Repo, "repo")
	if !ok {
		return
	}
	// collection and rkey are parsed the same way.
	if err := caller.WriteRepo(ctx, space, repo); err != nil {
		p.fail(w, r, err)
		return
	}
	_, err = p.host.ApplyWrites(ctx, caller, space, repo, spacehost.Writes(spaces.Write{
		Action: spaces.WriteDelete, Collection: collection, Rkey: rkey,
	}))
	if err != nil {
		p.fail(w, r, err)
		return
	}
	httpx.WriteJSON(ctx, w, comatproto.ComAtprotoSpaceDeleteRecordOutput{})
}
```

This removes `guardAtgrpWrites`, `writeRecords`, `hostedElsewhere`, the `(result, handled, ok)` helpers and the dozen `require…` helpers. Nothing is hidden: the handler names who it accepts, what it asks permission for, and what it does.

**Rollout.** Each step is a reviewable PR, and the old validator can stay until the last handler moves.

1. Add `Caller`, its four types and a pure `Authenticate` next to the existing validator, with tests for every caller type against every method. No behaviour change. *In progress.*
2. Move handlers group by group: space reads, record writes, space lifecycle, memberspace, relationship, then mcp, llm and search. The group-session read check turns on per group. Before it does, confirm the app's group sessions request read scopes for everything they read.
3. Delete `Validator.Validate`, `CredentialInfo`, `EndpointOptions` and the handler helpers.

### 3.2 One place where an error becomes a response

Handlers stay explicit, but the mapping from a domain error to a status and error name should exist once. Today it is written out at each call site, which is how the inconsistencies below arose. One function in `pearserver` is enough; it is a lookup table, not an adapter:

```go
// fail writes the response for err: its status and XRPC error name come from one table.
func (p *PearServer) fail(w http.ResponseWriter, r *http.Request, err error)
```

Handlers may still write a specific error themselves where that reads better.

What the table settles:

- **One spelling for "denied".** Today: 401 `Unauthorized` (`group_auth.go:40, 68`, `opensocial_helpers.go`, `validator.go:174, 178`), 403 `NotAuthorized` (`atgrp_guard.go:49, 76`, `space_create_space.go:88`), `SpaceNotFound` 400 (`validator.go:191-193`), and `AccountNotAuthorized` 400 (`space_credential.go:109`). 401 should mean "not authenticated" and 403 "not allowed".
- **Not-found codes.** `SpaceNotFound` is 400 while `RepoNotFound` and `RecordNotFound` are 404. The TS reference answers 400 for all.
- **Same condition, two names.** `InvalidRequest` in `space_policy.go:146` and `PolicyMismatch` in `memberspace_members.go:122-127`.
- **`ErrReservedSpace`** is 400 in createSpace and 403 in deleteSpace.
- **Already-exists codes.** `SpaceAlreadyExists` is 400; `RecordAlreadyExists` is 409.
- **repo != subject** is 400 in five handlers; the reference uses 403.
- **A named `LastAdmin` error.** pear answers `InvalidRequest` (`atgrp_join.go:75-76`), which is why the app matches message text (P2).
- **`WriteServerError` returns `err.Error()` to clients** (`httpx/utils.go:65-72`).

Other handler-layer cleanups that do not need an adapter:

- **Pin HTTP methods at registration.** Only five routes do, so procedures answer GET.
- **Split `PearServer`** (33 fields, 84 exported methods) into `spaceAPI`, `groupAPI`, `relationshipAPI`, `mcpAPI`, `llmAPI` and `searchAPI`, each a plain struct with its own dependencies and its own explicit handlers.
- **Delete `pearapp`.** 42 fields and a constructor with 41 positional arguments. The test server already builds the struct literally (`pearserver/testutil/server.go:316`).
- **Decode before authenticate** in `writeRecord` and `applyWrites` runs database and identity lookups for unauthenticated callers (`space_put_record.go:50`). Authenticate first, as `deleteRecord` does.

### 3.3 Policy kinds

With relationspace staying there are five kinds, and the registry earns its keep. But the group policy still bypasses it: `atgrp.Policy` embeds `NoHooks`, pearserver has nine `policy.Type` branches, and group spaces are still created with a throwaway memberspace policy and then overwritten (`atgrp/spaces.go:59-64`).

There are also still two representations of a policy: the flat union `spaces.Policy` (`spaces/policy.go:48-90`) and `spacepolicy.Config`. atgrp validation is duplicated between them, the sentinels are duplicated and translated (`lifecycle.go:170-185`), `ErrSpaceAlreadyExists` exists twice with the handler checking both, and the storage layer knows about atgrp (`spaces/policy.go:217-303`).

Proposal:

- `spaces` stores `$type` and raw JSON only. Delete `spaces.Policy`, `ParsePolicy`, `SetGroupSpacePolicy` and the duplicate sentinels. `spacepolicy.Config` is the one typed form.
- Keep `Policy`, `Config` and `Hooks`. Add two optional interfaces that `GroupSession`'s methods and `Host` look up:

```go
type WriteGuard interface { // atgrp
	AuthorizeWrites(ctx context.Context, tx *gorm.DB, by authn.Caller, space SpaceURI, repo syntax.DID, ws []spaces.Write) (after func() error, err error)
}
type LifecycleGuard interface { // atgrp
	AuthorizeLifecycle(ctx context.Context, tx *gorm.DB, by authn.Caller, space SpaceURI, op Op, old, new Config) error
}
```

- atgrp's index sync and writer reconciliation move into its `Apply` and `Discard`, which removes the memberspace seed.
- Leave `*gorm.DB` in hooks. There is one database and every hook needs a transaction; abstracting it buys nothing. This reverses the first review's advice.
- Fold `spacepolicy/policies` (92 lines of glue) into the composition root.

Do this after 3.1, since it changes the stored JSON shape.

### 3.4 Relationship handlers

These are kept, so they are worth cleaning:

- The owner rules are a read-check-write in the handler, answered as 400 where 403 is correct (`relationship_set_user_relation.go:44-57`). Move them into `perms`, transactionally, and fix A13 with them.
- No handler checks that the space uses the relationspace policy, unlike memberspace's `authorizeMemberChange`.
- `listRelatedSpaces` runs one FGA check per space (`relationship_list_related_spaces.go:53-54`).
- `perms.ListObjects` and `ListUserSubjects` do not apply the group contextual tuples that `CheckUserHasSpaceRole` does, so check and list disagree for group-shared spaces (`perms/store.go:490-547`).
- `perms.Store` is a 13-method interface with one implementation. Make it concrete, as #1675 did for spaces.

### 3.5 Wiring

- `atgrp.NewProvisioner` is built twice (`components.go:300`, `server.go:136`), as is `memberspace.NewPublisher` (`policies.go:83`, `components.go:349`).
- Two pearserver routes are registered in `main.go:175, 177` instead of `routes.go`.
- `NewTestHive` and `NewTestDirectory` still wrap the production hive and directory on the production path (`components.go:148-160`). Gate them on a flag.
- `CheckUserHasSpaceRole` is declared as an interface three times.
- `cmd/pear/migrations` reads its dependencies from `ctx.Value`, against the repo's Go rules.
- `p.groups == nil` branches are dead: `groups` is always built, and other handlers dereference it unguarded.

## 4. pear: spaces storage and sync

`internal/spaces` is about 4,300 non-test lines. `*spaces.Store` has 41 exported methods over 10 GORM models.

### 4.1 An oplog table, one event table, CBOR values

This fixes S1, S2, S5 and unblocks S3. It is the highest-risk item in this area, because it needs a data migration.

```go
type spaceRecord struct { SpaceRef; Repo; Collection; Rkey; Cid string; Value []byte /* CBOR */; Rev syntax.TID; Hosted bool }
type spaceOp     struct { SpaceRef; Repo; Rev syntax.TID; Idx int; Collection; Rkey; Cid, Prev *string } // append-only, GC window
type spaceEvent  struct { Seq EventSeq; SpaceRef; Repo; Kind; Collection; Rkey; Rev; Cid *string }       // one table
```

- `applyWrites` takes one `rev` per batch, hard-deletes records and appends ops.
- `ListRepoOps` reads `spaceOp` with a `(rev, idx)` cursor and answers `RevNotFound` below the window.
- `ClearRepo` and `ImportRepo` become "replace records, truncate ops, new rev", as in the TS transactor, instead of N per-record deletes.
- `events.go` loses its triple block and merge-sort (`events.go:190-250, 286-331`). `spaceRemoteRecord`, which shadows `spaceRecord` in CBOR, folds into `spaceRecord{Hosted: false}`.
- Storing CBOR removes the rebuild-and-recheck-CID step on every `getRepo` (`util.go:91-111`).
- Keep the pending-seq sequencer.

**Stopgap for S1, about 20 lines per syncer:** fold out the CID the syncer actually holds, in place of `op.Prev`, and have sap start new repos with `getRepo`.

### 4.2 Finish the store split by deleting the `remote` flag

Cheap and low risk. #1690 split the tables, but the code still carries the fork: `ApplyRemoteWrites`, `HostedElsewhere`, `ErrSpaceHostedHere` and `remote bool` are all still there (`store.go:294, 494, 1709, 1742`).

- `applyWrites` already works out hosted-or-not itself (`store.go:1751-1764`); the caller's `remote` is only an assertion that can fail. Derive it inside and delete the flag, `ApplyRemoteWrites`, `ErrSpaceHostedHere` and the `apply :=` swaps in `atgrp/invite.go:98-106` and `legacy.go:630-643`. This also fixes S4.
- Extract one `recordWriter(tx, space, repo, rev, digest)` used by local writes, `RegisterRemoteWrite` and `ImportWriters`, as the TS transactor does.
- Then split the struct by type: `Repos` (records, heads, ops, blobs), `Authority` (spaces, policy, writers, deletions), `EventLog`, `RemoteMirror`, `RepoUpdateOutbox`.
- Give `ListSpaces` three honest replacements (S6): `Repos.ListSpaces(account, limit, cursor)`, `Authority.SpacesOf(authority)`, `Authority.SpacesWrittenBy(repo, authority)`. Check the app first: its pending-invite list depends on today's semantics.
- Five methods repeat a `CheckSpaceExists` outside the transaction (`store.go:733, 841, 901, 1254, 1751`); a deleted space then surfaces as a 500.
- Ten copies of `"owner = ? AND type = ? AND skey = ?"` exist because `space` and `deletedSpace` do not embed `SpaceRefModel`.

### 4.3 One sync client

`internal/remotesync` (585 lines) and `pkg/sap/syncer` (2,109 lines) both implement `listRepoOps`, `getRepo` and MAC checks, and STAR repo reading exists twice (`spaces/repo_import.go:56`, `sap/syncer/repo_star.go:47`).

Extract a database-free package holding `RepoClient{ListRepoOps, GetRepo, GetLatestCommit}` with MAC verification, `ReadRepoStar` and a `Fold(held, ops)`. `remotesync` drops to about 250 lines of queue and store glue. S3 and the S1 stopgap get fixed once. The two syncers also differ today: remotesync verifies before storing, sap stores per page and then verifies. Pick one.

### 4.4 Record plumbing and vocabulary

- Five copies of the row-to-`Record` mapping. One `row.record() (Record, error)` removes all six `cid.MustParse` calls on database data (`store.go:1008, 1069, 1127, 1229, 1293, 1482`).
- `ListRecords` (13 callers, unpaged, ordered by rkey) and `ListRecordsPage` (ordered by collection then rkey) should be one, with an iterator for internal callers. `ListRecordsPage`'s `reverse` parameter has one caller, which passes false.
- Limit handling differs in three places: clamped in the store for records, rejected in the handler for blobs, defaulted in both for ops.
- `Record` is still both a record and an op. Introduce `Op{Rev, Idx, Collection, Rkey, Cid, Prev}` and type the revs (`Record.Rev`, `RepoInfo.Rev`, `ListRepoOps(since string)`, `DeleteRecord(rkey string)`, `Commit.Rev`).
- `SpaceURI`: the constructor emits `at:space/…`, so `Canonical()` and `AtSpace()` are identical, yet the doc comments still call the other form current (`syntax/space.go:29-43, 65, 127, 166`). Use indigo's `syntax.SpaceRef` in memory and delete `Canonical()`.
- `SpaceRefModel` and `InSpace` put GORM in the syntax package (`syntax/space.go:291-322`). Move them into `spaces`.
- Columns say `owner` where the proposal says `authority`. Rename in the 4.1 migration.
- `habitat_uri.go` (172 lines) has no users outside its own file. Delete it.
- `spaces.Notifier` has three methods and seven arguments. `remotesync` takes it only to wake streams and passes empty space revs. Give it a one-method waker.
- `ListReposSince` and `RepoHead` have no callers outside `spaces`.

## 5. pear: groups

`internal/atgrp` is 3,421 non-test lines after #1702, of which `legacy.go` is 855. `internal/opensocial` is 1,536.

### 5.1 Shrink and split `atgrp.Store`

The store grew, from 29 exported methods to 33. Seventeen have no production caller outside the package, and six of those have no production caller at all: `CreateSpace`, `SetSpacePolicy`, `DeleteSpace`, `CreateMembership`, `DeleteMembership`, `IsConfirmedMember`.

- Unexport the seventeen and delete the six.
- Take `authn.GroupSession` from 3.1 in place of the `(authorizer, scopes)` pairs, with one `Authorize(ctx, sess) (Actor, error)` that loads member and live access once and `Actor.Can(space, op)` as token ∩ live. This removes four near-identical preambles, and `GroupSession`'s `Caller` methods use the same function.
- Split by the layout below. The pure rules (`access.go`, `policy.go`, the checks in `writes.go`) need no `*Store`; `ValidatePolicyChange` uses the store only for `getRole`.

```
internal/atgrp/
  rbac/        pure, no I/O: RoleID, Role, Membership, Policy, Access, CanAssign, checks
  records.go   typed reads: memberships, roles
  service.go   Groups: Create, Join, Leave, Admit, ApplyWrites(GroupSession, …), space lifecycle(GroupSession, …)
  oauth.go     NarrowScopes, IsGroup, About
  habitat.go   Habitat extensions: rpc permissions for MCP, LLM, search
```

### 5.2 Replace plan, apply, post-validate with a single pass

pear authorizes against a pre-write snapshot, tracks `createdRoles`, applies, then re-reads to validate (`writes.go:63-66, 240-258`). group-host folds each write into an in-memory book of roles and memberships and checks role-in-use and last-admin on the result before applying (`member_writes.rs:321-398`).

Loading roles and memberships once per transaction also removes two N+1s: `hasRecoveryMember` loads roles per member before and after each write (`store.go:489-518`), and `reconcileSpaceWriters` does the same per space (`spaces.go:183-202`). It also gives A14 its fix: resolve puts and authorize inside the write transaction, and delete `resolvePuts`.

### 5.3 Typed domain values

Roles are still `[]string` and actions `string(write.Action)`. `decodeRecord` is still a JSON round-trip of `map[string]any` (`store.go:451-462`), and invites are hand-walked (`invite.go:54-75`), although generated lexicon types exist. Use `type RoleID string` with a parser and the generated record types.

The legacy `Action` enum and the OpenFGA relations remain as a second and third permission vocabulary next to `internal/scope`. The first goes with the legacy model (5.4); the second stays with relationspace.

### 5.4 The legacy model: what holds it and what can go now

Every pear reader moved to atgrp in #1699. What still uses the legacy model:

| Caller | Uses |
|---|---|
| `frontend/` (home.habitat.network, set aside) | 15 `community.opensocial.*` methods, plus `network.habitat.opensocial.{createOrg, getProfiles}` |
| `typescript/apps/brain` (set aside) | No legacy methods, but reads legacy spaces and records (`src/server/habitat.ts:13, 31-35, 149-164`) |
| `perms`, through `LegacyAccess` | Legacy membership as a source of access, on purpose (A9) |
| pear's own routes | 14 `community.opensocial.*` and 2 `network.habitat.opensocial.*` routes; nine handler files import `internal/opensocial` |

**Deletable now, without touching `frontend/` or `brain`:**

- Dead `internal/opensocial` methods, about 250 lines: all of `provision.go` (`ProvisionMember`), `NewOrgWithoutCreator`, `GrantAppAccess`, `SeedMemberProfile`, `GetProfile`, `GetMemberProfile`, `IsOrg`, `AssignableRoles`, `GetPermissions`.
- `JoinPolicyOpen`, `JoinPolicyApproval` and the `JoinPolicy` input field. No caller passes it, and config writes other than `invite` are refused.
- `AuthorizePersonalRecordWrites`' default branch, which is unreachable (`atgrp_guard.go:59`, `writes.go:192-196`).
- Legacy naming on atgrp paths: `HandleOpensocial`, the `habitat.opensocial.*` span attributes, "sign in with an admin account".
- Stale "confirmed member" and "Call within WithGroupTx" comments (`atgrp/login.go:21`, `store.go:254, 350`).

**Small fixes that stop the two models disagreeing:** in `legacyAccess`, skip legacy grants when the space authority is an atgrp group (A9). Gate `community.opensocial.createSpace` with `requireLegacyGroup`, now that chalk and drop are retired. Make `createOrg` call `Provisioner.CreateGroup` or return an explicit error (A12).

**Blocked on deciding `frontend/` and `brain`:** deleting `internal/opensocial`, the 16 routes, `lexicons/community/opensocial`, `invite_rows`, `perms/legacy.go` and `atgrp/legacy.go`.

### 5.5 Spec gaps

- **Eject and admit by a group session.** See A4.
- **Join requests, moderation, labels.** The lexicons ship, with no routes; group sessions are not offered their scopes. Implement them or advertise them as unsupported.
- **Declaration record.** `org.atgrp.declaration` is not written anywhere.
- **Member profiles and image upload** have no atgrp home.
- **A host-side list of sent invites.** The app reconstructs pending invites from `listSpaces` minus current members, which depends on pear's `listSpaces` semantics (S6).
- `AllowsMethod` asks for `aud=*`, so a role granting a method for this host's own audience is refused (`habitat.go:31, 48`).

## 6. App: domain structure

### 6.1 One page, one request

The per-request group snapshot from #1674 does not help the page it was built for, because the members page is five group-scoped requests and nothing is shared between them.

A cold load of the members page with N members runs eight server functions. Between them they make 5 delegation-token and credential pairs, 5 membership lists, 2 role lists, 3N confirmation reads at members' own PDSes, and about 2N profile calls. Toggling one role checkbox invalidates a key that is a prefix of the member-count key, so all three roster readers refetch: 3N confirmation reads per click.

- **Step 1, small:** one `orgFn("members.page")` returning `{group, members, invites, roles}` from one snapshot, with the count derived on the client. That gives 1 credential, 1 membership list and N confirmations. Narrow the invalidation key.
- **Step 2, medium:** the group stream already delivers every record in the members space, and the members sink discards members' own records (`members/sink.ts:35`). Index `org.atgrp.confirmation` and add a `confirmed` column. Roster, counts and badge become one D1 query, and the dead `memberships.roles` column gets a reader. Verify first that pear's subscribe stream carries records from repos on other PDSes.
- **Role save as one `applyWrites`.** The roles page loops one request per role, each re-listing roles, and the set is not atomic (`roles.tsx:126-139`). Add `spaceRepo.applyWrites` and one `saveRoles` function.
- **The same shape for docs.** The doc page loader runs eight server functions, three of which each run three `checkUserRelation` calls. A `docFn` wrapper (`orgFn` + `requireDocInGroup` + role tier) and one `getDoc` close P5 and remove about 100 lines from `fns/docs.ts`:

```ts
export const shareDoc = createServerFn({ method: "POST" })
  .validator(docInput(ShareFields))
  .handler(docFn("docs.share", { role: "editor" }, ({ org, doc }, input) =>
    docs.share(org, doc, input.subjectDid, input.role)));
```

### 6.2 Capabilities and profiles

- **Replace the permission-algebra port with a set check.** 500 lines (`typescript/internal/src/atgrp/permissions.ts`, `declarations.ts`) plus tests produce three booleans for pages, while the role editor offers only three standard permission sets. Derive capabilities from which `include:org.atgrp.authManage*` sets the member's roles carry, as the reference client does (`read-a-group/main.ts:157-161`). The check is advisory; pear still enforces. If the full algebra is kept, generate `declarations.ts` from the lexicons. Return `Capabilities` from `getGroup` and drop the legacy action strings (`groups.ts:240-247`), which fixes P3.
- **One profile path.** The server does N identity resolves and N PDS fetches per request, uncached (`groups.ts:116-212`), from five call sites. The client already batches and caches per DID (`useHabitatActors`). Invites use both. Pick one. `useHabitatActors.ts:16` hard-codes `https://pear.habitat.network`.

### 6.3 Mirrors

| Mirror | Verdict |
|---|---|
| docs | Keep. "Shared with me" is a join across spaces. |
| apps | Keep. The runner needs a lookup with no session. |
| files | Exists only because each upload gets its own space (`routes/api.upload.ts:50`). One drop space per group would make the list a single `listRecords`. |
| memberships | Today only an authorization cache with three states. It gains a real purpose under 6.1 step 2. |

Still three consistency strategies: files and apps await the stream, docs and comments dual-write optimistically (six upserts), memberships reconcile from pear. Adopt await-indexed everywhere and delete the optimistic upserts.

A generic `recordMirror({ schema, table, toRow })` makes the files and apps sinks about 15 lines each; they are the same shape today (90 and 108 lines), as are the two list functions and two delete functions in `fns/files.ts` and `fns/apps.ts`. `LENIENT` is still defined three times.

Files and apps also bypass the typed `spaceRepo`: `putRecordIndexed` takes a `Record<string, unknown>` and sends `body: input as never` (`stream/index.ts:87-99`), and `deleteRecordIndexed` reads a record only to learn a URI it could build.

### 6.4 Layout

Largest files now: `routes/…/files.tsx` 585, `fns/docs.ts` 575, `docs/rooms/docRoom.ts` 553, `docs/sink.ts` 475. Domain logic still sits in server-function files (`fns/groups.ts:222-273`, `fns/manage.ts:97-110`, `fns/docs.ts:58-133`), and membership logic lives in `effect/member.ts`.

```
server/
  context/  orgFn.ts docFn.ts session.ts run.ts layers.ts errors.ts
  pear/     habitat.ts spaceRepo.ts (+applyWrites, get, list) spaceReads.ts oauth.ts sessions.ts
  groups/   membership.ts snapshot.ts writes.ts invites.ts profiles.ts views.ts
  mirror/   orgStream.ts appIndexer.ts recordMirror.ts
  docs/ files/ apps/ mcp/    domain services, no createServerFn
  fns/      validate → orgFn/docFn → one domain call
```

Remaining typed-boundary gaps: 23 `as …String` casts; record reads still go through hand-written constants and loose parsers with values as `Record<string, unknown>` (`groupSnapshot.ts:78`); two string-built URIs (`fns/groups.ts:235`, `fns/apps.ts:137`); raw XRPC types reach components (`McpServerView`).

### 6.5 Interoperability

The service id is now `#atgrp`, but hard-coded where the reference client discovers it (`effect/services.ts:213, 237`); `habitatClient.ts:35` sends `network.habitat.*` instance methods under the group-host id. All mirrors depend on the private subscribe stream. One `APP_HABITAT_URL` is the host for everything (seven uses). `requireConnected` gates six entry points. `listSpaces` is called without a cursor, which is fine against pear and would truncate on a host that pages. Whether any of this matters is open decision 3.

## 7. App: Effect usage

The request layer is in good shape: one request layer with explicit lifetimes, a `LayerMap` per reader, tagged errors with `isRefusal`, `orgFn`, a typed `spaceRepo`, and the upstream Cloudflare tracer. Of 51 server, db and route files, about 27 are Effect-native, 6 are mixed and 9 are pure Promise. What remains:

| # | Finding | Recommendation |
|---|---|---|
| E1 | **The Durable Object side rebuilt Effect → Promise → Effect.** The docs sink wraps a Promise body in `Effect.tryPromise`; inside it, code re-enters through a second `ManagedRuntime` and through `getSpaceBlob`, which is a bare `Effect.runPromise` with a fresh request layer and no logger or tracer. Errors are recovered by duck-typing `.status === 404`. *Regression in shape from #1679.* (`docs/sink.ts:95-221`, `blobs.ts:45-57`) | Make the docs `Domain` handlers Effects with `R = Habitat \| SpaceReads \| Database` and provide the layer once where the stream fiber starts (`orgStream.ts:142`). Recover with `catchTag`. Delete `SinkDeps.getBlob`, `getSpaceBlob`, `isNotFound`. |
| E2 | **`objectRuntime` is a second, per-object copy of the isolate runtime,** rebuilt per `DocRoom` and per `DocSink`, never disposed. `AppEnv.layer` already reads `env` from `cloudflare:workers`, which is the same object in a Durable Object. (`effect/layers.ts:70-84`) | Export one `run(name, effect)` over `run.ts`'s runtime and drop the `env` parameter. |
| E3 | **D1 access is about 38 bridge sites:** 32 `Effect.promise` and 6 untagged `Effect.tryPromise`, mixed within one function. D1 failures are defects. | Keep drizzle; v4 still has no drizzle integration and `@effect/sql-d1` is unstable with no transactions. Add one helper and a `DatabaseError`: `query("docByUri", (db) => docByUri(db, docId))`. |
| E4 | **The runner.** No `AbortSignal` is passed, and `Habitat.xrpc` and `fetchXrpc` ignore the signal `Effect.tryPromise` hands them, so interruption does nothing. An interrupt is logged as an unexpected failure. The error-tag switch is written twice. A local size check fabricates a 413 `HabitatError`. (`effect/run.ts:66, 83-85, 108-163`; `effect/services.ts:215-218, 239-247`) | Forward the signal in both places; check `Cause.hasInterruptsOnly`; one `AppError → {status, redirect?}` table; add `PayloadTooLarge`. |
| E5 | **No retry or timeout on Habitat calls,** and the app sets `requestRetries: 0` on space reads although `spaceSync` retries only transient errors. This is what turns a blip into P1. | After E4: `Effect.timeout` and `Effect.retry` with a jittered exponential `Schedule` on queries for status 0 and 5xx. Stop overriding `requestRetries`. |
| E6 | **`OrgStream` still uses the Promise `Jetstream` facade** wrapped back into Effect, and logs with `console.warn`. (`stream/orgStream.ts:2, 74, 97, 101, 147, 200, 217`) | Use the `/effect` entry (`Runner.layer`, `Jetstream.layer`) and run it on the shared runtime. |
| E7 | **Schema at the remaining boundaries.** OAuth state is `JSON.parse(…) as`; two validators are identity functions that accept `Uint8Array`s; 12 `typeof` probes on record values; `OrgInput` is `Schema.String` where `Did` would let four casts go; one untyped `habitat.call<T>` remains although `getDelegationToken` has a generated schema. | `Schema.fromJsonString` for OAuth state; `Schema.Uint8Array` fields; lex `$safeParse` for records; make the last call typed and delete `call` and `callNsid`. |
| E8 | **Error-channel leftovers.** Defects for expected failures (`res.text()` and `res.json()` in `Effect.promise`, a throwing `JSON.parse`, Durable Object RPC in `Effect.promise`). The delegation source smuggles the app's typed error through `CredentialError.cause` and recovers it with `instanceof`. (`effect/services.ts:192, 249, 285-297`; `spaceReads.ts:204-215, 261-266`) | Use `tryPromise` with a tagged error; give `spaceSync` a typed delegation-error channel. |
| E9 | **Eager work every request pays for.** `RequestLayer` builds `SpaceReads` eagerly, which builds an HMAC key for a notify token the app never uses. `Habitat` is request-scoped though it holds no in-flight state now. | Build the key lazily in `spaceSync`; move `Habitat.layer` to the isolate layer. |
| E10 | **`spaceReads.ts` is 337 lines; about 100 can go.** `allPages` reinvents `Stream.paginate`, which `spaceSync` already uses for the same endpoints. A third copy lives in the now-unused `createSpaceReader`, with a cursor guard that is always false (`promise.ts:274`). | Add `listAllRecords` and `listAllWriters` to `SpaceClient`; delete `createSpaceReader` and `allPages`. |
| E11 | **Observability.** Spans carry no member or org; request services are provided outside the span, so layer build is untraced. | `Effect.annotateCurrentSpan({ org })` in `orgFn`; move the provide inside the span. |
| E12 | **Testing.** 12 `vi.mock` calls remain, 9 of them on `oauth` because `SessionHost` imports `createOAuthClient` itself. Fakes are cast with `as unknown as`. `@effect/vitest` still needs vitest 5; the app is on 4. | `Layer.mock` for partial fakes, one shared `TestLayer`, and assertions on `Exit` in place of `JSON.stringify(exit)`. |
| E13 | **Style.** About 40 `orgFn(name, (ctx) => Effect.gen(function* () {…}))` wrappers; five arrow-returns-`Effect.gen` functions in `services.ts`; `services.ts` is 426 lines mixing tags, the Habitat implementation and error classification; two `concurrency: "unbounded"` fan-outs. | Let `orgFn` take the generator and build `Effect.fn(name)` itself; split `services.ts` into tags, `habitat.ts` and `habitatErrors.ts`; bound the fan-outs. |

Not recommended: `RequestResolver` batching (no batch endpoint, and nothing asks twice within a request now); hoisting identity or credential caches to the isolate (a lookup started by one request and awaited by another can hang on Workers); porting `docRoom.ts`, `sessionHost.ts` or the `db/*` bodies; `@effect/sql-d1`.

## 8. Deletions available now

| What | Size | Notes |
|---|---|---|
| `typescript/apps/chalk` | 83 files, 12,067 lines | Nothing outside imports it. `terraform/cloudflare/redirects.tf` says the Worker can be deleted. |
| `typescript/apps/drop` | 59 files, 4,423 lines | Same. |
| Syncer half of `typescript/internal/src/spaceSync` | about 1,885 lines plus about 1,300 of tests | `SpaceSyncer`, `SyncSink`, `SyncStore`, `repoSync`, `spacePass`, `promise`, `notification`, `types`, `drizzle/`. Used only by chalk and drop. Keep `test/fakeNetwork`. |
| `typescript/habitat` | 802 lines | Imported only by chalk's and drop's sync code. It is a published SDK, so deletion is a product decision; drop the app's dependency and aliases either way. |
| Dead `internal/opensocial` methods | about 250 lines | Listed in 5.4. |
| Six unused `atgrp.Store` methods | — | Listed in 5.1. |
| `internal/syntax/habitat_uri.go` | 172 lines | No users. |

Config to clean with chalk and drop: `tsconfig.json:24, 27`; `docker-compose.yml:119-120, 308-346` and its profile lists; `Caddyfile:19-25`; `terraform/cloudflare/main.tf:42-43, 49-50`; `terraform/cloudflare/dns.tf:87-93`. Check first: `docker-compose.yml:250` points `SAP_WEBHOOK_URL` at chalk. The e2e suite does not use their code, but names the app service "chalk" throughout (`e2e/compose.yaml:64`, `e2e/chalk.Dockerfile`, `harness/pages/chalkApp.ts`); rename it.

Dead or stale code in the app:

- **Dead exports:** `listOrgFileSpaces`, `upsertMembership`, `viaInstance`, `isNotFound`, `docAccessSubjects`, a never-used "personal mode" in `docsFor` (`db/docs.ts:86-131`), the stub `OrgStream.alarm()`, `memberships.roles` (written, never read).
- **Unused server functions:** `updateMcpServer` and `listConnectedApps`, whose rpc scopes `oauth.ts:70-87` still requests.
- **Redundant reads:** `getGroup` reads `isConnectedOrg` right after `requireConnected`; `listMyGroups` reads `connected_orgs` once per group.
- **Stale comments:** about 35 mentions of chalk, drop, sap, `functions.ts` and `sync.ts`; "the cron run starts it anyway" where there is no cron; the `X-Chalk-*` headers.
- **`habitatClient.ts`** now holds only `OAuthAppState` and `instanceProxy`. Rename or fold it.

Stale comments in pear left by the refactors: `space_apply_writes.go:21-23` ("network.habitat and com.atproto … both accepted"), `space_upload_blob.go:19-20`, `space_mac.go:27`, `space_policy.go:47-49`, `spaces/store.go:46-47, 385-387, 453, 790, 1731`, `remotesync.go:3, 404, 416-417`, `sap/syncer/sync.go:145-146` ("no local fallback needed", which S1 contradicts). The reserved-collection error message names only relationship endpoints although the set now holds policy, atgrp and memberspace collections. Both `uploadBlob` routes share one handler, which answers the `network.habitat` output type on the `com.atproto` route.

## 9. Order of work

Sizes are rough. Items 1 and 2 are small and should not wait for the refactors.

| # | What | Closes | Size |
|---|---|---|---|
| 1 | **Authorization stopgaps.** Refuse `clearRecords` and `importRepo` for a group authority in an atgrp space, and require `ActionWrite` on import. Do not count bare `atproto` as a grant. Allow membership delete (eject) with credential revocation. Skip legacy grants for atgrp groups and gate legacy `createSpace`. `getSpace` to the authority. | A2, A3, A4, A7, A9 | days |
| 2 | **App regressions.** Narrow the confirmation catch and restore retries. A named `LastAdmin` error in pear, matched by name. Expose `editRoles`. `requireOrg` on comment deletes. | P1, P2, P3, P4, P6 | days |
| 3 | **Deletions** from section 8. | — | days |
| 4 | **Explicit authn and authz** (3.1): a pure `Authenticate`, `authn.Caller` with one type per credential answering what it may do, and writes that carry the caller. Move handlers group by group. | A1, A5, A6, A14 | 2 weeks |
| 5 | **One error table** (3.2); pin methods; split `PearServer` into per-area structs; delete `pearapp`. | S8, error-code items | 1 week |
| 6 | **Sync stopgap, then the oplog and event tables** (4.1), with the cursor fix first. | S1, S2, S3, S5 | 1–2 weeks, data migration |
| 7 | **Finish the store split** (4.2) and **one sync client** (4.3). | S4, S6, S7 | 1 week |
| 8 | **atgrp:** shrink, split, single-pass writes, typed values (5.1–5.3). | A8 | 1–2 weeks |
| 9 | **App pages:** `members.page`, `docFn` and `getDoc`, role save as one `applyWrites`, capability set check (6.1, 6.2). | P5, P11 | 1 week |
| 10 | **App Effect tail:** E1–E5 first, then the rest (7); mirrors and `recordMirror` (6.3). | P7–P10 | 1–2 weeks |
| 11 | **Policy kinds own the group policy** (3.3); relationship handlers into `perms` (3.4). | A13 | 2 weeks |

Items 3, 9 and 10 are independent of the Go work. Item 6 carries the most risk because it changes tables.

## 10. Keep

- **Spaces.** `applyWrites` as the only write path, with `planWrites` making clear and import transactional. `WritePut` resolved in the transaction. `lockRepo`. The heads table. `spacecommit` (LtHash, KEM, MAC). `spacestream`'s pull design and `Source` interface. The pending-seq sequencer. The repo-update outbox enqueued in the write transaction. `MarshaledRecord`. remotesync's verify-then-store and its `getRepo` rebuild diff.
- **Policy.** `spacepolicy.Request` / `Decision` / `Actor`, and the rule that the authority is always admitted, for accounts that are not group sessions. `Lifecycle` running hooks in one transaction. Per-`$type` packages.
- **Groups.** `WithGroupTx`. `ApplyGroupWrites` as the single group write entry. The anti-escalation rules and their tests. `Provisioner.CreateGroup`. `Admit` under the group lock. `requireLegacyGroup`. The one-transaction email-domain org creation. The `*As` functions in `atgrp/guard.go`: right checks, wrong call site. `internal/scope` (#1702).
- **Go generally.** Consumer-declared interfaces (`oauthserver.Groups`, `mcpgateway.OrgMemberships`, `search.CommunitySource`, `perms.GroupMemberSpaces`, and those in `remotesync` and `repoupdate`). Sentinel errors with `errors.Is`. Generated lexicon types.
- **App.** One request layer with explicit lifetimes. `LayerMap` per reader, with `Layer.fresh`. `Schema.TaggedError` with `isRefusal`. `orgFn` and `orgInput`. The typed `spaceRepo` with `unless`. `SpaceReads` error mapping, where an expired session still signs the member out. The `Domain` interface and single `appIndexer`. `asManager`. `SessionHost`, one Durable Object per session. Per-flow minimal OAuth scopes. The upstream Cloudflare tracer with a dev fallback.

## 11. Open decisions

1. **`frontend/` and `brain`.** They are the last users of the legacy model. Retiring or porting them unblocks deleting `internal/opensocial`, 16 routes, the opensocial lexicons, `perms/legacy.go` and `atgrp/legacy.go` (about 3,500 lines). Until then A9 and A12 need their stopgaps.
2. **Email sign-in after a member leaves or is ejected (A11).** Re-admit on every sign-in, admit only on first provisioning, or record removals.
3. **Should the app run against other group hosts?** If yes, 6.5 becomes work: service discovery, a spec'd sync path replacing the private stream, per-group hosts. If no, say so and stop paying for partial portability.
4. **Which atgrp features does Habitat support?** Join requests, moderation, labels, declaration records. Implement or advertise as unsupported.
5. **Files data model.** One space per upload, or one drop space per group. The second removes a mirror.
6. **Host view endpoints or client derivation** for the members and roles pages. 6.1 step 2 (the D1 mirror) is a third option that needs neither.
7. **`typescript/habitat`.** A published SDK with no in-repo users once chalk and drop are deleted.

## History

Work done from this review, all merged:

- **Correctness:** #1647–#1659, #1666, #1667.
- **Spaces store:** #1670 (one write path, `WritePut`), #1675 (concrete store type), #1690 (writer set split, `Remote` column dropped), #1688 (`listBlobs`), #1691 (`listRecords` paging), #1695 (placeholder lexicons and aliases removed).
- **Groups:** #1644 and #1683 (legacy removed from the app), #1699 (pear's readers moved to atgrp), #1702 (one scope package).
- **App:** #1671 (request layer, `SpaceReads`), #1674 (`orgFn`, `GroupSnapshots`), #1679 (typed `spaceRepo`, docs on Effect), #1689 (upstream tracer), #1672 (`#atgrp` service id).
