# Credential store — design

Status: draft for approval. Date: 2026-12-16.

Items marked **(call)** are the designer's decisions, not something the owner
stated. Everything else under "Decided" came from the owner.

Reference material: `external/nango` (how Nango stores credentials and grants
access to them), the external-connectors design
(`docs/superpowers/specs/2026-12-15-external-connectors-design.md` on branch
`claude/external-connectors-design`), and pear's existing stores listed under
"Current state".

## Intent

Pear already holds third-party secrets in five places, each built for one
feature. The owner wants one generic credential store in pear that MCP servers
and future connectors (Slack, GitHub, Drive, Notion) can rely on, and that
grants access to a credential in a controlled way: a consumer gets exactly the
access an admin or member approved, and removing the consumer, the member or
the connection cuts that access.

This reverses one decision of the connectors design, which says "Source
secrets and webhooks stay out of pear" and has each connector hold its own
source token. With this store, source credentials live in pear; webhooks still
arrive at the connector.

## Current state

All of these encrypt with one global key (`pds_cred_encrypt_key`, NaCl
secretbox, `internal/encrypt/cbor.go`), with no key ID, no rotation and no
binding of a ciphertext to its row.

| Store              | Where                                                     | Owner         | Notes                                                                                                                                  |
| ------------------ | --------------------------------------------------------- | ------------- | -------------------------------------------------------------------------------------------------------------------------------------- |
| LLM API keys       | `internal/llmgateway/store.go`, table `llm_connections`   | org           | inline `api_key_enc`; key never leaves pear; base-URL change requires re-sending the key                                               |
| MCP server config  | `internal/mcpgateway/store.go`, table `mcp_servers`       | org           | inline `oauth_client_secret_enc`; preset client secrets come from flags                                                                |
| MCP member tokens  | `internal/mcpgateway/vault.go`, keyval `mcp_oauth_tokens` | member in org | refresh deduplicated per process only; rotating refresh tokens can race across instances; `Downstream` does no membership check itself |
| PDS OAuth sessions | `internal/pdsoauth/store.go`, keyval `pds_oauth_sessions` | user          | refresh by indigo                                                                                                                      |
| Google login       | `internal/login/google.go`, keyval `google_credentials`   | email         | written, never read outside tests                                                                                                      |

None has an audit log, a record of which consumer may use which credential, or
a refresh lock that works across pear instances.

## Decided

- **One generic credential store in pear**, used by the MCP gateway and by
  external connectors.
- **A consumer reaches a credential in two ways, each its own grant:**
  - _Proxy_ (the default): the consumer asks pear to call the provider; pear
    injects the credential and the secret never leaves pear.
  - _Token_: the consumer receives a short-lived access token. It never
    receives a refresh token or a client secret. An admin sees this as a
    separate, stronger permission when approving.
- **Access is granted per consumer and per connection**, and is controlled:
  revocable, checked live, and recorded.
- **The app registered at a provider comes from pear or the org.** Pear hosts
  the OAuth callback, so the provider app's secrets (client secret, Slack
  signing secret) live in pear. They come from pear's presets, set by flags,
  or from an org admin registering their own app. Connector vendors cannot
  supply them.
- **No admin-configurable plain OAuth 2 provider.** A new plain-OAuth source
  is a Go provider built on the `OAuth2` helper.
- **Auth methods are code.** Each connector's source can have its own auth
  method, and a new one is added by writing code. The standard paths (OAuth 2
  code flow, API key, basic auth) are helper utilities a provider builds on,
  not the only shapes allowed.

## Goals

- One implementation of storage, encryption, refresh and access checks for
  third-party credentials.
- A connector or MCP consumer can only use connections explicitly granted to
  it, in the ways granted.
- Removing or pausing an app, removing a member, or deleting a connection ends
  access at the next request.
- Every use, token read and denial is recorded with who did it.
- Keys can be rotated.

## Non-goals

- Moving PDS OAuth sessions or Google login credentials into the store. They
  are pear's own sign-in sessions, not credentials granted to consumers.
  **(call)**
- Receiving provider webhooks in pear. Connectors keep their webhook
  endpoints; pear only verifies signatures.
- A catalog of hundreds of providers. Providers are added as connectors and
  MCP presets need them.
- Running connector code in pear.
- KMS envelope encryption. The key ID makes it possible later. **(call)**

