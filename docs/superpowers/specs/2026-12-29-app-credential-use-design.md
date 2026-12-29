# How apps list, choose and use connections

Status: draft for review. Builds on
[credential scopes](2026-12-17-credential-scopes-design.md) and
[credential providers](2026-12-18-credential-providers-design.md). It
replaces the "Using a credential" section of the first, its rule for taking
a credential away from one app, and the "Proxy" section of
[the credential store](2026-12-16-credential-store-design.md).

Statements marked **(call)** are choices made while writing this, not things
the requester decided; correct any of them.

## Intent

An org can hold several connections of one provider, such as two Slack
workspaces. An app can be granted Slack, but it can't find out which
connections that covers, and it can't make a request with one. This design
gives an app both: a list of the connections it may use, and a method that
sends a request with the one it names.

It also fixes two things that go wrong once an org has several connections
of a provider: nobody can choose whether a connection uses Habitat's app or
the org's own, and reconnecting can silently point a connection at a
different workspace.

## Today

- Every connection has an ID that reconnecting keeps, a name, and the
  account the vendor reported.
- An app asks for a provider (`credential:slack.com?action=proxy`), never a
  connection. The person consenting picks which connections it covers. If
  they leave none out and their roles don't name particular connections, the
  grant covers later connections of the provider too. The consent page
  doesn't say so.
- `listConnections` takes only a member's service auth. The org session that
  holds the app's grant is refused.
- Nothing calls `Store.Transport` for an app.
- An org's own OAuth client always wins over Habitat's, for new connections
  and reconnected ones.
- An org session's access token doesn't say which app it was issued to.
- Signing an app in again with less access leaves its earlier sessions as they
  were, and each refresh keeps them going. The scopes design assumed the new
  session replaced the old one. So nobody can take credentials away from one
  app without also taking them from others.

## Goals

1. An app with a `credential:` scope can list exactly the connections it may
   use, and tell them apart.
2. An app can send a request to the vendor's API with a connection it names,
   and never sees the credential.
3. A person who manages a provider can choose, per connection, between
   Habitat's app and the org's own.
4. A connection's ID always means the same vendor account.
5. The audit log names the app behind every use.
6. An org can cut one app off from its credentials at once.

## Non-goals

- `getAccessToken` and `verifyWebhook`. The store already has both; each gets
  a method when an app needs it, with the checks in "Who may use what".
- Delivering webhooks. With Habitat's Slack app, Slack sends every
  workspace's events to one URL of Habitat's, so routing them to apps needs
  its own design.
- Members' own connections. An app uses the org's only, as the scopes design
  decided.
- Several clients of the org's own for one vendor app.
- One MCP server reaching several of a member's accounts. The gateway keeps
  using the oldest.
- Rate limits, beyond a cap on requests in progress.
- Removing an app from an org altogether. Cutting it off here covers
  credentials only, not the org's data.

## Anti-goals

- Pear choosing a connection for the app. A request that names none is an
  error, even when there is only one: a second connection added later would
  otherwise change where the app's data comes from.
- An app learning that a connection exists when it may not use it.

## Approaches

**How an app names a connection.**

1. **By ID, in each request (chosen).** The app lists its connections and
   sends the ID of one. Works for an app that uses one connection, lets a
   person pick, or uses them all.
2. **A default per provider.** Less for a simple app to do, but it breaks the
   first anti-goal.
3. **One session per connection**, chosen at consent. Requests need no ID,
   but an app that syncs three workspaces would need three sign-ins.

**The shape of a proxied request.**

1. **A JSON request, and the vendor's response streamed back (chosen).** The
   request fits the generated clients, and the vendor URL isn't part of
   pear's own, which traces and logs keep. The body is base64, a third larger,
   which is fine for API calls.
2. **Raw both ways**, with the target in headers. No base64, but every header
   an app forwards must also be allowed by CORS, and no generated client can
   build the request.
3. **JSON both ways.** Simplest to describe, but pear would hold every
   download in memory and could not stream.

**Which app a connection uses.**

1. **A choice on the connection page (chosen).** Shown only when there is
   one to make.
2. **A setting for the whole org.** It can't express one workspace on each.
3. **Let the calling app decide**, with a link parameter. An app has no
   reason to know whose client is used.

## Who may use what

An app acts through an org session: an OAuth session of the org, which a
member authorized. For connection C and action A, all of these hold on every
request:

1. The session is an org session. A person's own session is refused.
2. C is one of that org's own connections, not a member's.
3. The session's scopes and the authorizing member's current roles both allow
   A on C (`AllowsCredential` over `SessionPermissions`).
4. C's provider is registered and not `Private`.
5. The app hasn't been cut off since the session was approved (see "Cutting
   an app off").

The handlers make these checks, as the store makes none about who is calling.
`authn.GroupSession` gains one method that returns the credential permissions
the session holds now, loaded once per request. No `rpc:` scope is needed:
the `credential:` scope is the permission.

A connection that fails check 2, 3 or 4 is answered as `ConnectionNotFound`,
whether or not it exists.

