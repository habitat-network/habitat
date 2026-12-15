# Bridges phase 3: source helpers, limiter, settings, kind change and webhook push — Implementation Plan

Rewritten 2026-12-15 for the simplified design; the first version of this plan is in git history.

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking. Use the repo's `go-tdd` skill for every Go task.

**Goal:** Give connectors what phase 4 (Slack) needs beyond phases 1-2: the `internal/bridge/source` helpers reworked for `Progress`, `k.Limiter`, closed settings schemas, moving a bridged space between `RoleAudience` and `MemberAudience`, webhook push through one durable inbox, and the admin's close-after setting.

**Architecture:** `source` is a small helper package that now imports `internal/bridge` (for `Progress` and the host error types; `bridge` never imports `source`). The registry checks every connector once, when it registers: a closed settings schema and at least one rate policy. Push is one HTTP endpoint that verifies, dedupes and stores into `bridge_events`; a `bridge_event` job in the **access lane** drains the inbox through `EventReceiver.HandleEvent`, which may only do access-lane work and hands content work to the content lane with `k.RequestCrawl`. Kind change and close-after are one transaction each over phase 0's access tables.

**Tech Stack:** Go, GORM (Postgres and SQLite), River via `internal/jobs`, gorilla/mux (`internal/pearserver`), `golang.org/x/time/rate`, `github.com/google/jsonschema-go` v0.4.3, testify.

**Spec:** `docs/superpowers/specs/2026-12-07-external-bridges-design.md`: "Simplified approach" S1-S8 and "Names shared by the phase plans" (binding), revised "Phasing" item 3, "Connector contract", "The kit", "What the host still enforces" rule 4, the push section after "Full and incremental" ("How an event travels", "What push does not change"), "Connector helpers, after Airbyte", "Jobs". Findings: `docs/superpowers/plans/2026-12-14-bridges-implementation-findings.md` 60, 150, 169-189, 248-257, 277-289, 294, 302-304, 310-316, 320. Port reference: PR #1838 (the current working tree; never merged).

## Global Constraints

- Fresh branch from main after phases 0-2. Port from PR #1838 as each task says; never merge that branch.
- Lanes (S1): `bridge_event` runs in `LaneAccess`. An access-lane kit may change audiences, member lists, role assignments, identity watches, state and failures, and call `k.RequestCrawl`; `Spaces().Create`, `Records()` and `Items()` writes return `ErrWrongLane`. `SetAudience` from the content lane returns `ErrWrongLane`.
- Passes return `(Progress, error)` (S2). A job that must run again snoozes with `river.JobSnooze(0)`; it never inserts itself (findings 60, 294). A helper never returns `Done` with an error, nor after any early end but the list or window truly ending (finding 253).
- Only a `Done`, non-partial `SyncAccess` stamps `access_synced_at`. Events never do.
- The event endpoint is unauthenticated internet input. Order: body limit → load → `VerifyEvent` → anything else. Never log a body, payload, header, signature or secret; never put one in an error, `pause_reason` or `last_error`.
- Defaults (pin these values in code and tests): event body 1 MiB (`MaxEventBody = 1 << 20`); at most 100 events per delivery; event key 1-256 bytes; event kind 1-64 bytes of `[a-z0-9._-]`; challenge body at most 4 KiB; inbox at most 10,000 unhandled rows per connection (over → 503, `Retry-After: 60`, nothing stored); drain 100 events or 2 minutes per run, then `More`; poison after 5 attempts; handled rows kept 7 days (the dedupe window), watchdog deletes at most 1,000 per tick; webhook secret 16-256 bytes; `close_after_hours` 0 (off) or 1-720.
- Source helpers: response body cap 32 MiB; default attempts 3; one inline wait at most 60 s and at most 2 min per `Requester` in total (finding 251), longer becomes a `*bridge.SnoozeError`; delays and pauses capped at 24 h (finding 248); page cap default 10,000 per list, carried across slices in `PageCursor.Pages` (finding 257); window `MaxSlices` default 10,000 per call.
- Limiter: tokens per process, pauses shared through `bridge_state` key `kit/limiter/pause/<policy>`, re-read at most every 30 s; header-less 429 halves the rate, floor declared/64, one halving restored per 5 clean responses; idle eviction 1 h.
- Secrets: webhook secrets in `bridge_credentials.webhook_secret_enc` (`encrypt.EncryptCBOR` with `Deps.SecretKey`); settings secrets are top-level `writeOnly` string properties stored only in credentials.
- Host methods an admin endpoint will call take the caller's group and refuse a connection of another group with `ErrConnectionNotFound` (finding 310).
- Tests run on SQLite and Postgres. Anything that takes a lock gets a Postgres test (finding 150). Plan-shape tests assert properties, never index names (finding 277).
- Commands (no moon, no Docker; `.superpowers/sdd/ENV.md`):
  - `pg_ctlcluster 16 main start`; `export HABITAT_TEST_PGURL='postgres://habitat:habitat@localhost:5432/habitat_test?sslmode=disable'`
  - Both dialects: `go test -count=1 <pkgs>` then `env -u HABITAT_TEST_PGURL go test -count=1 <pkgs>`.
  - Migrations, from `cmd/pear`: `export ATLAS_POSTGRES_DEV_URL='postgres://habitat:habitat@localhost:5432/atlas_dev?sslmode=disable&search_path=public'`; `mkdir -p .atlas && go run ./schema postgres > .atlas/postgres.sql && go run ./schema sqlite > .atlas/sqlite.sql`; `atlas migrate diff --env sqlite <name> && atlas migrate diff --env postgres <name>`; check with the ENV.md loop (`atlas migrate validate` + `atlas schema diff`, empty drift both dialects).
  - Before each commit: `golangci-lint fmt <changed dirs>` and `golangci-lint run <changed packages>` (never from the repo root).
  - `go mod tidy` fails on this tree (finding 284): promote `golang.org/x/time` and `github.com/google/jsonschema-go` to direct requirements by hand if they are `// indirect`.
- Commit messages: `source: …`, `bridge: …`, `spaces: …`, `pearserver: …`.

## Review Focus

1. **A forged or misaddressed delivery.** A bad signature for a real connection, and any delivery for an unknown id, a removed connection or the wrong source, get byte-identical responses and store nothing. Pinned in Task 6 `TestReceiveEventsUniformRefusal`.
2. **An event stored while the drain is finishing.** Its wake-up insert is skipped as a duplicate of the running job; it must still be handled. Pinned in Task 7 `TestEventStoredWhileDrainFinishesIsHandled` (Postgres).
3. **A crawl requested while a crawl runs.** The event asks for content after the crawl read past it; the request must not be lost. Pinned in Task 7 `TestRequestCrawlWhileCrawlRunning`.
4. **A slice that ends early is never "finished".** A page error, a token loop or the page cap must leave the cursor not done and return `More` with the error, so no sweep follows. Pinned in Task 2 `TestRunPagesNeverDoneOnErrorOrCap`.
5. **A kind change under readers.** Moving members (ana, bo) to a role held by ana, or a public role audience to a private list, leaves no committed state where a removed reader reads, and a rejected audience changes nothing. Pinned in Task 5 `TestSetAudienceRejectedKindChangeChangesNothing` and `TestSetAudiencePublicRoleToPrivateMembers`.

