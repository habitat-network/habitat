# Credential Store Phase 3: LLM Connections Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Move LLM API keys into the credential store: OpenAI, Anthropic, Google and Ollama become providers built on `APIKey`, and each LLM connection's key becomes an org connection granted to `pear:llm-gateway`, with `network.habitat.llm.*` unchanged.

**Architecture:** `llm_connections` keeps the non-secret config (name, description, provider, model, base URL) and gains `credential_id`, naming an org connection in the credential store. The gateway builds each model with an `http.Client` whose transport is `credentials.Store.Transport` for `pear:llm-gateway`, wrapped so langchaingo's own auth headers and `key` parameter are removed before the store applies the real key. Existing keys are copied by an idempotent step that `pear migrate` runs after goose; `api_key_enc` stays for the previous revision and is dropped in a later release.

**Tech Stack:** Go, GORM, Atlas migrations, `github.com/tmc/langchaingo` v0.1.15 (`openai`, `anthropic`, `googleai`, `ollama`), testify `require`.

**Spec:** `docs/superpowers/specs/2026-12-16-credential-store-design.md` (rollout phase 3; "Providers are code"; the proxy section on private hosts). Builds on phase 2's plan `docs/superpowers/plans/2026-12-17-credential-store-phase-2-mcp-gateway.md` (Task 1's `ImportConnection`; Task 4's `services.go` ordering).

## Global Constraints

- `network.habitat.llm.*` lexicons and Go types do not change: `hasApiKey`, `clearApiKey`, and the rules "base URL change requires re-sending the key", "Ollama takes no key", "OpenAI/Anthropic/Google need a key", "Google takes no base URL", "Ollama needs a base URL" all behave as today (`llmgateway.IsConfigError` errors unchanged).
- The `/llm/{org}/v1/*` OpenAI-compatible API behaves as today, including 404 `model_not_found` and 502 `upstream_error`.
- Each connection's credential is an **org** connection (`Member ""`), named `"llm:" + connectionName`, granted to `credentials.ConsumerLLMGateway` (`"pear:llm-gateway"`) with `[ActionProxy]`.
- "Pear's internal consumers keep today's rules, which allow an admin-supplied private host (Ollama, a loopback MCP server)." The LLM gateway's requests go through the store's private client, which is `outbound`.
- `api_key_enc` is not dropped in this phase; the field stays, marked legacy.
- Schema changes via `moon run pear:migration-diff -- <name>`; `moon run pear:migration-check` passes.
- Go rules in `.claude/rules/go-conventions.md` and `.claude/rules/go-tests.md`; `golangci-lint run` 0 issues; coverage thresholds in `.testcoverage.yml`.

## Review Focus

- An org whose key was saved before the move keeps chatting after `pear migrate`, with no admin action.
- A connection whose base URL points at a private or loopback host (Ollama on `http://localhost:11434`, an IP literal, a port) still works when `--allow_private_nets` is set, and is refused when it is not (as today).
- A request langchaingo sends to a host other than the connection's (a redirect, a misconfigured base URL) is refused, not sent with the key.
- Changing a connection's key keeps it working on the next request with no restart; removing the connection deletes its credential and grant.
- A bad key still surfaces as 502 `upstream_error` with the provider's message, not as a 500.

---

### Task 1: LLM providers

**Files:**

- Create: `internal/credentials/providers/openai/provider.go`, `internal/credentials/providers/anthropic/provider.go`, `internal/credentials/providers/google/provider.go`, `internal/credentials/providers/ollama/provider.go`, and a `provider_test.go` in each (or one table test in `internal/credentials/providers/llm_test.go` if a shared package is clearer)
- Modify: `internal/pear/services/services.go` (register the four providers)

**Interfaces:**

