# Credential providers, clients and the MCP door — design

Date: 2026-12-18. Builds on
[the credential store](./2026-12-16-credential-store-design.md) and
[credential scopes](./2026-12-17-credential-scopes-design.md). Where this
document and those disagree, this one wins.

Calls I made without asking are marked **(call)**.

## Intent

Slack and Google exist in pear only as MCP presets: a sign-in to the Slack
MCP server is a connection under the generic `mcp` provider, tied to one
server URL, that nothing else can use. The connectors work is about to add a
second Slack app and a second Google client next to them. Before that
happens, give pear one model for a connector type like Slack or Google Drive
that every consumer shares: the MCP gateway, the LLM gateway, and apps that
ask for `credential:` scopes.

## Goals

1. An org can hold several connections of one connector type (two Slack
   workspaces, three Google accounts).
2. A connection's token serves both the vendor's API and the vendor's MCP
   server where the vendor accepts that. There is one connection, not two.
3. A connector type can use Habitat's own OAuth client, so an org sets up
   nothing, and an org can still supply its own client instead.
4. Connector types and their instances have stable identities that consumers
   can list and that scopes name.
5. Google's products ask for their own scopes. Each product is its own
   connection, so no connection ever needs more scopes later.
6. Fewer concepts than today, in ordinary Go.

## Non-goals

- Migrating existing grants, MCP integrations or MCP connections. Members
  sign in to MCP servers again.
- The XRPC methods an app uses a credential through (`proxy`,
  `getAccessToken`, `verifyWebhook`). They stay in the scopes design; this
  document only fixes what they will see.
- The pages where a person connects an account or enters a client. They are
  in the pear session and connection page design.
- One MCP server reaching several of a member's accounts at once.
- Passing Google's verification for a shared client with restricted scopes.
  That is an operations task; orgs can use their own client until it is done.

## Anti-goals

- A second copy of any vendor's OAuth client, flags or sign-in code.
- A consumer that has to know whether a client is Habitat's or the org's.
- A scope grammar change.

## What is complicated today

| Today | Problem |
|---|---|
| `credentials.WithPresets` (per provider, not wired), `credentials.WithPresetSecrets` plus `integrationRow.Preset` (per app name), `mcpgateway.presetServers` and `WithPresetClients` | Three mechanisms for "pear holds the client". `services.go` passes the same Google client five times. |
| A Slack MCP preset is an integration and connections under provider `mcp`, found by the name `mcp:<server>` and checked with `isFor` | The token belongs to the server, not to Slack. `credential:slack.com` can never cover it. |
| Provider ID `google.com` is the Gemini API key | No ID left for Google's account products. |
| `credential_grants` rows for pear's gateways, scopes for apps | Two permission systems. The gateways are pear's own code. |
| Optional interfaces found by type assertion (18 sites); `Requestable` means "the ID contains a dot" | What a provider can do is not visible where it is defined, and the repo's Go rules discourage assertions. |
| An integration stores scopes and endpoints per org | For a vendor these are facts about the vendor, the same for every org. |

## Approaches

**Sharing a token between the API and MCP**

- **A. One connection, two doors (chosen).** A provider may declare an MCP
  server URL. Its host joins the hosts the connection's credential may be
  sent to, and the MCP gateway uses the member's connection for that
  provider. One sign-in, one revoke.
- B. Separate API and MCP connections over a shared token row. Matches "two
  things that share", but adds a table and a rule for keeping them in step,
  for no behaviour A lacks.
- C. Leave MCP under the generic `mcp` provider. Two sign-ins and two clients
  per vendor. This is what the design exists to remove.

**What a connector type is**

- **One provider per product, identified by its domain (chosen).**
  `drive.google.com` and `calendar.google.com` are separate providers that
  share one OAuth client. Scopes are fixed per provider, the scope grammar is
  untouched, and "which Google product" needs no new field anywhere.
- One provider per vendor with a product parameter on the connection. The
  scope grammar would need a product selector, and every consumer would need
  to filter by it.
- One provider per vendor with incremental scopes on one connection. A
  connection's reach then changes over time, and a role policy for "Google"
  cannot tell Drive from Gmail.

**Permissions for pear's own gateways**

- **No grant rows (chosen).** The store checks what is true of every use
  (below). Whether this consumer may use this connection is decided by the
  caller: a scope for an app, ownership for a gateway.
- Keep grant rows for gateways only. Less change, two systems.

## Concepts

Four nouns. Each has one job.

- **Provider**: Go code for one product at one vendor. Its ID is the
  product's domain. This is the connector type.
