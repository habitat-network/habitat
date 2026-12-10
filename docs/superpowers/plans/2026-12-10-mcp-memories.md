# MCP memories Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** MCP clients can save org memories with `create_memory`. The user, never the model, picks who can see each memory: form elicitation for everyone/private, and a pear-pages share page (reached by URL elicitation) for specific members. Memories are searchable and appear in a permission-aware "Memories" page in the app.

**Architecture:**
- A trusted Go service, `internal/memory`, stages drafts in keyval and commits them.
- Org-wide memories go to an org-owned `org.atgrp.policy` space, `network.habitat.memory.space/self`.
- Narrower memories go to an org-owned relationspace space, one per memory.
- The note is always a record in the creator's repo.
- The MCP tool is written in the SDK's multi-round-trip style (`InputRequests`/`RequestState`). The SDK fulfils that style itself for older protocol versions, so one state machine serves every client.
- The share page uses the pear user session.
- The app mirrors notes and relation grants into its own D1 tables through a dedicated indexer domain.

**Tech Stack:**
- Go 1.26: go-sdk v1.9.0 (`github.com/modelcontextprotocol/go-sdk/mcp`), gorilla mux, keyval, atgrp, spaces, perms, spacepolicy.
- pear-pages: TanStack Router, vitest.
- App: TanStack Start, drizzle on D1, vitest with workers pool.

**Spec:** `docs/superpowers/specs/2026-12-10-mcp-memories-design.md`

## Global Constraints

- **NSIDs:** space type `network.habitat.memory.space` (`type: "space"`, `key: "any"`, title "Memory", collections `["network.habitat.memory.note"]`) and record `network.habitat.memory.note` (`key: "tid"`).
  - Note fields: `content` (string, required), `title` (string, optional), `createdBy` (did, required), `createdAt` (datetime, required), `client` (string, optional).
- **Shared space:** `at:space/<org>/network.habitat.memory.space/self`, policy `org.atgrp.policy` granting role `member` read and write. Created lazily, tolerating `spaces.ErrSpaceAlreadyExists`.
- **Per-memory space:** `at:space/<org>/network.habitat.memory.space/<tid>`, policy `network.habitat.relationspace.policy`.
  - The creator gets `manager`. Each chosen member gets `reader`.
  - Role check: in the FGA model `manager` ⊂ `writer` ⊂ `reader`, so the creator can read.
- **Record placement:** the note record is written to the **creator's repo** in the chosen space, with a fresh TID rkey.
- **Labels:** the audience choices are labelled exactly "Everyone in <org name>", "Private", "Specific people…". Never "Only me".
- **The model never chooses the audience:**
  - The tool has no audience input.
  - With no elicitation support the memory is saved Private.
- **Staging:** drafts are staged in keyval for **15 minutes**. keyval holds only temporary state (drafts and commit markers).
- **Tool wait:** the tool waits **about 5 minutes** for a URL-mode commit, and stops early if the request is cancelled.
- **Share page:** `<pear origin>/ui/memory/share?id=<stageID>`, with `elicitationId = stageID`. Endpoints:
  - `GET /ui-api/memory/share?id=`
  - `POST /ui-api/memory/share`
  - `POST /ui-api/memory/share/cancel`
- **Share page copy:**
  - After saving: "Saved. You can close this tab and return to your assistant."
  - Expired link: "This link has expired; ask your assistant to save the memory again."
- **Server instructions:** add one sentence to `serverInstructions`: "When the user asks you to remember something for their org, call create_memory."
- **Search:** `network.habitat.memory.note` is added to `searchconfig.DefaultCollections`.
- **App:** route `/g/$org/memories`; sidebar item "Memories" after Files. Permission filtering happens in the server query, never in the client.
- **Scope:** no new OAuth scope. No edit, delete, or re-sharing in v1.
- **Conventions:**
  - Go: `.claude/rules/go-conventions.md`. Constructors take interfaces; typedefs instead of raw types; no type assertions (write helpers that switch on concrete types the SDK defines, e.g. a type switch inside one small helper, and test that helper); handle or return errors, not both; TDD with the go-tdd skill.
  - TS: `typescript/AGENTS.md`; app conventions in `typescript/apps/app/README.md`. Indexer handlers are idempotent, keyed on the event uri, and skip unparseable records.
- **Commits:** end every commit with:
  ```
  Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
  Claude-Session: https://claude.ai/code/session_012xT9BhrvCD6sDeyCwXMNqh
  ```
  Never stage `go.mod`/`go.sum` changes unless the task adds a dependency.
- **Environment:**
  - Tests that need Docker (testcontainers: mcpserver, spaces, search, pearserver, keyval) can't run in this environment. Run what can run, and record the Docker-backed ones as "CI only".
  - `go build ./...`, `golangci-lint run <pkgs>` and the TS test suites must pass locally.

## Review Focus

1. **The same draft committed twice at once** (page double-click, or page and tool) → exactly one space and one record, and both callers get the same URI.
   - Test: `TestCommitConcurrentOnce` (Task 3).
2. **A commit that fails halfway** (space created, record write fails), then retried → no second space; the retry finishes into the same space and rkey.
   - Test: `TestCommitRetryAfterPartialFailure` (Task 3).
3. **A "specific people" list containing the creator, duplicates, non-members, or nobody:**
   - creator and duplicates are dropped;
   - any non-member is rejected (`ErrNotMember`, 400 on the page);
   - an empty list is rejected (`ErrNoMembers`).
   - Tests: Task 3, and `TestShareRejectsNonMember` (Task 6).
4. **A member outside the audience** → no `get_record`, no search hit, no app row.
   - Tests: `TestGetRecordMemoryOutsiderDenied` (Task 5), `TestSearchMemoryScopedToAudience` (Task 5), `memoriesFor` outsider case (Task 8).
5. **Memory text in the MCP audit log.** The audit middleware stores every tool call's arguments, and org admins who can configure MCP see all calls on the app's activity page. Unredacted, that would show a private memory's text to admins who were not granted access.
   - `create_memory` arguments are redacted before the audit entry is recorded.
   - Test: `TestCreateMemoryAuditRedactsContent` (Task 4).