- Produces, per package: `const ID credentials.ProviderID` = `"openai"`, `"anthropic"`, `"google"`, `"ollama"`; `func New() credentials.Provider`. Each implements `Provider` and `FormConnector`.
  - `Hosts(params, _)`: the host of `params["baseUrl"]` when set (absolute `http`/`https` URL; IP literals and ports allowed), else the default: OpenAI `api.openai.com`, Anthropic `api.anthropic.com`, Google `generativelanguage.googleapis.com` (Google rejects a `baseUrl`). Ollama requires `baseUrl`.
  - `Authorize`: OpenAI `Authorization: Bearer <key>`; Anthropic `x-api-key: <key>`; Google `x-goog-api-key: <key>` (confirm against the genai client langchaingo v0.1.15 uses before writing the test; if it authenticates with the `key` query parameter only, still send the header, which the API accepts); Ollama sets nothing when the key is empty.
  - OpenAI, Anthropic, Google embed `helpers.APIKey` with the header and format above (field `apiKey`, required). Ollama's `Submit` accepts an empty `apiKey` and stores an empty credential.
- Consumes: phase 1 `helpers.APIKey`.

- [ ] **Step 1: Write the failing tests**: for each provider, `Hosts` with and without `baseUrl` (including `http://10.0.0.5:11434` for Ollama and `https://proxy.example.com/v1` for OpenAI), the header `Authorize` sets, `Submit` rejecting an empty key (not Ollama), Google rejecting `baseUrl`, Ollama requiring it.
- [ ] **Step 2: Run them to verify they fail.**
- [ ] **Step 3: Implement; register in `services.go`.**
- [ ] **Step 4: Run tests and lint** — PASS, 0 issues.
- [ ] **Step 5: Commit** — `credentials/providers: OpenAI, Anthropic, Google and Ollama`

---

### Task 2: LLM gateway on the credential store

**Files:**

- Modify: `internal/llmgateway/store.go`, `internal/llmgateway/model.go`
- Create: `internal/llmgateway/transport.go` (the auth-stripping wrapper)
- Modify: `internal/pear/services/services.go`, `internal/pear/handlers/testutil/server.go`
- Test: `internal/llmgateway/store_test.go`, `internal/llmgateway/model_test.go`, `internal/llmgateway/transport_test.go`, `internal/pear/handlers/llm/llm_test.go`
- Migrations: `<ts>_llm_connection_credential.sql`, both dialects, `atlas.sum`

**Interfaces:**

- Produces:
  - `func NewStore(db *gorm.DB, creds *credentials.Store, newModel ModelFactory) (*Store, error)`; the `key` parameter is gone.
  - `connectionRow.CredentialID string` (`column:credential_id;size:64;not null;default:''`); `APIKeyEnc` stays with a `// Legacy:` comment.
  - `ModelConfig` gains `Client *http.Client`; `ModelConfig.APIKey` is removed. `NewModelFactory()` takes no client: each model uses `cfg.Client`. Providers are given a placeholder key (`"credential-store"`) where langchaingo requires one.
  - `func stripAuth(next http.RoundTripper) http.RoundTripper`: clones the request and removes `Authorization`, `X-Api-Key`, `X-Goog-Api-Key` and the `key` query parameter before calling `next`.
- Consumes: Task 1 provider IDs; phase 2 Task 4's ordering of `s.Credentials` before the gateways in `services.go`.

Behaviour:

- `Add`: validate as today; `creds.ConnectWithForm(ConnectInput{Org, Provider, Name: "llm:"+name, Params{"baseUrl": …} (omitted when empty), Actor}, {"apiKey": key})`, then `Grant(org, id, ConsumerLLMGateway, [ActionProxy], actor)`, then insert the row with `CredentialID`. If a later step fails, delete the credential connection. `Add` needs the actor: add `Actor syntax.DID` to `NewConnection` and `ConnectionUpdate`, set by the handlers from the caller.
- `Update`: a new key with the same base URL → reconnect (`ConnectInput.Reconnect`), keeping the grant; a new base URL (with its required key) → create a new credential connection and grant, point the row at it, delete the old one.
- `Remove`: delete the row and the credential connection.
- `HasAPIKey` is true when the provider needs a key and the row has a `CredentialID` (Ollama: false).
- `Model`: `creds.Transport(ctx, Use{Org, Connection: row.CredentialID, Consumer: ConsumerLLMGateway, Actor: caller})` wrapped in `stripAuth`, in an `http.Client` with `CheckRedirect` returning `http.ErrUseLastResponse`. `Model` gains the caller's DID for the audit actor: `Model(ctx, org, caller syntax.DID, id ConnectionID)`.