- **App**: the OAuth application a provider signs in through, named by an
  `AppID` such as `google` or `slack`. Several providers can name one app.
- **Client**: credentials for an app: a client ID and a secret. Habitat's
  client for an app comes from flags. An org may register its own client for
  the same app, and then that org uses it.
- **Connection**: one signed-in account at one provider, owned by an org or
  by a member of it. This is the instance.

Integrations, presets and grants go away.

## Providers

A provider is a value. What it can do is the set of fields that are not nil,
visible where the provider is defined.

```go
// Provider is one product at one vendor.
type Provider struct {
	ID   ProviderID // the product's domain: "slack.com", "drive.google.com"
	Name string     // for people: "Slack", "Google Drive"
	App  AppID      // the OAuth app it signs in through; "" for none

	// Private providers serve pear's own gateways. Apps cannot request them
	// and role policies naming them grant nothing.
	Private bool

	// Hosts the connection's credential may be sent to.
	Hosts func(Params) ([]HostRule, error)
	// MCPURL is the vendor's MCP server that accepts this provider's
	// credential, or "". Its host must be covered by Hosts.
	MCPURL string

	Authorizer Authorizer // required
	// How an account is connected. At least one is set.
	Redirect RedirectConnector
	Form     FormConnector

	Refresher    Refresher
	Exporter     TokenExporter
	Verifier     WebhookVerifier
	TLS          TLSConfigurer
	AfterConnect ConnectHook
	Disconnecter Disconnecter
}
```

- The field types are today's interfaces, unchanged apart from `Authorizer`,
  which is the `Authorize` method split out of the old `Provider` interface.
  `helpers.OAuth2` still implements several of them; a provider assigns the
  one value to each field it wants.
- `NewRegistry` rejects a provider with no ID, no `Authorizer`, no `Hosts`,
  no connector, a `Redirect` connector with no `App` (except a `Private`
  provider, see `mcp` below), or an `MCPURL` whose host `Hosts(nil)` does not
  cover. **(call)** These are programmer errors, caught at startup.
- `Registry.Requestable(id)` becomes "registered and not `Private`".
- `Registry.All()` returns the providers in ID order, for listing.
- `Hosts` loses its second argument. Nothing vendor-specific varied by org.
- The store reads fields instead of asserting types. The `Supports` method
  stays: token needs `Exporter`, verify needs `Verifier`.

### The provider set

| ID | Name | App | Connect | MCP | Notes |
|---|---|---|---|---|---|
| `slack.com` | Slack | `slack` | redirect | `https://mcp.slack.com/mcp` | Verifies Events API webhooks. |
| `drive.google.com` | Google Drive | `google` | redirect | `https://drivemcp.googleapis.com/mcp/v1` | |
| `calendar.google.com` | Google Calendar | `google` | redirect | `https://calendarmcp.googleapis.com/mcp/v1` | |
| `mail.google.com` | Gmail | `google` | redirect | `https://gmailmcp.googleapis.com/mcp/v1` | |
| `cloud.google.com` | Google Cloud | `google` | redirect | `https://cloudcli.googleapis.com/mcp` | |
| `github.com` | GitHub | none | form (token) | `https://api.githubcopilot.com/mcp/` | Today's token preset. |
| `ai.google.dev` | Gemini | none | form (key) | none | Was `google.com`. |
| `openai.com`, `anthropic.com` | | none | form (key) | none | Unchanged. |
| `mcp` | | per server | redirect or form | none | Private. Custom MCP servers. |
| `generic-api-key`, `ollama` | | none | form | none | Private. Unchanged. |

- The four Google products live in one package, `providers/google`, built
  from one table of `{ID, Name, Scopes, Hosts, MCPURL}` by one constructor.
  Adding a product is adding a row.
- Gemini moves to its own package `providers/gemini`. A one-line migration
  renames `google.com` to `ai.google.dev` on connection rows so stored LLM
  keys keep working. **(call)** Role policies and tokens naming `google.com`
  are not migrated: `google.com` is no longer a provider, so they grant
  nothing, silently, as any policy naming an unknown provider does.
- The API hosts and OAuth scopes of each row are the builder's to fill in
  from the vendor's documentation; the MCP URLs above are today's presets.

### Scopes depend on the owner

An org connection and a member connection of one provider can ask for
different vendor scopes. `BeginInput` gains the owner:

```go
type BeginInput struct {
	State, RedirectURI string
	Member             syntax.DID // "" for an org connection
	Params             Params
	Client             Client
}
```

