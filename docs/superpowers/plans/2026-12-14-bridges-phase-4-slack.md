# Bridges phase 4: the Slack connector — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking. Use the repo's `go-tdd` skill for every Go task.

**Goal:** A Slack workspace, through a customer-installed internal Slack app, is mirrored into group-owned bridged spaces: one space per channel the bot is in, public channels readable by the group members who hold a full Slack account, private channels and group DMs readable by exactly their members, messages and threads as `bridge.message`, files as `bridge.document`, edits and deletes through Socket Mode, and permissions re-read on their own schedule. Admins can install, validate, inspect and remove a connection through XRPC.

**Architecture:** Package `internal/bridge/connectors/slack` holds a `Connector` built on an interface-level client `API` with two implementations: `httpAPI` (standard library `net/http` through the phase 3 `source.Requester`, plus `gorilla/websocket` for Socket Mode) and `FakeAPI` (in memory, scriptable). Every pass reads Slack through `API` and writes only through the kit. Socket Mode is a phase 3 `Streamer`; its events land in the `bridge_events` inbox and `HandleEvent` applies them under the lock and fence. Two host additions come first because every real connector needs them: admin connection methods with the `network.habitat.bridge.connection` record and install steps, and kit/conformance additions for skipped scopes.

**Tech Stack:** Go, `net/http`, `net/http/httptest`, `github.com/gorilla/websocket` (already a direct dependency of the repo), phase 3 `internal/bridge/source`, River via `internal/jobs`, testify.

**Spec:** `docs/superpowers/specs/2026-12-07-external-bridges-design.md` ("Connector contract", "What each connector must do", "Policy guidance", "Worked examples: Slack", "Push and poll", "Connector helpers", "Findings from the connector assessments"); `docs/superpowers/specs/2026-12-11-bridge-connector-assessments.md` ("Slack", "How Diderot does it" items 1–4, 6–7). Builds on phase 1 (`docs/superpowers/plans/2026-12-08-bridges-phase-1-host-and-kit.md` with its ledger rulings), phase 2 (`.superpowers/sdd/drafts/2026-12-14-bridges-phase-2-identity.md`) and phase 3 (`.superpowers/sdd/drafts/2026-12-14-bridges-phase-3-push-and-helpers.md`).

## Global Constraints

- **No real Slack account is available.** Every behaviour is built against `type API interface` in the connector package. `httpAPI` is tested only with `httptest` servers replaying hand-written JSON fixtures under `internal/bridge/connectors/slack/testdata/` that follow Slack's documented response shapes (`https://docs.slack.dev/reference/methods/...`). The conformance suite runs against `FakeAPI`. See "Verified only against fixtures" at the end.
- **HTTP only through `source.Requester`** with the Slack classifier (Task 2) and `k.Limiter()` as its `Budget`. No Slack SDK. No other new dependency.
- **Customer-owned internal app.** The connector never assumes a Marketplace app. Required bot scopes: `channels:read`, `groups:read`, `mpim:read`, `channels:history`, `groups:history`, `mpim:history`, `users:read`, `users:read.email`, `team:read`, `files:read`. App-level token scope: `connections:write`. `channels:join` is **not** requested: the bot never joins a channel on its own (joining changes what is mirrored; assessments "How Airbyte does it").
- **DMs are out of scope.** `conversations.list` is called with `types=public_channel,private_channel,mpim`, never `im`. An `im` id in any event is dropped.
- **Privacy from `is_private`, never from the id prefix** (assessments, Slack).
- **Guests are not "everyone".** The connection role `members` is held only by resolved group members whose Slack user is not `deleted`, not `is_bot`, not `is_restricted`, not `is_ultra_restricted`, and whose `team_id` is the connection's team (or one of its Grid workspaces).
- **Space types:** `network.habitat.bridge.slack.channel` (public channels) and `network.habitat.bridge.slack.conversation` (private channels and group DMs). Space key = Slack conversation id (`C…`/`G…`), stable across renames. A space's type is fixed at creation, so a public↔private conversion keeps the space and its type and changes only the policy (Open questions 2).
- **Record keys:** messages `bridge.MessageKey(conn, channelID+"/"+ts, tsTime)`; files `bridge.DocumentKey(conn, channelID+"/file/"+fileID)`.
- **Checkpoints are timestamps, never Slack cursors** (assessments: "Checkpoint is a `ts` per channel; never store Slack's cursors").
- **Socket Mode, not the Events API over HTTP** (design: "Slack uses a stream"). See Task 8 for the justification.
- Default cadences: access 10 min, crawl 15 min, prune **7 days** (design findings: "Sources with no id-only listing (Slack, GitHub) prune weekly"). With a healthy stream (`PushCadence`): access 60 min, crawl 60 min, push window 15 min.
- Both dialects. Unit tests of the client and fake need no database. Connector tests that run jobs use `bridgetest` with `HABITAT_TEST_PGURL` exported.
- Commands (no `moon`; `.superpowers/sdd/ENV.md`):
  - Tests: `pg_ctlcluster 16 main start`; `export HABITAT_TEST_PGURL='postgres://habitat:habitat@localhost:5432/habitat_test?sslmode=disable'`; `go test -count=1 ./internal/bridge/... ./internal/pearserver/`.
  - Lexicons: `habitat-lexgen`, then `git status --short api/`; commit only this task's files; delete the six known unrelated untracked files.
  - Migrations: none expected (Task 1 adds no column). If one becomes necessary: from `cmd/pear`, regenerate `.atlas/{postgres,sqlite}.sql` with `go run ./schema <dialect>`, then `atlas migrate diff --env sqlite <name> && atlas migrate diff --env postgres <name>`; check with the ENV.md loop.
  - Before each commit: `golangci-lint fmt <changed dirs>` and `golangci-lint run <changed packages>`. Never from the repo root.
- Commit messages: `bridge: ...`, `slack: ...`, `pearserver: ...`, `lexicons: ...`, `pear: ...`.

## Review Focus

1. **A channel made private between two access syncs.** The public→private conversion has no reliable event. The next access sync must move the space from the connection role to a member list with removals before additions, so a member who is not in the private channel never reads it at a committed point. Pinned in Task 6 (`TestPublicToPrivateNarrowsFirst`).
2. **The bot is removed from a private channel.** The bot can no longer read who is in it. Access must drop to nobody in that run (obligation 2 and 5) and the space must not be deleted until a prune is sure. Pinned in Task 6 and Task 7.
3. **A history read that returns nothing.** A channel that had messages and now returns an empty page (permission blip, `not_in_channel`) must be treated as an outage: no record deleted by the full-crawl sweep or the prune. Pinned in Task 1 (`UnreadableScopeIsSkipped`) and Task 7.
4. **Event acknowledged before it is durable.** The Socket Mode ack must be sent only after `emit` returned nil. Pinned in Task 8 (`TestAckAfterEmit`).
5. **Email that Slack has not confirmed.** A user whose email is unconfirmed (or hidden) resolves only through an `account` link, never by email. Pinned in Task 5.

---

## File structure

