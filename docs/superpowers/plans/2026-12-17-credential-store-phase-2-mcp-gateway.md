# Credential Store Phase 2: MCP Gateway Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Move the MCP gateway's client secrets and member tokens into the credential store, delete the token vault and the generation trick, and keep every `network.habitat.mcp.*` method's shape.

**Architecture:** Each OAuth MCP server becomes an org _integration_ of a new `mcp` provider. The integration holds the discovered endpoints in `Config`, the client ID and the sealed client secret; a preset server's integration names a preset and stores no secret. Each member's sign-in (OAuth or personal access token) becomes a _member connection_ of that provider, granted to `pear:mcp-gateway` on creation (phase 1 already does that). `mcp_servers` keeps the non-secret server config and gains `integration_id`. The gateway reaches servers through `credentials.Store.Transport`, so refresh, the cross-instance lease, host checks and audit are the store's. Existing data is copied by an idempotent step that `pear migrate` runs after goose; the old columns and vault entries stay readable by the previous revision during rollout and are dropped in a later release.

**Tech Stack:** Go, GORM, Atlas migrations (Postgres + SQLite), `golang.org/x/oauth2`, `github.com/modelcontextprotocol/go-sdk` (already used by mcpgateway), testify `require`.

**Spec:** `docs/superpowers/specs/2026-12-16-credential-store-design.md` (rollout phase 2; "Providers are code"; "Concepts" for presets; "Who may do what"). Phase 1 shipped in #1863 (`internal/credentials`).

## Global Constraints

- `network.habitat.mcp.*` lexicons and their Go types do not change. `listServers` still reports `connected` per member; `startAuthorization` still takes an optional `token`.
- Member connections are granted to `credentials.ConsumerMCPGateway` (`"pear:mcp-gateway"`) only, with `ActionProxy`.
- "A preset integration uses pear's own client from flags (today's `mcp_google_client_secret` etc.) and has no row secret."
- No store method returns a client secret, access token or refresh token. `Downstream` no longer exposes an `Authorization` header to callers.
- Internal consumers keep today's network rules: they use the `outbound` client (`httpx.NewPublicClient()`, or `httpx.NewClient()` with `--allow_private_nets`).
- Schema changes are generated for both dialects with `moon run pear:migration-diff -- <name>`; `moon run pear:migration-check` must pass. Postgres replay needs Docker (`dockerd` must be running, or set `ATLAS_POSTGRES_DEV_URL`).
- Old columns (`mcp_servers.generation`, `oauth_*`, `oauth_client_secret_enc`) and the keyval namespace `mcp_oauth_tokens` are **not** dropped in this phase; the GORM fields stay, marked legacy, so Atlas keeps the columns. New rows still write a random `generation` because the column is `NOT NULL`.
- Go rules in `.claude/rules/go-conventions.md` and `.claude/rules/go-tests.md`: `require`, no `testify/suite`, no `time.Sleep` (use `synctest`), fakes over mocks, test names `TestComponentWhatItTests`.
- Every changed package passes `go test`, and `golangci-lint run` reports 0 issues. Per-file coverage ≥ 60%, per-package ≥ 70% (`.testcoverage.yml`).

## Review Focus

- A member who signed in before the move must still be connected after `pear migrate`, with no action of theirs; a token whose stored generation no longer matches its server row must _not_ be moved.
- The OAuth callback page has no pear session: completing a flow must work from the state alone, and a state must complete at most once.
- Removing a server must remove every member's connection to it, so re-adding the same name never reuses an old token (what the generation trick guarded).
- A refresh token rejected with `invalid_grant` must show the member as not connected (`connected=false`), not as an error, and a transient token-endpoint outage must keep them connected.
- A preset server must keep working when the flag secret is rotated: nothing copies the preset secret into a row.

---

### Task 1: Store additions for gateways

**Files:**

- Modify: `internal/credentials/store.go`, `internal/credentials/models.go`, `internal/credentials/connect.go`
- Create: `internal/credentials/import.go`
- Test: `internal/credentials/import_test.go`, `internal/credentials/connect_test.go`, `internal/credentials/store_test.go`
- Migrations: `cmd/pear/migrations/{postgres,sqlite}/<ts>_credential_integration_preset.sql`, both `atlas.sum`

