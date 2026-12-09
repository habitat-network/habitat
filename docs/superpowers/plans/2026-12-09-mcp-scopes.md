# MCP Scopes Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let the person approving an MCP client choose which connected servers, tools, resources and prompts it may use, store that choice in the token's scopes, bind MCP tokens to one org, and hold every MCP path (including Habitat's own record tools) to the token's scopes.

**Architecture:** A new `mcp_tool:` / `mcp_res:` / `mcp_prompt:` scope family is parsed in `internal/scope` into an `MCPGrant`. `internal/oauthserver` binds MCP-client tokens to an org through the RFC 8707 audience, adds a server/tool picker to consent, and refuses MCP-audience tokens on XRPC. `internal/mcpserver` turns each request's token into an `mcpSession` (who acts, which org, which grant, which `authn.Caller` reads records) and filters every connected-server path through one check.

**Tech Stack:** Go (ory/fosite, modelcontextprotocol/go-sdk), React + TanStack Router (pear-pages), Playwright e2e with `@modelcontextprotocol/client`.

**Spec:** `docs/superpowers/specs/2026-12-09-mcp-scopes-design.md`

## Open decision (blocks Task 6, Step 4 only)

`typescript/apps/brain` is an atproto OAuth client of pear. It calls `/mcp/<org>` with a member's personal session (`typescript/apps/brain/src/server/mcp.ts`, `oauth.ts`). That session is issued by pear, not by the member's PDS. As the spec stands, personal non-MCP sessions get 403 on the MCP endpoint, which breaks Brain's tools. Task 6 Step 4 waits on one of:

- **(a)** Allow personal sessions that pear issued to carry `mcp_*` scopes, and add `mcp_tool:* mcp_res:* mcp_prompt:*` to Brain's `OAUTH_SCOPE`. *(recommended)*
- **(b)** Keep the 403 and move Brain to org sessions.

## Global Constraints

- Scope strings are exactly: `mcp_tool:*`, `mcp_tool:<server>?tools=*`, `mcp_tool:<server>?tools=<a>&tools=<b>`, `mcp_res:*`, `mcp_res:<server>`, `mcp_prompt:*`, `mcp_prompt:<server>`, plus bare `mcp`, which grants nothing.
- Tool names in `tools=` are percent-encoded (`url.QueryEscape`). Bare `mcp_tool:<server>` parses as `tools=*`; the server always writes the explicit form.
- `tools` is valid only on `mcp_tool:<server>`. `mcp_tool:*?tools=…` and any parameter on `mcp_res:` or `mcp_prompt:` fail to parse.
- An MCP client's token gets audience `<origin>/mcp/<org DID>` and the scope `space:*?authority=<org DID>&action=read`.
- An MCP authorize request without `resource`, or with the bare `<origin>/mcp`, fails with `invalid_target`.
- A refused tool, server, resource, prompt or record returns the same error the unknown one returns today.
- There is no limit on the number of picked tools.
- Consent UI accessible names (the e2e test depends on these):
  - radios `All apps` and `Choose apps`;
  - per server, a `group` named `<server>` holding checkbox `Allow <server>`, radios `All tools` and `Choose tools`, one checkbox per tool name, and checkboxes `Resources` and `Prompts`;
  - button `Authorize`.
- Follow `.claude/rules/go-conventions.md`: typed names, interface dependencies, no context values, no type assertions except the one go-sdk forces (Task 5).

## Review Focus

1. **Refresh.** A refreshed token keeps its audience, its `mcp_*` scopes and its `space:` scope. fosite re-checks them against `dynamicClient.GetScopes`/`GetAudience` and `scopeStrategy`. Test in Task 3.
2. **Server names that look like other servers.** `mcp_tool:git?tools=*` must not cover `github`, and a tool named `a&tools=b` must not inject a second tool. Test in Task 2.
3. **Long-lived MCP sessions.** go-sdk reuses a session's `*mcp.Server` across requests, so the grant is read per request from that request's token, never captured when the session is created. Test in Task 5.
4. **Org given as a handle.** `/mcp/<handle>` with a token bound to that org's DID must work, and the audience check must run after the bearer check. Test in Task 5.
5. **A server removed between consent and use.** A token naming `mcp_tool:gone?tools=*` lists nothing for it and does not error. Test in Task 6.