| File | Responsibility |
| --- | --- |
| `internal/bridge/install.go` (create) | `InstallStep`, optional `Installer` interface |
| `internal/bridge/kit_items.go` (modify) | `KitItems.KeepSpace`, `KitItems.CountInSpace` |
| `internal/bridge/bridgetest/conformance.go`, `source.go`, `connector.go` (modify) | `UnreadableScopeIsSkipped`, `DroppedEventsConverge`; optional `ScopeListingBreaker` harness surface |
| `lexicons/network/habitat/bridge/{connection,createConnection,updateConnection,enableConnection,getConnection,listConnections,removeConnection}.json` (create) | Connection record and admin methods |
| `internal/bridge/admin.go` (create) | `Host` admin operations, connection record writes |
| `internal/pearserver/bridge_connections.go` (create), `routes.go` (modify) | Admin XRPC handlers |
| `internal/atgrp/habitat.go` (modify) | `BridgeConfigureMethods` in the admin role's configure permission |
| `internal/bridge/connectors/slack/api.go` | `API` interface and Slack types |
| `internal/bridge/connectors/slack/http.go` | `httpAPI`: Web API through `source.Requester` |
| `internal/bridge/connectors/slack/classify.go` | Slack classifier rules, `LimitPolicies` |
| `internal/bridge/connectors/slack/socket.go` | Socket Mode dialer and envelope handling |
| `internal/bridge/connectors/slack/fake.go` | `FakeAPI`: in-memory workspace, scripted changes, fake socket |
| `internal/bridge/connectors/slack/connector.go` | `Connector`, `New`, settings schema, install steps, `Validate`, credential identity |
| `internal/bridge/connectors/slack/users.go` | Users, principals, connection role, `IdentityChanged`, `AccountLinker` |
| `internal/bridge/connectors/slack/access.go` | `SyncAccess`, `SyncAccessScope`, policy mapping |
| `internal/bridge/connectors/slack/crawl.go` | `CrawlAll`, `CrawlChanges`, `CrawlScope`, deep sweep, messages and files |
| `internal/bridge/connectors/slack/text.go` | Slack mrkdwn → markdown |
| `internal/bridge/connectors/slack/prune.go` | `Prune` |
| `internal/bridge/connectors/slack/events.go` | `Stream`, `HandleEvent` |
| `internal/bridge/connectors/slack/testdata/*.json` | Hand-written fixtures |
| `internal/bridge/connectors/slack/conformance_test.go`, `harness_test.go` | Harness on `FakeAPI`, `RunConformance` |
| `cmd/pear/flags.go`, `cmd/pear/components.go` (modify) | `bridge_connector` flag, registry |

---

### Task 1: Host additions for real connectors: skipped scopes, install steps, admin connection methods

#### Part A: skipped scopes and install steps

**Files:** Create `internal/bridge/install.go`; modify `internal/bridge/kit_items.go` (+ test), `internal/bridge/connector.go`, `internal/bridge/bridgetest/{source,connector,conformance}.go`, `conformance_test.go`.

**Interfaces:**
- Consumes: phase 1 `KitItems`, `BeginGeneration`, `bridge_full` sweep; phase 3 `PushHarness`, `bridge_event`.
- Produces:

```go
// package bridge
type InstallStep struct {
    ID     string   // ^[a-z-]{1,32}$
    Title  string
    Body   string   // markdown shown to the admin
    Link   string   // optional URL to open
    Fields []string // settings properties (schema names) this step asks the admin to fill
    Copy   string   // optional text to copy (a manifest, a callback URL)
}
type Installer interface { InstallSteps(conn Connection, callbackURL string) []InstallStep } // optional

// KeepSpace marks every item recorded in space as touched in the running full
// crawl's generation, so the sweep leaves a skipped scope alone. No-op outside a full crawl.
func (i *KitItems) KeepSpace(ctx context.Context, space habitat_syntax.SpaceURI) error
func (i *KitItems) CountInSpace(ctx context.Context, space habitat_syntax.SpaceURI) (int, error)

// package bridgetest
type ScopeListingBreaker interface { BreakScopeListing(id string, broken bool) } // optional harness surface
```

Behaviour (obligation 9, "an unreadable scope is skipped, and an empty listing is an outage"):
- `KeepSpace` updates `bridge_items.generation` for the space in one fenced statement; it is how a connector honours obligation 9 during `CrawlAll`.
- New `RunConformance` subtests:
  - `UnreadableScopeIsSkipped` (harness implements `ScopeListingBreaker`): scopes A, B with two items each; sync; break A's listing (the source returns an error, or an empty listing, for A's content); full crawl; prune. Assert A's items and space remain and ana still reads them; B is unaffected.
  - `DroppedEventsConverge` (`PushHarness` only; the third push scenario phase 3 deferred): `DeliverEvents(false)`; drop bo from a scope and remove an item; run the ordinary poll passes (access, crawl, prune). Assert bo cannot read and the item is gone.
- The phase 1 fake source and harness implement `BreakScopeListing`.

- [ ] **Step 1: Write failing tests:** `TestKeepSpaceProtectsFromSweep` (three items in space A, a full crawl that touches nothing but calls `KeepSpace(A)` → no record deleted); `TestKeepSpaceOutsideFullCrawlIsNoop`; `TestCountInSpace`; the two subtests via `TestFakeConnectorConforms`.
- [ ] **Step 2:** `go test ./internal/bridge/...` with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement; the fake connector calls `KeepSpace` for a room whose listing fails.
- [ ] **Step 4:** Run. Expected: PASS. Extend `TestConformanceCatchesBadConnectors` with a fake variant that treats a failed listing as empty; it must fail `UnreadableScopeIsSkipped`.
- [ ] **Step 5:** Commit `bridge: skipped scopes survive the sweep, install steps`.


#### Part B: admin connection methods and the connection record

Part A (above) and Part B are one task because both are host-side additions every real connector needs before it can be tested end to end and installed; they touch disjoint files and are committed separately.

**Files:** Create the seven lexicon files; generated `api/habitat` files; create `internal/bridge/admin.go`, `admin_test.go`, `internal/pearserver/bridge_connections.go`, `bridge_connections_test.go`; modify `internal/pearserver/routes.go`, `internal/atgrp/habitat.go` (+ test), `internal/bridge/host.go`.

**Interfaces:**
- Consumes: phase 1 `Host.CreateConnection/Enable/RemoveConnection/Suspend/Resume`, `ConnectionOptions`; phase 2 `RevocationDelay`; phase 3 `ValidateSettings`, `Coverage`, `CallbackURL`, `SetWebhookSecret`; Task 1 `Installer`; `atgrp.MembersSpace`, `requireGroupMethod`, `groupHostCaller`.
- Produces:
  - Record `network.habitat.bridge.connection` (key `any` = connection id): `source` ≤64, `name` ≤256, `config` unknown (non-secret settings), `enabled` bool, `accessMode` (knownValues `mirror`, `declared`, `org`, `admins`), `mirrorPublic` bool, `roleMap` unknown, `createdBy` did, `createdAt` datetime. Written by the group into `atgrp.MembersSpace(group)` (design "Connection record and credentials").
  - Procedures (input `group` did on each): `createConnection {source, name, config, secrets, accessMode?, mirrorPublic?}` → `{connection, installSteps[]}`; `updateConnection {connection, name?, config?, secrets?, accessMode?, mirrorPublic?}` → `{}`; `enableConnection {connection}` → `{enabled, checks[] {name, ok, detail?, remedy?}}`; `removeConnection {connection}` → `{}`. Queries: `getConnection {group, connection}` → `{connection, source, name, enabled, suspended, suspendReason?, suspendRemedy?, accessMode, mirrorPublic, lastAccessAt?, lastCrawlAt?, lastPruneAt?, lastFullAt?, accessSyncedAt?, revocationDelaySeconds, coverage[] {kind, name, reason, lastSeen}, failures int, installSteps[]}`; `listConnections {group}` → `{connections[]}`. `installSteps[]` items `{id, title, body, link?, fields[], copy?}`.
  - `atgrp.BridgeConfigureMethods` (the six names above) appended to `configurePermission()`; `GrantBuiltinMethods` adds them to existing admin roles.

