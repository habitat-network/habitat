# MCP scopes: choosing servers and tools at consent

## Intent

When an MCP client (Claude, Cursor, ...) connects to an org's Habitat MCP
endpoint, the person approving it chooses which of their connected servers,
and optionally which tools of each, the client may use. The choice is stored
in the token's scopes and enforced by the gateway on every listing and call.

Today every MCP client gets the single scope `mcp`, which means nothing
(`internal/oauthserver/mcp.go`), the consent page is read-only and grants
whatever was requested, and `internal/mcpserver` keeps only the caller's DID
from the token: every connected server's tools, resources and prompts reach
every client.

## Goals

- An MCP token is bound to one org and names the user who authorized it.
- The consent screen lets the user grant all servers, whole servers, or
  hand-picked tools of a server.
- The grant lives in the token's scopes. The gateway reads it to filter what
  it lists and to refuse what it wasn't granted.
- Tool lists stay live: nothing about a server's tools is stored at consent
  except the names the user hand-picked.

## Non-goals

- Limiting what Habitat's own tools (`get_record`, `get_blob`, record and
  blob resources) can read. That stays governed by space policy, as today
  (`authn.EnforceAccountScopes` is untouched).
- Org-admin policy over what members may grant.
- A screen for reviewing or revoking grants after consent.
- Constraints on tool arguments.
- Clients asking for specific servers or tools. Clients keep requesting
  `mcp`; the user's selection decides what is granted.

## Anti-goals

- A client learning that a server or tool exists when it wasn't granted.
  Refusals must look the same as "no such tool".
- Any path to a connected server that skips the filter (see Enforcement).

## Approaches

Decided in conversation:

1. **Group-session shape** (`sub` = org, `authorizer` = user). Reuses
   `authn.GroupSession`, but changes what MCP reads run as: a group session
   is bounded by token scopes ∩ member roles, so Habitat's own tools would
   return nothing without also adding `space:` scopes, and every gateway
   lookup would move from subject to authorizer. Rejected: too much changes
   at once.
2. **`sub` = user, org bound as the token's audience.** Chosen. Reads and
   connected-server lookups stay as they are; only the scope filter is new.
3. **Selections in a database row the token references.** Not pursued: the
   user decided selections are stored in the scopes themselves.

## Design

### Token

- `sub` stays the user's DID. No `authorizer` claim.
- The RFC 8707 `resource` parameter becomes required on MCP authorization
  requests and must name a per-org endpoint, `<origin>/mcp/<org DID or
  handle>`. Missing, or the bare `<origin>/mcp`, is refused with
  `invalid_target`.
- The org is resolved to its DID at authorize time. The granted audience is
  the canonical `<origin>/mcp/<org DID>` and lands in the access token's
  `aud`.
- The MCP endpoint resolves the org in its path (as it does today) and
  refuses a token whose audience is not that org, with a 401 carrying that
  org's resource metadata URL so the client starts a fresh authorization.
- Tokens with no org audience (everything issued before this change) are
  refused the same way. There is no migration: clients re-authorize. *(my
  call)*

### Scope grammar

One vocabulary, parsed in `internal/scope` alongside `space:` and `rpc:`:

| Scope | Grants |
|---|---|
| `mcp` | Habitat's own tools and resources. Always granted to an MCP token. |
| `mcp:*` | Every connected server, every tool, including servers connected later. |
| `mcp:<server>?tools=*` | Every tool of `<server>`, including tools it adds later. |
| `mcp:<server>?tools=<a>&tools=<b>` | Only the named tools of `<server>`. |

- `<server>` is an `mcpgateway.ServerName`. Tool names are percent-encoded.
- Bare `mcp:<server>` parses as `tools=*`; the server always writes the
  explicit form. *(my call)*
- `mcp:*` takes no `tools` parameter; `mcp:*?tools=...` does not parse.
- Grants add up: a tool is allowed if any scope allows it.
- A server with no scope is invisible to the client.
- A hand-picked selection is capped at 64 tools per server, because the
  access token is a JWT that carries its scopes on every request. Above the
  cap the consent screen asks the user to grant all tools instead. *(my
  call)*