6. **The stage expires, or is discarded, while the tool waits on the URL step** → the tool returns "nothing was saved" (not a hang, not an error loop); the page shows the expired copy.
   - Tests: `TestCreateMemoryURLStageExpires` (Task 4); the expired-page test (Task 7).

---

### Task 1: Lexicons, generated code, permissions embed, default search collection

**Files:**
- Create: `lexicons/network/habitat/memory/space.json`, `lexicons/network/habitat/memory/note.json`
- Modify: `lexicons/atgrp.go` (add `network/habitat/memory/space.json` to the `HabitatPermissions` `//go:embed` lines)
- Modify: `internal/searchconfig/store.go:29` (`DefaultCollections`)
- Generated: `api/habitat/memory_*.go` (`moon run go/api:generate`), `typescript/api/src/generated/**` (`moon run typescript/api:generate`)
- Test: `internal/scope/parse_test.go`, `internal/searchconfig/store_test.go` (or the existing defaults test file)

**Interfaces:**
- Produces:
  - the generated Go record struct for `network.habitat.memory.note` (lexgen naming, expected `habitat.NetworkHabitatMemoryNote` with `Content`, `Title *string`, `CreatedBy`, `CreatedAt`, `Client *string`). Later tasks use whatever name lexgen emits.
  - TS `network.habitat.memory.note` and `network.habitat.memory.space` in `@habitat/api` (or whatever the package is named).

- [ ] **Step 1: Write failing tests.**
  - `TestDefaultCollectionsIncludeMemoryNote`: `slices.Contains(searchconfig.Defaults(), syntax.NSID("network.habitat.memory.note"))`.
  - In `internal/scope`, a test asserting the parsed space-type table (whatever `parse.go:175` builds) knows `network.habitat.memory.space`, with title "Memory" and collections `["network.habitat.memory.note"]`. Follow the existing assertion for `network.habitat.docs`.
- [ ] **Step 2: Run them.** `go test ./internal/searchconfig/ ./internal/scope/` should FAIL on both new tests.
- [ ] **Step 3: Write the two lexicon JSON files.** Model them on `lexicons/network/habitat/docs.json` and `lexicons/network/habitat/docs/markdown.json`, with the fields in Global Constraints. Note descriptions should say the record lives in the creator's repo.
- [ ] **Step 4: Embed and register.**
  - Add the space lexicon to the `HabitatPermissions` embed.
  - Add the note NSID to `DefaultCollections`.
  - Run `moon run go/api:generate` and `moon run typescript/api:generate`.
- [ ] **Step 5: Verify.**
  - `go build ./...` passes.
  - `go test ./internal/searchconfig/ ./internal/scope/` passes.
  - `git status` shows only the lexicons, `atgrp.go`, `store.go`, the tests and the generated files.
- [ ] **Step 6: Commit.** Message `feat(lexicons): add network.habitat.memory space and note`.

### Task 2: Org roster and profile views for trusted callers

**Files:**
- Modify: `internal/atgrp/store.go` (add `ListMembers`)
- Modify: `internal/pearserver/actor_get_profiles.go` (export `ProfileViews`)
- Test: `internal/atgrp/store_test.go`, `internal/pearserver/actor_get_profiles_test.go`

**Interfaces:**
- Produces:
  - `func (s *Store) ListMembers(ctx context.Context, group syntax.DID) ([]syntax.DID, error)` (atgrp).
    - It returns the rkeys (member DIDs) of `org.atgrp.membership` records in `MembersSpace(group)`, sorted, and excludes the group DID itself.
    - It returns `spaces.ErrSpaceNotFound` (wrapped) for a non-org.
  - `func (p *PearServer) ProfileViews(ctx context.Context, dids []syntax.DID) []habitat.NetworkHabitatActorGetProfilesProfileView`, an exported wrapper over `buildProfileViews`.

- [ ] **Step 1: Write failing tests.**
  - `TestListMembers`: in an org with admin A and member B, the result equals `[]syntax.DID{A, B}` sorted.
  - `TestListMembersNotAGroup`: `errors.Is(err, spaces.ErrSpaceNotFound)`.
  - `TestProfileViewsReturnsHandle`: modelled on the existing getProfiles test; one DID in, one view out, carrying its handle.
- [ ] **Step 2: Run them.** `go test ./internal/atgrp/ -run ListMembers` and `go test ./internal/pearserver/ -run ProfileViews` should FAIL to compile. These are Docker-backed, so record them as CI only if Docker is absent; `go vet` must still pass.
- [ ] **Step 3: Implement.** Use `spaces.Store.ListRecords(ctx, MembersSpace(group), group, &MembershipCollection)`, following `store.go:397`.
- [ ] **Step 4: Verify.** `go build ./... && golangci-lint run ./internal/atgrp/... ./internal/pearserver/...` reports 0 issues, and the tests pass where Docker exists.
- [ ] **Step 5: Commit.** Message `feat(atgrp): list org members; export profile views`.

### Task 3: Memory service (`internal/memory`)

**Files:**
- Create: `internal/memory/memory.go` (types, `Service`, `New`), `internal/memory/stage.go` (keyval staging), `internal/memory/commit.go`
- Test: `internal/memory/memory_test.go`, using in-memory fakes for the interfaces below plus `keyval_testutil.New(t)`. That keeps it Docker-free if keyval_testutil is; if not, add a tiny in-memory `keyval.Store` fake in the test.