```go
// package bridge
type ConnectionStatus struct { Connection Connection; Coverage []Unreachable; Failures int; InstallSteps []InstallStep; RevocationDelay time.Duration }
type ConnectionUpdate struct { Name *string; Config, Secrets json.RawMessage; AccessMode *string; MirrorPublic *bool }
func (h *Host) InstallConnection(ctx context.Context, group, admin syntax.DID, source, name string, config, secrets json.RawMessage, opts ConnectionOptions) (Connection, []InstallStep, error)
func (h *Host) UpdateConnection(ctx context.Context, group syntax.DID, id ConnectionID, u ConnectionUpdate) error
func (h *Host) Status(ctx context.Context, group syntax.DID, id ConnectionID) (ConnectionStatus, error)
func (h *Host) Connections(ctx context.Context, group syntax.DID) ([]Connection, error)
var ErrUnknownSource error
```

Behaviour:
- `InstallConnection`: `ErrUnknownSource` unless the source is in the registry; `CreateConnection` (validates settings against `SettingsSchema`, secrets stored encrypted); writes the connection record in the same transaction as the row; returns the connector's `InstallSteps` with `h.CallbackURL(conn)`. The connection is created **disabled**.
- `UpdateConnection`: validates the merged settings; a change of `secrets` replaces credentials; a change of `accessMode` or `mirrorPublic` inserts a `bridge_access` job (the next sync re-applies policies; obligation 8). Rewrites the connection record. A connection of another group → `ErrConnectionNotFound`.
- `removeConnection` deletes the record, then `RemoveConnection` (teardown). `enableConnection` is `Host.Enable` (runs `Validate`; enables only if all pass); it sets `enabled: true` in the record.
- Handlers authenticate as the MCP/LLM configure methods do (`groupHostCaller` + `requireGroupMethod(org, method)`); a member without the admin role's configure permission gets 401. Secrets never appear in any output or log.

- [ ] **Step 6: Write failing tests.** `bridge`: `TestInstallConnectionWritesRecordAndRow` (record in the members space, `enabled: false`, no secret in the record); `TestInstallUnknownSource`; `TestUpdateAccessModeEnqueuesAccess`; `TestUpdateRejectsInvalidSettings` (nothing changed); `TestStatusIncludesCoverageAndSteps`; `TestOtherGroupsConnectionNotFound`. `pearserver`: `TestCreateConnectionRequiresConfigure` (plain member → 401); `TestEnableConnectionReturnsChecks`; `TestGetConnectionHidesSecrets` (response JSON contains no secret value); `TestRemoveConnectionTearsDown`. `atgrp`: `TestGrantBuiltinMethodsAddsBridgeConfigure`.
- [ ] **Step 7:** `go test ./internal/bridge/ ./internal/pearserver/ ./internal/atgrp/`. Expected: FAIL.
- [ ] **Step 8:** Write lexicons, run `habitat-lexgen`, implement.
- [ ] **Step 9:** Run. Expected: PASS.
- [ ] **Step 10:** Commit `bridge: admins install, inspect and remove connections`.

### Task 2: The Slack `API`, its HTTP client and fixtures

**Files:** Create `internal/bridge/connectors/slack/api.go`, `http.go`, `classify.go`, `socket.go`, `http_test.go`, `socket_test.go`, `testdata/*.json`.

**Interfaces:**
- Consumes: phase 3 `source.Requester`, `source.Classifier`, `source.Rule`, `source.DefaultRules`, `source.Backoff`, `source.DoJSON`, `source.Page`, `source.Budget`, `source.ErrorMapper`; `bridge.LimitPolicy`.
- Produces:

```go
type API interface {
    AuthTest(ctx context.Context) (Auth, error)                    // auth.test (+ X-OAuth-Scopes header)
    TeamInfo(ctx context.Context) (Team, error)                    // team.info
    Conversations(ctx context.Context, cursor string) (source.Page[Conversation], error) // conversations.list types=public_channel,private_channel,mpim exclude_archived=false limit=200
    ConversationInfo(ctx context.Context, id string) (Conversation, error)               // conversations.info
    Members(ctx context.Context, id, cursor string) (source.Page[string], error)          // conversations.members limit=1000
    History(ctx context.Context, q HistoryQuery) (source.Page[Message], error)           // conversations.history
    Replies(ctx context.Context, channel, threadTS, oldest, cursor string) (source.Page[Message], error) // conversations.replies
    Users(ctx context.Context, cursor string) (source.Page[User], error)                 // users.list limit=200
    FileInfo(ctx context.Context, id string) (File, error)                               // files.info
    Download(ctx context.Context, url string, max int64) (body []byte, err error)        // url_private_download; ErrTooLarge over max
    OpenSocket(ctx context.Context) (wsURL string, err error)                            // apps.connections.open (app token)
}
type HistoryQuery struct { Channel, Oldest, Latest, Cursor string; Inclusive bool; Limit int } // Limit ≤ 999
type Auth struct { TeamID, EnterpriseID, UserID, BotID, URL string; Scopes []string }
type Team struct { ID, Name, Domain, EnterpriseID string }
type Conversation struct { ID, Name string; IsPrivate, IsMPIM, IsIM, IsArchived, IsMember, IsExtShared, IsOrgShared bool; SharedTeamIDs []string; Created int64 }
type User struct { ID, TeamID, Name, RealName, DisplayName, Email string; EmailConfirmed *bool; Deleted, IsBot, IsAppUser, IsRestricted, IsUltraRestricted bool }
type Message struct { Type, Subtype, TS, ThreadTS, User, BotID, Text string; ReplyCount int; LatestReply string; Edited *struct{ User, TS string }; Files []File; Hidden bool }
type File struct { ID, Name, Title, Mimetype, Filetype, URLPrivateDownload, Permalink, Mode string; Size int64; Created int64 }
type SlackError struct { Method, Code string } // ok:false; Code is Slack's "error"
func (e *SlackError) Error() string

type Credentials struct { BotToken string; AppToken string } // xoxb-, xapp-
func NewHTTPAPI(c Credentials, base string, client *http.Client, budget source.Budget, errs source.ErrorMapper) API // base "https://slack.com/api/"
func Rules() []source.Rule
func LimitPolicies() []bridge.LimitPolicy

// Socket Mode
type SocketConn interface { Read(ctx context.Context) (Envelope, error); Ack(ctx context.Context, envelopeID string) error; Close() error }
type Dialer interface { Dial(ctx context.Context, wsURL string) (SocketConn, error) }
func NewWebsocketDialer() Dialer // gorilla/websocket
type Envelope struct { ID, Type string; Payload json.RawMessage; RetryAttempt int; Reason string } // type: hello, events_api, disconnect
```

Behaviour:
- Every Web API call is a form-encoded `POST` (or `GET` with query) to `base + method` with `Authorization: Bearer <bot token>`; `apps.connections.open` uses the app token. Paging follows `response_metadata.next_cursor`; the cursor lives only inside one `source.Pages` loop and is never persisted.
- Classifier (`Rules()`, placed before `source.DefaultRules()`; first match wins): HTTP 429 → `RateLimited` (`Retry-After`); `ok:false` with `ratelimited` → `RateLimited`; `invalid_auth`, `not_authed`, `token_revoked`, `token_expired`, `account_inactive`, `missing_scope`, `team_access_not_granted` → `ConfigFailure`; `not_in_channel`, `channel_not_found`, `is_archived` (for members), `thread_not_found`, `file_not_found`, `file_deleted` → `Fail` with the rule named after the code; any other `ok:false` → `Fail` (`slack-error`). The returned error is a `*SlackError` the connector inspects with `errors.As`.
- `LimitPolicies` (Slack tiers for an internal app, assessments): `conversations.list`, `users.list` Tier 2 (20/min, burst 5); `conversations.history`, `conversations.replies`, `conversations.info`, `team.info` Tier 3 (50/min, burst 10); `conversations.members`, `files.info`, `auth.test` Tier 4 (100/min, burst 20); `apps.connections.open` Tier 1 (1/min); file downloads on host `files.slack.com` unlimited except pauses.
- `Download` refuses a declared `Content-Length` above `max` without reading, and stops reading at `max+1` bytes (`ErrTooLarge`).
- The websocket dialer reads JSON envelopes and writes `{"envelope_id": id}` acks.

