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
- Each provider's ID is its domain, and that is what a scope names. A scope may narrow to specific connections of the provider; the
  default is all of them.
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

## Approaches

1. **Scope and live roles only, providers named by domain (chosen by the
   requester).** Nothing is stored per app. The session's scope says which
   domain, which actions and, optionally, which connections; each request is
   checked against it and against the authorizer's current roles. This is
   how `space:` scopes work. Costs: a connection added later for a provider is
   usable by every app holding the un-narrowed scope, and "which apps can use
   this connection" is answered from the org's app-access records, not a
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

- `<domain>` is a `credentials.ProviderID`, or `*`. Provider IDs become
  domains: `github` → `github.com`, `openai` → `openai.com`, `anthropic` →
  `anthropic.com`, `google` → `google.com`, `slack` → `slack.com`, and so on
  for each provider that fronts one service. The registry already refuses a
  duplicate ID, so a domain names exactly one provider. No stored rows hold
  the old IDs, so the rename needs no data migration.
- The scope names the provider and nothing else: there is no matching against
  connection hosts and no domain validation beyond "is this a registered
  provider ID". A request naming an unknown provider is refused at PAR. A
  role policy may name one: it grants nothing until such a provider exists,
  and an app still cannot request it.
- `*` is valid only in role policies, not in an app's request. **(call)**
- Providers that front no single service (`mcp`, `genericapikey`, `ollama`)
  keep their current non-domain IDs and cannot be requested by apps: a
  requestable ID is one that is a domain. **(call)** A service an app needs
  gets its own provider, which is the existing "providers are code" rule.
- `action` is one or more of `proxy`, `token`, `verify`, and, in role
  policies only, `manage`. No `action` means `proxy`. **(call)**
- `connection` narrows the scope to those connection IDs. Absent means every
  active org connection of the provider, including ones connected later. An
  app's request never carries `connection`; consent adds it when the member
  narrows. **(call)** IDs, not names: a reconnect keeps the ID, a deleted and
  re-created connection does not silently inherit access.
- Requested scopes are normalised: scopes with the same domain merge into one
  with the union of their actions.

`internal/scope` gains a `Credential` scope value holding one provider, one
action and one connection selector; a scope string expands to one value per
action and connection, as a `space:` string expands per action. (Scope values
are map keys, so the value cannot hold lists.) `Covers` and `Intersect`: `*`
covers any provider, otherwise providers compare by equality; actions must
match; no connection covers any, a named connection covers only itself.
`scope.Set` gains `AllowsCredential(provider, connectionID, action)`.
`internal/scope` keeps no provider list: any domain parses, and whether it is
a registered provider is checked where the registry is at hand, at PAR. A
scope naming an unknown provider matches no connection.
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
  above, at most 100 of at most 2000 characters each. The field is
  required; an empty array is a policy that grants nothing. Other scope
  kinds are rejected on write.
- A policy whose role record does not exist is ignored; the role-delete
  write path deletes the policy with it, in the same transaction.
- It is managed exactly as `org.atgrp.role` records are: written and deleted
  by members through the ordinary space record writes (`putRecord`,
  `applyWrites`, `deleteRecord` as the group, from a group session the
  member authorized), and read with `listRecords`. There are no XRPC methods
  for it. The collection is not reserved.
- The atgrp write guard checks each write as it checks a role write. The
  record may live only in the members space. The key must be a valid role
  ID, and the writer must be able to assign that role (`canAssign`), or the
  write is forbidden. A put needs the role to exist, in the store or created
  earlier in the same batch; a delete does not, so a policy left behind can
  be cleared. Every entry must parse as a `credential:` permission. Each
  entry the policy did not already have must expand only to scopes the
  writer holds, or that the policy already covered: a member can grant what
  they hold, narrow what is there, and keep entries they lack, but never add
  one. The session itself needs write access to the collection in the
  members space, which the admin role's `space:*?collection=*` gives.
- Making a role a default, including creating it as one, hands its policy
  to every invitee, so the writer must hold every credential permission in
  the role's policy as the batch leaves it (a policy write in the same batch
  counts in place of the stored one), or the write is forbidden.
- A role created without a policy write in the same batch starts with no
  policy: one already stored under its ID, left by a group-authored write,
  is deleted in the same transaction.
- Providers are not checked on write. A policy naming a provider
  the host does not know is stored and grants nothing; an app's request for
  it is still refused at PAR. This keeps atgrp free of the provider
  registry.
- Policies are loaded with the role records wherever roles are loaded; no
  separate cache.

Meaning of a permission held by a role:

- `proxy`, `token`, `verify`: a member with the role may grant an app that
  use of matching org connections.
- `manage`: a member with the role may connect, reconnect and disconnect
  matching org connections, during consent or through the credential XRPC
  methods. A role usually holds both.

`atgrp.LoadAccess` adds the role policies of the member's roles to
`access.Permissions`, so `AuthorizeGroupScopes` (consent) and
`SessionPermissions` (every request) cover credentials through the existing
path.

