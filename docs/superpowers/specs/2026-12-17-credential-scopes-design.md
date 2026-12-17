# Credential scopes

Status: draft for review. Builds on
[the credential store](2026-12-16-credential-store-design.md) (phases 1–3
shipped) and replaces the "scope grammar does not change" call and the
"app asks for a connection" page in that spec's external-access section.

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
- A habitat record type that says which credential permissions each role
  holds, kept out of the `org.atgrp.role` standard record.
- Consent that shows credential requests, lets the member pick a connection,
  and connects a missing one in place.
- Request-time enforcement: token scope, the authorizer's live roles, and the
  store's grant rows all have to agree.

## Non-goals

- Member (personal) connections for external apps. Still deferred.
- Credential scopes on personal (non-org) sessions. They are dropped at
  consent. **(call)** Personal-session scopes are not enforced by default
  today, and credentials belong to orgs.
- Narrowing a credential to paths or provider scopes. A grant still covers
  the whole connection.
- Creating a non-preset OAuth integration (client ID and secret) during
  consent. See "Connecting during consent".

## Anti-goals

- An app obtaining a credential because a scope string parsed. A scope is a
  ceiling; use still needs a grant row and a live role.
- A member connecting or granting a credential their roles do not allow
  because the consent page was the entry point.
- A secret, authorization code or form value reaching the app or the browser
  after submission.

## Approaches

1. **Provider in the scope, connection bound at consent (chosen).** The app
   asks for `credential:github?action=proxy`. At consent the member picks or
   creates the connection; the choice is saved as the grant row the store
   already requires. Apps can name what they need before any connection
   exists, the phase 1 use checks stay as they are, and admins keep a
   per-connection list of apps.
2. **Provider only, no binding.** Scope plus role is the whole authorization
   and an app may use every connection of that provider. Fewest parts, but an
   org with two accounts at one provider exposes both, and there is no
   per-connection list.
3. **Connection ID in the scope.** Precise, but an app cannot name a
   connection that does not exist, which rules out connecting during consent.

For where role permissions live: extending `org.atgrp.role.permissions` with
`credential:` strings was considered and rejected by the requester in favour
of a new `network.habitat.*` record, so the interoperable role record carries
only what other atgrp implementations understand.

## Scope grammar

```
credential:<provider>?action=<action>[&action=…][&host=<hostname>]
```

- `<provider>` is a registered `credentials.ProviderID` (`github`, `openai`,
  `mcp`, …) or `*`. `*` is valid only in role policies, not in an app's
  request. **(call)**
- `action` is one or more of `proxy`, `token`, `verify`, and, in role
  policies only, `manage`. No `action` means `proxy`. **(call)**
- `host` is a literal hostname, compared case-insensitively; no patterns.
  A connection matches `host=h` when `h` satisfies one of the connection's
  host rules (`HostRule.Matches`). A grant still covers the whole connection,
  so consent lists every host of a connection the member picks. **(call)**
- `host` is required in an app's request for providers whose hosts come only
  from connection params (`mcp`, `genericapikey`, `ollama`). These providers
  implement a new optional marker interface in `internal/credentials`
  (builder names it); PAR rejects their scopes without `host`. For other
  providers `host` is optional, and a request without it matches only
  connections on the provider's default hosts (so an OpenAI connection
  pointed at a proxy needs `host`). **(call)** Without this "an API key"
  would say nothing about where the key may be sent.
- Requested scopes are normalised: scopes with the same provider and host
  merge into one with the union of their actions. One (provider, host) pair
  is one consent entry and one connection choice. **(call)**
- Unknown providers and actions are malformed, as unknown permission sets
  are today.

`internal/scope` gains `Credential{Provider Selector; Host Selector; Actions}`
implementing `Scope`, with `Covers` and `Intersect` defined the obvious way
(`*` covers any provider; no host covers any host; actions intersect as
sets; a named host covers only that host). `scope.Set` gains
`AllowsCredential(provider, host, action)`. `scope.All()`, which the group
account itself holds, covers every credential permission including `manage`.
**(call)**
`Describe` returns a description with a new resource `credential`, the
provider's display name, and one permission line per action.

`include:` permission sets may contain credential scopes; nothing bundled
does yet.

## Role policy record

New lexicon `network.habitat.credential.rolePolicy`:

- A record in the org's members space, written by the group, keyed by role
  ID (the same key as the `org.atgrp.role` record it extends).
- One field, `permissions`: an array of `credential:` strings in the grammar
  above, at most 100. Other scope kinds are rejected on write.