**Interfaces:**

- Produces:
  - `type PresetID string`
  - `func WithPresetSecrets(m map[PresetID]PresetApp) Option` with `type PresetApp struct { ClientID string; Secret IntegrationSecret }`
  - `NewIntegration.Preset PresetID` and `Integration.Preset PresetID`. An integration with a preset stores no secret: `PutIntegration` returns an error if both `Preset` and `Secret` are set, or if `Preset` is not in the configured map. When the integration's config is resolved, a preset integration uses `PresetApp.Secret`, and `PresetApp.ClientID` if the row's `ClientID` is empty. `Integration.HasSecret` is true for a preset integration whose preset has a non-empty secret.
  - `func (s *Store) ImportConnection(ctx context.Context, in ConnectInput, cred Credential) (Connection, error)`: creates a connection from a credential obtained elsewhere, for moving data from older stores. It validates hosts like a connect, grants member connections to the MCP gateway like a connect, and records a `connect` event with `Detail: "import"`. `in.Reconnect` must be empty.
  - `func (s *Store) CompleteConnectionByState(ctx context.Context, state string, callback url.Values) (Connection, error)`: `CompleteConnection` without the caller check, for callbacks that carry no session. The actor recorded is the flow's. It is allowed only for member flows (`in.Member != ""`); an org flow returns `ErrDenied`.
  - `func (s *Store) ListIntegrationConnections(ctx context.Context, org syntax.DID, id IntegrationID) ([]Connection, error)`: every connection (org and member) on that integration, ordered by member then name.
- Consumes: phase 1 internals (`finishConnect`, `CompleteConnection`, `integrationConfig`).