- **Slack.** An org connection installs the app with bot scopes and holds the
  bot token; this is what a connector uses. A member connection asks for user
  scopes and holds the member's user token; this is what the Slack MCP server
  uses. Same provider, same app, same `Authorize`: always
  `Authorization: Bearer <token>`, whatever token type Slack reports.
  The two flows use different Slack endpoints: an org connection goes
  through `https://slack.com/oauth/v2/authorize` and `oauth.v2.access`, a
  member connection through `https://slack.com/oauth/v2_user/authorize` and
  `oauth.v2.user.access`.
- **Google.** A product's row holds the scopes for each owner; they may be
  the same.

## Clients

```go
// Client is the credentials of an App at its vendor.
type Client struct {
	ID      string
	Secrets map[string]string // provider-defined keys; sealed by the store
	Config  Params            // non-secret, provider-defined
}
```

`Source.Integration` and `CompleteInput.Integration` become `Client`, of this
type; `IntegrationConfig` is removed. A provider with no app gets the zero
`Client`.

- **Habitat's clients** are given to the store once:
  `credentials.WithClients(map[AppID]Client)`. `services.go` builds the map
  from flags, one entry per app.
- **An org's client** is a row in `credential_clients`:
  `{id, org_did, app, name, client_id, secret_enc, config, created_at,
  updated_at}`, unique on `(org_did, app, name)`. A vendor app has one client
  per org, with `name` empty. Store methods: `PutClient`, `DeleteClient`,
  `ListClients`. Like integrations today, no method returns a secret.
  `PutClient` on an existing client updates it in place. Changing its
  client ID while a connection uses it fails with `ErrClientInUse`, because
  those connections' refresh tokens belong to the old ID; rotating the
  secret is always allowed. **(call)**
- **Which client a connection uses** is recorded on the connection, because
  a refresh token only works with the client that obtained it:
  `connectionRow.ClientID`, empty for Habitat's.
  - Connecting: the org's client for the provider's app if it has one,
    otherwise Habitat's. Neither: `ErrNoClient`, and consent shows the
    provider as unavailable, as it does for `ErrNoIntegration` today.
  - Using: the connection's recorded client.
  - `DeleteClient` fails with `ErrClientInUse` while a connection uses it, as
    `DeleteIntegration` does today.
  - Registering an org client leaves connections made with Habitat's client
    working; new and reconnected ones use the org's. **(call)**
- **Secrets hold whatever the app has.** Slack's is the client secret plus
  the signing secret, as the connectors branch already does.
- **Scopes and endpoints are not in the client.** They belong to the
  provider. The one exception is the private `mcp` provider, next.

### Custom MCP servers

A custom server has its own authorization server, found by discovery, and
its own client, registered dynamically or supplied by the admin. The `mcp`
provider has no fixed app, so its client is named explicitly:

- The gateway stores the discovered endpoints, scopes and client as a client
  row with app `mcp` and `name` set to the server's name. The endpoints and
  the scopes (space-separated, under `scopes`) go in the row's `Config`,
  next to the keys `helpers.MCPOAuthEndpoints.Config` writes today.
- `ConnectInput.Client` names that row. For every other provider the field
  is empty and the store picks the client as above.

The `generic-api-key` provider's header name and format, which
`helpers.APIKey` reads from the integration's config today, move to the
connection's params: they describe one key, and the provider has no client.
**(call)**

This is today's per-server integration under a truer name. The `mcp`
provider's code is unchanged apart from reading `Client` instead of
`Integration`.

### Flags

| New | Replaces |
|---|---|
| `credential_google_client_id`, `credential_google_client_secret` | `mcp_google_client_id`, `mcp_google_client_secret` |
| `credential_slack_client_id`, `credential_slack_client_secret`, `credential_slack_signing_secret` | `mcp_slack_client_id`, `mcp_slack_client_secret` |

The old names are removed, so the deployment's environment changes with this
release. **(call)** The Google client stays separate from the one for Google
sign-in (`google_client_id`): sign-in asks for identity only, and keeping
Drive and Gmail scopes off that client keeps its consent screen and its
verification simple. **(call)** Both callback paths stay (`/mcp-oauth/callback` and
`/oauth/credential-callback`); each shared client registers both as redirect
URIs.

## Connections

The table keeps its shape. `integration_id` becomes `client_id`.

```go
type Connection struct {
	ID       ConnectionID
	Org      syntax.DID
	Member   syntax.DID // "" for an org connection
	Provider ProviderID
	Name     string // unique per owner; the admin's or member's label
	Account  string // who signed in, from the vendor: a workspace, an email
	Status   Status
	// ...expiry and refresh fields as today
}
```