- A policy whose role record does not exist is ignored; the role-delete
  write path deletes the policy with it.
- Only pear writes it, as the group, through the methods below, as it does
  role records. The members-space write guard refuses the collection to
  every other writer, so validation cannot be bypassed with a raw record
  write.
- Policies are loaded with the role records wherever roles are loaded (one
  more batched read in the same path); no separate cache.

Meaning of a permission held by a role:

- `proxy`, `token`, `verify`: a member with the role may grant an app that
  use of a matching org connection.
- `manage`: a member with the role may connect, reconnect and disconnect
  matching org connections, during consent or through the XRPC methods
  below. `manage` implies nothing about granting; a role usually holds both.

`atgrp.LoadAccess` adds the role policies of the member's roles to
`access.Permissions`, so `AuthorizeGroupScopes` (consent) and
`SessionPermissions` (every request) cover credentials with no new code path.

Defaults: `GrantBuiltinMethods` gives the admin role a policy of
`credential:*?action=proxy&action=token&action=verify&action=manage` where it
has none. The member role gets no policy. Editing policies is a
configure-level method, `network.habitat.credential.putRolePolicy` /
`deleteRolePolicy`, added to `atgrp.ConfigureMethods`. **(call)** XRPC
methods rather than raw record writes, so the write is validated against the
provider registry.

## Authorization flow

Changes to `internal/oauthserver`, in the order a request meets them.

1. **Client metadata and PAR.** Credential scopes pass fosite's scope
   strategy through `scope.Granted(...).AllowsAll`, like `space:` scopes. A
   request scope with `provider=*` or `action=manage` is rejected at PAR.
2. **Narrowing.** For an org subject, `grantableScopes` already intersects
   the request with the authorizer's roles. Credential scopes the member
   cannot grant are no longer silently dropped: they are returned separately
   so consent can show them as unavailable. For a personal subject, all
   credential scopes are dropped.
3. **Consent props.** `consentPage` adds `credentials`, one entry per
   requested credential scope:

   | Field | Meaning |
   |---|---|
   | `scope`, `provider`, `title`, `actions`, `host` | what is asked |
   | `state` | `ready`, `needsSetup`, `needsManager`, or `unavailable` |
   | `connections` | `{id, name, hosts}` for matching active org connections the store can grant for these actions |
   | `connect` | when the member holds `manage`: `{kind: "redirect"}` or `{kind: "form", fields}` from the provider's `Fields()` |

   - `ready`: at least one matching connection. One is preselected; several
     show a picker.
   - `needsSetup`: none, and the member holds `manage` for it.
   - `needsManager`: none, and the member may grant but not manage.
   - `unavailable`: the member's roles do not allow granting it.
4. **Outcome rule.** `needsManager` and `unavailable` scopes are left out of
   the grant and sign-in continues, as for data scopes a role lacks; the
   token response's `scope` tells the app what it got. A `needsSetup` scope
   the member skips is also left out. **(call)** An app that cannot work
   without a credential checks the returned scope and sends a manager through
   authorize again.
5. **Consent POST.** The form posts `{request, credentials: {<scope>:
   <connectionId>}}`. For each chosen connection pear checks it still matches
   provider, host and org, then calls `credentials.Grant(org, conn,
   client_id, actions, authorizer)`. Grants and the session are written
   together; a failed grant fails the consent.
6. **Existing grants.** A client holds at most one granted connection per
   (provider, host) entry. If it already holds one, that connection is
   preselected. On approval the chosen connection's grant is set to the
   entry's actions, and the client's grants on other connections matching the
   same entry are revoked. Grants for entries not in this request are left
   alone. **(call)**
7. **Narrowed scopes in the token.** Only granted scopes are passed to
   fosite's `GrantScope`, which is how role-narrowed data scopes already
   stay out of the token; the builder confirms this holds for the new
   `unavailable`/`needsManager` split, which changes `grantableScopes`'
   return shape for its two callers.

### Connecting during consent

Only for a member holding `manage`, always as an org connection with the
member as audit actor, named `<provider>` or `<provider>:<host>`, with a
numeric suffix if taken. **(call)**

- **Form providers** (API key, basic): pear-pages renders the fields.
  Submission posts to `POST /oauth/consent/credential` with the consent
  request handle; pear calls `ConnectWithForm` and re-renders consent with
  the new connection selected. Secret fields are never echoed back.