---

### Task 1: Acceptance test: an MCP client authorizes with picked tools (e2e)

Written first. It fails until Task 9 is done. Run it at the end of every task from Task 7 on.

**Files:**
- Create: `e2e/mock-mcp/server.mjs` (dependency-free MCP server, stateless streamable HTTP; each POST answers with `application/json`)
- Modify: `e2e/compose.yaml` (service `mock-mcp`, image `node:26-slim`, serving `http://mock-mcp:8080/mcp`; add `judy.pds.habitat-e2e.dev` to the caddy aliases)
- Modify: `e2e/harness/pds.ts` (`PDS_ACCOUNTS.judy`)
- Create: `e2e/harness/mcpClient.ts`
- Modify: `e2e/harness/pages/chalkApp.ts` (`addMcpServer`)
- Modify: `e2e/harness/oauth.ts`, `e2e/harness/fixtures.ts` (authorize URLs carry `resource`)
- Modify: `e2e/package.json` (`@modelcontextprotocol/client` `^2.4.0`, the version `typescript/apps/brain` uses)
- Test: `e2e/tests/mcp-scopes.spec.ts`

**Interfaces:**
- Mock server:
  - tools `echo` (returns its `text` argument), `add` (`a + b`) and `delete_everything` (returns `"deleted"`);
  - resource `mock://readme`;
  - prompt `greet`;
  - answers `initialize`, `notifications/initialized`, `tools/list`, `tools/call`, `resources/list`, `resources/templates/list`, `resources/read`, `prompts/list` and `prompts/get`.
- `ChalkApp.addMcpServer(org: string, server: { name: string; url: string }): Promise<void>`: adds a server through `/g/<org>/mcp/new` with Sign-in set to `AUTH_LABELS.manual`.
- `authorizeMcpClient(opts: { page: Page; account: PdsAccount; org: string; consent: (page: Page) => Promise<void> }): Promise<Client>`, in `harness/mcpClient.ts`:
  - connects an `@modelcontextprotocol/client` `Client` over `StreamableHTTPClientTransport` to `${PEAR_ORIGIN}/mcp/<org>`;
  - its `OAuthClientProvider` keeps client info, tokens and the PKCE verifier in memory;
  - `redirectToAuthorization(url)` sends `page` to `url`, signs in on `/ui/login/mcp` with the account's handle, completes `ChalkApp.pdsSignIn`, runs `consent(page)`, and captures `code` from the redirect to `http://localhost:9999/callback`, which `page.route` intercepts;
  - then `transport.finishAuth(code)` and reconnect;
  - the transport's `fetch` rewrites `https://habitat-e2e.dev` to `http://${E2E_PEAR_ADDRESS}`, because Node can't resolve the test domain.
  - If v2 renamed these SDK types, use its equivalents; the flow is the same.
- `registerMcpClient(...).authorizeUrl(resource: string)`: the existing `member-login.spec.ts` callers pass `${PEAR_ORIGIN}/mcp/${seed.org.did}`.

- [ ] **Step 1: Write `e2e/tests/mcp-scopes.spec.ts`**

Use `test.describe.configure({ mode: "serial" })`. In `beforeAll`, judy creates a group (`ChalkApp.createGroup`), records `groupDid()`, and adds server `mock` at `http://mock-mcp:8080/mcp`. Each test authorizes a fresh client with a different consent:

```ts
test("picked tools are the only tools listed and callable", async (...) => {
  const client = await authorizeMcpClient({ page, account, org, consent: async (p) => {
    await p.getByRole("radio", { name: "Choose apps" }).check();
    const mock = p.getByRole("group", { name: "mock" });
    await mock.getByRole("checkbox", { name: "Allow mock" }).check();
    await mock.getByRole("radio", { name: "Choose tools" }).check();
    await mock.getByRole("checkbox", { name: "echo" }).check();
    await mock.getByRole("checkbox", { name: "Resources" }).uncheck();
    await p.getByRole("button", { name: "Authorize" }).click();
  }});
  const names = (await client.listTools()).tools.map((t) => t.name);
  expect(names).toContain("mock:echo");
  expect(names).not.toContain("mock:add");
  expect(names).not.toContain("mock:delete_everything");
  expect(await client.callTool({ name: "mock:echo", arguments: { text: "hi" } }))
    .toMatchObject({ content: [{ type: "text", text: "hi" }] });
  await expect(client.callTool({ name: "mock:add", arguments: { a: 1, b: 2 } }))
    .rejects.toThrow(/unknown tool|not found/i);
  const viaCallTool = await client.callTool({ name: "call_tool",
    arguments: { name: "mock:add", arguments: { a: 1, b: 2 } } });
  expect(viaCallTool.isError).toBe(true);
  expect((await client.listResources()).resources.map((r) => r.uri))
    .not.toContainEqual(expect.stringContaining("readme"));
  expect((await client.listPrompts()).prompts.map((p) => p.name)).toContain("mock:greet");
});

test("all apps grants every tool, resource and prompt", ...);
// consent: click Authorize without changing anything
// expect: the three tools listed, `mock:add` returns 3, a resource whose URI names readme, prompt `mock:greet`

test("no apps grants Habitat's own tools only", ...);
// consent: Choose apps, leave mock unchecked
// expect: exactly get_record, get_blob, get_context, call_tool

test("a token for one org is refused at another org's endpoint", ...);
// connect the first test's token to `${PEAR_ORIGIN}/mcp/${otherOrg.did}`, otherOrg from `createOrg`
// expect: the connect fails with 401

test("an MCP token is refused on XRPC", ...);
// GET `/xrpc/network.habitat.mcp.listServers?org=<org>` with that token as a Bearer
// expect: status 401
```

- [ ] **Step 2: Run it and see it fail**

Run: `moon run e2e:test -- tests/mcp-scopes.spec.ts`
Expected: FAIL at the consent step: no `Choose apps` radio.

- [ ] **Step 3: Check that the existing specs still pass with `resource` added**

Run: `moon run e2e:test -- tests/member-login.spec.ts`
Expected: PASS. A missing `resource` is accepted until Task 3.

- [ ] **Step 4: Commit**

`git add e2e && git commit -m "e2e: acceptance test for MCP scopes at consent"`

---

### Task 2: `mcp_*` scopes in `internal/scope`

**Files:**
- Create: `internal/scope/mcp.go`, `internal/scope/mcp_test.go`
- Modify: `internal/scope/describe.go` (resources `mcp_tool`, `mcp_res`, `mcp_prompt`; `Description` gains `Server string` and `Tools []string`)
- Modify: `typescript/apps/pear-pages/src/components/scopes.ts` (readable lines for the three kinds on the regular consent screen)

**Interfaces:**
- Produces:

```go
type MCPKind string // MCPTool = "mcp_tool", MCPResources = "mcp_res", MCPPrompts = "mcp_prompt"
type MCPServerName string
const AnyMCPServer MCPServerName = "*"
type MCPScope struct {
    Kind   MCPKind
    Server MCPServerName
    Tools  []string // nil = every tool; only for MCPTool with a named server
}
func ParseMCP(raw string) (MCPScope, bool, error) // ok=false: not an mcp_* scope
func (s MCPScope) String() string                 // canonical: explicit tools=*, sorted, escaped
type MCPGrant struct{ /* unexported */ }
func GrantedMCP(raws []string) MCPGrant           // skips non-mcp and malformed
func (g MCPGrant) AllowsTool(server MCPServerName, tool string) bool
func (g MCPGrant) HasTools(server MCPServerName) bool
func (g MCPGrant) AllowsResources(server MCPServerName) bool
func (g MCPGrant) AllowsPrompts(server MCPServerName) bool
```

