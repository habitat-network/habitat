# Credential providers, clients and the MCP door — implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Give pear one model for a connector type (Slack, Google Drive): a
provider per product, clients that are Habitat's or the org's, connections as
instances, and MCP as a second door on the same connection.

**Architecture:** `credentials.Provider` becomes a struct whose non-nil
fields are its capabilities. Integrations and the three preset mechanisms are
replaced by `Client` (Habitat's from flags, or an org's row). Grant rows are
removed; the store enforces ownership rules and callers decide the rest. The
MCP gateway takes its presets from the provider registry.

**Tech Stack:** Go 1.26, GORM, goose + Atlas migrations, `golang.org/x/oauth2`,
atproto lexicons, TypeScript (app and brain) for the preset lists.

**Spec:** `docs/superpowers/specs/2026-12-18-credential-providers-design.md`.
Read it before any task. It wins over this plan.

## Global Constraints

- Three phases, each one PR-sized and shippable: Phase 1 (Task 1), Phase 2
  (Task 2), Phase 3 (Tasks 3–10). `go build ./...` and the touched packages'
  tests pass at the end of every task.
- No data migration except: connection rows of provider `google.com` become
  `ai.google.dev`. Rows of `credential_integrations`, connections of provider
  `mcp`, and `mcp_servers` rows with `auth_type = 'oauth'` are deleted.
- Scope grammar and `internal/scope` do not change.
- Follow `.claude/rules/go-conventions.md`: typed IDs, constructors, no type
  assertions, `errors.New` sentinels named `Err…`, no values in `context`.
- Schema changes: edit the GORM model, run
  `moon run pear:migration-diff -- <name>` (needs Docker), hand-edit only to
  add the deletes above, then `moon run pear:migration-hash`. moon rewrites
  `go.mod`, `go.sum`, `go.work.sum`, `cmd/pear/go.mod`, `cmd/pear/go.sum`:
  revert them with `git checkout --` unless dependencies changed.
- Lexicon changes regenerate Go and TypeScript the way the repo's existing
  lexicon tasks do (`moon run :build` covers generation); commit generated
  files.
- No store method returns a client secret or a credential.
- Provider IDs, names, apps and MCP URLs are exactly those in the spec's
  "The provider set" table.
- Flags are exactly `credential_google_client_id`,
  `credential_google_client_secret`, `credential_slack_client_id`,
  `credential_slack_client_secret`, `credential_slack_signing_secret`. The
  `mcp_google_*` and `mcp_slack_*` flags are removed. `google_client_id`
  (sign-in) is untouched.

## Review Focus

1. An org registers its own `google` client while members hold connections
   made with Habitat's: those connections must keep refreshing with
   Habitat's client. (Task 3: `TestConnectionKeepsItsClient`.)
2. A member has a `slack.com` connection and the admin removes the Slack MCP
   server: the connection must survive, and re-adding the server must show
   the member as connected with no sign-in. (Task 8.)
3. An external consumer names a member connection's ID, or a private
   provider's org connection (an LLM key): denied, with an audit event.
   (Task 1.)
4. A provider returns no `account` param, or returns one alongside its own
   params: `Account` is empty or set, and `account` never appears in stored
   params. (Task 4.)
5. Slack answers an org install with `token_type: "bot"`: requests still
   carry `Authorization: Bearer …`. (Task 6.)

---

## Phase 1 — drop grant rows

### Task 1: Store rules replace grants

