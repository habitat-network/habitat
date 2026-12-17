# Credential scopes

Status: draft for review. Builds on
[the credential store](2026-12-16-credential-store-design.md) (phases 1–3
shipped) and replaces that spec's external-access rules: "the scope grammar
does not change", per-app grant rows, and the "app asks for a connection"
page.

Statements marked **(call)** are choices made while writing this, not things
the requester decided; correct any of them.

## Intent

An app that signs in to an org declares the outside credentials it needs in
its OAuth scope, next to its `space:` and `rpc:` scopes. Pear's consent
screen shows them. If the org has no such credential yet, consent is where it
gets connected: a provider sign-in, or a form for keys, served by pear-pages.
Which members may hand a credential to an app is decided by roles, the same
way roles decide which data scopes a member may hand over.

Why: one sign-in sets an app up completely, org secrets stay under role
control, and an app never sees a secret or needs a separate "connect" page.

## Goals

- A `credential:` scope kind, parsed, described and enforced alongside
  `space:` and `rpc:`.
- No credential-specific grant storage for apps. As with `space:` scopes, the
  scope the OAuth server already stores with the session, plus the
  authorizer's live roles, is the whole authorization.
- Credentials named by domain, with an optional narrowing to specific
  connections; the default is every connection at the domain.
- A habitat record type that says which credential permissions each role
  holds, kept out of the `org.atgrp.role` standard record.
- Consent that shows credential requests, lets the member narrow them, and
  connects a missing one in place.

## Non-goals

- Member (personal) connections for external apps. Still deferred.
- Credential scopes on personal (non-org) sessions. They are dropped at
  consent. **(call)** Personal-session scopes are not enforced by default
  today, and credentials belong to orgs.
- Narrowing a credential to paths or provider scopes.
- Creating a non-preset OAuth integration (client ID and secret) during
  consent. See "Connecting during consent".
- Removing the store's grant table. Pear's own gateways (`pear:mcp-gateway`,
  `pear:llm-gateway`) keep using it; external apps never get rows in it.
  **(call)** Moving the gateways off it is a separate cleanup.

## Anti-goals

- A member connecting or granting a credential their roles do not allow
  because the consent page was the entry point.
- A secret, authorization code or form value reaching the app or the browser
  after submission.
- A scope so broad it names every credential by accident (`credential:com`).

## Approaches

1. **Scope and live roles only, credentials named by domain (chosen by the
   requester).** Nothing is stored per app. The session's scope says which
   domain, which actions and, optionally, which connections; each request is
   checked against it and against the authorizer's current roles. This is
   how `space:` scopes work. Costs: a connection added later at a domain is
   usable by every app holding the un-narrowed scope, and "which apps can use
   this connection" is answered from the OAuth server's stored scopes, not a
   grant table.
2. **Provider in the scope, connection bound by a stored grant.** The first
   draft. Per-connection app lists and revocation for free, but a second
   source of truth beside the scope, and state that `space:` scopes do
   without.
3. **Connection ID required in the scope.** An app cannot name a connection
   that does not exist yet, which rules out connecting during consent.

For where role permissions live: extending `org.atgrp.role.permissions` with
`credential:` strings was considered and rejected by the requester in favour
of a new `network.habitat.*` record, so the interoperable role record carries
only what other atgrp implementations understand.

## Scope grammar

```
credential:<domain>?action=<action>[&action=…][&connection=<id>[&connection=…]]
```

- `<domain>` is a DNS name such as `github.com` or `api.stripe.com`, or `*`.
  `*` is valid only in role policies, not in an app's request. **(call)**
- **Matching.** A connection is *at* a domain when the domain equals, or is a
  parent of, a host the connection may be used with (its host rules):
  `github.com` matches a connection for `api.github.com`. For a pattern rule
  such as `*.suitetalk.api.netsuite.com`, the fixed suffix is compared. IP
  literals and single-label hosts (`localhost`) match only exactly.
  **(call)** One rule for every provider, no provider-to-domain table needed
  for matching.
- **Breadth limit.** A domain must be a registrable domain or below it
  (`golang.org/x/net/publicsuffix`), so `credential:com` and
  `credential:co.uk` are malformed. **(call)**
- `action` is one or more of `proxy`, `token`, `verify`, and, in role
  policies only, `manage`. No `action` means `proxy`. **(call)**
- `connection` narrows the scope to those connection IDs. Absent means every
  active org connection at the domain, including ones connected later. An
  app's request never carries `connection`; consent adds it when the member
  narrows. **(call)** IDs, not names: a reconnect keeps the ID, a deleted and
  re-created connection does not silently inherit access.
- Requested scopes are normalised: scopes with the same domain merge into one
  with the union of their actions.

`internal/scope` gains `Credential{Domain Selector; Actions; Connections
[]string}` implementing `Scope`. `Covers` and `Intersect`: `*` covers any
domain; a domain covers itself and its subdomains; actions intersect as sets;
no connections covers any, named connections cover only those.
`scope.Set` gains `AllowsCredential(hosts, connectionID, action)`.
`scope.All()`, which the group account itself holds, covers every credential
permission including `manage`. **(call)**