- [ ] **Step 1: Write the failing tests**
  - `TestStoreImportConnectionGrantsMemberToMCPGateway`: import a member connection of `credtest`'s provider; `ListGrants` shows one grant to `ConsumerMCPGateway` with `[ActionProxy]`; `GetConnection` shows `HasCredential` and `StatusActive`; an event with `Action "connect"`, `Detail "import"` is recorded.
  - `TestStoreImportConnectionRejectsReconnect`: `in.Reconnect` set returns an error and creates nothing.
  - `TestStoreCompleteConnectionByStateUsesFlowActor`: start a member flow as actor A; complete it by state without a caller; the connection's member is A and the event's actor is A; completing the same state again returns `ErrFlowNotFound`.
  - `TestStoreCompleteConnectionByStateRejectsOrgFlow`: an org flow completed by state returns an error wrapping `ErrDenied`.
  - `TestStorePresetIntegrationUsesFlagSecret`: `WithPresetSecrets({"google": {ClientID: "cid", Secret: s}})`; `PutIntegration{Preset: "google"}` with empty `ClientID`; the provider sees `ClientID "cid"` and secret `s` in `Source.Integration`; the `credential_integrations` row's `secret_enc` is empty; `HasSecret` is true.
  - `TestStorePresetIntegrationRejectsSecretAndUnknownPreset`.
  - `TestStoreListIntegrationConnections`: two members' connections on integration X and one on Y; listing X returns the two.

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/credentials/ -run 'Import|ByState|Preset|ListIntegrationConnections'`
Expected: compile errors for the missing names.

- [ ] **Step 3: Implement**
      Add a `Preset string` column (`size:64;not null;default:''`) to `integrationRow`. `ImportConnection` reuses `finishConnect`, so a provider's `ConnectHook` runs as on any connect. `CompleteConnectionByState` shares `CompleteConnection`'s body through an unexported helper that takes an optional caller.

- [ ] **Step 4: Generate the migration**

Run: `moon run pear:migration-diff -- credential_integration_preset` then `moon run pear:migration-check`
Expected: one new file per dialect adding `preset`; check passes.

- [ ] **Step 5: Run tests and lint**

Run: `go test ./internal/credentials/... ./cmd/pear/... && golangci-lint run ./internal/credentials/...`
Expected: PASS, 0 issues.

- [ ] **Step 6: Commit** — `credentials: preset integrations, import, and stateless completion for gateways`

---

### Task 2: `MCPOAuth` helper (discovery and client registration)

**Files:**

- Create: `internal/credentials/helpers/mcpoauth.go`, `internal/credentials/helpers/mcpoauth_test.go`
- Source to lift: `internal/mcpgateway/oauth.go` (`discoverOAuth`, `probeChallenges`, `protectedResourceMetadata`, `lenientProtectedResourceMetadata`, metadata lookup, DCR, `tokenAuthMethod`) and its tests in `internal/mcpgateway/oauth_test.go`.

**Interfaces:**

- Produces:
  - `type MCPOAuthEndpoints struct { Resource, Issuer, AuthURL, TokenURL string; IssParameterSupported bool; AuthStyle oauth2.AuthStyle; Scopes []string }`
  - `type MCPOAuthClient struct { ID, Secret string }`
  - `func DiscoverMCPOAuth(ctx context.Context, client *http.Client, serverURL, redirectURL string, preregistered *MCPOAuthClient) (MCPOAuthEndpoints, MCPOAuthClient, error)`: probe, RFC 9728, RFC 8414, S256 requirement, scope choice (adding `offline_access` when supported), and dynamic registration when `preregistered` is nil, exactly as `discoverOAuth` does today.
  - `var ErrMCPOAuthDiscovery = errors.New(...)`, wrapped by every discovery failure.
  - `func (e MCPOAuthEndpoints) Config() credentials.Params` and `func MCPOAuthEndpointsFrom(p credentials.Params) (MCPOAuthEndpoints, error)`: the round trip through `IntegrationConfig.Config`. Keys: `resource`, `issuer`, `auth_url`, `token_url`, `iss_parameter_supported` (`"true"`/`"false"`), `auth_style` (decimal int), `scopes` (space-joined).
- Consumes: nothing from earlier tasks.

- [ ] **Step 1: Port the discovery tests** from `internal/mcpgateway/oauth_test.go` to `helpers/mcpoauth_test.go`, renamed `TestDiscoverMCPOAuth...`, plus `TestMCPOAuthEndpointsConfigRoundTrip` (every field survives `Config` → `MCPOAuthEndpointsFrom`).
- [ ] **Step 2: Run them to verify they fail** — `go test ./internal/credentials/helpers/ -run MCPOAuth` → compile errors.
- [ ] **Step 3: Move the code** into `helpers/mcpoauth.go`, keeping behaviour identical. Leave `internal/mcpgateway/oauth.go` in place for now (Task 4 deletes the moved parts).
- [ ] **Step 4: Run tests and lint** — PASS, 0 issues.
- [ ] **Step 5: Commit** — `credentials/helpers: lift MCP OAuth discovery into MCPOAuth`

---

### Task 3: The `mcp` provider

**Files:**

- Create: `internal/credentials/providers/mcp/provider.go`, `internal/credentials/providers/mcp/provider_test.go`
- Source to lift: `oauthConfig.authorizationURL`, `checkIssuer`, `exchange`, `refresh` and `errInvalidGrant` handling from `internal/mcpgateway/oauth.go`; `storedToken.needsRefresh` semantics.

**Interfaces:**

- Produces: `const ID credentials.ProviderID = "mcp"`; `func New() credentials.Provider`. The value implements `Provider`, `RedirectConnector`, `Refresher` and `FormConnector`.
  - `Hosts(params, _)`: the host of `params["url"]` (required, absolute `http`/`https` URL). Loopback and private hosts are allowed (internal consumers only).
  - `Begin`: PKCE S256 (verifier in the flow bytes), `resource` (RFC 8707), `access_type=offline`, `prompt=consent`, scopes from the integration config. Endpoints come from `MCPOAuthEndpointsFrom(in.Integration.Config)`.
  - `Complete`: RFC 9207 issuer check against `callback.Get("iss")` (required when `IssParameterSupported`, must equal the issuer when present), a callback `error` parameter returns an error, then the code exchange with `resource` using `in.Client`.
  - `Refresh`: form POST with `resource`; `invalid_grant` returns an error wrapping `credentials.ErrReauthRequired`; a refresh response without a refresh token keeps the old one; no refresh token at all returns `ErrReauthRequired`.
  - `Fields()`: one secret field `token`, label `"Access token"`; `Submit` stores it as a bearer token with no expiry.
  - `Authorize`: `Authorization: <type> <access token>`, the type normalised as `oauth2.Token.Type()` does.
  - `Credential.Data` is the CBOR encoding of `helpers.OAuth2Token`.
- Consumes: Task 2's `MCPOAuthEndpointsFrom`, `helpers.OAuth2Token`.

- [ ] **Step 1: Write the failing tests** against `internal/mcpgateway/mcpgatewaytest` (fake OAuth-protected MCP server), through a real `credentials.Store` from `credtest`-style setup:
  - `TestMCPProviderConnectAndProxy`: integration from `DiscoverMCPOAuth`; `StartConnection`, `mcpgatewaytest.Server.Authorize`, `CompleteConnectionByState`; a request through `Store.Transport` reaches the fake's `echo` tool with the bearer token.
  - `TestMCPProviderRejectsWrongIssuer` and `TestMCPProviderRequiresIssWhenSupported`.
  - `TestMCPProviderRefreshesExpiredToken` (`WithAccessTokenTTL`, `ExpireAccessTokens`; `RefreshCount() == 1`).
  - `TestMCPProviderInvalidGrantNeedsReauth` (`RevokeRefreshTokens`; connection status `needs_reauth`).
  - `TestMCPProviderTokenForm`: `ConnectWithForm` with `{"token": "pat"}`; requests carry `Authorization: Bearer pat`.
  - `TestMCPProviderHostsRequiresURL`.
- [ ] **Step 2: Run them to verify they fail.**
- [ ] **Step 3: Implement the provider.**
- [ ] **Step 4: Run tests and lint** — PASS, 0 issues.
- [ ] **Step 5: Commit** — `credentials/providers/mcp: MCP OAuth and token provider`

---

### Task 4: MCP servers as integrations

**Files:**

- Modify: `internal/mcpgateway/store.go`, `internal/mcpgateway/presets.go`, `internal/mcpgateway/oauth.go` (delete what Task 2 moved; keep only what Task 5 still needs, if anything), `internal/mcpgateway/mcpgateway.go` (`IsConfigError` keeps mapping discovery errors)
- Modify: `internal/pear/services/services.go` (build `s.Credentials` before the gateways; register `mcp.New()` in the registry; pass presets with `credentials.WithPresetSecrets`), `internal/pear/handlers/testutil/server.go`
- Test: `internal/mcpgateway/store_test.go`, `internal/mcpgateway/store_internal_test.go`
- Migrations: `<ts>_mcp_server_integration.sql`, both dialects, `atlas.sum`

**Interfaces:**

- Produces:
  - `func NewStore(db *gorm.DB, creds *credentials.Store, encKV keyval.EncryptedStore, orgs OrgMemberships, client *http.Client, callbackURL string, opts ...Option) (Store, error)`. The `key []byte` parameter is gone; `encKV` stays until Task 5 removes the vault.
  - `serverRow.IntegrationID string` (`column:integration_id;size:64;not null;default:''`). The legacy fields stay with a `// Legacy:` comment.
  - Presets map to `credentials.PresetID`: Google presets → `"google"`, Slack → `"slack"`. `WithPresetClients` keeps its signature; `services.go` builds both `mcpgateway.WithPresetClients` (which presets are configured) and `credentials.WithPresetSecrets` from the same flags.
  - Integration name for a server: `"mcp:" + string(serverName)`.