Fixtures (each mirrors the documented response, including `ok`, `response_metadata`, and the fields above): `auth_test.json`, `team_info.json`, `conversations_list_p1.json`/`_p2.json` (public, private, mpim, archived, Slack Connect, a channel the bot is not in), `conversations_members.json`, `conversations_history.json` (root, thread root with `reply_count`, `channel_join` subtype, a message with a file, a `tombstone`), `conversations_replies.json`, `users_list.json` (full, guest, single-channel guest, deleted, bot, unconfirmed email, hidden email), `files_info.json`, `error_ratelimited.json`, `error_not_in_channel.json`, `error_invalid_auth.json`, `apps_connections_open.json`, and socket envelopes `socket_hello.json`, `socket_message.json`, `socket_message_changed.json`, `socket_message_deleted.json`, `socket_member_joined_channel.json`, `socket_disconnect.json`.

- [ ] **Step 1: Write failing tests** with an `httptest.Server` that serves fixtures by method and asserts the token and parameters: `TestConversationsPagesFollowCursor`; `TestConversationsTypesExcludeIM` (request has `types=public_channel,private_channel,mpim`); `TestUsersParsesGuestsAndHiddenEmail` (`EmailConfirmed == nil` when absent); `TestHistoryParsesThreadsAndFiles`; `TestOkFalseRatelimitedPauses` (body `ratelimited` → `RateLimited` decision, budget paused); `Test429RetryAfter`; `TestInvalidAuthIsConfig`; `TestNotInChannelIsSlackError` (`errors.As` gives `Code == "not_in_channel"`); `TestTruncatedBodyRetried` (first response cut mid-JSON → retried, never an empty page); `TestDownloadRefusesOversize` (Content-Length 6 MiB → `ErrTooLarge`, body not read); `TestScopesFromHeader`. Socket: `TestDialerReadsEnvelopesAndAcks` (an `httptest` websocket server sends hello and an `events_api` envelope, receives the ack with the same `envelope_id`).
- [ ] **Step 2:** `go test ./internal/bridge/connectors/slack/`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `slack: web API and socket clients`.

### Task 3: `FakeAPI`, an in-memory workspace

**Files:** Create `internal/bridge/connectors/slack/fake.go`, `fake_test.go`, `contract_test.go`.

**Interfaces:**
- Produces:

```go
type FakeAPI struct{ /* mutex-guarded workspace */ }
func NewFakeAPI(teamID string) *FakeAPI
var _ API = (*FakeAPI)(nil)
var _ Dialer = (*FakeAPI)(nil)
// Script
func (f *FakeAPI) AddUser(u User)
func (f *FakeAPI) SetUser(id string, mutate func(*User))
func (f *FakeAPI) AddChannel(c Conversation, memberIDs ...string)
func (f *FakeAPI) SetChannel(id string, mutate func(*Conversation))
func (f *FakeAPI) SetMembers(channel string, memberIDs ...string)
func (f *FakeAPI) DeleteChannel(id string)
func (f *FakeAPI) Post(channel string, m Message) string // returns ts (monotonic fake clock)
func (f *FakeAPI) Edit(channel, ts, text string)
func (f *FakeAPI) Delete(channel, ts string)
func (f *FakeAPI) Fail(method, channel string, code string) // "" clears; e.g. ("conversations.members", "C1", "internal_error")
func (f *FakeAPI) EmptyHistory(channel string, on bool)     // history answers ok with no messages
func (f *FakeAPI) RevokeTokens()
func (f *FakeAPI) Events(on bool)                            // changes produce socket envelopes
func (f *FakeAPI) Pending() []Envelope
func (f *FakeAPI) Deliver(envs ...Envelope)
```

Behaviour:
- Each mutation, when `Events(true)`, appends the envelope Slack would send (`message`, `message` with `message_changed`/`message_deleted` subtype, `member_joined_channel`, `member_left_channel`, `channel_created`, `channel_rename`, `channel_archive`, `channel_deleted`, `group_left`), with a unique `event_id`. Membership events are produced only for channels the bot is in (assessments).
- History honours `oldest`, `latest`, `inclusive`, `limit` and pages; the bot sees only channels it is a member of (`not_in_channel` otherwise); `channel_not_found` after `DeleteChannel`; `invalid_auth` after `RevokeTokens`.
- **Contract test:** `contract_test.go` runs one table of scenarios against `NewHTTPAPI` on the fixture server and against a `FakeAPI` seeded with the same data, and requires equal parsed results (pages, users, conversations, error codes). This is what keeps the fake honest to the documented shapes.

- [ ] **Step 1: Write failing tests:** `TestFakeHistoryWindow` (oldest/latest/inclusive semantics); `TestFakeNotInChannel`; `TestFakeEventsOnlyForJoinedChannels`; `TestFakeEditProducesMessageChanged`; `TestContractFakeMatchesHTTP`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `slack: an in-memory fake workspace`.

### Task 4: Connector shell: settings, install steps, `Validate`, credential identity

**Files:** Create `internal/bridge/connectors/slack/connector.go`, `connector_test.go`.

**Interfaces:**
- Consumes: phase 1 `Connector`, `Factory`, `Kit.Credentials/Config/State`, `KitState.ClearCheckpoints`, `ErrCursorExpired`, `CredentialsError`, `ConfigError`, `SnoozeError`; phase 3 `SettingsSchema`, `RateLimited`, `PushCadence`; Task 1 `Installer`.
- Produces:

```go
const Source = "slack"
const ChannelType syntax.NSID = "network.habitat.bridge.slack.channel"
const ConversationType syntax.NSID = "network.habitat.bridge.slack.conversation"
type Options struct {
    NewAPI func(c Credentials, k *bridge.Kit) API // default: NewHTTPAPI over pear's outbound client and k.Limiter()
    Dialer Dialer                                  // default: NewWebsocketDialer()
    Now    func() time.Time
}
func New(o Options) bridge.Factory
type Settings struct {
    HistoryDays      int    `json:"historyDays,omitempty"`      // 0 = all history
    IncludeFiles     bool   `json:"includeFiles"`               // default true
    ArchivedChannels string `json:"archivedChannels,omitempty"` // "keep" (default) | "remove"
}
// Secrets: {"botToken": "xoxb-…", "appToken": "xapp-…"}, both writeOnly.
func (c *Connector) Source() string
func (c *Connector) SpaceTypes() []syntax.NSID
func (c *Connector) MappingVersion() int // 1
func (c *Connector) SettingsSchema() json.RawMessage
func (c *Connector) InstallSteps(conn bridge.Connection, callbackURL string) []bridge.InstallStep
func (c *Connector) Validate(ctx context.Context, k *bridge.Kit) []bridge.Check
func (c *Connector) LimitPolicies(conn bridge.Connection) []bridge.LimitPolicy
func (c *Connector) PushWindow() time.Duration                 // 15 min
func (c *Connector) PushCadences() (access, crawl time.Duration) // 60 min, 60 min
func (c *Connector) ensureIdentity(ctx context.Context, k *bridge.Kit, api API) (Auth, error)
```