---

## File structure

| File | Responsibility |
| --- | --- |
| `internal/bridge/source/{doc,classify,backoff,requester}.go` | Classifier, backoff, requester returning host errors |
| `internal/bridge/source/{pages,window}.go` | `EachPage`, `Pages`, `RunPages`, `RunWindow` with `Progress` |
| `internal/bridge/source/signature.go` | HMAC helpers for `VerifyEvent` |
| `internal/bridge/limiter.go` | `LimitPolicy`, `Limiter`, per-process registry |
| `internal/bridge/settings.go` | Schema checks, `ValidateSettings` |
| `internal/bridge/connector.go` (modify) | `CheckConnector`, `Registry.Register` refuses bad connectors, `EventReceiver` docs |
| `internal/spaces/policy.go`, `internal/spacepolicy/lifecycle.go`, `internal/atgrp/spaces.go` (modify) | Trusted kind-change primitives for bridge space types |
| `internal/bridge/kit_spaces.go` (modify) | Kind change inside `SetAudience` |
| `internal/bridge/events.go` | `Event`, `EventReceipt`, `EventRow`, `ReceiveEvents`, webhook secret |
| `internal/bridge/event_jobs.go` | `EventArgs` worker, `k.RequestCrawl` |
| `internal/bridge/close_after.go` | `SetCloseAfter`, watchdog close, reopen on a good sync |
| `internal/pearserver/bridge_events.go`, `routes.go` (modify) | `POST /bridge/events/{source}/{connectionID}` |
| `internal/bridge/bridgetest/*` (modify) | Reference connector push, `PushHarness`, push subtests |
| `cmd/pear/components.go` (modify) | `bridge.WithPublicURL` |

---

### Task 1: Classifier, backoff and requester

**Files:**
- Port unchanged from PR #1838: `internal/bridge/source/classify.go`, `classify_test.go`, `backoff.go`, `backoff_test.go`.
- Port and change: `internal/bridge/source/requester.go`, `requester_test.go`, `doc.go`.
- Delete from the port: `source.ErrorMapper`, `bridge.SourceErrors`, `internal/bridge/source_errors_test.go`.

**Interfaces:**
- Consumes (phase 1): `*bridge.SnoozeError{Until time.Time; Err error}`, `*bridge.ConfigError{Reason, Remedy string; Err error}`, `*bridge.CredentialsError{Err error}`.
- Produces:

```go
type Outcome int // Success, Retry, Ignore, Fail, RateLimited, ConfigFailure, CredentialsFailure
type Rule struct { Name string; Status []int; Header string; Body func([]byte) bool; Outcome Outcome }
func NewClassifier(rules ...Rule) (*Classifier, error) // no rules, unnamed rule, or Ignore with neither Status nor Body → error
func DefaultRules() []Rule // 2xx success, 429 rate-limited, 408/5xx retry, 401 credentials, 403 config ("forbidden")
type Decision struct{ Outcome Outcome; Rule string }
type Backoff struct { ResetHeader string; ResetUnix bool; Floor, Ceiling, Base time.Duration }
func (b Backoff) Delay(resp *http.Response, attempt int, now time.Time) time.Duration
type Budget interface { Wait(ctx context.Context, method, path string) error; Observe(method, path string, resp *http.Response) }
type Requester struct {
    Client *http.Client; Classifier *Classifier; Backoff Backoff; Budget Budget // nil: unlimited
    MaxAttempts int                 // <= 0: 3
    WaitBudget  time.Duration       // total inline sleep for this Requester; <= 0: 2 min
    Log *slog.Logger; Now func() time.Time; Sleep func(ctx context.Context, d time.Duration) error
}
func (r *Requester) Do(ctx context.Context, build func(context.Context) (*http.Request, error)) (*http.Response, []byte, Decision, error)
func DoJSON[T any](ctx context.Context, r *Requester, build func(context.Context) (*http.Request, error)) (T, Decision, error)
var ErrIgnored error // DoJSON on an Ignore decision (finding 249)
```

Behaviour changes from the port: `Retry`/`RateLimited` over 60 s, past `MaxAttempts`, or past what is left of `WaitBudget` → `*bridge.SnoozeError{Until: now+delay}`; `CredentialsFailure` → `*bridge.CredentialsError`; `ConfigFailure` → `*bridge.ConfigError{Reason: rule}`. No nil-mapper path remains (finding 187). The `Requester` keeps its spent wait under a mutex; a connector builds one per run.

- [ ] **Step 1: Write the failing tests** (pure, `httptest`, injected `Sleep` that records and returns at once):
  - `TestRequesterRateLimitSnoozes`: 429 with `Retry-After: 300` → `errors.As(err, &snooze)` and `snooze.Until == now+300s`; no sleep recorded.
  - `TestRequester401IsCredentialsError` / `TestRequester403IsConfigError`: `errors.As` `*bridge.CredentialsError`; `*bridge.ConfigError` with `Reason == "forbidden"`.
  - `TestRequesterWaitBudget`: server always answers 503 `Retry-After: 50`, `MaxAttempts` 3: first `Do` sleeps 50 s twice then snoozes; second `Do` on the same `Requester` snoozes without sleeping; total recorded sleep `== 100*time.Second`.
  - `TestRequesterNeverLeaksPath`: request `GET https://src.test/hooks/T0K3N?token=T0K3N`, server 500 then transport error; `err.Error()` and captured `slog` output contain `"GET"`, `"src.test"`, the rule name and `500`, and never `"T0K3N"` or `"/hooks"` (finding 250).
  - `TestBackoffRetryAfterBounds`: `Retry-After` `"1e300"` → 24 h; `"-5"`, `"NaN"`, `"abc"` → ignored (exponential used) (finding 248).
  - Port the remaining PR #1838 tests unchanged (`TestClassifier*`, `TestBackoff*`, `TestDoJSON*` including `TestDoJSONIgnoredIsErrIgnored`).
- [ ] **Step 2: Run** `go test -count=1 ./internal/bridge/source/`. Expected: FAIL (`bridge.SnoozeError` not returned; `WaitBudget` undefined).
- [ ] **Step 3: Implement** the changes above; rewrite `doc.go`: `source` imports `bridge`; `bridge` must never import `source`; no logging of headers, tokens, paths, queries or bodies.
- [ ] **Step 4: Run** the same command. Expected: PASS.
- [ ] **Step 5: Commit** `source: requester returns host errors and keeps a wait budget`.

### Task 2: Pages and windows that return `Progress`

**Files:**
- Port and change: `internal/bridge/source/pages.go`, `pages_test.go`, `window.go`, `window_test.go`.
- Port unchanged: `internal/bridge/source_checkpointer_test.go` (`var _ source.Checkpointer = (*bridge.KitState)(nil)`).

**Interfaces:**
- Consumes (phase 1): `bridge.Progress`, `bridge.Done`, `bridge.More`, `(*bridge.KitState).Checkpoint/SetCheckpoint`, `(*bridge.Kit).SliceDone() bool`, `bridge.FullCrawlPass`.
- Produces:

```go
// unchanged from the port
type Page[T any] struct{ Items []T; Next string; Last bool; Pages int }
type PageCursor struct{ Token string `json:"token"`; Done bool `json:"done"`; Pages int `json:"pages,omitempty"` }
func EachPage[T any](ctx context.Context, first string, fetch func(context.Context, string) (Page[T], error), opts ...PageOption) iter.Seq2[Page[T], error]
func Pages[T any](ctx context.Context, first string, fetch func(context.Context, string) (Page[T], error), opts ...PageOption) iter.Seq2[T, error] // not resumable: access syncs, Validate
func WithMaxPages(n int) PageOption; func WithPagesSoFar(n int) PageOption
var ErrRepeatedToken, ErrTooManyPages error
func EncodeToken(v any) (string, error); func DecodeToken(token string, out any) error
type Checkpointer interface {
    Checkpoint(ctx context.Context, pass, scope string, out any) (bool, error)
    SetCheckpoint(ctx context.Context, pass, scope string, value any) error
}
// new
func RunPages[T any](ctx context.Context, cp Checkpointer, sliceDone func() bool, pass, scope string,
    fetch func(ctx context.Context, token string) (Page[T], error),
    handle func(ctx context.Context, items []T) error, opts ...PageOption) (bridge.Progress, error)
// changed: returns Progress; Window.SliceDone, ErrMoreSlices and ErrStop are removed
type Window struct{ Start, End time.Time; Step, Lookback time.Duration; MaxSlices int }
type Slice struct{ From, To time.Time }
func (w Window) Slices(cursor, now time.Time) iter.Seq[Slice]
func RunWindow(ctx context.Context, cp Checkpointer, sliceDone func() bool, pass, scope string,
    w Window, now time.Time, fn func(ctx context.Context, s Slice) error) (bridge.Progress, error)
var ErrNoStart error
func StopAt(cursor time.Time, lookback time.Duration) func(updated time.Time) bool
```

Rules (doc on both functions, replacing the "nil means finished" text; findings 252-256, 320 closed by S2):
- `RunPages` reads a `PageCursor` at (pass, scope). A saved `Done` cursor returns `(Done, nil)` without fetching. Otherwise it runs `EachPage` from `Token` with `WithPagesSoFar(Pages)`; for each page it calls `handle`, saves `page.Cursor()`, returns `(Done, nil)` on `page.Last`, and asks `sliceDone()` after saving: true → `(More, nil)`.
- `RunWindow` returns `(More, nil)` when `sliceDone()` is true before a slice, or when `MaxSlices` slices ran and more remain; `(Done, nil)` once every slice up to `End` or `now` ran.
- Any error returns `(More, err)`; `Done` never travels with an error. A nil `sliceDone` means never.

- [ ] **Step 1: Write the failing tests** (pure, a map-backed `Checkpointer`):
  - `TestRunPagesSavesCursorAfterEachPage`: 3 pages; after the run the saved cursor is `{Done: true, Pages: 3}`; `handle` saw items in order.
  - `TestRunPagesMoreWhenSliceDone`: `sliceDone` true after page 2 → `(More, nil)`, saved `Token == "p3"`, `Done == false`; a second call fetches only `"p3"` and returns `(Done, nil)`.
  - `TestRunPagesNeverDoneOnErrorOrCap`: fetch error on page 2 → `p == bridge.More`, error returned, saved cursor `Done == false`; tokens A→B→C→A → `ErrRepeatedToken`, `Done == false`; 5 pages with `WithMaxPages(3)` → `ErrTooManyPages`.
  - `TestRunPagesCapSpansSlices`: 5 pages, `WithMaxPages(3)`; slice 1 reads 2 pages then `More`; slice 2 reads one page then `ErrTooManyPages` (finding 257).
  - `TestRunPagesFinishedListIsDone`: saved `{Done: true}` → `(Done, nil)`, fetch never called.
  - `TestRunWindowMoreWhenSliceDone`; `TestRunWindowMoreAtMaxSlices` (`MaxSlices` 2, 5 slices → `More`, checkpoint = end of slice 2; next call resumes); `TestRunWindowDoneWhenCaughtUp`; `TestRunWindowErrorIsNeverDone`.
  - Port unchanged: `TestWindowSlicesOldestFirstWithLookback` (cursor 10:00, lookback 30 min, step 1 h, now 12:10 → 09:30-10:30, 10:30-11:30, 11:30-12:10), `TestRunWindowNoStart`, `TestRunWindowNegativeLookbackIsZero`, `TestRunWindowNeverMovesBack`, `TestPages*`, `TestToken*`, `TestStopAt`.
- [ ] **Step 2: Run** `go test -count=1 ./internal/bridge/source/`. Expected: FAIL (`RunPages` undefined; `RunWindow` returns one value).
- [ ] **Step 3: Implement**; delete `ErrMoreSlices`, `ErrStop`, `Window.SliceDone` and their tests.
- [ ] **Step 4: Run** it, then `go test -count=1 ./internal/bridge/` (compile-time checkpointer assertion). Expected: PASS.
- [ ] **Step 5: Commit** `source: pages and windows return Progress`.

### Task 3: `k.Limiter` and required rate policies

**Files:**
- Port and change: `internal/bridge/limiter.go`, `limiter_test.go`.
- Modify: `internal/bridge/kit.go` (`Kit.Limiter`, unexported `limiter` field), `internal/bridge/host.go` (registry, one `newKit` helper for every lane), `internal/bridge/connector.go` (`CheckConnector`, `Registry.Register`), the reference connector in `bridgetest` and every test stub (declare a policy).

**Interfaces:**
- Consumes (phase 1): `Connector.LimitPolicies() []LimitPolicy`; `Registry.Register(source string, f Factory)`; `putState`/`bridge_state`; the host's clock; `*SnoozeError`.
- Produces:

```go
type LimitPolicy struct {
    Name string          // ^[a-z0-9][a-z0-9-]{0,63}$, unique per connector
    Method, PathPrefix string // "" any; longest prefix wins, a method-specific one before one without
    Rate rate.Limit; Burst int // Rate > 0 and finite; Burst >= 1
    RemainingHeader, ResetHeader string; ResetUnix bool
}
var ErrNoLimitPolicy, ErrBadLimitPolicy, ErrRateLimited error
func ValidateLimitPolicies(ps []LimitPolicy) error
func NewLimiter(policies []LimitPolicy, opts ...LimiterOption) *Limiter // no sharing; for connector tests
func LimiterClock(now func() time.Time, sleep func(context.Context, time.Duration) error) LimiterOption
func (l *Limiter) Wait(ctx context.Context, method, path string) error // implements source.Budget
func (l *Limiter) Observe(method, path string, resp *http.Response)
func (l *Limiter) Pause(policy string, until time.Time)
func (k *Kit) Limiter() *Limiter
func CheckConnector(c Connector) error // this task: ValidateLimitPolicies; Task 4 adds the schema check
```