- Consumes: Task 1 (`PresetID`, `WithPresetSecrets`, `ListIntegrationConnections`), Task 2 (`DiscoverMCPOAuth`, `MCPOAuthEndpoints.Config`), Task 3 (`mcp.ID`).

Behaviour:

- `AddServer` (OAuth): discover, then `creds.PutIntegration(org, NewIntegration{Provider: mcp.ID, Name: "mcp:"+name, ClientID, Scopes, Config: endpoints.Config() plus "url", Secret (CBOR map `{"client_secret": …}`as`helpers.OAuth2` reads it, omitted for public clients and presets), Preset, Actor})`, then insert the row with `IntegrationID`. If the row insert fails, delete the integration.
- `RemoveServer`: delete every connection from `ListIntegrationConnections`, then `DeleteIntegration`, then the row.
- Token and manual servers have no integration (`IntegrationID ""`).

- [ ] **Step 1: Update tests first**: `store_test.go`'s `newStore` builds a real `credentials.Store` (SQLite via `db_testutil.NewDB(t, append(mcpgateway.Models(), credentials.Models()...))`, `encrypt.TestSealer`, registry with `mcp.New()`). Add `TestStoreAddServerStoresClientAsIntegration` (integration exists, `HasSecret`, row has `IntegrationID`, `oauth_client_secret_enc` empty), `TestStorePresetServerStoresNoSecret`, `TestStoreRemoveServerDeletesIntegration`. Replace `TestServerRowColumns`'s list with the new column set.
- [ ] **Step 2: Run them to verify they fail.**
- [ ] **Step 3: Implement**, reorder `services.go`, update `testutil/server.go`.
- [ ] **Step 4: Generate the migration** — `moon run pear:migration-diff -- mcp_server_integration`; `moon run pear:migration-check` passes.
- [ ] **Step 5: Run** `go test ./internal/mcpgateway/... ./internal/pear/... ./cmd/pear/...` and lint — PASS, 0 issues.
- [ ] **Step 6: Commit** — `mcpgateway: store server OAuth clients as credential integrations`