**Interfaces:**
- Consumes: `atgrp.Store.IsMember`, `atgrp.Store.CreateSpace`, `spacepolicy.Lifecycle.Create`, `perms.Store.SetUserRelation`, `spaces.Store.PutRecord`, `spaces.MarshalRecord`, and the Task 1 note struct.
- Produces (package `memory`):
  ```go
  type StageID string
  type Draft struct { Org, Creator syntax.DID; Title, Content, Client string }
  type Audience interface{ isAudience() }
  type Everyone struct{}; type Private struct{}; type Members struct{ DIDs []syntax.DID }
  type State int // StatePending, StateCommitted
  type Status struct { State State; Draft Draft; URI habitat_syntax.SpaceRecordURI }
  var ErrNotFound, ErrNotCreator, ErrNotMember, ErrNoMembers, ErrCommitInProgress, ErrInvalidDraft error
  const StageTTL = 15 * time.Minute
  const MaxContentBytes = 32 << 10; const MaxTitleRunes = 200; const MaxMembers = 50
  type Groups interface { IsMember(ctx, group, actor syntax.DID) (bool, error); CreateSpace(ctx, group syntax.DID, spaceType syntax.NSID, skey habitat_syntax.SpaceKey, policy spaces.Policy) (habitat_syntax.SpaceURI, error) }
  type Lifecycle interface { Create(ctx, authority syntax.DID, spaceType syntax.NSID, skey habitat_syntax.SpaceKey, policy spaces.Policy) (habitat_syntax.SpaceURI, error) }
  type Relations interface { SetUserRelation(ctx, did syntax.DID, space habitat_syntax.SpaceURI, role habitat_syntax.SpaceRole) (habitat_syntax.SpaceRecordURI, error) }
  type Records interface { PutRecord(ctx, space habitat_syntax.SpaceString, repo syntax.DID, collection syntax.NSID, rkey syntax.RecordKey, value spaces.MarshaledRecord) (habitat_syntax.SpaceRecordURI, *cid.Cid, error) }
  func New(kv keyval.Store, groups Groups, lifecycle Lifecycle, relations Relations, records Records, now func() time.Time) *Service
  func (s *Service) Stage(ctx context.Context, d Draft) (StageID, error)
  func (s *Service) Commit(ctx context.Context, id StageID, actor syntax.DID, a Audience) (habitat_syntax.SpaceRecordURI, error)
  func (s *Service) Status(ctx context.Context, id StageID, actor syntax.DID) (Status, error)
  func (s *Service) Discard(ctx context.Context, id StageID, actor syntax.DID) error
  func SelfSpace(org syntax.DID) habitat_syntax.SpaceURI
  const SpaceType syntax.NSID = "network.habitat.memory.space"; const NoteCollection syntax.NSID = "network.habitat.memory.note"
  ```

**Decisions:**
- **Stage IDs** are 128 random bits as lowercase unpadded base32. They are not TIDs, because they travel in URLs.
- **Keys fixed at stage time.** `Stage` checks membership and validates the draft:
  - non-empty trimmed content;
  - content ≤ `MaxContentBytes`;
  - title ≤ `MaxTitleRunes`;
  - otherwise `ErrInvalidDraft`.

  It then generates the per-memory space key and the record rkey up front (`syntax.NewTIDNow(0)` each) and stores both with the draft. Retries and concurrent commits therefore converge on the same space and rkey. That is the idempotency mechanism.
- **Commit:**
  1. Load the stage. A missing one is `ErrNotFound`; actor ≠ creator is `ErrNotCreator`. If it is already committed, return the stored URI.
  2. `PutIfAbsent` a lock key (`lock:<id>`, 1-minute TTL). If it is already held, return `ErrCommitInProgress`.
  3. Re-check membership (`ErrNotMember`).
  4. Normalise `Members`: drop the creator, drop duplicates, check each is a member (`ErrNotMember`), cap at `MaxMembers`. If none remain, return `ErrNoMembers`.
  5. Create the space, tolerating already-exists.
     - Everyone: `groups.CreateSpace(org, SpaceType, "self", Policy{Type: PolicyAtgrp, Grants: [{Role: atgrp.MemberRole, Read: true, Write: true}]})`.
     - Otherwise: `lifecycle.Create(org, SpaceType, <stage skey>, Policy{Type: PolicyRelationSpace})`, then `SetUserRelation(creator, manager)` and `SetUserRelation(m, reader)` for each member.
  6. `PutRecord` into the creator's repo, collection `NoteCollection`, stage rkey, value `{content, title?, createdBy: creator, createdAt: now, client?}`.
  7. Overwrite the stage with the committed marker, keeping the URI and dropping the content, with a fresh `StageTTL`.
  8. Delete the lock. The delete is deferred from step 2, so a failed commit releases the lock too and can be retried at once.
- **Status and Discard:** both enforce the creator check. Discard of a committed stage is a no-op success.

- [ ] **Step 1: Write failing tests.** Fakes record calls; table-driven where natural.
  - `TestStageRejectsNonMember`: `ErrNotMember`.
  - `TestStageRejectsInvalidDraft`: empty or whitespace content, content of `MaxContentBytes+1`, or a title of 201 runes gives `ErrInvalidDraft`.
  - `TestCommitEveryone`: `CreateSpace` is called with `SelfSpace(org)`'s key "self" and the member grant; the record goes to the creator's repo in `SelfSpace(org)`; no relations are set.
  - `TestCommitEveryoneSpaceExists`: `CreateSpace` returning `spaces.ErrSpaceAlreadyExists` still writes the record.
  - `TestCommitPrivate`: `lifecycle.Create` with the relationspace policy; exactly one relation, creator=manager.
  - `TestCommitMembers`: input `[B, creator, B, C]` gives relations creator=manager, B=reader, C=reader.
  - `TestCommitMembersRejectsNonMember`: `ErrNotMember`, with no space created.
  - `TestCommitMembersEmpty`: `ErrNoMembers` for `Members{}` and for `Members{[creator]}`.
  - `TestCommitNotCreator`: `ErrNotCreator` from Commit, Status and Discard for another DID.
  - `TestCommitTwiceSameURI`: the second Commit returns an equal URI, with exactly one `PutRecord` call.
  - `TestCommitConcurrentOnce`: 8 goroutines commit the same stage. Exactly one `PutRecord`; every caller gets either the URI or `ErrCommitInProgress`; a follow-up Commit returns the URI.
  - `TestCommitRetryAfterPartialFailure`: `PutRecord` fails once. The second Commit succeeds, `lifecycle.Create` is called with the same skey both times (the second returning already-exists), and the URI's rkey equals the stage rkey.
  - `TestCommitAfterLeavingOrg`: membership revoked after Stage gives `ErrNotMember`.
  - `TestStatusLifecycle`: pending (with Draft), then committed (with URI and empty content), then after Discard or expiry `ErrNotFound`. Drive expiry by putting with a negative TTL through the fake clock, or by testing against the keyval TTL.