Changes from the port: `RateLimited` is removed (`LimitPolicies` is on `Connector` and takes no connection); a request no policy matches uses an internal unlimited policy named `_unmatched`, which no declared name can equal (fixes the default-name collision); a header-less 429 sets the rate to `min(current, stepRate())`, never raising a header-derived lower rate; `Pause` with `until <= now` changes nothing and writes nothing; the shared write is one statement, `INSERT … SELECT … WHERE EXISTS (the connection row) ON CONFLICT (connection, key) DO UPDATE SET value = excluded.value WHERE bridge_state.value < excluded.value`, with the value stored as fixed-width UTC text `2006-01-02T15:04:05.000000000Z` so byte order is time order (finding 282). `Register` builds a probe connector with `f(Connection{Source: source})` and panics with `CheckConnector`'s error (a wiring mistake). One limiter per connection per process, shared by both lanes; the source can see up to twice the declared rate when the lanes run in different processes; shared pauses bound the excess (finding 278).

- [ ] **Step 1: Write the failing tests:**
  - `TestCheckConnectorRequiresLimitPolicy`: none → `ErrNoLimitPolicy`; `Register` with such a factory panics.
  - `TestValidateLimitPolicies`: `""`, `"Default"`, `"_unmatched"`, duplicate names, `Rate` 0 or `rate.Inf`, `Burst` 0 → `ErrBadLimitPolicy`.
  - `TestUnmatchedRequestUsesFallback`: policy `api` on `/api`; a 429 `Retry-After: 30` on `/other` pauses `/other` only; `/api` waits nothing.
  - `TestHeaderless429NeverRaisesRate`: declared 10/s; remaining 5 with reset in 5 s sets 1/s; a header-less 429 → limit `<= 1`.
  - `TestPauseInPastWritesNothing`: `Pause("api", now.Add(-time.Second))` → no `bridge_state` row.
  - `TestSharedPauseKeepsLater` (Postgres): two host limiters of one connection write 10:05 and 10:02 concurrently, 50 rounds in both orders → stored value is always 10:05.
  - `TestLimiterSharedAcrossLanes`: an access-lane kit and a content-lane kit of one connection from one `Host` return the same `*Limiter`; a pause through one delays `Wait` on the other; another connection is not delayed.
  - Port unchanged: `TestLimiterPolicyByLongestPrefix`, `TestLimiterRetryAfterPauses`, `TestLimiterRemainingZeroPausesUntilReset`, `TestLimiterSlowsOn429AndRecovers`, `TestLimiterWaitSnoozesPastMinute`, `TestLimiterPauseVisibleToOtherProcess` (second host built with `bridge.NewHost` and no workers), `TestLimiterWaitHonoursContext`, `var _ source.Budget = (*bridge.Limiter)(nil)`.
- [ ] **Step 2: Run** `go test -count=1 ./internal/bridge/ -run 'Limit|CheckConnector|Pause|Headerless|Unmatched'` in both dialects. Expected: FAIL.
- [ ] **Step 3: Implement**; promote `golang.org/x/time` if indirect.
- [ ] **Step 4: Run** `go test -count=1 ./internal/bridge/...` in both dialects. Expected: PASS.
- [ ] **Step 5: Commit** `bridge: rate policies are required; limiter fixes`.

### Task 4: Closed settings schemas

**Files:**
- Port and change: `internal/bridge/settings.go`, `settings_test.go`.
- Modify: `internal/bridge/connector.go` (`CheckConnector`; `Factory` doc), `internal/bridge/host.go` (`validateSettings` before any write, `SettingsSchema`), reference connector and test stubs (closed schemas).

**Interfaces:**
- Consumes (phase 1): `Connector.SettingsSchema() json.RawMessage`; `Host.CreateConnection(ctx, group, source, name string, creds, config any, opts ConnectionOptions)`.
- Produces:

```go
var ErrOpenSettingsSchema, ErrSecretSchema, ErrInvalidSettings error
func CheckSettingsSchema(raw json.RawMessage) error // called by CheckConnector
func ValidateSettings(schema json.RawMessage, config, secrets json.RawMessage) error // *ConfigError{Reason: "invalid-settings"} wrapping ErrInvalidSettings
func (h *Host) SettingsSchema(source string) (json.RawMessage, error)
```

Schema rules, checked at registration (S8; findings 302, 303):
- The root is `"type": "object"` with `"additionalProperties": false`. So is every subschema that has `properties` or `"type": "object"`. A connector with no settings declares `{"type":"object","additionalProperties":false}`.
- `$ref`, `$dynamicRef`, `$defs` and `definitions` are refused anywhere → `ErrOpenSettingsSchema`.
- `"writeOnly": true` is allowed only on `properties.<name>` of the root, and that property must be `"type": "string"`. Anywhere else, inside `allOf`/`anyOf`/`oneOf`/`if`/`then`/`else`/`not`/`items`/nested `properties` included → `ErrSecretSchema`.
- The walk tells keywords from property names: the keys of `properties`, `patternProperties` and `dependentSchemas` are names (a property called `"$ref"` is allowed).
- Factories must not touch the database or connection state: `Register` and `SettingsSchema` build a probe with only `Source` set (finding 304; say so on `Factory`).
- `CreateConnection` validates before opening its transaction. A failure writes no `bridge_connections` and no `bridge_credentials` row. Error text never contains a secret value: redact every secret string as `[redacted]`.

- [ ] **Step 1: Write the failing tests:**
  - `TestCheckSettingsSchemaRefusesOpen`: no `additionalProperties`; `additionalProperties: true`; a nested open object → `ErrOpenSettingsSchema`.
  - `TestCheckSettingsSchemaRefusesRef`: `$ref` at root, under a property, and a `$ref` to a `$defs` entry with `writeOnly` → `ErrOpenSettingsSchema`.
  - `TestCheckSettingsSchemaRefusesNestedSecret`: `writeOnly` under `properties.a.properties.b` and under `allOf[0].properties.c` → `ErrSecretSchema`; top-level `writeOnly` with `"type":"integer"` → `ErrSecretSchema`.
  - `TestCheckSettingsSchemaAllowsPropertyNamedRef`: `{"properties":{"$ref":{"type":"string"}}, …closed}` → nil.
  - `TestRegisterRefusesOpenSchema`: `Register` panics; the message names the source.
  - `TestRegisterProbeGetsOnlySource`: the factory records the `Connection` it got: only `Source` set.
  - `TestCreateConnectionValidatesBeforeWrite`: missing required, unknown key, secret in config, plain field in credentials → `errors.Is(err, ErrInvalidSettings)`; `bridge_connections` and `bridge_credentials` row counts are 0.
  - `TestSettingsErrorNeverEchoesSecret`: secret `"hunter2-very-secret"` failing its `pattern` → `err.Error()` lacks it and contains `[redacted]`.
- [ ] **Step 2: Run** `go test -count=1 ./internal/bridge/ -run 'Settings|Register|CreateConnection'`. Expected: FAIL.
- [ ] **Step 3: Implement**; promote `github.com/google/jsonschema-go` if indirect. Validation keeps the port's compiled cache per source.
- [ ] **Step 4: Run** `go test -count=1 ./internal/bridge/...` in both dialects. Expected: PASS.
- [ ] **Step 5: Commit** `bridge: settings schemas are closed and checked at registration`.

