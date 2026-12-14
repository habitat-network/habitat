# Bridges phase 3: push, source helpers, request budgets and policy-kind changes — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking. Use the repo's `go-tdd` skill for every Go task.

**Goal:** Everything the first real connectors (Slack, GitHub) need beyond phase 1 and 2: helpers for calling a source's HTTP API safely, a per-connection request budget, push (webhooks, streams, subscriptions) through one durable inbox, targeted runs for event hints, moving a bridged space between `org.atgrp.policy` and other policy kinds, a coverage report, and connector settings declared as JSON Schema.

**Architecture:** `internal/bridge/source` is a small optional package of pure helpers (classifier, backoff, requester, paginator, window cursor) that depends only on interfaces, so it is tested without a kit. `k.Limiter` lives in `internal/bridge` and is shared by every job of a connection in one process through a registry on `Host`. Push has three entrances — `POST /bridge/events/{source}/{connectionID}`, a held-open `Streamer`, and the subscriptions a `Subscriber` creates — that all end in the `bridge_events` table; one `bridge_event` job per connection drains it through `EventReceiver.HandleEvent` under the phase 1 lock and fence. Event hints call `k.Request`, which enqueues a `bridge_targeted` job that runs an optional scoped pass.

**Tech Stack:** Go, GORM (Postgres and SQLite), River via `internal/jobs`, gorilla/mux (`internal/pearserver`), `golang.org/x/time/rate`, `github.com/google/jsonschema-go` (already in `go.sum`, promote to a direct dependency), testify.

**Spec:** `docs/superpowers/specs/2026-12-07-external-bridges-design.md`: "Push and poll" (the unheaded section after "Full and incremental"), "Connector helpers, after Airbyte", "Jobs", "What the host still enforces", "What each connector must do", "The kit" (`Lifecycle.SetPolicy` paragraph), "Findings from the connector assessments" (coverage, install steps). `docs/superpowers/specs/2026-12-11-bridge-connector-assessments.md`: "How Airbyte does it" items 1–4, 6, 9–11; Slack and GitHub "Push". Builds on phase 1 (`docs/superpowers/plans/2026-12-08-bridges-phase-1-host-and-kit.md`, with its ledger rulings) and phase 2 (`.superpowers/sdd/drafts/2026-12-14-bridges-phase-2-identity.md`).

## Global Constraints

- **Polling is what correctness rests on.** Nothing in this phase stamps `access_synced_at` except a completed, untargeted `SyncAccess`. Events, targeted runs and streams never do.
- **Connector obligations apply to events unchanged** (spec "What each connector must do"): removals before additions, policy before content, unknown means nobody, partial never widens. An event handler that cannot be sure asks for a targeted run instead of guessing.
- **Every event goes through the inbox.** No connector code runs on the HTTP request path except `VerifyEvent`, which has no kit and no database access.
- **The event endpoint is unauthenticated except by the connector's signature check.** It answers 401 on a bad signature, 404 for an unknown or removed connection or a source that does not match, 413 over 1 MiB, and never says which.
- **Kit writes stay fenced** (host rule 5). `bridge_event` and `bridge_targeted` take the phase 1 per-connection lock and fence. `bridge_stream` does not take the lock, so its kit is **read-only**: every kit write returns `ErrReadOnlyKit`.
- **Kind changes revoke first** (spec "The kit"): moving a space between policy kinds removes everything the old kind granted before the new policy applies, in one fenced transaction. Grants stay read-only (host rule 3) and only for `Member`s (host rule 2).
- **Secrets never go in records or logs.** Webhook secrets and settings marked `writeOnly` in a connector's schema are stored only in `bridge_connections.credentials_enc` / `webhook_secret_enc` (`encrypt.EncryptCBOR`).
- **The limiter is per connection, per process.** Token budgets are in memory; pauses from `Retry-After` and exhausted-quota headers are also written to `bridge_state` so other processes honour them. No cross-process token accounting.
- Defaults: event body limit 1 MiB; inbox drain batch 100 events or 5 minutes per job run; an event that fails 5 times is recorded in `bridge_failures` (`externalID = "event:" + dedupeKey`) and skipped; handled events are deleted after 7 days by the watchdog; stream slice 30 minutes; stream restart backoff 1 s doubling to 5 min; subscription renewal at `expires − min(24 h, lifetime / 4)`; push-healthy cadences 60 min access, 60 min crawl.
- Both dialects. Tests that run River jobs need `HABITAT_TEST_PGURL` (only `keyvaltest` switches to Postgres; `testutil.NewDB` is SQLite only). Pure `source` tests need no database.
- Commands (no `moon`; `.superpowers/sdd/ENV.md`): tests `go test -count=1 <pkgs>` with `HABITAT_TEST_PGURL` exported; migrations with `go run ./schema` + `atlas migrate diff` from `cmd/pear` and the migration-check loop; `golangci-lint fmt <changed dirs>` and `golangci-lint run <changed packages>` before each commit; never fmt from the repo root.
- Commit messages: `bridge: ...`, `source: ...`, `spaces: ...`, `pearserver: ...`.

## Review Focus

1. **A revoking event followed by a stale poll.** The event removes bo; an access sync that started before the event and read the source before the change finishes after it. The sync must not re-grant bo: the per-connection lock serialises them, and the sync reads the source after taking the lock. Pinned in Task 10 (`EventRevokesBeforePoll`) and by the lock rule in Task 7.
2. **Replayed, reordered and duplicate events.** Same dedupe key twice → one row. "bo removed" delivered after "bo added" for a change that happened in the other order → the end state matches the source, because permission events re-read the scope. Pinned in Task 7 and Task 10.
3. **Kind change under a reader.** A space moves from a memberspace (ana, bo) to `org.atgrp.policy` granting the connection role held only by ana. At no committed point does bo read, and memberspace's FGA reader tuples are gone. Pinned in Task 5.
4. **A connection removed while its stream runs.** The stream stops within a minute, stores nothing after the connection is gone, and teardown unsubscribes once. Pinned in Task 8 and Task 9.
5. **Rate limit across jobs.** A 429 with `Retry-After: 30` seen by the access job pauses the crawl job of the same connection in the same process, and a job in another process after it reads `bridge_state`. Pinned in Task 3.