Defaults: group creation (`Bootstrap`) and `GrantBuiltinMethods` give the
admin role a policy of
`credential:*?action=proxy&action=token&action=verify&action=manage` where it
has none, written as the group rather than through the write guard. The
member role gets no policy. Deleting the admin role's policy record is not
durable: a later builtin-methods migration seeds it again when none is
stored. Writing it with `permissions: []` opts the admin role out for good.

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
   | `connections` | `{id, name, provider, hosts}` for active org connections of the provider that the member may grant and that support the actions |
   | `connect` | when the member holds `manage`: `{kind: "redirect"}` or `{kind: "form", fields}` |

   *As built:* the prop is `provider`, not `domain`, and each connection is
   `{id, name}`. An `unavailable` entry may carry a `note`, e.g. when the
   provider serves none of the requested actions.

   - `ready`: at least one connection. With several, each has a checkbox, all
     ticked by default.
   - `needsSetup`: none, and the member holds `manage` for the provider.
   - `needsManager`: none, and the member may grant but not manage.
   - `unavailable`: the member's roles do not allow granting it.
4. **Consent POST.** The form posts `{request, credentials: {<domain>:
   [<connectionId>…]}}`, present only for entries the member narrowed. Pear
   re-checks each ID against the entry's `connections`, then grants:
   - all ticked, or one connection that the member left ticked → the scope as
     requested (no `connection`), so later connections of the provider are
     included; **(call)**
   - a subset → the scope with those `connection` IDs;
   - none ticked, or `needsSetup` skipped → the scope is left out.

   *As built:* granted scope strings are canonical, written from what was
   granted: `credential:openai.com` comes back as
   `credential:openai.com?action=proxy`. Only when every connection is
   ticked and nothing (roles, provider support) narrowed the scope is the
   raw requested string returned.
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
   - the app-access record in the org's members space (`RecordAppAccess`:
     client ID and scopes), overwritten at each sign-in.

   No rows in the credential store's grant table.

### Connecting during consent

Only for a member holding `manage`, always as an org connection with the
member as audit actor.

- **Which provider.** The one the scope's domain identifies.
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
  stripe.com — make requests with the org's key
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
   (`AllowsCredential` with C's provider domain and ID).
4. C's provider is not `Private`.
5. The app is not paused for the org, once the connectors plan adds pausing.

The handler makes these checks. The store makes none about who is calling: it
keeps the active check, host and redirect rules, refresh and audit. The consumer recorded is the session's client ID,
which `authn.GroupSession` must expose if it does not already.

No `rpc:` scope is needed for these methods. **(call)** None of them has
shipped, so nothing migrates.

## Management outside consent

- `network.habitat.credential.startConnection`, `connectWithForm`,
  `disconnect`, `listOrgConnections`: allowed to a member whose roles hold
  `manage` for the connection's provider. Admins hold it by default.
- "Which apps can use this connection" is computed from the org's app-access
  records (`network.habitat.space.appAccess` in the members space): every app
  whose recorded scopes cover the connection. The record holds the most
  recent sign-in's scopes, so with several members' sessions it is a display,
  not the enforcement source; enforcement reads the token.
- MCP and LLM gateway methods keep their own `rpc:` rules.

## Revocation

- Removing an app's access to the org would end its use of credentials with
  everything else, but pear has no way to remove a connected app today; that
  is the connectors plan's work and is not added here. Until then the ways to
  cut an app off are the three below.
- To take one credential away from one app, a member signs the app in again
  and narrows or unticks it; the new session replaces the old scope. There
  is no per-connection revoke. **(call)** This is the cost of having no
  grant table; it matches data scopes.
  *Superseded: earlier sessions keep their scope. See "Cutting an app off" in
  [how apps use connections](2026-12-29-app-credential-use-design.md).*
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

1. Provider IDs renamed to domains; grammar, `Describe`, role policy record
   and its write guard, admin default.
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
  scopes: known and unknown domains, `*`, action sets, connection
  narrowing. Renamed provider IDs: the MCP and LLM gateways and both legacy
  moves still pass.
- `atgrp`: role policy in `LoadAccess`; a member without the role gets the
  scope narrowed away at consent and refused at request time after losing it.
  Policy record writes: refused outside the members space, for a missing
  role, a role the writer cannot assign, a non-credential entry, a missing
  `permissions`, and an entry the writer lacks; allowed to keep or narrow an
  existing entry; a role and its policy written and deleted in one batch.
- `oauthserver`: each consent state; all-ticked versus subset grants; form
  connect; redirect connect round trip; a member without `manage` cannot post
  a connect; an ID outside the entry cannot be granted; a provider without a
  domain cannot be requested; personal sessions drop the scopes.
- Use methods: each of the four checks failing on its own; an un-narrowed
  scope reaching a connection added after consent; a narrowed scope not
  reaching it; no row written to the store's grant table.