### Task 5: Kind change inside `SetAudience`

**Files:**
- Port unchanged: `spaces.ReplaceBridgeSpacePolicy` (`internal/spaces/policy.go`, tests `TestReplaceBridgeSpacePolicyRefusesOtherTypes`, `TestReplaceBridgeSpacePolicyToAtgrpPublishes`); `Lifecycle.ReplaceBridgeKind`, `Lifecycle.DiscardBridgeKind` (`internal/spacepolicy/lifecycle.go`, `TestLifecycleReplaceBridgeKind`, `TestLifecycleDiscardBridgeKind`); `atgrp.Store.MoveBridgeSpaceToGroupPolicy` (`internal/atgrp/spaces.go` + test).
- Port and change: `changeKind`, `lockMemberGrants`, `removeListed` in `internal/bridge/kit_spaces.go`; `internal/bridge/kit_kind_change_test.go`; the kind-change case of `lock_order_test.go`.
- Remove: phase 1's kind-change refusal error and its test.

**Interfaces:**
- Consumes (phase 0): `access.Queries.Check(ctx, user, read, space)`, the projector re-projecting a space on every policy save in the saving transaction. (Phase 1): `KitSpaces.SetAudience(ctx, space SpaceURI, a Audience) error`, `RoleAudience`, `MemberAudience`, `UnknownAudience`, `bridge_grants`, `bridge_spaces.policy_kind`, `ErrWrongLane`, `ErrFenced`.
- Produces:

```go
// package spaces: trusted, bridge space types only; else ErrUnsupportedPolicy. An atgrp target is forced Unlisted.
func ReplaceBridgeSpacePolicy(ctx context.Context, store *Store, uri habitat_syntax.SpaceURI, policy Policy) error
// package spacepolicy
func (l *Lifecycle) ReplaceBridgeKind(ctx context.Context, uri habitat_syntax.SpaceURI, policy spaces.Policy) error // non-atgrp targets
func (l *Lifecycle) DiscardBridgeKind(ctx context.Context, uri habitat_syntax.SpaceURI) error            // runs the old kind's Discard hook only
// package atgrp: inside the group's lock; validates roles before calling discard
func (s *Store) MoveBridgeSpaceToGroupPolicy(ctx context.Context, uri habitat_syntax.SpaceURI, policy spaces.Policy, discard func(tx *gorm.DB) error) error
// package bridge
var ErrUnsupportedKindChange error // the space's current kind is not atgrp, memberspace or personalspace
```

`SetAudience` when the stored kind differs from the audience's (`RoleAudience` → `org.atgrp.policy`, `MemberAudience` → `memberspace`), all in the kit's fenced access-lane transaction:
1. **Validate**: build the new policy; `spaces.ParsePolicy` on it (at most 100 role grants, read only); for a role audience, each role exists in the group, checked under the group lock inside `MoveBridgeSpaceToGroupPolicy` before `discard` runs (finding 311). Public follows phase 1's `MirrorPublic` rule.
2. **Drop what the old kind granted**: lock the space's member `bridge_grants` rows first (finding 150); remove every listed member but the authority (the list plus the ledger); delete those grant rows; run the old kind's discard hook (memberspace removes published member records); leaving atgrp deletes `com.atproto.space.policy/self` before the new kind applies.
3. **Apply**: the new policy, then, for a member audience, its members exactly as the same-kind path adds them; update `bridge_spaces.policy_kind`.

One transaction: phase 0 removed the tuples, so a failure anywhere leaves list, grants, policy and `space_grants` as they were (closes findings 313, 316). The first `SetAudience` of a new space whose initial kind differs takes this path.

- [ ] **Step 1: Write the failing tests** (`internal/bridge/kit_kind_change_test.go`, asserting through `access.Queries.Check`):
  - `TestSetAudienceMembersToRole`: memberspace {ana, bo} → `RoleAudience{Roles: [conn role held by ana]}`: ana reads, bo does not; no member `bridge_grants` row for the space; member list holds only the authority; `policy_kind == "org.atgrp.policy"`.
  - `TestSetAudienceRoleToMembers`: role audience → `MemberAudience{bo}`: bo reads, ana does not; no `com.atproto.space.policy/self` record left from atgrp unless memberspace publishes one.
  - `TestSetAudiencePublicRoleToPrivateMembers`: a non-member DID reads before, not after; `TestSetAudiencePrivateMembersToPublicRole` (connection with `MirrorPublic`): not before, reads after.
  - `TestSetAudienceRejectedKindChangeChangesNothing`: role audience naming a missing role, and one with 101 roles → error; ana and bo still read; list, grants and stored policy unchanged.
  - `TestSetAudienceKindChangeOneTransaction`: an `export_test.go` hook fails after the drop → ana and bo still read; list and grants unchanged.
  - `TestSetAudienceFirstAudienceIsRole`: `Create` then `SetAudience(RoleAudience)` → kind atgrp, ana reads.
  - `TestSetAudienceKindChangeWrongLane` (content-lane kit → `ErrWrongLane`, nothing changed); `TestSetAudienceKindChangeFenced` (lease lost → `ErrFenced`, nothing changed); `TestSetAudienceFromUnsupportedKind` (a space stored as relationspace → `ErrUnsupportedKindChange`).
  - Postgres, `lock_order_test.go`: `TestKindChangeAndMemberLeaveDoNotDeadlock`: 20 rounds of a kind change racing the host's member-left revocation for the same space; both finish, no deadlock error.
- [ ] **Step 2: Run** `go test -count=1 ./internal/spaces/ ./internal/spacepolicy/ ./internal/atgrp/ ./internal/bridge/...` in both dialects. Expected: FAIL.
- [ ] **Step 3: Implement** (port the primitives, then the kit path above).
- [ ] **Step 4: Run** the same in both dialects. Expected: PASS.
- [ ] **Step 5: Commit** `bridge: move a bridged space between role and member audiences`.

### Task 6: The event inbox and `Host.ReceiveEvents`

**Files:**
- Create: `internal/bridge/events.go`, `events_test.go`, `internal/bridge/source/signature.go`, `signature_test.go`.
- Modify: `internal/bridge/models.go` (`EventRow`; `bridge_credentials` gains `webhook_secret_enc`), `internal/bridge/host.go` (`WithPublicURL`), `internal/bridge/connector.go` (`EventReceiver` docs), teardown's `DeleteConnectionRows` and `Models()` (add `EventRow`); migration `bridge_events`.

**Interfaces:**
- Consumes (phase 1): `Registry`, `Connection` (`Enabled`, `Paused`, removed state), `bridge_credentials`, `Deps.SecretKey`, `Queue.InsertTx`, `connectionJob(QueueAccess)`.
- Produces:

```go
type EventKey string
type Event struct {
    Key        EventKey        // the source's event id; 1-256 bytes
    Kind       string          // 1-64 bytes of [a-z0-9._-]
    Payload    json.RawMessage // what HandleEvent needs
    OccurredAt time.Time       // zero if unknown
    ReceivedAt time.Time       // set by the host when stored; ignored from VerifyEvent
}
type Challenge struct{ Status int; ContentType string; Body []byte } // 2xx, body <= 4 KiB
type EventReceipt struct{ Challenge *Challenge; Events []Event }      // a challenge carries no events
var ErrBadSignature error
type EventRow struct { // bridge_events; unique (connection, key); index (connection, handled_at, id)
    ID int64; Connection ConnectionID; Key EventKey; Kind string; Payload []byte
    OccurredAt *time.Time; ReceivedAt time.Time; HandledAt *time.Time; Attempts int; LastError string
}
type EventArgs struct{ Connection ConnectionID } // kind "bridge_event", queue bridge_access, lane access, unique per connection
type EventResponse struct{ Status int; ContentType string; Body []byte; RetryAfter time.Duration }
const MaxEventBody = 1 << 20
func WithPublicURL(base string) HostOption
func (h *Host) CallbackURL(c Connection) (string, error) // <base>/bridge/events/<source>/<id>; error when no base is set
func (h *Host) SetWebhookSecret(ctx context.Context, group syntax.DID, id ConnectionID, secret []byte) error
func (h *Host) ReceiveEvents(ctx context.Context, source string, id ConnectionID, r *http.Request, body []byte) EventResponse
// package source
func HMACSHA256Hex(secret []byte, parts ...[]byte) string
func SignatureEqual(got, want string) bool // hmac.Equal on the bytes
```

`ReceiveEvents`, in this order; nothing before step 2 depends on the body:
1. Load the connection and its webhook secret in one read.
2. **Refusal** = `{401, "text/plain", "unauthorized\n"}` for: unknown source, unknown id, removed connection, `conn.Source != source`, no secret set, connector not an `EventReceiver`, and `VerifyEvent` returning any error. When there is no connection or no secret, the source's probe connector (if it is a receiver) still runs `VerifyEvent` with a random 32-byte secret made once per process, and the result is discarded, so timing does not say which case it was.
3. A `Challenge` is answered as given, for an enabled or not-yet-enabled connection (owner decision: sources send the handshake while the admin sets the connection up). Nothing is stored and nothing runs. A bad challenge (status outside 2xx, body over 4 KiB) → `{500}`.
4. Not enabled → `{200}`, nothing stored.
5. Validate events: 1-100 per delivery; key, kind and size limits → `{400, "text/plain", "bad event\n"}`, nothing stored.
6. One transaction: count unhandled rows (`LIMIT 10001`); at 10,000 → `{503, RetryAfter: 60s}`, nothing stored. Otherwise insert with `ON CONFLICT (connection, key) DO NOTHING` and `InsertTx(EventArgs)` → `{200}`. A paused connection stores (it drains on resume, Task 7).
7. A database error → `{503, RetryAfter: 60s}`. Logs carry the connection id and the outcome only.

`SetWebhookSecret` refuses a connection outside `group` (`ErrConnectionNotFound`) and a secret outside 16-256 bytes; it writes `webhook_secret_enc` only, so the compare-and-swap on `credentials_enc` is untouched. Jobs never write it.

- [ ] **Step 1: Write the failing tests** (a stub receiver: HMAC over the body in header `X-Test-Signature`; body `{"challenge":"x"}` → challenge `x`):
  - `TestReceiveEventsStores`: good delivery of 2 events → `200`, 2 rows, one `bridge_event` job.
  - `TestReceiveEventsUniformRefusal`: bad signature on a real connection, unknown id, removed connection, wrong source, no secret → every response equal (`reflect.DeepEqual`) to the first; 0 rows; 0 jobs.
  - `TestReceiveEventsChallengeBeforeEnable`: not-enabled connection, challenge → body `x`, 0 rows; a signed event to it → `200`, 0 rows.
  - `TestDuplicateEventKeyStoredOnce`: same key twice → 1 row, both `200`.
  - `TestReceiveEventsRejectsBadEvents`: empty key, 257-byte key, kind `"Bad Kind"`, 101 events → `400`, 0 rows.
  - `TestInboxLimit`: limit lowered to 3 through `export_test.go`; the fourth → `503` with `RetryAfter == 60s`, row count stays 3.
  - `TestReceiveEventsPausedStores`: paused connection → `200`, row stored.
  - `TestReceiveEventsLogsNoSecrets`: captured `slog` output after good, bad and challenge deliveries contains neither the payload marker `"PAYLOAD-MARK"`, the secret nor the signature.
  - `TestSetWebhookSecret`: other group → `ErrConnectionNotFound`; 15 bytes → error; after setting, `credentials_enc` is byte-identical.
  - `TestCallbackURL`: `WithPublicURL("https://pear.example")` → `https://pear.example/bridge/events/fake/<id>`; none set → error.
  - `TestTeardownDeletesEvents`.
  - `source`: `TestHMACSHA256Hex` (RFC 4231 case 2 vector), `TestSignatureEqual` (equal, differing, different lengths).
- [ ] **Step 2: Run** `go test -count=1 ./internal/bridge/... -run 'Receive|Event|Inbox|Webhook|Callback|Teardown|HMAC|Signature'`. Expected: FAIL.
- [ ] **Step 3: Implement**; migration `bridge_events` (table + column) per Global Constraints.
- [ ] **Step 4: Run** `go test -count=1 ./internal/bridge/...` in both dialects; migration check. Expected: PASS, no drift.
- [ ] **Step 5: Commit** `bridge: event inbox and receive path`.

### Task 7: The `bridge_event` job and `k.RequestCrawl`

**Files:**
- Create: `internal/bridge/event_jobs.go`, `event_jobs_test.go`.
- Modify: `internal/bridge/jobs.go` (register `EventArgs`; schedule backstops; watchdog event GC; crawl reruns on request), `internal/bridge/kit.go` (`RequestCrawl`), `internal/bridge/kit_state.go` (`Retries` skips `event:`), `internal/bridge/host.go` (`Resume` inserts `EventArgs`), `internal/bridge/models.go` (`bridge_runs.requested_at`); migration `bridge_runs_requested_at`.

**Interfaces:**
- Consumes: Task 6 `EventArgs`, `EventRow`; phase 1 lane worker (`runPass` with `Progress`), `bridge_runs`, `FailureRow`, `Kit.Retries`, `ScheduleArgs`, `WatchdogArgs`, `Host.Resume`, `CrawlArgs`, `IncrementalCrawler`.
- Produces:

```go
type EventReceiver interface { // shared name; docs added here
    VerifyEvent(r *http.Request, body, secret []byte) (EventReceipt, error)
    HandleEvent(ctx context.Context, k *Kit, e Event) error
}
func (k *Kit) RequestCrawl(ctx context.Context) error // access lane only
var ErrNoIncrementalCrawl error
const eventFailurePrefix = "event:"
```

**The main design point.** `HandleEvent` runs in the access lane, so it never waits for a crawl and a crawl never waits for it. It may change audiences, members, roles, watches, state and failures. It cannot create spaces or write records (`ErrWrongLane`). For content it calls `k.RequestCrawl`, which in the kit's fenced write sets `bridge_runs(connection, "crawl").requested_at = now` and `InsertTx(CrawlArgs)`; a connector without `IncrementalCrawler` gets `ErrNoIncrementalCrawl`. Content the incremental crawl cannot see by itself (Slack deletes and edits) is handed over through `k.State()` under a connector key that `CrawlChanges` reads and clears. Put this in the `EventReceiver` doc.