- [ ] **Step 2: Run them.** `go test ./internal/memory/` should FAIL to compile.
- [ ] **Step 3: Implement** per the Decisions above.
- [ ] **Step 4: Verify.**
  - `go test -race ./internal/memory/` passes.
  - `golangci-lint run ./internal/memory/...` reports 0 issues.
- [ ] **Step 5: Wire it.**
  - In `cmd/pear/components.go`, build `memory.New(kv.Namespace("memory_stage"), groups, spaceLifecycle, permStore, spacesStore, time.Now)`.
  - Add `Memories *memory.Service` to `pearapp.App`.
  - `go build ./...` passes.
- [ ] **Step 6: Commit.** Message `feat(memory): stage and commit org memories`.

### Task 4: `create_memory` MCP tool

**Files:**
- Create: `internal/mcpserver/memory.go` (handler and state machine), `internal/mcpserver/memory_test.go`
- Modify:
  - `internal/mcpserver/audit.go` (redact `create_memory` arguments)
  - `internal/mcpserver/overrides.go` (option `WithMemories(m Memories)`)
  - `internal/mcpserver/mcpserver.go` (register the tool in `newMCPServer` when the option is set; add the instructions sentence)
  - the tool-list tests (`tools_test.go:219` and others)
  - `cmd/pear/main.go` (pass `mcpserver.WithMemories(app.Memories)`)

**Interfaces:**
- Consumes: the Task 3 `Service` methods, through an interface in mcpserver:
  ```go
  type Memories interface {
    Stage(ctx, memory.Draft) (memory.StageID, error)
    Commit(ctx, memory.StageID, syntax.DID, memory.Audience) (habitat_syntax.SpaceRecordURI, error)
    Status(ctx, memory.StageID, syntax.DID) (memory.Status, error)
    Discard(ctx, memory.StageID, syntax.DID) error
  }
  ```
  Also `sessionAt(req, org)` (creator = `session.Actor`), the server's `origin` (`https://<domain>`), `dir` (org name for the prompt), and `req.ClientCapabilities()`.
- Produces:
  - tool `create_memory`. Input `{content string (required), title string (optional)}`. Output `{saved bool, uri string (omitempty), audience string (omitempty: "everyone"|"private"|"members"), message string}`.
  - `func WithMemories(m Memories) Option`.

**State machine** (one handler, multi-round-trip style; input request keys are the step names):

| Incoming call | Action |
| --- | --- |
| first call, client has no elicitation | Stage, then Commit `Private`. Message says it was saved privately because the client can't ask who to share with. |
| first call, form supported | Stage. Return `InputRequests{"audience": form}` with `RequestState = stageID`. |
| first call, URL only | Stage. Return `InputRequests{"share": url}` with `RequestState = stageID`. |
| retry with `audience` accept `everyone` / `private` | Commit that audience. |
| retry with `audience` accept `specific` | Return `InputRequests{"share": url}` with the same state. |
| retry with `audience`/`share` decline or cancel | Discard. `saved:false`, "Nothing was saved." |
| retry with `share` accept | Poll `Status` every 500ms until committed, `ErrNotFound`, `ctx.Done()` or 5 minutes. Committed: return the URI and send `NotifyElicitationComplete` (best effort, error logged at debug and ignored, only when `req.Session != nil`). Not found: `saved:false`, "The share link expired or was cancelled; nothing was saved." Timeout: `saved:false`, "The memory will be saved when you finish on the share page." |
| retry whose stage is gone (`ErrNotFound` from Commit/Status) | Tool error result asking the model to call `create_memory` again. |

- **Reading a call:**
  - A call with no `RequestState` is a first call. Any other call is a retry.
  - A retry uses the staged draft and ignores the call's `content`/`title` arguments.
  - If a retry carries both keys, `share` wins over `audience`.
  - A retry with a `RequestState` but neither key is a tool error asking the model to call `create_memory` again.
- **Audit redaction:** in `internal/mcpserver/audit.go`, `toolCallEntry` records `create_memory` arguments as `{"content":"[redacted, N bytes]","title":"[redacted]"}` (title only when one was given). Each round of a multi-round call is its own audit entry; that is accepted.
- **Form schema:** a single required string property `audience`, offered as `oneOf` const/title pairs:
  - `{"const":"everyone","title":"Everyone in <org name>"}`
  - `{"const":"private","title":"Private"}`
  - `{"const":"specific","title":"Specific people…"}`, included only when the client also supports URL mode.

  Message: "Who should be able to see this memory?". The org name is the org handle from `dir.LookupDID`, falling back to "your organization". If the SDK's schema validation rejects `oneOf`, use `enum` with the three consts, and record that in the report.
- **URL elicitation:** `Mode: "url"`, `URL: origin + "/ui/memory/share?id=" + id`, `ElicitationID: id`, message "Choose who can see this memory".
- **Client name:** `Draft.Client` is the client's `Implementation.Name`. Read it from the initialize params when available; on 2026-07-28 stateless requests, read it from the per-request client info if the SDK exposes it; otherwise leave it empty.
- **Reading input responses:** one helper, `elicitResult(m mcp.InputResponseMap, key string) (*mcp.ElicitResult, bool)`. It is the only place that inspects the concrete type, and it uses a type switch.
- **Errors:** service errors map to tool error results (`IsError: true`) with short text:
  - `ErrInvalidDraft` → "content is required and must be under 32 KB; title under 200 characters"
  - `ErrNotMember` → "you are not a member of this organization"

