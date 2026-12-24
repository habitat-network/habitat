# Credential Store Phase 1 (Core) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build `internal/credentials`, the one store for third-party credentials in pear, usable in process: providers as code, encrypted connections, grants, refresh, an authorizing transport, token export, webhook verification and audit.

**Architecture:** A `Store` over pear's GORM database owns persistence, encryption, the refresh lease, grant checks and audit. Sources plug in as Go `Provider` values held in a `Registry`; the store detects optional interfaces on them. Consumers never see a credential: they get an `http.RoundTripper`, a short-lived token, or a yes/no on a webhook signature, each gated by a grant.

**Tech Stack:** Go, GORM (Postgres and SQLite), Atlas/goose migrations, River jobs (`internal/jobs`), Tink (`github.com/tink-crypto/tink-go/v2`), `golang.org/x/oauth2`, `fxamacker/cbor`, testify.

**Spec:** `docs/superpowers/specs/2026-12-16-credential-store-design.md`. Read it first. This plan covers "Rollout" item 1 only. No XRPC methods, lexicons, HTTP routes or UI: those are phases 2 to 4.

## Global Constraints

- Works on both Postgres and SQLite. No `SELECT ... FOR UPDATE`, no advisory locks, no dialect-specific SQL.
- No method of `Store` returns a refresh token, client secret, API key, webhook secret or `IntegrationSecret`. Listing and get types carry `HasCredential bool` only.
- Secrets are never logged and never put in an error string.
- Every access check lives inside `Store` entry points (`Transport`, `AccessToken`, `VerifyWebhook`), never in callers.
- Encryption is Tink's AEAD over a keyset of XChaCha20-Poly1305 keys with Tink's standard output prefix (which carries the key ID). No hand-written ciphertext format. Associated data is `<table>|<row id>|<column>`. Stored form is base64url of the Tink ciphertext.
- The keyset is its own flag, `credential_keyset`. The existing `pds_cred_encrypt_key` is not used by this package; the old stores keep it until phases 2 and 3 move their data.
- Internal consumer IDs are exactly `pear:mcp-gateway` and `pear:llm-gateway`.
- Refresh margin default is five minutes. OAuth flow state TTL is ten minutes, consumed once.
- Audit retention default is 90 days.
- Schema changes go through GORM models plus `moon run pear:migration-diff -- <name>` for both dialects (`cmd/pear/migrations/README.md`).
- Tests use `internal/db/testutil.NewDB(t, credentials.Models())` and `internal/keyval/testutil.NewEncrypted(t)`. Follow the `go-tdd` skill in this repo.
- `credtest` imports `credentials`, so tests that use `FakeProvider` are in package `credentials_test`. Unexported functions those tests name (`loadSource`, `insertConnection`, `authorize`, `fresh`) are exposed through `internal/credentials/export_test.go`.
- Verify each task with `go test ./internal/credentials/... ./internal/encrypt/...` and `golangci-lint run ./internal/credentials/... ./internal/encrypt/...`.

## Review Focus

1. Two pear instances refresh the same connection at once with a rotating refresh token: exactly one calls the source, and the other returns the new token (Task 6).
2. A caller sends `Authorization` or a URL on another host through the transport: refused, and nothing is sent to the source (Task 7).
3. A source redirects to another host: not followed, the credential is not sent there (Task 7).
4. A ciphertext copied from one row or column to another: fails to open (Tasks 1, 3).
5. A member leaves the org while their connection is in use by `pear:mcp-gateway`: the next use is denied and recorded (Task 5).

## File Structure

| File                                            | Responsibility                                                                          |
| ----------------------------------------------- | --------------------------------------------------------------------------------------- |
| `internal/encrypt/sealer.go`                    | Tink keyset wrapper: seal and open with associated data, keyset generation and rotation |
| `internal/credentials/doc.go`                   | Package comment summarising the spec                                                    |
| `internal/credentials/provider.go`              | `Provider`, optional interfaces, `Credential`, `Params`, `HostRule`, `Registry`         |
| `internal/credentials/models.go`                | GORM rows and `Models()`                                                                |
| `internal/credentials/store.go`                 | `Store`, `NewStore`, options, integrations and connections CRUD                         |
| `internal/credentials/connect.go`               | Form and redirect connect flows                                                         |
| `internal/credentials/grants.go`                | Grants and the access check                                                             |
| `internal/credentials/events.go`                | Audit events: write, buffer, list, prune                                                |
| `internal/credentials/refresh.go`               | Lease and refresh                                                                       |
| `internal/credentials/use.go`                   | `Transport`, `AccessToken`, `VerifyWebhook`                                             |
| `internal/credentials/jobs.go`                  | River workers: idle refresh, re-encrypt, prune                                          |
| `internal/credentials/helpers/`                 | `OAuth2`, `APIKey`, `Basic`, `HMACWebhook`                                              |
| `internal/credentials/providers/genericapikey/` | The admin-configurable API key provider                                                 |
| `internal/credentials/credtest/`                | `FakeProvider` for tests here and in later phases                                       |