**Files:**
- Modify: `internal/credentials/grants.go` (keep `ConsumerID` helpers, `Action`, `Use`, `authorize`; delete `Grant`, `Revoke`, `ListGrants`, type `Grant`)
- Modify: `internal/credentials/models.go`, `connect.go` (`insertGrant`, the member-connection grant in `finishConnect`), `store.go` (`DeleteConnection`'s grant delete), `events.go` if it names grant actions
- Modify: `internal/llmgateway/store.go:331`, `internal/llmgateway/legacy.go:86` (remove the `Grant` calls)
- Modify: `cmd/pear/migrations/{postgres,sqlite}` via `migration-diff -- drop_credential_grants`
- Test: `internal/credentials/grants_test.go` (rewrite), `use_test.go`, `e2e_test.go` as they break

**Interfaces:**
- Produces: `authorize(ctx, u Use, a Action) (connectionRow, error)` with
  these checks, in this order, each denial wrapping `ErrDenied` and recorded:
  1. not found → `not_found`
  2. status not active → `inactive`
  3. consumer paused → `paused`
  4. member connection and `!u.Consumer.Internal()` → `not_owner`
  5. member connection and `u.Actor != row.MemberDID` → `not_owner`
  6. member connection and owner no longer a member → `not_member`
  7. `!s.reg.Requestable(provider)` and `!u.Consumer.Internal()` → `private_provider`
- `denyNoGrant` is deleted.

- [ ] **Step 1: Write the failing tests** in `grants_test.go`:
  - `TestAuthorizeOrgConnectionNeedsNoGrant`: org connection of a requestable provider, external consumer `"https://app.example/client.json"` → `Transport` succeeds.
  - `TestAuthorizeExternalConsumerDeniedMemberConnection` → `errors.Is(err, ErrDenied)`, event detail `not_owner`.
  - `TestAuthorizeInternalConsumerDeniedOtherMember`: `ConsumerMCPGateway`, `Actor` a different member → `not_owner`.
  - `TestAuthorizeInternalConsumerOwnConnection`: `Actor` the owner → allowed.
  - `TestAuthorizeDepartedMemberDenied` → `not_member`.
  - `TestAuthorizeExternalConsumerDeniedPrivateProvider`: org connection of provider `generic-api-key` → `private_provider`; the same connection with `ConsumerLLMGateway` → allowed.
- [ ] **Step 2: Run** `go test ./internal/credentials/ -run TestAuthorize` — expect FAIL (grant lookup denies).
- [ ] **Step 3: Implement** the check order above; delete the grant code, row, model entry and callers. Before deleting, grep every `creds.Transport`, `AccessToken`, `VerifyWebhook` caller and `jobs.go`/`refresh.go` for a use of a member connection with an actor other than its owner; fix the caller to pass the owner, or stop and report if one legitimately cannot.
- [ ] **Step 4: Generate the migration** dropping `credential_grants`; rehash.
- [ ] **Step 5: Run** `go test ./internal/credentials/... ./internal/llmgateway/... ./internal/mcpgateway/... ./cmd/pear/...` — expect PASS.
- [ ] **Step 6: Commit** "Drop credential grant rows; store enforces ownership".

---

## Phase 2 — provider as a value

### Task 2: `Provider` struct, registry rules, providers rewritten

**Files:**
- Modify: `internal/credentials/provider.go`, and every assertion site: `consent.go:47,63,80,83`, `store.go:550`, `refresh.go:107`, `use.go:310,407,516,560,636`, `connect.go:70,96,188,245`, `jobs.go:142`
- Modify: `internal/credentials/credtest/fake.go`
- Modify: `internal/credentials/providers/{anthropic,openai,google,ollama,genericapikey,mcp}/provider.go`, `internal/credentials/helpers/*.go` as signatures require
- Modify: `internal/pear/services/services.go` (registry construction), `internal/mcpgateway`, `internal/llmgateway`, `internal/oauthserver` where they name `credentials.Provider` methods
- Test: `internal/credentials/provider_test.go`, existing suites

**Interfaces:**
- Produces, in `provider.go`:

```go
type AppID string

type Authorizer interface {
	Authorize(req *http.Request, src Source) error
}

type Provider struct {
	ID      ProviderID
	Name    string
	App     AppID
	Private bool
	Hosts   func(Params) ([]HostRule, error)
	MCPURL  string

	Authorizer   Authorizer
	Redirect     RedirectConnector
	Form         FormConnector
	Refresher    Refresher
	Exporter     TokenExporter
	Verifier     WebhookVerifier
	TLS          TLSConfigurer
	AfterConnect ConnectHook
	Disconnecter Disconnecter
}

func NewRegistry(providers ...Provider) (*Registry, error)
func (r *Registry) Get(id ProviderID) (Provider, bool)
func (r *Registry) All() []Provider           // sorted by ID
func (r *Registry) Requestable(id ProviderID) bool // registered && !Private
```

- `NewRegistry` errors (plain `fmt.Errorf`, naming the ID) on: empty ID,
  duplicate ID, nil `Authorizer`, nil `Hosts`, neither `Redirect` nor `Form`,
  `Redirect != nil && App == "" && !Private`, `MCPURL` set and its host not
  matched by a rule from `Hosts(nil)`.
- Each provider package keeps `const ID` and exposes
  `func New() credentials.Provider`. `mcp`, `generic-api-key` and `ollama`
  set `Private: true`. IDs, `App` (all empty) and behaviour are unchanged in
  this task.
- `credtest.NewFake(id, host)` keeps its signature and scripting fields and
  gains `func (f *FakeProvider) Provider() credentials.Provider`, which
  returns a value with every capability field set to `f`.

- [ ] **Step 1: Write failing tests** in `provider_test.go`: `TestNewRegistryRejects` (table, one row per rule above), `TestRegistryAllSorted`, `TestRequestableIsNotPrivate` (`openai.com` true, `mcp` false, unknown false).
- [ ] **Step 2: Run** `go test ./internal/credentials/ -run 'TestNewRegistry|TestRegistry|TestRequestable'` — expect compile failure.
- [ ] **Step 3: Implement.** Replace every type assertion with a nil check on the field. Task 1's rule 7 keeps calling `Requestable`.
- [ ] **Step 4: Run** `go build ./... && go test ./internal/credentials/... ./internal/mcpgateway/... ./internal/llmgateway/... ./internal/oauthserver/...` — expect PASS. `grep -rn '\.(credentials\.\|p\.(' internal/credentials --include=*.go | grep -v _test` prints nothing.
- [ ] **Step 5: Commit** "Make credentials.Provider a value".

---

## Phase 3 — clients, vendor providers, the MCP door

### Task 3: Clients replace integrations and presets

**Files:**
- Create: `internal/credentials/client.go` (types, `PutClient`, `DeleteClient`, `ListClients`, resolution), `client_test.go`
- Modify: `internal/credentials/models.go` (`clientRow`, `connectionRow.ClientID`), `store.go` (delete `Integration`, `NewIntegration`, `PutIntegration`, `DeleteIntegration`, `ListIntegrations`, `ListIntegrationConnections`, `integrationConfig`, `PresetID`, `PresetApp`, `WithPresets`, `WithPresetSecrets`), `provider.go`, `connect.go`, `consent.go`, `events.go` (actions `client_create`, `client_update`, `client_delete`)
- Modify: `internal/credentials/helpers/{oauth2,mcpoauth,apikey}.go`, `providers/mcp/provider.go`, `providers/genericapikey/provider.go`
- Modify: `internal/mcpgateway/store.go`, `legacy.go`; `internal/oauthserver/credential_connect.go`; `internal/pear/services/services.go`
- Modify: migrations via `migration-diff -- credential_clients`, hand-edited
- Test: `client_test.go`, existing suites

**Interfaces:**
- Produces:

```go
type ClientID string
type ClientSecret []byte

type Client struct {
	ID     string // the OAuth client ID
	Secret ClientSecret
	Config Params
}

type OrgClient struct { // what ListClients and PutClient return; no secret
	ID        ClientID
	Org       syntax.DID
	App       AppID
	Name      string
	ClientID  string
	Config    Params
	HasSecret bool
}

type NewClient struct {
	App      AppID
	Name     string // "" for a vendor app's one client
	ClientID string
	Secret   ClientSecret // empty keeps the stored secret on update
	Config   Params
	Actor    syntax.DID
}

func WithClients(m map[AppID]Client) Option
func (s *Store) PutClient(ctx context.Context, org syntax.DID, in NewClient) (OrgClient, error)
func (s *Store) DeleteClient(ctx context.Context, org syntax.DID, id ClientID, by syntax.DID) error
func (s *Store) ListClients(ctx context.Context, org syntax.DID) ([]OrgClient, error)

var ErrNoClient    = errors.New("credentials: no client for this provider's app")
var ErrClientInUse = errors.New("credentials: client is in use by a connection")
```

- `Source.Client Client` replaces `Source.Integration`; `CompleteInput.Client`
  and `BeginInput.Client` likewise; `BeginInput` gains `Member syntax.DID`.
  `FormConnector.Submit(ctx, values, client Client)`.
- `ConnectInput.Client ClientID` replaces `ConnectInput.Integration`.
  `Connection.Client ClientID` replaces `Connection.Integration`.
- `ConnectOption` becomes `{Kind ConnectKind; Fields []Field}`.
  `ConnectOptionFor` returns `ErrNoClient` (was `ErrNoIntegration`, deleted)
  for a redirect provider with neither an org client nor a Habitat client.
- Table `credential_clients`: `id, org_did, app, name, client_id, secret_enc,
  config, created_at, updated_at`; unique `(org_did, app, name)`. AAD
  `"credential_clients|" + id + "|secret_enc"`.
- Resolution: connecting with `in.Client == ""` and `p.App != ""` → the org's
  row `(org, p.App, "")` if any (its ID is recorded on the connection), else
  `WithClients[p.App]` (recorded as `""`), else `ErrNoClient`. `p.App == ""`
  and `in.Client == ""` → zero `Client`. Using → the connection's recorded
  client; a recorded row that no longer exists is `ErrNotFound`.
- `PutClient` on an existing `(org, app, name)` updates in place; a changed
  `ClientID` while any connection records the row → `ErrClientInUse`.
- `mcp` provider: scopes come from `Client.Config["scopes"]`
  (space-separated); `helpers.MCPOAuthEndpoints.Config()` and
  `MCPOAuthEndpointsFrom` write and read that key.
- `helpers.APIKey.Authorize` reads `header` and `format` from
  `src.Params`, not from a client.
- `mcpgateway`: `serverRow.IntegrationID` → `ClientID` (column `client_id`);
  a custom OAuth server stores `NewClient{App: "mcp", Name: string(server)}`
  and connects with `ConnectInput.Client`. **Interim, removed in Task 8:**
  presets keep working by storing the flag client's ID and secret in that
  row (the `app == ""` branch of today's `storeIntegration` for every
  server). `services.go` passes no `WithClients` yet.
- Migration hand-edits: `DELETE FROM credential_connections WHERE provider =
  'mcp';` and `DELETE FROM mcp_servers WHERE auth_type = 'oauth';`.

- [ ] **Step 1: Write failing tests** in `client_test.go`:
  - `TestOrgClientBeatsHabitats`: `WithClients{"fake": {ID: "habitat"}}`, org row `ClientID: "org"`; `Begin` receives `"org"`.
  - `TestHabitatClientWhenOrgHasNone`: `Begin` receives `"habitat"`, connection's `Client == ""`.
  - `TestConnectionKeepsItsClient`: connect with Habitat's, then `PutClient` an org one; a refresh's `Source.Client.ID == "habitat"`; a new connection gets `"org"`.
  - `TestNoClient`: redirect provider, no client anywhere → `ErrNoClient` from `StartConnection` and `ConnectOptionFor`.
  - `TestPutClientUpdate`: rotating the secret with connections in use succeeds; changing `ClientID` → `ErrClientInUse`.
  - `TestDeleteClientInUse` → `ErrClientInUse`; unused → deleted, event `client_delete`.
  - `TestListClientsNeverReturnsSecret`: `HasSecret` true, no secret bytes in the value.
  - `TestBeginReceivesMember`: org connect → `Member == ""`; member connect → the member's DID.
- [ ] **Step 2: Run** `go test ./internal/credentials/ -run 'Client|TestNoClient|TestBeginReceivesMember'` — expect compile failure.
- [ ] **Step 3: Implement** in `internal/credentials`, then the providers and helpers, then `mcpgateway`, `oauthserver`, `services.go`.
- [ ] **Step 4: Generate, hand-edit and rehash the migration.**
- [ ] **Step 5: Run** `go build ./... && go test ./internal/... ./cmd/pear/...` — expect PASS. `grep -rn 'Integration\|Preset' internal/credentials --include=*.go` prints nothing.
- [ ] **Step 6: Commit** "Replace credential integrations and presets with clients".

### Task 4: `Connection.Account`

**Files:**
- Modify: `internal/credentials/models.go` (`Account string`, column `account`, not null default `''`), `store.go` (`Connection.Account`), `connect.go` (`finishConnect`, `reconnect`)
- Modify: migrations via `migration-diff -- credential_connection_account`
- Test: `internal/credentials/connect_test.go`

**Interfaces:**
- Produces: `const AccountParam = "account"`; `Connection.Account string`.
  After the connector and `AfterConnect` return params, the store moves
  `params[AccountParam]` to the column and deletes the key. A reconnect
  replaces the account.

- [ ] **Step 1: Write failing tests**: `TestConnectStoresAccount` (params `{"account": "acme", "team": "T1"}` → `Account == "acme"`, stored params `{"team": "T1"}`), `TestConnectWithoutAccount` (`Account == ""`), `TestReconnectReplacesAccount`.
- [ ] **Step 2: Run** `go test ./internal/credentials/ -run Account` — expect FAIL.
- [ ] **Step 3: Implement; generate and rehash the migration.**
- [ ] **Step 4: Run** `go test ./internal/credentials/... ./cmd/pear/...` — expect PASS.
- [ ] **Step 5: Commit** "Record the vendor account on a connection".

### Task 5: Google products and the Gemini rename

**Files:**
- Create: `internal/credentials/providers/gemini/provider.go` (+ test), moved from `providers/google/provider.go` with `const ID credentials.ProviderID = "ai.google.dev"`, `Name: "Gemini"`
- Rewrite: `internal/credentials/providers/google/provider.go` (+ test)
- Create: a Go migration via `moon run pear:migration-create -- rename_gemini_provider go`, with a test, following `cmd/pear/migrations/20261217200000_credential_role_policies.go`
- Modify: `internal/llmgateway` (`credentialProvider` and anything naming `google.ID`), `internal/pear/services/services.go` (registry)

**Interfaces:**
- Produces, in package `google`:

```go
const App credentials.AppID = "google"

const (
	Drive    credentials.ProviderID = "drive.google.com"
	Calendar credentials.ProviderID = "calendar.google.com"
	Mail     credentials.ProviderID = "mail.google.com"
	Cloud    credentials.ProviderID = "cloud.google.com"
)

// Providers returns one provider per Google product.
func Providers() []credentials.Provider
```

- One unexported table of `{id, name, orgScopes, memberScopes, hosts,
  mcpURL}` and one constructor. Names and MCP URLs from the spec table.
  Every product: `App: App`, redirect connect through `helpers.OAuth2` with
  Google's endpoints (`https://accounts.google.com/o/oauth2/v2/auth`,
  `https://oauth2.googleapis.com/token`), `access_type=offline` and
  `prompt=consent` as the `mcp` provider sends today, `Refresher` and
  `Exporter` set, scopes chosen by `BeginInput.Member`.