Drain (one pass; the host's loop, not a connector's):
- Paused or not runnable → `Done` without reading; events wait.
- Read up to 100 unhandled rows by `id`. None → `Done`. For each, `HandleEvent`:
  - nil → set `handled_at` (fenced write).
  - `*SnoozeError`, `*ConfigError`, `*CredentialsError`, a context error → return it (phase 1's outcome handling).
  - Any other error → `attempts+1`, `last_error` = the error text cut to 1,024 bytes (fenced). Under 5 attempts → return the error; River retries the job and order holds. At 5 → upsert `FailureRow{ExternalID: "event:"+key}`, set `handled_at`, continue.
- After 100 handled or 2 minutes → `More`.

Lost wake-up (findings 60, 294, 171): a delivery's `InsertTx(EventArgs)` is skipped while a drain runs. The drain's last read ends a run only when it returns no rows. For the window between that read and River completing the job, `ScheduleArgs` inserts `EventArgs` for every runnable connection with an unhandled row; unique args coalesce. `Resume` inserts `EventArgs` too. The same rule holds for crawls: `CrawlArgs.work`, about to return `Done`, returns `More` instead when `requested_at` is later than this run's start, and the schedule inserts `CrawlArgs` when `requested_at` is later than the last crawl's start. `Retries` never returns an `event:` row. The watchdog deletes handled rows older than 7 days, at most 1,000 per tick.

- [ ] **Step 1: Write the failing tests:**
  - `TestEventDrainInOrder`: keys k1, k2, k3 → `HandleEvent` order k1, k2, k3; all handled.
  - `TestEventStoredMidDrainHandledSameRun`: a hook stores k2 while k1 is handled → both handled in one job (via `More`).
  - `TestEventStoredWhileDrainFinishesIsHandled` (Postgres): an `export_test.go` hook after the empty read calls `ReceiveEvents` for k9; the insert result is a skipped duplicate; the job completes with k9 unhandled; one `ScheduleArgs` run, then a drain → k9 handled.
  - `TestPausedConnectionKeepsEventsAndDrainsOnResume`: pause; deliver 3; drain → `HandleEvent` not called; `Resume` → a `bridge_event` job exists; drain → 3 handled in order.
  - `TestPoisonEventBecomesFailure`: `HandleEvent` fails k1 always → after the fifth run a `bridge_failures` row `event:k1` exists, k1 handled, k2 handled; `k.Retries()` does not contain it.
  - `TestHandleEventCannotWriteRecords`: `Records().PutDocument` inside `HandleEvent` → `ErrWrongLane`; `Spaces().Create` → `ErrWrongLane`.
  - `TestRequestCrawlInsertsCrawl`: `HandleEvent` calls `RequestCrawl` → one `bridge_crawl` job; from a content-lane kit → `ErrWrongLane`; without `IncrementalCrawler` → `ErrNoIncrementalCrawl`.
  - `TestRequestCrawlWhileCrawlRunning`: `CrawlChanges` blocks on a channel; meanwhile an event calls `RequestCrawl`; release; that run returns `Done` but the job snoozes; `CrawlChanges` runs a second time; `last_crawl_at` is stamped by the second run only.
  - `TestEventNeverStampsAccessSynced`; `TestEventDrainFenced` (lease lost before marking → `handled_at` stays NULL); `TestWatchdogDeletesOldHandledEvents` (handled 8 days ago deleted; 6 days kept; unhandled 30 days kept; 1,500 old → 1,000 deleted per tick).
- [ ] **Step 2: Run** `go test -count=1 ./internal/bridge/ -run 'Event|RequestCrawl|Poison|Watchdog|Paused'` in both dialects. Expected: FAIL.
- [ ] **Step 3: Implement**; migration `bridge_runs_requested_at`.
- [ ] **Step 4: Run** `go test -count=1 ./internal/bridge/...` in both dialects; migration check. Expected: PASS.
- [ ] **Step 5: Commit** `bridge: drain events in the access lane; request crawls`.

### Task 8: The events endpoint and wiring

**Files:**
- Create: `internal/pearserver/bridge_events.go`, `bridge_events_test.go`.
- Modify: `internal/pearserver/routes.go`, `cmd/pear/components.go`, `cmd/pear/pear_test.go`.

**Interfaces:**
- Consumes: Task 6 `Host.ReceiveEvents`, `MaxEventBody`, `WithPublicURL`; phase 2's `PearServer.bridge` field and the pearserver testutil `WithBridge` option.
- Produces: `const BridgeEventsPath = "/bridge/events/{source}/{connectionID}"`; `func (p *PearServer) BridgeEvents(w http.ResponseWriter, r *http.Request)`.

The handler is outside `/xrpc` and has no auth middleware. It accepts `POST` only. It returns `404` when `p.bridge` is nil. Over `MaxEventBody` (via `http.MaxBytesReader`) it returns `413`. Otherwise it writes `EventResponse` as given, setting `Retry-After` in whole seconds when `RetryAfter > 0`. It never logs the body or headers. Wiring: `bridge.WithPublicURL("https://"+domain)` where pear builds the host.

- [ ] **Step 1: Write the failing tests:** `TestBridgeEventsEndpoint` (testutil server with the reference connector): good signature → `200` and a row; bad → `401`; unknown id → `401` with a body byte-identical to the bad-signature one; 2 MiB body → `413`; challenge → `200` with its content type and body; `GET` → `405`; captured logs lack `"PAYLOAD-MARK"`. `TestPearRoutesBridgeEvents` (SQLite startup path, as `pear_test.go` does for other routes): `POST /bridge/events/fake/<random id>` → `401`.
- [ ] **Step 2: Run** `go test -count=1 ./internal/pearserver/ -run BridgeEvents` and `go test -count=1 ./cmd/pear/ -run TestPearRoutesBridgeEvents`. Expected: FAIL (404).
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** both. Expected: PASS.
- [ ] **Step 5: Commit** `pearserver: bridge events endpoint`.

### Task 9: Close after N hours without an access sync (S5)

**Files:**
- Create: `internal/bridge/close_after.go`, `close_after_test.go`.
- Modify: `internal/bridge/jobs.go` (watchdog; access stamp), `internal/bridge/models.go` (`bridge_runs.stale_closed_at`); migration `bridge_runs_stale_closed_at`.

**Interfaces:**
- Consumes (phase 1): `bridge_connections.close_after_hours`; the access `bridge_runs` row with `access_synced_at` stamped at the **start** of a `Done`, non-partial run; `EnabledAt`; the one host function that recomputes every space's closed flag from connection and space state through `access.SetClosed` (called `syncClosed(ctx, tx, id)` here); `WatchdogArgs`.
- Produces:

```go
func (h *Host) SetCloseAfter(ctx context.Context, group syntax.DID, id ConnectionID, hours int) error // 0 off; 1..720; other group → ErrConnectionNotFound
var ErrBadCloseAfter error
```

Rules:
- A connection is stale-closed while `stale_closed_at` is set; `syncClosed` treats it like paused: every space projects only its authority.
- **Close**: the watchdog, for each enabled, unpaused connection with `close_after_hours > 0`, locks the access `bridge_runs` row `FOR UPDATE`. It re-checks that `coalesce(access_synced_at, EnabledAt)` is older than `now - hours`, sets `stale_closed_at`, and calls `syncClosed`, all in one transaction.
- **Reopen**: the access stamp, in its transaction, takes the same row lock. When the run started after `now - hours`, it clears `stale_closed_at` and calls `syncClosed`. A run that started before the threshold stamps but does not reopen. A space that never had an audience stays closed (phase 1's new-space rule).
- `SetCloseAfter(…, 0)` clears `stale_closed_at` and calls `syncClosed` in its transaction. A shorter time takes effect at the next watchdog tick.

- [ ] **Step 1: Write the failing tests** (assert through `access.Queries.Check`; ana is a reader, the group DID is the authority):
  - `TestCloseAfterOffByDefault`: last sync 30 days ago; watchdog → ana reads.
  - `TestCloseAfterClosesStaleConnection`: hours 2, last sync 3 h ago → ana does not read, the authority does.
  - `TestCloseAfterReopensAfterGoodSync`: then a `Done` sync → ana reads.
  - `TestCloseAfterPartialSyncDoesNotReopen`; `TestCloseAfterOldRunDoesNotReopen` (run started 3 h ago, finishes after the close → still closed).
  - `TestCloseAfterKeepsNewSpaceClosed`: a space created but never given an audience stays closed after reopening.
  - `TestCloseAfterNeverSyncedUsesEnabledAt`: enabled 1 h ago, hours 2 → open.
  - `TestSetCloseAfter`: other group → `ErrConnectionNotFound`; 721 and -1 → `ErrBadCloseAfter`; 0 on a closed connection → ana reads.
  - `TestCloseAfterWatchdogRacesSync` (Postgres): 20 rounds of a watchdog tick racing a fresh sync's stamp → ana reads at the end of every round.
- [ ] **Step 2: Run** `go test -count=1 ./internal/bridge/ -run CloseAfter` in both dialects. Expected: FAIL.
- [ ] **Step 3: Implement**; migration `bridge_runs_stale_closed_at`.
- [ ] **Step 4: Run** `go test -count=1 ./internal/bridge/...` in both dialects; migration check. Expected: PASS.
- [ ] **Step 5: Commit** `bridge: close a connection's spaces after N hours without a sync`.

### Task 10: Push in the conformance suite

**Files:**
- Modify: `internal/bridge/bridgetest/source.go` (event log), `connector.go` (reference connector push), `conformance.go`, `conformance_test.go`.

**Interfaces:**
- Consumes: phase 1 `Harness`, `Suite`, `Suite.Drain(kinds ...string)`, `RunConformance`, `Subtests()`, the reference connector with full and incremental paths; Tasks 6-7.
- Produces:

```go
type PushHarness interface {
    Harness
    DeliverEvents(on bool)                  // while on, source changes queue deliveries
    PendingDeliveries() [][]byte            // queued request bodies, oldest first; taking them empties the queue
    Sign(body, secret []byte) http.Header   // headers that make VerifyEvent accept body
}
func (s *Suite) Deliver(bodies ...[]byte)  // SetWebhookSecret once, then Host.ReceiveEvents with httptest.NewRequest
```

Reference connector: `VerifyEvent` checks `X-Fake-Signature: sha256=<HMACSHA256Hex(secret, body)>` with `SignatureEqual` and answers `{"challenge":x}`; each delivery carries one event `{key: seq, kind: "room.members" | "item", room}`. `HandleEvent` for `room.members` re-reads that room's members from the fake source and calls `SetAudience` through the same per-room function `SyncAccess` uses. For `item` it records the room under a state key and calls `k.RequestCrawl`; `CrawlChanges` reads and clears that key. The source appends a delivery on `AddScope`, `SetScopeMembers`, `RemoveScope`, `AddItem`, `MoveItem`, `RemoveItem` while delivery is on (finding 182, D53).

`RunConformance` with a `PushHarness` runs every subtest a second time with delivery on, where `Suite.Sync` first delivers pending bodies and drains `bridge_event` and `bridge_crawl`. It also adds:

| Subtest | Script | Assert |
| --- | --- | --- |
| `EventRevokesBeforePoll` | ana, bo on a scope; sync; delivery on; drop bo; deliver; drain `bridge_event` only | bo cannot read; ana reads; `access_synced_at` unchanged |
| `DroppedEventsConverge` | ana, bo; sync; delivery off; drop bo; drain `bridge_event` | bo still reads; after `Sync` bo cannot |
| `ReplayedAndReorderedEventsAreHarmless` | ana; sync; queue add bo, remove bo, add cy; deliver all twice in reverse order; drain; sync | after drain and after sync: ana and cy read, bo does not; one inbox row per key; the second sync changes no grant |
| `EventItemReachesContent` | sync; delivery on; add item i1; deliver; drain `bridge_event`, `bridge_crawl` | i1 is stored in its scope's space |

- [ ] **Step 1: Write** the harness surface and the four subtests; run `go test -count=1 ./internal/bridge/bridgetest/`. Expected: FAIL (the reference connector has no push).
- [ ] **Step 2: Implement** the reference connector's push and the source's delivery log.
- [ ] **Step 3: Run** in both dialects. Expected: every subtest PASS, both passes.
- [ ] **Step 4: Prove the suite bites:** extend `TestConformanceCatchesBadConnectors` with one variant whose `HandleEvent` ignores `room.members` (must fail `EventRevokesBeforePoll`), one that applies the event's member delta without re-reading (must fail `ReplayedAndReorderedEventsAreHarmless`), and one whose `item` handling skips `RequestCrawl` (must fail `EventItemReachesContent`).
- [ ] **Step 5: Run** `go test -count=1 ./internal/... ./cmd/pear/` in both dialects (Docker-only tests excluded per ENV.md), `golangci-lint run ./internal/bridge/... ./internal/pearserver/... ./cmd/pear/...`. Expected: PASS, 0 issues.
- [ ] **Step 6: Commit** `bridge: push conformance`.

---

## Carried to later phases

- **Phase 4 (Slack):** Slack classifier rules (HTTP 200 `ok:false`), tiers as `LimitPolicy`s, the signing secret through `SetWebhookSecret` with a 5-minute timestamp window in its `VerifyEvent`, deletes and edits handed to `CrawlChanges` through `k.State` (Task 7), admin endpoints for webhook secret, close-after, settings form and health (resolve the connection from the caller's group, finding 310).
- **Phase 5 (GitHub):** `X-Hub-Signature-256` via `SignatureEqual`; payloads over 1 MiB are refused with 413 and left to polling; REST and GraphQL policies.
- **Phase 6:** `Subscriber`; push-aware cadence. **Phase 7:** `Streamer` (stream kits persist rotated tokens only through `Credentials.Refresh`, finding 286). Targeted runs stay deferred.