`MCPOAuth` and the `mcp` provider are phase 2: they are lifted out of `internal/mcpgateway/oauth.go` when the gateway moves.

---

### Task 1: Sealer on Tink

**Files:**

- Create: `internal/encrypt/sealer.go`
- Modify: `go.mod`, `go.sum` (`go get github.com/tink-crypto/tink-go/v2@v2.9.0`), `cmd/keygen/main.go`
- Test: `internal/encrypt/sealer_test.go`

**Interfaces:**

- Consumes from Tink v2.9.0: `aead.New(*keyset.Handle) (tink.AEAD, error)`, `aead.XChaCha20Poly1305KeyTemplate()`, `tink.AEAD.Encrypt(plaintext, associatedData)` / `Decrypt`, `insecurecleartextkeyset.Read(keyset.NewJSONReader(r))` / `Write`, `keyset.NewManager()` / `NewManagerFromHandle`, `Manager.Add`, `Manager.SetPrimary`, `Handle.KeysetInfo().PrimaryKeyId`.
- Produces:
  ```go
  type Sealer struct{ /* unexported */ }
  func NewSealer(keysetJSON []byte) (*Sealer, error) // cleartext Tink JSON keyset; rejects a keyset with any key that is not XChaCha20-Poly1305 with the TINK output prefix
  func (s *Sealer) Seal(aad string, v any) (string, error) // CBOR-encode v, Encrypt, base64url (no padding)
  func (s *Sealer) Open(aad, token string, dst any) error
  func (s *Sealer) SealedWithPrimary(token string) bool // token's key ID (bytes 1..5 of the ciphertext, big-endian) equals the primary key ID
  func GenerateKeyset() ([]byte, error)                 // one key, primary
  func RotateKeyset(keysetJSON []byte) ([]byte, error)  // adds a key and makes it primary; old keys stay enabled
  func TestSealer(t testing.TB) *Sealer                 // fresh keyset, for other packages' tests
  ```
- `cmd/keygen`: `keygen -keyset` prints base64 of `GenerateKeyset()`; `keygen -rotate-keyset <base64>` prints base64 of `RotateKeyset`.

- [ ] **Step 1: Write failing tests** in `sealer_test.go`:
  - `TestSealerRoundTrip`: seal `map[string]string{"a":"b"}` with aad `t|1|c`, open with the same aad, equal.
  - `TestSealerWrongAAD`: open with aad `t|2|c` returns an error.
  - `TestSealerOpensAfterRotation`: seal with keyset K; `RotateKeyset(K)` gives K2; a sealer on K2 opens the token, `SealedWithPrimary` is false for it and true for a token it seals itself.
  - `TestSealerUnknownKey`: a sealer on an unrelated keyset fails to open.
  - `TestNewSealerRejects`: empty input, invalid JSON, a keyset made from `aead.AES256GCMKeyTemplate()`.
- [ ] **Step 2: Run** `go test ./internal/encrypt/ -run Sealer` — expect compile failure.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** — expect PASS.
- [ ] **Step 5: Commit** `encrypt: add tink-backed sealer with rotation`.

---

### Task 2: Provider interfaces, registry, fake provider

**Files:**

- Create: `internal/credentials/doc.go`, `internal/credentials/provider.go`, `internal/credentials/credtest/fake.go`
- Test: `internal/credentials/provider_test.go`

**Interfaces:**