- **Redirect providers** (OAuth): `POST /oauth/consent/credential` calls
  `StartConnection` with pear's callback `/oauth/credential-callback` and
  redirects the browser. The connect state stores the consent request handle;
  the callback calls `CompleteConnection` and returns to the consent page.
  A provider error returns to consent with a message and the scope still
  `needsSetup`.
- **Integrations.** A redirect provider needs an integration (app client ID
  and secret). Consent uses the org's existing integration for the provider,
  else a preset. With neither, the entry is `needsManager` with the note
  "set this provider up in settings first". **(call)** Entering an OAuth
  app's client secret is an admin task that does not belong in a sign-in.
- Both routes run as the signed-in member of the consent in progress, with
  the same request binding and CSRF protection as `POST /oauth/consent`. The
  redirect flow's connect state carries org, member and consent handle; the
  callback refuses a state whose member is not the session's.
- The consent request stays valid for the round trip; if it expired, the
  member lands on the existing expired-request error and the connection that
  was made is kept.

### Consent screen (pear-pages `login/consent`)

A "Connected accounts" section under the data sections:

```
Connected accounts
  GitHub — make requests as the org's GitHub connection
    ( • ) acme-org        ( ) acme-billing
  Stripe (api.stripe.com) — make requests with an API key
    Not set up yet.   [ API key: ________ ]  [Connect]
  ADP — read an access token
    Not set up yet. Ask someone who manages ADP.          (not granted)
```

## Using a credential

New XRPC methods, the external half of the earlier spec's phase 4. Wire
formats for proxy, token and verify follow that spec; this section fixes who
may call them.

- `network.habitat.credential.listConnections`: the connections the calling
  app holds grants for: `{id, provider, name, hosts, actions}`.
- `network.habitat.credential.proxy`, `getAccessToken`, `verifyWebhook`.

Checks, all at request time, for connection C and action A:

1. The caller is an org session (`authn.GroupSession`); its client ID is the
   consumer.
2. The token carries a credential scope covering C's provider, host and A.
3. The authorizer's live roles still hold that permission (through
   `SessionPermissions`, which now includes role policies).
4. The store's existing checks: grant row for (C, consumer) with A, C
   active, consumer not paused.

No `rpc:` scope is needed for these methods. **(call)** The credential scope
is the permission; asking apps for both would be noise. This replaces check 6
in the earlier spec; none of these methods has shipped, so nothing migrates.

`authn.GroupSession` must expose the session's client ID if it does not
already.

## Management outside consent

- `network.habitat.credential.startConnection`, `connectWithForm`,
  `disconnect`, `listOrgConnections`, `listGrants`, `revokeGrant`: allowed to
  a member whose roles hold `manage` for the provider (and host), replacing
  the configure-level rule in the earlier spec. Admins hold it by default, so
  nothing changes for existing orgs.
- MCP and LLM gateway methods keep their own `rpc:` rules.

## Revocation

- Removing an app's access to the org (the existing connected-apps removal)
  revokes all of that client's grants.
- Changing or deleting a role policy takes effect on the next request, by
  check 3. Grant rows are left in place and become usable again if the
  permission returns. **(call)**
- If the authorizing member leaves the org or loses the role, that session
  loses the credential by check 3 (`SessionPermissions` already gives a
  departed authorizer nothing). The grant row stays; the app works again
  when a member who may grant it signs the app in. No pruning job.
- Disconnecting a connection deletes its grants, as today.

## Audit

Grants made at consent record the authorizing member as actor and the client
ID as consumer. Connections made at consent record the member. Denials at
checks 2 and 3 are audited with details `scope_missing` and `role_missing`.

## Rollout

1. Grammar, `Describe`, role policy record and methods, admin default.
2. Consent: props, picker, grants on approval, form and redirect connect.
3. Use and management methods.

Each phase ships alone: after 1 nothing requests credential scopes; after 2
apps can be granted credentials they cannot yet use.

## Left to the builder

- Go and TypeScript naming, lexicon field details, and where the consent
  credential handlers sit in `browser.go`.
- How the connect state carries the consent request handle.
- Copy for the consent section and its error states.

## Testing

- `internal/scope`: parse, `Covers`, `Intersect`, `Describe` for credential
  scopes, including `*`, hosts and action sets.
- `atgrp`: role policy in `LoadAccess`; a member without the role gets the
  scope narrowed away at consent and refused at request time after losing it.
- `oauthserver`: each consent state; form connect; redirect connect round
  trip; a member without `manage` cannot post a connect; a connection of
  another org or host cannot be chosen; personal sessions drop the scopes.
- Use methods: each of the four checks failing on its own.