**Naming the app.** Access tokens gain a `client_id` claim (RFC 9068), and
`authn.CredentialInfo` and `GroupSession` carry it. The store's consumer for
an app is `app:` followed by the client ID, built in one place, so no client
ID can pass for one of pear's own `pear:` consumers, which may reach private
hosts. The event's actor is the authorizing member. The event log
keeps the whole client ID: today both the column and the code cut it at 255
characters. A token issued before this change has no claim; these methods
answer it as an expired token, so the app refreshes it. **(call)**

## Cutting an app off

`network.habitat.credential.removeApp` takes an org and a client ID. After
it, no session approved before that moment can list or use the org's
credentials. Signing the app in again gives it whatever is granted then.
**(call)**

- This is also how to narrow an app: cut it off, then sign it in again and
  untick what it shouldn't have.
- Members call it the way they call the credential methods for the org's
  clients, and the same roles hold it: admins by default.
- Pear keeps one row per org and app with the time of the last cut-off.
  Access tokens carry `auth_time`, when the person approved the app, which
  refreshing doesn't change. A session with no recorded approval time counts
  as older than any cut-off.
- A session that is cut off gets an empty list and `ConnectionNotFound`.
- The method comes first. A button for it in the org's settings is separate
  work. **(call)**

Checking the app's recorded access instead was considered. That record holds
only the latest sign-in's scopes, so a member with fewer rights signing in
would cut off a sync that another member had set up.

## Listing connections

`network.habitat.credential.listConnections` also takes an org session.
**(call)** One method, because it answers the same question for whoever asks:
which connections can I see here.

- `org` must be the session's org.
- It returns the connections for which the session holds at least one action
  the provider supports. An app with no `credential:` scope gets an empty
  list.
- Connections that need signing in again are included, with their status, so
  the app can say so instead of losing them. **(call)**
- What a member sees through service auth does not change, apart from the new
  fields.

New fields on a connection:

| Field | Meaning |
|---|---|
| `accountId` | The vendor's own ID for the account, such as Slack's team ID. Absent when the provider reports none. |
| `hosts` | The hosts the proxy will send requests to. `*.` stands for one label. |
| `actions` | What this session may do with it. Set only for an org session. |

**What an app does with the list.** With one connection, use it. With
several, ask the person or use them all. Store the ID, never the name:
names and accounts can be changed or repeated. An app whose grant covers
later connections lists again to find them. This goes in the lexicon's
description.

An app can also send a manager to the connection page to connect another
account, as today, and gets the new connection's ID on return. If the
person had narrowed the app's grant, the new connection is outside it and the
app must send them through sign-in again.

## Making a request

`POST /xrpc/network.habitat.credential.proxy`, a procedure:

```json
{
  "connection": "7c0e…",
  "method": "GET",
  "url": "https://slack.com/api/conversations.list?limit=200",
  "headers": [{ "name": "Accept", "value": "application/json" }],
  "body": { "$bytes": "…" }
}
```

- `connection`, `method` and `url` are required. `headers` and `body` are
  optional. There is no `org`: the session has one.
- `url` is a full `https` URL on one of the connection's `hosts`. A provider
  can have several hosts, so a path alone would be ambiguous.
- The store applies its existing rules: the host list, no `Authorization`,
  `Cookie` or `Proxy-Authorization`, no `TRACE` or `CONNECT`, public
  addresses only, one refresh and retry on a 401.
- An app's body may be up to 8 MiB, less than the store's own 32 MiB, because
  pear holds it in memory. **(call)**
- At most 8 requests per app and org, and 64 in all, are in progress at once
  on each pear process. **(call)**
- Pear drops hop-by-hop headers, `Host`, `Content-Length` and
  `Accept-Encoding` from `headers`, so the body comes back decoded.

**When the vendor answers, pear answers 200**, whatever the vendor's status:

- `Habitat-Proxy-Status` is the vendor's status.
- Each vendor header is sent as `Habitat-Proxy-Header-<name>`, apart from
  hop-by-hop headers, `Set-Cookie` (as today) and `Content-Length`. All of
  them are exposed to browsers.
- `Content-Type` is also sent under its own name, with
  `X-Content-Type-Options: nosniff`.
- The body is streamed as it arrives. If the vendor's connection breaks
  part-way, so does the response.

The vendor's status is kept out of pear's own because clients act on it. A
vendor's 401 passed through would make an atproto client refresh its Habitat
session and retry; Google's even carries `error="invalid_token"`. **(call)**

Redirects are returned, not followed, as the store does today. The app can
follow a download link itself, without the credential.

A request gets 60 seconds to the vendor's response headers and 5 minutes in
all. **(call)**

**Errors from pear** are ordinary XRPC errors, without
`Habitat-Proxy-Status`:

| Error | Status | When |
|---|---|---|
| `ConnectionNotFound` | 400 | It doesn't exist, or the session may not use it for `proxy`. |
| `ConnectionInactive` | 400 | Someone must sign in to the account again. The app can send a manager to the connection page with `reconnect`. |
| `RequestNotAllowed` | 400 | The host, method or a header breaks a rule above. The message says which. |
| `PayloadTooLarge` | 413 | The body is over the limit. |
| `TooManyRequests` | 429 | Too many requests are already in progress. |
| `UpstreamFailed` | 502 | The vendor couldn't be reached, or the token couldn't be refreshed just now. |
| `UpstreamTimeout` | 504 | The vendor took too long. |

No message carries the vendor's own error text, which may hold a secret.
Every request is recorded once, by the store, as today: app, member,
connection, method, host and path, never the query, headers or body. The
checks above run before the store is asked, so a request they refuse is not
in the log. **(call)** It names a connection the session can't see.

**Traces.** Pear's outbound spans record the full vendor URL today. For
requests made with a connection, by any consumer, they must leave out the
query, as the audit log does: it can hold search terms, emails or signed
parameters.

**What a grant means.** `proxy` covers everything the credential can do at
the vendor, including changing data or revoking the token, as the credential
store design decided. See "Consent page" for how the person is told.

## Choosing whose app

A provider that signs in through a vendor app can use Habitat's client or the
org's. The connection page shows a choice, "Habitat's Slack app" or "Acme's
own Slack app", when all of these hold:

- both clients exist;
- the person manages the provider (`credential:` with `manage`);
- the provider signs in by redirect.

Otherwise the page names the app in use, as today. **(call)** A member
connecting their own account doesn't choose: an org that registered its own
app expects its members to go through it.

- **New connection:** the org's own is selected first.
- **Reconnect:** the one the connection was made with is selected, and used
  when there is no choice to show. This changes today's rule, under which a
  reconnect moved to the org's client. If Habitat no longer has that client,
  the org's is used.
- The server checks the choice again on submit. A choice the person may not
  make, or a client that has gone, is an error on the page.
- Connecting from the consent page keeps the default, with no choice.
  **(call)** Someone who wants the other app uses the connection page.

`ConnectInput.Client` already names a client; it gains a value for Habitat's.
Empty means the rules above. The connection still records the client it used,
so nothing changes when it is used or refreshed.

## A connection keeps its account

Apps hold connection IDs, so an ID must not come to mean another workspace.

- A provider can report the vendor's ID for the account, under a reserved
  params key beside `account`. It is stored in its own column,
  `account_id`.

  | Provider | Org connection | Member connection |
  |---|---|---|
  | Slack | team ID | team ID and user ID |
  | Google products | the account's `sub` | the same |
  | Others | none | none |

- **Reconnecting to a different account is refused**, and the connection is
  left as it was. The page says: "You signed in to Globex, but this
  connection is for Acme. To use Globex, add it as a new connection."
  Accounts are compared by ID, not name.
- The migration fills in Slack connections, whose IDs are already in their
  params. Other connections without a stored ID take the new one without a
  check. A connection with one refuses a sign-in that reports none.
- One cost: when a Google account is replaced by a colleague's, the org adds
  a new connection, and apps narrowed to the old one must be granted the new
  one. **(call)** That is a different account with different files, so it
  should not happen silently.

An app that started the reconnect gets `error=wrong_account` on return.

## Consent page

- "Includes Slack accounts connected later" is shown under a provider exactly
  when the grant would cover every connection of it. That includes a single
  connection, which has no checkbox today.
- Connections that need signing in again are listed too, marked as such, and
  can be unticked. Today they are hidden, though the grant may cover them. A
  provider still needs one active connection to be granted.
- `proxy` reads "make any request as the org's account, including changes",
  instead of "make requests as the org's account".

## Data

- `credential_connections` gains `account_id`, filled in for Slack.
- `credential_events.consumer` holds a client ID of any length.
- A new table holds each org's app cut-offs. A client ID can be long, so its
  key uses the ID's hash, as app-access records do.

## Rollout

Each step ships on its own.

1. **Accounts and app choice.** `account_id`, the reconnect check, the choice
   on the connection page, the consent changes.
2. **Listing and cutting off.** The `client_id` and `auth_time` claims, the
   org session's permissions, `listConnections` for apps, `removeApp`.
3. **Proxy.**

## Tests that matter most

- An app's session can't list or use: another org's connection, a member's
  connection, one its grant leaves out, one of a `Private` provider, or any
  connection once its member has left the org or lost the role.
- After `removeApp`, a session approved earlier gets nothing, even once its
  token is refreshed; one approved later works; other apps are unaffected.
- Every refused case above gets the same `ConnectionNotFound` as an ID that never
  existed.
- A vendor's 401, 429, 500 and redirect each come back as 200 with the right
  `Habitat-Proxy-Status`, and an app's token is not refreshed.
- A client ID starting with `pear:` can't reach a private address.
- Slack through the whole server, with a fake Slack: two workspaces, one on
  Habitat's app and one on the org's, each answering with its own token.
- Reconnecting to another workspace changes nothing stored, for a connection
  made before this change too.
- No span or event holds a vendor URL's query.

## Left to the builder

- File layout, and the exact name of the Habitat client value.
- How the connection page lays out the choice.
- How outbound spans leave out the query.
