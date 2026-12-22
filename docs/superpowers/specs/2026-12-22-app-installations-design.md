# App installations and signed assertions

Status: approved 2026-12-22, then corrected while planning (marked
**(corrected)**). [Plan](../plans/2026-12-22-app-installations.md). The first piece of the
[integrations platform](./2026-12-22-integrations-platform-architecture.md)
(its Decision 6). Choices I made that you did not state are marked **(call)**.

## Intent

When a customer's admin approves an app, the approval should belong to the
org, not to the admin's session. It should last until the org removes it, stop
at once when the org says so, and give the app exactly the slice approved. The
app should need nothing but its own signing key to use it.

Three problems close together: apps cannot be revoked today, access dies when
the approving admin leaves, and the platform would otherwise store a refresh
token for every customer.

## Goals

1. An org-owned **installation**: this app, this slice.
2. The app exchanges an assertion signed with its own key for a short-lived
   token on that installation. No refresh tokens.
3. An admin can pause, resume or remove it, effective on the next request.
4. The app can ask as one member and get only what that member may also read.
5. The same mechanism serves developers' apps and our connector service.

## Non-goals

- One approval page covering two apps, and picking channels or repositories.
  Each is a separate design. Until then the page shows whole requested scopes.
- Directory sync. A person must already be a member.
- Moving the Habitat app off its member-authorized sessions.
- Closing a paused connector's spaces to members, or deleting its spaces on
  removal (the rest of P3 in the connectors design). Both fit on top of this.
- Search across an org as a person.
- Creating the customer's org during an install. The platform design covers it;
  here the group must exist.
- Revoking ordinary sessions of apps that never installed.

## Today

- A group session names the member who authorized it. Each check intersects the
  token's scopes with that member's live roles
  (`atgrp.Store.SessionPermissions`), so it ends when they leave.
- Refresh and access token revocation return "not supported"
  (`oauthserver/fosite_storage.go`). `network.habitat.space.appAccess` records
  which apps signed in, for display only.
- Pear accepts signed assertions (RFC 7523) from a fixed list of built-in
  apps. That cannot simply be opened to everyone:
  - the app may name **any** account as the subject;
  - scopes come from the app's own metadata, so it approves itself;
  - used assertions are not recorded, so one can be replayed;
  - fosite's storage hook for that gets the assertion's ID without its issuer,
    and checks and records in two steps, so it cannot be made safe there.

## Approaches

**Where the approval lives**

- **A. A record in the org's members space (chosen).** Roles and credential
  policies already live there, it is written in the group's transaction, and
  the org's members can see what is installed. Each check loads one more
  record.
- B. A table in pear. Simple, but the org's own data would not show who has
  access to it, and it would be a second home for permissions.
- C. Make each app a member of the group with its own role. Existing checks
  would work unchanged, but every app needs an account and a role, and would
  appear in member lists and member-based access.

**How the app authenticates**

- **A. Signed assertion for a short-lived token (chosen).**
- B. A long-lived refresh token per org. This is what we have, with its
  storage and rotation problems.
- C. Sign every request. No tokens at all, but every endpoint and client would
  change.

## The installation record

`network.habitat.app.installation`, in the group's members space, keyed by
client ID as `appAccess` is (`AppAccessRkey`). A **reserved collection**: only
pear writes it, so nobody can grant access with an ordinary record write.

| Field | Meaning |
|---|---|
| `id` | New random ID at each installation, kept when the slice changes |
| `clientId` | The app |
| `scopes` | The approved slice |
| `status` | `active`, `paused` or `removed` |
| `approvedBy`, `approvedAt` | Who last approved it, for display |
| `removedAt` | Set on removal |

Tokens name `id`. Removing the app and installing it again makes a new ID, so
tokens from before the removal stay dead.

A removed record is kept, for two reasons: the org can see who used to have
access, and it blocks the way around removal. An app could otherwise keep an
ordinary group session, which cannot be revoked. So **once an app has an
installation record on a group, in any status, ordinary group sessions for
that client on that group are refused**: at sign-in, at refresh and on use. It
must install again. Members signing in to the app as themselves are
unaffected.

### What an installation may hold

An installation outlives its approver, so it is held to less than an admin's
session. These are checked when it is made and again on use:

- **Only the group's own spaces.** Every `space:` scope must resolve to the
  group as authority. Without this, a wide scope could reach another org's
  spaces that this group may read.
- **No writes or management in configuration spaces** (`org.atgrp.meta`,
  `org.atgrp.members`), and never `installation` records. An app cannot change
  roles, members or its own access.
- **No `rpc:` scopes (corrected).** The connectors set who reads a space through
  its member list, and pear decides that, and relationship methods called
  directly, by whether the caller may manage the space. An `rpc:` scope would
  add nothing, so asking for one is refused.
