# pear review: spaces, groups, authorization and background work

Re-audited 2026-12-08 at `3e703f0`. This replaces the 2026-12-01 review and its 2026-12-02 refresh. Finished work is removed; see History for what landed.

The scope is now pear only (`cmd/pear`, `internal/*`). The goal is unchanged: canonical Go with good abstractions and interface boundaries, robust under failure, and simpler wherever a sweeping change pays for itself. `typescript/apps/app` had its own refactor (#1757, #1761, #1767) and is out of scope here.

## Summary

Five things matter most.

1. **Group sessions are still unchecked on most of pear.** Nine read handlers ask `authn.Caller`; about fifty handlers are still on the old validator. A group session whose authorizer has no roles, or has left, can still mint a space credential for any of the group's spaces, clear the members space, reconfigure the group's LLM and MCP connections, and act as the group through service auth (A1 to A5, GR1). Finishing the `Caller` migration closes all of these and deletes about 900 lines.
2. **pear makes outbound requests to attacker-chosen hosts with an unguarded client in four places**, one of them unauthenticated and reflecting the response onto pear's own origin (N1 to N4). `httpx.NewPublicClient` already exists; the fix is to make it the default.
3. **River is in, but only one of the three background paths is durable.** `notifyRepoUpdate` is a real transactional outbox. `notifySpaceUpdate`, remote sync and search indexing still enqueue from memory after (or before) commit. One outbox interface on the spaces store, backed by River, replaces three hand-written queues (section 4).
4. **Shutdown is a hard stop** for River jobs, WebSocket subscribers and streams, and a clean SIGTERM exits non-zero (J1, J2). The River UI is public and unauthenticated (J3).
5. **The process has no single composition root.** `cmd/pear` is its own Go module in a cycle with the root module, `pearapp` is a 41-argument pass-through, and `migrate` builds the whole app. Section 8 gives a target shape and a small-PR order.

### How much to trust this document

Five reviewers read the code at `3e703f0`; nothing was run. Each finding says how it was checked:

- **checked**: I re-read the code path myself after the reviewer reported it.
- **verified**: the reviewer read the path end to end and cites it.
- **likely**: the reasoning holds but one link was not read, or it needs concurrency or several instances to show.

River's behaviour was read from the v0.51.2 source, not from memory.

## 1. Decisions in force

These were made by the owner and are not reopened here.

- **relationspace stays.** OpenFGA through `internal/perms` and `internal/fgastore` is Habitat's own policy for richer permissions.
- **Handlers stay explicit.** No generic typed XRPC adapter and no middleware that hides authorization. Each handler authenticates, asks the caller, and fails through one table.
- **Authorization is methods on the credential types.** `authn.Caller` is implemented by `Account`, `GroupSession`, `Service` and `SpaceCredential`. No type switch on the caller.
- **pearserver takes concrete structs** such as `*spaces.Store`, not large local interfaces.
- **River is the job queue.**
- **Connecting an org is admin-only in the app** (#1717). pear itself still lets any member complete a group login; see A2.

`.claude/rules/go-conventions.md` is the house style. Where a finding is a direct breach of it, the finding says so: no values in `context`, handle or return an error but not both, almost no type assertions, flags parsed in `main` only, typed IDs.

## 2. Fix first: correctness, security, robustness

Ranked within each group. "Was" gives the id in the earlier review.

### 2.1 Authorization

| Id  | Was    | Finding                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                        | How checked |
| --- | ------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------- |
| A1  | A1, A6 | **A group session mints a space credential for any group space.** `GetDelegationToken` signs a delegation token as the token's subject (the group) for any space, with no look at the authorizer or scopes (`pearserver/space_get_delegation_token.go:16-44`). `issueCredential` then authorizes the group DID, which every group space admits as its authority. The credential lives its full TTL after the authorizer leaves. This is the route the app uses for `listWriters` and for blobs on other PDSes. | checked     |
| A2  | A2     | **Any member completes a group login, and a role-less one still gets a session.** `requireGroupAuthorizer` checks membership only (`oauthserver/oauth_server.go:1137-1158`). `atgrp/access.go:240-241` prepends `atproto`, and `group_login.go:54` returns early for zero requested scopes, so consent is skipped. With A1 that session reads everything.                                                                                                                                                      | verified    |
| A3  | A3     | **`clearRecords` and `importRepo` as a group skip the group write rules.** A group session passes `subject == repo`; `ClearRepo` deletes every role and membership record in the members space and `ImportRepo` replaces them, with no last-admin or role check. `ImportRepo` also makes any account a writer in a hosted space without `ActionWrite` (`pearserver/space_migration.go:36-111`).                                                                                                                | verified    |
| A4  | new    | **Service auth is minted for a group with no authorizer or scope check.** `forwarding/service_proxy.go:149-208` and `identity/server.go:79-119` read only `CredentialInfo.Subject`. For a group session that is the group DID, so pear signs as the group for any `aud` and `lxm`. The reference PDS checks an `rpc:` scope per `lxm` and `aud`. `getServiceAuth` also accepts an `exp` in the past.                                                                                                           | verified    |
| A5  | A1     | **Lifecycle and membership as a group are unchecked off the atgrp policy.** `RemoveWriter`, memberspace `PutMembers`/`RemoveMembers`, `UpdateSpace`/`DeleteSpace` on non-atgrp group spaces and `ExportSpaceMeta` pass `WithSpace(ActionManage)` for any group session, because the enforcer admits the authority (`spacepolicy/enforcer.go:93-100`).                                                                                                                                                          | verified    |
| A6  | A6     | **Refresh never re-checks the authorizer.** A former member's group session refreshes indefinitely (`oauth_server.go:704-776`). On unmigrated handlers it keeps full power.                                                                                                                                                                                                                                                                                                                                    | verified    |
| A7  | new    | **Scopes are not enforced on any `mcp.*`, `llm.*` or `search.*` handler, nor on `/mcp`.** Every one calls `Validate` with no scopes; `/mcp` keeps only the token's subject (`mcpserver.verifyToken`). A narrowly scoped token can add MCP servers (given the role), spend the org's LLM key, or search.                                                                                                                                                                                                        | verified    |
| A8  | A5     | **Invites written as the group skip the authorizer check.** `atgrp_guard.go:44-46` returns "unhandled" for non-atgrp and remote spaces, and an inbox is a memberspace.                                                                                                                                                                                                                                                                                                                                         | verified    |
| A9  | A7     | **`getSpace` needs only read.** `ManageGetSpace` requires `ActionRead` (`authn/caller.go`). Decide whether policy and member lists are for readers.                                                                                                                                                                                                                                                                                                                                                            | verified    |
| A10 | A13    | **`deleteRelation` needs manager only**, not the role being removed (`relationship_delete_relation.go:30-33`).                                                                                                                                                                                                                                                                                                                                                                                                 | verified    |
| A11 | new    | **`createEmailDomainOrg` is unauthenticated and unlimited.** Each call creates a hive identity and two spaces (`emaildomain_create_org.go:26`). See GR2 for the worse half. It needs an authenticated creator or proof of domain control, and a refusal of free-mail domains.                                                                                                                                                                                                                                  | verified    |
| A12 | new    | **DPoP is advertised but not enforced**; access tokens are bearer (`oauth_server.go:766-771`, a TODO in the code).                                                                                                                                                                                                                                                                                                                                                                                             | verified    |
| A13 | new    | **`importSpaceMeta` is not atomic.** Create, owner tuple, policy, members and writers are separate commits (`space_migration.go:245-296`); a failure leaves a half-restored space.                                                                                                                                                                                                                                                                                                                             | verified    |

A test gap makes all of this easy to miss: the default pearserver test server uses `NewSuccessValidator`, whose `Request` ignores every option (`authn/testutil/validator.go:31`). Tests of unmigrated handlers exercise no authorization at all.

### 2.2 Outbound requests

| Id  | Finding                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     | How checked               |
| --- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------- |
| N1  | **Unauthenticated SSRF with response reflection in `PDSForwarding.serveTargetPDS`** (`forwarding/pds_forwarding.go:66-222`). Nine target-routed methods run before any auth. The `repo` or `did` parameter is attacker-chosen, so a `did:web` names any PDS URL. The fetch uses `httpx.NewClient()` (no private-address guard, redirects followed, no timeout) with the client's headers cloned on. Every upstream response header is copied back, including `Set-Cookie` and `Content-Type: text/html`, which gives cookie injection and XSS on pear's origin (it hosts `/ui/` and the OAuth pages). `serviceProxy` in the same package already has header allowlists and failure mapping. | checked                   |
| N2  | **Remote sync fetches with the unguarded client** (`cmd/pear/components.go:449`). The target is an external writer's PDS endpoint from its DID document. Any authorized external writer can point pear at internal addresses and is sent a signed space credential.                                                                                                                                                                                                                                                                                                                                                                                                                         | verified                  |
| N3  | **LLM gateway: SSRF with reflection, and key exfiltration.** `NewModelFactory(httpx.NewClient())` (`components.go:420`) with an admin-supplied base URL; upstream error text is returned. `Store.Update` changes `BaseURL` and keeps the stored key (`llmgateway/store.go:324-328`), so the next call sends the org's key to the new host. `mcpgateway` already forbids this with `ErrURLImmutable`.                                                                                                                                                                                                                                                                                        | checked                   |
| N4  | **MCP OAuth callback is not bound to the browser that started it.** `McpOAuthCallback` identifies the member by `state` alone. An attacker starts authorization for their own DID and sends the URL to a victim; the victim's consent stores the victim's upstream tokens under the attacker's grant.                                                                                                                                                                                                                                                                                                                                                                                       | verified (exploit likely) |
| N5  | **`serveCallerPDS` forwards the client's cookies and every other header** to the user's PDS (`pds_forwarding.go:253`).                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      | verified                  |

### 2.3 Jobs, lifecycle and HTTP

| Id  | Finding                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                             | How checked                                               |
| --- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------- |
| J1  | **River shutdown is a hard stop.** `Queue.Run` passes the cancellable context to `client.Start` (`jobs/jobs.go:143`). Without `SoftStopTimeout`, River's work context inherits it, so cancelling is `StopAndCancel`: every in-flight delivery is cancelled on SIGTERM and burns an attempt. The `Stop`/`StopAndCancel` block after it never does anything useful.                                                                                                                                                   | checked; River's behaviour verified in the v0.51.2 source |
| J2  | **HTTP shutdown is unbounded and unordered** (`cmd/pear/main.go:299-350`). `s.Shutdown(context.Background())` has no deadline, so LLM SSE streams hold it until SIGKILL and telemetry never flushes. WebSocket subscribers are hijacked, so they get a TCP reset with no close frame; the "server is shutting down" branch in `spacestream/websocket.go:83-86` is unreachable. HTTP, River and remote sync all stop at once. A clean SIGTERM returns `context.Canceled`, which `main` logs as an error and exits 1. | checked                                                   |
| J3  | **River UI is public and unauthenticated**, mounted at `/riverui` on the main mux behind the global CORS (`main.go:275-280`). Anyone can read job arguments (space URIs, DIDs, webhook endpoints, payloads) and cancel, retry or delete jobs. Deleting `notify_repo_update` jobs silently desyncs authorities.                                                                                                                                                                                                      | checked                                                   |
| J4  | **`notifySpaceUpdate` is not an outbox and can fire before commit.** `Deliverer.notifyWebhooks` lists hooks, then inserts jobs in a detached goroutine (`notify/webhook.go:112-163`). A crash between commit and insert loses the notification; the goroutines are not drained at shutdown. For stores used through `WithTx` (atgrp, perms, spacepolicy), `NotifyWrite` runs before the outer commit, so a job can deliver before the data is visible, and a rolled-back transaction still notifies.                | checked                                                   |
| J5  | **`notifyRepoUpdate` is dropped after about 32 minutes.** `maxAttempts = 8` with 15s doubling backoff (`repoupdate/sender.go:35-40, 127`). The retryable "authority has no such space yet" case (an inbox created at a member's first sign-in) can last days. Nothing observes discarded jobs except the UI.                                                                                                                                                                                                        | verified                                                  |
| J6  | **`httpx.WriteError` can lose `Content-Type: application/json`.** It calls `WriteHeader` and then `WriteJSON` sets the header (`httpx/utils.go:33-36`). Once anything has touched `w.Header()` first (the CORS middleware does for every request with `Origin`; `fail.go` does itself), the later `Set` is dropped. Browser-visible XRPC errors go out untyped.                                                                                                                                                     | checked                                                   |
| J7  | **`WriteServerError` returns `err.Error()` to the client** (`httpx/utils.go:65-72`), and 161 call sites use it.                                                                                                                                                                                                                                                                                                                                                                                                     | checked                                                   |
| J8  | **The logger is installed after components captured the old one** (`main.go:297`). `jobs.New` and `jobs.NewUI` capture `slog.Default()` first, so River logs never reach OTel. `migrate` sets up neither telemetry nor the logger.                                                                                                                                                                                                                                                                                  | verified                                                  |
| J9  | **The `http.Server` has no `ReadHeaderTimeout`**, and no outbound client in the gateway area sets a timeout.                                                                                                                                                                                                                                                                                                                                                                                                        | verified                                                  |

### 2.4 Storage and sync

| Id  | Was | Finding                                                                                                                                                                                                                                                                                                                                                                                                                                                                               | How checked                  |
| --- | --- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------- |
| S1  | new | **`ListEvents` can permanently skip events for a live subscriber.** It runs three statements (records, remote records, deletions) with no shared upper bound (`spaces/events.go:268-360`), and every stream sequences on every wake. Stream A reads records; another stream numbers local records 101 to 104 and a deletion 105; A's later queries see 105, A emits it and moves its cursor past 101 to 104. Stopgap: read the sequence head first and bound all three queries by it. | likely (needs concurrency)   |
| S2  | new | **Revs are not monotonic or unique across instances.** Each `Store` has its own TID clock and takes `clock.Next()` without comparing to the stored head. With clock skew a new rev can sort below the head, so `ListRepoOps(since)` misses the op and the authority drops it as stale. Two instances can also mint the same TID and hit the unique index on `space_records.rev`. Fix under the lock already held: `rev = max(clock.Next(), next after head)`.                         | likely (needs two instances) |
| S3  | S1  | **Incremental sync is wrong when a record changes twice between syncs.** `spaceRecord` keeps only the latest op plus `PrevCid`; remote sync falls back to `getRepo` (`remotesync.go:283-297`).                                                                                                                                                                                                                                                                                        | verified                     |
| S4  | S2  | **One rev per write, not per batch.** `rev := s.clock.Next()` is inside the batch loop in `applyWrites`. The comments now say "one revision", which is false.                                                                                                                                                                                                                                                                                                                         | verified                     |
| S5  | S3  | **The sync cursor is ignored.** `fetch` re-pages by `result.Rev` and uses `page.Cursor` only as a stop flag.                                                                                                                                                                                                                                                                                                                                                                          | verified                     |
| S6  | S5  | **Deleted data is kept.** `DeleteSpace` soft-deletes records and repos; a deleted record's or space's `value_json` is never purged. This is a privacy problem, not only tidiness.                                                                                                                                                                                                                                                                                                     | verified                     |
| S7  | S6  | **`ListSpaces` is one unpaged query**, and writes to remote spaces still insert a writer row with an empty space rev.                                                                                                                                                                                                                                                                                                                                                                 | verified                     |
| S8  | S7  | **`RegisterRemoteWrite` checks only the rev**, not whether a local head exists (`store.go:816-870`).                                                                                                                                                                                                                                                                                                                                                                                  | verified                     |
| S9  | new | **A write racing `DeleteSpace` returns 500**, not `SpaceNotFound`: `applyWrites` checks hosted or remote outside the transaction.                                                                                                                                                                                                                                                                                                                                                     | verified                     |
| S10 | new | **Remote sync has no cross-instance lock.** Two instances can sync the same repo at once and `spaceRemoteSync.Rev` can regress. Its queue is in memory, so a failed sync waits for the 5-minute sweep.                                                                                                                                                                                                                                                                                | verified                     |

### 2.5 Gateway and search

| Id  | Finding                                                                                                                                                                                                                                                                                                                                                                                                                                                                      | How checked                   |
| --- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------- |
| G1  | **MCP `get_blob` reads any blob on the server by CID.** `mcpserver/tools.go:225` checks the caller can read the space they name, then fetches by CID alone. The XRPC handler also requires `BlobReferenced(space, cid)` (`pearserver/space_get_blob.go:45`). The `habitat-blob:` resource has the same hole.                                                                                                                                                                 | checked                       |
| G2  | **Search access goes stale.** The index is the only permission check: `Searcher.search` hydrates hits with no re-check (`search/searcher.go:253-290`). A space's access is recomputed only on a write to the relation collections. Removing a memberspace member, or `SetPolicy` turning off public read, triggers nothing: the removed reader keeps getting full record values from `searchRecords`, `mcp.search` and `get_context`. New members cannot find old documents. | verified                      |
| G3  | **Access-refresh jobs are in memory and never reconciled.** `indexRepo` enqueues the refresh and then saves the cursor (`search/indexer.go:539-565`). A crash in between, or a failed `SetSpaceAccess` (only logged), loses it for good; the sweep compares cursors, never access.                                                                                                                                                                                           | verified                      |
| G4  | **LLM spend is unbounded and unrecorded.** No usage record, quota or rate limit; a 32 MB request body; any member, including a role-less one, can call. `UsageOf(resp)` is computed and discarded.                                                                                                                                                                                                                                                                           | verified                      |
| G5  | **The indexer reads blobs by CID with no space check**, so a record in space A that references space B's blob gets B's text indexed under A. A blob uploaded after its record is skipped and never retried.                                                                                                                                                                                                                                                                  | verified (low exploitability) |
| G6  | **Federated search state is process-local.** A cursor that lands on another instance marks pending backends "interrupted". `Service.Wait()` is never called at shutdown.                                                                                                                                                                                                                                                                                                     | verified                      |
| G7  | **MCP proxy cost.** Every `tools/list` and `tools/call` opens a fresh session per server and re-discovers tools; `ListConnectedServers` walks all the caller's groups to test one. `headerRoundTripper` re-adds `Authorization` on cross-host redirects.                                                                                                                                                                                                                     | verified                      |
| G8  | **Two definitions of member.** Handlers use `IsMember`; `mcpgateway.ListConnectedServers` and `search.reader` use `MemberSpaces`, which needs the member's confirmation.                                                                                                                                                                                                                                                                                                     | verified                      |

### 2.6 Groups and policy

| Id  | Finding                                                                                                                                                                                                                                                                                                                                                                                                                                                              | How checked                               |
| --- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------- |
| GR1 | **A group session is the unrestricted group account on every group-gated handler.** `requireConfigure` and `requireMember` pass the token's subject, which for a group session is the group. `LoadAccess(group, group)` returns `Member` with `scope.All()` (`atgrp/access.go:52-57`). So any member, even one whose roles grant nothing, can call every LLM, MCP and search configure method for the group through a group session (`llm_add_connection.go:33-41`). | checked                                   |
| GR2 | **Anyone can map any email domain to a new org** (A11). A public domain such as gmail.com works: the first signer becomes admin of an org that every address at that domain is admitted to. There is no unmap.                                                                                                                                                                                                                                                       | verified (impact likely)                  |
| GR3 | **FGA tuples are not in the record transaction.** OpenFGA has its own pool, so `WriteRaw` inside `s.db.Transaction` commits independently (`perms/store.go:172-212`). `Lifecycle.Delete` revokes tuples before the outer commit; `manager.putMember` revokes then sets per entry. A failure leaves records and tuples disagreeing, and nothing reconciles them.                                                                                                      | verified                                  |
| GR4 | **`fgastore.Read` reads one page** (`fgastore.go:300-325`; OpenFGA's default page is 50). `UnsafeRevokeAllSpaceRoles` leaves tuples beyond the first page, which grant again if the space URI is recreated. `ListDependentSpaces` truncates, so search access refresh misses spaces. `ListObjects` and `ListUsers` cap silently.                                                                                                                                     | checked (page size from OpenFGA defaults) |
| GR5 | **The FGA model is rewritten on every boot** and no call pins a model id (`fgastore.go:196-203`). During a rolling deploy the old binary evaluates against the new model.                                                                                                                                                                                                                                                                                            | checked                                   |
| GR6 | **`CheckUserHasSpaceRole` walks all the user's groups on every check** (`perms/store.go:434-449`), and OpenFGA caps contextual tuples per request, which would fail checks for users in many groups.                                                                                                                                                                                                                                                                 | verified (cap unverified)                 |

## 3. Authentication and authorization: finish the move to `Caller`

This is the highest-value refactor in pear: it closes A1 to A8 and removes a whole second generation of code.

### 3.1 Where each handler stands

Path N is `p.authn.Authenticate`, a `Caller` question, then `p.fail`. Path O is the old `validator.Request(...).Validate`.

| Group              | Handlers                                                                                                                       | Path | Question                                 | What blocks it                                                                                                                                                                         |
| ------------------ | ------------------------------------------------------------------------------------------------------------------------------ | ---- | ---------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Space reads        | `getRecord`, `listRecords`, `getBlob`, `listBlobs`, `getRepo`, `getLatestCommit`, `listRepoOps`, `listWriters`, `getSpace`     | N    | `ReadSpace`, `ManageSpace(GetSpace)`     | done (#1718)                                                                                                                                                                           |
| Streams and search | `subscribe`, `getSnapshot`, `searchRecords`                                                                                    | O    | none exists                              | Needs "reads as": who, a scope limit, an expiry. `Account` and `GroupSession` do not carry `ExpiresAt`.                                                                                |
| Credentials        | `getDelegationToken`                                                                                                           | O    | none exists                              | Needs a `DelegateRead(space)` question. `ReadSpace` is wrong for accounts reading remote spaces.                                                                                       |
| Writes             | `putRecord`, `createRecord`, `applyWrites`, `deleteRecord`                                                                     | O    | `WriteRepo`                              | `WriteRepo` answers `SpaceNotFound` for spaces hosted elsewhere, which today need only subject == repo. atgrp's write functions take `[]string` scopes; the caller holds `scope.Set`.  |
| Migration          | `clearRecords`, `importRepo`, `importSpaceMeta`, `exportSpaceMeta`                                                             | O    | `WriteRepo`, `ManageSpace`               | Clear and import must go through the group write path.                                                                                                                                 |
| Lifecycle          | `createSpace`, `updateSpace`, `deleteSpace`, `removeWriter`                                                                    | O    | `ManageSpace(op)`                        | The atgrp signature, as above.                                                                                                                                                         |
| Memberspace        | `putMembers`, `removeMembers`, `listMembers`                                                                                   | O    | `ManageSpace(ManageMembers)`             | none                                                                                                                                                                                   |
| Relationship       | 9 handlers                                                                                                                     | O    | `HoldRole`                               | `SpaceCredential.HoldRole` refuses everything, but `listRelations` accepts space credentials today.                                                                                    |
| Group-gated        | `mcp.*` (8), `llm.*` (6), search config (3), `getProfiles`                                                                     | O    | `GroupMember`, `GroupMethod`             | `fail` maps a denial to 400 `SpaceNotFound`; these answer 401 today. `GroupSession.GroupMember` passes for its own group, so per-member handlers would start admitting group sessions. |
| Authenticate only  | `getSession`, `listSpaces`, `uploadBlob`, `createGroup`, `requestJoin`, `leaveGroup`, `notifyWrite`, `notifyCredentialRevoked` | O    | `Subject()`                              | none                                                                                                                                                                                   |
| Outside pearserver | `forwarding` (2), `identity/server.go`, `mcpserver`                                                                            | O    | `Subject()`; a new service-auth question | none                                                                                                                                                                                   |

### 3.2 Additions to `Caller`

Three questions are missing. Each is a method every credential type must answer.

```go
type Caller interface {
	// existing: ReadSpace, WriteRepo, ManageSpace, HoldRole, GroupMember, GroupMethod, Subject, AsGroupSession

	// DelegateRead reports whether the caller may hand a host a credential
	// to read space on its behalf. A group session: its authorizer is still
	// a member and its permissions allow reading the whole space.
	DelegateRead(ctx context.Context, space SpaceURI) error

	// Reads says what a long-lived read (subscribe, snapshot, search) runs
	// as: whose access, limited to what, until when.
	Reads(ctx context.Context) (ReadGrant, error)

	// MintServiceAuth reports whether the caller may have pear sign service
	// auth for aud and lxm. A group session answers from its authorizer's
	// roles and its rpc scopes.
	MintServiceAuth(ctx context.Context, aud syntax.DID, lxm syntax.NSID) error
}
```

Two rules need a decision recorded in code rather than a new method:

- **Per-member endpoints refuse group sessions.** `llm.*`, `mcp.*` and search act on a member's state. They take service auth only, signed for the member by their PDS; a call signed as the group fails `GroupMethod` because a group holds no role in itself (step 6).
- **`SpaceCredential.HoldRole(reader)` equals `ReadSpace`**, so `listRelations` keeps working with a space credential.

### 3.3 Order

Each step is one PR, with real `Caller` tests replacing the success validator for the handlers it moves.

1. **Outside pearserver** (forwarding, identity, mcpserver through a `VerifyToken` on the OAuth verifier). No behaviour change.
2. **Add `DelegateRead` and `Reads`; move `getDelegationToken`, `subscribe`, `getSnapshot`, `searchRecords`.** Closes A1 and the stream half of A6. A2 is not fixed at login: a group may sign in for identity alone, and a session that carries no access is refused by each action instead (decided on #1803).
3. **Lifecycle, memberspace, `removeWriter`, export and import meta** through `ManageSpace`. Change atgrp's `*As` functions to take `scope.Set`. Closes A5. Make `importSpaceMeta` one transaction (A13).
4. **Writes, clear and import** through `WriteRepo`, with one explicit rule for spaces hosted elsewhere: a space with no row here has no policy to ask, so the caller is checked alone (own repo; a group only through a session, held to its authorizer's roles). Deletes ask `RemoveFromRepo` instead, which skips the space's policy, so an account can still take its records out of a space it can no longer write. The write guard takes the caller and checks a group session's writes record by record in the group's `org.atgrp.policy` spaces and in spaces of another authority (an inbox, a space hosted elsewhere). In the group's own spaces under another policy it is held to `WriteRepo` alone (may it write in the space at all), because the app's group token (`network.habitat.authGroup`) does not name every collection it writes there, `network.habitat.docs.info` for one: checking each collection there needs the permission set extended and published first. A group session's clear runs as the deletes it stands for, and a group session does not import. Closes A3 and A8.
5. **Relationship** through `HoldRole`. A space credential stands for the reader role on its own space, so `listRelations` keeps taking one. `deleteRelation` follows the rule for granting: only an owner removes a relation that grants ownership (A10). Service auth for a group's DID is still taken here: the app calls these methods as the group through Atproto-Proxy, so until the signing checks the session (A4, step 6) the receiver cannot refuse it without breaking doc sharing.
6. **Group-gated handlers** through `GroupMethod`; add `MintServiceAuth` and ask it in the two service-auth minters. The `mcp.*`, `llm.*` and search config methods take service auth only: they are served by the group's host and called by a member through their own PDS, so the member's session is checked where the token is signed (`Account.MintServiceAuth`, its `rpc:` scope once account scopes are enforced). Who may call a group's methods is always decided the same way, by the `rpc:` permissions of the caller's roles: the member role grants the methods that use what a group has configured and the relationship methods, the admin role those and the configuration methods, and a migration gives existing groups' roles the same. A call signed as the group is refused, since a group holds no role in itself, so a group's session never uses a per-member endpoint and the app's group scope needs no `llm.*` or `search.*` methods. Pear signs as a group only for a method both the session's token and its authorizer's current roles allow, which closes A4; a group session issued before its roles granted the relationship methods holds no scope for them and must be authorized again. The OpenAI-format `/llm/{org}/v1` endpoints are not XRPC methods and cannot carry service auth, so they still take the member's OAuth session as the API key, ask only for membership, and refuse a group's session. `getServiceAuth` refuses an `exp` in the past. A7 is closed for the XRPC methods; `/mcp` still reads only the token's subject.
7. **Move the last handlers and delete the old path.** `getSession`, `listSpaces`, `requestJoin`, `leaveGroup` and `notifyCredentialsRevoked` act only on the calling account, so they authenticate and read `Subject`. `notifyRepoUpdate` asks `WriteRepo`, so a group's DID is refused there as it is for any write, and a repo other than the caller's is an invalid request before the space is consulted. Gone: the request validator and its options, the `Validator` and `Method` interfaces, the response-writing `Validate` of service auth and space credentials, `writeVerifyError`, `annotateSpan`, the stub and success validators, `App.Validator`. Still there: `OAuthServer.Validate` and `ValidateRaw` (with the `scopes ...string` parameter and `CredentialInfo`), which serve `listConnectedApps` and the OAuth server's own tests, and `rejectionKind`, which `authnhttp` answers by.

### 3.4 End state of `authn`

One job: `Authenticator`, `Verifier`, `Caller` and its four files, `Access`, the sentinels.

- Rename `ValidatorMethod` to `Method`: `authn.OAuth`, `authn.ServiceAuth`, `authn.SpaceCredential`.
- Move minting, verifying and revoking space credentials and delegation tokens into one `spacecred` package. Today minting is in `utils/jwt.go`, verification in `authn`, revocation in `authn`.
- `authn` stops importing `httpx` once the validator's response writing is gone.

### 3.5 One error table

`fail` exists but only the nine migrated handlers use it. Authorization errors are still written directly in at least eight places with four different status codes: `group_auth.go:40,68` (401), `space_notify_credential_revoked.go:38` (401), `atgrp_guard.go:49,76` (403), `relationship_helpers.go:54-60` (400), `space_migration.go:228` (403), `llm_openai.go:86` (OpenAI-format 403), and per-handler `ErrWriteForbidden` switches.

- Give `authn` a second denial sentinel for group questions so `fail` answers 403 for them and keeps 400 `SpaceNotFound` for space questions.
- Add the atgrp and spaces store errors as rows. `writeAtgrpError`, `writePolicyError` and the `writeRecords` switch collapse into the table.
- `fail` uses no receiver field; make it a plain function.
- A 500 returns a generic message; the error goes to the log once, in `fail` (J7, and the house rule "handle or return, not both": the `httpx.Write*` helpers currently log and respond).

### 3.6 Handler shape and pearserver layout

Migrated handlers are uniform: decode, parse, authenticate, ask, act, respond. Unmigrated ones vary (30 authenticate first, 20 decode first; two do database work before authenticating). Two small helpers are worth having because they hide no authorization: `decodeJSON(w, r, &in) bool` and `decodeQuery`. Do not add one that combines authenticate and ask.

Keep pearserver as one package. A per-namespace package split would force exporting test utilities and shared helpers for little gain. Split the struct instead:

```go
type spaceAPI struct{ authn *authn.Authenticator; spaces *spaces.Store; ... }
type groupAPI struct{ ... }
type relationshipAPI struct{ ... }
type mcpAPI struct{ ... }
type llmAPI struct{ ... }
type searchAPI struct{ ... }

func (a *spaceAPI) register(r *mux.Router) // pins the HTTP method of each route
```

`server.go` composes them. `PearServer` has 33 fields today and only six of 66 routes pin a method. `mcp` and `llm` (about 1.3k lines, with their own error format and an OAuth callback) are the only candidates for their own package later.

### 3.7 oauthserver

3.5k lines, and `oauth_server.go` alone is 1,159.

- Split the file: `authorize.go`, `token.go`, `consent.go`, `group_signin.go`. Rename `HandleOpensocial` and `/oauth/opensocial`; the name is a leftover.
- Move `ListConnectedApps`, an XRPC handler that queries `storage.db` directly (`oauth_server.go:1024`), to pearserver over a store method.
- Pull resource-side verification (`CanHandle`, `Validate`, `Authenticate`, `ValidateRaw`) into a small `TokenVerifier`, so `authn` wiring does not need the whole server.
- One handle validator. `validGroupHandle` (`group_create.go:332`) and `handleLabelRegex` (`pearserver/group_helpers.go:21`) accept different sets; put one in `atgrp`.

## 4. Background work on River

### 4.1 What is durable today

| Work                                                       | Enqueued                              | Durable              | Problem                                  |
| ---------------------------------------------------------- | ------------------------------------- | -------------------- | ---------------------------------------- |
| `notifyRepoUpdate` (tell a remote authority about a write) | `InsertTx` in the write's transaction | yes, on both drivers | J5 only                                  |
| `notifySpaceUpdate` (webhooks for hosted spaces)           | goroutine after `NotifyWrite`         | no                   | J4                                       |
| Remote sync (pull external writers' records)               | in-memory queue plus 5-minute sweep   | no                   | S10, N2                                  |
| Search indexing and access refresh                         | in-memory queue plus 5-minute sweep   | no                   | G3, and it can be notified before commit |
| Stream wake (`Broadcaster`)                                | in-process, plus a 2s poll            | n/a                  | the poll hides early wakes               |

### 4.2 One outbox on the spaces store

Replace `RepoUpdateQueue` and the durable half of the seven-argument `Notifier` with one interface the store calls inside its transaction. `cmd/pear` implements it over `jobs.Queue`.

```go
package spaces

// Outbox records, in the write's transaction, the work a committed write
// owes the rest of the system.
type Outbox interface {
	// A repo kept here in a space hosted elsewhere moved to rev.
	RepoUpdated(ctx context.Context, tx *gorm.DB, space SpaceURI, repo syntax.DID, rev syntax.TID) error
	// A space hosted here changed: one fan-out job.
	SpaceChanged(ctx context.Context, tx *gorm.DB, space SpaceURI, change SpaceChange) error
	// An external writer's repo in a space hosted here is behind.
	RemoteWriterAdvanced(ctx context.Context, tx *gorm.DB, space SpaceURI, repo syntax.DID) error
}
```

- The `space_changed` worker lists webhooks and inserts one `notify_space_update` job per endpoint with `InsertMany`. It also enqueues `index_repo` and `refresh_access` for search.
- In-process wakes (`Broadcaster`, any nudge) become a single `func()` called after commit. That removes `spaces.Notifiers` and the six empty-argument methods on `Broadcaster`.
- This deletes the `Deliverer` goroutine and wait group, the webhook listing in the write path, the remote-sync queue (`order`, `pending`, `wake`, the sweep; about 120 lines) and the indexer queue (about 250 lines).
- It fixes J4, S10, G3 and the notify-before-commit problem in one move.

### 4.3 Split `remotesync`

It fuses a sync client with queueing. Split it:

- `spacesync.Client{ListRepoOps, GetRepo}`: database-free, with MAC verification and real cursor paging (fixes S5). About 250 lines. It takes `httpx.NewPublicClient` with redirects refused (fixes N2).
- A River worker `remote_sync{space, repo}`, about 60 lines. Unique by arguments is safe here because the worker re-reads "behind" at its end and re-enqueues. A River periodic job is the backstop that replaces the sweep ticker.

### 4.4 Using River canonically

What is right already: one client; workers registered after construction to break the dependency cycle; arguments carry `Kind` and `InsertOpts`; `JobCancel` for permanent failures; per-worker timeouts; River's migrations run after goose in `pear migrate`; insert-only clients in tasks. Per-write jobs with a "superseded if rev is not head" check are the right choice over unique jobs for `notifyRepoUpdate`.

What to change:

- **Shutdown** (J1). Set `SoftStopTimeout` in the config, then `Start(ctx)` and wait on `client.Stopped()`. That deletes the dead `Stop`/`StopAndCancel` block.
- **Retries** (J5). Use River's default policy (25 attempts, about three weeks) or `JobSnooze` for "not there yet". Add an `ErrorHandler` and a metric for discarded jobs.
- **Queues.** One default queue with 50 workers shares concurrency between webhook fan-out, repo updates and (soon) sync and indexing. Give remote sync and indexing their own queues with a low `MaxWorkers`.
- **Tests.** Use `rivertest.NewWorker` and `rivertest.RequireInsertedTx` in place of polling a live queue.
- **Periodic jobs.** None yet. The remote-sync sweep, the search reconciler, keyval expiry and pruning old ops and events (section 5) all belong here.
- **Observability.** Add River's otel middleware and pass the installed logger (J8).
- **The UI** (J3). Serve it on a separate admin listener or behind an operator credential, off by default.
- **Postgres wake-ups.** `riverdatabasesql.NewWithPgxListener` exists in v0.51.2; the comment in `jobs.go` that neither driver gets LISTEN is wrong for SQLite too.
- **Small.** `Queue.workerCount` and its "no workers" branch are dead in pear. On SQLite, River recommends `SetMaxOpenConns(1)`.

## 5. Spaces storage

`internal/spaces` is about 3.9k lines; `store.go` is 1,929. One `applyWrites` under the repo advisory lock (#1705) is right and stays.

### 5.1 An oplog and one event table

This is still the best end state, and River makes its upkeep easy.

- **`space_ops(space, repo, rev, idx, collection, rkey, cid, prev)`**, append-only, written in `applyWrites` with one rev per batch. `space_records` becomes current state only and is hard-deleted. This fixes S3, S4, S5 (the cursor is `rev/idx`) and S6, and removes the rebuild-from-records fallback (`loadRepoHashForWrite`) as a normal path. It also removes the unique index that S2 can hit.
- **`space_events(seq, kind, space, repo, ...)`**, one table numbered by the existing counter-row sequencer. `ListEvents` becomes one query, which fixes S1 structurally and deletes the three-way merge (about 150 lines). `spaceRemoteRecord` shrinks to a value cache.
- Run the sequencer once per write wake, not once per stream.
- Local values are JSON and remote values are CBOR today. Store CBOR for both.
- Pruning old ops and events is a River periodic job.

Risk is high: it needs a data migration. The S1 stopgap (bound all three queries by the sequence head) and the S2 fix (`max(clock, head)`) are small and should go first.

### 5.2 Split `store.go` without changing behaviour

`records.go`, `writes.go`, `writers.go`, `spaces.go`, `oplog.go`, with each model next to its users. Extract a `spaceWhere(uri)` scope: the `owner = ? AND type = ? AND skey = ?` triple is written by hand about eight times.

### 5.3 Keep

`spacecommit` is clean. The counter-row sequencer with `SKIP LOCKED` is right. Dialect divergence in this area is small: `lockRepo` and the locking clauses only.

## 6. Groups and policy

`internal/atgrp` is 2,620 lines with 34 exported `Store` methods. `internal/spacepolicy` is 2,152 lines: `Policy`, `Config` and `Hooks`, a `Registry`, the `Enforcer`, `Lifecycle`, and five kinds (`personalspace`, `memberspace`, `managedspace`, `relationspace`, `atgrp`). The dispatch is clean and the five kinds stay.

### 6.1 One entry type for acting as a group

`guard.go` repeats an `(authorizer, scopes)` preamble in four functions, and pearserver reads `cred.Authorizer` in four more places. Give atgrp one type that is resolved once:

```go
package atgrp

// Session is a group session: the group, the member who authorized it, and
// the scopes its token carries.
type Session struct {
	Group, Authorizer syntax.DID
	Token             scope.Set
}

// Authorize loads the authorizer's membership and live roles once.
func (g *Groups) Authorize(ctx context.Context, tx *gorm.DB, s Session) (Actor, error)

// Can reports whether token ∩ live roles allows op in space.
func (a Actor) Can(space SpaceURI, op Op) bool

func (g *Groups) ApplyWrites(ctx context.Context, s Session, space SpaceURI, writes []Write) error
// likewise CreateSpace, UpdatePolicy, DeleteSpace, Invite, Eject
```

`authn.GroupSession` builds a `Session`; nothing else constructs one. This removes `guardAtgrpWrites`, `writeAtgrpError`, `group_auth.go`, and the overlap between `SessionPermissions` and `AuthorizeGroupScopes`: roughly 300 lines. It is the atgrp half of section 3.3 steps 3 and 4.

Make `LoadAccess` return an error when `actor == group` (GR1). A group is never its own member.

### 6.2 One pass over group writes

`guard.go:31-43` is still authorize, apply, then `ValidateGroupWriteResult`. Replace it with one pass: load `{roles map[RoleID]Role, members map[DID]Membership, policies}` once per `WithGroupTx`, fold the writes into it, check role-in-use and last-admin on the result, then apply.

- Deletes `GroupWritePlan`, `ValidateGroupWriteResult`, `createdRoles`, `checkDeletedRoles`, and both N+1 loops (`hasRecoveryMember` at `store.go:487-518`, `reconcileSpaceWriters` at `spaces.go:205-225`).
- `AuthorizePersonalRecordWrites` resolves puts outside the write transaction (`writes.go:160`); the single pass moves it inside.

### 6.3 Pure rules, typed values

- Put the pure rules (`access.go`, `policy.go`, the role and membership checks) in `atgrp/rbac`, with no `*Store`. They match the spec's "Writing as the Group Account" and should be restructured, not rewritten.
- Roles are `[]string` in atgrp; `RoleID` exists only in `spacepolicy/atgrp` and is converted at `access.go:38-41`. Move `RoleID` to `rbac` and have `spacepolicy/atgrp` import it. That reverses today's `atgrp` → `spacepolicy/atgrp` import, which exists for one interface.
- `decodeRecord` round-trips through JSON (`store.go:451`) and invites are walked by hand (`invite.go:54-88`). Decode CBOR straight into the generated types.

End state: `rbac/` (pure), `records.go`, `groups.go` (create, join, leave, admit, session operations), `oauth.go`, `habitat.go`. About ten exported methods and about 600 lines removed. Six `Store` methods are used only by tests and ten only inside the package; unexport or move them first.

### 6.4 One policy representation

atgrp policy validation exists three times: `spaces/policy.go:105-150`, `spacepolicy/atgrp.Parse` and `atgrp/policy.go`. `spaces.Policy` and `spacepolicy.Config` both exist, and `ErrSpaceAlreadyExists` is defined twice with both checked.

- `spaces` stores `$type` plus raw JSON and nothing else. Delete `spaces.Policy`, `ParsePolicy`, `AtgrpGrant`, `SetGroupSpacePolicy` and the duplicate sentinels: about 250 of 344 lines in `spaces/policy.go`.
- Move index sync, publishing the policy record and writer reconciliation into `spacepolicy/atgrp`'s `Apply` and `Discard` hooks. Every group space then goes through `Lifecycle`; the memberspace seed (`atgrp/spaces.go:59-66`) goes, and so do the `PolicyAtgrp` branches in `space_policy.go:160-178`, `space_delete_space.go:57-67` and `space_create_space.go:75-90`.
- Fold `policies/` (92 lines of glue) into the composition root.

### 6.5 relationspace: records are the truth, tuples follow

relationspace stays. Three robustness problems are in how tuples are kept, not in the model.

- **Tuples are not in the record transaction** (GR3). Add an idempotent `SyncSpace(space)` that diffs relation records against tuples and runs after commit as a River job. Keep revokes fail-closed.
- **Paging** (GR4). Loop on the continuation token in `fgastore.Read`.
- **Model versions** (GR5). Write the model only when it differs from the latest, store its id, and pass it on every call.

Also: make `perms.Store` a concrete type (it is a 13-method interface with one implementation, and `CheckUserHasSpaceRole` is redeclared as an interface in four packages); move the owner rules for set and delete into it (A10); apply group contextual tuples in the list calls, which skip them today (`perms/store.go:482-545`).

**Decide the memberspace mirror.** `manager.putMember` writes userRelation records and tuples for every memberspace member, only so a memberspace can be the subject of a spaceRelation and relationship endpoints can list its members. If that is not wanted, delete the mirror, `BackfillMembers`, `Manager.IsMember` and one call in `space_migration.go:271`: about 150 lines and one consistency hazard.

### 6.6 Gaps against Atmosphere Groups

- **Eject.** A group session may update a membership but not delete it (`atgrp/writes.go:443-448`), so a member cannot be removed. The spec has eject with credential revocation and a moderation entry.
- **Leave and role loss do not revoke space credentials.** `Leave` only reconciles writers (`join.go:66-77`); the reference group host revokes (`member_writes.rs:400-426`).
- **A new space's initial policy is unchecked.** `CreateSpaceAs` never calls `ValidatePolicyChange` and does not check that granted roles exist (`atgrp/guard.go:129-170`); the reference runs `checked_policy`.
- **`org.atgrp.declaration` is never written.**
- **Join requests, moderation and labels are not offered**; a `joinPolicy` other than `invite` is refused.
- **Group migration is impossible**: `importSpaceMeta` refuses atgrp policies and configuration spaces.
- **Email-domain orgs start with no admin membership**, where the spec gives the creator one.
- **`AllowsMethod` checks `aud=*` only** (`habitat.go:48`), so a role granting a method for this host's own audience is refused.
- **Sign-in recreates a missing membership** (`login/router.go:88` → `store.go:320-339`), which undoes a removal.

### 6.7 Small packages

Keep `star` (a leaf codec used by `spaces`) and `hive`. Move `decisions` under `mcpserver`, its only user. `hive`, `emaildomain` and `identity/email*` together are "identities pear mints"; fold them under one package when `identity` is split (8.7).

## 7. Gateway and search

About 11k lines across eight packages, first audited here.

### 7.1 Two trees instead of eight packages

```
internal/mcp/gateway        store, upstream OAuth, token vault, sessions
internal/mcp/server         the /mcp endpoint; takes authn.Caller, not a DID
internal/llm                store, providers, OpenAI wire types and SSE (out of pearserver/llm_openai.go)
internal/search             types, Searcher
internal/search/index       Meilisearch, Indexer, Reindexer, blob text
internal/search/federated   fedsearch and its record and MCP backends
```

- Fold `reranker` (92 lines) into `federated`, declared at the consumer. Fold `searchconfig` (147 lines) into `search`.
- Move `search/backend.go` and `mcpsearch` under `federated`, so `search` stops importing `fedsearch`.
- `mcpgateway.Store` is a producer-side interface with one implementation. Make it a concrete `*Store`; delete the `Store`, `ServerConfig` and `MemberConnections` interfaces; keep only the consumer-side `ConnectedServers` in the server. Replace `OrgMemberships.MemberSpaces` with `IsMember` (fixes G8).

### 7.2 Indexing on River

Three unique-keyed jobs enqueued through the outbox (section 4.2): `IndexRepo{space, repo}`, `RefreshAccess{space}`, `DeleteSpace{space}`. Keep cursors, and keep the sweep as a rare reconciler that also reconciles access. This fixes G3 and gives retries and visibility. Refresh access on any reserved-collection write and on policy or member changes, and re-authorize the distinct spaces of each result page before returning values (G2).

### 7.3 One reader for records and blobs

`pearserver` and `mcpserver` each read records and blobs with their own checks, and the MCP one is missing a check (G1). One `ReadBlob(ctx, caller, space, cid)` that includes the reference check, used by both and by the indexer (G5).

### 7.4 mcpserver duplication

- One `callerOf(ctx)` in place of six copies of the token-info block.
- One path for calling a connected tool; the proxy middleware and `call_tool` both reimplement the lookup.
- Cache the tool list per member and server for a short TTL (G7).
- `callToolHandler` does `res.(*mcp.CallToolResult)` on a function that could return the concrete type (the house rule on type assertions).

### 7.5 Federated search: decide whether it is stateful

If pear runs on more than one instance, drop the handle map and background continuation: run backends within the request and persist only finished pages. That removes `version`, `persisted`, three mutexes and `sweep` (about 300 lines). Otherwise document single-instance and call `Wait()` at shutdown (G6).

### 7.6 LLM gateway

- Public client by default, with an explicit flag for a local Ollama (N3).
- Require a new key when the base URL changes (N3).
- Record org, member, connection and tokens per call; add a quota or rate limit (G4).
- `writeUpstreamError` matches the string "context canceled"; use `errors.Is`.

### 7.7 Small shared pieces

Three near-identical `truncate` functions, two absolute-URL validators plus `mcpsearch.CanonicalURL`, and two `IsConfigError` lists. Replace the lists with a typed `ConfigError` tested with `errors.As`.

## 8. Process: wiring, lifecycle, layout

### 8.1 One composition root

Construction is spread over `cmd/pear/components.go` (`setupComponents`, 572 lines), `internal/pearapp` (a 41-field bag with a 41-positional-argument `New`) and constructors that build their own dependencies (`NewProvisioner` and `NewPublisher` are each built twice).

- **Delete `pearapp`.** `pearserver.New(pearserver.Deps{...})` takes a struct literal; the test server already builds one.
- `cmd/pear` keeps a private `app` with `Run(ctx)` and `Close()`.
- Split `setupComponents` into `openStorage`, `buildIdentity`, `buildSpaces`, `buildAuth`, `buildSearch`.
- Move every route into `pearserver/routes.go`; two pearserver routes and the identity routes are registered in `main.go` today. `main.go` becomes middleware and lifecycle, about 120 lines.
- **`migrate` and tasks get a narrow `openStorage`.** Today they build the whole app, so a migration needs a reachable Meilisearch, parsed OAuth secrets, a blob bucket and FGA. `keyval.New` carries a special case for its table not existing yet because of this.

### 8.2 Lifecycle

One small type in `cmd/pear`, and an explicit order (fixes J1, J2):

```go
type service interface{ Run(ctx context.Context) error }
```

1. Stop accepting connections.
2. Cancel a `BaseContext` so SSE and WebSocket streams end with a close frame.
3. `Shutdown` with a deadline of about 20s.
4. Stop River softly (`SoftStopTimeout`).
5. Stop the syncers; drain federated search.
6. Close the database pool. Nothing closes it today.
7. Flush telemetry with a deadline.

A clean SIGTERM exits 0. Install the logger before constructing anything that captures it (J8).

### 8.3 Modules and migrations

- **`cmd/pear` is its own Go module in a cycle with the root.** The root requires `cmd/pear` at an October pseudo-version, `cmd/pear` requires the root, and `internal/*` tests import `cmd/pear/testutil` and `cmd/pear/migrations`. It resolves only through `go.work`. Fold `cmd/pear` into the root module.
- Move migrations to `internal/migrations` and `NewPearDB` to `internal/migrations/migrationstest`.
- **Migrations read dependencies from `ctx.Value`** (`migrations/migrations.go:62,97`), against the house rule. Replace with `func Register(deps Deps) []*goose.Migration`; `db.Up` already accepts Go migrations.
- `migrate` runs `BackfillMembers` every time. Make it a one-off task or a versioned migration.

### 8.4 Database

- Only four runtime dialect branches remain: the atgrp advisory lock (which tests `tx.Name() == "postgres"` instead of `db.DialectOf`), the keyval sweep, the River driver and the migration directories. That is small enough to keep.
- **SQLite tests do not run the real migrations.** `internal/db/testutil.NewDB` uses AutoMigrate, so store tests can pass on a schema production never has. Use the real SQLite migrations.
- There is no transaction helper: 27 `.Transaction(` calls across 12 files, each store with its own `WithTx`. Either is fine; delete the unused `db.Store[T]` interface.
- `perms/store.go` opens five transactions without `WithContext(ctx)`.
- One `pds_cred_encrypt_key` keys keyval, mcpgateway and llmgateway. Derive a key per use.

### 8.5 Config

- `--profile` writes to `profiles`, which nothing reads, so `dev.yaml` and `prod.yaml` are inert. `--service_name` is never read. Delete them.
- `NewTestHive` and `NewTestDirectory` are on the production path (`components.go:149-163`) and passthrough login is unconditional (`:194`). Put them behind an explicit `--dev_identities` flag, as the house rule on explicit config asks.

### 8.6 httpx and forwarding

- **One writer.** `WriteJSON(w, status, v)` sets the header before `WriteHeader` (J6); `WriteError(w, status, name, msg)`. Delete the `utils/http.go` writers (`LogAndHTTPError`, 15 uses, never sets a content type).
- **One outbound proxy core** in `forwarding`: `forward(w, r, target, client, auth)` with the shared header allowlists and failure mapping `serviceProxy` already has. `PDSForwarding` becomes two thin callers. About 150 lines removed; fixes N1 and N5. Add `X-Content-Type-Options: nosniff` and a sandboxing CSP on proxied responses.
- **Client policy.** `httpx.NewPublicClient` is the default and has timeouts. Rename `NewClient` to `NewTrustedClient` and use it only for operator-configured URLs (Meilisearch, the reranker, PLC).

### 8.7 Package layout

Keep `internal/` flat. The problems are a few grab-bags and a few wrong edges, not the overall shape.

**Dissolve the grab-bags.**

| Package       | What to do                                                                                                                                                                                                                                           |
| ------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `utils` (331) | `Opt`/`ResolveOptions` (46 uses): per-package `type Option func(*config)`. `jwt.go`: service auth to `authn`, space credentials and delegation tokens to `spacecred`. `RandomNonce` to `encrypt`. `bsky.go` to pearserver. `http.go` deleted by 8.6. |
| `error` (11)  | `ErrUnauthorized` to `mcpserver`; delete the package.                                                                                                                                                                                                |
| `types` (6)   | No importers; delete.                                                                                                                                                                                                                                |
| `log` (85)    | Merge into `telemetry` as `telemetry.NewLogger`.                                                                                                                                                                                                     |

**Remove the surprising edges.**

- `db` imports `utils` only for `Opt`.
- `did` (a document builder) imports `httpx`.
- `identity` imports `forwarding` and `authn` because it serves HTTP. Split it: directories (`plc`, `wrapped`, `email`) into `internal/directory`; test identities into `internal/devidentity`; the HTTP handlers into pearserver.
- `authn` imports `httpx`; gone with the validator.
- `internal/*` imports `cmd/pear/testutil`; gone with 8.3.

**Tests.** One `internal/dbtest` with `SQLite(t)` and `Postgres(t)`; `keyvaltest/pg.go` and `cmd/pear/pear_test.go` duplicate the container code. Skip, rather than fail, when Docker is absent and `HABITAT_TEST_PGURL` is unset. Rename `testutil` packages to `<pkg>test`; three already are.

## 9. Deletions available now

Each was checked by grep for users.

- `internal/types`.
- `internal/syntax/habitat_uri.go` (172 lines) and `clique.go` (82), with their tests.
- `error.ErrNoSettingCliques`, `utils.FetchFollowers`, `utils/poll_notifier.go`, `log.WithLevel`.
- `--profile` with `dev.yaml` and `prod.yaml`; `--service_name`.
- `db.Store[T]`.
- The `.WithContext(ctx)` at five constructor call sites in `components.go`.
- The `scopes ...string` parameter on `Validate` and `ValidateRaw`; no caller passes one.
- `AtprotoServiceAuthMethod.ValidateRaw`: validates with no audience and no method, and has no caller.
- `p.groups == nil` branches and the `isMember` wrapper in `group_auth.go`; groups are always wired.
- `search.WithEveryoneOrg`, `Searcher.everyone`, `Query.Also`, `Scope`, `scopeFilter`: `components.go` passes only `WithCollections`. Confirm ragbench is the only other user.
- `jobs.Queue.workerCount` and its branch; the `Stop`/`StopAndCancel` block once `SoftStopTimeout` is set.
- The orphan `retry_at` comment in `notify/store.go:135-136`.
- Stale comments: "one revision" on `applyWrites` and `ImportRepo`; `space_apply_writes.go:20-22`; reserved-collection messages that name only relationship endpoints.
- `network.habitat.group.createGroup` (handler, lexicon, generated API): no caller in `typescript/` or `e2e/`, and its own comment calls it a stand-in for `prompt=create`, which has landed.
- atgrp: `JoinPolicyOpen`, `JoinPolicyApproval`, `ErrInvalidJoinPolicy` and `CreateGroupInput.JoinPolicy` (no caller sets it); the six test-only `Store` methods (move to test helpers); `syncIndex`'s `ErrRecordNotFound` branch.
- fgastore: the `organization` type with its relations, `OrgObjectKey`, `OrgMemberUsersetString`, `Store.Write` and `Store.Delete`. Check that no tuples of the type are stored before dropping it from the model.
- Legacy naming: `HandleOpensocial`, `opensocialPath`, the `/oauth/opensocial` route, pear-pages `routes/login/opensocial.tsx`, and lexicon descriptions that still say "opensocial".
- Once run everywhere: `BackfillMembers` on every start, and the bodies of migrations `20261202230000_delete_legacy_groups` and `20261202030000_copy_search_config`.
- `spacepolicy.HostedAuthorities`' host-DID branch (`authorities.go:49-56`), once no space created under the host DID remains in production.
- `pkg/oauthclient` has no importer in the repo. Confirm it is not an external SDK first.

## 10. Order of work

Small PRs, security first. Items in one step are independent of each other.

1. **Stop the open holes.** N1 with the shared forward core; N2 and N3 by switching clients; J3 (River UI off the public mux); G1 (blob reference check); J6 (content type).
2. **Group sessions.** Refuse `actor == group` in `LoadAccess` (GR1); then section 3.3 steps 1 and 2 (`DelegateRead`, `Reads`). Closes A1, GR1 and most of A6. A2 closes with the last handler moved to `Caller`.
3. **Shutdown and logging.** J1, J2, J8, J9; section 8.2.
4. **The outbox.** Section 4.2, then 4.3 (remote sync on River) and 7.2 (indexing on River). Fix J5 while there.
5. **Rest of the `Caller` migration.** Section 3.3 steps 3 to 7, then 3.5 and 3.6.
6. **Storage stopgaps**, S1 and S2; then the oplog and event table (5.1) as its own project.
7. **Composition root.** Deletions (section 9), the `utils` split, `pearapp` removal, the module fold and migrations move, the `identity` split, test helpers.
8. **Groups.** One policy representation (6.4), the single write pass and `rbac` (6.2, 6.3), tuple reconciliation (6.5), then the spec gaps (6.6), eject first.
9. **Gateway and search layout** (7.1, 7.4, 7.5) and LLM accounting (G4).

## 11. Keep

- `Caller` as methods per credential type; `Access` denying unbound literals; `Authenticate` writing nothing; `fail` as a commented table.
- Service-auth verification with named refusals; space-credential key binding and audience check; single-use delegation tokens; the login hop and proof cookies that bind consent to the authenticated account.
- `scope`, `httpsig`, `clientmetadata`, `login.Router` as they are.
- One `applyWrites` with `planWrites` under the repo advisory lock; `InsertTx` for `notifyRepoUpdate` with the superseded-rev check; the counter-row sequencer; `spacecommit`.
- `jobs` as a thin wrapper with late `AddWorker`; River migrations after goose.
- `httpx.NewPublicClient` and its dial-time guard; `serviceProxy`'s header allowlists.
- The MCP OAuth client: PKCE S256, the RFC 9207 issuer check, the resource parameter, state consumed before exchange, the generation binding, singleflight refresh. Server names restricted so `server:tool` is unambiguous.
- Indexer design points: cursor saved after the index write, rev-guarded `Put`, role principals resolved at query time, `Reindexer` with an atomic swap.
- `WithGroupTx` serialization; the anti-escalation rules in atgrp's writes and policy checks; `Provisioner.CreateGroup` as one transaction; invite consumption by swap-CID inside the join transaction.
- `spacepolicy`'s `Policy`, `Config`, `Hooks`, `Registry`, `Enforcer` and `Lifecycle`; the five policy kinds.
- `perms` deterministic rkeys and records-as-truth; `star`.
- Atlas plus goose per-dialect migrations; `keyval` namespacing with the encrypted wrapper.
- slog use: every call is a `*Context` call with a single `"err"` key; `spaces.*` span naming.

## 12. Open decisions

1. **Should pear require an admin (or a role with space reads) to complete a group login**, not just the app? Today any member can; section 3.3 step 2 at least refuses a login that grants nothing.
2. **May a group session call per-member endpoints** (`llm.*`, `mcp.*`, search)? This document recommends no.
3. **Is `getSpace` for readers** (A9)?
4. **Does pear run on more than one instance?** S2, S10 and G6 are only real if it does, and 7.5 depends on the answer.
5. **How should the River UI be reached** (J3): a separate listener, an operator credential, or not deployed?
6. **Is `createEmailDomainOrg` meant to be unauthenticated** (A11), and with what limit?
7. **Is `pkg/oauthclient` an external SDK**, or dead?
8. **Is the memberspace → relationspace mirror wanted** (6.5)? If not, about 150 lines and a consistency hazard go.
9. **Which Atmosphere Groups gaps are in scope** (6.6)? Eject and credential revocation on leave are the two with security weight.

## History

- **2026-12-01.** First review of pear and the app against the proposals.
- **2026-12-02.** Refresh after the correctness PRs (#1647 to #1667), one write path (#1670), concrete `spaces.Store` (#1675) and the first app refactors. Chose explicit handlers and `Caller` as methods on credential types.
- **2026-12-08.** This re-audit, pear only. Since the refresh:
  - `authn.Caller` and pure `Authenticate` (#1711); space reads moved onto it with `PearServer.fail` (#1718); admin-only connect in the app (#1717).
  - One `ApplyWrites` for hosted and remote spaces (#1705).
  - Legacy opensocial groups and the admin frontend removed (#1722).
  - sap and spaceSync removed (#1776).
  - River added (#1778), with `notifyRepoUpdate` (#1781) and `notifySpaceUpdate` (#1782) on it, and the UI (#1780).
  - Forwarding rewritten to follow the reference PDS (#1753, #1754).
  - XRPC not-found errors answer 400 (#1786).
  - Earlier findings A9 and A12 (legacy model) and the sap half of S1 are obsolete and dropped.
