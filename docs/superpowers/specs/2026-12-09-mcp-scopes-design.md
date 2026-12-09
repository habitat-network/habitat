# MCP scopes: choosing servers and tools at consent

## Intent

When an MCP client (Claude, Cursor, ...) connects to an org's Habitat MCP
endpoint, the person approving it chooses which of their connected servers,
and optionally which tools of each, the client may use. The choice is stored
in the token's scopes and enforced by the gateway on every listing and call.
Habitat's own tools are held to the token's `space:` scopes the same way.

Today every MCP client gets the single scope `mcp`, which means nothing
(`internal/oauthserver/mcp.go`), the consent page is read-only and grants
whatever was requested, and `internal/mcpserver` keeps only the caller's DID
from the token: every connected server's tools, resources and prompts reach
every client, and record reads are bounded by space policy alone.

## Goals

- A token issued to an MCP client is bound to one org and names the user who
  authorized it.
- The consent screen lets the user grant all servers, whole servers, or
  hand-picked tools of a server, and separately each server's resources and
  prompts.
- The grant lives in the token's scopes. The gateway reads it to filter what
  it lists and to refuse what it wasn't granted.
- `get_record`, `get_blob` and `get_context` are limited by the token's
  `space:` scopes, on top of space policy.
- Tool lists stay live: nothing about a server's tools is stored at consent
  except the names the user hand-picked.
- Non-MCP (atproto) clients keep working on the MCP endpoint through an org
  identity's session, under the same scopes.
- An MCP token is only good at MCP endpoints.

## Non-goals

- Choosing which spaces an MCP client can read. For now every MCP client is
  granted read access to all of the org's spaces.
- Org-admin policy over what members may grant.
- A screen for reviewing or revoking grants after consent.
- Constraints on tool arguments, or per-resource and per-prompt selection.
- A size limit on the grant (see Risks).
- Turning on `authn.EnforceAccountScopes` for the XRPC API.

## Anti-goals

- A client learning that a server or tool exists when it wasn't granted.
  Refusals must look the same as "no such tool".
- Any path to a connected server that skips the filter (see Enforcement).

## Approaches

Decided in conversation:

1. **Group-session shape** (`sub` = org, `authorizer` = user). Reuses
   `authn.GroupSession`, but a group session is bounded by token scopes ∩
   member roles, and every gateway lookup would move from subject to
   authorizer. Rejected: too much changes at once.
2. **`sub` = user, org bound as the token's audience.** Chosen. Who reads
   and whose connected servers are used stay as they are; the scope checks
   are new.
3. **Selections in a database row the token references.** Not pursued: the
   user decided selections are stored in the scopes themselves.

## Design

### Scope grammar

Parsed in `internal/scope` alongside `space:` and `rpc:`:

| Scope | Grants |
|---|---|
| `mcp_tool:*` | Every tool of every connected server, including servers connected later. |
| `mcp_tool:<server>?tools=*` | Every tool of `<server>`, including tools it adds later. |
| `mcp_tool:<server>?tools=<a>&tools=<b>` | Only the named tools of `<server>`. |
| `mcp_res:*`, `mcp_res:<server>` | Resources and resource templates of every server, or of `<server>`. |
| `mcp_prompt:*`, `mcp_prompt:<server>` | Prompts of every server, or of `<server>`. |
| `mcp` | What MCP clients request. Granted back to them so refresh keeps working; grants nothing by itself. *(my call)* |

- `<server>` is an `mcpgateway.ServerName`. Tool names are percent-encoded.
- Bare `mcp_tool:<server>` parses as `tools=*`; the server always writes the
  explicit form. *(my call)*
- `tools` is only valid on `mcp_tool:<server>`. `mcp_tool:*?tools=...`,
  and `tools` on `mcp_res:` or `mcp_prompt:`, do not parse.
- Grants add up: something is allowed if any scope allows it.
- A server with no scope of a kind lists nothing of that kind.

### Token

**Issued to an MCP client** (registered through `/mcp/oauth/register`):

- `sub` stays the user's DID. No `authorizer` claim.
- The RFC 8707 `resource` parameter becomes required on MCP authorization
  requests and must name a per-org endpoint, `<origin>/mcp/<org DID or
  handle>`. Missing, or the bare `<origin>/mcp`, is refused with
  `invalid_target`.