## Anti-goals

- A general "read my secret" API. If a consumer can fetch a refresh token,
  client secret, API key or webhook secret, the design has failed.
- Access enforced by convention at call sites (today's `Downstream`). Checks
  live inside the store's entry points.
- A proxy that can be pointed at an arbitrary host or made to echo a secret.

## Approaches

1. **Adopt Nango as a service next to pear.** Fastest to a large provider
   catalog. Rejected: its tenancy is account → environment with API keys, not
   org DIDs, roles and OAuth clients, so every access decision would be made
   twice; it needs Redis and its own Postgres; and it has no key rotation.
2. **Proxy only.** Strongest control. Rejected by the owner: connector
   backfills would send every provider call through pear, and provider SDKs
   could not be used.
3. **Generic store in pear with proxy and token grants** (chosen). Reuses
   pear's callers, roles, OAuth clients and database. Costs: pear owns
   provider code and an outbound proxy.
4. **Keep credentials in connectors, pear only stores encrypted blobs for
   them.** Rejected: pear could not refresh, revoke or audit, which is the
   point.

## Design

A new package `internal/credentials`. Names below are proposals; the builder
may adjust them to fit the code.

### Concepts

- **Provider**: Go code registered with the store, one per source (see
  "Providers are code"). It owns everything specific to how that source
  authenticates.
- **Integration**: an org's configuration of a provider: its app at the
  source. For most providers that is an OAuth client ID, encrypted client
  secret and scopes; the secret part is provider-defined and encrypted as a
  blob, so it can also be a partner certificate and key. A preset integration uses pear's own
  client from flags (today's `mcp_google_client_secret` etc.) and has no row
  secret. Integrations are created from pear presets or by an org admin
  registering their own app at the provider. A third-party connector vendor
  cannot supply its own client secret: no consumer writes integration
  secrets.
- **Connection**: one authenticated account at a provider.
  - Owner is an org, or a member within an org (`org_did`, optional
    `member_did`). Org connections serve connectors and shared API keys;
    member connections serve per-member MCP servers.
  - Holds: provider, integration, non-secret parameters (workspace ID, host),
    the encrypted credential, status (`active`, `needs_reauth`, `revoked`),
    access-token expiry, refresh failure tracking.
- **Grant**: permission for one consumer to use one connection.
  - Consumer is an OAuth `client_id`, or one of pear's internal consumers
    (`pear:mcp-gateway`, `pear:llm-gateway`).
  - Actions: any of `proxy`, `token`, `verify`.
  - Records who granted it and when.

### Providers are code

How Nango does it, for reference (`external/nango/packages`):

- Most providers are data only: an entry in `providers/providers.yaml` picks
  an auth mode and sets knobs (`authorization_params`, `token_params`,
  `refresh_params`, `token_response` paths, header templates).
- Each auth mode is code: one controller per mode
  (`server/lib/controllers/auth/postApiKey.ts`, `postTwoStep.ts`,
  `postJwt.ts`, `postSignature.ts`, ...) and helpers in `shared/lib/auth`
  (`githubApp.ts`, `jwt.ts`, `signature.ts`, `aws-sigv4.ts`).
- Providers whose OAuth deviates are handled in
  `shared/lib/clients/provider.client.ts`: one class with `switch
(provider)` in `getToken` and `refreshToken` and about fifty
  `createXToken`/`refreshXToken` methods.
- Extra per-provider steps are hook scripts named from the YAML and kept in
  `server/lib/hooks/connection/providers/<name>/`: `post-connection.ts`
  (e.g. Calendly looks up the organization ID and saves it on the
  connection), `credentials-verification.ts`, `pre-connection-deletion.ts`.
  A hook receives a handle limited to its own connection.

What pear takes from that: a per-provider directory, hooks around the
connection lifecycle, and a handle limited to the provider's own connection.
What it does not take: a YAML dialect, and a central switch on provider name.

In pear a provider is a Go value implementing a small required interface,
plus optional interfaces the store detects **(call on the exact split)**:

```go
// Required.
type Provider interface {
    ID() string
    // Hosts the credential may be sent to, given the connection's
    // non-secret parameters.
    Hosts(params Params) ([]HostRule, error)
    // Authorize adds the credential to an outbound request: a header, a
    // signature, whatever the source needs. It is called last, on the final
    // request, and may read the body (the store buffers it when asked), so
    // signing schemes that cover the body work.
    Authorize(req *http.Request, cred Credential, params Params) error
}

// Optional.
type RedirectConnector interface { // browser flows
    Begin(ctx, ConnectRequest) (redirectURL string, flow FlowState, err error)
    Complete(ctx, FlowState, callback url.Values) (Credential, Params, error)
}
type FormConnector interface { // API key, basic, anything typed in
    Fields() []Field
    Submit(ctx, values map[string]string) (Credential, Params, error)
}
type TLSConfigurer interface { // mutual TLS: a client certificate
    TLSConfig(cred Credential, integration IntegrationSecret) (*tls.Config, error)
}
type Refresher interface {
    Refresh(ctx, Credential, Params) (Credential, error)
}
type TokenExporter interface { // enables the token grant
    AccessToken(ctx, Credential, Params) (token string, expiresAt time.Time, err error)
}
type WebhookVerifier interface {
    VerifyWebhook(secret []byte, body []byte, headers http.Header) error
}
type ConnectHook interface { // e.g. look up the workspace ID
    AfterConnect(ctx, client *http.Client, params Params) (Params, error)
}
type Disconnecter interface { // revoke at the source
    BeforeDelete(ctx, client *http.Client, cred Credential) error
}
```

- `Credential` is a provider-defined value the store encrypts as an opaque
  blob; the store itself only reads its expiry. `IntegrationSecret` is the
  same for the integration: an OAuth client secret for most providers, a
  partner certificate and key for others. Every provider method that talks to
  the source receives both. A provider can keep whatever
  it needs: a token pair, an app private key and installation ID, a session
  cookie.
- The store owns everything that is not source-specific: persistence,
  encryption, the refresh lease, grants, the proxy, audit. A provider cannot
  skip those.
- Helpers in the package implement the standard paths as embeddable values:
  `OAuth2{AuthURL, TokenURL, Scopes, AuthStyle, ...}` (provides
  `RedirectConnector`, `Refresher`, `TokenExporter`, bearer `Authorize`),
  `APIKey{Header, Format}`, `Basic{}`, `HMACWebhook{Header, Prefix}`, and
  `MCPOAuth{}` (discovery and dynamic client registration, lifted from
  `internal/mcpgateway/oauth.go`). A Slack provider is `OAuth2` plus
  `HMACWebhook` plus an `AfterConnect`; a GitHub App provider is written by
  hand; a source with an odd token exchange overrides `Complete` and
  `Refresh` only.
- Enterprise sources were checked against this shape **(call)**:
  - _ADP_: client credentials plus mutual TLS on every call, token and API
    alike. The partner certificate, key and client secret are the
    integration secret; the customer's organization ID is a connection
    parameter; `TLSConfigurer` presents the certificate; `Refresher` mints a
    new token, there being no refresh token. No `TokenExporter`: a token is
    useless without the certificate, so ADP is proxy only.
  - _NetSuite token-based auth_: four long-lived secrets and an OAuth 1
    signature per request, computed in `Authorize`. Host is the account ID
    pattern. Proxy only.
  - _NetSuite and Oracle identity (IDCS) machine-to-machine_: a signed JWT
    assertion exchanged for a token. `FormConnector` takes the key or
    certificate; `Refresher` re-mints.
  - _Oracle Fusion/HCM_: basic auth or IDCS OAuth against a customer host
    matched by pattern.
  - _Oracle Cloud Infrastructure_: an RSA signature over headers and body
    digest, in `Authorize`.
    Not covered: sources that are not HTTP (an Oracle database connection) and
    on-premises systems on a private network, which the proxy refuses for
    external consumers.
- A connection also records when its long-lived secret expires (a
  certificate, a key), separately from access-token expiry, so the connection
  page can warn before it lapses.
- Providers live in `internal/credentials/providers/<name>/` and are
  registered in `cmd/pear/components.go`.
- Because a provider handles secrets, it runs inside pear. A connector
  running outside pear cannot bring its own auth code.
- Two providers are configurable by an org admin without a pear change:
  `mcp` (built on `MCPOAuth`; the admin supplies the MCP server URL and the
  endpoints are discovered, as today) and `generic-api-key` (the admin
  supplies the host, the header name and the value format, like Nango's
  `private-api-generic`). The host is fixed when the connection is created,
  and changing it requires supplying the credential again, as
  `llm_connections` does today.
- There is no admin-configurable plain OAuth 2 provider. Nango has none
  either: an admin-typed token URL lets pear be pointed at an arbitrary host
  with a client secret, and real sources deviate too often for one to work
  reliably. A new plain-OAuth source is a small Go provider built on the
  `OAuth2` helper, contributed to pear.

### Who may do what

- **Create, update or delete an integration or org connection, and grant or
  revoke access to it:** a caller allowed a new configure-level method on the
  org (added to `atgrp.ConfigureMethods`).
- **Create or delete a member connection:** the member, if the org's roles
  allow the member-level method (as `mcp.startAuthorization` today). The
  member's connection is granted to pear's MCP gateway on creation. Member
  connections are usable only by pear's internal consumers; external apps use
  org connections. **(call)** Connectors are per-org today; granting a
  member's connection to an external app needs its own consent design.
- **A grant covers the whole connection** for the actions it names. It
  cannot be narrowed to paths or provider scopes. **(call)** An org may hold
  several connections to the same provider account with different provider
  scopes when an app should get less.
- **Use a connection (proxy, token, verify):** the caller must present as the
  consumer, and all of these must hold at request time:
  1. a grant exists for (connection, consumer) with the action;
  2. the connection is `active`;
  3. the consumer is not paused or removed for the org (the connectors plan's
     `pauseApp`/`removeApp`);
  4. for a group session, the authorizing admin still holds the role, which
     `authn.GroupSession` already checks;
  5. for a member connection, the member is still a member of the org;
  6. the caller's token carries the matching `rpc:` scope.
- External consumers call with their existing pear OAuth session. No new
  token type is introduced. **(call)** Nango's connect-session and
  agent-session tokens solve a problem pear's OAuth sessions and scopes
  already solve.
- *Superseded by [credential scopes](2026-12-17-credential-scopes-design.md):
  apps request `credential:` scopes, and the "app can ask for a connection"
  page below is replaced by connecting during consent.*
- The scope grammar does not change **(call)**. An app requests
  `rpc:network.habitat.credential.proxy` and friends; which connections it
  may touch is the grant rows, not the scope string. The consent and app
  settings pages show the grants.

### Connecting an account

Pear hosts the flow, so the consumer never sees an authorization code or
secret.

- OAuth: `startConnection` returns an authorization URL; state is stored in
  the encrypted keyval with a ten-minute TTL and consumed once, as the MCP
  flow does today; one callback route completes any provider.
- API key, basic auth, GitHub App installation: submitted to pear over XRPC
  by the admin or member, write-only.
- An app can ask for a connection it needs: it sends the admin to a pear page
  naming the provider and the actions it wants; the admin connects the
  account and approves the grant in one step. The app learns the connection
  ID, never the credential.
- Reconnecting replaces the credential on the same connection, so grants
  survive a re-auth.

### Proxy

`POST /xrpc/network.habitat.credential.proxy` **(call on the shape)**: the
consumer names the connection, method, path, query, headers and body; pear
returns the provider's status, headers and body, streamed.

- The URL is built from the provider's `Hosts` and the caller's path. The
  caller cannot supply a host outside them. Redirects to another host are not
  followed.
- Pear applies the credential with the provider's `Authorize`, after caller
  headers are set. Caller-supplied `Authorization`, `Cookie` and
  `Proxy-Authorization` are rejected.
- Caller input is never interpolated as a template (Nango allows this and can
  leak a secret into a URL).
- For external consumers, outbound connections refuse private, loopback and
  link-local addresses, checked at dial time. Pear's internal consumers keep
  today's rules, which allow an admin-supplied private host (Ollama, a
  loopback MCP server). **(call)**
- If the provider implements `TLSConfigurer`, the outbound connection
  presents its client certificate; such connections are not pooled across
  connections.
- A 401 from the provider triggers one refresh and one retry.
- Response headers that would set cookies are dropped.
- Pear's own consumers (MCP gateway, LLM gateway) use the same check and
  injection in process, through an `http.RoundTripper` the store hands out
  for a (consumer, connection) pair; they do not go over HTTP to themselves.

### Token grant

`network.habitat.credential.getAccessToken` returns
`{accessToken, tokenType, expiresAt}` after the same checks, with action
`token`.

- Only for providers that implement `TokenExporter` and return an expiry. For a credential that does
  not expire (an API key, a Slack bot token without rotation), the `token`
  action cannot be granted, and the consent page says the app must use the
  proxy. **(call)**
- GitHub App connections return an installation token minted by pear; the app
  private key stays in pear.
- After revocation, exposure is at most one access-token lifetime.

### Webhook verification

`network.habitat.credential.verifyWebhook`: the connector sends the raw body
and signature headers; pear answers valid or not using the stored signing
secret and the provider's scheme. Action `verify`. The secret is stored on
the integration or the connection, whichever the provider issues it for.

### Refresh

- One code path for every OAuth connection.
- Pear runs on Postgres and SQLite, so the cross-instance lock is a lease
  column on the connection row, taken with a compare-and-set update
  **(call)**. After taking the lease, re-read the row and return if another
  instance already refreshed. In-process `singleflight` stays in front of it.
- Refresh when the token expires within a margin (provider-configurable,
  default five minutes).
- `invalid_grant` sets `needs_reauth` and keeps the row and its grants.
  Transient failures back off; the connection page shows the last error.
- A River periodic job refreshes connections that are close to expiry and
  have not been used, so idle refresh tokens do not lapse.

### Encryption

- Encryption uses Tink (`github.com/tink-crypto/tink-go`): a keyset of
  XChaCha20-Poly1305 keys, each ciphertext prefixed with its key ID by Tink.
  Rotation adds a key and makes it primary; old keys still decrypt; a River
  job re-encrypts rows not sealed with the primary key. **(call, approved)**
- The keyset is its own setting, `credential_keyset`. The existing
  `pds_cred_encrypt_key` stays with the old stores until phases 2 and 3 move
  their data.
- Each ciphertext is bound to its row (table, row ID, column) as associated
  data, so it cannot be moved to another row.
- Tink can wrap the keyset with a cloud KMS key later without changing
  stored data.
- Secrets are never logged and never returned by list or get methods; those
  return `hasCredential`-style flags, as `llm.defs#connection` does.

### Audit

A `credential_events` table: time, org, connection, consumer, acting DID if
any, action (`proxy`, `token`, `verify`, `connect`, `reconnect`, `grant`,
`revoke`, `refresh_failed`), outcome (`ok`, `denied`, `error`), and for proxy
calls the method, host and path without query or body. Admins can list events
for their org. Retention is the builder's call, default 90 days.

Calls by external consumers, all denials and all management actions are
written in the request. Uses by pear's internal consumers (one per MCP tool
call or LLM request) are buffered and written in batches; losing a batch on a
crash is accepted. **(call)**

