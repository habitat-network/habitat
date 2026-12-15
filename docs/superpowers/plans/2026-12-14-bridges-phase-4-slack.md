# Bridges phase 4: the Slack connector, admin endpoints, health and the coverage report — Implementation Plan

Rewritten 2026-12-15 for the simplified design; the first version of this plan is in git history.

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking. Use the repo's `go-tdd` skill for every Go task.

**Goal:** An admin installs a customer-owned Slack app through XRPC, sees its health, unmatched people, failures and coverage, and a Slack workspace is mirrored into group-owned bridged spaces: one space per channel the bot is in, public channels readable by group members with a full Slack account, private channels and group DMs readable by exactly their members, messages and threads as `bridge.message`, files as `bridge.document`, kept current by polling and by Slack Events API webhooks.

**Architecture:** Package `internal/bridge/connectors/slack` is a `Connector` over an interface-level client `API` with two implementations: `httpAPI` (standard library through phase 3's `source.Requester`) and `FakeAPI` (in memory). The access lane (`SyncAccess`, `IdentityChanged`, `HandleEvent`) owns every audience; the content lane (`CrawlAll`, `CrawlChanges`, `Prune`) only creates closed spaces and writes records. Push is the Slack Events API: phase 3's events endpoint verifies Slack's request signature through `EventReceiver.VerifyEvent` and stores events by `event_id`; polling runs behind it. The host side adds `bridge.Admin`, a group-checked admin facade, its XRPC methods under `network.habitat.bridge.*`, a health report, and the coverage report (moved here from phase 3).

**Tech Stack:** Go, `net/http`, `net/http/httptest`, phase 3 `internal/bridge/source`, River via `internal/jobs`, GORM (both dialects), testify, lexgen.

**Spec:** `docs/superpowers/specs/2026-12-07-external-bridges-design.md` ("Simplified approach" S1-S8 and "Names shared by the phase plans", "Connector contract", "What each connector must do", "Policy guidance", "Connection record and credentials", "Host state", "Worked examples: Slack", revised "Phasing" item 4); `docs/superpowers/specs/2026-12-11-bridge-connector-assessments.md` ("Slack"). Builds on phases 0-3 as rewritten. Findings applied: 29, 37, 38, 43, 305-310 (`docs/superpowers/plans/2026-12-14-bridges-implementation-findings.md`).

## Global Constraints

- **No real Slack account exists.** Every behaviour is built against `type API interface`. `httpAPI` is tested only with `httptest` servers replaying hand-written JSON fixtures in `internal/bridge/connectors/slack/testdata/` that follow Slack's documented shapes. The conformance suite runs against `FakeAPI`. See "Verified only against fixtures".
- **HTTP only through `source.Requester`** with the Slack classifier (Task 4) and `k.Limiter()` as its budget. No Slack SDK. No new dependency (no websocket library: **no Socket Mode**; `Streamer` is phase 7).
- **Customer-owned internal app**, created by hand from a manifest (finding 43). Bot scopes: `channels:read`, `groups:read`, `mpim:read`, `channels:history`, `groups:history`, `mpim:history`, `users:read`, `users:read.email`, `team:read`, `files:read`. No app-level token. `channels:join` is **not** requested: the bot never joins a channel itself.
- **What is lost without Socket Mode.** The customer must expose pear's events URL (`https://<pear domain>/bridge/events/slack/<connection id>`) to the public internet over HTTPS, so a pear behind a firewall gets no push and runs on polling alone; Slack retries a failed delivery only a few times and does not hold events for a receiver that is down, so a missed event is repaired by the next poll, not replayed; the admin must copy the app's signing secret into pear. In return there is no held socket per connection and no websocket dependency.
- **DMs are out of scope.** `conversations.list` is called with `types=public_channel,private_channel,mpim`, never `im`. An event whose `channel_type` is `im` or `app_home` is dropped before it is stored.
- **Privacy from `is_private`, never from the id prefix.**
- **Guests are not "everyone".** The connection role `members` is held only by resolved group members whose Slack user is not `deleted`, `is_bot`, `is_app_user`, `is_restricted` or `is_ultra_restricted`, and whose `team_id` is the connection's team.
- **Identity is verified email only (S: Deferred).** A Slack user resolves only by an email Slack reports as confirmed. No account links; a user with no confirmed or matching email is `Watch`ed and listed as unmatched.
- **Space types:** `network.habitat.bridge.slack.channel` (public) and `network.habitat.bridge.slack.conversation` (private channel, group DM). Space key = conversation id. The type is fixed at creation (finding 37): a public↔private conversion keeps the space and changes only its audience. "Nobody" is an empty `MemberAudience` (finding 38).
- **Record keys:** messages `bridge.MessageKey(conn, channelID+"/"+ts, tsTime)`; files `bridge.DocumentKey(conn, channelID+"/file/"+fileID)`.
- **Checkpoints are timestamps**, never Slack cursors.
- **Cadences** (connector defaults): access 10 min, crawl 15 min, prune 7 days, full crawl 7 days. Events are hints; they do not lengthen any cadence.
- **Lanes (S1).** Calls that change an audience, a member list or a role assignment are access-lane only; `ErrWrongLane` otherwise. `Spaces().Create` is content lane, creates closed and queues an access sync.
- **Passes return `(bridge.Progress, error)`** (S2). A pass that must run again returns `More` with its place saved; it never inserts a job.
- **Admin is not a reader**; one connection per (group, source). Both dialects: every test that takes a lock also runs on Postgres (finding 150); plan-shape tests assert properties, not index names (finding 277). No model name appears in code or docs.
- Commands (no `moon`, no Docker; `.superpowers/sdd/ENV.md`):
  - Postgres: `pg_ctlcluster 16 main start`; `export HABITAT_TEST_PGURL='postgres://habitat:habitat@localhost:5432/habitat_test?sslmode=disable'`.
  - Tests: `go test -count=1 ./internal/bridge/... ./internal/pearserver/ ./internal/atgrp/`; SQLite only: `env -u HABITAT_TEST_PGURL go test ...`.
  - Lexicons: `habitat-lexgen`, then `git status --short api/`; commit only this task's files; delete the six known unrelated untracked `api/habitat/{apps,authGroup,authMember,docs,docs_comments,drop}.go`.
  - Migration (Task 1): from `cmd/pear`, `export ATLAS_POSTGRES_DEV_URL='postgres://habitat:habitat@localhost:5432/atlas_dev?sslmode=disable&search_path=public'`, `go run ./schema postgres > .atlas/postgres.sql && go run ./schema sqlite > .atlas/sqlite.sql`, `atlas migrate diff --env sqlite <name> && atlas migrate diff --env postgres <name>`, then the drift loop in ENV.md.
  - Before each commit: `golangci-lint fmt <changed dirs>` and `golangci-lint run <changed packages>`; never from the repo root.
- Commit prefixes: `bridge:`, `slack:`, `pearserver:`, `lexicons:`, `pear:`, `atgrp:`.
- **Porting.** The working tree is PR #1838 (not for merge); each task says what to port. Nothing from `external/onyx` `ee` directories or `external/airbyte` is copied.

## Review Focus

1. **A channel made private between two access syncs.** No reliable event announces it. The next read of the channel must remove the connection role grant before any member is added, so a member who is not in the private channel never reads it at a committed point. Pinned in Task 8 (`TestPublicToPrivateNarrowsFirst`).
2. **The bot is removed from a private channel.** The bot can no longer read who is in it. Access must drop to nobody in that run, the space must not be deleted until two prunes agree, and a transient members-read failure must keep (not widen, not wipe) the current audience. Pinned in Task 8 (`TestBotRemovedMeansNobody`, `TestMembersReadFailureKeepsAudience`) and Task 9 (`TestPruneBotAbsentTwiceDeletes`).
3. **A history read that returns nothing.** A channel that had messages and now returns an empty page (`not_in_channel`, a permission blip) is an outage: the full-crawl sweep and the prune delete nothing in it. Pinned in Task 9 (`TestEmptyHistoryIsOutageInFullCrawl`).
4. **Email that Slack has not confirmed.** An unconfirmed or hidden email never resolves a member and is never even watched as an email. Pinned in Task 7 (`TestUnconfirmedEmailNeverResolves`).
5. **The events endpoint.** An unsigned, wrongly signed or replayed (timestamp over 5 minutes old) request stores nothing and is answered 401; the `url_verification` handshake is answered only when its signature is valid; a retried delivery with the same `event_id` is stored once; an `im` event is dropped. Pinned in Task 10 (`TestVerifyEventRejectsBadSignatureAndReplay`, `TestSlackEventsEndpointEndToEnd`).

---

## File structure

| File | Responsibility |
| --- | --- |
| `internal/bridge/coverage.go` (port and change), `coverage_test.go` | `Kit.Unreachable`, `bridge_coverage` with `pass`, generation, clear rule, truncated marker |
| `internal/bridge/install.go` (new) | `InstallStep`, `Installer`, `Cadences`, `Cadenced`, `WatchLabeler` |
| `internal/bridge/admin.go` (new), `admin_health.go` (new), `admin_test.go` | `Admin`: every admin operation, group-checked; `Health`, unmatched, failures, coverage reads |
| `internal/bridge/connection_record.go` (new) | `network.habitat.bridge.connection` record writes into the group's members space |
| `lexicons/network/habitat/bridge/{connection,createConnection,updateConnection,validateConnection,enableConnection,pauseConnection,resumeConnection,removeConnection,listConnections,getConnection,getSettingsSchema,setWebhookSecret,getHealth,listUnmatched,listFailures,getCoverage}.json` (new) | Record and admin methods |
| `internal/pearserver/bridge_connections.go` (new), `routes.go` (modify) | XRPC handlers |
| `internal/atgrp/habitat.go` (modify) | `BridgeConfigureMethods` in the admin role's configure permission |
| `internal/bridge/connectors/slack/api.go` | `API` interface and Slack types |
| `.../http.go`, `classify.go` | `httpAPI`, classifier rules, `LimitPolicies` |
| `.../fake.go` | `FakeAPI` |
| `.../connector.go` | `Connector`, `New`, settings schema, install steps, `Validate`, identity of the credential |
| `.../users.go` | users, principals, connection role, `IdentityChanged`, `LabelWatch` |
| `.../access.go` | `SyncAccess`, `applyScope`, audience mapping |
| `.../crawl.go`, `text.go`, `prune.go` | `CrawlAll`, `CrawlChanges`, `Prune`, messages, files, mrkdwn |
| `.../events.go`, `signature.go` | `VerifyEvent`, `HandleEvent`, request signing |
| `.../testdata/*.json`, `*_test.go`, `harness_test.go` | fixtures, tests, conformance harness |
| `cmd/pear/flags.go`, `components.go` (modify) | `bridge_connector` flag, registry |

---

### Task 1: The coverage report

**Files:** Port and change `internal/bridge/coverage.go`, `coverage_test.go` from PR #1838; modify `internal/bridge/jobs.go` (stamps, clears), `internal/bridge/models.go`; new migration in `cmd/pear/migrations/{sqlite,postgres}`.

**Interfaces:**
- Consumes: phase 1 `Kit` (fenced `k.write`), `KitItems.BeginGeneration`, the access pass's and the full crawl's "done and not partial" stamp point, `bridge_runs`.
- Produces:

```go
// package bridge
const MaxCoverageRows = 500 // reason ≤1024 bytes, name ≤256, URLs stripped of userinfo, query and fragment
type Unreachable struct{ Kind, Name, Reason string; FirstSeen, LastSeen time.Time }
type CoverageReport struct{ Rows []Unreachable; Truncated bool } // Rows ordered by kind, name
func (k *Kit) Unreachable(kind, name, reason string) // kind ^[a-z-]{1,32}$; any lane
// bridge_coverage: connection, kind, name (primary key); reason, pass ("access"|"full"|"other"), generation int64, first_seen, last_seen
```

Behaviour (what changes from #1838, which kept `run_id` and cleared by run id):
- The `pass` column says which pass reported a row (finding 306): the access sync reports `access`; the full crawl and every other content pass report `full` or `other`; a row's `generation` is the item generation open when it was reported (0 if none).
- **Clearing (findings 307, 309).** Only a pass that ends `Done` and not partial clears, and only rows last seen **before that pass began**. The access sync clears `pass = 'access'` rows with `last_seen < <access pass start>`. A full crawl attempt clears `pass <> 'access'` rows with `last_seen < <attempt start>`, where the attempt start is stamped when `BeginGeneration` opens a new generation and survives resumed slices; rows an incremental crawl reports while the full crawl is between slices therefore survive. A failed coverage write marks the run partial (the clear is then skipped).
- **Truncation (finding 308).** At `MaxCoverageRows` further new entries are dropped with a log line and a marker row (`kind = "truncated"`, `name = "-"`) is upserted; the marker is excluded from the count, is cleared by the same rule as any row of its pass, and surfaces as `CoverageReport.Truncated`. Existing rows are still renewed at the cap.
- A fenced kit records nothing. `Host.Coverage` is unexported (`coverageOf`) so the only read is `Admin.Coverage` (Task 2, finding 310).

- [ ] **Step 1: Write failing tests** (`internal/bridge/coverage_test.go`, `bridgetest.Env`, both dialects):
  - `TestUnreachableUpsertsAndStripsURLs` (name with `https://u:p@x/y?token=1#f` stored as `https://x/y`).
  - `TestAccessSyncClearsOnlyAccessRows` (an access row and a full row; a Done access pass that does not report the access row clears it, the full row stays).
  - `TestPartialPassClearsNothing` (pass calls `k.MarkPartial`; nothing deleted).
  - `TestFullCrawlClearsOnlyRowsSeenBeforeAttempt` (row reported by an incremental crawl between two slices of an attempt survives the Done non-partial full crawl; a row from before the attempt that was not renewed is deleted).
  - `TestResumedSliceKeepsAttemptStart` (slice 2 does not move the start).
  - `TestTruncatedMarkerAtCap` (500 rows, a 501st dropped: `Truncated == true`, 500 rows, existing rows still renewable; a Done pass that reports fewer than the cap clears the marker).
  - `TestCoverageWriteFailureMarksPartial`.
- [ ] **Step 2:** `go test ./internal/bridge/ -run 'Unreachable|Coverage' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement; add `pass` and `generation` to `CoverageRow`, drop `run_id`; generate the migration (both dialects); run the drift loop.
- [ ] **Step 4:** Run with `HABITAT_TEST_PGURL`. Expected: PASS.
- [ ] **Step 5:** Commit `bridge: coverage rows keep their pass and generation, with a truncated marker`.

### Task 2: `bridge.Admin`: connection operations, health, unmatched, failures

**Files:** Create `internal/bridge/install.go`, `admin.go`, `admin_health.go`, `connection_record.go`, `admin_test.go`; modify `internal/bridge/host.go` (`func (h *Host) Admin() *Admin`).

**Interfaces:**
- Consumes: phase 1 `Host.CreateConnection`, `Enable`, pause/resume (test branch `Suspend`/`Resume`; this plan calls them `h.Pause(ctx, id, reason)` and `h.Resume(ctx, id)`), `RemoveConnection`, `SettingsSchema`, `bridge_runs`, `bridge_failures`, `bridge_watches`, `Connection.CloseAfterHours`; phase 2 resolver (`Principal` resolves to a member or not); phase 3 `Host.SetWebhookSecret`, `Host.CallbackURL`, `Connection.LastEventAt`, `ValidateSettings`; atgrp `MembersSpace`.
- Produces:

```go
// package bridge
type InstallStep struct{ ID, Title, Body, Link, Copy string; Fields []string } // ID ^[a-z-]{1,32}$; Fields name settings, secrets, or the pseudo-field "webhookSecret"
type Installer interface{ InstallSteps(conn Connection, callbackURL string) []InstallStep }  // optional
type Cadences struct{ Access, Crawl, Prune, Full time.Duration }
type Cadenced interface{ DefaultCadences() Cadences }                                       // optional; else host defaults
type WatchLabeler interface{ LabelWatch(ctx context.Context, k *Kit, tag string) string }  // optional; else the raw tag

type Admin struct{ /* host */ }
func (h *Host) Admin() *Admin
// Every method takes the caller's group first and resolves the connection with groupConnection:
// a connection of another group, or a removed one, is ErrConnectionNotFound (finding 310).
func (a *Admin) Install(ctx, group, admin syntax.DID, source, name string, config, secrets json.RawMessage, o ConnectionOptions) (Connection, []InstallStep, error)
func (a *Admin) Update(ctx, group syntax.DID, id ConnectionID, u ConnectionUpdate) error
func (a *Admin) Validate(ctx, group syntax.DID, id ConnectionID) ([]Check, error)      // read-only; enables nothing
func (a *Admin) Enable(ctx, group syntax.DID, id ConnectionID) ([]Check, error)        // Validate, enable only if all pass
func (a *Admin) Pause(ctx, group syntax.DID, id ConnectionID, reason string) error
func (a *Admin) Resume(ctx, group syntax.DID, id ConnectionID) error
func (a *Admin) Remove(ctx, group syntax.DID, id ConnectionID) error
func (a *Admin) List(ctx, group syntax.DID) ([]ConnectionSummary, error)
func (a *Admin) Get(ctx, group syntax.DID, id ConnectionID) (ConnectionStatus, error)
func (a *Admin) SettingsSchema(group syntax.DID, source string) (json.RawMessage, error) // only registered sources; ErrUnknownSource
func (a *Admin) SetWebhookSecret(ctx, group syntax.DID, id ConnectionID, secret []byte) error
func (a *Admin) Health(ctx, group syntax.DID, id ConnectionID) (Health, error)
func (a *Admin) Unmatched(ctx, group syntax.DID, id ConnectionID, after int64, limit int) ([]UnmatchedPrincipal, int64, error) // limit ≤200
func (a *Admin) Failures(ctx, group syntax.DID, id ConnectionID, after string, limit int) ([]FailureRow, string, error)
func (a *Admin) Coverage(ctx, group syntax.DID, id ConnectionID) (CoverageReport, error)

type ConnectionUpdate struct{ Name *string; Config, Secrets json.RawMessage; AccessMode *string; MirrorPublic *bool; CloseAfterHours *int } // CloseAfterHours 0 = off, ≤8760
type ConnectionSummary struct{ ID ConnectionID; Source, Name string; Enabled, Paused bool; State HealthState }
type ConnectionStatus struct{ Connection Connection; Health Health; InstallSteps []InstallStep; WebhookSecretSet bool; CallbackURL string; RevocationDelay time.Duration }
type UnmatchedPrincipal struct{ ID int64; Kind, Value, Label string; Tags []string; Since time.Time }
var ErrUnknownSource = errors.New("bridge: unknown source")

type HealthState string // "healthy", "attention", "unhealthy", "paused", "disabled"
type HealthReason struct{ Code, Detail, Remedy string }
type PassHealth struct{ Pass string; StartedAt, DoneAt *time.Time; Health, Detail string } // from bridge_runs
type Health struct {
    State HealthState; LastGoodAccessSync *time.Time; LastEventAt *time.Time
    Passes []PassHealth; Reasons []HealthReason
    CloseAfterHours int; ClosedByTimeout bool
}
```

Behaviour:
- `Install`: `ErrUnknownSource` unless the registry has the source; `CreateConnection` (settings validated against the closed schema, secrets stored through phase 1's credential table; a connector's cadences from `Cadenced`); the connection is created **disabled**; the `network.habitat.bridge.connection` record (`source`, `name`, `config` non-secret, `enabled`, `accessMode`, `mirrorPublic`, `roleMap` unknown, `createdBy`, `createdAt`) is written into `atgrp.MembersSpace(group)` in the same transaction as the row; returns `Installer.InstallSteps(conn, h.CallbackURL(conn))`. Port the record-write shape from the MCP/LLM-config handlers; written new otherwise.
- `Update`: validates the merged settings (nothing changes on failure); new `Secrets` replace credentials; a change to `AccessMode`/`MirrorPublic` inserts an access job (applied by the next sync); `CloseAfterHours` is stored (`bridge_connections.close_after_hours`, phase 1) and enforced by phase 1's watchdog; rewrites the record. `Remove` deletes the record, then `RemoveConnection` (teardown from the host's own records). `Enable`/`Pause`/`Resume` also rewrite `enabled` in the record.
- `Health` (all derived, nothing stored): state `disabled`, `paused`; otherwise `unhealthy` if any `credentials`, `access-stale` or `closed-by-timeout` reason, `attention` if only `partial-access`, `failures`, `unreachable`, `unmatched` reasons, else `healthy`. Reason codes and remedies are a fixed table: `credentials` (suspended by a `ConfigError`/`CredentialsError`; remedy is the connection's stored `SuspendRemedy`), `never-synced` (enabled, no `access_synced_at` yet; informational until 3× the access cadence, then `access-stale`), `access-stale` (`now - access_synced_at > max(3 × AccessEvery, 1h)`; remedy "open Failures and Coverage; the last good sync time is shown"), `partial-access` (last access run's health `partial`), `closed-by-timeout` (`CloseAfterHours > 0` and older than that: `ClosedByTimeout = true`; remedy "fix the failing sync, spaces reopen on its next success"), `failures` (any `bridge_failures` row), `unreachable` (any non-marker coverage row), `unmatched` (any unresolved watch). `LastGoodAccessSync` is `access_synced_at`. S5: readers keep last known permissions while unhealthy; the report says so in `Detail`.
- `Unmatched`: `bridge_watches` rows whose principal currently resolves to no member (phase 2 resolver), keyset-paged on the watch id, labelled by `WatchLabeler` when the connector implements it (the label never contains a secret).
- `SetWebhookSecret` stores through phase 3's `Host.SetWebhookSecret`; the secret is never returned or logged. No output of any method contains a credential or webhook secret.

- [ ] **Step 1: Write failing tests** (`admin_test.go`, `bridgetest.Env`, fake connector registered as an `Installer` and `WatchLabeler`):
  - `TestInstallWritesRecordAndRowDisabled` (record in the members space, `enabled: false`, no secret in it); `TestInstallUnknownSource`; `TestInstallAppliesConnectorCadences`.
  - `TestAdminRefusesOtherGroupsConnection` (table over every `Admin` method taking an id: another group's id and a removed id both give `ErrConnectionNotFound`; nothing changed).
  - `TestUpdateRejectsInvalidSettingsChangesNothing`; `TestUpdateAccessModeQueuesAccess`; `TestUpdateCloseAfterHoursBounds` (-1 and 8761 rejected; 0 clears).
  - `TestValidateDoesNotEnable`; `TestEnableOnlyWhenAllChecksPass`; `TestPauseResumeRewriteRecord`; `TestRemoveDeletesRecordThenTearsDown`.
  - `TestHealthReasons` (table: one subtest per reason code above, each asserting state, code and a non-empty remedy; `TestHealthHealthy`; `TestHealthReportsLastGoodSyncWhenFailing`).
  - `TestUnmatchedListsUnresolvedWatchesWithLabels`; `TestUnmatchedPagesAndCapsLimit`; `TestFailuresPage`; `TestCoverageThroughAdminIncludesTruncated`.
  - `TestNoOutputLeaksSecrets` (JSON of `Get`, `Health`, `List` for a connection with a known secret contains neither the credential nor the webhook secret).
  - Lock-taking paths (`Update` with credentials, `Remove`) run on Postgres as well.
- [ ] **Step 2:** `go test ./internal/bridge/ -run 'Admin|Install|Health|Unmatched' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement. `Admin` holds no state; each method is a thin wrapper that calls `groupConnection` first.
- [ ] **Step 4:** Run with `HABITAT_TEST_PGURL`. Expected: PASS.
- [ ] **Step 5:** Commit `bridge: group-checked admin operations, health and unmatched principals`.

### Task 3: Admin XRPC methods and lexicons

**Files:** Create the 16 lexicon files listed in the File structure and the generated `api/habitat` files; create `internal/pearserver/bridge_connections.go`, `bridge_connections_test.go`; modify `internal/pearserver/routes.go`, `internal/atgrp/habitat.go` (+ test).

**Interfaces:**
- Consumes: `Admin` (Task 2); `groupHostCaller`, `requireGroupMethod`, `httpx` helpers as used by `internal/pearserver/bridge_account_link.go` (port that handler shape, written new for the methods).
- Produces:
  - Record `network.habitat.bridge.connection` (key `any` = connection id): `source` ≤64, `name` ≤256, `config` unknown, `enabled` bool, `accessMode` (knownValues `mirror`, `org`, `admins`), `mirrorPublic` bool, `roleMap` unknown, `createdBy` did, `createdAt` datetime.
  - Procedures (every input has `group` did): `createConnection {source, name, config, secrets, accessMode?}` → `{connection, installSteps[]}`; `updateConnection {connection, name?, config?, secrets?, accessMode?, mirrorPublic?, closeAfterHours?}` → `{}`; `validateConnection {connection}` and `enableConnection {connection}` → `{enabled?, checks[] {name, ok, detail?, remedy?}}`; `pauseConnection {connection, reason?}`, `resumeConnection`, `removeConnection` → `{}`; `setWebhookSecret {connection, secret}` → `{}`.
  - Queries: `listConnections {group}` → `{connections[] {connection, source, name, enabled, paused, state}}`; `getConnection {group, connection}` → `{connection, source, name, enabled, paused, pauseReason?, pauseRemedy?, accessMode, mirrorPublic, closeAfterHours, webhookSecretSet, callbackUrl, revocationDelaySeconds, installSteps[], health}`; `getSettingsSchema {group, source}` → `{schema}`; `getHealth {group, connection}` → `{state, lastGoodAccessSync?, lastEventAt?, passes[], reasons[] {code, detail, remedy}, closeAfterHours, closedByTimeout}`; `listUnmatched {group, connection, cursor?, limit?}` → `{principals[] {kind, value, label?, tags[], since}, cursor?}`; `listFailures {group, connection, cursor?, limit?}` → `{failures[] {externalId, reason, attempts, lastTriedAt}, cursor?}`; `getCoverage {group, connection}` → `{rows[] {kind, name, reason, firstSeen, lastSeen}, truncated}`.
  - `atgrp.BridgeConfigureMethods` (all 15 method NSIDs) appended to `configurePermission()`; `GrantBuiltinMethods` adds them to existing admin roles.

Behaviour: every handler is `groupHostCaller` then `requireGroupMethod(group, method)` (a member without the admin role's configure permission gets 401), then exactly one `Admin` call; `ErrConnectionNotFound` → 404, `ErrUnknownSource`/settings errors → 400 with the field, a failed check list is a 200 with `enabled: false`. When the host runs no bridges, `httpx.WriteNotSupported` as the account-link handlers do.

- [ ] **Step 1: Write failing tests.** `pearserver`: `TestCreateConnectionRequiresAdmin` (plain member → 401, admin → 200 with install steps); `TestEveryAdminMethodRequiresAdmin` (table over all 15 methods: plain member 401); `TestOtherGroupsConnectionIs404` (admin of group A, connection of group B, every method); `TestEnableReturnsChecks`; `TestGetConnectionHidesSecrets` (response JSON has no credential and no webhook secret, `webhookSecretSet` true); `TestRemoveTearsDown`; `TestListUnmatchedPages`; `TestGetCoverageTruncatedFlag`. `atgrp`: `TestGrantBuiltinMethodsAddsBridgeConfigure`.
- [ ] **Step 2:** `go test ./internal/pearserver/ ./internal/atgrp/ -count=1`. Expected: FAIL.
- [ ] **Step 3:** Write lexicons, run `habitat-lexgen`, implement handlers and routes.
- [ ] **Step 4:** Run with `HABITAT_TEST_PGURL`. Expected: PASS.
- [ ] **Step 5:** Commit `bridge: admin XRPC methods under network.habitat.bridge`.

(The admin UI is TypeScript and consumes these methods; it is not planned here, and the install steps, health reasons and remedies above are its content.)

### Task 4: The Slack `API`, its HTTP client and fixtures

**Files:** Create `internal/bridge/connectors/slack/api.go`, `http.go`, `classify.go`, `http_test.go`, `testdata/*.json`.

**Interfaces:**
- Consumes: phase 3 `source.Requester`, `source.Classifier`, `source.Rule`, `source.DefaultRules`, `source.Backoff`, `source.DoJSON`, `source.Page`, `source.Pages`, `source.Budget`, `source.ErrorMapper`; `bridge.LimitPolicy`.
- Produces:

```go
type API interface {
    AuthTest(ctx context.Context) (Auth, error)                                            // auth.test (+ X-OAuth-Scopes)
    TeamInfo(ctx context.Context) (Team, error)                                            // team.info
    Conversations(ctx context.Context, cursor string) (source.Page[Conversation], error)  // types=public_channel,private_channel,mpim exclude_archived=false limit=200
    ConversationInfo(ctx context.Context, id string) (Conversation, error)
    Members(ctx context.Context, id, cursor string) (source.Page[string], error)           // limit=1000
    History(ctx context.Context, q HistoryQuery) (source.Page[Message], error)
    Replies(ctx context.Context, channel, threadTS, oldest, cursor string) (source.Page[Message], error)
    Users(ctx context.Context, cursor string) (source.Page[User], error)                   // limit=200
    FileInfo(ctx context.Context, id string) (File, error)
    Download(ctx context.Context, url string, max int64) ([]byte, error)                    // ErrTooLarge over max
}
type HistoryQuery struct{ Channel, Oldest, Latest, Cursor string; Inclusive bool; Limit int } // Limit ≤ 999
type Auth struct{ TeamID, EnterpriseID, UserID, BotID, URL string; Scopes []string }
type Team struct{ ID, Name, Domain, EnterpriseID string }
type Conversation struct{ ID, Name string; IsPrivate, IsMPIM, IsIM, IsArchived, IsMember, IsExtShared, IsOrgShared bool; SharedTeamIDs []string; Created int64 }
type User struct{ ID, TeamID, Name, RealName, DisplayName, Email string; EmailConfirmed *bool; Deleted, IsBot, IsAppUser, IsRestricted, IsUltraRestricted bool } // nil EmailConfirmed = Slack did not say
type Message struct{ Type, Subtype, TS, ThreadTS, User, BotID, Text string; ReplyCount int; LatestReply string; Edited *struct{ User, TS string }; Files []File }
type File struct{ ID, Name, Title, Mimetype, URLPrivateDownload, Permalink, Mode string; Size, Created int64 }
type SlackError struct{ Method, Code string }
type Credentials struct{ BotToken string }                                                  // xoxb-
func NewHTTPAPI(c Credentials, base string, client *http.Client, budget source.Budget, errs source.ErrorMapper) API // base "https://slack.com/api/"
func Rules() []source.Rule
func LimitPolicies() []bridge.LimitPolicy
```

Behaviour (unchanged from the first plan except the socket parts are gone):
- Form-encoded calls to `base + method` with `Authorization: Bearer <bot token>`; paging follows `response_metadata.next_cursor` inside one `source.Pages` loop and is never persisted.
- Classifier (`Rules()` before `source.DefaultRules()`, first match wins): HTTP 429 and `ok:false` `ratelimited` → `RateLimited` (`Retry-After`); `invalid_auth`, `not_authed`, `token_revoked`, `token_expired`, `account_inactive`, `missing_scope`, `team_access_not_granted` → `ConfigFailure`; `not_in_channel`, `channel_not_found`, `is_archived`, `thread_not_found`, `file_not_found`, `file_deleted` → `Fail` named after the code; any other `ok:false` → `Fail` (`slack-error`). The error is a `*SlackError` reachable with `errors.As`.
- `LimitPolicies` (Slack tiers for an internal app): `conversations.list`, `users.list` Tier 2 (20/min, burst 5); `conversations.history`, `.replies`, `.info`, `team.info` Tier 3 (50/min, burst 10); `conversations.members`, `files.info`, `auth.test` Tier 4 (100/min, burst 20); downloads on `files.slack.com` unlimited except pauses.
- `Download` refuses a declared `Content-Length` above `max` without reading and stops at `max+1` bytes.
- Fixtures mirror the documented responses: `auth_test`, `team_info`, `conversations_list_p1/_p2` (public, private, mpim, archived, Slack Connect, a channel the bot is not in), `conversations_members`, `conversations_history` (root, thread root with `reply_count`, `channel_join`, a message with a file, a `tombstone`), `conversations_replies`, `users_list` (full, guest, single-channel guest, deleted, bot, confirmed email, unconfirmed email, hidden email), `files_info`, `error_ratelimited`, `error_not_in_channel`, `error_invalid_auth`.

- [ ] **Step 1: Write failing tests** with an `httptest.Server` serving fixtures by method and asserting token and parameters: `TestConversationsPagesFollowCursor`; `TestConversationsTypesExcludeIM`; `TestUsersParseConfirmedUnconfirmedHidden` (`EmailConfirmed` is `nil` when absent, false when `false`); `TestHistoryParsesThreadsAndFiles`; `TestOkFalseRatelimitedPauses`; `Test429RetryAfter`; `TestInvalidAuthIsConfig`; `TestNotInChannelIsSlackError`; `TestTruncatedBodyRetried` (a body cut mid-JSON is retried, never read as an empty page); `TestDownloadRefusesOversize`; `TestScopesFromHeader`.
- [ ] **Step 2:** `go test ./internal/bridge/connectors/slack/ -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `slack: web API client`.

### Task 5: `FakeAPI`, an in-memory workspace

**Files:** Create `internal/bridge/connectors/slack/fake.go`, `fake_test.go`, `contract_test.go`.

**Interfaces:**
- Produces:

```go
type FakeAPI struct{ /* mutex-guarded workspace */ }
func NewFakeAPI(teamID string) *FakeAPI
var _ API = (*FakeAPI)(nil)
func (f *FakeAPI) AddUser(u User)
func (f *FakeAPI) SetUser(id string, mutate func(*User))
func (f *FakeAPI) AddChannel(c Conversation, memberIDs ...string) // the bot is a member iff c.IsMember
func (f *FakeAPI) SetChannel(id string, mutate func(*Conversation))
func (f *FakeAPI) SetMembers(channel string, memberIDs ...string)
func (f *FakeAPI) DeleteChannel(id string)
func (f *FakeAPI) Post(channel string, m Message) string // returns ts from a monotonic fake clock
func (f *FakeAPI) Edit(channel, ts, text string)
func (f *FakeAPI) Delete(channel, ts string)
func (f *FakeAPI) Fail(method, channel, code string)     // "" clears
func (f *FakeAPI) EmptyHistory(channel string, on bool)  // answers ok with no messages
func (f *FakeAPI) RevokeTokens()
func (f *FakeAPI) Events(on bool)                         // each mutation records the Events API body Slack would send
func (f *FakeAPI) Pending() [][]byte                      // event_callback bodies not yet delivered
func (f *FakeAPI) Take() [][]byte
```

Behaviour: with `Events(true)` each mutation appends an `event_callback` body with a unique `event_id`: `message`, `message` subtype `message_changed` or `message_deleted`, `member_joined_channel`, `member_left_channel`, `channel_created`, `channel_rename`, `channel_archive`, `channel_deleted`, `group_left`. Membership events exist only for channels the bot is in. History honours `oldest`, `latest`, `inclusive`, `limit` and pages; the bot reads only channels it is in (`not_in_channel` otherwise); `channel_not_found` after `DeleteChannel`; `invalid_auth` after `RevokeTokens`.

- [ ] **Step 1: Write failing tests:** `TestFakeHistoryWindow`; `TestFakeNotInChannel`; `TestFakeEventsOnlyForJoinedChannels`; `TestFakeEditProducesMessageChanged`; `TestContractFakeMatchesHTTP` (one scenario table run against `NewHTTPAPI` on the fixture server and a `FakeAPI` seeded alike; equal pages, users, conversations and error codes).
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `slack: an in-memory fake workspace`.

### Task 6: Connector shell: settings, install steps, `Validate`, credential identity

**Files:** Create `internal/bridge/connectors/slack/connector.go`, `connector_test.go`.

**Interfaces:**
- Consumes: Task 2 `Installer`, `Cadenced`; phase 1 `Connector`, `Factory`, `Kit.Credentials/Config/State`, `KitState.ClearCheckpoints`, `ErrCursorExpired`, `CredentialsError`, `ConfigError`, `SnoozeError`; phase 3 settings schema, `RateLimited`.
- Produces:

```go
const Source = "slack"
const ChannelType syntax.NSID = "network.habitat.bridge.slack.channel"
const ConversationType syntax.NSID = "network.habitat.bridge.slack.conversation"
type Options struct{ NewAPI func(c Credentials, k *bridge.Kit) API; Now func() time.Time } // default NewAPI: NewHTTPAPI over pear's outbound client and k.Limiter()
func New(o Options) bridge.Factory
type Settings struct {
    HistoryDays      int    `json:"historyDays,omitempty"`      // 0 = all
    IncludeFiles     bool   `json:"includeFiles"`               // default true
    ArchivedChannels string `json:"archivedChannels,omitempty"` // "keep" (default) | "remove"
}
// Secrets: {"botToken": "xoxb-…"} writeOnly. The signing secret is the connection's webhook secret.
func (c *Connector) Source() string
func (c *Connector) SpaceTypes() []syntax.NSID
func (c *Connector) SettingsSchema() json.RawMessage          // closed
func (c *Connector) LimitPolicies() []bridge.LimitPolicy      // Slack's tiers
func (c *Connector) DefaultCadences() bridge.Cadences         // 10m, 15m, 7d, 7d
func (c *Connector) InstallSteps(conn bridge.Connection, callbackURL string) []bridge.InstallStep
func (c *Connector) Validate(ctx context.Context, k *bridge.Kit) []bridge.Check
func (c *Connector) ensureIdentity(ctx context.Context, k *bridge.Kit, api API) (Auth, error)
```

Behaviour:
- **Install steps, in this order** (the order is a decision: Slack sends a signed `url_verification` request when the Request URL is saved, so pear must already hold the signing secret): (1) "Create the app from this manifest" (`Copy` = manifest JSON: bot scopes above, `socket_mode_enabled: false`, bot events `message.channels`, `message.groups`, `message.mpim`, `member_joined_channel`, `member_left_channel`, `channel_created`, `channel_rename`, `channel_archive`, `channel_unarchive`, `channel_deleted`, `group_archive`, `group_unarchive`, `group_deleted`, `group_left`, `file_deleted`; **no** `request_url` yet); `Link` `https://api.slack.com/apps?new_app=1`. (2) "Paste the app's Signing Secret (Basic Information)": `Fields: ["webhookSecret"]`. (3) "Install the app to your workspace and paste the Bot User OAuth Token": `Fields: ["botToken"]`. (4) "Enable Event Subscriptions and paste this Request URL": `Copy` = `callbackURL`; Slack verifies it against the stored secret. (5) "Invite the app to each channel to mirror (`/invite @Habitat`); private channels are mirrored only where it is invited."
- `Validate` (read-only, each with a remedy): `bot-token` (`AuthTest` ok; remedy "reinstall the app and paste a new bot token"); `scopes` (every required scope in `Auth.Scopes`; remedy names the missing ones and says to reinstall from the manifest); `channels` (at least one conversation with `IsMember`; remedy "invite the app to a channel"); `access-mode` (`mirror`, `org` or `admins`; `declared` fails "Slack does not support declared audiences yet"); `enterprise` (if `Auth.EnterpriseID != ""` the detail says only this workspace is mirrored; passes). The event subscription cannot be read through the API, so no check pretends to; the admin sees `LastEventAt` in health.
- **Obligation 10:** `ensureIdentity` runs first in every pass: it calls `AuthTest`, compares `TeamID/BotID/UserID` with `k.State` key `identity`; on a difference it clears the `crawl`, `full` and `sweep` checkpoints, stores the new identity and `CrawlChanges` returns `bridge.ErrCursorExpired` (the host then runs a full crawl). A different `TeamID` on an existing connection is a `ConfigError` ("this token belongs to another workspace").
- `invalid_auth` and friends surface as `CredentialsError`; rate limits as `SnoozeError` (through the `ErrorMapper` given to `NewHTTPAPI`).

- [ ] **Step 1: Write failing tests** (`FakeAPI`, `bridgetest.NewEnv`): `TestValidateAllPass`; `TestValidateMissingScope` (remedy names `users:read.email`); `TestValidateNoChannel`; `TestValidateRejectsDeclared`; `TestSettingsSchemaIsClosedAndMarksTokenWriteOnly`; `TestRegistryAcceptsSlack` (schema closed, at least one limit policy); `TestInstallStepsOrder` (step 2 precedes the step carrying `callbackURL`; manifest has no `channels:join`, no `request_url`, `socket_mode_enabled` false); `TestDefaultCadences`; `TestIdentityChangeResetsCursors` (BotID changes: checkpoints cleared, `CrawlChanges` returns `ErrCursorExpired`); `TestOtherTeamIsConfigError`; `TestRevokedTokenIsCredentialsError`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `slack: connector settings, install steps and checks`.

### Task 7: Users, verified-email identity and the connection role

**Files:** Create `internal/bridge/connectors/slack/users.go`, `users_test.go`.

**Interfaces:**
- Consumes: phase 1 `KitRoles.Ensure/Assign/Unassign`, `KitState`; phase 2 `KitIdentity.Resolve/Watch/Unwatch`, `IdentityChange`, `bridge.PrincipalEmail`, `bridge.PrincipalAccount`; Task 2 `WatchLabeler`.
- Produces:

```go
type userRecord struct{ ID, TeamID, Email, Name string; EmailConfirmed, Full, Active bool } // k.State "user/<id>"
func (c *Connector) syncUsers(ctx context.Context, k *bridge.Kit, api API) (map[string]userRecord, error)
func (c *Connector) memberFor(ctx context.Context, k *bridge.Kit, u userRecord) (bridge.Member, bool, error)
func (c *Connector) syncConnectionRole(ctx context.Context, k *bridge.Kit, users map[string]userRecord) (bridge.RoleID, error)
func (c *Connector) IdentityChanged(ctx context.Context, k *bridge.Kit, ch bridge.IdentityChange) error // access lane
func (c *Connector) LabelWatch(ctx context.Context, k *bridge.Kit, tag string) string                   // "Ana Lee (no confirmed email)"
```

Behaviour:
- `syncUsers` reads every page of `users.list`. **A failing listing or one with no users is an outage** (error, nothing changed). A `k.State` row is written only when a user changed. `Full` = not bot, app user, restricted or ultra restricted, and `TeamID` is the connection's; `Active` = not deleted.
- `memberFor` resolves **only** `Principal{Kind: PrincipalEmail, Value: u.Email}` and only when `EmailConfirmed` is true. An unresolved user is watched: a confirmed email as the email principal (it resolves when that person joins or verifies), tag `user/<id>`; any other user (no email, hidden, unconfirmed) as the inert `PrincipalAccount` principal `slack:<teamID>:<userID>`, tag `user/<id>`, which never resolves in this release and so is listed to admins as unmatched. An unconfirmed email is never watched as an email.
- `syncConnectionRole`: `Roles().Ensure("members")`; target = resolved members of `Full && Active` users. **Narrow first:** every `Unassign` precedes every `Assign`.
- `IdentityChanged`: tag `user/<id>` re-evaluates that user's role assignment; tag `channel/<id>` re-applies that channel's audience (Task 8 `applyScope`). A member that no longer resolves is removed before anything is added.

- [ ] **Step 1: Write failing tests** (users: `ana@`, `bo@` full and confirmed; `gus@` guest; `del@` deleted; a bot; `hid@` hidden email; `unc@` unconfirmed with an email that matches a group member):
  - `TestGuestNotInConnectionRole`; `TestDeletedUserLosesRole`; `TestBotsIgnored`; `TestOtherTeamUserNotInRole`.
  - `TestUnconfirmedEmailNeverResolves` (no grant for `unc@` although a member has that email; no email-principal watch exists for it; an account-principal watch does; `Admin.Unmatched` lists it with the label).
  - `TestHiddenEmailIsUnmatched`; `TestConfirmedUnknownEmailIsWatchedAsEmail` (joins later → `IdentityChanged` assigns the role).
  - `TestRoleNarrowsFirst` (recorded kit calls: every `Unassign` precedes every `Assign`); `TestEmptyUserListIsOutage` (users.list returns `[]`: error, role holders unchanged).
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `slack: users, verified-email identity and the members role`.

### Task 8: Access sync: audiences for every channel

**Files:** Create `internal/bridge/connectors/slack/access.go`, `access_test.go`.

**Interfaces:**
- Consumes: Task 7; phase 1 `KitSpaces.Get/List/SetAudience`, `bridge.RoleAudience/MemberAudience/UnknownAudience`, `k.Unreachable` (Task 1), `k.SliceDone`, `k.Fail`.
- Produces:

```go
type scopeView struct{ Conv Conversation; Members []string; MembersOK bool }
func (c *Connector) SyncAccess(ctx context.Context, k *bridge.Kit) (bridge.Progress, error)
// applyScope computes the audience of one conversation and sets it. It is the one mapping used by
// SyncAccess, IdentityChanged and HandleEvent, and the only code that calls SetAudience.
func (c *Connector) applyScope(ctx context.Context, k *bridge.Kit, api API, ch string, users map[string]userRecord, role bridge.RoleID) error
func (c *Connector) audienceFor(k *bridge.Kit, v scopeView, users map[string]userRecord, role bridge.RoleID) bridge.Audience
```

Mapping, `accessMode: mirror` (the `accessMode: org` and `admins` rows override it):

| Conversation | Space type (set by Task 9 at creation) | Audience |
| --- | --- | --- |
| Public channel (`!IsPrivate && !IsMPIM`), Slack Connect included | `slack.channel` | `RoleAudience{Roles: [members]}` |
| Public channel shared to only some Grid workspaces (`IsOrgShared`, `SharedTeamIDs` not covering the team) | `slack.channel` | `MemberAudience`: members ∩ full, active, resolved |
| Private channel, group DM | `slack.conversation` | `MemberAudience`: members ∩ active, resolved (guests included) |
| Bot not a member (`IsMember` false), conversation deleted or absent from a complete listing | unchanged | `MemberAudience{}` (nobody, now) plus `k.Unreachable("channel", name, "the app is not in this channel")` |
| Members could not be read (error other than the above) | unchanged | `UnknownAudience{Reason}` plus `k.Fail` (the kit keeps the current audience and marks the pass partial) |
| `accessMode: org` | any | `RoleAudience{[members]}` |
| `accessMode: admins` | any | `MemberAudience{}` |

`mirrorPublic` has no effect: no Slack channel is internet-public.

Behaviour:
- `SyncAccess`: `ensureIdentity`; `syncUsers`; `syncConnectionRole`; list conversations (every page; **an error, or an empty listing while spaces exist, is an outage**: return the error, change nothing). Spaces are the content lane's (Task 9): `SyncAccess` applies audiences only to conversations that already have a space and never creates one, so a new channel stays closed until the access sync the kit queued reaches it. Iterate conversations sorted by id; read members (Tier 4) only where the mapping needs them; `applyScope` each. `k.SliceDone()` between conversations: save `cp/access` = last id and return `More`; the final slice also revokes spaces whose conversation is absent from the complete listing. Only a `Done` non-partial run is stamped fresh by the host (S7).
- **Narrow first inside `applyScope`:** the kit's `SetAudience` applies removals before additions when the kind changes (public↔private); the connector's contract is to pass the complete new audience in one call, never a widened intermediate, and to call `syncConnectionRole` (removals) before any `SetAudience`. Unresolved members are watched with tag `channel/<id>`.
- Per-conversation member-read failure: `k.Fail(Failure{ExternalID: "members/<id>"})` and `UnknownAudience`; other conversations continue.
- The access lane never writes a record and never creates a space.

- [ ] **Step 1: Write failing tests** (`FakeAPI`, `bridgetest.Env`; a space is created through the content-lane path first):
  - `TestPublicChannelGrantsRole` (ana with the role reads; cy with no Slack account does not; guest `gus` does not).
  - `TestPrivateChannelMemberList` (ana and gus listed read; bo not).
  - `TestNewSpaceUnreadableUntilAccessSync` (created closed by Task 9's path; a reader probe sees nobody until `SyncAccess` runs, then ana).
  - `TestPublicToPrivateNarrowsFirst` (convert C1: recorded kit calls show the role audience gone before any member is added; bo, not in the channel, never reads at any committed point, checked with a reader probe after each kit transaction).
  - `TestPrivateToPublicWidensAfterKindChange`.
  - `TestBotRemovedMeansNobody` (`IsMember` false: nobody reads at once, the space still exists, an `Unreachable` row exists, `Admin.Coverage` lists it).
  - `TestMembersReadFailureKeepsAudience` (ana reads; members call fails after bo was added at the source: ana still reads, bo does not; the pass is partial; `access_synced_at` not advanced).
  - `TestMembersFailureOnNewChannelStaysClosed`.
  - `TestEmptyListingIsOutage` (conversations.list returns none while two spaces exist: error, readers unchanged).
  - `TestAbsentConversationRevokedNotDeleted`.
  - `TestGridPartialShareIsMemberList`; `TestOrgModeAndAdminsMode`.
  - `TestAccessSyncResumesAcrossSlices` (cut after one conversation: `More`, then `Done`, equal result to an uninterrupted run).
  - `TestDMsNeverListed` (an `im` in the fake: no audience, no space).
  - `TestAccessLaneNeverWritesRecords` (recorded kit calls contain no `Records()` or `Spaces().Create`).
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `slack: mirror channel audiences in the access lane`.

### Task 9: Content: full crawl, incremental crawl, files, prune

**Files:** Create `internal/bridge/connectors/slack/crawl.go`, `text.go`, `prune.go`, tests alongside.

**Interfaces:**
- Consumes: Task 8 (spaces it opens); phase 1 `KitSpaces.Create/Delete/List`, `KitRecords.PutMessage/PutDocument/PutBlob/Delete`, `KitItems.BeginGeneration/EndGeneration/Touch/TouchScope`, `KitState.Checkpoint/SetCheckpoint`, `k.SliceDone`, `k.Fail`, `k.Retries`, `k.Unreachable`.
- Produces:

```go
func (c *Connector) CrawlAll(ctx context.Context, k *bridge.Kit) (bridge.Progress, error)
func (c *Connector) CrawlChanges(ctx context.Context, k *bridge.Kit) (bridge.Progress, error)
func (c *Connector) Prune(ctx context.Context, k *bridge.Kit) (bridge.Progress, error)
func (c *Connector) ensureSpace(ctx context.Context, k *bridge.Kit, conv Conversation) (habitat_syntax.SpaceURI, error) // Create(type from IsPrivate/IsMPIM, key=id, name), closed; never SetAudience
func (c *Connector) crawlChannel(ctx context.Context, k *bridge.Kit, api API, conv Conversation, from string, users map[string]userRecord) (bridge.Progress, error)
func (c *Connector) putMessage(ctx context.Context, k *bridge.Kit, space habitat_syntax.SpaceURI, ch string, m Message, users map[string]userRecord) error
func toMarkdown(text string, users map[string]userRecord) string
const overlap = 30 * time.Minute
const deepSweepWindow = 7 * 24 * time.Hour
```

Behaviour:
- **Content lane only.** `ensureSpace` creates the space (closed; the kit queues an access sync) or returns the existing one; a crawl never changes an audience. A new channel's records are written into its closed space; readers see them after the access sync.
- Users for mention names and authors are read from `k.State` `user/<id>` rows (written by the access lane); a missing row prints the raw id. An author's DID is set only when `k.Identity().Resolve` finds a member.
- **Records.** One `bridge.message` per message: `text` (mrkdwn → markdown: `<@U1>` → `@name`, `<#C1|x>` → `#x`, `<url|label>` → `[label](url)`), `createdAt` from `ts`, `editedAt` from `edited.ts`, `thread` and `replyTo` for thread replies, `origin.author`. Skipped subtypes: `channel_join`, `channel_leave`, `channel_topic`, `channel_purpose`, `channel_name`, `tombstone`. Bot messages are kept. **Files** (`IncludeFiles`): one `bridge.document` per (channel, file); `Size` ≤ 5 MiB is downloaded and written with `PutBlob` (text files also fill `text`); larger, or `ErrTooLarge`, writes the document without `file` and then `k.Fail(Failure{ExternalID, Reason: "too-large"})`; `hidden_by_limit` and `tombstone` files write nothing.
- **Full crawl** (`CrawlAll`): `BeginGeneration`; for every conversation with `IsMember` (archived included), `ensureSpace`, then newest-first `History(latest = checkpoint)`, replies of every root with `ReplyCount > 0`, `SetCheckpoint("full", ch, oldestTSWritten)`, stopping at `HistoryDays`; record the channel's newest `ts` as its incremental cursor `cp/crawl/<ch>` if none exists. `k.SliceDone()` at a page or channel boundary: save, return `More`. A conversation the bot is not in: `k.Unreachable`. **Obligation 9:** a channel whose history errors (`not_in_channel`, `channel_not_found`, repeated failure) or returns no messages although it has a `cp/crawl/<ch>` cursor (messages were written before) is skipped with `TouchScope(key)` and `k.Unreachable("channel", name, "history unreadable")`, so the host's sweep leaves it alone. Message deletes at the source are removed by the host's sweep at a `Done` non-partial full crawl, so deletes reach Habitat within one full-crawl cadence (7 days).
- **Incremental** (`CrawlChanges`): retry `k.Retries()` first; list conversations; for each non-archived conversation with `IsMember`: no space or no cursor → `ensureSpace` and `crawlChannel` from the beginning (a channel created after install is backfilled here, honouring `SliceDone`); otherwise `History(oldest = cursor − 30 min, inclusive)`, replies of every root in the window whose `LatestReply` is newer, save `cursor = max ts seen` after the channel's writes. **Daily deep sweep** inside it when `k.State` `sweep/last` is over 24 h old: `History(oldest = now − 7 days)` plus all replies for every threaded root, re-putting each message (unchanged hashes write nothing; edits within 7 days and late thread replies are repaired here); checkpoint `cp/sweep/<ch>`; stamp `sweep/last` only when every channel completed. A sweep never deletes.
- **Prune** (weekly; spaces only): complete conversation listing (empty while spaces exist → outage, error). A space whose conversation is absent → `ConversationInfo`: `channel_not_found` → `Spaces().Delete`. `IsArchived` with `ArchivedChannels == "remove"` → delete. Bot not a member → delete only when `k.State` `prune/absent/<ch>` shows the same at the previous prune (two consecutive weekly prunes). An error reading any one conversation skips it (obligation 9).

- [ ] **Step 1: Write failing tests** (`FakeAPI`, `bridgetest.Env`, fake clock):
  - `TestFullCrawlWritesMessagesAndThreads` (replies carry `thread` and `replyTo`; join messages skipped).
  - `TestFullCrawlResumesFromCheckpoint` (cut by `SliceDone`: `More`, resumed result equals an uninterrupted run).
  - `TestCrawlCreatesSpaceClosedAndNeverSetsAudience` (recorded kit calls: `Create` precedes the first `PutMessage` per channel; no `SetAudience`; a reader probe reads nothing until the access sync runs).
  - `TestIncrementalOverlapCatchesLateWrite`; `TestIncrementalBackfillsNewChannel`; `TestIncrementalMissesOldThreadReplyUntilSweep`; `TestDeepSweepOncePerDay`; `TestDeepSweepNeverDeletes`; `TestArchivedChannelSkippedIncrementally`.
  - `TestFileUnderCapIsBlob`; `TestFileOverCapRecordsFailure` (document without `file`, failure reason `too-large`, not retried while the size is unchanged).
  - `TestToMarkdown` (table of mrkdwn cases); `TestMentionWithoutUserRowUsesID`.
  - `TestEmptyHistoryIsOutageInFullCrawl` (`EmptyHistory(C1)` after messages were crawled: sweep deletes nothing in C1, an `Unreachable` row exists); `TestDeletedMessageSweptByFullCrawl`.
  - `TestPruneDeletesDeletedChannel`; `TestPruneKeepsArchivedByDefault`; `TestPruneRemovesArchivedWhenSet`; `TestPruneBotAbsentTwiceDeletes` (one prune: kept; second: deleted); `TestPruneSkipsUnreadableConversation`; `TestPruneEmptyListingIsOutage`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `slack: crawl messages, threads and files; prune spaces`.

### Task 10: Events API: signature verification and `HandleEvent`

**Files:** Create `internal/bridge/connectors/slack/signature.go`, `events.go`, `events_test.go`, fixtures `testdata/event_{message,message_changed,message_deleted,member_joined,member_left,channel_deleted,url_verification,app_rate_limited,im_message}.json`.

**Interfaces:**
- Consumes: phase 3 `EventReceiver`, `Event`, `EventReceipt`, `Challenge`, `StoredEvent`, `ErrBadSignature`, `Host.ReceiveEvents`, the events endpoint `POST /bridge/events/{source}/{connectionID}`, the `bridge_event` job (access lane); `k.RequestCrawl(scopeKey string) error` (phase 3's call for asking the content lane to run soon; the name is this plan's assumption); Tasks 7-8.
- Produces:

```go
func (c *Connector) VerifyEvent(r *http.Request, body, secret []byte) (bridge.EventReceipt, error)
func (c *Connector) HandleEvent(ctx context.Context, k *bridge.Kit, e bridge.StoredEvent) error // access lane
func verifySignature(h http.Header, body, secret []byte, now time.Time) error // v0=hex(HMAC-SHA256("v0:"+ts+":"+body)); constant-time compare; |now−ts| ≤ 5 min
```

Behaviour:
- `VerifyEvent` (HTTP handler, no kit): bad or missing `X-Slack-Signature` / `X-Slack-Request-Timestamp`, a timestamp over 5 minutes from now, or a wrong signature → `ErrBadSignature`, nothing stored. A signed `url_verification` body → `EventReceipt{Challenge: &Challenge{Status: 200, ContentType: "text/plain", Body: challenge}}`. `app_rate_limited` → no events. `event_callback` → one `Event`: `DedupeKey` = `event_id`, `Kind` = `event.type` plus `/subtype`, `Scope` = the channel id, `Payload` = the body. An event whose `channel_type` is `im` or `app_home` yields no event. A `team_id` is kept in the payload; the handler drops one that differs from the connection's team.
- `HandleEvent` (access lane, idempotent, at-least-once, out of order):

| Event | Action |
| --- | --- |
| `member_joined_channel`, `member_left_channel`, `channel_archive`, `channel_unarchive`, `group_archive`, `group_unarchive`, `channel_rename`, `channel_converted_to_private`/`_public` if Slack sends them | `applyScope(channel)`: re-read the conversation and its members and set the audience (removals first); the event is a trigger, never a delta, so reordered events converge. |
| `channel_deleted`, `group_deleted`, `group_left`, `channel_left` | set the audience to nobody now (`MemberAudience{}`); the space is deleted only by `Prune`. |
| `channel_created` | `k.RequestCrawl(channel)`: the content lane creates the closed space and queues the access sync. |
| `message` (new, `file_share`, `thread_broadcast`), `message/message_changed`, `message/message_deleted`, `file_deleted`, `file_shared` | `k.RequestCrawl(channel)` only: the access lane writes no record. Edits and new messages are read by the next incremental crawl; a delete at the source is applied by the next full crawl's sweep. |

  `scopeKey` is advisory: Slack's `CrawlChanges` reads every channel from its cursor and does not narrow by it.
- Slack redelivers an unanswered event (header `X-Slack-Retry-Num`); the host answers 200 only after the event is stored, so a retry is a duplicate `event_id` and is dropped by the inbox.

- [ ] **Step 1: Write failing tests** (`FakeAPI.Take()` bodies signed by a helper; `bridgetest.Env`):
  - `TestVerifyEventRejectsBadSignatureAndReplay` (wrong secret, missing headers, a timestamp 6 minutes old: `ErrBadSignature`).
  - `TestUrlVerificationRequiresValidSignature` (signed: challenge echoed as `text/plain`; unsigned: `ErrBadSignature`; nothing stored either way).
  - `TestVerifyEventDedupeKeyIsEventID`; `TestVerifyEventDropsIMAndAppRateLimited`; `TestWrongTeamEventIgnored`.
  - `TestMemberLeftRemovesReaderAtOnce` (the departed member cannot read after the `bridge_event` job; no new `access_synced_at`); `TestMemberJoinedGrantsAfterRead` (the grant comes from the re-read members, not from the event's user field); `TestReorderedMembershipEventsConverge`.
  - `TestPrivacyEventNarrowsFirst` (public→private through an event: same probe as Task 8).
  - `TestChannelDeletedRevokesAtOnce`; `TestBotLeftRevokesAtOnce`.
  - `TestMessageEventRequestsCrawlOnly` (recorded calls: `RequestCrawl("C1")`, no record write, no audience change); `TestChannelCreatedRequestsCrawl`.
  - `TestSlackEventsEndpointEndToEnd` (`pearserver` test: a signed `event_callback` POSTed to `/bridge/events/slack/<id>` returns 200 and stores one row; the same body again stores none; a bad signature 401; a `url_verification` returns its challenge; a 2 MiB body 413; no body or secret in the logs).
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `slack: events API verification and event handling`.

### Task 11: Conformance, registration and the flag

**Files:** Create `internal/bridge/connectors/slack/harness_test.go`, `conformance_test.go`; modify `cmd/pear/flags.go`, `components.go`; test `cmd/pear/pear_test.go` (SQLite path).

**Interfaces:**
- Consumes: phase 1 `bridgetest.Harness`, `RunConformance`; phase 3 `PushHarness`; `FakeAPI`; a `Registry`.
- Produces: `type harness struct{ api *FakeAPI; ... }` implementing `Harness` and `PushHarness`; `func TestSlackConforms(t *testing.T)`; flag `bridge_connector` (`cli.StringSliceFlag`, env source as the other flags, default empty; `slack` registers the connector, an unknown value fails startup).

Harness mapping:
- `Connector()` → `New(Options{NewAPI: returns h.api})(conn)`; `SpaceFor(scope)` → the channel id; `ItemFor(item)` → the message key external id.
- `AddScope(id, orgWide, emails...)` → public channel when `orgWide`, private otherwise, bot a member; a Slack user is created on first mention of an email (`U_<local part>`, full, confirmed email). The workspace is seeded with `ana@` and `bo@` only, so `cy@` has no Slack account.
- `SetScopeMembers` → `SetMembers`; `AddAccount` → a user; `BreakScopePermissions(id, true)` → `Fail("conversations.members", id, "internal_error")`; `BreakScopeListing(id, true)` → `Fail("conversations.history", id, "internal_error")`; `RemoveScope` → `DeleteChannel`; `AddItem` → `Post`; `BreakItem` → `Fail("files.info", …)`; `MoveItem` → delete in the old channel and post in the new (Slack has no move; the harness documents it); `CutRunsShort(true)` → the fake fails every second read.
- `DeliverEvents(on)`, `PendingEvents()`, `Deliver()` → the fake's recorded bodies, signed and delivered through `Host.ReceiveEvents` and the real inbox and job.
- Registration (`components.go`): `if slices.Contains(cfg.bridgeConnectors, "slack") { registry.Register(slack.Source, slack.New(slack.Options{})) }` before `host.RegisterWorkers()`, using pear's outbound client (`allow_private_networks` respected).

- [ ] **Step 1:** Write the harness; run `go test ./internal/bridge/connectors/slack/ -run TestSlackConforms -count=1` with `HABITAT_TEST_PGURL`. Expected: every phase 1-3 subtest PASSES, including the push scenarios. A subtest that cannot apply to Slack is skipped only through the harness's documented no-op, never by editing the suite.
- [ ] **Step 2:** If a subtest fails, fix the connector (not the suite) and rerun.
- [ ] **Step 3: Write failing tests** (`cmd/pear`): `TestBridgeConnectorFlagRegistersSlack`; `TestNoBridgeConnectorByDefault` (`createConnection` for `slack` answers `ErrUnknownSource`); `TestUnknownBridgeConnectorFailsStartup`. Run `go test ./cmd/pear/ -run BridgeConnector`. Expected: FAIL.
- [ ] **Step 4:** Implement flag and registration; run `go test ./internal/... ./cmd/pear/` (Docker-only tests excluded). Expected: PASS.
- [ ] **Step 5:** Commit `slack: passes the bridge conformance suite, registered behind a flag`.

---

## Verified only against fixtures

Everything about Slack's wire format and behaviour in this plan is verified against hand-written fixtures and the fake, never against Slack: response shapes, paging, error codes, rate-limit signalling, the scope header, the Events API request signature and timestamp rule, the `url_verification` handshake, event payloads (`message_changed` carrying the full new message, `message_deleted` carrying only the ts), and which events fire for which channels. The fake and the fixtures agree with each other (Task 5 contract test); neither is proven to agree with Slack. Before enabling the flag for a real customer, verify against a real workspace:

1. Internal (non-Marketplace) apps keep Tier 3 limits and 999-message pages on `conversations.history` and `.replies`.
2. Guests cannot browse public channels *(unverified in the assessments)*.
3. `users.list` carries `is_email_confirmed` for every user, and a workspace's email-visibility setting hides emails from a bot with `users:read.email` *(unverified)*. If the field is absent, nobody resolves.
4. `X-OAuth-Scopes` is returned by `auth.test` for bot tokens.
5. Slack accepts a Request URL only after a signed `url_verification` to a URL that already holds the secret (the install order depends on it); the retry schedule (`X-Slack-Retry-Num`) and when Slack disables a failing subscription.
6. `member_joined_channel` / `member_left_channel` fire only for channels the bot is in; whether any event announces a public↔private conversion (`channel_converted_to_*` is handled if sent; the access sync does not rely on it).
7. Free-plan workspaces expose only 90 days of history; `HistoryDays` and the full-crawl checkpoint must cope with older roots whose replies are hidden.
8. `conversations.members` on Slack Connect channels returns external ids that never resolve; Grid `shared_team_ids` semantics for partly shared channels.
9. `files.info` and `url_private_download` with a bot token on files shared in by another workspace.
10. That a bot not in a public channel can still read `conversations.members` for it (the connector treats `IsMember` false as nobody regardless).

## Open questions / assumptions

1. **Deletes and edits lag.** The access lane writes no record, so a message deleted at the source leaves Habitat at the next full crawl (7 days) and an edit by the next incremental crawl or daily sweep (7 days back). The first plan applied them from events at once.
2. **Space type is fixed at creation** (finding 37); a converted channel keeps its type and changes only its audience.
3. **Unconfirmed-email users are listed but cannot be matched** in this release; account links (phase 7) are the way out for guests and hidden emails.
4. **`close_after_hours` enforcement** is phase 1's watchdog; this plan stores the setting and reports the state.
5. **Prune deletes a space the bot left only after two weekly prunes**, up to 14 days of an empty audience.