- [ ] **Step 1: Write failing tests.** Use the real in-process server via `newSessionTestServer(t, tokens, nil, WithMemories(fake))` with a fake `Memories`. Add a `connectWith(t, url, org, token, *mcp.ClientOptions, *mcp.ClientSessionOptions)` helper next to `connectTo`.
  - `TestCreateMemoryNoElicitationSavesPrivate`: a client with no handler. Commit is called with `memory.Private{}`; the output has `audience:"private"`; the message mentions "privately".
  - `TestCreateMemoryFormEveryone` and `TestCreateMemoryFormPrivate`: a form-only client answering accept with `{"audience": "everyone"|"private"}` gives the matching Commit audience. Run both under the default protocol (2026-07-28) **and** under `ProtocolVersion: "2025-11-25"` (subtests).
  - `TestCreateMemoryFormOffersSpecificOnlyWithURL`: the form schema has 2 options for a form-only client and 3 for a form+url client.
  - `TestCreateMemoryDecline`: decline gives Discard called, `saved:false`, no Commit.
  - `TestCreateMemorySpecificPeopleURL`: form+url client answering `specific`. The URL step's params have `Mode=="url"`, a URL equal to `https://habitat.example/ui/memory/share?id=<id>` and `ElicitationID==<id>`. The client accepts while the fake flips Status to committed; the result has that URI.
  - `TestCreateMemoryURLStageExpires`: after the URL accept, the fake Status returns `ErrNotFound`; the result is `saved:false` with "expired". It must return in under 2s.
  - `TestCreateMemoryActsAsSessionActor`: a group session `groupSession(org, member, …)` makes the Draft's `Creator == member` and `Org == testOrg`.
  - `TestCreateMemoryManualRoundTrip`: a client with `MultiRoundTripOptions{Disabled: true}` (check the exact field in SDK `client.go`). The first call returns `NeedsInput()` with key `audience` and non-empty `RequestState`. Retrying with `InputResponses{"audience": accept everyone}` and that state commits.
  - `TestCreateMemoryAuditRedactsContent`: with `WithAuditLog(fake)`, the recorded entry for a `create_memory` call has tool `create_memory`, and its `Arguments` contain neither the content string nor the title string.
  - `TestCreateMemoryRetryIgnoresArguments`: a manual retry that changes `content` still commits the staged text.
  - `TestCreateMemoryRetryWithoutResponse`: a retry with `RequestState` and no input responses is a tool error, with no Commit.
  - Update `TestMCPServerToolsList_NoConnectedServers`: unchanged without the option; a new subtest with `WithMemories` expects `["create_memory","get_blob","get_record"]`.
  - Update `TestMCPServerInstructions` so it still passes with the new sentence.
- [ ] **Step 2: Run them.** `go test ./internal/mcpserver/ -run 'CreateMemory|ToolsList|Instructions'` should FAIL. This package is Docker-backed: if Docker is absent, verify compilation with `go vet ./internal/mcpserver/` and record the tests as CI only.
- [ ] **Step 3: Implement** per the state machine.
- [ ] **Step 4: Verify.**
  - `go build ./...` passes.
  - `golangci-lint run ./internal/mcpserver/...` reports 0 issues.
  - The tests pass where Docker exists.
- [ ] **Step 5: Commit.** Message `feat(mcp): create_memory tool with elicitation`.

### Task 5: Read access holds for memories (get_record and search)

**Files:**
- Test: `internal/mcpserver/memory_access_test.go`, `internal/search/memory_test.go` (or next to `searcher_test.go:104`)
- Modify: only if a test fails, in which case fix the root cause in the package that owns it.

**Interfaces:**
- Consumes: the real `memory.Service` (Task 3) built on the test host's real stores (`setupHost(t)` in mcpserver; the searcher test fixtures in search).

- [ ] **Step 1: Write tests.**
  - `TestGetRecordMemoryReadableByAudience`: a note committed `Members{[B]}` by A. `get_record` on its URI succeeds as A and as B.
  - `TestGetRecordMemoryOutsiderDenied`: the same note fetched as member C gives an unauthorized tool error.
  - `TestGetRecordMemoryEveryone`: a `self` space note is readable by C.
  - `TestSearchMemoryScopedToAudience`: index a private note by A and an everyone note. Searching their shared distinctive word returns both for A and only the everyone note for C.
- [ ] **Step 2: Run them.** `go test ./internal/mcpserver/ -run Memory` and `go test ./internal/search/ -run Memory` pass in CI (Docker). Locally, `go vet` passes. Any failure is a real access bug: fix it, and add the fix to this task's commit with a note in the report.
- [ ] **Step 3: Commit.** Message `test(memory): read access via get_record and search`.

### Task 6: Share endpoints (`/ui-api/memory/share`)

**Files:**
- Create: `internal/memory/sharehttp/sharehttp.go`, `internal/memory/sharehttp/sharehttp_test.go`
- Modify: `cmd/pear/main.go` (mount next to `UserSessionPath`, around line 252), `cmd/pear/components.go` (construct)

**Interfaces:**
- Consumes:
  - Task 3 service methods;
  - Task 2 `ListMembers` and `ProfileViews`;
  - `usersession.Manager.Read(ctx, w, r) (usersession.Session, bool, error)`;
  - `identity.Directory` for the org handle.
- Produces:
  ```go
  const Path = "/ui-api/memory/share"; const CancelPath = "/ui-api/memory/share/cancel"
  type Sessions interface { Read(ctx context.Context, w http.ResponseWriter, r *http.Request) (usersession.Session, bool, error) }
  type Roster interface { ListMembers(ctx context.Context, group syntax.DID) ([]syntax.DID, error) }
  type Profiles interface { ProfileViews(ctx context.Context, dids []syntax.DID) []habitat.NetworkHabitatActorGetProfilesProfileView }
  type Memories interface { /* Status, Commit, Discard as in Task 4 */ }
  func New(m Memories, sessions Sessions, roster Roster, profiles Profiles, dir identity.Directory, origin string) *Handler
  func (h *Handler) HandleGet(w, r); HandleCommit(w, r); HandleCancel(w, r)
  ```