`Describe` returns a description with a new resource `credential`, the
domain, and one permission line per action. `include:` permission sets may
contain credential scopes; nothing bundled does yet.

## Role policy record

New lexicon `network.habitat.credential.rolePolicy`:

- A record in the org's members space, keyed by role ID (the same key as the
  `org.atgrp.role` record it extends).
- One field, `permissions`: an array of `credential:` strings in the grammar
  above, at most 100. Other scope kinds are rejected on write.
- A policy whose role record does not exist is ignored; the role-delete
  write path deletes the policy with it.
- Only pear writes it, as the group, through the methods below, as it does
  role records. The members-space write guard refuses the collection to
  every other writer.
- Policies are loaded with the role records wherever roles are loaded; no
  separate cache.

Meaning of a permission held by a role:

- `proxy`, `token`, `verify`: a member with the role may grant an app that
  use of matching org connections.
- `manage`: a member with the role may connect, reconnect and disconnect
  matching org connections, during consent or through the XRPC methods
  below. A role usually holds both.

`atgrp.LoadAccess` adds the role policies of the member's roles to
`access.Permissions`, so `AuthorizeGroupScopes` (consent) and
`SessionPermissions` (every request) cover credentials through the existing
path.

Defaults: `GrantBuiltinMethods` gives the admin role a policy of
`credential:*?action=proxy&action=token&action=verify&action=manage` where it
has none. The member role gets no policy. Editing policies is a
configure-level method, `network.habitat.credential.putRolePolicy` /
`deleteRolePolicy`, added to `atgrp.ConfigureMethods`. **(call)**

## Authorization flow

Changes to `internal/oauthserver`, in the order a request meets them.

1. **Client metadata and PAR.** Credential scopes pass fosite's scope
   strategy through `scope.Granted(...).AllowsAll`, like `space:` scopes. A
   request scope with `*`, `action=manage` or `connection` is rejected.
2. **Narrowing by role.** For an org subject, `grantableScopes` already
   intersects the request with the authorizer's roles; a role policy that
   names connections narrows the scope to them. Credential scopes the member
   cannot grant at all are returned separately so consent can show them. For
   a personal subject, all credential scopes are dropped.
3. **Consent props.** `consentPage` adds `credentials`, one entry per
   requested domain:

   | Field | Meaning |
   |---|---|
   | `scope`, `domain`, `actions` | what is asked |
   | `state` | `ready`, `needsSetup`, `needsManager`, or `unavailable` |
   | `connections` | `{id, name, provider, hosts}` for active org connections at the domain that the member may grant and that support the actions |
   | `connect` | when the member holds `manage`: `{kind: "redirect"}` or `{kind: "form", fields}` |

   - `ready`: at least one connection. With several, each has a checkbox, all
     ticked by default.
   - `needsSetup`: none, and the member holds `manage` for the domain.
   - `needsManager`: none, and the member may grant but not manage.
   - `unavailable`: the member's roles do not allow granting it.
4. **Consent POST.** The form posts `{request, credentials: {<domain>:
   [<connectionId>…]}}`, present only for entries the member narrowed. Pear
   re-checks each ID against the entry's `connections`, then grants:
   - all ticked, or one connection that the member left ticked → the scope as
     requested (no `connection`), so later connections at the domain are
     included; **(call)**
   - a subset → the scope with those `connection` IDs;
   - none ticked, or `needsSetup` skipped → the scope is left out.
5. **Outcome rule.** `needsManager` and `unavailable` scopes are left out of
   the grant and sign-in continues, as for data scopes a role lacks; the
   token response's `scope` tells the app what it got. **(call)** An app that
   cannot work without a credential checks the returned scope and sends a
   manager through authorize again.
6. **What is stored.** Only what the OAuth server stores for any scope
   today, with the credential scopes among the rest:
   - the access token, a stateless JWT carrying the scopes;
   - the refresh record in the OAuth server's keyval (client, subject,
     authorizer, scopes), one per refresh token;
   - the `ConnectedApp` row (org, client ID, scopes), overwritten at each
     sign-in;
   - the app-access record in the members space (`RecordAppAccess`).

   No rows in the credential store's grant table.

### Connecting during consent

Only for a member holding `manage`, always as an org connection with the
member as audit actor.

- **Which provider.** Providers declare the domains they serve through a new
  optional interface (GitHub → `github.com`, OpenAI → `openai.com`, …;
  builder names it). The requested domain's provider is the one declaring it
  or a parent of it. A domain no provider declares gets the generic API-key
  form with the host fixed to the requested domain. **(call)** MCP servers
  are not connected here; they are member sign-ins set up in MCP settings.
- **Form providers** (API key, basic): pear-pages renders the provider's
  `Fields()`. Submission posts to `POST /oauth/consent/credential`; pear
  calls `ConnectWithForm` and re-renders consent with the new connection
  listed. Secret fields are never echoed back.
- **Redirect providers** (OAuth): the same POST calls `StartConnection` with
  pear's callback `/oauth/credential-callback` and redirects the browser. The
  callback calls `CompleteConnection` and returns to the consent page. A
  provider error returns to consent with a message.