Behaviour:
- Install steps: (1) "Create the app from this manifest" — `Copy` is the app manifest JSON (bot scopes above, `socket_mode_enabled: true`, `token_rotation_enabled: false`, bot events `message.channels`, `message.groups`, `message.mpim`, `member_joined_channel`, `member_left_channel`, `channel_created`, `channel_rename`, `channel_archive`, `channel_unarchive`, `channel_deleted`, `group_archive`, `group_unarchive`, `group_deleted`, `group_left`, `file_deleted`); `Link` `https://api.slack.com/apps?new_app=1`. (2) "Install it to your workspace and paste the Bot User OAuth Token" — `Fields: ["botToken"]`. (3) "Create an app-level token with `connections:write` and paste it" — `Fields: ["appToken"]`. (4) "Invite the app to each channel to mirror (`/invite @Habitat`); private channels are mirrored only where it is invited."
- `Validate` checks, each with a remedy, read-only:
  1. `bot-token`: `AuthTest` succeeds → remedy "reinstall the app and paste a new bot token".
  2. `scopes`: every required scope is in `Auth.Scopes` → remedy names the missing scopes and says to reinstall from the manifest.
  3. `app-token` / `events`: `OpenSocket` succeeds and the dialed socket sends `hello` within 10 s (then closed) → remedy "enable Socket Mode and create an app-level token with connections:write; subscribe to the events in the manifest". The event subscription list itself cannot be read through the API; the detail says so.
  4. `channels`: at least one conversation with `IsMember` → remedy "invite the app to at least one channel".
  5. `access-mode`: `accessMode` is `mirror`, `org` or `admins` → `declared` fails with "Slack does not support declared audiences yet".
  6. `enterprise`: if `Auth.EnterpriseID != ""` and the token is not an org-wide install, detail notes that only this workspace is mirrored (passes).