- Produces (in `provider.go`); the optional interfaces are exactly those in the spec's "Providers are code", with these concrete types:
  ```go
  type ProviderID string
  type Params map[string]string            // non-secret, stored as JSON
  type IntegrationSecret []byte            // provider-defined, opaque to the store
  type Credential struct {
      Data            []byte    // provider-defined, opaque to the store
      ExpiresAt       time.Time // access token expiry; zero means it does not expire
      SecretExpiresAt time.Time // long-lived secret expiry; zero means none
  }
  type HostRule string // "api.example.com", or "*.example.com" matching exactly one label
  func (r HostRule) Matches(host string) bool // case-insensitive, port stripped

  type Source struct { // what every provider call receives
      Credential  Credential
      Params      Params
      Integration IntegrationConfig
  }
  type IntegrationConfig struct {
      ClientID string
      Scopes   []string
      Secret   IntegrationSecret
      Config   Params // non-secret provider settings, e.g. header name
  }

  type Provider interface {
      ID() ProviderID
      Hosts(params Params, config Params) ([]HostRule, error)
      Authorize(req *http.Request, src Source) error
  }
  type RedirectConnector interface {
      Begin(ctx context.Context, in BeginInput) (redirectURL string, flow []byte, err error)
      Complete(ctx context.Context, in CompleteInput) (Credential, Params, error)
  }
  type BeginInput struct{ State, RedirectURI string; Params Params; Integration IntegrationConfig }
  type CompleteInput struct{ Flow []byte; RedirectURI string; Callback url.Values; Params Params; Integration IntegrationConfig; Client *http.Client }
  type Field struct{ Name, Label string; Secret, Optional bool }
  type FormConnector interface {
      Fields() []Field
      Submit(ctx context.Context, values map[string]string, integration IntegrationConfig) (Credential, Params, error)
  }
  type TLSConfigurer interface { TLSConfig(src Source) (*tls.Config, error) }
  type Refresher interface { Refresh(ctx context.Context, client *http.Client, src Source) (Credential, error) }
  type TokenExporter interface { AccessToken(ctx context.Context, src Source) (token, tokenType string, expiresAt time.Time, err error) }
  type WebhookVerifier interface { VerifyWebhook(src Source, body []byte, headers http.Header) error }
  type ConnectHook interface { AfterConnect(ctx context.Context, client *http.Client, params Params) (Params, error) }
  type Disconnecter interface { BeforeDelete(ctx context.Context, client *http.Client, src Source) error }

  var ErrReauthRequired = errors.New("credentials: reauthorization required") // a Refresher returns this (wrapped) on invalid_grant
  var ErrInvalidSignature = errors.New("credentials: invalid webhook signature")

  type Registry struct{ /* unexported */ }
  func NewRegistry(providers ...Provider) (*Registry, error) // duplicate or empty ID is an error
  func (r *Registry) Get(id ProviderID) (Provider, bool)
  ```
- Produces (in `credtest/fake.go`): `type FakeProvider struct` with exported fields to script each method (`Host string`, `RefreshFunc func(Source) (Credential, error)`, `RefreshCalls atomic.Int64`, `Exports bool`, `WebhookSecretOK bool`) and `func NewFake(id credentials.ProviderID, host string) *FakeProvider`. It implements every optional interface; `Authorize` sets `Authorization: Bearer <string(Credential.Data)>`.

- [ ] **Step 1: Write failing tests**: `TestHostRuleMatches` (table: exact match; `*.example.com` matches `a.example.com`, not `a.b.example.com`, not `example.com`, not `evilexample.com`; port stripped; case-insensitive) and `TestRegistryRejectsDuplicate`.
- [ ] **Step 2: Run** — expect compile failure.
- [ ] **Step 3: Implement.** `doc.go` is a package comment of at most 30 lines naming the spec.
- [ ] **Step 4: Run** — PASS.
- [ ] **Step 5: Commit** `credentials: provider interfaces and registry`.

---

### Task 3: Models, store, integrations and connections

**Files:**

- Create: `internal/credentials/models.go`, `internal/credentials/store.go`
- Modify: `cmd/pear/migrations/models.go` (add `credentials.Models()`), generated SQL under `cmd/pear/migrations/{postgres,sqlite}/`
- Test: `internal/credentials/store_test.go`

**Interfaces:**

- Consumes: `encrypt.Sealer` (Task 1), `Registry` (Task 2).
- Produces tables (all IDs are `uuid.NewString()`):
  - `credential_integrations`: `id` PK, `org_did`, `provider`, `name`, `client_id`, `scopes` (JSON), `config` (JSON), `secret_enc`, timestamps. Unique `(org_did, name)`.
  - `credential_connections`: `id` PK, `org_did` (indexed), `member_did` (empty for an org connection), `provider`, `integration_id` (may be empty), `name`, `params` (JSON), `credential_enc`, `status`, `expires_at` (nullable), `secret_expires_at` (nullable), `last_used_at` (nullable), `last_refresh_error`, `refresh_failures` int, `lease_owner`, `lease_until` (nullable), timestamps. Unique `(org_did, member_did, name)`.
  - `credential_grants`: PK `(connection_id, consumer)`, `actions` (JSON list), `granted_by`, `created_at`.
  - `credential_events`: `id` PK, `at` (indexed), `org_did` (indexed), `connection_id`, `consumer`, `actor_did`, `action`, `outcome`, `method`, `host`, `path`, `detail`.