---

### Task 5: Member sign-ins as connections; delete the vault

**Files:**

- Modify: `internal/mcpgateway/store.go`, `internal/mcpgateway/session.go`, `internal/mcpgateway/mcpgateway.go`
- Delete: `internal/mcpgateway/vault.go`, `internal/mcpgateway/vault_test.go`, the rest of `internal/mcpgateway/oauth.go` and `refresh_test.go`, every read of `Generation`
- Modify: `internal/pear/handlers/mcp/*` only if an error mapping changes; `internal/pear/handlers/testutil/server.go`; `services.go` (drop `encKV` from `mcpgateway.NewStore`)
- Modify consumers of `Downstream.Headers`: `internal/mcpserver/*_test.go`, `internal/mcpsearch/*_test.go`, `integration/mcp-evals/ragbench/pearmcp/pearmcp.go`
- Test: `internal/mcpgateway/store_test.go`, `store_internal_test.go`, `mcpgateway_test.go`

**Interfaces:**

- Produces:
  - `func NewStore(db *gorm.DB, creds *credentials.Store, orgs OrgMemberships, client *http.Client, callbackURL string, opts ...Option) (Store, error)`.
  - `type Downstream struct { URL string; Client *http.Client }`; the `Headers` field is removed. For a connected server, `Client.Transport` is `creds.Transport(ctx, credentials.Use{Org, Connection, Consumer: credentials.ConsumerMCPGateway, Actor: did})` and `Client.CheckRedirect` returns `http.ErrUseLastResponse`. For a manual server it is the gateway's `client`. `WithSession` uses `Client` as the go-sdk transport's `HTTPClient`.
  - Member connection name: `"mcp:" + string(serverName)`, owner `(org, did)`.
- Consumes: Task 1 (`CompleteConnectionByState`), Task 3, Task 4.

Behaviour:

- `StartAuthorization`: `creds.StartConnection(ConnectInput{Org, Member: did, Provider: mcp.ID, Integration: row.IntegrationID, Name, Params{"url": row.URL}, Reconnect: existing connection ID if any, Actor: did}, callbackURL)`.
- `CompleteAuthorization(ctx, state, code, iss)`: build `url.Values{"code", "iss", "state"}` and call `CompleteConnectionByState`. Map `credentials.ErrFlowNotFound` to the error the handler maps today.
- `ConnectWithToken`: `ConnectWithForm(…, {"token": token})`, or reconnect if a connection exists.
- `DisconnectServer`: `DeleteConnection`; no connection → `ErrNotConnected`.
- `connected` in `ListServers`/`ListConnectedServers`: an active member connection named `"mcp:"+name` exists (`needs_reauth` counts as not connected; manual servers are always connected).
- `Downstream` on a `needs_reauth` or missing connection → `ErrNotConnected`; `credentials.ErrDenied` (not a member) → `ErrNotConnected`.