- Wire format (JSON):
  - `GET ?id=` → 200 with:
    ```
    {"status":"pending"|"committed", "uri"?,
     "draft"?: {"title","content"},
     "org": {"did","name"},
     "members"?: [{"did","handle","displayName"?,"avatar"?}]}
    ```
    The pending response carries the draft and the members (excluding the creator). The committed response carries only the URI and the org.
  - `POST` body `{"id": string, "audience": {"kind":"everyone"|"private"|"members", "members"?: [did]}}` → 200 `{"uri"}`.
  - `POST cancel` body `{"id"}` → 204.
  - Errors:

    | Status | Cause |
    | --- | --- |
    | 401 | no session |
    | 403 | `ErrNotCreator` (body has no draft fields) |
    | 404 | `ErrNotFound` |
    | 400 | `ErrNotMember`, `ErrNoMembers`, bad JSON or audience |
    | 409 | `ErrCommitInProgress` |
    | 415 | non-JSON POST |
- **CSRF:** POSTs go through a `*http.CrossOriginProtection` built in `New` with `AddTrustedOrigin(origin)` (403 when refused), and require `Content-Type: application/json`. Every response sets `Cache-Control: no-store`. Bodies are capped with `http.MaxBytesReader` (4096 bytes).
- **Mounting:** with explicit methods: `GET` on Path, `POST` on Path, `POST` on CancelPath.

- [ ] **Step 1: Write failing tests.** `httptest` with fakes:
  - `TestShareGetNoSession` → 401.
  - `TestShareGetWrongUser` → 403, and the body does not contain the draft content string.
  - `TestShareGetPending`: draft, org name and members; the creator is absent from members.
  - `TestShareGetExpired` → 404.
  - `TestShareCommitEveryone`, `TestShareCommitMembers`: Commit receives the right `memory.Audience`.
  - `TestShareRejectsNonMember` → 400.
  - `TestShareCommitInProgress` → 409.
  - `TestShareCrossSitePost`: `Sec-Fetch-Site: cross-site` → 403 and no Commit.
  - `TestShareNonJSONPost` → 415.
  - `TestShareCancel` → 204, with Discard called.
- [ ] **Step 2: Run them.** `go test ./internal/memory/sharehttp/` should FAIL.
- [ ] **Step 3: Implement and wire.** Construct with `app.Memories`, `app.UserSessions`, `groups`, the PearServer (as `Profiles`), `app.HiveDir` (the same directory the MCP server uses) and `"https://"+domain`. Mount the routes in `main.go`.
- [ ] **Step 4: Verify.**
  - `go test ./internal/memory/...` passes.
  - `go build ./...` passes.
  - `golangci-lint run ./internal/memory/...` reports 0 issues.
- [ ] **Step 5: Commit.** Message `feat(memory): share endpoints for the pear-pages share page`.

### Task 7: pear-pages share page `/ui/memory/share`

**Files:**
- Create: `typescript/apps/pear-pages/src/routes/memory/share.tsx`, `typescript/apps/pear-pages/src/lib/memoryShare.ts` (fetch helpers and types), `typescript/apps/pear-pages/src/lib/memoryShare.test.ts`, `typescript/apps/pear-pages/src/routes/memory/share.test.tsx`

**Interfaces:**
- Consumes:
  - `requireSession()` from `src/lib/session.ts` (in the route `loader`);
  - the Task 6 wire format;
  - `BrandShell`/`pageTitle` from `src/components/Brand.tsx`;
  - `internal/components/ui`.
- Produces:
  - `fetchShare(id: string): Promise<ShareLoad>`, where `ShareLoad = {kind:"pending", draft, org, members} | {kind:"committed", org} | {kind:"expired"} | {kind:"forbidden"}`. It maps 404→expired and 403→forbidden, and throws on anything else.
  - `commitShare(id, audience)` and `cancelShare(id)`. Both POST with `content-type: application/json`.

- **Page layout** follows the spec mock:
  - the draft (title, then the content preview);
  - "Who can see it?" radios: "Everyone in {org.name}", "Private", "Specific people";
  - when Specific is chosen, a member search input filtering by handle or display name, with removable chips;
  - buttons Cancel and "Save memory". Save is disabled for Specific with no chips.
- **States:**
  - saved → "Saved. You can close this tab and return to your assistant.";
  - expired → "This link has expired; ask your assistant to save the memory again.";
  - forbidden → "This memory belongs to someone else." (no draft content);
  - cancelled → "Cancelled. Nothing was saved.";
  - a 409 on save → "Already saving…", then a refetch.
- **`validateSearch`:** `id` is a non-empty string; otherwise render the expired state.

- [ ] **Step 1: Write failing tests.**
  - `memoryShare.test.ts`: `fetch` stubbed with `vi.stubGlobal`. 404→expired, 403→forbidden, 200 pending→pending. `commitShare` sends the JSON body `{id, audience:{kind:"members", members:[…]}}` with the content-type header.
  - `share.test.tsx` (`// @vitest-environment jsdom`, testing-library, following `McpServerPicker.test.tsx`):
    - pending renders the three choices, with Save disabled for Specific until a member is picked;
    - Save shows the saved copy;
    - the expired load shows the expired copy;
    - forbidden shows no content.
- [ ] **Step 2: Run them.** `cd typescript/apps/pear-pages && pnpm exec vitest run src/lib/memoryShare.test.ts src/routes/memory/share.test.tsx` should FAIL.
- [ ] **Step 3: Implement**, and regenerate the route tree (dev or build regenerates `routeTree.gen.ts`).
- [ ] **Step 4: Verify.**
  - The vitest command above passes.
  - `moon run pear-pages:lint-check pear-pages:format-check pear-pages:build` passes.