---

## File structure

| File | Responsibility |
| --- | --- |
| `internal/bridge/source/classify.go` | `Classifier`, `Rule`, `Outcome` |
| `internal/bridge/source/backoff.go` | `Backoff` chain |
| `internal/bridge/source/requester.go` | `Requester`: budget, classify, back off, retry; `DoJSON` |
| `internal/bridge/source/pages.go` | Paginator, page tokens |
| `internal/bridge/source/window.go` | Window cursor |
| `internal/bridge/limiter.go` | `Limiter`, `LimitPolicy`, per-connection registry |
| `internal/bridge/settings.go` | JSON Schema validation, secret split |
| `internal/bridge/coverage.go` | `bridge_coverage`, `k.Unreachable` |
| `internal/spaces/policy.go`, `internal/spacepolicy/lifecycle.go`, `internal/atgrp/spaces.go` (modify) | Trusted kind-change primitives for bridge space types |
| `internal/bridge/kit_spaces.go` (modify) | Kind change across atgrp |
| `internal/bridge/events.go` | `bridge_events` model, `Event`, `EventReceipt`, `EventReceiver`, inbox store |
| `internal/bridge/event_jobs.go` | `bridge_event` worker |
| `internal/bridge/targeted.go` | `Pass`, `k.Request`, `TargetedAccessSyncer`, `TargetedCrawler`, `bridge_targeted` worker |
| `internal/bridge/stream.go` | `Streamer`, `bridge_stream` worker, read-only kit |
| `internal/bridge/subscribe.go` | `Subscriber`, `bridge_subscribe` worker, push health |
| `internal/pearserver/bridge_events.go` (create), `routes.go` (modify) | The events endpoint |
| `internal/bridge/bridgetest/*` (modify) | Push harness, fake connector push, two conformance subtests |
| `cmd/pear/components.go` (modify) | Wiring |

---

### Task 1: Response classifier, backoff chain and requester

**Files:** Create `internal/bridge/source/classify.go`, `backoff.go`, `requester.go`, tests alongside, `doc.go`.

**Interfaces:**
- Consumes: nothing from `bridge` (the package must not import it). Error mapping to `bridge.SnoozeError` / `bridge.ConfigError` happens through the `ErrorMapper` the caller passes, so `source` stays independent.
- Produces:

```go
type Outcome int
const (Success Outcome = iota; Retry; Ignore; Fail; RateLimited; ConfigFailure)

// Rule matches a response. Every set field must match; Name is required.
type Rule struct {
    Name    string
    Status  []int                       // empty matches any
    Header  string                      // header present (and non-empty)
    Body    func(body []byte) bool      // e.g. Slack's ok:false with error "ratelimited"
    Outcome Outcome
}
type Classifier struct{ /* rules */ }
func NewClassifier(rules ...Rule) (*Classifier, error)   // empty Name, or Ignore without Body or Status → error
func DefaultRules() []Rule  // 2xx success, 429 rate-limited, 408/5xx retry, 401/403 config failure
type Decision struct { Outcome Outcome; Rule string }
func (c *Classifier) Classify(resp *http.Response, body []byte) Decision // first match wins; none → {Fail, "unmatched"}

type Backoff struct {
    ResetHeader string        // e.g. "X-RateLimit-Reset"
    ResetUnix   bool          // header is a unix time (true) or seconds from now (false)
    Floor, Ceiling time.Duration
    Base        time.Duration // exponential: Base * 2^attempt, capped at Ceiling
}
func (b Backoff) Delay(resp *http.Response, attempt int, now time.Time) time.Duration

// Budget is k.Limiter's surface (Task 3).
type Budget interface {
    Wait(ctx context.Context, method, path string) error
    Observe(method, path string, resp *http.Response)
}
type ErrorMapper interface {
    Transient(until time.Time, cause error) error // the connector returns bridge.SnoozeError
    Config(reason string, cause error) error      // bridge.ConfigError
}
type Requester struct {
    Client *http.Client; Classifier *Classifier; Backoff Backoff
    Budget Budget; Errors ErrorMapper; MaxAttempts int; Log *slog.Logger; Now func() time.Time
}
func (r *Requester) Do(ctx context.Context, build func(ctx context.Context) (*http.Request, error)) (*http.Response, []byte, Decision, error)
func DoJSON[T any](ctx context.Context, r *Requester, build func(ctx context.Context) (*http.Request, error)) (T, Decision, error)
```

Behaviour:
- `Delay` order: `Retry-After` (seconds or HTTP date) → reset header clamped to `[Floor, Ceiling]` → `Base·2^attempt` capped at `Ceiling`. Applied only to `Retry` and `RateLimited`.
- `Do`: `Budget.Wait` before each attempt; read the body (cap 32 MiB, over → `Fail`); `Budget.Observe`; classify. `Success` and `Ignore` return the response (`Ignore` is logged with the rule name at info). `Fail` returns an error naming the rule and status. `ConfigFailure` → `Errors.Config(rule, err)`. `Retry`/`RateLimited`: wait `Delay` and retry while attempts remain **and** the delay is ≤ 60 s; otherwise return `Errors.Transient(now + delay)`. Context cancellation wins over waiting.
- `DoJSON`: a 2xx whose body does not decode as `T` is treated as `Retry` (spec: "A body that does not parse is retried, never read as an empty page"); after `MaxAttempts` it is a `Fail`, never a zero `T`.