- [ ] **Step 1: Write the table tests**

`TestParseMCP` covers:
- the round trip of every form in Global Constraints;
- `mcp_tool:slack` → `mcp_tool:slack?tools=*`;
- `mcp_tool:slack?tools=b&tools=a` → `...tools=a&tools=b`;
- the tool `a&tools=b` round-trips as one tool;
- errors for `mcp_tool:*?tools=a`, `mcp_res:slack?tools=a`, `mcp_tool:` and `mcp_tool:bad name`;
- `ok=false` for `mcp`, `atproto` and `space:*`.

`TestMCPGrant` checks every method for each of these grants:
- `{mcp_tool:*}`;
- `{mcp_tool:slack?tools=a}`;
- `{mcp_tool:slack?tools=a, mcp_tool:slack?tools=b}` (adds up);
- `{mcp_tool:git?tools=*}` (must not cover `github`);
- `{mcp_res:*}`;
- `{mcp_prompt:slack}`;
- `{}`.

`TestDescribeMCP`: `Describe([]string{"mcp_tool:slack?tools=a"})` has `Resource == "mcp_tool"`, `Server == "slack"` and `Tools == []string{"a"}`.

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/scope/ -run 'MCP'`
Expected: FAIL (undefined: ParseMCP).

- [ ] **Step 3: Implement `internal/scope/mcp.go` and extend `describe.go`**

Server names use the pattern `^[A-Za-z0-9_-]{1,64}$`, the same as `mcpgateway.serverNamePattern`. `scope` must not import `mcpgateway`.

- [ ] **Step 4: Run them and see them pass**

Run: `go test ./internal/scope/...`
Expected: PASS.

- [ ] **Step 5: Commit**

`feat(scope): parse mcp_tool, mcp_res and mcp_prompt scopes`

---

### Task 3: Bind MCP-client tokens to an org

**Files:**
- Modify: `internal/oauthserver/mcp.go` (`HandleMCPAuthorize`), `fosite_client.go` (`dynamicClient.GetScopes`, `GetAudience`), `fosite_session.go` (`session.Audience`, used in `GetJWTClaims`), `permission.go` (`scopeStrategy` admits `mcp_*`), `oauth_server.go` (`finishAuthorize`, `ValidateRaw`)
- Modify: `internal/authn` (`CredentialInfo.Audience []string`)
- Test: `internal/oauthserver/mcp_test.go`, `oauth_server_test.go`

**Interfaces:**
- Consumes: `scope.ParseMCP` (Task 2).
- Produces:
  - `OAuthServer.mcpOrgResource(org syntax.DID) string` returns `o.issuer + "/mcp/" + org`.
  - The PAR session stores the resolved org DID, and `finishAuthorize` grants it as the audience.
  - `ValidateRaw` fills `CredentialInfo.Audience`.
  - `NewOAuthServer` takes an `identity.Directory` to resolve handles in `resource` (cmd/pear already has one).

- [ ] **Step 1: Write the failing tests**

`TestMCPAuthorizeRequiresResource`:
- no `resource` → redirect error `invalid_target`;
- `resource=<origin>/mcp` → `invalid_target`;
- `resource=<origin>/mcp/<handle>` → accepted, and the stored request's audience is `<origin>/mcp/<DID>`.

`TestMCPTokenCarriesOrgAudience`:
- after the full flow, the access token's `aud` contains `<origin>/mcp/<DID>`;
- its scopes include `mcp` and `space:*?authority=<DID>&action=read`.

`TestMCPRefreshKeepsAudienceAndScopes`:
- a token granted `mcp_tool:slack?tools=a` refreshes;
- the new token has the same `aud`;
- it keeps both `mcp_tool:slack?tools=a` and the `space:` scope.

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/oauthserver/ -run 'MCPAuthorizeRequiresResource|MCPTokenCarriesOrgAudience|MCPRefreshKeeps'`
Expected: FAIL.