- [ ] **Step 5: Commit.** Message `feat(pear-pages): memory share page`.

### Task 8: App index — memories domain, tables, permission-aware query

**Files:**
- Modify: `typescript/apps/app/src/db/schema.ts` (tables `memories`, `memory_access`), `typescript/apps/app/src/server/index/indexer.ts` (dedicated type and registration), `typescript/apps/app/src/db/orgIndex.ts` (`deleteOrgIndex`)
- Create:
  - `typescript/apps/app/src/server/memories/sink.ts` (`memoriesDomain(db)`, `MEMORY_SPACE_TYPE`);
  - `typescript/apps/app/src/db/memories.ts` (`upsertMemory`, `deleteMemory`, `upsertMemoryAccess`, `deleteMemoryAccess`, `memoriesFor`, `memoryAudiences`);
  - the migration `typescript/apps/app/drizzle/0009_memories.sql` via `pnpm db:generate`, renamed;
  - tests `typescript/apps/app/test/memorySink.test.ts` and `typescript/apps/app/test/memoriesIndex.test.ts`.

**Interfaces:**
- Produces:
  - `memories`: `uri` pk, `space_uri`, `org_did`, `author_did`, `title` (nullable), `content`, `client` (nullable), `created_at`. Index `(org_did, created_at)`.
  - `memory_access`: `subject_did`, `space_uri`, `uri`, `relation`, `updated_at`. pk `(subject_did, space_uri)`; index on `uri`. Tombstones carry only the uri.
  - `memoriesFor(db, viewerDid: string, orgDid: string): Promise<MemoryRow[]>`: rows where `org_did = orgDid` AND (`space_uri = selfSpaceUri(orgDid)` OR the viewer has a `memory_access` row on `space_uri`), ordered by `created_at` desc.
  - `memoryAudiences(db, spaceUris: string[]): Promise<Map<string, {kind:"everyone"} | {kind:"private"} | {kind:"members", count:number}>>`:
    - the `self` space is everyone;
    - only a `manager`/`owner` row is private;
    - otherwise members, with `count` = the number of distinct subjects, creator included.
  - `selfSpaceUri(org) = "at:space/" + org + "/network.habitat.memory.space/self"`.
- **Domain:**
  - Collections: `network.habitat.memory.note` (put → `upsertMemory` from the parsed record, keyed on the event uri; the org is the space authority; del → `deleteMemory`) and `network.habitat.relationship.userRelation` (put/del → access rows, as `handleUserRelation` does in `docs/sink.ts:340`).
  - `author_did` is the repo the record lives in, never the record's `createdBy` field. Members can write to the shared space with their own tokens, so `createdBy` can be forged; the repo cannot.
  - A `userRelation` record counts only when it lives in the space authority's (the org's) repo, which is where pear writes grants. One in any other repo is ignored.
  - `spaceDeleted` deletes both tables' rows for that space.
  - Unparseable records are skipped.
  - Register it in `indexer.ts` and add `MEMORY_SPACE_TYPE` to `dedicated`, so docs never sees memory spaces.

- [ ] **Step 1: Write failing tests.**
  - `memorySink.test.ts`, using `test/events.ts` (`putEvent`, `delEvent`, `spaceDeletedEvent`, `indexEvents`):
    - a note put makes a row;
    - replaying is idempotent;
    - a del removes the row;
    - a userRelation put/del makes and removes an access row;
    - a userRelation in a non-authority repo makes no access row;
    - a note whose `createdBy` names someone else is stored with `author_did` = the event repo;
    - `spaceDeleted` clears both;
    - a bad record is skipped;
    - **a memory-space event produces no row in `docs`/`doc_access`**.
  - `memoriesIndex.test.ts`:
    - a viewer sees a self-space memory;
    - a viewer sees a private memory where they hold an access row;
    - an outsider does not see it;
    - another org's memories are never returned;
    - `memoryAudiences` returns everyone / private / members(2) correctly;
    - `deleteOrgIndex` clears both tables (follow `orgIndexReset.test.ts`).