### Surfaces

- Lexicons under `network.habitat.credential.*` for integrations,
  connections, grants, the three use methods and event listing.
- Admin pages in the web UI: connections and their status, which apps may use
  each and how, recent activity, reconnect and revoke.

## Rollout

Each phase is its own plan and ships on its own.

1. **Core**: the package, tables, encryption with key IDs, the provider
   interfaces and helpers, connect flow, refresh, grants, audit; in-process
   use only.
2. **MCP gateway** moves onto it: `mcp_servers` client secrets become
   integrations, the token vault becomes member connections granted to
   `pear:mcp-gateway`. The generation trick and the vault are deleted. The
   `network.habitat.mcp.*` methods keep their shape.
3. **LLM connections** move onto it: OpenAI, Anthropic, Google and Ollama
   each become a provider built on `APIKey`, and the key becomes an org
   connection granted to `pear:llm-gateway`.
4. **External access**: proxy, token and verify methods, app-requested
   connections, consent and admin pages. Depends on the connectors plan's
   pause and remove work for check 3.
5. **Connector SDK**: `typescript/connectors/sdk` gains a credential client;
   the reference connector drops its `source` setting.

## Left to the builder

- Table and column names, Go type names, lexicon field names.
- Migration mechanics for phases 2 and 3 (data migration in place, or dual
  read for a release).
- Proxy limits: body size, timeouts, per-consumer rate limits.
- Which providers ship first beyond those the MCP presets already need
  (Google, Slack).
- Audit retention and whether events are also emitted to telemetry.
