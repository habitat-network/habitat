# pear review: spaces, groups, authorization and background work

Re-audited 2026-12-16 at `22c08025`. This replaces the 2026-12-08 re-audit. Finished work is removed; see History for what landed.

The scope is pear only (`cmd/pear`, `internal/*`). The goal is unchanged: canonical Go with good abstractions and interface boundaries, robust under failure, and simpler wherever a sweeping change pays for itself.

Paths are relative to `internal/` unless they start with `cmd/`, `docs/` or `external/`. `handlers/` is short for `pear/handlers/`.

## Summary

Since the last audit the `Caller` migration finished, the oplog and single event table landed, every background effect of a write became a River job, outbound forwarding got one guarded core, and the access tables are projected in each write's transaction. Fifty-one commits; about a third of the old document is done and removed.

Seven things matter most now.

1. **`/mcp` throws the caller away.** It authenticates, keeps only the subject DID, and authorizes that DID against the space policy. A group session's subject is the group, which every group space admits, so any group session token reads every group space through `/mcp` whatever its authorizer's roles. Any account token works there whatever its scopes (A14). This is the one place the migration's guarantee does not hold.
2. **Two unauthenticated endpoints are dangerous.** `GET /client-metadata?client_id=<url>` fetches any URL with the unguarded client and returns the error text (N6). `emaildomain.createOrg` lets anyone map `gmail.com` to a new org, which then captures every new Gmail sign-in (GR2).
3. **Account scopes are never enforced.** `EnforceAccountScopes` exists and has no production call site. A token granted only `atproto` can write records, and can have pear sign service auth for any audience and method (A15).
4. **Shutdown is still a hard stop and a clean SIGTERM exits 1** (J1, J2). It matters more than before, because event sequencing and every fan-out now run as jobs that a deploy cancels mid-flight.
5. **The access tables are written and nothing reads them.** Search still builds its audience from `perms` and `Enforcer.Readers` through an in-memory queue; OpenFGA, the memberspace mirror and `BackfillMembers` are all still live. Finishing plan Tasks 7 and 8 removes about 1,500 lines of code and 2,000 of tests, and closes eight findings (section 5.4).
6. **Denials have five shapes and several are wrong against the lexicons.** Management denials answer `400 SpaceNotFound` where the lexicon and the reference host say `403`; the group refusal answers `401`; `WriteServerError` still returns `err.Error()` at 163 sites. One error table fixes the conformance gaps and removes about 280 lines (sections 4 and 5.1).
7. **The composition root became a 47-field bag.** `pearapp` is gone, but `services.Services` is handed whole to every handler, the handler tests build a second copy by hand, and `migrate` still builds the entire app (section 3, section 5.6).

### How much to trust this document

Six reviewers read the code at `22c08025`. `go build` and `go vet` pass on the packages they read; no tests were run. Each finding says how it was checked:

- **checked**: I re-read the code path myself after the reviewer reported it.
- **verified**: the reviewer read the path end to end and cites it.
- **likely**: the reasoning holds but one link was not read, or it needs concurrency or several instances to show.

Not read this round: `spacecommit` and `star` internals, the migrations for the oplog and event table (so no view on whether the data migration was correct), the Terraform IAP config in front of the River UI, and the `Queries` SQL on Postgres.

## 1. Decisions in force

These were made by the owner and are not reopened here.