- [ ] **Step 3: Implement**

The MCP consent POST in Task 4 supplies the `mcp_*` scopes. Until then, `finishAuthorize` grants MCP clients `mcp`, the `space:` scope and `mcp_tool:* mcp_res:* mcp_prompt:*`, matching today's behaviour. If fosite's audience matching rejects the per-org audience on refresh, `dynamicClient.GetAudience` returns `o.mcpResource() + "/"` as a prefix, using a custom `AudienceMatchingStrategy` if needed.

- [ ] **Step 4: Run the package tests**

Run: `go test ./internal/oauthserver/...`
Expected: PASS.

- [ ] **Step 5: Commit**

`feat(oauth): bind MCP tokens to an org through the resource audience`

---

### Task 4: MCP consent API: connected servers, tool list, chosen scopes

**Files:**
- Modify: `internal/oauthserver/oauth_server.go` (`HandleConsent`, `continueToConsent`), `group_login.go` (`grantableScopes` passes `mcp_*` through)
- Create: `internal/oauthserver/mcp_consent.go` (`HandleMCPConsentTools`), `mcp_consent_test.go`
- Modify: `cmd/pear/components.go`, `cmd/pear/main.go` (pass the gateway store; route `GET /oauth/consent/mcp-tools`)

**Interfaces:**
- Produces, in `oauthserver`:

```go
type ConnectedServers interface {
    ListConnectedServers(ctx context.Context, did, org syntax.DID) ([]*mcpgateway.Server, error)
    ListTools(ctx context.Context, did, org syntax.DID, name mcpgateway.ServerName) ([]ToolInfo, error)
}
type ToolInfo struct{ Name, Description string }
func WithConnectedServers(s ConnectedServers) utils.Opt[OAuthServer] // set after the gateway store exists
```

  `cmd/pear` adapts `mcpgateway.Store` to it, listing tools with `mcpgateway.WithSession` under `DefaultServerTimeout`.
- `GET /oauth/consent` for an MCP client adds:
  - `org: {did, handle}`;
  - `servers: [{name, description}]`.
- `GET /oauth/consent/mcp-tools?server=<name>` returns `{tools: [{name, description}]}`. It answers 404 for a server the user isn't connected to in the request's org, and 502 when the server can't be listed.
- `POST /oauth/consent` for an MCP client takes a form field `scope`, repeated, each an `mcp_*` scope:
  - each must parse, and a named server must be connected;
  - anything else is a 400;
  - an MCP client's consent POST with no `scope` field grants no `mcp_*` scopes;
  - the server adds `mcp`, the `space:` scope and the audience.

- [ ] **Step 1: Write the failing tests**

`TestMCPConsentListsConnectedServers`: the response's `servers` lists the fake's two servers.

`TestMCPConsentTools`:
- a connected server returns its tools;
- an unconnected one returns 404;
- a failing fake returns 502;
- missing login-proof cookies return 401.

`TestMCPConsentPostValidates`:
- `scope=mcp_tool:slack?tools=a` → token scopes contain it, plus `mcp` and `space:…`;
- `scope=mcp_tool:unknown?tools=*` → 400;
- `scope=space:*` → 400;
- no `scope` → no `mcp_*` scopes.

`TestMCPConsentShownWhenNoScopesRequested`: an MCP client requesting no scope is still redirected to the consent page.