- [ ] **Step 1: Write failing tests** (pure, `httptest`):
  - `TestClassifierFirstMatchWins`; `TestClassifierUnmatchedFails`; `TestClassifierBodyPredicate` (200 with `{"ok":false,"error":"ratelimited"}` → `RateLimited` under a Slack-style rule placed before `DefaultRules()`); `TestNewClassifierRejectsUnnamedAndBlanketIgnore`.
  - `TestBackoffRetryAfterSeconds`; `TestBackoffRetryAfterDate`; `TestBackoffResetHeaderClamped` (reset 2 h away, Ceiling 15 min → 15 min; reset in the past → Floor); `TestBackoffExponential`.
  - `TestRequesterRetriesThenSucceeds`; `TestRequesterLongRetryAfterSnoozes` (Retry-After 300 → `Transient` called with now+300 s, no sleep); `TestRequester401IsConfig`; `TestRequesterIgnoreIsLogged`; `TestDoJSONRetriesUnparseableBody` (first body truncated, second valid → value); `TestDoJSONNeverReturnsEmptyOnGarbage` (always truncated → error).
- [ ] **Step 2:** `go test ./internal/bridge/source/`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `source: response classifier, backoff chain and requester`.

### Task 2: Paginator and window cursor

**Files:** Create `internal/bridge/source/pages.go`, `window.go`, tests alongside.

**Interfaces:**
- Produces:

```go
type Page[T any] struct { Items []T; Next string } // Next == "" ends paging
func Pages[T any](ctx context.Context, first string, fetch func(ctx context.Context, token string) (Page[T], error)) iter.Seq2[T, error]
func EncodeToken(v any) (string, error)       // base64url(JSON); all paging state lives in the token
func DecodeToken(token string, out any) error

type Window struct {
    Start, End time.Time      // End zero → now
    Step, Lookback time.Duration
}
type Slice struct{ From, To time.Time }
func (w Window) Slices(cursor time.Time, now time.Time) iter.Seq[Slice] // from max(Start, cursor-Lookback), oldest first, To exclusive
// Checkpointer is KitState's checkpoint surface (phase 1 Task 9).
type Checkpointer interface {
    Checkpoint(ctx context.Context, pass, scope string, out any) (bool, error)
    SetCheckpoint(ctx context.Context, pass, scope string, value any) error
}
func RunWindow(ctx context.Context, cp Checkpointer, pass, scope string, w Window, now time.Time,
    fn func(ctx context.Context, s Slice) error) error // saves s.To after each slice fn completed
// Newest-first feeds (GitHub pulls): stop once an item is older than cursor − lookback.
func StopAt(cursor time.Time, lookback time.Duration) func(updated time.Time) bool
```

Behaviour:
- `Pages` stops on the first error, yielding it once. A token repeated by the source (same `Next` twice in a row) is an error, not a loop.
- `RunWindow` reads the checkpoint, iterates `Slices`, calls `fn`, and saves the checkpoint only after `fn` returns nil; an error leaves the checkpoint at the last completed slice. It never moves the checkpoint backwards.

- [ ] **Step 1: Write failing tests:** `TestPagesFollowsTokens`; `TestPagesStopsOnError`; `TestPagesDetectsRepeatedToken`; `TestTokenRoundTrip`; `TestWindowSlicesOldestFirstWithLookback` (cursor 10:00, lookback 30 min, step 1 h, now 12:10 → 09:30–10:30, 10:30–11:30, 11:30–12:10); `TestWindowEmptyWhenCursorIsNow`; `TestRunWindowCheckpointsEachSlice` (fn fails on slice 2 → checkpoint = end of slice 1; rerun resumes at slice 2 minus lookback); `TestRunWindowNeverMovesBack`; `TestStopAt`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `source: paginator and window cursor`.

### Task 3: `k.Limiter`

**Files:** Create `internal/bridge/limiter.go`, `limiter_test.go`; modify `internal/bridge/kit.go` (`Kit.Limiter()`), `internal/bridge/connector.go`, `internal/bridge/host.go`.

**Interfaces:**
- Consumes: `KitState` rows (phase 1) for persisted pauses; `golang.org/x/time/rate`.
- Produces:

```go
type LimitPolicy struct {
    Name    string            // "slack-tier3", "github-rest", "github-graphql"
    Method  string            // "" any
    PathPrefix string         // longest matching prefix wins; "" is the default policy
    Rate    rate.Limit; Burst int
    RemainingHeader, ResetHeader string // optional, e.g. "X-RateLimit-Remaining", "X-RateLimit-Reset"
    ResetUnix bool
}
// Optional connector interface.
type RateLimited interface { LimitPolicies(conn Connection) []LimitPolicy }

type Limiter struct{ /* per policy: *rate.Limiter, pausedUntil */ }
func (l *Limiter) Wait(ctx context.Context, method, path string) error   // implements source.Budget
func (l *Limiter) Observe(method, path string, resp *http.Response)
func (l *Limiter) Pause(policy string, until time.Time)
func (k *Kit) Limiter() *Limiter

type limiterRegistry struct{ /* ConnectionID → *Limiter, idle eviction after 1 h */ }
```