- Produces:

  ```go
  type ConnectionID string
  type IntegrationID string
  type Status string
  const ( StatusActive Status = "active"; StatusNeedsReauth Status = "needs_reauth"; StatusRevoked Status = "revoked" )

  type Integration struct { ID IntegrationID; Org syntax.DID; Provider ProviderID; Name, ClientID string; Scopes []string; Config Params; HasSecret bool }
  type NewIntegration struct { Provider ProviderID; Name, ClientID string; Scopes []string; Config Params; Secret IntegrationSecret }
  type Connection struct { ID ConnectionID; Org, Member syntax.DID; Provider ProviderID; Integration IntegrationID; Name string; Params Params; Status Status; HasCredential bool; ExpiresAt, SecretExpiresAt, LastUsedAt time.Time; LastRefreshError string }

  func Models() []any
  func NewStore(db *gorm.DB, sealer *encrypt.Sealer, flows keyval.EncryptedStore, reg *Registry, opts ...Option) (*Store, error)
  func WithMembership(m Membership) Option        // interface{ IsMember(ctx, org, did syntax.DID) (bool, error) }; atgrp.Store satisfies it
  func WithConsumerStatus(c ConsumerStatus) Option // interface{ Paused(ctx, org syntax.DID, consumer ConsumerID) (bool, error) }; default never paused
  func WithHTTPClients(public, private *http.Client) Option // defaults httpx.NewPublicClient(), httpx.NewClient()
  func WithClock(now func() time.Time) Option
  func WithPresets(p map[ProviderID]IntegrationConfig) Option // pear's own apps, from flags

  func (s *Store) PutIntegration(ctx context.Context, org syntax.DID, in NewIntegration) (Integration, error) // upsert by name; empty Secret keeps the stored one
  func (s *Store) DeleteIntegration(ctx context.Context, org syntax.DID, id IntegrationID) error               // ErrIntegrationInUse if a connection references it
  func (s *Store) ListIntegrations(ctx context.Context, org syntax.DID) ([]Integration, error)
  func (s *Store) GetConnection(ctx context.Context, org syntax.DID, id ConnectionID) (Connection, error)
  func (s *Store) ListConnections(ctx context.Context, org syntax.DID, member syntax.DID) ([]Connection, error) // member "" lists org connections
  func (s *Store) DeleteConnection(ctx context.Context, org syntax.DID, id ConnectionID) error                  // runs Disconnecter best-effort, deletes grants, records "disconnect"
  var ErrNotFound, ErrIntegrationInUse, ErrUnknownProvider, ErrNameTaken error
  ```

  Unexported, used by later tasks: `(s *Store) loadSource(ctx, row connectionRow) (Provider, Source, error)` (decrypts credential and integration, falls back to a preset when `integration_id` is empty) and `(s *Store) saveCredential(tx *gorm.DB, id ConnectionID, c Credential) error`. Associated data is `credential_connections|<id>|credential_enc` and `credential_integrations|<id>|secret_enc`.