`TestGroupConsentKeepsMCPScopes`: a group session whose member's roles grant none of the `mcp_*` scopes still keeps them after `grantableScopes`.

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/oauthserver/ -run 'MCPConsent|GroupConsentKeepsMCP'`
Expected: FAIL.

- [ ] **Step 3: Implement; wire it in `cmd/pear`**

- [ ] **Step 4: Run `go test ./internal/oauthserver/... ./cmd/pear/...` and `go build ./...`**

Expected: PASS.

- [ ] **Step 5: Commit**

`feat(oauth): choose MCP servers and tools at consent`

---

### Task 5: MCP endpoint: who the token is, which org, which grant

**Files:**
- Create: `internal/mcpserver/session.go`, `session_test.go`
- Modify: `internal/mcpserver/mcpserver.go` (`TokenVerifier`, `verifyToken`, the `authed` handler)
- Modify: `internal/oauthserver/oauth_server.go` (`VerifyMCPToken`), `internal/authn` (see below)

**Interfaces:**
- Produces, in `authn`:
  - `func (a *Access) ScopedAccount(did syntax.DID, scopes scope.Set) Account` is an `Account` whose scopes are enforced whatever `EnforceAccountScopes` says (an unexported `scopesEnforced` field checked in `Account.scoped`).
  - `type MCPSession struct { Caller Caller; Actor syntax.DID; Org syntax.DID; Grant scope.MCPGrant }`:
    - `Actor` is whose connected servers are used (`sub`, or `authorizer` for a group session);
    - `Org` is the org the token is bound to (the audience org, or a group session's `sub`); empty means bound to none.
- Produces, in `oauthserver`: `func (o *OAuthServer) VerifyMCPToken(ctx context.Context, token string) (authn.MCPSession, error)`.
  - `ErrInvalidToken` → 401.
  - A personal session from a non-MCP client → an error wrapping `authn.ErrDenied` (see Task 6 Step 4).
- Produces, in `mcpserver`:
  - `TokenVerifier` becomes `VerifyMCPToken(ctx, token string) (authn.MCPSession, error)`.
  - `verifyToken` sets `TokenInfo{UserID: Actor, Scopes: raw scopes, Extra: {"habitat": session}}`.
  - `sessionOf(req mcp.Request) (authn.MCPSession, error)` is the one place that reads `Extra`. Its type assertion is the one go-sdk forces, so it is allowed.
  - `ctxSession(ctx) (authn.MCPSession, error)` is the same, through `auth.TokenInfoFromContext`.
- The `authed` handler:
  1. runs the bearer check;
  2. resolves the path's org;
  3. returns 401 with `resource_metadata` when `session.Org != ident.DID`;
  4. returns 403 for `ErrDenied`.

- [ ] **Step 1: Write the failing tests** (fake verifier)

`TestMCPEndpointRefusesOtherOrgsToken` → 401, and its `WWW-Authenticate` names the path org's metadata URL.

`TestMCPEndpointAcceptsHandleForBoundOrg` → 200 on `initialize`.

`TestMCPEndpointGroupSessionOwnOrgOnly`:
- `sub == org` → 200;
- otherwise → 401;
- the DPoP scheme works.

`TestMCPEndpointRefusesUnboundMCPToken`: an MCP client's token issued before this change, with no org audience → 401.

`TestMCPGrantReadPerRequest`:
- the same `Mcp-Session-Id` is used with a second token that has a narrower grant;
- `tools/list` reflects the second token.

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/mcpserver/ -run 'MCPEndpoint|GrantReadPerRequest'`
Expected: FAIL.

- [ ] **Step 3: Implement; remove `mcpserver.verifyToken`'s use of `TokenVerifier.VerifyToken`**

- [ ] **Step 4: Run `go test ./internal/mcpserver/... ./internal/oauthserver/... ./internal/authn/...`**

Expected: PASS.

- [ ] **Step 5: Commit**

`feat(mcp): bind MCP sessions to their token's org and grant`

---

### Task 6: Enforce the grant on every connected-server path

**Files:**
- Create: `internal/mcpserver/grant.go` (the shared filter), `grant_test.go`
- Modify: `internal/mcpserver/tools.go`, `context.go`, `resources.go`
- Modify: `internal/mcpsearch` (`Resolver.Backends` takes the allowed-tool check)