- The org is resolved to its DID at authorize time. The granted audience is
  the canonical `<origin>/mcp/<org DID>` and lands in the token's `aud`.
- Granted scopes: `mcp`, the `mcp_tool:` / `mcp_res:` / `mcp_prompt:` scopes
  the user chose, and `space:*?authority=<org DID>&action=read` (the org's
  spaces are those it is the authority of, as record search's org filter
  defines them).
- The MCP endpoint refuses such a token whose audience is not the org in the
  path, with a 401 carrying that org's resource metadata URL so the client
  starts a fresh authorization. A token issued to an MCP client with no org
  audience (everything issued before this change) is refused the same way.
  There is no migration: clients re-authorize. *(my call)*
- The XRPC API refuses any token whose audience is an MCP endpoint.

**Issued to any other client** (atproto client metadata, JWT bearer):

MCP scopes are supported only on an org identity's session: a group session
whose `sub` is the org and whose `authorizer` is the member who approved it.
A member's own identity lives with their PDS, which may not support MCP
scopes, so a member's personal session carries none.

- A group session is accepted on the MCP endpoint, including under the DPoP
  scheme, only at its own org's endpoint: `sub` must be the org in the path.
  That binds it to the org without an audience.
- No picker: the client requests `mcp_tool:`, `mcp_res:`, `mcp_prompt:` and
  `space:` scopes like any other scope, and the existing consent screen
  shows them in readable form.
- Connected servers are the authorizer's: every gateway lookup for a group
  session runs as the authorizer, not the subject.
- Its scopes are enforced exactly as an MCP client's are. Record reads keep
  the group-session rule: what the token's `space:` scopes and the
  authorizer's current roles both allow.
- Group consent narrows requested scopes to what the authorizer's roles
  grant (`grantableScopes`). `mcp_*` scopes are not role permissions: any
  current member may grant them, and they pass through that narrowing.
  *(my call)*
- A personal session from a non-MCP client is refused on the MCP endpoint
  with a 403, and `mcp_*` scopes requested for a personal session are
  dropped at consent. *(my call)*

### Consent screen (MCP clients)

Shown for every MCP-client authorization, even one that requests no scopes
(today an empty request skips consent).

```
Authorize access
┌──────────────────────────────────────────────┐
│ Claude                                       │
│ Claude is asking to use Acme's Habitat.      │
│                                              │
│ ✓ Read Acme's records and files              │
│                                              │
│ Connected apps                               │
│ (•) All apps, including ones added later     │
│ ( ) Choose apps                              │
│     [x] github          Everything ▾         │
│     [x] slack           Custom ▾             │
│           Tools  ( ) All  (•) Choose         │
│             [x] search_messages              │
│             [ ] send_message                 │
│             [x] list_channels                │
│           [x] Resources                      │
│           [ ] Prompts                        │
│     [ ] drive                                │
└──────────────────────────────────────────────┘
[ Authorize ]
```

- Default is "All apps", which is what clients get today. *(my call)*
- Only servers the user is connected to in this org are listed
  (`ConnectedServers.ListConnectedServers`).
- A server's tools are fetched only when the user chooses to pick tools for
  it, live from the server, bounded by `mcpgateway.DefaultServerTimeout`.
  If the fetch fails the row says so and offers all tools or none.
- Mapping to scopes:
  - "All apps" → `mcp_tool:*`, `mcp_res:*`, `mcp_prompt:*`.
  - A checked server, everything → `mcp_tool:<server>?tools=*`,
    `mcp_res:<server>`, `mcp_prompt:<server>`.
  - Custom → `mcp_tool:<server>?tools=...` for the picked tools (or
    `tools=*`), plus `mcp_res:` / `mcp_prompt:` if ticked.
  - Unchecked → nothing.

### Consent API

- `GET /oauth/consent` adds, for MCP-client requests, the org (DID and
  handle) and the user's connected servers (name, description).
- A new GET endpoint returns one server's tool names and descriptions. It is
  authorized by the same request-key and login-proof cookies as
  `/oauth/consent`, and only for a server the signed-in user is connected to
  in the request's org.
- `POST /oauth/consent` for MCP-client requests carries the chosen `mcp_*`
  scopes. The server does not trust them: each must parse and, unless a
  wildcard, name a server the user is connected to in the request's org;
  anything else is a 400. `mcp`, the `space:` scope and the audience are
  added server-side.