- [ ] **Step 1: Write failing tests**: `TestPutIntegrationHidesSecret` (returned and listed values have `HasSecret` true; the raw row's `secret_enc` is non-empty and does not contain the plaintext); `TestPutIntegrationKeepsSecretWhenEmpty`; `TestIntegrationUnknownProvider` → `ErrUnknownProvider`; `TestConnectionOrgIsolation` (a connection of org A is `ErrNotFound` for org B); `TestCiphertextBoundToRow` (copy `credential_enc` from one connection row to another with raw SQL, then `loadSource` on the second fails); `TestDeleteIntegrationInUse`.
- [ ] **Step 2: Run** — expect failure.
- [ ] **Step 3: Implement.** Insert connection rows in tests through an unexported `insertConnection` helper that Task 4 will also use.
- [ ] **Step 4: Run** — PASS.
- [ ] **Step 5: Generate migrations**: add `credentials.Models()` to `cmd/pear/migrations/models.go`, run `moon run pear:migration-diff -- credential_store`, then `go test ./cmd/pear/...`. Expect two new SQL files and PASS.
- [ ] **Step 6: Commit** `credentials: models, integrations and connections`.

---

### Task 4: Connecting an account

**Files:**

- Create: `internal/credentials/connect.go`
- Test: `internal/credentials/connect_test.go`

**Interfaces:**

- Consumes: Task 3 store; `keyval.EncryptedStore` (`PutEncrypted`, `ConsumeEncrypted`).
- Produces:
  ```go
  type ConnectInput struct {
      Org, Member syntax.DID      // Member "" for an org connection
      Provider    ProviderID
      Integration IntegrationID   // "" uses the provider's preset
      Name        string
      Params      Params
      Reconnect   ConnectionID    // non-empty: replace the credential on this connection, keep its grants
      Actor       syntax.DID
  }
  func (s *Store) ConnectWithForm(ctx context.Context, in ConnectInput, values map[string]string) (Connection, error)
  func (s *Store) StartConnection(ctx context.Context, in ConnectInput, redirectURI string) (authURL string, err error)
  func (s *Store) CompleteConnection(ctx context.Context, state string, callback url.Values) (Connection, error)
  var ErrFlowNotFound, ErrNotSupported, ErrHostChanged error
  ```
- Behaviour the tests pin:
  - State is 32 random bytes, base64url. Flow record (the `ConnectInput`, `redirectURI` and the provider's flow bytes) is stored in keyval namespace `credential_flows` for ten minutes and read with `ConsumeEncrypted`.
  - After the provider returns a credential, `Hosts(params, config)` must succeed and return at least one rule, or the connection is not saved.
  - `ConnectHook.AfterConnect` runs with a client built as in Task 7; its returned params replace the stored ones.
  - A member connection is granted to `pear:mcp-gateway` with action `proxy` on creation (call Task 5's `Grant`; until Task 5 lands, write the grant row directly and switch over there).
  - Reconnect: the provider and integration must equal the existing row's, and the new `Hosts` must equal the old, else `ErrHostChanged`. Status returns to `active`, failure counters reset.
  - Records event `connect` or `reconnect` (Task 5 adds the recorder; until then leave a call to an unexported `s.record` that Task 5 fills in).

- [ ] **Step 1: Write failing tests**: `TestConnectWithFormStoresEncrypted`; `TestConnectWithFormUnsupported` (provider without `FormConnector` → `ErrNotSupported`); `TestRedirectFlowRoundTrip` (start, then complete with the state → connection `active`); `TestStateConsumedOnce` (second complete → `ErrFlowNotFound`); `TestStateExpires` (advance the clock 11 minutes → `ErrFlowNotFound`); `TestMemberConnectionGrantedToGateway`; `TestReconnectKeepsGrants`; `TestReconnectHostChanged`; `TestAfterConnectParamsSaved`.
- [ ] **Step 2: Run** — expect failure.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** — PASS.
- [ ] **Step 5: Commit** `credentials: form and redirect connect flows`.

---

### Task 5: Grants, access check and audit

**Files:**

- Create: `internal/credentials/grants.go`, `internal/credentials/events.go`
- Modify: `internal/credentials/connect.go` (use `Grant` and `record`)
- Test: `internal/credentials/grants_test.go`, `internal/credentials/events_test.go`

**Interfaces:**

- Produces:
  ```go
  type ConsumerID string
  const ( ConsumerMCPGateway ConsumerID = "pear:mcp-gateway"; ConsumerLLMGateway ConsumerID = "pear:llm-gateway" )
  func (c ConsumerID) Internal() bool // has prefix "pear:"
  type Action string
  const ( ActionProxy Action = "proxy"; ActionToken Action = "token"; ActionVerify Action = "verify" )

  type Grant struct { Connection ConnectionID; Consumer ConsumerID; Actions []Action; GrantedBy syntax.DID; CreatedAt time.Time }
  func (s *Store) Grant(ctx context.Context, org syntax.DID, conn ConnectionID, consumer ConsumerID, actions []Action, by syntax.DID) error // replaces the action set
  func (s *Store) Revoke(ctx context.Context, org syntax.DID, conn ConnectionID, consumer ConsumerID, by syntax.DID) error
  func (s *Store) ListGrants(ctx context.Context, org syntax.DID, conn ConnectionID) ([]Grant, error)

  type Use struct { Org syntax.DID; Connection ConnectionID; Consumer ConsumerID; Actor syntax.DID }
  var ErrDenied = errors.New("credentials: denied")
  // unexported: (s *Store) authorize(ctx, u Use, a Action) (connectionRow, error)

  type Event struct { At time.Time; Org syntax.DID; Connection ConnectionID; Consumer ConsumerID; Actor syntax.DID; Action, Outcome, Method, Host, Path, Detail string }
  func (s *Store) ListEvents(ctx context.Context, org syntax.DID, conn ConnectionID, limit int, before time.Time) ([]Event, error)
  func (s *Store) Flush(ctx context.Context) error // writes buffered events; called on shutdown and by tests
  func (s *Store) PruneEvents(ctx context.Context, olderThan time.Duration) (int64, error)
  ```
- Rules the tests pin:
  - `Grant` rejects `ActionToken` unless the provider implements `TokenExporter` (`ErrNotSupported`), `ActionVerify` unless it implements `WebhookVerifier`, a member connection for a non-internal consumer (`ErrDenied`), and an empty action list.
  - `authorize` denies, in this order, with `Detail` naming the reason: connection not in `u.Org` (`not_found`), no grant or action missing (`no_grant`), status not `active` (`inactive`), consumer paused (`paused`), member connection whose member is no longer in the org (`not_member`). Every denial returns `ErrDenied` wrapped and records outcome `denied`.
  - Outcomes are `ok`, `denied`, `error`. Actions recorded: `proxy`, `token`, `verify`, `connect`, `reconnect`, `disconnect`, `grant`, `revoke`, `refresh_failed`.
  - Events with outcome `ok` and action `proxy` from an internal consumer are buffered (flush at 100 events or every five seconds, by a goroutine started in `NewStore` and stopped by `Store.Close`); everything else is written before the call returns.
  - `path` is stored without query string.

- [ ] **Step 1: Write failing tests**: one per rule above (`TestGrantTokenNeedsExporter`, `TestGrantMemberConnectionExternalDenied`, `TestAuthorizeNoGrant`, `TestAuthorizeActionMissing`, `TestAuthorizeInactive`, `TestAuthorizePaused`, `TestAuthorizeMemberLeft`, `TestAuthorizeOtherOrg`), plus `TestDenialRecordedSynchronously`, `TestInternalProxyEventsBuffered` (not listed before `Flush`, listed after), `TestRevokeEndsAccess`, `TestPruneEvents`, `TestEventPathHasNoQuery`.
- [ ] **Step 2: Run** — expect failure.
- [ ] **Step 3: Implement**, and replace Task 4's placeholders.
- [ ] **Step 4: Run** the whole package — PASS.
- [ ] **Step 5: Commit** `credentials: grants, access check and audit events`.

---

### Task 6: Refresh

**Files:**

- Create: `internal/credentials/refresh.go`
- Test: `internal/credentials/refresh_test.go`

**Interfaces:**

- Consumes: `loadSource`, `saveCredential` (Task 3), `record` (Task 5).
- Produces:
  ```go
  func WithRefreshMargin(d time.Duration) Option // default 5 * time.Minute
  // unexported: (s *Store) fresh(ctx context.Context, row connectionRow, force bool) (Provider, Source, error)
  ```
- Algorithm (the tests do not fully determine it):
  1. If the provider is not a `Refresher`, or `ExpiresAt` is zero, or it is further away than the margin and `force` is false: return `loadSource`.
  2. `singleflight.Group.Do(connectionID)`.
  3. Take the lease: `UPDATE credential_connections SET lease_owner = ?, lease_until = now+30s WHERE id = ? AND (lease_until IS NULL OR lease_until < now)`. `lease_owner` is a UUID made once per `Store`.
  4. If no row was updated: poll the row every 200 ms for up to 15 s until its `updated_at` changes or the lease lapses, then go to 5 without refreshing unless the lease lapsed (then retry 3 once).
  5. Re-read the row. If it is now fresh (and `force` is false), return it.
  6. Call `Refresh` with `context.WithoutCancel(ctx)` and a 30 s timeout. On success `saveCredential`, zero `refresh_failures` and `last_refresh_error`, clear the lease.
  7. On an error wrapping `ErrReauthRequired`: status `needs_reauth`, record `refresh_failed`, clear the lease, return `ErrDenied` wrapped.
  8. On any other error: increment `refresh_failures`, store a secret-free `last_refresh_error`, clear the lease, record `refresh_failed`, return the error. If the old token has not yet expired, return it instead of the error.

- [ ] **Step 1: Write failing tests**: `TestFreshSkipsWhenNotDue`; `TestFreshRefreshesWithinMargin`; `TestConcurrentRefreshSingleCall` (two `Store` values over one database, ten goroutines each calling `fresh`: `FakeProvider.RefreshCalls` is 1 and all get the new credential); `TestLeaseLapsedIsRetaken` (set `lease_until` in the past with another owner → refresh proceeds); `TestInvalidGrantSetsNeedsReauth` (status changes, grants remain); `TestTransientFailureKeepsUsableToken`; `TestTransientFailureAfterExpiryErrors`; `TestRefreshErrorHasNoSecret` (the provider's error contains the refresh token; `LastRefreshError` does not).
- [ ] **Step 2: Run** — expect failure.
- [ ] **Step 3: Implement.** For `TestRefreshErrorHasNoSecret`, store only the error's type and, for `*oauth2.RetrieveError`, its `ErrorCode`.
- [ ] **Step 4: Run** with `-race -count=5` — PASS.
- [ ] **Step 5: Commit** `credentials: refresh with a cross-instance lease`.

---

### Task 7: Using a credential

**Files:**

- Create: `internal/credentials/use.go`
- Test: `internal/credentials/use_test.go`

**Interfaces:**

- Consumes: `authorize` (Task 5), `fresh` (Task 6).
- Produces:
  ```go
  func (s *Store) Transport(ctx context.Context, u Use) (http.RoundTripper, error) // authorizes ActionProxy once here and again on every RoundTrip
  type Token struct { AccessToken, TokenType string; ExpiresAt time.Time }
  func (s *Store) AccessToken(ctx context.Context, u Use) (Token, error)
  func (s *Store) VerifyWebhook(ctx context.Context, u Use, body []byte, headers http.Header) error // nil, ErrInvalidSignature, or ErrDenied
  var ErrHostNotAllowed, ErrHeaderNotAllowed error
  ```
- `RoundTrip` rules, in order:
  1. `authorize(u, ActionProxy)`; `fresh`.
  2. Scheme must be `https` unless the consumer is internal. Host must match a rule from `Hosts`, else `ErrHostNotAllowed`.
  3. Request headers `Authorization`, `Cookie`, `Proxy-Authorization` present → `ErrHeaderNotAllowed`.
  4. Clone the request; buffer the body (so `Authorize` may read it and the request can be replayed); call `Authorize` last.
  5. Send with the private client for internal consumers and the public client otherwise. If the provider is a `TLSConfigurer`, use a transport cloned from that client's with the returned `*tls.Config`, cached per connection ID and dropped when the credential changes.
  6. Redirects are not followed: the 3xx response is returned to the caller.
  7. On 401: `fresh(force=true)`, re-authorize a new clone, send once more.
  8. Delete `Set-Cookie` from the response.
  9. Record `proxy` with method, host and path; update `last_used_at` at most once a minute per connection.
- `AccessToken`: `authorize(u, ActionToken)`, `fresh`, call `TokenExporter`; a zero `expiresAt` is `ErrNotSupported`. Record `token`.
- `VerifyWebhook`: `authorize(u, ActionVerify)`, `loadSource`, call `WebhookVerifier`. Record `verify` with outcome `ok` or `denied`.

- [ ] **Step 1: Write failing tests** against an `httptest.NewTLSServer` whose host the `FakeProvider` allows (pass its client through `WithHTTPClients`): `TestTransportInjectsCredential`; `TestTransportRejectsOtherHost` (the server sees no request); `TestTransportRejectsCallerAuthorization` (also `Cookie`, `Proxy-Authorization`); `TestTransportDoesNotFollowRedirect` (server redirects to a second server; second server sees no request; caller gets the 302); `TestTransportRetriesOn401` (first response 401, `RefreshCalls` becomes 1, second request carries the new token); `TestTransportStripsSetCookie`; `TestTransportBodyVisibleToAuthorize` (provider hashes the body into a header; server checks it and receives the full body); `TestTransportRevokedMidUse` (revoke the grant after `Transport` returns → next `RoundTrip` is `ErrDenied`); `TestTransportTLSConfig` (server requires a client certificate; succeeds only when the provider supplies one); `TestExternalConsumerPrivateHostRefused` (default clients, `127.0.0.1` server, external consumer → `httpx.ErrNonPublicAddress`); `TestAccessTokenNeedsGrant`; `TestAccessTokenNonExpiringRefused`; `TestVerifyWebhook` (ok, bad signature → `ErrInvalidSignature`, no grant → `ErrDenied`).
- [ ] **Step 2: Run** — expect failure.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** with `-race` — PASS.
- [ ] **Step 5: Commit** `credentials: transport, token export and webhook verification`.

---

### Task 8: Helpers and the generic API key provider

**Files:**

- Create: `internal/credentials/helpers/oauth2.go`, `apikey.go`, `basic.go`, `hmac.go`, `internal/credentials/providers/genericapikey/provider.go`
- Test: one `_test.go` beside each

**Interfaces:**

- Consumes: the interfaces of Task 2.
- Produces (package `helpers`; each is a value a provider embeds):
  ```go
  type OAuth2 struct { AuthURL, TokenURL string; Scopes []string; AuthStyle oauth2.AuthStyle; AuthParams map[string]string; PKCE bool }
  // methods: Begin, Complete, Refresh, AccessToken, Authorize (sets "Authorization: <TokenType> <AccessToken>", default type Bearer)
  // Credential.Data is CBOR of OAuth2Token{AccessToken, TokenType, RefreshToken string}; ExpiresAt from the token response.
  // Refresh keeps the old refresh token when the response omits one, and wraps ErrReauthRequired when the error code is invalid_grant.
  type APIKey struct { Header, Format string } // Format contains "%s"; defaults "Authorization", "Bearer %s"
  // methods: Fields (one secret field "apiKey"), Submit, Authorize. Header and Format in IntegrationConfig.Config override the struct's.
  type Basic struct{} // Fields username, password; Authorize sets basic auth
  type HMACWebhook struct { Header, Prefix string; SecretField string } // SHA-256, hex, constant-time compare
  // VerifyWebhook reads the secret from the CBOR map in IntegrationConfig.Secret under SecretField; an empty secret never verifies.
  ```
- Produces (package `genericapikey`): `func New() credentials.Provider`, ID `generic-api-key`. Embeds `helpers.APIKey`. `Hosts` returns the single exact host from connection param `host`; `Submit` requires `host` to be a bare hostname (no scheme, path, port, wildcard or IP literal) and stores it in the returned params.

- [ ] **Step 1: Write failing tests**: `TestOAuth2CodeFlow` (against an `httptest` token endpoint: `Begin` URL carries state, scopes and a PKCE challenge when `PKCE`; `Complete` exchanges the code with the verifier); `TestOAuth2RefreshKeepsRefreshToken`; `TestOAuth2RefreshInvalidGrant` (`errors.Is(err, credentials.ErrReauthRequired)`); `TestOAuth2CompleteProviderError` (callback has `error=access_denied` → error, no token request); `TestAPIKeyAuthorizeDefaultsAndOverrides`; `TestBasicAuthorize`; `TestHMACWebhook` (valid `sha256=<hex>`; tampered body; empty secret never verifies; missing header); `TestGenericAPIKeyHostValidation` (table: `api.example.com` ok; `https://x`, `x/y`, `x:8443`, `*.x.com`, `10.0.0.1`, empty rejected).
- [ ] **Step 2: Run** — expect failure.
- [ ] **Step 3: Implement** on `golang.org/x/oauth2`, passing the supplied `*http.Client` through `oauth2.HTTPClient` in the context.
- [ ] **Step 4: Run** — PASS.
- [ ] **Step 5: Commit** `credentials: standard auth helpers and generic api key provider`.

---

### Task 9: Jobs and wiring

**Files:**

- Create: `internal/credentials/jobs.go`
- Modify: `internal/jobs/jobs.go` (periodic jobs), `cmd/pear/flags.go`, `cmd/pear/components.go`
- Test: `internal/credentials/jobs_test.go`, `internal/jobs/jobs_test.go`, `cmd/pear/pear_test.go`

**Interfaces:**

- Consumes: everything above.
- Produces:
  ```go
  // internal/jobs
  func WithPeriodicJob(interval time.Duration, args func() river.JobArgs) Option // appended to river.Config.PeriodicJobs, RunOnStart false

  // internal/credentials
  type RefreshIdleArgs struct{}  // Kind "credentials_refresh_idle"
  type ReencryptArgs struct{}    // Kind "credentials_reencrypt"
  type PruneEventsArgs struct{}  // Kind "credentials_prune_events"
  func (s *Store) Workers() (river.Worker[RefreshIdleArgs], river.Worker[ReencryptArgs], river.Worker[PruneEventsArgs])
  func (s *Store) RefreshIdle(ctx context.Context) (refreshed int, err error) // active connections expiring within 2x margin; one failure does not stop the rest
  func (s *Store) Reencrypt(ctx context.Context) (rewritten int, err error)   // rows where !sealer.SealedWithPrimary(ciphertext), in batches of 100
  ```
- Flag: `credential_keyset`, required, base64 of a Tink JSON keyset (from `keygen -keyset`). Add it wherever `pds_cred_encrypt_key` is set today: `docker-compose.yml`, `build/debian/pear/{docker-compose.yml,docker-entrypoint.sh,README.md}`, `terraform/pear/main.tf`, `terraform/demo/pear.tf`, and the flag sets in `cmd/pear/pear_test.go` and `cmd/pear/migrate_test.go`. In Terraform, add a secret and its variable beside the existing key's; do not apply.
- Wiring in `components.go`: build the `Sealer` from the flag; build the `Registry` with `genericapikey.New()`; `credentials.NewStore(database, sealer, encryptedKV, registry, WithMembership(<the atgrp store>), WithHTTPClients(httpx.NewPublicClient(), outboundClient))`; register the three workers; schedule `RefreshIdleArgs` every 10 minutes, `ReencryptArgs` every 24 hours, `PruneEventsArgs` every 24 hours; call `Store.Close` on shutdown. Expose the store on pear's components struct for phases 2 and 3. Nothing calls it yet.

- [ ] **Step 1: Write failing tests**: `TestRefreshIdle` (one connection expiring in 2 minutes is refreshed, one expiring in an hour is not, one `needs_reauth` is skipped, a failing one does not stop the others); `TestReencrypt` (store on keyset K; reopen on `RotateKeyset(K)`; after `Reencrypt` every `credential_enc` and `secret_enc` is `SealedWithPrimary` and still opens; second run rewrites 0); `TestWithPeriodicJob` in `internal/jobs`; in `cmd/pear`, a test that pear's components build with a generated keyset and that an invalid `credential_keyset` fails startup with an error naming the flag.
- [ ] **Step 2: Run** — expect failure.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test ./internal/credentials/... ./internal/encrypt/... ./internal/jobs/... ./cmd/pear/...` and `golangci-lint run` — PASS, no findings.
- [ ] **Step 5: Run** `moon run pear:migration-check` — expect success (models match the migrations of Task 3).
- [ ] **Step 6: Commit** `credentials: periodic jobs and pear wiring`.

---

## Not in this plan

- Moving `mcpgateway` and `llmgateway` onto the store, `MCPOAuth`, the `mcp` provider (phases 2 and 3).
- XRPC methods, lexicons, the OAuth callback route, consent and admin pages (phase 4).
- Checks 4 and 6 of the spec's "Who may do what" (group session roles, `rpc:` scope): they belong to the HTTP layer of phase 4. `ConsumerStatus` is the hook for check 3 and stays "never paused" until the connectors plan's pause work lands.