- **Credential scopes for use only, never `manage`.** An app asks for a provider,
  as today; the stored scope names the connections picked at consent, so later
  connections are not included by surprise. Connections that members share with
  the group's connectors are left out **(corrected)**: their scope cannot name
  them in advance. The connector service design has to settle that before
  Google Drive can move to an installation.

Developer apps ask for reads. The connector service is ours and also writes. A
developer app asking for write scopes is not blocked here; the platform decides
what its developers may request **(call)**.

A request that could never be granted is refused, not silently narrowed
**(call)**: it is a mistake in the app. Pushing is optional and the group can
change during sign-in, so this is checked on both ways in, and the final slice is
checked again at approval and at the code exchange.

## Installing

An app asks with `prompt=install`, next to the existing `prompt=create`. Its
client metadata must list the JWT bearer grant type and publish a key.

1. Pear works out the group from `login_hint`: a group's DID or handle, or a
   work email, whose domain belongs to one org. With no usable hint, the page
   asks for one of these. The email also says who is signing in. It is only
   looked up at this point. A domain with no org ends the request with
   `org_not_found`.
   Then the admin signs in as today, except that a new org's first person is let
   through to sign-in, which makes them its admin **(corrected)**. Today's page
   refuses anyone who is not already a member.
2. Pear checks that they may install apps: a new method,
   `network.habitat.app.install`, added to `ConfigureMethods`, so admins hold it
   by default. A member who may only read data cannot install.
3. The consent page says this access **stays until the org removes it**, even
   if the approver leaves.
4. On approval pear returns an authorization code, as usual.
5. The app exchanges the code. Pear re-checks the approver, writes the
   installation, and returns the group's DID as `sub`, the installation ID, the
   granted scopes and an access token. No refresh token.

**The app must learn the org from step 5, never from the redirect URL.**
Otherwise a customer could edit the redirect to name another org that uses the
same app, and the developer would connect them to that org's data. The code
exchange cannot be edited that way.

**Approving again** replaces the slice:

- Scopes the app no longer asks for, or the admin unticks, are dropped. The page
  lists what will be removed.
- Scopes the app asks for and already has, but which **this** approver cannot
  grant, are kept. A less powerful admin does not break an installation.
- A paused installation stays paused **(call)**.

## Getting a token

```
POST /oauth/token
grant_type = urn:ietf:params:oauth:grant-type:jwt-bearer
assertion  = JWT signed ES256
scope      = optional, to ask for less

header  { alg: ES256, kid }
claims  { iss: <client ID>, sub: <group DID>, aud: <pear issuer>,
          iat, exp, jti, person?: <DID or work email> }
```

Checks, in this order:

1. The assertion parses, `sub` is a group, and an installation exists for
   `iss` on it. **This comes before any network request**, so a stranger cannot
   make pear fetch URLs of their choosing.
2. The signature matches a key in the app's current metadata.
3. `aud` is this pear; `exp` is at most five minutes after `iat`; `iat` is not
   in the future beyond 60 seconds.
4. The assertion is unused: `PutIfAbsent` in keyval on a hash of `iss` and
   `jti`, kept until it expires. One atomic step.
5. The installation is active, and the requested scopes are within it.
6. `person`, if given, resolves to a current member of this group. An email is
   only looked up: it must not create an identity, as sign-in does.

The token is an ordinary pear access token: `sub` is the group, plus claims for
the installation ID, client ID and person. It lives as long as other access
tokens, because every use is checked live anyway **(call)**.

Fosite runs every handler that matches a grant type and fails on the first
error, and it fetches a supplied `client_id` before any handler runs. So:

- `HandleToken` answers an assertion naming a group itself, before fosite sees
  it **(corrected)**. Every other assertion goes to fosite, which keeps the
  built-in apps' path as it is.
- Check 1 runs first there. A `client_id`
  that differs from `iss` is refused there too.

**Errors.** `invalid_grant`, with a `reason` the app can act on:
`not_installed` (it was removed), `paused`, `person_not_member`. Reasons are given only after
the signature is verified; before that the answer is a bare `invalid_grant`, so
nobody can probe which apps an org uses. An installed app can learn whether an
email belongs to a member. I accept that **(call)**.

**Key rotation.** Pear fetches metadata on every exchange today, so removing a
key works at once. If a cache is added it must be short, and must refetch for an
unknown `kid`.

## Using it

An installation is a **new kind of caller** in `authn`, not a group session
without an authorizer. What it may do is the overlap of three things, read live:
its record's scopes, the token's scopes, and the space's own policy. A paused or
removed record, or one with another ID, allows nothing.

**It is refused by default.** Much of pear asks a caller only for its account
and then trusts that account. For an installation that account would be the
group, which owns every one of its spaces, so the slice would be ignored. An
installation therefore reports no account (`Subject` answers no) and is not a
group session. Each endpoint has to opt in:

| Endpoint | Installation |
|---|---|
| Record, blob and repo reads, `getSnapshot`, `subscribe`, search in one space | Allowed, within the slice |
| `listSpaces` | Allowed, once it filters by the slice. It ignores scopes today |
| Creating, updating and deleting spaces; writing records | Allowed, where the slice says so |
| A space's member list; relationship methods called directly | Allowed, as far as the slice reads, writes or manages the space |
| Credential use methods | Allowed, for the connections named |
| Pear's MCP endpoint | Refused. It keeps only the caller's account |
| Service auth, so every proxied call | Refused. Pear signs it as the bare group, and the receiver cannot tell it came from an app |
| Delegation tokens, so space credentials | Refused. A credential lasts ten minutes with no re-check, which would break "effective on the next request" |
| Everything else | Refused |

Refusing service auth and delegation tokens costs nothing: an installation covers only the group's own
spaces, which this pear hosts, so the app can always ask pear directly.

In `atgrp`, the group write and space functions take an `authorizer` DID. They
take a value instead that is either a member or an installation, a closed Go type
so the compiler finds each use. Members behave exactly as today. An installation
has no roles and may assign none.

The stream already re-checks access for every page, so a removed app stops
receiving events without disconnecting.

The credential store's unused `ConsumerStatus` check is answered from the
installation. Its audit names the client ID as consumer and no actor, because
the actor field holds only accounts **(corrected)**.

### Asking as a person

A token with `person` reads a space only when all of these hold now:

1. the installation and token cover it;
2. the person is still a member of the group; and
3. the space's policy lets the person read it.

It is **read-only**: no writes, management or credentials. It
cannot reach the person's own spaces or other orgs', because installations cover
only this group's.

The app states who is asking, and pear believes it. That is safe because the
answer is never more than the app could read without naming anyone. It protects
against the developer's mistakes, not against the developer.

## Managing

| Method | Does |
|---|---|
| `network.habitat.app.listInstallations` | The org's installations: app, slice, status, approver |
| `network.habitat.app.setInstallationPaused` | Pause or resume |
| `network.habitat.app.removeInstallation` | Mark the record removed |

The first is a member method, because the records are already visible to
members. The other two are configuration methods. `GrantBuiltinMethods` gives
them to existing groups. The Habitat app gets an "Apps with access" page:

```
Apps with access
Northwind     Slack messages, GitHub issues   approved by dana@  12 Dec
              [Pause] [Remove]
```

Removing an app stops access; it cannot recall what the app has already copied,
and anyone the app shared a space with keeps that access. The confirmation says
so. The second applies only to apps that may manage spaces.

## Known limits

- **A cursor misses older records when access widens.** The change log is in
  write order. When a slice grows, records already past the app's cursor become
  readable and are never sent. Access that shrinks sends no deletes either. The
  platform must re-read when the granted scopes change, and drop data it lost.
  The token response carries the scopes, so it can tell. Reading as a person has
  the same problem each time their access changes, so it suits lookups, not
  copying.
- **Apps are not told of a pause or removal.** They find out on the next token
  request.
- **Pear does not verify proof of possession** on access tokens, for these or
  any others, so a stolen token works until it expires.
- **A stolen signing key** reaches every org that installed the app, until the
  key is removed from its metadata.

## Rollout

Each step ships alone.

1. The new caller kind and the member-or-installation type, refused everywhere.
   No behaviour change.
2. The record, `prompt=install`, the code exchange and the management methods.
3. The assertion grant, without `person`.
4. `person`.
5. The "Apps with access" page. No outside app may install before this ships.

Before step 2, pear's MCP endpoint must stop ignoring a group session's scopes
and authorizer. Otherwise an app's old group session could still read there after
the app is removed. That fix is separate work.

Build on the connectors branch once it lands. It already adds the client ID to
group sessions and the credential use methods, and would conflict otherwise.

## Testing

- **Refused by default:** a table test over every pear route with an installation
  token, so a new endpoint fails until someone decides. It covers the MCP
  endpoint, proxied calls and delegation tokens.
- **Isolation:** `listSpaces` shows only the slice; an app installed on org A gets
  nothing on org B, for tokens, every kind of read, writes and the stream; a
  scope naming another authority is refused.
- **Lifetime:** the approver leaves and access continues; pause and remove act
  on a token already issued and on an open stream; a token from before a
  reinstall stays dead; an older ordinary group session, and its refresh token,
  stop working once the app is installed and after it is removed.
- **Assertions:** replay, two at once, wrong audience, wrong key, long expiry,
  a non-group subject, another app's `iss`; no fetch for an uninstalled `iss`.
- **Escalation:** no writes to roles, members or installations; no configuration
  methods; a reader cannot install; a weaker approver does not narrow.
- **Person:** private space they are in and one they are not; after they leave;
  every write path refused; an unknown email creates nothing.
- **Unchanged:** existing group session and built-in app tests pass as they are.

## Left to the builder

- Go type names, lexicon details and the claim names in the token.
- Whether the installation is loaded once per request or per check. It must not
  be cached across requests.
- Wording of the consent page.