**Interfaces:**
- Consumes: `sessionOf` / `ctxSession` (Task 5) and `scope.MCPGrant` (Task 2).
- Produces:
  - `func allowedServers(ctx, servers mcpgateway.ConnectedServers, s authn.MCPSession, kind scope.MCPKind) []*mcpgateway.Server`, which replaces every `listConnectedServers` call: it lists as `s.Actor` in `s.Org` and keeps servers the grant has anything of `kind` for;
  - `func allowTool(s authn.MCPSession, server mcpgateway.ServerName, tool string) bool`.
- For federated search, `fedsearch.Service.Start` takes a `fedsearch.Filter func(fedsearch.BackendID) bool`. `get_context` passes one that keeps `records`, and keeps an MCP backend only when `allowTool` covers that provider's search tool.

- [ ] **Step 1: Write the failing table test**

`TestGrantEnforcement` runs each spec-enforcement row against the existing fake gateway. Grants: everything; `slack` whole; `slack?tools=search`; `mcp_tool:slack?tools=*` without `mcp_res`; nothing; and `mcp_tool:gone?tools=*` for a server no longer connected.

| Row | Expected |
|---|---|
| `tools/list` | lists only allowed tools |
| `tools/call` of a refused tool | the same JSON-RPC error as an unknown tool |
| `call_tool` of a refused tool | `no connected app` / unknown-tool error |
| `get_context` `suggested_tools` | allowed tools only |
| `get_context` federated search | the disallowed server's backend is never called |
| `resources/list`, `resources/templates/list`, `resources/read` | only with `mcp_res` |
| `prompts/list`, `prompts/get` | only with `mcp_prompt` |
| the `gone` grant | lists nothing, no error |

- [ ] **Step 2: Run it and see it fail**

Run: `go test ./internal/mcpserver/ -run GrantEnforcement`
Expected: FAIL.

- [ ] **Step 3: Implement `grant.go`; route every path through it**

- [ ] **Step 4: Personal non-MCP sessions** *(waits on the Open decision)*

Option (a):
- `VerifyMCPToken` treats personal sessions like any other;
- add `mcp_tool:* mcp_res:* mcp_prompt:*` to `OAUTH_SCOPE` in `typescript/apps/brain/src/server/oauth.ts`;
- test: a personal session with `mcp_tool:*` lists tools, and one without lists none.

Option (b):
- `VerifyMCPToken` returns `ErrDenied` for them;
- personal-session consent drops `mcp_*` scopes;
- move Brain to org sessions;
- test: a personal non-MCP token gets 403.

- [ ] **Step 5: Run `go test ./internal/mcpserver/... ./internal/mcpsearch/... ./internal/fedsearch/...`**

Expected: PASS.

- [ ] **Step 6: Commit**

`feat(mcp): filter connected servers by the token's grant`

---

### Task 7: Space scopes on Habitat's own tools

**Files:**
- Modify: `internal/mcpserver/tools.go` (`readRecord`, `readBlob`, `canRead` → `session.Caller.ReadSpace`)
- Modify: `internal/search` (`Query.Limit scope.Limit`, applied the way `authn.ReadGrant.Limit` is for `searchRecords`)
- Modify: `internal/mcpserver/context.go` (pass the limit with the record search)
- Test: `internal/mcpserver/tools_test.go`, `context_test.go`

**Interfaces:**
- Consumes: `authn.MCPSession.Caller` (Task 5).
- Produces: `search.Query.Limit scope.Limit`. A nil limit means no limit, so existing callers are unchanged.

- [ ] **Step 1: Write the failing tests**

`TestGetRecordNeedsSpaceScope`:
- a token with `space:*?authority=<org>&action=read` reads a record in an org space;
- the same token is refused a record in another authority's space, with the not-found error;
- a `read_self` token reads only the caller's own repo.