- **Several per owner** already works: names are unique per owner, IDs are
  what scopes and consumers hold.
- **`Account`** is new, in its own column. A provider reports it at connect
  time in the params it returns, under the reserved key `account`; the store
  moves it to the column and does not keep it in the params. It is
  what lets a person tell two Slack connections apart. Empty when a provider
  has nothing to report.
- **What a consumer sees** of a connector type and its instances:
  - a type: `Provider.ID` and `Provider.Name`, from `Registry.All()`;
  - an instance: `Connection.ID`, `Name`, `Account`, and the hosts.
  The future `listConnections` method returns exactly these plus the actions
  the session's scopes allow. The consent page shows `Name` and `Account`
  instead of a bare domain.

## Using a connection

`credential_grants`, `Grant`, `Revoke`, `ListGrants` and the grant lookup in
`authorize` are removed. `Use` keeps its fields; the consumer and actor are
still recorded on every event.

The store checks, on every `Transport`, `AccessToken` and `VerifyWebhook`:

1. The connection exists in `Use.Org` and is active.
2. The consumer is not paused for the org.
3. A member connection is used only by an internal consumer, only on behalf
   of its owner (`Use.Actor` is the owning member), and only while that
   member is still in the org.
4. A connection of a `Private` provider is used only by an internal
   consumer.
5. Host, redirect and private-network rules, as today.

The caller decides the rest before calling:

- **An app** is checked against its session's scopes
  (`AllowsCredential(provider, connection, action)`) by the XRPC handler in
  the scopes design. Apps only ever reach org connections of requestable
  providers; rules 3 and 4 enforce it.
- **The MCP gateway** uses the calling member's own connection.
- **The LLM gateway** uses the org connection its own row names.

Rules 3 and 4 are new and replace what a grant row used to say. **(call)**
Rule 3 is stricter than today, where a granted internal consumer may use a
member connection for any actor. The MCP gateway already passes the member
as the actor; the builder checks every other internal caller and the refresh
job before removing grants.

## The MCP door

An MCP server an org adds is one of two kinds.

- **A provider's server.** The admin names a provider that has an `MCPURL`.
  The server row stores the provider ID and nothing about OAuth.
  - `addServer`'s `preset` field carries the provider ID (`slack.com`,
    `drive.google.com`); the old preset names are gone. **(call)**
  - The presets offered are `Registry.All()` filtered to providers with an
    `MCPURL` whose connect flow can run: a form connector, or a client for
    its app (Habitat's or the org's).
  - An org has at most one server per provider. **(call)**
  - A member connects by signing in to the provider: an ordinary member
    connection, named after the provider. If the member already has a
    connection of that provider, the server is connected with no sign-in.
    The connect flow is the provider's: a redirect for Slack and Google, a
    token form for GitHub. The server's auth type is derived from it, not
    stored.
  - The gateway reaches the server through `Transport` on the member's
    connection. With several connections of the provider it uses the oldest.
    **(call)**
  - Removing the server leaves the member's connection alone: it is the
    member's account at the vendor, not the server's. Disconnecting from the
    MCP page deletes the connection, and says so.
- **A custom server.** URL and auth type from the admin, discovery and a
  client row as above, member connections under the `mcp` provider named for
  the server. This is today's behaviour without presets.

`mcpgateway` loses `Preset`, `presetServers`, `PresetClient`,
`WithPresetClients`, `applyPreset` and the `App*` constants, and takes the
registry instead. `serverRow` gains `provider` and renames `integration_id`
to `client_id`.

## Public API for apps

An app such as the Habitat app shows the catalog of connector types and the
org's connections, and removes them. It never shows a form that takes a
secret: connecting and client setup happen on pear's own pages (see
[the pear session and connection page design](./2026-12-18-pear-session-and-connection-page-design.md)).

These XRPC methods follow the MCP methods' pattern: called through the group
host by a member (`handlers.GroupHostCaller`), gated by an `rpc:` permission
on the member's roles (`handlers.RequireGroupMethod`), each taking `org`.