- **Handlers stay explicit.** No generic typed XRPC adapter and no middleware that hides authorization. Each handler authenticates, asks the caller, and fails through one table.
- **Authorization is methods on the credential types.** `authn.Caller` is implemented by `Account`, `GroupSession`, `Service` and `SpaceCredential`. No type switch on the caller.
- **Group-host methods take service auth only** (`mcp.*`, `llm.*`, search configuration). They are implemented on the group host and called with a user session; only the user token needs the scope.
- **Roles grant `rpc:` permissions**, and which roles may call a group method is always decided by that one mechanism.
- **An identity-only group sign-in is allowed.** pear enforces per action and does not refuse the login.
- **River is the job queue.**
- **relationspace stays.** The access design (`docs/superpowers/specs/2026-12-09-access-index-syncer-design.md`) replaces OpenFGA, `perms` and `fgastore` with the access tables, with relation records as the truth.
- **Connecting an org is admin-only in the app** (#1717).

`.claude/rules/go-conventions.md` is the house style. Where a finding is a direct breach of it, the finding says so.

## 2. Fix first: correctness, security, robustness

Ranked within each group. Ids continue from the earlier reviews; ids that are gone were fixed.

### 2.1 Authorization

| Id  | Finding                                                                                                                                                                                                                                                                                                                                                                                                                                                                    | How checked |
| --- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------- |
| A14 | **`/mcp` discards the caller.** `verifyToken` keeps `caller.Subject()` only (`mcpserver/mcpserver.go:261-273`); `canRead` asks the enforcer with `UserActor{DID}` (`mcpserver/tools.go:608-620`), and the enforcer admits the authority (`spacepolicy/enforcer.go:93-100`). A group session token therefore reads every group space. Any account token works whatever its scopes, and a DPoP token is rewritten to Bearer. This is what is left of the old A2, A7 and GR1. | checked     |
| A15 | **Account scopes are never enforced.** `EnforceAccountScopes` has no production call site (`authn/caller.go:261-271`), and the handler tests run with it off. `WriteRepo` takes no collection, so it could not check a `repo:` scope if it were on. A token with only `atproto` can have pear sign service auth for any `aud` and `lxm`.                                                                                                                                   | checked     |
| A6  | **Refresh never re-checks the authorizer** (`oauthserver/oauth_server.go:707-779`). The migrated handlers re-check per request, so this now matters only where a handler asks for `Subject()` alone: `listSpaces`, `getSession`, `uploadBlob`, `listConnectedApps` and `/mcp`. `handlers.CallerAccount` (`handlers/fail.go:50`) is the shared path that skips the check.                                                                                                   | verified    |
| A16 | **`searchRecords` ignores the grant's limit.** It passes only `grant.Reader` to `Searcher.Search` (`handlers/space/search_records.go:138`), so a caller bound to some spaces searches all the reader's spaces.                                                                                                                                                                                                                                                             | checked     |
| A17 | **`serveCallerPDS` asks no question.** It forwards any `com.atproto.repo.*` write for any valid token, using the subject alone (`forwarding/pds_forwarding.go:137-157`).                                                                                                                                                                                                                                                                                                   | checked     |
| A18 | **`/llm/{org}/v1` checks membership only**: no scope and no `rpc:` permission, unlike the XRPC `llm.*` methods.                                                                                                                                                                                                                                                                                                                                                            | verified    |
| A19 | **OAuth-authenticated subscriptions never end on token expiry.** `ReadGrant.ExpiresAt` is set only for space credentials; `VerifyToken` drops the OAuth expiry.                                                                                                                                                                                                                                                                                                            | likely      |
| A9  | **`getSpace` needs only read.** Decide whether policy and member lists are for readers. Related: `listMembers` and `exportSpaceMeta` require manage where proposal 0016 says a member may read their own entry (`authn/caller.go:211`).                                                                                                                                                                                                                                    | verified    |
| A12 | **DPoP is advertised but not enforced**; access tokens are bearer (`oauth_server.go:759-765`, a TODO in the code).                                                                                                                                                                                                                                                                                                                                                         | verified    |
| A13 | **`importSpaceMeta` is not atomic** (`handlers/space/migration.go:338-377`). It also answers 403 as an existence oracle and 500 on a deleted space (`:315-323`).                                                                                                                                                                                                                                                                                                           | verified    |
| A20 | **Small.** `deleteRecord` queries the database before authenticating and takes an unparsed rkey (`handlers/space/delete_record.go:29, 57`). Unchecked type assertions in `oauthserver` (`:1002, :1063-1068, :1099-1104`). `Service.HoldRole` admits a group DID (documented, but worth a test).                                                                                                                                                                            | verified    |

### 2.2 Outbound requests

| Id  | Finding                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                        | How checked               |
| --- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------- |
| N6  | **Unauthenticated SSRF at `/client-metadata`.** `GetClientMetadata` passes the `client_id` query parameter to `Resolver.FetchMetadata`, which fetches it with `httpx.NewClient()`: no private-address guard, no scheme check, no timeout, no body cap, redirects followed (`handlers/wellknown/client_metadata.go:17-33`, `clientmetadata/resolver.go:40, 61-76`). The error text goes back to the caller. The same resolver fetches OAuth client documents and `jwks_uri`. Its doc comment cites a `defaultFetchTimeout` that does not exist. | checked                   |
| N4  | **The MCP OAuth callback is not bound to the browser that started it** (`handlers/mcp/oauth_callback.go:79-93`). It identifies the member by `state` alone, so a victim's consent can store the victim's upstream tokens under an attacker's grant.                                                                                                                                                                                                                                                                                            | verified (exploit likely) |
| N7  | **`pdsoauth` uses the unguarded client** for PDS OAuth and its resolver (`pdsoauth/app.go:71-72`); the hosts come from user DIDs.                                                                                                                                                                                                                                                                                                                                                                                                              | likely                    |
| N8  | **No outbound client has an overall timeout.** `httpx.NewClient` and `NewPublicClient` set none; the reranker and decisions clients inherit that. MCP sessions drop the no-redirect policy and re-add `Authorization` across hosts (`mcpgateway/session.go:113-143`). Response bodies are unbounded in several readers.                                                                                                                                                                                                                        | verified                  |
| N9  | **LLM upstream error text is returned to the caller** (`handlers/llm/openai.go:311-318`). The rest of the old N3 is fixed.                                                                                                                                                                                                                                                                                                                                                                                                                     | verified                  |
| N10 | **`managedspace.NewClient` always gets the public client** (`pear/services/services.go:313`), ignoring `--allow_private_networks`. Not a hole; test beds cannot reach a private managing app.                                                                                                                                                                                                                                                                                                                                                  | likely                    |

### 2.3 Jobs, lifecycle and HTTP

| Id  | Finding                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            | How checked                    |
| --- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ------------------------------ |
| J1  | **River shutdown is a hard stop.** `client.Start` gets the cancellable context and no `SoftStopTimeout` is set (`jobs/jobs.go:183-203`), so River's work context is cancelled on SIGTERM and every in-flight job burns an attempt.                                                                                                                                                                                                                                                                                 | verified in the v0.51.2 source |
| J2  | **HTTP shutdown is unbounded and unordered, and exits 1.** `srv.Shutdown(context.Background())` (`pear/server/server.go:48`); HTTP, River, the event log and the indexer all stop on one context. `ListenAndServe` returns `ErrServerClosed`, which `Run` returns and `main` logs before exiting 1. WebSocket subscribers get a TCP reset; the "shutting down" branch in `spacestream/websocket.go:83` is unreachable. Nothing closes the database pool or the FGA store, and the telemetry flush has no deadline. | checked                        |
| J10 | **Expiry and deletion notices are not delivered as the proposal requires.** Proposal 0016 says to retry "for at least 72 hrs"; every `notifySpaceUpdate` delivery gets 5 attempts, about 6 minutes (`notify/sender.go:22`).                                                                                                                                                                                                                                                                                        | checked                        |
| J5  | **`notifyRepoUpdate` is dropped after about 32 minutes** (`repoupdate/sender.go:35-40`). No `ErrorHandler` or metric observes a discarded job of any kind.                                                                                                                                                                                                                                                                                                                                                         | verified                       |
| J11 | **Webhook registrations are never dropped.** `notify.Store` has no delete. A syncer that rejects the expiry notice gets `JobCancel` and `ExpiryNotified` stays false, so every later write queues another expiry job (`notify/webhook.go:126`). Rows survive space deletion and recreation at the same URI.                                                                                                                                                                                                        | verified                       |
| J12 | **Stream liveness depends on third-party endpoints.** Event sequencing shares the one default queue of 50 workers with webhook deliveries and remote syncs (`jobs/jobs.go:142-144`). Slow endpoints delay every subscriber.                                                                                                                                                                                                                                                                                        | verified                       |
| J13 | **Remote sync runs under River's default 1-minute timeout**, yet one run may fetch a whole repo. Its lock wait ignores the context (`remotesync/remotesync.go:178-187`), so a queued job holds a worker past its timeout. A sync that ends short of the reported rev returns nil and is never retried (`:284-292`).                                                                                                                                                                                                | verified; the last part likely |
| J7  | **`WriteServerError` returns `err.Error()` to the client** (`httpx/utils.go:69-75`, 163 call sites). `utils.LogAndHTTPError` and `WriteHTTPError` do the same.                                                                                                                                                                                                                                                                                                                                                     | checked                        |
| J9  | **The `http.Server` sets no timeouts and no body limit** (`server.go:36`). Thirty-five handlers read `r.Body` and only a handful use `MaxBytesReader`. There is no panic-recovery middleware, and a panic in a background loop kills the process.                                                                                                                                                                                                                                                                  | verified                       |
| J14 | **No database pool limits** with River at 50 workers (`db/db.go:34-72`).                                                                                                                                                                                                                                                                                                                                                                                                                                           | verified                       |

### 2.4 Storage and sync

| Id  | Finding                                                                                                                                                                                                                                                                                                                                                                                                                                                                | How checked                    |
| --- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------ |
| S11 | **`DeleteSpace` can leave live data behind.** It deletes children first and the space row last, with no repo locks (`spaces/spaces.go:284-343`). A write that already holds the space row lock commits after the child deletes ran, leaving a record, an op, an event and a writer row for a deleted space; the event is then sequenced and served. `ApplyRemoteSync` never checks the space exists (`spaces/remote.go:140-203`), so an in-flight fetch does the same. | likely (needs concurrency)     |
| S8  | **`RegisterRemoteWrite` checks only the rev** (`spaces/writers.go:245-259`). A local account can send itself `notifyRepoUpdate` with a higher rev and overwrite its own writer row until its next local write.                                                                                                                                                                                                                                                         | verified                       |
| S9  | **A write racing `DeleteSpace` returns 500.** The hosted check is outside the transaction (`spaces/writes.go:150`) and `advanceSpaceRev` returns a wrapped `gorm.ErrRecordNotFound`. Same pattern in `RemoveWriter`, `RegisterRemoteWrite` and `ImportWriters`. `ErrRecordChanged` is probably also unmapped in `writeRecords`.                                                                                                                                        | verified; the last part likely |
| S10 | **Remote sync serializes with an in-process mutex** (`remotesync.go:155-197`), and `ApplyRemoteSync` has no rev guard. The access design says more than one instance must work.                                                                                                                                                                                                                                                                                        | verified                       |
| S6  | **Deleted data is partly kept.** Records, ops and events are now hard-deleted. `spaceRepo` still soft-deletes (`spaces/writers.go:39`), blob bytes are never deleted, and delete tombstones in ops and events are never pruned.                                                                                                                                                                                                                                        | verified                       |
| S12 | **Nothing prunes.** Ops grow without bound, and `ListRepoHeads` is a full `GROUP BY` over the oplog on each search sweep (`spaces/oplog.go:494-515`).                                                                                                                                                                                                                                                                                                                  | verified                       |
| S7  | **`ListSpaces` is one unpaged query**, and a write to a space hosted elsewhere saves a writer row with an empty space rev (`spaces/writes.go:213-222`).                                                                                                                                                                                                                                                                                                                | verified                       |
| S13 | **`sequenceBatch` issues one UPDATE per event**, up to 500 while holding the counter lock (`spaces/events.go:269-275`).                                                                                                                                                                                                                                                                                                                                                | verified                       |

### 2.5 Gateway and search

| Id  | Finding                                                                                                                                                                                                                                                                        | How checked |
| --- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ----------- |
| G2  | **Search access goes stale.** The index is the only permission check. Removing a member or turning off public read triggers no refresh: `AccessChanged` is emitted by the projector and has no listener.                                                                       | verified    |
| G3  | **The indexer's queue is in memory.** The dispatch job is durable, but `Indexer.recordsWritten` appends to a slice; a crash loses it. The 5-minute sweep recovers records and deletes, never access.                                                                           | verified    |
| G9  | **Federated search serves cached pages without re-authorizing**, for up to 10 minutes. Its state is process-local, and `Service.Wait()` is never called at shutdown (was G6).                                                                                                  | verified    |
| G4  | **LLM spend is unbounded and unrecorded.** No usage record, quota or rate limit; `UsageOf(resp)` is computed and discarded.                                                                                                                                                    | verified    |
| G5  | **The indexer reads blobs by CID with no space check**, and reads the whole blob before checking its size (`search/blobs.go:121-137`). A blob uploaded after its record is never retried.                                                                                      | verified    |
| G7  | **MCP proxy cost.** Every `tools/list` and `tools/call` opens a fresh session per server and re-discovers tools.                                                                                                                                                               | verified    |
| G8  | **Two definitions of member.** The enforcer admits an invited member; `MemberSpaces` requires the member to have written into the members space (`atgrp/store.go:548-572`). An unconfirmed member reads group spaces but gets no group results from search or the MCP gateway. | verified    |
| G10 | **Small.** `claimingServer` template claim (`mcpserver/resources.go:308-331`); the OAuth popup posts to `window.opener` with target `"*"`.                                                                                                                                     | verified    |

### 2.6 Groups and policy

| Id   | Finding                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      | How checked |
| ---- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ----------- |
| GR2  | **`createOrg` can capture a public email domain.** It is unauthenticated and unlimited (`handlers/org/create_org.go:23-54`), and `EmailResolver.namespace` consults the domain mapping before `personalDomains` (`identity/email.go:142-150`). One call mapping `gmail.com` routes every new Gmail sign-in into an org whose first Gmail signer is admin. There is no unmap. An org handle `gmail` is also not reserved, and its members are minted `<name>-gmail`, the label personal Gmail identities get. | checked     |
| GR7  | **Ejection is undone at the next sign-in.** Every email-domain login calls `Admit` (`login/router.go:94`), which recreates a missing membership with the default roles (`atgrp/store.go:319-335`).                                                                                                                                                                                                                                                                                                           | checked     |
| GR8  | **Leaving or losing a role revokes nothing.** The reference host cuts off credentials, grants and app passwords and writes a moderation event (`external/group-host`, `group_members.rs:187-199`); pear only reconciles writers. Credentials live 10 minutes by default.                                                                                                                                                                                                                                     | verified    |
| GR9  | **A new space's initial policy is unchecked.** The reference requires every granted role to exist and every permission to be a space scope; pear checks lengths, so a grant to a role that does not exist yet activates when someone creates it.                                                                                                                                                                                                                                                             | verified    |
| GR3  | **FGA tuples are not in the record transaction** (`perms/store.go:157-209`); `putMember` revokes then sets. Nothing reconciles.                                                                                                                                                                                                                                                                                                                                                                              | verified    |
| GR4  | **`fgastore.Read` reads one page** (`fgastore/fgastore.go:306-333`), so revocation and dependent-space listing truncate.                                                                                                                                                                                                                                                                                                                                                                                     | checked     |
| GR5  | **The FGA model is rewritten on every boot** with no model id pinned.                                                                                                                                                                                                                                                                                                                                                                                                                                        | checked     |
| GR6  | **`CheckUserHasSpaceRole` walks all the user's groups on every check** (`perms/store.go:427-458`).                                                                                                                                                                                                                                                                                                                                                                                                           | verified    |
| GR10 | **atgrp spaces bypass `Lifecycle` on delete** (`atgrp/spaces.go:151-156`), so tuples set on a group space survive it.                                                                                                                                                                                                                                                                                                                                                                                        | likely      |
| GR11 | **Projection cost.** Each mirrored `putMember` re-projects the whole space two or three times, so a batch is quadratic. `ProjectAll` holds every space's advisory lock until commit.                                                                                                                                                                                                                                                                                                                         | likely      |
| GR12 | **A migration silently does nothing.** `upGrantBuiltinMethods` returns nil, recorded as applied, when the context carries no pear value (`cmd/pear/migrations/20261211200000…:34`). It reads a dependency from `context`, which the house style forbids.                                                                                                                                                                                                                                                     | verified    |

GR3 to GR6 and GR10 all disappear with plan Task 8 (section 5.4). Do not fix them one at a time.

## 3. Where the implementation departed from the plan

These are places where what landed is not what the earlier review or the access plan described. Some are mistakes; some are choices that should be recorded as such.

**The `Caller` migration**

1. **`/mcp` was moved onto `Authenticate` but not onto `Caller`** (A14). The plan was for `mcpserver` to take an `authn.Caller`, not a DID.
2. **One type assertion on the caller survives**: `caller.(authn.Account)` at `handlers/space/atgrp_guard.go:59`. `AsGroupSession()` branching appears in six handlers. Both are what "no type switch on the caller" was meant to prevent.
3. **There is no single denial table.** `handlers.Fail`, `groupAllows` (answers 401, `handlers/groupauth.go:67-83`), `WriteMintError`, `writeAtgrpError`, `writePolicyError` and per-handler ladders each map errors themselves.
4. **`ReadGrant` is only half used**: `Limit` is ignored by `searchRecords` (A16) and `ExpiresAt` is not set for OAuth (A19).
5. **The old OAuth resource path is still there.** `OAuthServer.Validate`/`ValidateRaw` and `CredentialInfo` remain for `ListConnectedApps` (`oauth_server.go:1034-1041`); the `scopes ...string` parameter has only a test caller.
6. **`ValidatorMethod` kept its name** (156 references) after the validator was deleted.

**Handler layout**

7. **The opposite of "one package, concrete structs" landed.** There are eleven handler packages, six under 160 lines, and every handler is `func(s *services.Services, w, r)` with all 47 fields in reach. That is a service locator. Either record it as the new decision or narrow it (section 5.1).
8. **Routes do not pin methods.** Of about 100 registrations, 11 call `.Methods`; no handler checks `r.Method`. The reference host pins every one.
9. **Business logic lives in handlers**: space-meta import and export with `replaceMembers`; `issueCredential` (`handlers/space/credential.go:30-135`) with its key choice duplicated in `get_delegation_token.go:38-46`; `guardWrites`; lifecycle dispatch by policy type in three handlers.

**Background work**

10. **The one-hop outbox became two hops.** `notifyRepoUpdate` used to be `InsertTx` in the write. Now the write inserts a dispatch job, and an async listener inserts the real job outside any transaction. Same for remote sync and webhooks (one `Insert` per endpoint, `notify/webhook.go:145-149`). It is durable, but slower and harder to test than the plan's shape.
11. **`saveSpacePolicy` emits with `s.db`, not a transaction** (`spaces/policy.go:340`). It is correct only because both callers pass a transaction-scoped store.
12. **`AccessChanged` is emitted and has no listener.** Plan Task 7 was to make it drive `RefreshAccess`.
13. **Remote sync was not split** into client and worker; it is one 620-line file. The periodic backstop was declined in a comment (`remotesync.go:103-105`), which is what makes J13's last part permanent.
14. **No `rivertest`.** Tests poll a live queue (`jobs/jobstest/jobstest.go:38-67`).

**Access tables**

15. **Tasks 4 to 6 landed (#1845) with their boxes unticked; Tasks 7 to 11 remain.** `access.NewQueries` has no non-test caller.
16. **`Access.Listen()` is a step each command must remember** (`cmd/pear/commands.go:83, 96`; `cmd/pear/tasks.go:30`). A command that forgets it writes without projecting.
17. **Known disagreements at cutover**, to settle before Task 8:
    - A relation whose subject is a public-read space (every group's meta space is one) grants the object to everyone in the tables; FGA has no public.
    - The tables reach anyone holding a role the members-space policy grants; FGA reaches only reader and writer, and only members with a repo there.
    - The SQL allows anonymous public write; `Check` denies it (`spacepolicy/memberspace/memberspace.go:128-131`).
    - Legacy host-DID owners get only the host's authority row.

**Process**

18. **The handler tests build a second composition root.** `handlers/testutil/server.go:201-415` is about 220 lines of parallel wiring that already drifts: `atgrp.NewStore` is built three times, `memberspace.NewStore` gets nil events, and no projector is wired.
19. **`services.New` is one 400-line function** and builds some things twice: the PLC directory, `clientmetadata.NewResolver` and three public clients.
20. **`migrate` and the tasks still build the whole app**, so a migration needs the blob bucket, FGA, Meilisearch and every secret.
21. **Dev identities and passthrough are unconditional** (`NewTestHive`, `NewTestDirectory`, `services.go:249-258, 376`).
22. **`Services.BskyAppView` is a test seam on the production struct**; production never sets it, and `getProfiles` falls back to the public AppView. Give it a real flag or a profile-fetcher dependency.

## 4. Conformance against the proposals and the reference host

Checked against proposal 0016, the atgrp lexicons and `external/group-host`. Each is a divergence that a second implementation would trip over.

**Status codes and error names**

| Where                                          | pear                                                      | Lexicon or reference                                                           |
| ---------------------------------------------- | --------------------------------------------------------- | ------------------------------------------------------------------------------ |
| Management denial (most space methods)         | `400 SpaceNotFound`                                       | `403 NotAuthorized`                                                            |
| `createSpace`, `importSpaceMeta` denial        | 403 written by hand                                       | same status, but outside the table                                             |
| `notifyRepoUpdate`, future rev                 | `InvalidRequest` (`handlers/space/notify_write.go:67-69`) | `FutureRev`                                                                    |
| `notifyRepoUpdate`, wrong issuer or non-writer | 400                                                       | 403                                                                            |
| `notifyCredentialsRevoked`, non-authority      | 401; the message says "jtis" for `credentials`            | 403                                                                            |
| `requestJoin`, join closed                     | 403                                                       | 400 `JoinClosed`                                                               |
| `requestJoin`, existing member or invitee      | `JoinClosed`                                              | `admitted`; the reference also finds a waiting invite without being told which |
| `leaveGroup`, non-member                       | 200 no-op                                                 | `NotAMember`                                                                   |
| `leaveGroup`, last admin                       | `InvalidRequest`                                          | `LastConfigurer`                                                               |
| Group-method refusal                           | 401                                                       | 403                                                                            |

Hiding existence behind `SpaceNotFound` is a defensible choice for read. For management it only confuses a caller who can already read the space.

**Behaviour**

- **Not served**: `org.atgrp.cancelJoinRequest`, `denyJoinRequest`, `listJoinRequests`, all of `org.atgrp.mod.*`, and `org.atgrp.declaration`. pear never sends `notifyCredentialsRevoked`.
- **Ejection scope.** `offeredToSessions` strips membership create and delete from issued tokens (`atgrp/permissions.go:58-61`) while the write path allows delete. An app that requests the spec's `include:org.atgrp.authModerate` cannot eject; only a `collection=*` token can.
- **Looser than the reference**: the initial policy (GR9); a membership record need not carry `member`; `canAssign` entries need not be defined roles (`atgrp/store.go:470-478`, `atgrp/writes.go:401-410`).
- **Stricter than the reference**: `canAssign` is required to create a role, where the reference exempts roles the batch creates (`atgrp/writes.go:346`); policy grants count as "in use" (`:554-565`).
- **Relationship methods are `rpc:`-gated only when proxied.** Called directly by a group session they are gated by space scopes (`authn/caller_group_session.go:232-258`).
- **`AllowsMethod` matches `aud=*` only.**
- **Pagination**: missing in `listSpaces` and `listMembers`; `listWriters` slices in memory; `listBlobs` rejects an out-of-range limit where it should clamp.
- **memberspace**: `PolicyMismatch` is applied inconsistently; write without read is refused; `updateSpace` keeps members across a `$type` change.
- **The space-meta archive drops per-member read and write** (`handlers/space/migration.go:252-255`), so an export and import loses them.
- **Records**: `getBlob` ignores `repo`; `deleteRecord` behaves differently hosted and not; an empty rkey is accepted; `validate:true` answers 501; no `validationStatus`; empty bodies where `{}` is expected; `handlers/space/credential.go:123-125` masks a 500.
- **Responses written after the body started**: `get_repo.go:73`, `migration.go:232`, `get_snapshot.go:56`.
- **`CreateGroupInput.JoinPolicy` accepts open and approval** (`atgrp/group.go:129-133`), but `Join` always demands an invite and config writes refuse anything else. No caller sets it.
- **A doc comment is wrong**: the `Roles` interface says "confirmed" (`spacepolicy/atgrp/atgrp.go:34-36`); the implementation and the spec do not require confirmation.

**Probably unused endpoints** (no caller found in `typescript/` or `e2e/`; a grep heuristic, confirm before deleting): `memberspace.*`, `applyWrites`, `updateSpace`, `deleteSpace`, `removeWriter`, `getLatestCommit`, `listBlobs`, `importSpaceMeta`, `network.habitat.repo.uploadBlob`, several relationship methods, and `emaildomain.createOrg` (e2e now creates orgs through the UI). Deleting `createOrg` closes GR2 outright.

## 5. Simplifications

Line counts are estimates of non-test code removed.

### 5.1 Authorization and handlers

1. **Give `mcpserver` the `authn.Caller`** and ask `ReadSpace`/`Reads` like the XRPC handlers. Closes A14; about 60 lines. Fold in one `callerOf(ctx)` and one `connected` type (70 more), and cache the tool list per member and server (G7).
2. **One denial table.** `Fail(ctx, w, err)` maps every sentinel, including a group sentinel that answers 403 and the store errors `writeAtgrpError`, `writePolicyError` and `writeRecords` map today. `WriteServerError` logs the error and returns a generic message. Merge `authnhttp` into it. About 280 lines, and it fixes most of the status table in section 4 in one place.
3. **Turn account scopes on** (A15): `WriteRepo(repo, collection)`, `EnforceAccountScopes` in production and in the test server.
4. **Decode helpers.** `decodeJSON[T]`, `decodeQuery[T]` and one `spaceNotFound` mapping replace 31 inline JSON decodes, 23 query decodes, 25 identical `SpaceNotFound` ladders and six identical `decoder.go` files. About 180 lines. These are plain functions the handler calls, so handlers stay explicit.
5. **A route table.** `{method, nsid, handler}` rows, with the method pinned from the lexicon type (query is GET, procedure is POST). Handlers get their NSID from the row, which removes 15 NSID literals and lets the group-host helper take it (120 lines across the group-host handlers).
6. **Per-namespace dependency structs** in place of `*services.Services`: `space.Deps{Spaces, Auth, Policy, …}`. About 60 lines added; each handler package then states what it uses, and the test server builds only that.
7. **Fold the tiny handler packages** (`session` 40, `wellknown` 75, `atgrp` 79, `search` 119, `org` 133, `actor` 156) into their neighbours, and shrink the exported 544-line `testutil`.
8. **Move logic out of handlers.** Space-meta import and export into `spaces` as one transaction (fixes A13); credential issuance into a `spacecred` package with the JWT code from `utils/jwt.go`; one lifecycle entry point that dispatches on policy type, replacing three `PolicyAtgrp` branches. Net about 280 lines.
9. **`oauthserver`** (`oauth_server.go` is 1,170 lines): extract a `TokenVerifier` so the whole server is not the `Verifier` (90 lines); delete `Validate`, `ValidateRaw` and `CredentialInfo` by moving `ListConnectedApps` onto `Authenticate`; make `ApprovedClientStore` a `[]string`; one handle validator (`oauthserver/group_create.go:333` and `handlers/org/helpers.go:16` differ); rename `HandleOpensocial` and `/oauth/opensocial`.
10. **`authn` tidy**: rename `ValidatorMethod`; per-type `asSelf` helpers (60 lines); split the 1,299-line `caller_test.go`.

### 5.2 Background work

1. **Queue from synchronous listeners with `InsertTx`.** Repo updates and remote syncs go back to one hop. Both `Queue` wrapper types go, and tests use `rivertest.RequireInsertedTx` in place of `RepoUpdateLog` and `RemoteSyncLog`. About 110 lines.
2. **Insert one job per async listener at emit**, so River retries each alone. Deletes the listener re-queue path and `ErrUnknownListener`. About 60 lines plus 60 of tests.
3. **Merge `notify`, `repoupdate` and `remotesync` into one sync package**, three files, client split from worker. They duplicate the no-redirect client, the HTTP status classification and the queue wrapper. Drop the one-implementation interfaces `notify.Store` and `notify.Jobs`. About 100 lines and two packages.
4. **Use River canonically.**
   - `SoftStopTimeout`, then wait on `Stopped()`; delete `workerCount`, the stop block and `WithLogger` (J1).
   - Three queues: sequencing, delivery, sync (J12).
   - An `ErrorHandler` that counts discards (J5).
   - Per-kind retry policy: 72 hours for expiry and deletion notices (J10); days for "authority has no such space yet".
   - A `Timeout` on the sync worker (J13).
   - Periodic jobs: prune ops and tombstones (S12), a sync backstop, webhook registration cleanup (J11).
5. **Replace `keyedMutex` with the repo advisory lock and a `rev <` guard in `ApplyRemoteSync`** (S10). About 35 lines.

### 5.3 Spaces storage

1. **One `lockSpace(tx, uri)` that returns `ErrSpaceNotFound`**, taken first by every write and by `DeleteSpace`. Replaces eight `CheckSpaceExists` pre-checks; fixes S9 and S11. About 50 lines.
2. **Store CBOR for local records and fold `spaceRemoteRecord` into `spaceRecord`** with a remote flag. Removes a model, the `eventRemoteCommit` kind, the second JOIN, `cborToJSON` and `heldRemoteCids`. About 120 lines; needs a migration, and repo-host reads must exclude remote rows.
3. **Delete `loadRepoHashForWrite`** and the "predates this table" branch (`spaces/events.go:436-440`) once a migration confirms no pre-oplog rows. About 45 lines.
4. **Collapse `RepoHead`/`RepoHeadCommit` and the four `ListRepos*` variants**; have `EventLog` take a func and drop `EventSequencer`, `SequenceEvents` and `asking`. About 60 lines.
5. **Batch the sequencing UPDATE** (S13).
6. **Split the 2,558-line `store_test.go` by topic**, as `store.go` was.

### 5.4 Groups, policy and access

Today "who can read a space" has five answers: the enforcer's `Check` per request, OpenFGA tuples, the records themselves, the access tables, and the search index's audience built from a third per-policy statement, `Readers`. The tables are the only one that cannot drift, and the only one nothing reads.

1. **Finish plan Tasks 7 and 8.** Search reads its audience from `access.Queries` and runs as three unique River jobs driven by `RecordsWritten` and `AccessChanged` (closes G2, G3; removes 350 lines, adds 150). Then delete `perms` (661), `fgastore` (599), the memberspace mirror, `BackfillMembers`, the four redeclared `CheckUserHasSpaceRole` interfaces, `SpaceCleanup`, and `Readers`/`Audience` in five policy kinds. About 1,500 lines and 2,000 of tests; closes GR3 to GR6 and GR10. Settle the cutover disagreements in section 3 first.
2. **One query by member over `role_assignees`** in place of `MemberSpaces` and the search and gateway group lookups. About 60 lines; fixes G8.
3. **Consider backing `Check` with the tables** for personal, memberspace and atgrp spaces after cutover, leaving allowed-apps and managedspace as overlays. The design declines this; it is worth a second look once the tables are the only store, because it removes a second statement of each policy.
4. **One policy representation.** atgrp policy validation is written twice (`spaces/policy.go:112-155`, `spacepolicy/atgrp/atgrp.go:60-98`), and two `ErrSpaceAlreadyExists` are checked. Move index, publish and reconcile into atgrp's `Apply` and `Discard`. About 290 lines.
5. **`atgrp.Session` resolved once.** The `authorizer == "" || authorizer == group` preamble is repeated seven times and handlers unpack `session.Authorizer, session.Scopes` in five places. `SessionPermissions` and `AuthorizeGroupScopes` overlap. Have `LoadAccess` return an error for `actor == group` so callers stop guarding by hand. About 300 lines.
6. **One pass over group writes.** Still authorize, apply, validate, with `GroupWritePlan`, `ValidateGroupWriteResult`, `checkDeletedRoles` and two N+1 loops. About 200 lines.
7. **A pure `rbac` package** with typed `RoleID`, removing the `atgrp` to `spacepolicy/atgrp` import and the `Roles` interface. About 60 lines.
8. **Trim the atgrp surface.** Delete six test-only `Store` methods (tests go through `Join`, `Leave` and the `*As` methods; about 100 lines), unexport ten package-only ones, delete the `JoinPolicy` plumbing.
9. **Spec gaps with security weight, in order**: make ejection stick (GR7), cut off credentials on leave and eject (GR8), check the initial policy (GR9), fix the ejection scope. Then join requests and moderation if they are in scope.

### 5.5 Gateway and search

1. **Package trees**: nine packages into three (`mcp/gateway`, `mcp/server`; `llm`; `search` with `index` and `federated`). Fold `reranker` and `searchconfig`. `search` stops importing `fedsearch`.
2. **Concrete `*mcpgateway.Store`** and `IsMember`; delete three producer-side interfaces. About 75 lines.
3. **Stateless federated search**: run backends within the request, persist only finished pages, re-authorize on read. Removes the handle map, three mutexes and the sweep; closes G9. About 300 lines.
4. **One reader for records and blobs** with the reference check, used by the XRPC handlers, `mcpserver` and the indexer (G5). Check size before reading.
5. **LLM accounting**: record org, member, connection and tokens per call; a quota or rate limit (G4). Replace the `"context canceled"` string match with `errors.Is`.
6. **Small**: delete dead options (`WithEveryoneOrg`, `Also`, the `FedSearch == nil` branch at `handlers/mcp/search.go:83-86`; 60 lines); shared `truncate`, URL validation and a typed `ConfigError` (50); split `search/meilisearch.go` (1,004 lines) and `handlers/llm/openai.go` (617); `mcpserver.New` takes a struct.

### 5.6 Process, wiring and layout

1. **Split `services.New`** into `openStorage`, `buildIdentity`, `buildSpaces`, `buildAuth`, `buildSearch`. `migrate` and `reproject-access` take storage, spaces and access only; the keyval `HasTable` special case then goes. Wire the projector inside `buildSpaces` so `Access.Listen()` cannot be forgotten.
2. **One composition root for tests.** The handler test server calls the same builders with fakes injected through an options struct. About 250 lines, and the drift goes.
3. **A lifecycle with ordered stop** in `server.Run`: cancel the base context, `Shutdown` with a 20-second deadline, stop River softly, stop the indexer, close the database, flush telemetry with a 5-second deadline. Treat `ErrServerClosed` and `Canceled` as success. Set `ReadHeaderTimeout` and `IdleTimeout`, wrap the mux in `http.MaxBytesHandler`, add recovery middleware. Closes J2 and J9.
4. **Client policy.** `NewPublicClient` is the default and has timeouts; rename `NewClient` to `NewTrustedClient` and use it only for operator-configured URLs (Meilisearch, the reranker, decisions, PLC). One public client built once and threaded through. Closes N6, N7 and N8.
5. **Fold `cmd/pear` into the root module.** The root `go.mod` requires `cmd/pear` at a pseudo-version and `cmd/pear` builds only through `go.work`; 20 internal test files import `cmd/pear/testutil`. Move migrations to `internal/migrations` with `Register(deps)` in place of `context.WithValue` (fixes GR12's cause).
6. **One `internal/dbtest`** with `SQLite(t)` and `Postgres(t)` that skips when Docker and `HABITAT_TEST_PGURL` are both absent. Container bootstrap is copied in five places, and `keyval/keyvaltest` is the shared Postgres helper under the wrong name. Ten packages are still named `testutil`.
7. **Config**: a `--dev_identities` flag; delete `--profile`, the yaml files and `--service_name`.
8. **Dissolve the grab-bags.** `utils`: per-package options in place of `Opt`/`ResolveOptions` (about 37 references), `jwt.go` to `spacecred`, `http.go` deleted once its three production uses move to `httpx`. `error`, `types` and `log` go.
9. **Remove the surprising import edges**: `db` to `utils`; `did` to `httpx`; `identity` to `forwarding`, `authn`, `atgrp` and `spaces` (it serves HTTP; split directories from handlers); `routes` to `identity` for one header constant; `spaces` to `spaceevents` to `jobs`, which makes the core store depend on River (have `spaceevents` take an inserter interface).
10. **Database**: pool limits and `ConnMaxLifetime`; `WithContext` on the `perms` transactions until `perms` is deleted; one credential key is used for three purposes (`services.go:215, 476, 510`).

## 6. Deletions available now

Each was re-checked by grep for non-test users at `22c08025`. Fourteen are in flight as one PR each; delete this table's rows as they merge.

| Item                                                                                                | PR    |
| --------------------------------------------------------------------------------------------------- | ----- |
| `internal/types`                                                                                    | #1848 |
| `syntax/habitat_uri.go` and `syntax/clique.go`, with tests                                          | #1853 |
| `utils/poll_notifier.go`, `utils.FetchFollowers`, `error.ErrNoSettingCliques`, `log.WithLevel`      | #1857 |
| `--profile`, `profiles`, `dev.yaml`, `prod.yaml`, `--service_name`                                  | #1850 |
| `db.Store[T]`, `db.WithGORMConfig` and `db.New`'s options                                           | #1856 |
| Constructor-time `.WithContext(ctx)` at five sites in `services.go`                                 | #1860 |
| The `scopes ...string` parameter on `Validate` and `ValidateRaw`                                    | #1847 |
| `groups == nil` branches in `oauthserver`                                                           | #1855 |
| `search.WithEveryoneOrg`, the `everyone` branch, `Query.Also`, `Scope`                              | #1852 |
| `jobs.Queue.workerCount`, `jobs.WithLogger`                                                         | #1858 |
| `remotesync` `head == nil` branch; `Store.SequenceEvents`                                           | #1861 |
| `notify`: orphan comment, stale blank import, `NewStore`'s always-nil error                         | #1849 |
| atgrp `JoinPolicyOpen`, `JoinPolicyApproval`, `ErrInvalidJoinPolicy`, `CreateGroupInput.JoinPolicy` | #1854 |
| `emaildomain.NewStore`'s always-nil error                                                           | #1859 |

Not deletions after all:

- **`Services.BskyAppView`** is read by `getProfiles`, which falls back to Bluesky's public AppView when it is empty; tests point it at an unreachable address to stay off the network. Replacing it needs a `--bsky_appview` flag or a profile-fetcher dependency for that handler.
- **The `groups == nil` check in `authn.Access.ready()`** is a fail-closed guard: an `Access` missing any of its rules denies everything, and a test pins it. Keep it.
- **`.WithContext(ctx)` on `spaces.NewStore`** is load-bearing: `SetPolicy` passes the stored `s.db` to `PolicyChanged.Emit` (`spaces/policy.go:340`), so the projector's listeners and the River insert run on it. Pass `s.db.WithContext(ctx)` there (better, a transaction; see section 3 item 11), then drop the constructor call.
- **`EventLog.asking`** is the only way `TestEventLogSharesARunAmongWaiters` can tell the waiters have asked, since `synctest` does not treat a `sync.Mutex` wait as durably blocked. It goes if `running` becomes a channel.

Held back: the fgastore `organization` type, `OrgObjectKey` and `OrgMemberUsersetString` until no tuples of the type are confirmed in production (all of fgastore goes in access Task 8 anyway); making `hive.Hive` concrete, which is a refactor.

Once run everywhere: `BackfillMembers` on every `migrate`; the bodies of the one-off Go migrations; the host-DID branch in `spacepolicy.HostedAuthorities`.

## 7. Order of work

Small PRs, security first. Items in one step are independent of each other.

1. **Close the open holes.** N6 (public client and a body cap in the resolver), GR2 (delete or authenticate `createOrg`; check `personalDomains` first; reserve the handles), A14 (`mcpserver` takes the caller), A16, A17.
2. **Scopes and sessions.** A15, then A6 by checking the authorizer in `CallerAccount`, A18, A19.
3. **Shutdown.** J1, J2, J9 and the lifecycle in 5.6 item 3; client timeouts (N8).
4. **Jobs.** Queues, retry policy, error handler, sync timeout (J5, J10 to J13); then the one-hop listeners and the sync package merge (5.2).
5. **Storage races.** `lockSpace` (S9, S11), S8, S10.
6. **Access cutover.** Plan Task 7 (search on River, reading the tables), then Task 8 (delete `perms`, `fgastore`, the mirror). The largest single deletion in this document.
7. **One error table and the conformance statuses** (5.1 item 2, section 4), then decode helpers and the route table.
8. **Composition root.** Split `services.New`, one test root, narrow `migrate`, per-namespace deps, the module fold, `dbtest`, deletions (section 6).
9. **Groups.** Ejection and credential cut-off (GR7 to GR9), one policy representation, `atgrp.Session`, the single write pass, `rbac`.
10. **Gateway and search layout**, stateless federated search, LLM accounting.

## 8. Keep

- `Caller` as methods per credential type; `Access` denying unbound literals; `Authenticate` writing nothing; the real `Access` in the handler test server.
- Service-auth verification with named refusals; space-credential key binding and audience check; single-use delegation tokens; the login hop and proof cookies that bind consent to the authenticated account.
- `scope`, `httpsig`, `login.Router`. `pkg/oauthclient` (kept by decision, though nothing in the repo imports it). `clientmetadata`'s parsing and localhost handling, but not its client (N6).
- The append-only oplog with `Prev`, one rev per batch and `revAfter` under the repo lock; one event table with the counter-row sequencer; `EventLog` as the single wake; `spacecommit`.
- The typed event dispatcher with the dispatch job inserted in the write's transaction, and synchronous listeners that fail the write. The projector is the model use of it.
- `jobs` as a thin wrapper with late `AddWorker`; River migrations after goose; the OTel middleware; Postgres LISTEN.
- `httpx.NewPublicClient` and its dial-time guard; the one forward core with header allowlists, `nosniff` and CSP.
- The MCP OAuth client: PKCE S256, the RFC 9207 issuer check, the resource parameter, state consumed before exchange, the generation binding, singleflight refresh. `ErrURLImmutable`, and the LLM gateway's "new base URL needs a new key".
- Indexer design points: cursor saved after the index write, rev-guarded `Put`, role principals resolved at query time, `Reindexer` with an atomic swap.
- `WithGroupTx` serialization; the anti-escalation rules in atgrp's writes and policy checks; `AuthorizeSessionWrites`; `Provisioner.CreateGroup` as one transaction; invite consumption by swap-CID inside the join transaction.
- `spacepolicy`'s `Policy`, `Config`, `Hooks`, `Registry`, `Enforcer` and `Lifecycle`; the five policy kinds.
- The access tables: projected in the write's transaction, rebuildable with `ProjectAll`, pinned to the enforcer by `TestQueriesParity`.
- `routes/routes.go` as the one place routes are registered; a 21-line `main`; one flag reader.
- Atlas plus goose per-dialect migrations; `keyval` namespacing with the encrypted wrapper.
- slog use: every call is a `*Context` call with a single `"err"` key; `spaces.*` span naming.

## 9. Open decisions

1. **Is `emaildomain.createOrg` still needed?** The app creates orgs through sign-in and e2e no longer calls it. Deleting it closes GR2.
2. **Is the handler layout in #1846 the decision** (per-namespace packages, `*services.Services` to every handler), replacing "one package, concrete structs"? This document recommends keeping the packages and replacing the bag with per-namespace deps.
3. **Do members get `llm.*` and `search.*`?** The migration that landed grants members the member-level and relationship methods and keeps LLM, search and MCP configuration admin-only. Confirm that reading of "grant `llm.*` and `search.*` to members".
4. **Does pear run on more than one instance?** The access design says it must work. S10, G9 and the in-process sync lock are only real if it does.
5. **Is `getSpace` for readers** (A9), and should `listMembers` follow 0016's `read_self`?
6. **Should management denials answer 403** as the lexicons say, keeping `SpaceNotFound` for reads only?
7. **Which Atmosphere Groups gaps are in scope**: join requests, `org.atgrp.mod.*`, `org.atgrp.declaration`, group migration? Ejection and credential cut-off have security weight and are assumed in.
8. **Should `Check` read the access tables after cutover** (5.4 item 3)?
9. **Are the endpoints listed as probably unused in section 4 safe to delete?**

## History

- **2026-12-01.** First review of pear and the app against the proposals.
- **2026-12-02.** Refresh after the correctness PRs, one write path and concrete `spaces.Store`. Chose explicit handlers and `Caller` as methods on credential types.
- **2026-12-08.** Re-audit, pear only, at `3e703f0`.
- **2026-12-16.** This re-audit. Since the last one:
  - **The `Caller` migration finished** in seven steps (#1798, #1799, #1802, #1807, #1809, #1810, #1830, #1833). The request validator, `Validator`, `Method` and the success stub are deleted. Closed A1, A3, A4, A5, A8, A10 and GR1 for XRPC.
  - **Outbound requests**: one guarded forward core (#1795, closed N1 and N5); remote sync and LLM providers on the public client (#1789, #1790, closed N2 and most of N3); MCP `get_blob` checks the reference (#1791, closed G1).
  - **Storage**: `ListEvents` bounded and revs kept past the head (#1797); `store.go` split (#1804); the append-only oplog with one rev per batch (#1805); one event table with hard deletes (#1806, #1812). Closed S1 to S5.
  - **Background work**: remote sync on River (#1783); typed events dispatched to listeners (#1843); one event-log wake (#1842). Closed J4. River telemetry (#1787) and the logger order (J8); JSON error content type (#1792, J6); the River UI behind IAP as its own service (#1794, J3).
  - **Access tables** projected in each write's transaction (#1845).
  - **Layout**: `pearapp` and `pearserver` replaced by `internal/pear/{services,handlers,routes,server}` (#1846).
  - Open decisions 1, 2, 5 and 8 of the last audit were answered and are recorded in section 1.