Behaviour:
- One `Limiter` per connection per process, held by `Host` and handed to every kit for that connection (access, content, backfill, event, targeted and stream jobs), so all of a connection's jobs in a process draw from one budget.
- `Wait` picks the policy by method and longest path prefix, waits for any pause, then for a token. A connector with no `RateLimited` gets one unlimited default policy (pauses still apply).
- `Observe`: `Retry-After` → `Pause(policy, now + d)`; `Remaining == 0` with a reset header → pause until reset; a remaining count with reset time → `SetLimit` to `remaining / time-to-reset` (never above the declared rate). On first 429 with no headers, halve the rate; restore one step after 5 clean responses (Airbyte's Slack behaviour, assessments item 4).
- **Across processes:** each pause is also written (upsert, no fence: it is host bookkeeping) to `bridge_state` key `limiter/pause/<policy>`; `Wait` re-reads pauses for its connection at most every 30 s. Token budgets are not shared. This is enough because the phase 1 per-connection lock lets only one locked job per connection run at a time anywhere; the only concurrent callers are that job and the connection's stream (Task 8).

- [ ] **Step 1: Write failing tests:** `TestLimiterPolicyByLongestPrefix`; `TestLimiterSharedAcrossKits` (two kits of one connection from one `Host`; a pause set through one delays `Wait` on the other; another connection is not delayed); `TestLimiterRetryAfterPauses`; `TestLimiterRemainingZeroPausesUntilReset`; `TestLimiterSlowsOn429AndRecovers`; `TestLimiterPauseVisibleToOtherProcess` (two `Host`s on one database; a pause in one is honoured by the other within the re-read interval, with a fake clock); `TestLimiterWaitHonoursContext`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `bridge: a request budget per connection`.

### Task 4: Settings as JSON Schema, and the coverage report

**Files:** Create `internal/bridge/settings.go`, `settings_test.go`, `internal/bridge/coverage.go`, `coverage_test.go`; modify `internal/bridge/connector.go` (`Connector` gains `SettingsSchema`), `internal/bridge/host.go` (`CreateConnection`), `internal/bridge/models.go`, `internal/bridge/bridgetest/connector.go` and every test stub connector; migration.

**Interfaces:**
- Produces:

```go
// Connector gains:
//     SettingsSchema() json.RawMessage
// a JSON Schema (draft 2020-12) object for the connection's settings. A
// property with "writeOnly": true is a secret.
var ErrInvalidSettings error // wraps the validator's messages

func ValidateSettings(schema json.RawMessage, config, secrets json.RawMessage) error

type Unreachable struct { Kind, Name, Reason string; FirstSeen, LastSeen time.Time }
type CoverageRow struct { Connection ConnectionID; Kind, Name, Reason string; FirstSeen, LastSeen time.Time; RunID string }
    // bridge_coverage; unique (connection, kind, name)
func (k *Kit) Unreachable(kind, name, reason string) // buffered; written with the run's completion
func (h *Host) Coverage(ctx context.Context, id ConnectionID) ([]Unreachable, error)
```

Behaviour:
- `CreateConnection` (phase 1 signature, `creds any, config any, opts`) marshals both, then `ValidateSettings`: compile the connector's schema once per source (cached); the object validated is `config ∪ secrets`; a `writeOnly` property present in `config`, or a non-`writeOnly` property present in `secrets`, is `ErrInvalidSettings` (a secret must never be stored in plain config). Invalid → no row written.
- The fake connector's schema has one optional non-secret `orgWideRoles` string array and one secret `token`.
- `k.Unreachable` validates `kind` against `^[a-z-]{1,32}$`, clamps `name` to 256 and `reason` to 1024 bytes, and keeps entries in memory. When a run of `SyncAccess` or `CrawlAll` **completes** and `!k.Partial()`, the worker upserts its entries with `LastSeen = now`, `RunID = job id`, then deletes the connection's rows not in this run (what became reachable). A partial or failed run only upserts (never clears). Other passes only upsert.
- Teardown deletes the rows (`DeleteConnectionRows` gains the table).

- [ ] **Step 1: Write failing tests:** `TestCreateConnectionValidatesSettings` (missing required field → `ErrInvalidSettings`, no row); `TestCreateConnectionRejectsSecretInConfig`; `TestCreateConnectionRejectsPlainFieldInSecrets`; `TestValidSettingsStored`; `TestUnreachableRecordedOnCompletedRun`; `TestUnreachableClearedWhenReachable` (second completed access sync without the entry → row gone); `TestPartialRunKeepsCoverage`; `TestUnreachableRejectsBadKind`; `TestTeardownRemovesCoverage`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement; promote `github.com/google/jsonschema-go` in `go.mod` (`go mod tidy`); migration `bridge_coverage`.
- [ ] **Step 4:** Run `go test ./internal/bridge/...`; migration check. Expected: PASS (phase 1 and 2 conformance included).
- [ ] **Step 5:** Commit `bridge: connector settings schema and coverage report`.

### Task 5: Moving a bridged space between `org.atgrp.policy` and other kinds

**Files:** Modify `internal/spaces/policy.go` (+ test), `internal/spacepolicy/lifecycle.go` (+ test), `internal/atgrp/spaces.go` (+ test), `internal/bridge/kit_spaces.go` (+ test). Remove `ErrPolicyKindChange`.

**Interfaces:**
- Consumes: phase 1 `Lifecycle.WithTx`, `KitMembers.RemoveDIDs`, `bridge_grants`; phase 2 `bridge_space_roles` maintenance.
- Produces:

```go
// package spaces — trusted, bridge space types only; anything else ErrUnsupportedPolicy.
func ReplaceBridgeSpacePolicy(ctx context.Context, store *Store, uri habitat_syntax.SpaceURI, policy Policy) error
// package spacepolicy
func (l *Lifecycle) ReplaceBridgeKind(ctx context.Context, uri habitat_syntax.SpaceURI, policy spaces.Policy) error
// package atgrp — trusted, inside WithGroupTx
func (s *Store) MoveBridgeSpaceToGroupPolicy(ctx context.Context, uri habitat_syntax.SpaceURI,
    policy spaces.Policy, discard func(tx *gorm.DB) error) error
```

Behaviour (spec "The kit": "revoking everything the old kind granted (member list, published member records, FGA reader tuples) before applying the new policy"; host rules 2, 3, 5):
- `ReplaceBridgeSpacePolicy`: refuses a non-bridge type. For an atgrp target it forces `Unlisted: true` and publishes the `com.atproto.space.policy/self` record as `setGroupSpacePolicy` does; for a non-atgrp target it saves the policy, leaving publishing to the policy's `Apply` hook.
- `Lifecycle.ReplaceBridgeKind` (atgrp → non-atgrp): in one transaction, `ReplaceBridgeSpacePolicy`, then the new kind's `Apply` (which unpublishes the old policy record when the new one does not publish).
- `atgrp.Store.MoveBridgeSpaceToGroupPolicy` (non-atgrp → atgrp): in `WithGroupTx`, validate the policy as `CreateSpace` would (roles exist, at most 100 grants, no write grant), run `discard(tx)` (the old kind's `Discard` hook), then `ReplaceBridgeSpacePolicy`. No index entry is written (unlisted); writer reconciliation is skipped because bridged spaces have no member writers.
- `KitSpaces.SetPolicy`, kind change involving atgrp, in the kit's fenced transaction:
  1. Revoke: old memberspace → `Members(space).RemoveDIDs(all listed)` so the manager deletes the FGA reader tuples, delete the space's `bridge_grants`; old atgrp → delete `bridge_space_roles` rows (role assignments are connection-wide and stay); old relationspace → `ErrUnsupportedKindChange` until phase 6; old managedspace or personalspace → nothing to revoke.
  2. Apply through the primitive above for the direction.
  3. Update `bridge_spaces.policy_kind`, `bridge_space_roles`, `public_read`.
  The new policy's grants must already be narrow-first: the kit does not add members to the new kind in this call; the connector grants afterwards (`Members.Put`, `Roles.Assign`).
- A rejected new policy (validation error) leaves the old policy and its grants intact (whole transaction rolls back).

- [ ] **Step 1: Write failing tests.**
  - `spaces`: `TestReplaceBridgeSpacePolicyRefusesOtherTypes`; `TestReplaceBridgeSpacePolicyToAtgrpPublishes`.
  - `bridge`: `TestKindChangeMemberspaceToAtgrp` (ana, bo listed; move to atgrp granting the connection role assigned to ana: bo cannot read, ana reads, no FGA reader tuple remains for bo or ana, no `bridge_grants` row for the space); `TestKindChangeAtgrpToMemberspace` (org-wide space → memberspace with nobody: no member reads, `bridge_space_roles` empty, policy record matches memberspace's publish flags); `TestKindChangeNeverWidensMidway` (a recording `spaces.Notifier` and a reader probe inside the transaction hook: bo never reads at any committed revision); `TestKindChangeInvalidPolicyRollsBack` (atgrp policy with 101 grants → error; old members still read); `TestKindChangeFenced` (closed fence → `ErrFenced`, nothing changed); `TestKindChangeFromRelationspaceUnsupported`.
- [ ] **Step 2:** `go test ./internal/spaces/ ./internal/spacepolicy/ ./internal/atgrp/ ./internal/bridge/...`. Expected: FAIL.
- [ ] **Step 3:** Implement; delete `ErrPolicyKindChange` and its phase 1 test, replacing it with the tests above.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `bridge: move a bridged space between group and other policies`.

### Task 6: The event inbox, the endpoint and `bridge_event`

**Files:** Create `internal/bridge/events.go`, `events_test.go`, `internal/bridge/event_jobs.go`, `event_jobs_test.go`, `internal/pearserver/bridge_events.go`, `bridge_events_test.go`; modify `internal/bridge/models.go` (`Connection` gains `WebhookSecretEnc []byte`, `LastEventAt *time.Time`), `internal/bridge/host.go`, `internal/bridge/jobs.go` (watchdog cleanup), `internal/pearserver/routes.go`; migration.

**Interfaces:**
- Produces:

```go
type Event struct {
    DedupeKey string            // the source's event id; required, ≤256
    Kind      string            // connector-defined, ≤64
    Scope     string            // optional scope key the event concerns, ≤1024
    Payload   json.RawMessage   // the event body as the connector wants it later; ≤1 MiB
    OccurredAt time.Time        // zero if unknown
}
type Challenge struct { Status int; ContentType string; Body []byte }
type EventReceipt struct { Challenge *Challenge; Events []Event }
var ErrBadSignature error
type EventReceiver interface {
    VerifyEvent(r *http.Request, body []byte, secret []byte) (EventReceipt, error)
    HandleEvent(ctx context.Context, k *Kit, e StoredEvent) error
}
type StoredEvent struct { Event; ID int64; ReceivedAt time.Time; Attempts int }
type EventRow struct { // bridge_events; unique (connection, dedupe_key); index (connection, handled_at, id)
    ID int64; Connection ConnectionID; DedupeKey, Kind, Scope string; Payload []byte
    OccurredAt *time.Time; ReceivedAt time.Time; HandledAt *time.Time; Attempts int; LastError string
}
func (s *Store) StoreEvents(ctx context.Context, tx *gorm.DB, conn ConnectionID, events []Event) (stored int, err error) // duplicates dropped
func (h *Host) WebhookSecret(ctx context.Context, id ConnectionID) ([]byte, error)      // generated (32 random bytes) on first call
func (h *Host) SetWebhookSecret(ctx context.Context, id ConnectionID, secret []byte) error // for sources that dictate it (Slack signing secret, Notion token)
func (h *Host) CallbackURL(c Connection) string  // https://<domain>/bridge/events/<source>/<id>
func (h *Host) ReceiveEvents(ctx context.Context, source string, id ConnectionID, r *http.Request, body []byte) (EventReceipt, error)
type EventArgs struct{ Connection ConnectionID } // kind "bridge_event", queue bridge_access, unique by connection
```

Behaviour:
- `ReceiveEvents`: load the connection (`ErrConnectionNotFound` if absent, removed, disabled, or `Source != source`); decrypt the webhook secret (none set → `ErrBadSignature`); build the connector through the `Registry`; not an `EventReceiver` → `ErrConnectionNotFound`; `VerifyEvent`; a `Challenge` is returned with **no** storage; otherwise validate each event (empty dedupe key, oversize fields → the whole delivery is rejected, `ErrBadEvent`), then in one transaction `StoreEvents`, set `LastEventAt`, and `InsertTx` `EventArgs`. Events are stored for a suspended connection (they are handled when it resumes).
- Handler `POST /bridge/events/{source}/{connectionID}` (not under `/xrpc`): `http.MaxBytesReader` 1 MiB (→ 413); `ErrConnectionNotFound` → 404; `ErrBadSignature` → 401; `ErrBadEvent` → 400; challenge → its status, content type and body; success → 200 empty body. No authentication middleware; no body or secret in logs.
- `bridge_event` worker, under the phase 1 lock and fence, deadline 5 min: loop over unhandled rows ordered by `id` in batches of 100; for each, `HandleEvent(kit, event)`; success → `HandledAt = now` (in its own short transaction after the handler's kit writes committed: at-least-once, so handlers must be idempotent); `SnoozeError` → stop and snooze the job; `ConfigError`/`CredentialsError` → phase 1 handling (suspend, cancel); other error → `Attempts++`, `LastError`; at 5 attempts → `k.Fail(Failure{ExternalID: "event:" + key})`, mark handled, continue. If rows remain at the deadline, re-insert `EventArgs` and complete. A connector that is no longer an `EventReceiver` → mark all handled.
- Watchdog (phase 1) also deletes handled rows older than 7 days. The dedupe window is therefore 7 days.

- [ ] **Step 1: Write failing tests.**
  - `bridge`: `TestStoreEventsDropsDuplicates`; `TestReceiveEventsBadSignature` (nothing stored); `TestReceiveEventsChallengeStoresNothing`; `TestReceiveEventsWrongSource` → not found; `TestReceiveEventsEnqueuesInTx` (forced failure after insert → neither row nor job); `TestEventJobDrainsInOrder` (three events, handler records ids → 1, 2, 3); `TestEventJobPoisonEventSkippedAfterFive` (failure row recorded, later events handled); `TestEventJobSnoozes`; `TestEventJobConfigErrorSuspends`; `TestEventNeverStampsAccessSynced`; `TestEventJobFencedWhenConnectionRemoved`; `TestWatchdogDeletesOldHandledEvents`.
  - `pearserver`: `TestBridgeEventsEndpoint` (fake connector with an HMAC signature: good → 200 and a row; bad → 401; unknown connection → 404; 2 MiB body → 413; `url_verification`-style challenge → echoed body).
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement; migration `bridge_events`.
- [ ] **Step 4:** Run `go test ./internal/bridge/... ./internal/pearserver/`; migration check. Expected: PASS.
- [ ] **Step 5:** Commit `bridge: an event inbox, its endpoint and job`.

### Task 7: Targeted runs (`k.Request`)

**Files:** Create `internal/bridge/targeted.go`, `targeted_test.go`; modify `internal/bridge/kit.go` (`Deps.Queue *jobs.Queue`), `internal/bridge/jobs.go`, `internal/bridge/host.go`.

**Interfaces:**
- Produces:

```go
type Pass string
const (PassAccess Pass = "access"; PassCrawl Pass = "crawl")
// Optional. Phase 1 connectors keep their signatures.
type TargetedAccessSyncer interface { SyncAccessScope(ctx context.Context, k *Kit, scope string) error }
type TargetedCrawler interface { CrawlScope(ctx context.Context, k *Kit, scope string) error }
func (k *Kit) Request(ctx context.Context, pass Pass, scope string) error
func (k *Kit) Target() (scope string, ok bool)   // set only inside a targeted run
type TargetedArgs struct { Connection ConnectionID; Pass Pass; Scope string }
    // kind "bridge_targeted"; queue bridge_access for PassAccess, bridge_content for PassCrawl; unique by all three args while available or scheduled
```

Behaviour:
- `k.Request` inserts `TargetedArgs` with `InsertTx` inside the kit's fenced transaction (so a fenced-out job requests nothing). `scope` ≤1024 bytes. An empty scope requests the whole pass: it inserts the ordinary phase 1 `bridge_access`/`bridge_crawl` job (unique, so it coalesces with a due one).
- `bridge_targeted` worker, under the per-connection lock and fence, deadline as its pass: if the connector implements the targeted interface for the pass, call it; otherwise insert the ordinary whole-pass job and complete (a superset is safe; it is just slower).
- A targeted access run **never** stamps `access_synced_at`, `LastAccessAt`, or resumes a staleness suspension; a targeted crawl does not set `LastCrawlAt`. A targeted access run must not treat scopes it did not read as missing: it is the connector's obligation, and the worker passes a kit whose `Target()` is set so shared code can tell.
- "Access first" (phase 1) applies: a targeted crawl snoozes while an access or targeted access job for the connection is available or running.

- [ ] **Step 1: Write failing tests:** `TestRequestCoalesces` (three `Request(access, "c1")` in one run → one job); `TestRequestFencedInsertsNothing`; `TestTargetedRunsScopedMethod` (connector records `SyncAccessScope("c1")`, never `SyncAccess`); `TestTargetedFallsBackToWholePass` (connector without the interface → a `bridge_access` job exists); `TestTargetedDoesNotStampAccessSynced`; `TestTargetedRunUnderLock` (targeted job waits for a running crawl's lock); `TestEmptyScopeRequestsWholePass`.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `bridge: targeted runs for one scope`.

### Task 8: `Streamer` and `bridge_stream`

**Files:** Create `internal/bridge/stream.go`, `stream_test.go`; modify `internal/bridge/kit.go` (read-only kits), `internal/bridge/jobs.go` (schedule inserts streams), `internal/bridge/host.go`.

**Interfaces:**
- Produces:

```go
type Streamer interface {
    // Returns when ctx ends or the connection is lost. emit returns only once
    // the event is stored, so the connector acknowledges to the source after it is durable.
    Stream(ctx context.Context, k *Kit, emit func(Event) error) error
}
var ErrReadOnlyKit error
type StreamArgs struct{ Connection ConnectionID } // kind "bridge_stream", queue bridge_access, unique by connection across available/running/scheduled/retryable
```

Behaviour:
- The schedule tick (phase 1) inserts `StreamArgs` for every enabled connection whose connector implements `Streamer`; uniqueness keeps one per connection across processes.
- The worker does **not** take the per-connection lock, so its kit is built with a fence that always fails: every kit write returns `ErrReadOnlyKit` (`Credentials().Get`, `Config()`, `Limiter()`, `State().Get` are allowed; `Credentials().Set` for a token refresh is also refused — streams use credentials that do not refresh, such as Slack's app-level token; see open questions).
- `emit(e)` validates as Task 6 does, then in one transaction `StoreEvents`, `LastEventAt = now`, `InsertTx(EventArgs)`. A duplicate returns nil.
- Run for a 30-minute slice on a child context; every minute re-read the connection and cancel if it is removed, disabled or no longer a `Streamer`. The worker's `Timeout()` is 35 minutes (River's default 1-minute job timeout must not apply). When the slice ends cleanly, re-insert `StreamArgs` and complete. When `Stream` returns an error, re-insert with `ScheduledAt = now + backoff` (1 s doubling to 5 min; the failure count lives in `bridge_state` key `stream/failures`, reset after a slice that ran 5 minutes) and complete. A suspended connection keeps streaming (events wait in the inbox).

- [ ] **Step 1: Write failing tests:** `TestStreamEmitStoresAndEnqueues`; `TestStreamEmitDuplicateIsNil`; `TestStreamKitIsReadOnly` (a `Records().PutDocument` from inside `Stream` → `ErrReadOnlyKit`); `TestStreamRestartsWithBackoff` (Stream fails twice → next scheduled 1 s, then 2 s; succeeds for 5 min → counter reset); `TestStreamStopsWhenConnectionRemoved` (within one re-read interval, fake clock; no event stored after removal); `TestOneStreamPerConnection` (two schedule ticks, two queue clients → one running stream); `TestStreamSliceReinserts`.
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `bridge: held-open streams into the inbox`.

### Task 9: `Subscriber`, `bridge_subscribe` and push-aware cadence

**Files:** Create `internal/bridge/subscribe.go`, `subscribe_test.go`; modify `internal/bridge/models.go` (`Connection` gains `SubscribedAt`, `SubscriptionExpiresAt *time.Time`), `internal/bridge/jobs.go` (schedule, teardown), `internal/bridge/connector.go`; migration.

**Interfaces:**
- Produces:

```go
type Subscriber interface {
    Subscribe(ctx context.Context, k *Kit, callbackURL string) (expires time.Time, err error)
    Unsubscribe(ctx context.Context, k *Kit) error
}
// Optional: how push changes cadence. Without it, push never slows polling.
type PushCadence interface {
    PushWindow() time.Duration           // an event or heartbeat within this window means push is healthy
    PushCadences() (access, crawl time.Duration) // used while healthy; spec default 60 min, 60 min
}
type SubscribeArgs struct{ Connection ConnectionID } // kind "bridge_subscribe", queue bridge_access, unique by connection
func PushHealthy(c Connection, conn Connector, now time.Time) bool
```

Behaviour:
- `Enable` (phase 1) inserts `SubscribeArgs` for a `Subscriber`. The schedule tick inserts it when `SubscriptionExpiresAt` is nil or `now ≥ expires − min(24 h, (expires − SubscribedAt)/4)`.
- The worker runs under the lock and fence; calls `Subscribe(ctx, k, h.CallbackURL(conn))`; stores `SubscribedAt`, `SubscriptionExpiresAt` in the kit's fenced transaction. An `expires` in the past or more than 30 days ahead is treated as an error (system class).
- Teardown (phase 1 `bridge_teardown`) calls `Unsubscribe` first for a `Subscriber`, best effort: an error is logged and teardown continues (the source's own expiry ends it).
- `PushHealthy`: the connector implements `PushCadence`, the connection is not suspended, any subscription is unexpired, and `LastEventAt` is within `PushWindow()`. The schedule tick uses `PushCadences()` while healthy and the connection's own `AccessEvery`/`CrawlEvery` otherwise. **Prune cadence never changes.** Staleness suspension (24 h) is unaffected: only a completed untargeted `SyncAccess` stamps `access_synced_at`.

- [ ] **Step 1: Write failing tests:** `TestEnableSubscribes`; `TestRenewalBeforeExpiry` (7-day subscription → renewed after 5.25 days, not before); `TestSubscribeStoresExpiry`; `TestSubscribeRejectsAbsurdExpiry`; `TestTeardownUnsubscribesOnce`; `TestTeardownContinuesWhenUnsubscribeFails`; `TestPushHealthySlowsPolling` (healthy → no access job at 11 min, one at 61 min); `TestPushLapsedRestoresFastCadence` (no event within window → access job at 11 min); `TestPushNeverDelaysStalenessSuspension` (events flowing, access failing for 25 h → suspended).
- [ ] **Step 2:** Run with `HABITAT_TEST_PGURL`. Expected: FAIL.
- [ ] **Step 3:** Implement; migration `bridge_subscriptions`.
- [ ] **Step 4:** Run; migration check. Expected: PASS.
- [ ] **Step 5:** Commit `bridge: push subscriptions and push-aware cadence`.

### Task 10: Push in the conformance suite, and wiring

**Files:** Modify `internal/bridge/bridgetest/source.go`, `connector.go`, `conformance.go`, `conformance_test.go`; modify `cmd/pear/components.go` (+ `cmd/pear/pear_test.go`).

**Interfaces:**
- Produces:

```go
// Optional harness surface for a connector that receives push.
type PushHarness interface {
    Harness
    // DeliverEvents makes subsequent source changes produce events, delivered
    // through the real path (endpoint for an EventReceiver, emit for a Streamer).
    DeliverEvents(on bool)
    // PendingEvents returns events produced but not yet delivered, for replay tests.
    PendingEvents() []bridge.Event
    Deliver(events ...bridge.Event)
}
```

- Fake source: every change appends an event `{DedupeKey: seq, Kind: "room.members" | "item", Scope: room}`.
- Fake connector: implements `EventReceiver` (HMAC-SHA256 over the body with the webhook secret; a body `{"challenge": x}` is answered with `x`) and `TargetedAccessSyncer`. `HandleEvent` for `room.members` re-reads that room's current members from the source and applies them with the same function as `SyncAccess` (removals first); for `item` it calls `k.Request(PassCrawl, room)`.

New `RunConformance` subtests (run only for a `PushHarness`):

| Subtest | Script | Assert |
| --- | --- | --- |
| `EventRevokesBeforePoll` | Scope with ana, bo; sync; `DeliverEvents(true)`; drop bo; drain only `bridge_event` (and any `bridge_targeted` access jobs it requests); no `bridge_access` runs. | bo cannot read; ana still reads; `access_synced_at` unchanged. |
| `ReplayedAndReorderedEventsAreHarmless` | Scope with ana; sync; capture events for: add bo, remove bo, add cy (not delivered); deliver them twice, in reverse order, then drain; then sync. | After the drain and after the sync: ana and cy read, bo does not; one inbox row per dedupe key; the second sync makes no grant change. |

Wiring in `components.go`: `Deps.Queue = jobQueue`; route `/bridge/events/{source}/{connectionID}` through `app.Bridge`; `Host` gets the public base URL `https://<domain>` for `CallbackURL`.

- [ ] **Step 1:** Write the harness additions and the two subtests; run `TestFakeConnectorConforms`. Expected: FAIL (fake has no push).
- [ ] **Step 2:** Implement the fake connector's push.
- [ ] **Step 3:** Run `go test ./internal/bridge/...` with `HABITAT_TEST_PGURL`. Expected: all subtests PASS.
- [ ] **Step 4: Prove the suite bites.** Extend `TestConformanceCatchesBadConnectors` with two variants: one whose `HandleEvent` ignores `room.members` (fails `EventRevokesBeforePoll`), and one that applies the event's own member delta instead of re-reading (fails `ReplayedAndReorderedEventsAreHarmless`).
- [ ] **Step 5:** Wire; `TestPearRoutesBridgeEvents`: an unknown connection id answers 404 through pear's router. Run `go test ./internal/... ./cmd/pear/` (known Docker-only tests excluded), migration check. Expected: PASS.
- [ ] **Step 6:** Commit `bridge: push conformance and wiring`.

---

## Carried to later phases

- **Phase 4 (Slack):** Socket Mode `Streamer`, Slack rules for the classifier (HTTP 200 `ok:false`), Slack tiers as `LimitPolicy`s, connector-declared install steps, admin UI for coverage, settings form from `SettingsSchema`, webhook secret display.
- **Phase 5 (GitHub):** `EventReceiver` with `X-Hub-Signature-256`, the failed-delivery redelivery poll (a connector-owned periodic step inside `SyncAccess`), separate REST and GraphQL `LimitPolicy`s, `StopAt` for pulls and discussions.
- **Phase 6:** kind changes from and to relationspace; Drive `Subscriber` (`changes.watch`, 7-day renewal).
- **Phase 7:** Notion's pasted-back webhook token (`SetWebhookSecret` from a handshake).
- The conformance suite's third push scenario from the spec, **dropped events converge on the next poll**, is not in this phase's list; it is a two-line addition to Task 10 if the controller wants it now.

## Open questions / assumptions

1. **Targeted-run shape.** Chosen: optional `TargetedAccessSyncer` / `TargetedCrawler` interfaces plus `k.Target()`; phase 1 `SyncAccess(ctx, k)` and `CrawlChanges(ctx, k)` are unchanged and a connector without them gets a whole-pass run. The alternative (`k.Target()` only, same methods) lets an unaware connector run a whole pass while the host believes it was scoped; rejected.
2. **`SettingsSchema` is added to the `Connector` interface** (as asked), which breaks phase 1's fake connector and test stubs; they are updated in Task 4. The alternative is an optional interface with "no schema means `{}` only".
3. **Secrets are marked with standard `writeOnly: true`**, not a custom keyword. `github.com/google/jsonschema-go` is assumed to validate draft 2020-12 including `writeOnly` as an annotation; if it cannot, the split is done by walking `properties` ourselves.
4. **Streams cannot refresh credentials** (read-only kit). Slack Socket Mode's app-level token does not expire, so this holds for phase 4; a future stream that needs refresh would request a targeted access run to refresh, or the rule changes.
5. **`HandledAt` is written after the handler commits**, not in the handler's transaction (the handler may make several kit transactions). Events are therefore at-least-once, and `HandleEvent` must be idempotent. The conformance replay subtest enforces this.
6. **Poison events are skipped after 5 attempts.** The spec says the inbox drains "in order"; skipping one breaks strict order for that connection. Polling repairs whatever it missed.
7. **Dedupe window is 7 days** (handled rows deleted then). Slack retries within minutes and GitHub does not retry, so this is assumed ample.
8. **Limiter pauses are shared across processes through `bridge_state`, tokens are not.** Relies on the phase 1 per-connection lock (one locked job per connection globally). If phase 1 loosens that lock, budgets would need a shared store.
9. **The event endpoint answers 404 for both "unknown connection" and "connector has no push"**, and 401 when no webhook secret is set. Assumed acceptable to reveal nothing more.
10. **Push health needs `PushCadence`.** A connector without it never slows its polling, which is the safe default; the spec's "connector declares two sets of cadences" is implemented as this optional interface.
11. **Kind change from relationspace is refused** until phase 6, because relationspace grants (`k.Relations`) do not exist yet.
12. **Coverage clears only on completed full passes** (`SyncAccess`, `CrawlAll`). An incremental crawl reports but never clears, so an entry can linger up to one full-crawl cadence after the scope becomes reachable.