- [ ] **Step 1: Update tests first**: `store_test.go` builds a real `credentials.Store` (SQLite, `encrypt.TestSealer`, the four providers). Replace `TestStoreKeepsAPIKeyEncrypted` with `TestStoreKeepsAPIKeyInCredentialStore` (row's `api_key_enc` empty, `credential_id` set, `credential_connections` row exists, `ListGrants` shows `pear:llm-gateway`). Add `TestStoreModelSendsKeyThroughCredentialStore` (an `httptest` server as an OpenAI base URL receives `Authorization: Bearer <key>` and no placeholder), `TestStoreUpdateKeyTakesEffect`, `TestStoreUpdateBaseURLReplacesCredential`, `TestStoreRemoveDeletesCredential`. `transport_test.go`: `TestStripAuthRemovesCallerCredentials`. Keep the private-address refusal test, now through the credential store's private client.
- [ ] **Step 2: Run them to verify they fail.**
- [ ] **Step 3: Implement; update handlers, `services.go`, `testutil/server.go`.**
- [ ] **Step 4: Generate the migration** — `moon run pear:migration-diff -- llm_connection_credential`; `moon run pear:migration-check` passes.
- [ ] **Step 5: Run** `go test ./internal/llmgateway/... ./internal/pear/... ./cmd/pear/...` and lint — PASS, 0 issues.
- [ ] **Step 6: Commit** — `llmgateway: keep API keys in the credential store`

---

### Task 3: Move existing LLM keys during `pear migrate`

**Files:**

- Create: `internal/llmgateway/legacy.go`, `internal/llmgateway/legacy_test.go`
- Modify: `cmd/pear/commands.go` (call after the MCP move from phase 2 Task 6)

**Interfaces:**

- Produces: `func (s *Store) MoveLegacyKeys(ctx context.Context, legacyKey []byte) error`. Idempotent.
- Consumes: phase 2 Task 1 `ImportConnection`; Task 2's `CredentialID` and naming.

Behaviour: for each row with `credential_id = ''`: decrypt `api_key_enc` with `encrypt.DecryptCBOR(…, legacyKey)` (empty for Ollama), `ImportConnection(ConnectInput{Org, Provider, Name: "llm:"+name, Params{"baseUrl"…}}, Credential{Data: []byte(key)})`, `Grant` to `pear:llm-gateway`, set `credential_id`. If a connection named `"llm:"+name` already exists for the org (a crash between import and update), reuse it. Errors per row are logged with org and name only and joined at the end. `api_key_enc` is left as is.

- [ ] **Step 1: Write the failing tests**: `TestMoveLegacyKeysCopiesKeys` (seed rows with `encrypt.EncryptCBOR(key, encrypt.TestKey)`; after the move `Model` sends the key), `TestMoveLegacyKeysIsIdempotent`, `TestMoveLegacyKeysReusesOrphanedConnection`, `TestMoveLegacyKeysOllamaWithoutKey`.
- [ ] **Step 2: Run them to verify they fail.**
- [ ] **Step 3: Implement; wire into `migrate`.**
- [ ] **Step 4: Run** `go test ./internal/llmgateway/... ./cmd/pear/...` and lint — PASS, 0 issues.
- [ ] **Step 5: Commit** — `llmgateway: move legacy API keys into the credential store`

## Deferred (later release)

- Drop `llm_connections.api_key_enc`. After that and phase 2's drops, `pds_cred_encrypt_key` is used only by the remaining keyval stores.