- Every product also asks for `openid email`, and `AfterConnect` sets
  `AccountParam` to the signed-in email (from the ID token or
  `https://openidconnect.googleapis.com/v1/userinfo`).
- Scopes and API hosts per product come from Google's documentation for the
  product's API and its MCP server; member scopes are what the product's MCP
  server documents. `Hosts` covers the API host and the MCP host.
- Go migration: `UPDATE credential_connections SET provider = 'ai.google.dev'
  WHERE provider = 'google.com'`.

- [ ] **Step 1: Write failing tests** in `providers/google/provider_test.go`: `TestProvidersRegister` (`credentials.NewRegistry(google.Providers()...)` succeeds; four IDs; each `App == google.App`; each MCP URL equals the spec's), `TestScopesFollowOwner` (authorization URL's `scope` for an org and for a member begin), `TestTwoProductsTwoConnections` (against an `httptest` token endpoint: Drive and Calendar connect as two connections, each exchange sent with the one client ID), `TestAccountIsEmail`. Migration test: a `google.com` row becomes `ai.google.dev`; an `openai.com` row is untouched.
- [ ] **Step 2: Run** `go test ./internal/credentials/providers/google/ ./cmd/pear/migrations/` — expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go build ./... && go test ./internal/credentials/... ./internal/llmgateway/... ./cmd/pear/...` — expect PASS.
- [ ] **Step 5: Commit** "Add Google product providers; move Gemini to ai.google.dev".

### Task 6: Slack provider

**Files:**
- Create: `internal/credentials/providers/slack/provider.go`, `provider_test.go`. Start from `git show origin/claude/external-connectors-design:internal/credentials/providers/slack/provider.go` (and its test): keep its signing-secret handling, webhook verification with `v0:<timestamp>:<body>` and the five-minute skew, and its `Config{Host, Now}`.
- Modify: `internal/pear/services/services.go` (registry)

**Interfaces:**
- Produces:

```go
const ID  credentials.ProviderID = "slack.com"
const App credentials.AppID      = "slack"
const MCPURL = "https://mcp.slack.com/mcp"