- **Obligation 10 (reset cursors when the credential's identity changes):** `ensureIdentity` runs first in every pass: it calls `AuthTest`, compares `TeamID/BotID/UserID` with `k.State` key `identity`; on a difference it `ClearCheckpoints` for `crawl`, `full` and `sweep`, stores the new identity, and returns `bridge.ErrCursorExpired` from `CrawlChanges` (so the host runs a full crawl). A different `TeamID` on an existing connection is a `ConfigError` ("this token belongs to another workspace"): mirroring a different workspace into the same spaces would be wrong.
- `invalid_auth` and friends surface as `CredentialsError`; rate-limit snoozes surface as `SnoozeError` (the `ErrorMapper` passed to `NewHTTPAPI`).

- [ ] **Step 1: Write failing tests** with `FakeAPI` and `bridgetest.NewEnv`: `TestValidateAllPass`; `TestValidateMissingScope` (check fails, remedy names `users:read.email`); `TestValidateNoChannel`; `TestValidateSocketDisabled`; `TestValidateRejectsDeclared`; `TestSettingsSchemaMarksTokensWriteOnly`; `TestInstallStepsManifestHasNoJoinScope` (manifest JSON lacks `channels:join` and has `socket_mode_enabled`); `TestIdentityChangeResetsCursors` (seed checkpoints, change BotID → checkpoints cleared, `CrawlChanges` returns `ErrCursorExpired`); `TestOtherTeamIsConfigError`; `TestRevokedTokenIsCredentialsError`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `slack: connector settings, install steps and checks`.

### Task 5: Users, identity, the connection role and account linking

**Files:** Create `internal/bridge/connectors/slack/users.go`, `users_test.go`.

**Interfaces:**
- Consumes: phase 1 `KitIdentity.Resolve/Watch/Unwatch`, `KitRoles.Ensure/Assign/Unassign`, `KitState`; phase 2 `KitIdentity.ResolveAny`, `AccountLinker`, `LinkEnv`, `LinkedAccount`, `IdentityChange`.
- Produces:

```go
type userRecord struct { ID, TeamID, Email, Name string; EmailConfirmed, Full, Active bool } // k.State "user/<id>"
func accountPrincipal(teamID, userID string) bridge.Principal // {Kind: "account", Source: "slack", Value: teamID + ":" + userID}
func (c *Connector) principals(u userRecord) []bridge.Principal // account first; email only if EmailConfirmed
func (c *Connector) syncUsers(ctx context.Context, k *bridge.Kit, api API) (map[string]userRecord, error)
func (c *Connector) syncConnectionRole(ctx context.Context, k *bridge.Kit, users map[string]userRecord) error
func (c *Connector) IdentityChanged(ctx context.Context, k *bridge.Kit, ch bridge.IdentityChange) error
func (c *Connector) LinkOAuth(ctx context.Context, env bridge.LinkEnv) (*oauth2.Config, error)
func (c *Connector) Whoami(ctx context.Context, env bridge.LinkEnv, client *http.Client) (bridge.LinkedAccount, error)
```

Behaviour:
- `syncUsers` reads every page of `users.list`. **A listing that fails or returns no users is an outage**: return an error, change nothing. Store one `k.State` row per user only when it changed. `Full` = not `IsBot`, not `IsAppUser`, not `IsRestricted`, not `IsUltraRestricted`, `TeamID` in the connection's teams; `Active` = not `Deleted`.
- **Unknown means nobody (obligation 2):** a user resolves through `ResolveAny(account, email?)`. Email is offered only when `EmailConfirmed` is explicitly true; a hidden or unconfirmed email never resolves. An unresolved user is `Watch`ed with tag `user/<id>` (plus `channel/<id>` tags added by Task 6).
- `syncConnectionRole`: role `members` via `Roles().Ensure`. Computes the target set (resolved members of `Full && Active` users). **Narrow first (obligation 3):** every `Unassign` for current holders not in the target set happens before any `Assign`. Under `k.Partial()` only removals are applied (obligation 6).
- `IdentityChanged`: for tag `user/<id>` re-evaluate that user's role assignment; for tag `channel/<id>` call `SyncAccessScope(ctx, k, id)` (Task 6). A member that no longer resolves is removed before anything else.
- Account linking (phase 2 `AccountLinker`): "Sign in with Slack" (OpenID Connect) with the app's client id and secret from settings (`clientId` plain, `clientSecret` writeOnly; both optional — without them `LinkOAuth` returns `bridge.ErrLinkingNotSupported`). Endpoints `https://slack.com/openid/connect/authorize` and `https://slack.com/api/openid.connect.token`, scopes `openid`, `profile`. `Whoami` calls `openid.connect.userInfo` and returns `ExternalID = "<https://slack.com/team_id>:<https://slack.com/user_id>"`; a `team_id` other than the connection's → `bridge.ErrLinkFailed`.

- [ ] **Step 1: Write failing tests** (`FakeAPI`, `bridgetest.Env`; the fake's users are `ana@`, `bo@` full members, `gus@` a guest who is a group member, `del@` deleted, a bot, `hid@` whose email is hidden):
  - `TestGuestNotInConnectionRole`; `TestDeletedUserLosesRole`; `TestBotsIgnored`.
  - `TestUnconfirmedEmailDoesNotResolve` (watch exists for the account principal; no grant); `TestAccountLinkResolvesHiddenEmailUser` (phase 2 `LinkStore.Put` an `oauth` link for `T1:U_hid` → role assigned after `IdentityChanged`).
  - `TestRoleNarrowsFirst` (recorded kit calls: every `Unassign` precedes every `Assign`).
  - `TestEmptyUserListIsOutage` (users.list returns `[]` → error, role holders unchanged).
  - `TestWhoamiQualifiesByTeam`; `TestWhoamiOtherTeamFails`; `TestLinkWithoutClientUnsupported` (OpenID endpoints served by `httptest` with hand-written fixtures `openid_token.json`, `openid_userinfo.json`).
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `slack: users, the members role and account linking`.

### Task 6: Access sync: channels to policies

**Files:** Create `internal/bridge/connectors/slack/access.go`, `access_test.go`.

**Interfaces:**
- Consumes: Task 5; phase 1 `KitSpaces.Create/SetPolicy/Get/List`, `KitMembers.Put/RemoveDIDs/List`, `k.Partial`; phase 3 kind change in `SetPolicy`, `k.Unreachable`, `TargetedAccessSyncer`, `k.Target`.
- Produces:

```go
type scopeView struct { Conv Conversation; Members []string; MembersOK bool } // MembersOK false: unknown
func (c *Connector) SyncAccess(ctx context.Context, k *bridge.Kit) error
func (c *Connector) SyncAccessScope(ctx context.Context, k *bridge.Kit, channelID string) error
// policyFor is the one mapping used by access sync, crawl and events (obligation 1).
func (c *Connector) policyFor(k *bridge.Kit, v scopeView, role string) (spaces.Policy, []bridge.Member, error)
func (c *Connector) ensureScope(ctx context.Context, k *bridge.Kit, api API, v scopeView, users map[string]userRecord) (habitat_syntax.SpaceURI, error)
```

Behaviour — mapping (assessments, Slack table; design "Policy guidance"), for `accessMode: mirror`:

| Conversation | Space type | Policy |
| --- | --- | --- |
| Public channel (`!IsPrivate && !IsMPIM`), including Slack Connect | `slack.channel` | `org.atgrp.policy` granting `read` to `bridge-<conn>-members` |
| Public channel shared to only some Grid workspaces (`IsOrgShared` with `SharedTeamIDs` not covering the connection) | `slack.channel` | `memberspace`: `conversations.members` ∩ full, active users |
| Private channel, group DM | `slack.conversation` | `memberspace`: `conversations.members` ∩ active users, guests included (they can read it) |
| Bot not a member, members unreadable | unchanged type | **nobody**: an atgrp policy with no grants, or a memberspace with an empty list |
| `accessMode: org` | as above | `org.atgrp.policy` granting the connection role, for every conversation |
| `accessMode: admins` | as above | nobody |

`mirrorPublic` has no effect: no Slack channel is internet-public.

- `SyncAccess`: `ensureIdentity`; `syncUsers`; `syncConnectionRole`; list conversations (all pages; **an error or an empty listing while spaces exist is an outage** → return an error, change nothing; obligation 9). For each conversation with `IsMember`: read members (Tier 4) when the mapping needs them; then `ensureScope`. For each with `!IsMember`: `k.Unreachable("channel", name, "the app is not in this channel")` and, if a space exists, set it to nobody now (obligation 5: revoke at once). For each existing space whose conversation is absent from the complete listing: nobody now; deletion is Prune's (obligation 5).
- `ensureScope` (**obligation 1, policy before content**): `Spaces().Get(key)`; absent → `Create(type, key, finalPolicy, info)` and then grant; present → apply the change **narrow first (obligation 3)**: for a memberspace, `RemoveDIDs` of everyone no longer listed before `Put` of the new; for a kind change (public↔private), `SetPolicy` to the new kind with no grants (phase 3 revokes the old kind first), then grant. `MembersOK == false` → nobody (**obligation 2**). Unresolved member ids are `Watch`ed with tag `channel/<id>`.
- **Partial runs never widen (obligation 6):** with `k.Partial()` true (deadline passed or too many failed member reads), only removals and nobody-transitions are applied; no space is created, no grant added.
- `SyncAccessScope` does the same for one conversation (`ConversationInfo` + members) and never treats other scopes as missing.
- Per-conversation member-read failures are `k.Fail(Failure{ExternalID: "members/<id>"})` and count toward `Partial`.

- [ ] **Step 1: Write failing tests** (`FakeAPI`, `bridgetest.Env`):
  - `TestPublicChannelGrantsRole` (ana with role reads; cy without a Slack account does not; guest `gus` does not).
  - `TestPrivateChannelMemberList` (ana, gus listed → both read; bo not).
  - `TestPublicToPrivateNarrowsFirst` (convert C1; recorded calls: role grant gone before any member `Put`; bo, not in the channel, never reads at any committed point, checked with a reader probe after each kit transaction).
  - `TestPrivateToPublicWidensAfterKindChange`.
  - `TestBotRemovedMeansNobody` (`group_left` / `IsMember` false → nobody reads; space still exists; `Unreachable` row present).
  - `TestMembersFailureMeansNobodyForNewChannel` and `TestMembersFailureDoesNotWiden` (existing channel ana; members call fails after adding bo → bo cannot read).
  - `TestEmptyListingIsOutage` (conversations.list returns none while two spaces exist → error, readers unchanged).
  - `TestGridPartialShareIsMemberList`.
  - `TestOrgModeAndAdminsMode`.
  - `TestSyncAccessScopeTouchesOneChannel` (other spaces untouched; `access_synced_at` unchanged).
  - `TestDMsNeverListed` (an `im` in the fake's data → no space).
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `slack: mirror channel permissions`.

### Task 7: Content: full crawl, incremental crawl with overlap, deep sweep, files, and prune

**Files:** Create `internal/bridge/connectors/slack/crawl.go`, `text.go`, `prune.go`, tests alongside.

**Interfaces:**
- Consumes: Task 6 `ensureScope`; phase 1 `KitRecords.PutMessage/PutDocument/PutBlob/Delete`, `KitItems`, `KitState.Checkpoint/SetCheckpoint`, `k.SliceDone`, `k.Fail`, `k.Retries`; Task 1 `KeepSpace`, `CountInSpace`; phase 3 `TargetedCrawler`.
- Produces:

```go
func (c *Connector) CrawlAll(ctx context.Context, k *bridge.Kit) error
func (c *Connector) CrawlChanges(ctx context.Context, k *bridge.Kit) error
func (c *Connector) CrawlScope(ctx context.Context, k *bridge.Kit, channelID string) error
func (c *Connector) Prune(ctx context.Context, k *bridge.Kit) error
func (c *Connector) putMessage(ctx context.Context, k *bridge.Kit, space habitat_syntax.SpaceURI, ch string, m Message, users map[string]userRecord) error
func toMarkdown(text string, users map[string]userRecord) string
const overlap = 30 * time.Minute
const deepSweepWindow = 7 * 24 * time.Hour
```

Behaviour:
- **Records.** One `bridge.message` per message: `text` (mrkdwn → markdown: `<@U1>` → `@name`, `<#C1|x>` → `#x`, `<url|label>` → `[label](url)`), `createdAt` from `ts`, `editedAt` from `edited.ts`, `thread` = root external id `<channel>/<thread_ts>` when the message is in a thread, `replyTo` = `bridge.MessageKey` of the root, `origin.author` = Slack user id and display name, with the DID only when the user resolves to a member. Skipped subtypes: `channel_join`, `channel_leave`, `channel_topic`, `channel_purpose`, `channel_name`, `tombstone`. Bot messages are kept.
- **Files** (`IncludeFiles`): one `bridge.document` per (channel, file) with `title`, `mimeType`, `url` (permalink), `createdAt`; the message's `attachments` reference its record key. `Size` ≤ 5 MiB → `Download` then `PutBlob`; text files (`text/*`) also fill `text`. `Size` > 5 MiB, or `ErrTooLarge` → the document is written without `file`, then `k.Fail(Failure{ExternalID, Reason: "too-large"})` so the admin sees it; retries skip reason `too-large` unless the size changed. `Mode == "hidden_by_limit"` or `"tombstone"` → no document.
- **Obligation 1:** every pass gets each channel's space from `ensureScope` (Task 6) before its first record write; a crawl never creates a space by itself.
- **Full crawl** (`CrawlAll`): for every conversation with `IsMember` (archived included), newest first: `History(latest = checkpoint)`; write each page; for each root with `ReplyCount > 0`, read all `Replies`; then `SetCheckpoint("full", ch, oldestTSWritten)`. Stop at `HistoryDays` if set. Before starting a channel, record its newest `ts` as the incremental cursor (`cp/crawl/<ch>`) if none exists. Yield on `k.SliceDone()` at a channel or page boundary. **Obligation 9:** a channel whose history errors (`not_in_channel`, `channel_not_found`, repeated `Fail`) or returns no messages while `CountInSpace > 0` is skipped with `KeepSpace(space)` and `k.Unreachable`.
- **Incremental** (`CrawlChanges`): first retry `k.Retries()`. Then for each non-archived member conversation (closed scopes leave the incremental partitions; design "Connector helpers"): `History(oldest = cursor − 30 min, inclusive)` through all pages; write; read replies of every root in the window whose `LatestReply` is newer than `cursor − 30 min`; save `cursor = max ts seen` after the channel's writes. A channel with no cursor is left to the full crawl (`ErrCursorExpired` if none of the channels has one).
- **Daily deep sweep** (inside `CrawlChanges` when `k.State` `sweep/last` is over 24 h old): for each member conversation, `History(oldest = now − 7 days)` and all replies of every threaded root in it, re-putting every message (unchanged hashes write nothing). Checkpoint per channel `cp/sweep/<ch>`; stamp `sweep/last` only when every channel completed. A sweep never deletes a message it did not see (Diderot rule; deletes are the prune's and the events').
- `CrawlScope` runs the incremental read for one channel (used by event hints).
- **Prune** (weekly, `Prune`):
  1. Conversations: complete listing (empty while spaces exist → outage, return error). An existing space whose conversation is absent → `ConversationInfo`: `channel_not_found` → `Spaces().Delete`. `IsArchived` with `ArchivedChannels == "remove"` → delete. Bot not a member → delete only when `k.State` `prune/absent/<ch>` shows the same at the previous prune too (two consecutive prunes; "delete when sure").
  2. Messages: for each member conversation, re-walk all history at limit 999 plus replies, collect the set of external ids; **only if the walk completed**, delete items of that space not in the set (`Records().Delete`). A walk that errors or returns nothing while items exist is skipped (obligation 9). Under `k.Partial()` nothing is deleted.

- [ ] **Step 1: Write failing tests** (`FakeAPI`, `bridgetest.Env`, fake clock):
  - `TestFullCrawlWritesMessagesAndThreads` (thread replies carry `thread` and `replyTo`; join messages skipped).
  - `TestFullCrawlResumesFromCheckpoint` (cut after one page via `SliceDone`; resumed result equals an uninterrupted run).
  - `TestIncrementalOverlapCatchesLateWrite` (message posted with a ts 10 min before the cursor appears).
  - `TestIncrementalMissesOldThreadReplyUntilSweep` (reply on a 3-day-old root: not seen by `CrawlChanges`, seen by the deep sweep).
  - `TestDeepSweepOncePerDay`; `TestDeepSweepNeverDeletes` (a message deleted in the fake stays after the sweep).
  - `TestArchivedChannelSkippedIncrementally`.
  - `TestFileUnderCapIsBlob`; `TestFileOverCapRecordsFailure` (document without `file`, failure reason `too-large`, not retried while size unchanged).
  - `TestToMarkdown` (table of mrkdwn cases).
  - `TestNoRecordBeforePolicy` (recorded kit calls: `Spaces().Create` with policy precedes the first `PutMessage` for each channel).
  - `TestEmptyHistoryIsOutageInFullCrawl` (`EmptyHistory(C1)` → `KeepSpace`, sweep deletes nothing in C1).
  - `TestPruneDeletesRemovedMessages`; `TestPruneSkipsFailedChannel`; `TestPruneDeletesDeletedChannel`; `TestPruneKeepsArchivedByDefault`; `TestPruneRemovesArchivedWhenSet`; `TestPruneBotAbsentTwiceDeletes`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `slack: crawl messages, threads and files; prune`.

### Task 8: Socket Mode stream and event handling

**Files:** Create `internal/bridge/connectors/slack/events.go`, `events_test.go`.

**Interfaces:**
- Consumes: phase 3 `Streamer`, `Event`, `StoredEvent`, `EventReceiver.HandleEvent`, `k.Request`, `PassAccess`, `PassCrawl`, read-only stream kit; Task 2 `Dialer`, `Envelope`; Tasks 6–7.
- Produces:

```go
func (c *Connector) Stream(ctx context.Context, k *bridge.Kit, emit func(bridge.Event) error) error
func (c *Connector) VerifyEvent(r *http.Request, body []byte, secret []byte) (bridge.EventReceipt, error) // always ErrConnectionNotFound-equivalent: Slack push arrives only by stream
func (c *Connector) HandleEvent(ctx context.Context, k *bridge.Kit, e bridge.StoredEvent) error
func eventFromEnvelope(env Envelope) (bridge.Event, bool) // DedupeKey = payload.event_id; Kind = event.type[/subtype]; Scope = channel id
```

**Why Socket Mode and not the Events API over HTTP.** The design names Slack as the stream case ("Slack uses a stream"), and every reason holds for a customer-owned internal app: no public callback URL per connection, no signing secret to paste and rotate, and acknowledgement only after `emit` has stored the event, so Slack redelivers anything pear lost (an HTTP receiver must answer within 3 s whether or not the event is durable). The cost is one held websocket per connection and the `gorilla/websocket` dependency, which the repo already has. `VerifyEvent` is still implemented (the phase 3 `EventReceiver` interface requires it) and refuses everything, so a stray HTTP delivery is never stored.

Behaviour:
- `Stream`: `OpenSocket` (credentials read-only through the stream kit), dial, loop: `hello` → continue; `disconnect` → return nil (the stream job reconnects); `events_api` → `eventFromEnvelope`; an event for an `im` channel, or a type not handled below, is acked without emitting; otherwise `emit(e)` and **only after it returns nil** `Ack(envelope id)`. An `emit` error returns the error without acking (Slack retries). A read error returns it (the job backs off).
- `HandleEvent` (under the lock and fence; idempotent, because events are at least once and may arrive out of order):

| Event | Action |
| --- | --- |
| `message` (new, `thread_broadcast`, `file_share`) | `ensureScope` for the channel (obligation 1) unless its space exists, then `putMessage`. |
| `message/message_changed` | Re-put the payload's `message` (full new message) if its `edited.ts` is not older than the stored one. |
| `message/message_deleted` | `Records().Delete(<ch>/<deleted_ts>)` and its file documents. |
| `member_joined_channel`, `member_left_channel`, `group_left`, `channel_created`, `channel_rename`, `channel_unarchive`, `group_unarchive` | `k.Request(PassAccess, channel)`: permission events re-read the scope instead of applying the delta, so reordered events converge (phase 3 Review Focus 2). |
| `channel_archive`, `group_archive` | `k.Request(PassAccess, channel)`. |
| `channel_deleted`, `group_deleted` | Set the space to nobody now (revoke at once); deletion waits for Prune. |
| `file_deleted` | Delete every document with that file id. |

- **Narrow first in events:** a membership event never grants by itself; it requests a targeted access run, which applies removals first.

- [ ] **Step 1: Write failing tests** (`FakeAPI` as the `Dialer`, `bridgetest.Env`):
  - `TestAckAfterEmit` (an `emit` that blocks: no ack sent until it returns; an `emit` error → no ack).
  - `TestStreamDropsIMEvents`; `TestStreamReturnsOnDisconnect`.
  - `TestEditUpdatesRecord`; `TestStaleEditIgnored` (older `edited.ts` after a newer one → newer text kept).
  - `TestDeleteRemovesRecord`; `TestDeleteBeforeCreateIsHarmless` (delete event for an unknown ts → no error).
  - `TestMemberLeftRequestsTargetedAccess` (a `bridge_targeted` job for the channel; after it runs, the member cannot read; no `access_synced_at` change).
  - `TestChannelDeletedRevokesAtOnce`.
  - `TestVerifyEventRefusesHTTP`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `slack: socket mode stream and events`.

### Task 9: Conformance against the fake workspace

**Files:** Create `internal/bridge/connectors/slack/harness_test.go`, `conformance_test.go`.

**Interfaces:**
- Consumes: phase 1 `bridgetest.Harness`, `RunConformance`; phase 3 `PushHarness`; Task 1 `ScopeListingBreaker`.
- Produces: `type harness struct{ api *FakeAPI; ... }` implementing `Harness`, `PushHarness`, `ScopeListingBreaker`; `func TestSlackConforms(t *testing.T)`.

Harness mapping:
- `Connector()` → `New(Options{NewAPI: func(...) API { return h.api }, Dialer: h.api})(conn)`.
- `SpaceFor(scope)` → the channel id.
- `AddScope(id, orgWide, emails...)` → public channel when `orgWide`, private channel otherwise, bot a member; a Slack user is created on first mention of an email (`U_<local part>`, full, confirmed email). The workspace is seeded with users for `ana@` and `bo@` only, so `cy@` has no Slack account unless a scope names it.
- `SetScopeMembers` → `SetMembers`; `BreakScopePermissions(id, true)` → `Fail("conversations.members", id, "internal_error")`; `RemoveScope` → `DeleteChannel`; `AddItem` → `Post`; `BreakItem` → `Fail("files.info", ...)` on a file item; `MoveItem` → delete in the old channel and post in the new (Slack has no move; the harness documents this); `CutRunsShort(true)` → the fake makes the run's deadline pass after the next call; `BreakScopeListing` → `Fail("conversations.history", id, "internal_error")`.
- `DeliverEvents`, `PendingEvents`, `Deliver` → the fake's envelopes, delivered through `Stream` and the real inbox.

- [ ] **Step 1:** Write the harness; run `go test ./internal/bridge/connectors/slack/ -run TestSlackConforms` with `HABITAT_TEST_PGURL`. Expected: every phase 1–3 subtest plus `UnreadableScopeIsSkipped` and `DroppedEventsConverge` PASS. A subtest that cannot apply to Slack is skipped only through the harness's documented no-op, never by editing the suite.
- [ ] **Step 2:** If a subtest fails, fix the connector (not the suite) and rerun.
- [ ] **Step 3:** Commit `slack: passes the bridge conformance suite`.

### Task 10: Register the connector behind a flag

**Files:** Modify `cmd/pear/flags.go`, `cmd/pear/components.go`; test `cmd/pear/pear_test.go` (SQLite path only).

**Interfaces:**
- Produces: flag `bridge_connector` (`cli.StringSliceFlag`, env source as the other flags; default empty). Each value names a connector to register: `slack` here; later phases add theirs.

Behaviour:
- `components.go`: `if slices.Contains(cfg.bridgeConnectors, "slack") { registry.Register(slack.Source, slack.New(slack.Options{NewAPI: httpAPIOver(outboundClient)})) }`, before `host.RegisterWorkers()`. The outbound client is pear's existing one for third-party calls (respecting `allow_private_networks`). An unknown value fails startup with a clear error.
- With the flag absent, `createConnection` for `slack` answers `ErrUnknownSource`.

- [ ] **Step 1: Write failing tests:** `TestBridgeConnectorFlagRegistersSlack` (components built with `--bridge_connector slack` → registry has `slack`); `TestNoBridgeConnectorByDefault`; `TestUnknownBridgeConnectorFailsStartup`.
- [ ] **Step 2:** `go test ./cmd/pear/ -run BridgeConnector`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test ./internal/... ./cmd/pear/` (known Docker-only tests excluded). Expected: PASS.
- [ ] **Step 5:** Commit `pear: register the Slack bridge behind a flag`.

---

## Verified only against fixtures

Everything about Slack's wire format and behaviour in this plan is verified against hand-written fixtures and the fake, never against Slack: response shapes, paging, error codes, rate-limit signalling, the scope header, Socket Mode envelopes and acks, event payloads (`message_changed` carrying the full new message, `message_deleted` carrying only the ts), and which events fire for which channels. The fake and the fixtures agree with each other (Task 3 contract test); neither is proven to agree with Slack. Before enabling the flag for a real customer, verify against a real workspace:

1. Internal (non-Marketplace) apps keep Tier 3 limits and 999-message pages on `conversations.history` and `conversations.replies` (assessments, the 2025-05-29 change).
2. Guests cannot browse public channels *(unverified in the assessments; we assume they cannot)*.
3. Whether a workspace's email-display setting hides emails from `users.list` for a bot with `users:read.email` *(unverified)*, and whether `is_email_confirmed` is present on every user.
4. `X-OAuth-Scopes` is returned on `auth.test` for bot tokens (used by the `scopes` check).
5. Socket Mode redelivers an envelope that was not acked (and how `retry_attempt` behaves); Diderot's comments describe socket delivery as at-most-once, which would make the sweep the only repair.
6. `member_joined_channel` / `member_left_channel` fire only for channels the bot is in; there is no event for a public↔private conversion (we rely on access sync).
7. Free-plan workspaces expose only 90 days of history; `HistoryDays` and the full-crawl checkpoint must cope with older roots whose replies are hidden.
8. `conversations.members` on Slack Connect channels returns external user ids that never resolve; Grid `shared_team_ids` semantics for partially shared channels.
9. `files.info` and `url_private_download` with a bot token on files shared into a channel by another workspace.
10. `openid.connect.userInfo` claim names (`https://slack.com/team_id`, `https://slack.com/user_id`) for account linking.

## Open questions / assumptions

1. **Admin methods live in this plan** (Task 1, Part B), because no earlier phase gives admins a way to create a connection and the design puts the install flow in phase 4. The admin UI (TypeScript) is not planned here; it consumes these methods.
2. **Space type is fixed at creation**, so a channel made private stays a `network.habitat.bridge.slack.channel` space with a memberspace policy. An app that asked only for `slack.conversation` will not see it. The alternative (a new space per type on conversion, delete-then-create of every message) is exact but costly; ruling wanted.
3. **"Nobody" keeps the current policy kind** (atgrp with no grants, or an empty memberspace) rather than switching to `personalspace`, to avoid kind changes on every transient failure.
4. **Oversized files** are written as documents without a blob and recorded with reason `too-large`; retries skip that reason. Phase 1's "a Put clears the failure row" means the failure is written after the Put.
5. **Prune deletes a channel the bot left only after two consecutive weekly prunes** (up to 14 days of an empty-audience space).
6. **One connection role (`members`) per connection**, shared by every public channel, as the design suggests. Grid org-wide installs with many workspaces are treated as one team set; per-workspace roles are not planned.
7. **`channels:join` is never requested.** An admin who wants all public channels mirrored invites the bot to each.
8. **Account linking needs the app's client id and secret**, which an internal app has; they are optional settings. Without them, users with hidden emails never resolve.
9. **`roleMap` (Slack user groups → existing group roles) is not implemented**; Slack user groups are not a permission boundary for channels.