| Method | Who | Returns or does |
|---|---|---|
| `network.habitat.credential.listProviders` (query) | members | Every provider that is not `Private`: `{id, name, connect, mcp, available}`. `connect` is `redirect` or `form`. `mcp` says it has an MCP server. `available` is false when it needs a client and neither the org nor Habitat has one. |
| `network.habitat.credential.listConnections` (query) | members | The org's connections and the caller's own member connections, private providers left out: `{id, provider, name, account, owner, status, ownClient}`. `owner` is `org` or `member`. `ownClient` is true when the connection uses the org's client. |
| `network.habitat.credential.disconnect` (procedure) | members | Deletes one connection. The caller's own member connection: always. An org connection: only if the caller's roles allow `manage` on it, otherwise `Forbidden`. |
| `network.habitat.credential.listClients` (query) | admins | The org's own clients: `{id, app, clientId, providers}`, where `providers` are the IDs of the providers that sign in through that app. Never a secret. |
| `network.habitat.credential.deleteClient` (procedure) | admins | Deletes an org client. `ClientInUse` while a connection uses it. |

- "Members" means the method is in `atgrp.MemberMethods`; "admins" means
  `atgrp.ConfigureMethods`. `GrantBuiltinMethods` gives existing groups'
  roles the new methods, as it does for every method added there.
- `listConnections` here is the management view. It replaces
  `listOrgConnections` in the scopes design. The view of an app session
  limited by its `credential:` scopes, which that design also called
  `listConnections`, becomes `network.habitat.credential.listUsable` when it
  is built. **(call)**
- `startConnection` and `connectWithForm` from the scopes design are not
  built: they would carry secrets through the app.
- Org connections are listed to every member, not only to managers: the list
  holds names and accounts, no secrets, and members need to see what the org
  has connected. **(call)**

## Schema

No data is carried over except the Gemini rename. The grants table is
dropped in rollout step 1; everything else here happens in step 3.

- Drop `credential_grants`.
- `credential_integrations` becomes `credential_clients` with the columns
  above. Existing rows are deleted: all of them are MCP integrations.
- `credential_connections.integration_id` becomes `client_id`. Rows of
  provider `mcp` are deleted. Rows of provider `google.com` become
  `ai.google.dev`.
- `mcp_servers` gains `provider`, renames `integration_id` to `client_id`.
  OAuth servers lose their client, so the migration deletes OAuth server
  rows; admins add them again. **(call)** Token and manual servers stay.

## Rollout

Each step ships on its own and leaves pear working.

1. **Drop grant rows.** Store rules 3 and 4, remove grants. Members see no
   change.
2. **Provider as a value.** Rewrite the six providers and the store's
   capability checks. No behaviour change.
3. **Clients, vendor providers and the MCP door, together.** Replace
   integrations and all three preset mechanisms with clients and the new
   flags; add Slack, the Google products and GitHub; rename Gemini; the
   gateway takes presets from the registry. These cannot be split: a preset
   has nowhere to get Habitat's client between the old mechanism and the
   new providers.

## Open risks

- **Slack's MCP server only serves Marketplace apps and apps internal to
  the workspace** (checked against
  https://docs.slack.dev/ai/slack-mcp-server/ on 2026-12-18). It takes user
  tokens from the same registered app that can also hold a bot install, so
  one `slack` app serves both. Habitat's shared Slack app must therefore be
  Marketplace-listed before its MCP door works for other workspaces; until
  then an org registers its own internal Slack app as its `slack` client.
  Slack does not support dynamic client registration.
- **Google's restricted scopes on Habitat's client** need Google's
  verification. Until then an org registers its own `google` client.
- **The connectors branch** has its own `slack` and `drive` providers and
  `slack_connector_*` flags. It rebases onto this: its Slack code becomes the
  org half of `slack.com`, its Drive provider becomes the org scopes of
  `drive.google.com`, and its GitHub provider merges with `github.com` here.

## Left to the builder

- Exact vendor scopes and API hosts per provider.
- Whether `Account` is filled in `Complete` or in `AfterConnect`, per
  provider.
- File layout inside `internal/credentials` after grants and presets go.
- The pear-pages and app UI text for presets, accounts and "disconnecting
  deletes your connection".

## Testing

- Registry: each rejection rule; `Requestable` and `All`.
- Clients: org client beats Habitat's; a connection keeps the client it was
  made with after the org registers one; `ErrNoClient`; `ErrClientInUse`.
- Use: an external consumer is denied a member connection; an internal
  consumer is denied another member's connection; a departed member's
  connection is denied.
- Slack: org connect asks for bot scopes, member connect for user scopes;
  `Bearer` is sent for both; webhook verification with the app's signing
  secret.
- Google: two products connect as two connections with their own scopes
  through one client.
- MCP: a provider server with an existing member connection is connected
  with no sign-in; the gateway's request to the MCP host carries the
  connection's token; removing the server keeps the connection; a custom
  server still discovers, registers and connects.
- Consent: a provider with only Habitat's client offers the redirect; one
  with neither client shows as unavailable.