The parsed grant answers two questions: is this server visible, and is this
tool of this server allowed.

### Consent screen

Shown for every MCP authorization, even one that requests no scopes (today
an empty request skips consent). Non-MCP clients see the page unchanged.

```
Authorize access
┌──────────────────────────────────────────────┐
│ Claude                                       │
│ Claude is asking to use Acme's Habitat.      │
│                                              │
│ ✓ Habitat records and files      (always)    │
│                                              │
│ Connected apps                               │
│ (•) All apps, including ones added later     │
│ ( ) Choose apps                              │
│     [x] github     All tools ▾               │
│     [x] slack      Choose tools ▾            │
│           [x] search_messages                │
│           [ ] send_message                   │
│           [x] list_channels                  │
│     [ ] drive                                │
└──────────────────────────────────────────────┘
[ Authorize ]
```

- Default is "All apps", which is what clients get today. *(my call)*
- Only servers the user is connected to in this org are listed
  (`ConnectedServers.ListConnectedServers`).
- A server's tools are fetched only when the user opens "Choose tools" for
  it, live from the server, bounded by `mcpgateway.DefaultServerTimeout`.
  If the fetch fails the row says so and offers all tools or none.
- The selection maps to scopes: "All apps" → `mcp:*`; a checked server with
  all tools → `mcp:<server>?tools=*`; a checked server with picked tools →
  `mcp:<server>?tools=...`; unchecked → nothing. `mcp` is always added.

### Consent API

- `GET /oauth/consent` adds, for MCP requests, the org (DID and handle) and
  the user's connected servers (name, description).
- A new GET endpoint returns one server's tool names and descriptions. It is
  authorized by the same request-key and login-proof cookies as
  `/oauth/consent`, and only for a server the signed-in user is connected to
  in the request's org.
- `POST /oauth/consent` for MCP requests carries the chosen scopes. The
  server does not trust them: each must parse as an `mcp:` scope and name a
  server the user is connected to in the request's org; anything else is a
  400. `mcp` and the org audience are added server-side.
- `oauthserver` gets the connected-server lookups through an interface
  argument; it does not import the gateway's store type.

### Enforcement

Every path from an MCP client to a connected server applies the grant, as
the user named in the token:

| Path | Rule |
|---|---|
| `tools/list` merge | Only allowed tools of visible servers. |
| `tools/call` of `server:tool` | Allowed tools only. |
| `call_tool` | Same check as `tools/call`. |
| `get_context` suggested tools | Candidates are filtered before selection. |
| `get_context` federated search | A connected server's search backend runs only if its search tool is allowed. |
| Resources, resource templates, prompts | Only for servers granted with all tools (`mcp:*` or `tools=*`). A hand-picked server exposes its picked tools and nothing else. *(my call)* |

A refused call returns the error an unknown tool or server returns today.

The filter is a single shared check so the paths cannot drift apart.

## Constraints

- fosite's refresh flow re-checks the original grant's scopes and audience
  against the client's (`dynamicClient.GetScopes`, `GetAudience`, the shared
  `scopeStrategy`). They must admit `mcp:` scopes and per-org MCP audiences,
  or refresh will fail. Verify against the vendored fosite version.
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
- The shape of the grant type in `internal/scope` and whether it joins the
  `Scope` interface or stands beside it.
- The tool-list endpoint's path and JSON shapes.
- UI component structure in `pear-pages`.
- Updating the e2e MCP login flow (`e2e/harness/oauth.ts`,
  `e2e/tests/member-login.spec.ts`), the `integration/mcp-evals` harness
  (it must send `resource` and pass consent), and `api-docs`.

## Testing

- Scope parsing and the grant's two answers: table tests, including
  wildcards, percent-encoded names, the cap, and malformed scopes.
- OAuth: `resource` required and canonicalised; consent POST rejects scopes
  for unconnected servers; audience and scopes survive refresh.
- Gateway: each row of the enforcement table, with a token granted `mcp:*`,
  a whole server, picked tools, and nothing; wrong-org and legacy tokens get
  401.
- e2e: authorize an MCP client with picked tools and see only those listed.