- [ ] **Step 1: Update tests first**: keep the behavioural tests (`OAuthServerConnectFlow`, `CompleteAuthorizationRejectsBadResponses`, `DownstreamRefreshesExpiringTokens`, `PreregisteredClient`, `TokenServer`, `DownstreamConcurrentRefreshes`, `DownstreamRefreshOutageKeepsConnection`, `ListConnectedServersIsPerOrg`), going through `WithSession` instead of reading headers. Rewrite `TestRemovedServerTokensAreNotReused` against connections (add, connect, remove, re-add, `connected == false`). Add `TestStoreCompleteAuthorizationTwiceFails` and `TestStoreInvalidGrantShowsDisconnected`. Delete tests of deleted internals (`vault_test.go`, `TestStoredTokenNeedsRefresh`, `TestOAuthConfigRoundTrip`).
- [ ] **Step 2: Run them to verify they fail.**
- [ ] **Step 3: Implement; delete the vault and the generation reads; update consumer fakes.**
- [ ] **Step 4: Run** `go test ./internal/... ./integration/... ./cmd/pear/...` (as far as `integration/` builds in CI) and lint — PASS, 0 issues; `go build ./...` passes.
- [ ] **Step 5: Commit** — `mcpgateway: member sign-ins are credential connections; delete the vault`

---

### Task 6: Move existing MCP credentials during `pear migrate`

**Files:**

- Create: `internal/mcpgateway/legacy.go`, `internal/mcpgateway/legacy_test.go`
- Modify: `cmd/pear/commands.go` (`migrate` calls the move after `migrations.Run`, next to `BackfillMembers`), `internal/pear/services/config.go` / `services.go` if the legacy key must reach the gateway
- Test: `cmd/pear/migrate_test.go` if it covers `migrate`

**Interfaces:**

- Produces: `func (s *store) MoveLegacyCredentials(ctx context.Context, legacyKey []byte) error` on the `Store` interface. Idempotent; safe to run with every migration.
- Consumes: Task 1 (`ImportConnection`, `PresetID`), Task 4 (`IntegrationID`), Task 5 (connection names).

Behaviour:

- For each `mcp_servers` row with `auth_type = oauth` and `integration_id = ''`: decrypt `oauth_client_secret_enc` with `encrypt.DecryptCBOR(…, legacyKey)`, build endpoints from the legacy `oauth_*` columns, `PutIntegration` (as a preset, with no secret, when the row's client ID equals a configured preset's client ID), set `integration_id`.
- For each `key_values` row in namespace `mcp_oauth_tokens` (key `org|server|did`): read it with the legacy encrypted keyval; skip it if its `Generation` differs from the server row's or the server is gone; skip it if the member already has a connection named `"mcp:"+server`; otherwise `ImportConnection` with `Credential{Data: CBOR(OAuth2Token), ExpiresAt: Expiry}` and `Params{"url": row.URL}`. Token servers import the same way with no integration.
- Leave the legacy columns and keyval rows untouched.
- One server's failure is logged with its org and name (never the secret) and does not stop the others; the function returns a joined error at the end.

- [ ] **Step 1: Write the failing tests**: `TestMoveLegacyCredentialsCopiesClientAndTokens` (seed a legacy row and vault entry with `encrypt.TestKey`; after the move the member is connected and `WithSession` reaches the fake), `TestMoveLegacyCredentialsIsIdempotent`, `TestMoveLegacyCredentialsSkipsStaleGeneration`, `TestMoveLegacyCredentialsMarksPresetClients`.
- [ ] **Step 2: Run them to verify they fail.**
- [ ] **Step 3: Implement; wire into `migrate`.**
- [ ] **Step 4: Run** `go test ./internal/mcpgateway/... ./cmd/pear/...` and lint — PASS, 0 issues.
- [ ] **Step 5: Commit** — `mcpgateway: move legacy client secrets and tokens into the credential store`

## Deferred (later release)

- Drop `mcp_servers.generation`, `oauth_*`, `oauth_client_secret_enc` and the `mcp_oauth_tokens` keyval rows once no revision reads them.