`TestGetBlobNeedsSpaceScope`: the same three cases for blobs.

`TestGetContextRecordSearchHonoursScopes`: results from spaces outside the scope are dropped.

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/mcpserver/ -run 'NeedsSpaceScope|HonoursScopes'`
Expected: FAIL.

- [ ] **Step 3: Implement**

- [ ] **Step 4: Run `go test ./internal/mcpserver/... ./internal/search/...`**

Expected: PASS.

- [ ] **Step 5: Commit**

`feat(mcp): hold record tools to the token's space scopes`

---

### Task 8: Refuse MCP-audience tokens on XRPC

**Files:**
- Modify: `internal/oauthserver/oauth_server.go` (`Authenticate`, `Validate`)
- Test: `internal/oauthserver/oauth_server_test.go`

**Interfaces:**
- Consumes: `CredentialInfo.Audience` (Task 3).
- `VerifyToken`, used by `Authenticate` and `Validate`, fails with `ErrInvalidToken` when any audience starts with `o.mcpResource() + "/"`. `VerifyMCPToken` doesn't call it.

- [ ] **Step 1: Write the failing test**

`TestXRPCRefusesMCPToken`:
- `Authenticate` with an MCP-audience token returns `ErrInvalidToken`;
- `Validate` writes 401;
- an atproto client's token still passes.

- [ ] **Step 2: Run it and see it fail**

Run: `go test ./internal/oauthserver/ -run XRPCRefusesMCPToken`
Expected: FAIL.

- [ ] **Step 3: Implement**

- [ ] **Step 4: Run it and see it pass; then run `go test ./...`**

Expected: PASS.

- [ ] **Step 5: Commit**

`feat(oauth): keep MCP tokens off the XRPC API`

---

### Task 9: Consent screen picker (pear-pages)

**Files:**
- Create: `typescript/apps/pear-pages/src/components/McpServerPicker.tsx`
- Modify: `typescript/apps/pear-pages/src/routes/login/consent.tsx`

**Interfaces:**
- Consumes:
  - `GET /oauth/consent`'s `org` and `servers`;
  - `GET /oauth/consent/mcp-tools?server=` (Task 4).
- Produces: `POST /oauth/consent` form fields `scope`, mapped from the selection exactly as the spec's "Mapping to scopes" says.
- Accessible names exactly as in Global Constraints. Defaults:
  - `All apps` selected;
  - in `Choose apps`, each checked server starts on `All tools` with `Resources` and `Prompts` checked;
  - tools are fetched when `Choose tools` is picked;
  - a failed fetch shows "Couldn't load this app's tools" and leaves `All tools` / unchecked as the only choices.
- When `servers` is absent (a non-MCP client), the page renders exactly as today.

- [ ] **Step 1: Implement the picker and the form fields**

- [ ] **Step 2: Build and lint**

Run: `moon run pear-pages:build pear-pages:lint-check`
Expected: PASS.

- [ ] **Step 3: Run the acceptance test**

Run: `moon run e2e:test -- tests/mcp-scopes.spec.ts tests/member-login.spec.ts`
Expected: every test in both files PASSES.

- [ ] **Step 4: Commit**

`feat(pear-pages): choose MCP apps and tools at consent`

---

### Task 10: Callers outside pear

**Files:**
- Modify:
  - `integration/mcp-evals` (send `resource`, pass consent with `All apps`; `runner.go`, `ragbench/pearmcp/pearmcp.go`);
  - `api-docs/docs/coding-agents.mdx` (the scopes, the picker, re-authorizing old tokens).

- [ ] **Step 1: Run `go test ./integration/...`**

Expected: PASS.

- [ ] **Step 2: Build the docs**

Run: `moon run api-docs:build`
Expected: PASS.

- [ ] **Step 3: Run `go test ./...` and the whole e2e suite**

Run: `moon run e2e:test`
Expected: PASS.

- [ ] **Step 4: Commit**

`docs: MCP scopes for clients and evals`