- [ ] **Step 2: Run them.** `cd typescript/apps/app && pnpm test -- memorySink memoriesIndex` should FAIL.
- [ ] **Step 3: Implement.** Write schema, migration (`pnpm db:generate`, rename to `0009_memories`), db functions, domain and registration.
- [ ] **Step 4: Verify.** `pnpm test` (the whole app suite) passes, and `moon run app:lint-check app:typecheck` (or the app's equivalent tasks in its `moon.yml`) passes.
- [ ] **Step 5: Commit.** Message `feat(app): index memories with permission-aware listing`.

### Task 9: App Memories page

**Files:**
- Create:
  - `typescript/apps/app/src/server/fns/memories.ts` (`listMemories`);
  - `typescript/apps/app/src/lib/queries/memories.ts` (`memoriesQuery`);
  - `typescript/apps/app/src/routes/_member/g.$org/memories.tsx`;
  - `typescript/apps/app/src/components/Markdown.tsx`;
  - `typescript/apps/app/test/memories.server.test.ts`.
- Modify: `typescript/apps/app/src/components/shell/AppSidebar.tsx` (add "Memories" after Files in `groupItems`, `lucide-react` icon `Brain` or `NotebookPen`, extend `GroupPath`), and `typescript/apps/app/package.json` if a markdown dependency is added.

**Interfaces:**
- Consumes: Task 8 `memoriesFor` and `memoryAudiences`; `orgFn`/`orgInput`/`query`; `getProfiles` (as `listDocs` does in `src/server/fns/docs.ts:146`).
- Produces: `listMemories` returns `{memories: Array<{uri, title: string|null, content, client: string|null, createdAt, author: {did, handle?, displayName?}, audience: {kind:"everyone"}|{kind:"private"}|{kind:"members", count}}>}` for the signed-in member.

**Page:**
- `PageHeader` "Memories" with a search input. It filters client-side, case-insensitively, on title + content.
- Filter tabs: "All", "Shared with everyone", "Private & shared with me". They map to audience everyone vs not.
- Rows show:
  - the title, falling back to the first non-empty line of content, truncated;
  - a one-line content preview;
  - the audience label: "Everyone", "Private", or "N people" with N = `count` (which already includes the creator);
  - the author ("You" when it is the viewer);
  - the relative age.
- Selecting a row (`selected` search param, as in `files.tsx`) opens a detail panel with:
  - the rendered markdown;
  - "Who can see it": the same label;
  - "Saved by <client>" when `client` is set.
- Empty state: "No memories yet. Assistants connected to Habitat over MCP can save memories here."
- Polling as in `files.tsx` (`refetchInterval: POLL_MS`).
- **Markdown:** use `@tanstack/markdown` (already used by `apps/brain`) at the same version brain pins. Wrap it in `Markdown.tsx`, and keep raw HTML disabled. If that package is not usable in the Workers/React setup, fall back to rendering the text with `white-space: pre-wrap`, and record that in the report.

- [ ] **Step 1: Write failing tests.** `memories.server.test.ts`, following `test/files.server.test.ts` and the `fakeGroup`/`fakeOAuth` helpers:
  - `listMemories` for viewer B returns the self memory and the memory B was granted, not C's private one;
  - a non-member is rejected by the org gate;
  - the audience labels come through.
- [ ] **Step 2: Run them.** `pnpm test -- memories.server` should FAIL.
- [ ] **Step 3: Implement** the server fn, query, route, sidebar item and Markdown component.
- [ ] **Step 4: Verify.**
  - `pnpm test` passes.
  - The app's lint, typecheck and build moon tasks pass.
  - A manual render check (`pnpm dev` with Playwright screenshot of `/g/<org>/memories` with seeded rows) if the dev server can run here; otherwise record it as not run.
- [ ] **Step 5: Commit.** Message `feat(app): memories page`.

### Task 10: Documentation and end-to-end checklist

**Files:**
- Modify: `internal/mcpserver/README.md` if present, else the package doc comment (the `create_memory` flow, both protocol paths, no-elicitation → private).
- Create: `internal/memory/README.md` (storage table from the spec, stage lifecycle, idempotency via stage-fixed keys).
- Modify: `integration/mcp-evals/README.md` only if a scenario for "remember this" is cheap to add (optional; otherwise note in the report that evals must be rerun by hand with model quota).

- [ ] **Step 1: Write the docs.** Keep each under ~80 lines, and point to the spec for rationale.
- [ ] **Step 2: Verify.**
  - `go build ./...` passes.
  - `golangci-lint run ./internal/memory/... ./internal/mcpserver/...` reports 0 issues.
  - `git status` is clean apart from these docs.
- [ ] **Step 3: Commit.** Message `docs(memory): document memories storage and the create_memory flow`.
- [ ] **Step 4: Record the manual end-to-end pass as pending.** This needs a real MCP client against a running pear:
  - no-elicitation client → private;
  - Claude client → form;
  - specific people → share page → saved;
  - the app lists it only for the audience.

  Rerun `integration/mcp-evals` by hand.

### Task 11: End-to-end test — create, share in the browser, see it in the app

Added at the user's request after Tasks 1–10.

**Files:**
- Create: `e2e/tests/memories.spec.ts`
- Modify: `e2e/harness/mcpClient.ts` (let a client declare elicitation capabilities and pass an elicitation handler), and `e2e/harness/pages/` if a page object for the app's Memories page or the share page helps.

**Interfaces:**
- Consumes:
  - the `create_memory` tool (Task 4);
  - the share page `/ui/memory/share?id=` (Task 7): the radio "Specific people", a member search input, member chips, and the button "Save memory"; after saving it shows "Saved. You can close this tab and return to your assistant.";
  - the app route `/g/<org>/memories` (Task 9), with the sidebar item "Memories";
  - `authorizeMcpClient` / `connectWithToken` / `pearFetch` (harness/mcpClient.ts), and the `accounts` fixture (`accounts.as(name)` gives `{page, account, app}`). See `tests/mcp-scopes.spec.ts` for org setup and `tests/groups.spec.ts` / `member-login.spec.ts` for adding members.

**Scenario** (one serial describe):
1. Owner A creates an org and adds members B and C.
2. A authorizes an MCP client (`authorizeMcpClient`, all apps). The client declares elicitation `{form: {}, url: {}}`.
3. The client calls `create_memory` with a distinctive title and content (e.g. `E2E memory <random>`). Its elicitation handler works like this:
   - **Form request:** assert the schema offers the options `everyone`, `private` and `specific`, then answer `{action:"accept", content:{audience:"specific"}}`.
   - **URL request:**
     1. Assert the URL starts with `PEAR_ORIGIN + "/ui/memory/share?id="`.
     2. Open it in A's browser `page`, which holds A's pear session from the authorize step.
     3. Confirm the draft title shows and "Specific people" is selected.
     4. Search for B, pick B, and click "Save memory".
     5. Wait for the saved copy.
     6. Return `{action:"accept"}`.
4. The tool result has `saved: true` and an `uri` starting with `at:space/<org>/network.habitat.memory.space/`.
5. B opens the app at `/g/<org>/memories` (and via the sidebar item "Memories"). The memory's title is visible within the indexing delay; use Playwright's polling `expect(...).toBeVisible({timeout})` with a generous timeout, as other app specs do. The audience label is "2 people".
6. C opens the same page. The memory is **not** listed. Assert after B has seen it, so indexing has caught up.
7. A sees it too.

- [ ] **Step 1: Extend the harness.** Elicitation support in `mcpClient.ts` should be optional, so existing specs are unchanged.
- [ ] **Step 2: Write the spec.**
- [ ] **Step 3: Verify.**
  - Run `moon run e2e:lint-check e2e:typecheck e2e:format-check` (it must pass).
  - Run the spec itself where the compose test bed can run. It needs Docker, so it is CI only here; record that.
- [ ] **Step 4: Commit.** Message `test(e2e): create a memory, share it in the browser, see it in the app`.