- **Integrations.** A redirect provider needs an integration (app client ID
  and secret). Consent uses the org's existing integration for the provider,
  else a preset. With neither, the entry is `needsManager` with the note
  "set this provider up in settings first". **(call)**
- **Check after connect.** A connection made here must be at the requested
  domain; if the result is not (the member signed in to a different
  instance), it is kept but not listed, and the entry stays `needsSetup`
  with a message.
- Both routes run as the signed-in member of the consent in progress, with
  the same request binding and CSRF protection as `POST /oauth/consent`. The
  redirect flow's connect state carries org, member and consent handle; the
  callback refuses a state whose member is not the session's.
- If the consent request expired during the round trip, the member lands on
  the existing expired-request error and the connection is kept.

### Consent screen (pear-pages `login/consent`)

A "Connected accounts" section under the data sections:

```
Connected accounts
  github.com — make requests as the org's accounts
    [x] acme-org (GitHub)      [x] acme-billing (GitHub)
  api.stripe.com — make requests with the org's key
    Not set up yet.   [ API key: ________ ]  [Connect]
  adp.com — read an access token
    Not set up yet. Ask someone who manages adp.com.       (not granted)
```

## Using a credential

New XRPC methods, the external half of the earlier spec's phase 4. Wire
formats for proxy, token and verify follow that spec.

- `network.habitat.credential.listConnections`: the org connections the
  calling session's scopes and authorizer currently allow:
  `{id, provider, name, hosts, actions}`.
- `network.habitat.credential.proxy`, `getAccessToken`, `verifyWebhook`, each
  naming a connection ID.

Checks, all at request time, for connection C and action A:

1. The caller is an org session (`authn.GroupSession`).
2. C is an active org connection of that org, and the provider supports A.
3. `SessionPermissions` — the token's scopes intersected with the
   authorizer's live roles, role policies included — allows A on C
   (`AllowsCredential` with C's hosts and ID).
4. The app is not paused or removed for the org.

The store gains a use path for a caller already authorized by scope: it
skips the grant-row lookup and keeps the active check, host and redirect
rules, refresh and audit. The consumer recorded is the session's client ID,
which `authn.GroupSession` must expose if it does not already.

No `rpc:` scope is needed for these methods. **(call)** None of them has
shipped, so nothing migrates.

## Management outside consent

- `network.habitat.credential.startConnection`, `connectWithForm`,
  `disconnect`, `listOrgConnections`: allowed to a member whose roles hold
  `manage` for the connection's domain. Admins hold it by default.
- "Which apps can use this connection" is computed from the org's
  `ConnectedApp` rows: every app whose stored scopes cover the connection.
  `network.habitat.listConnectedApps` already returns these scopes, so the
  credential ones appear there with no change. The row holds the most recent
  sign-in's scopes, so with several members' sessions it is a display, not
  the enforcement source; enforcement reads the token.
- MCP and LLM gateway methods keep their own `rpc:` rules.

## Revocation

- Removing an app's access to the org (the existing connected-apps removal)
  ends its sessions' use of credentials with everything else.
- To take one credential away from one app, a member signs the app in again
  and narrows or unticks it; the new session replaces the old scope. There
  is no per-connection revoke. **(call)** This is the cost of having no
  grant table; it matches data scopes.
- Changing a role policy, or the authorizer leaving or losing the role, takes
  effect on the next request (check 3). Access returns when a member who may
  grant it signs the app in.
- Disconnecting a connection ends all use of it. Scopes naming its ID match
  nothing afterwards.

## Audit

Every use records the client ID, authorizer, connection and action, as the
store does today. Connections made at consent record the member. Denials at
check 3 are audited with detail `scope_or_role_missing`.

## Rollout

1. Grammar, `Describe`, role policy record and methods, admin default.
2. Consent: props, narrowing, form and redirect connect.
3. Use and management methods, and the store's scope-authorized use path.

Each phase ships alone: after 1 nothing requests credential scopes; after 2
apps can hold credential scopes they cannot yet use.

## Left to the builder

- Go and TypeScript naming, lexicon field details, and where the consent
  credential handlers sit in `browser.go`.
- How the connect state carries the consent request handle.
- Copy for the consent section and its error states.
- Confirming that only granted scopes reach fosite's `GrantScope` with the
  new `unavailable`/`needsManager` split, which changes `grantableScopes`'
  return shape for its two callers.

## Testing

- `internal/scope`: parse, `Covers`, `Intersect`, `Describe` for credential
  scopes: parent and exact domains, public-suffix rejection, IP and
  single-label hosts, pattern hosts, action sets, connection narrowing.
- `atgrp`: role policy in `LoadAccess`; a member without the role gets the
  scope narrowed away at consent and refused at request time after losing it.
- `oauthserver`: each consent state; all-ticked versus subset grants; form
  connect; redirect connect round trip; a member without `manage` cannot post
  a connect; an ID outside the entry cannot be granted; a connection at the
  wrong domain is not listed; personal sessions drop the scopes.
- Use methods: each of the four checks failing on its own; an un-narrowed
  scope reaching a connection added after consent; a narrowed scope not
  reaching it; no row written to the store's grant table.