- `oauthserver` gets the connected-server lookups through an interface
  argument; it does not import the gateway's store type.
- `scope.Describe` and the pear-pages scope components learn the three new
  scope kinds, so the regular consent screen can show them for non-MCP
  clients.

### Enforcement

Every request to the MCP endpoint, from any kind of client, is checked
against the token's scopes. Connected servers are reached as the user the
token names: `sub` for an MCP client's token, `authorizer` for a group
session.

| Path | Needs |
|---|---|
| `tools/list` merge | `mcp_tool` covering each listed tool. |
| `tools/call` of `server:tool` | `mcp_tool` covering that tool. |
| `call_tool` | Same check as `tools/call`. |
| `get_context` suggested tools | Candidates filtered by `mcp_tool` before selection. |
| `get_context` federated search of a connected server | `mcp_tool` covering that server's search tool. |
| Resource and template listings, `resources/read` of a connected server | `mcp_res` for that server. |
| Prompt listings, `prompts/get` | `mcp_prompt` for that server. |
| `get_record`, `get_blob`, record and blob resources | A `space:` read scope covering the space, and space policy. A `read_self` scope reads only the caller's own repo. |
| `get_context` record search | Results limited to spaces the token's `space:` scopes cover. |

A refused call returns the error an unknown tool, server, resource or
record returns today. `get_record`, `get_blob`, `get_context` and
`call_tool` themselves are always listed.

The connected-server filter is a single shared check so the paths cannot
drift apart.

## Risks

- No size limit on the grant. The access token is a JWT that carries its
  scopes on every request, so many hand-picked tools make a large
  `Authorization` header (ten servers with 60 picked tools each is roughly
  15–20 KB), which a proxy in front of pear may reject. Accepted for now.

## Constraints

- fosite's refresh flow re-checks the original grant's scopes and audience
  against the client's (`dynamicClient.GetScopes`, `GetAudience`, the shared
  `scopeStrategy`). They must admit the new scopes, the `space:` scope and
  per-org MCP audiences, or refresh will fail. Verify against the vendored
  fosite version.
- `session.GetJWTClaims` sets `aud` to the client ID today; confirm how
  fosite combines it with the granted audience.
- The bearer check runs before the org in the path is resolved, so
  unauthenticated requests can't trigger directory lookups. Keep that: the
  audience comparison happens after resolution.
- `oauthServer` is constructed before `mcpGatewayStore` in
  `cmd/pear/components.go`.
- Go conventions in `.claude/rules/go-conventions.md`: typed names,
  interface dependencies, no values in context, no type assertions.

## Left to the builder

- How the grant travels from token verification to the MCP handlers (the
  go-sdk's `auth.TokenInfo` has `Scopes` and `Extra`).
- The shape of the grant types in `internal/scope` and whether they join the
  `Scope` interface or stand beside it.
- How record search receives the token's read limit (`scope.Limit` and
  `authn.ReadGrant` already model one).
- Where the XRPC refusal sits (`OAuthServer.Validate` / `Authenticate`).
- The tool-list endpoint's path and JSON shapes.
- UI component structure in `pear-pages`.
- Updating the e2e MCP login flow (`e2e/harness/oauth.ts`,
  `e2e/tests/member-login.spec.ts`), the `integration/mcp-evals` harness
  (it must send `resource` and pass consent), and `api-docs`.

## Testing

- Scope parsing and the grant's answers: table tests, including wildcards,
  percent-encoded names and malformed scopes.
- OAuth: `resource` required and canonicalised; consent POST rejects scopes
  for unconnected servers; audience and scopes survive refresh; XRPC refuses
  an MCP-audience token.
- Gateway: each row of the enforcement table, with tokens granted
  everything, a whole server, picked tools, tools without resources, and
  nothing; wrong-org and legacy MCP-client tokens get 401; a group
  session's DPoP token with `mcp_tool:` and `space:` scopes works at its
  own org's endpoint as the authorizer, is refused at another org's, and
  sees nothing without the scopes; a personal non-MCP session gets 403.
- Group consent keeps `mcp_*` scopes for a member; personal consent drops
  them.
- e2e: authorize an MCP client with picked tools and see only those listed.