func New(cfg Config) credentials.Provider
// EncodeSecret builds the client secret blob Habitat's and an org's client use.
func EncodeSecret(clientSecret, signingSecret string) (credentials.ClientSecret, error)
```

- Org connection (`BeginInput.Member == ""`): authorize at
  `https://slack.com/oauth/v2/authorize` with `scope=` the bot scopes from
  the connectors branch; exchange at `https://slack.com/api/oauth.v2.access`;
  the credential is the bot token; `AccountParam` is the team name.
- Member connection: authorize at
  `https://slack.com/oauth/v2_user/authorize` with the user scopes Slack's
  MCP server documents (https://docs.slack.dev/ai/slack-mcp-server/);
  exchange at `https://slack.com/api/oauth.v2.user.access`; the credential
  is the user token; `AccountParam` is the team name.
- `Authorize` always sends `Authorization: Bearer <token>`.
- `Hosts`: `cfg.Host` (default `slack.com`) and `mcp.slack.com`.
- `Verifier` set; `Exporter` not set (bot tokens do not expire). `Refresher`
  set only if the token response carries a refresh token (token rotation).

- [ ] **Step 1: Write failing tests**: `TestOrgConnectUsesBotFlow` and `TestMemberConnectUsesUserFlow` (authorize URL path and scope parameter; exchange path, against `httptest`), `TestAuthorizeAlwaysBearer` (token response `token_type: "bot"`), `TestVerifyWebhook` (valid, bad signature, stale timestamp), `TestAccountIsTeamName`, `TestRegisters` (`NewRegistry(slack.New(slack.Config{}))` succeeds, so the MCP host is covered).
- [ ] **Step 2: Run** `go test ./internal/credentials/providers/slack/` — expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** — expect PASS.
- [ ] **Step 5: Commit** "Add the slack.com provider with bot and user connections".

### Task 7: Flags and Habitat's clients

**Files:**
- Modify: `cmd/pear/flags.go`, `internal/pear/services/config.go` (`MCPGoogle`, `MCPSlack` → `CredentialGoogle OAuthApp`, `CredentialSlack SlackApp{ClientID, Secret, SigningSecret}`), `internal/pear/services/services.go`
- Modify: `e2e/` and dev config that set `mcp_google_*` / `mcp_slack_*` (grep `MCP_GOOGLE\|MCP_SLACK\|mcp_google\|mcp_slack` repo-wide, excluding `external/`)
- Test: `internal/pear/services` tests that build services, `cmd/pear/pear_test.go`

**Interfaces:**
- Consumes: `google.App`, `slack.App`, `slack.EncodeSecret`, `helpers.EncodeClientSecret`, `credentials.WithClients`.
- Produces: `services.go` passes `credentials.WithClients` with an entry per
  app whose client ID flag is set. The interim preset wiring from Task 3
  still reads the same config fields until Task 8.

- [ ] **Step 1: Write a failing test**: services built with `CredentialGoogle` set → `ConnectOptionFor(org, google.Drive)` is `ConnectRedirect`; unset → `ErrNoClient`.
- [ ] **Step 2: Run** — expect FAIL.
- [ ] **Step 3: Implement** with the flag names in Global Constraints; usage strings say the client is shared by all orgs and name both redirect URIs (`/mcp-oauth/callback`, `/oauth/credential-callback`).
- [ ] **Step 4: Run** `go build ./... && go test ./internal/pear/... ./cmd/pear/...` — expect PASS.
- [ ] **Step 5: Commit** "Configure Habitat's credential clients from flags".

### Task 8: The MCP door

**Files:**
- Create: `internal/credentials/providers/github/provider.go` (+ test): `ID "github.com"`, `Name "GitHub"`, form connector with one secret field `token`, `Authorize` bearer, `Hosts` `api.github.com` and `api.githubcopilot.com`, `MCPURL "https://api.githubcopilot.com/mcp/"`
- Delete: `internal/mcpgateway/presets.go`
- Modify: `internal/mcpgateway/store.go`, `mcpgateway.go`, `session.go`, `debug.go` as needed; `internal/pear/handlers/mcp/add_server.go`; `internal/pear/services/services.go`
- Modify: `lexicons/network/habitat/mcp/addServer.json` (+ generated Go and TS), `defs.json` if it describes presets
- Modify: migrations via `migration-diff -- mcp_server_provider`
- Test: `internal/mcpgateway/*_test.go`, `internal/pear/handlers/mcp/mcp_test.go`

**Interfaces:**
- Consumes: `credentials.Registry.All/Get`, `Provider.MCPURL`,
  `Store.ConnectOptionFor`, `Store.ListConnections`, `Store.Transport`.
- Produces:
  - `mcpgateway.NewStore` takes the `*credentials.Registry`; `Option`,
    `WithPresetClients` and every `Preset*`/`App*` name are gone.
  - `NewServer.Provider credentials.ProviderID` replaces `NewServer.Preset`.
    `serverRow.Provider` column `provider`, not null default `''`; partial
    uniqueness "one server per `(org_did, provider)` where provider is not
    empty" enforced in `AddServer` (`ErrProviderServerExists`) — a DB index
    only if both dialects' Atlas output supports it cleanly.
  - `AddServer` with `Provider`: unknown or `MCPURL == ""` →
    `ErrUnknownPreset`; `ConnectOptionFor` returns `ErrNoClient` →
    `ErrPresetNotConfigured`; `URL` is the provider's `MCPURL`; `AuthType`
    is `AuthTypeOAuth` for a redirect connector, `AuthTypeToken` for a form;
    no client row is written. Combining `Provider` with url, auth type or
    client fields → `ErrPresetConflict`.
  - A member's connection to a provider server is their oldest
    `ListConnections(org, member)` entry with that provider. `ListServers`
    reports connected from it. `StartAuthorization` / `ConnectWithToken`
    create a member connection named `Provider.Name` (suffix ` 2`, ` 3` on
    `ErrNameTaken`). `Downstream` uses `Transport` with
    `Use{Consumer: ConsumerMCPGateway, Actor: member}`.
  - `RemoveServer` on a provider server deletes no connection.
    `DisconnectServer` deletes the member's connection.
  - Custom servers behave as after Task 3.
- Lexicon: `preset`'s `knownValues` become `slack.com`, `drive.google.com`,
  `calendar.google.com`, `mail.google.com`, `cloud.google.com`, `github.com`;
  the description says the value is a credential provider ID.

- [ ] **Step 1: Write failing tests** in `internal/mcpgateway`:
  - `TestAddProviderServer`: `Provider: slack.ID` with a Habitat client → URL `https://mcp.slack.com/mcp`, OAuth, no row in `credential_clients`.
  - `TestAddProviderServerNotConfigured` → `ErrPresetNotConfigured`; `TestAddProviderServerTwice` → `ErrProviderServerExists`; `TestAddProviderServerConflict` → `ErrPresetConflict`.
  - `TestExistingConnectionConnectsServer`: member already has a `slack.com` connection → `ListServers` shows connected, no sign-in.
  - `TestDownstreamCarriesConnectionToken`: the request reaching a fake MCP host has the member connection's bearer token.
  - `TestRemoveProviderServerKeepsConnection`, then re-add → connected.
  - `TestDisconnectDeletesConnection`.
  - `TestGitHubTokenServer`: `Provider: github.ID`, `ConnectWithToken` creates a `github.com` member connection.
  - `TestCustomServerStillDiscovers` (existing discovery test, adapted).
- [ ] **Step 2: Run** `go test ./internal/mcpgateway/...` — expect FAIL.
- [ ] **Step 3: Implement**; remove the Task 3 interim preset branch; update the handler and lexicon; regenerate.
- [ ] **Step 4: Generate and rehash the migration.**
- [ ] **Step 5: Run** `go build ./... && go test ./internal/... ./cmd/pear/...` — expect PASS. `grep -rn 'PresetClient\|presetServers\|AppGoogle\|AppSlack' internal cmd` prints nothing.
- [ ] **Step 6: Commit** "MCP gateway takes presets from credential providers".

### Task 9: Frontends and consent show the new names

**Files:**
- Modify: `typescript/apps/app/src/lib/mcpConnectors.ts`, `src/routes/_member/g.$org/mcp.new.tsx`, `src/server/fns/mcp.ts`; `typescript/apps/brain/src/lib/connectors.tsx`, `src/components/McpServersEditor.tsx` — `preset` values become the provider IDs in Task 8's lexicon
- Modify: `internal/oauthserver` consent props and `pear-pages` `CredentialSection` — show `Provider.Name` and each connection's `Account` (falling back to its name); the disconnect control on the app's MCP page says disconnecting removes the member's account connection
- Test: the existing TS tests for those files; `internal/oauthserver` consent tests

**Interfaces:**
- Consumes: `Registry.Get(id).Name`, `Connection.Account`.
- Produces: consent credential entries carry `providerName string` and, per
  connection, `account string`.

- [ ] **Step 1: Write failing tests**: an `oauthserver` consent test asserting the entry for `drive.google.com` has `providerName == "Google Drive"` and a connection's `account`; update TS fixtures to the new preset values.
- [ ] **Step 2: Run** `go test ./internal/oauthserver/...` and `moon run :test` for the TS projects touched — expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `moon run :build :test :lint-check :format-check` — expect PASS; revert the go.mod/go.sum rewrites.
- [ ] **Step 5: Commit** "Show provider names and accounts; use provider IDs as MCP presets".

### Task 10: XRPC methods for apps to list and remove

**Files:**
- Create: `lexicons/network/habitat/credential/{listProviders,listConnections,disconnect,listClients,deleteClient}.json` (+ generated Go in `api/habitat` and TS in `typescript/api`)
- Create: `internal/pear/handlers/credential/{list_providers,list_connections,disconnect,list_clients,delete_client,decoder}.go`, `credential_test.go` — mirror `internal/pear/handlers/mcp`
- Modify: `internal/pear/routes/routes.go`, `internal/atgrp/habitat.go` (`MemberMethods` gains `listProviders`, `listConnections`, `disconnect`; `ConfigureMethods` gains `listClients`, `deleteClient`), `typescript/internal/src/atgrp` method descriptions if they enumerate methods
- Test: `internal/pear/handlers/credential/credential_test.go`, `internal/atgrp/habitat_test.go`

**Interfaces:**
- Consumes: `Registry.All`, `Store.ConnectOptionFor`, `Store.ListConnections(ctx, org, member)` (called for `""` and for the caller), `Store.DeleteConnection`, `Store.ListClients`, `Store.DeleteClient`, `Groups.AllowsCredential(ctx, org, member, provider, connectionID, scope.CredentialManage)`, `handlers.GroupHostCaller`, `handlers.RequireGroupMethod`.
- Produces: the five methods with the output shapes in the spec's "Public
  API for apps" table. Errors: `Forbidden` (403) for `disconnect` on an org
  connection without `manage`; `ConnectionNotFound` (404), also returned for
  another member's connection; `ClientInUse` (409); `ClientNotFound` (404).
- `listProviders.available`: true for a form connector; for a redirect
  connector, `ConnectOptionFor` did not return `ErrNoClient`.

- [ ] **Step 1: Write failing tests** in `credential_test.go`:
  - `TestListProviders`: includes `slack.com` with `name "Slack"`, `connect "redirect"`, `mcp true`; excludes `mcp`, `generic-api-key`, `ollama`; `available` false for `drive.google.com` with no client and true once Habitat's client is configured.
  - `TestListConnections`: a member sees org connections and their own member connections, not another member's, and no `generic-api-key` connection; `ownClient` true for a connection made with the org's client.
  - `TestDisconnectOwn`; `TestDisconnectOrgNeedsManage` (member without the policy → 403, admin → 200 and the connection is gone); `TestDisconnectOtherMembers` → 404.
  - `TestListClientsNoSecret` (response body does not contain the secret bytes; `providers` for app `google` lists the four product IDs); `TestDeleteClientInUse` → 409.
  - `TestMemberCannotListClients` → 403 from `RequireGroupMethod`.
  - In `internal/atgrp`: `GrantBuiltinMethods` adds the five methods to an existing group's roles.
- [ ] **Step 2: Run** `go test ./internal/pear/handlers/credential/ ./internal/atgrp/` — expect FAIL.
- [ ] **Step 3: Implement**; regenerate lexicon code.
- [ ] **Step 4: Run** `moon run :build :test :lint-check :format-check` — expect PASS; revert the go.mod/go.sum rewrites.
- [ ] **Step 5: Commit** "Add credential XRPC methods to list providers and connections".
