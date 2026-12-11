# Bridge connector assessments: Slack, Notion, GitHub, Google Drive

Date: 2026-12-11. Companion to
`2026-12-07-external-bridges-design.md`. Nothing here is built.

Each source was checked against its current API documentation and against
Onyx's connector for it (`external/onyx/backend/onyx/connectors/<source>`,
MIT) and Onyx's permission code
(`external/onyx/backend/ee/onyx/external_permissions/<source>`, enterprise
licence, read for ideas only). The question for each: how would it implement
our connector passes, and what can it not do?

Claims marked *(unverified)* could not be confirmed from current docs and
need a test against a real account before the connector's plan is written.

## Summary

| | Slack | GitHub | Google Drive | Notion |
| --- | --- | --- | --- | --- |
| Scope (one space) | conversation | repository | nearest container whose sharing differs from its parent | granted root page |
| Permissions readable | yes | yes | yes, at a cost | **no** |
| Identity to email | yes | **only with SAML or a verified domain** | yes | members yes; guests and groups no |
| Full crawl | yes | yes | yes, per user and per shared drive | yes, slow |
| Incremental crawl | new messages only | yes | content yes; My Drive sharing *(unverified)* | partial |
| Deletes by polling | full re-walk | full re-list | change feed | 404 only |
| Push | full content, best effort | full objects, no retry | hint only, weekly renewal | hint only, manual setup |
| Org install | one admin install | one App install | super-admin delegation | workspace owner, pages granted by hand |
| Fit for mirroring | good | good once identity is solved | good but the most work | content only; audience must be declared by an admin |

Suggested order: **Slack**, **GitHub**, **Google Drive**, **Notion**. Slack
and GitHub have a natural scope and readable permissions. Drive is exact but
large. Notion cannot mirror permissions at all and needs a different mode.

## What this changes in the design

These findings are folded into the design doc under "Findings from the
connector assessments".

1. **Some sources cannot report permissions.** Notion exposes no page ACL.
   The design needs a third access mode beside `mirror` and `org`:
   **`declared`**, where an admin states the audience of each root the
   connection was granted.
2. **Email is not enough for identity.** GitHub has no verified email
   without SAML or a verified domain. Linking by **external account id,
   proven by the member signing in to the source**, must ship with the
   first connector that needs it, not in the last phase.
3. **Polling cannot see everything.** Slack polling never sees edits,
   deletes or late thread replies. For Slack, push is required for
   correctness of content, so push must be built before or with Slack.
4. **Deletion looks like loss of access.** Drive (`removed`), Notion (404)
   and GitHub (404) do not distinguish them. The obligation "revoke at once,
   delete when a full listing confirms" already covers this. One addition:
   **a scope that could not be read during a prune must be skipped, never
   treated as empty.**
5. **Coverage is partial and must be shown.** A Slack bot sees only
   channels it is in; a Notion connection sees only granted pages; a GitHub
   App may be installed on selected repositories. The admin UI must show
   what a connection can and cannot reach.
6. **Install is not always one OAuth click.** Slack needs the customer's
   own app; Google needs a super admin to enter a client id and scopes;
   Notion needs a token pasted back for webhooks. The install flow must
   support guided manual steps, and `Subscriber` cannot always automate
   push setup.
7. **"Everyone" is narrower than it looks.** Slack guests, GitHub outside
   collaborators and Notion guests are not part of "everyone". Where the
   true audience cannot be listed (GitHub internal repositories span the
   enterprise), the connector uses the largest audience it can prove, which
   is narrower and therefore safe.

---

## Slack

**Install.** A Slack app with a bot token, installed once by a workspace
admin. It must be **the customer's own internal app** (created from a
manifest we provide): since 2025-05-29, a distributed app that is not in the
Slack Marketplace is limited to 1 request per minute and 15 messages per
page on `conversations.history` and `conversations.replies`, which makes a
crawl impossible. Internal apps keep Tier 3 (about 50 requests per minute,
999 messages per page). Scopes: `channels:read`, `groups:read`,
`channels:history`, `groups:history`, `channels:join`, `users:read`,
`users:read.email`, `team:read`, optionally `files:read`. On Enterprise
Grid an org admin installs org-wide and picks workspaces.

**What it can reach.** Only conversations the bot is in. It can join public
channels itself (`channels:join`, visible to users). Private channels need
an invite. DMs and group DMs are out of reach in practice; reading all of
them needs the Discovery API, which is for approved compliance partners.

**Scopes and policies.**

| Conversation | Policy | Audience |
| --- | --- | --- |
| Public channel | `org.atgrp.policy` granting the connection role | Members with a full account: not `deleted`, not `is_bot`, not `is_restricted`. |
| Public channel a guest was added to | same, plus nothing | Guests are not mirrored for public channels in v1; a guest sees them only if listed below. |
| Private channel | `memberspace` | `conversations.members`, intersected with live users. |
| Slack Connect channel | `memberspace` or the connection role as above | Our workspace's members only; external members never resolve. |
| Grid channel shared to some workspaces | `memberspace` | Members of `shared_team_ids`. |
| Archived channel | unchanged | Membership as it stood. |

Decide privacy from `is_private`, never from the id prefix; ids can change
when a channel is shared.

Onyx marks a non-Grid public channel as public to all Onyx users. We are
stricter: guests and people with no Slack account get nothing.

**Records.** One `bridge.message` per message, with `thread` set to the
root `ts`. Record key from the channel id and `ts`. Files as
`bridge.document` when `files:read` is granted.

**Passes.**

| Pass | How |
| --- | --- |
| Full crawl | `conversations.list`, then `conversations.history` and `conversations.replies` per channel. Checkpoint is a `ts` per channel; never store Slack's cursors. |
| Incremental | `history` with `oldest` = last `ts`. Finds new root messages only. |
| Edits, deletes, late replies | **Not visible to polling.** From events, or by re-walking a recent window (the last 7 days per channel) each day. |
| Prune | Re-walk `history` at full page size and compare `ts` sets; compare `conversations.list` for deleted channels. Weekly. A channel that errors is skipped. |
| Access sync | `conversations.list` + `conversations.members` per private channel (Tier 4) + `users.list`. Re-check `is_private` every run; conversion between public and private has no reliable event. |
| Identity | `users.list` with `users:read.email` gives the email and `is_email_confirmed`. Slack user ids are kept as `account` principals too. |

**Push.** Events API over HTTPS. Verify `X-Slack-Signature` (HMAC-SHA256
over `v0:{timestamp}:{body}`, 5-minute window), answer `url_verification`,
dedupe on `event_id`, respond within 3 seconds. `message_changed` carries
the full new message; `message_deleted` carries only the `ts`.
`member_joined_channel` and `member_left_channel` fire for channels the bot
is in. Delivery is best effort with three retries; Slack disables a
subscription that fails 95% of the time for an hour. No expiry, so no
`Subscriber`.

**Gaps and risks.** DMs unreachable. Private channels need an invite each.
No verified statement that guests cannot browse public channels
*(unverified; we assume they cannot)*. Whether an admin's email-display
setting hides emails from `users.list` *(unverified)*. Free-plan
workspaces expose only 90 days of history.

---

## GitHub

Mirrors issues, pull requests, discussions and repository markdown. Not
source code.

**Install.** A GitHub App installed on the organization by an owner.
Installation tokens last one hour and are minted from a JWT; there is no
refresh token. Read permissions: repository Metadata, Issues, Pull
requests, Discussions, Contents; organization Members. An install can be
"all repositories" or selected ones; a selected install silently narrows
coverage.

**Scopes and policies.** One space per repository, keyed by the numeric
repository id so a rename or transfer is not a delete.

| Repository | Policy | Audience |
| --- | --- | --- |
| Private | `memberspace` | `GET /repos/{o}/{r}/collaborators?affiliation=all`. This already includes access through teams, the org's base permission and owners, so teams need not be expanded. |
| Internal | `org.atgrp.policy` granting the connection role | Organization members. The true audience is the whole enterprise, which an org install cannot list; org members is narrower and safe. |
| Public | `org.atgrp.policy` granting the connection role; `publicRead` only if `mirrorPublic` is on | Organization members by default. |

This is the mapping Onyx uses too: collaborators for private, org members
for internal, public for public.

**Records.** Issues and pull requests as `bridge.document` (title, body,
state in a connector-specific collection if needed); comments and reviews
as `bridge.message` with `thread` = the issue; discussions likewise;
markdown files as `bridge.document`, skipping files over 1 MB.

**Passes.**

| Pass | How |
| --- | --- |
| Full crawl | REST `issues?state=all` (includes pull requests), `issues/comments`, `pulls` for review data; GraphQL for discussions; git tree for markdown. |
| Incremental | Issues and comments take `since` with `sort=updated`. Pull requests and discussions have no `since`: sort by updated, descending, and stop at the cursor. Rewind the cursor three hours each run; Onyx found recently updated items are otherwise dropped. |
| Prune | No id-only listing. Re-list at 100 per page and compare ids. A single `GET` on an issue returns 301 if transferred, 410 if deleted. Repositories from `/installation/repositories`. Weekly. |
| Access sync | One collaborators call per private repository plus the org member list. With 1,000 repositories that is a real share of the hourly budget (5,000 to 12,500 requests), so run it hourly and let events trigger single-repository syncs. |
| Identity | See below. |

**Identity is the hard part.** REST returns only a user's public profile
email, which is usually empty and not proof of anything. Onyx uses it and
warns when it is missing. Options, best first:

1. **SAML external identities** (GraphQL
   `samlIdentityProvider.externalIdentities`): readable by an App with
   organization Members read. Enterprise Cloud with SAML only. The `nameId`
   is usually, not always, an email.
2. **Verified-domain emails** (GraphQL `organizationVerifiedDomainEmails`):
   needs a verified domain. Whether an installation token can read it is
   *(unverified)*.
3. **Account linking.** The member signs in to GitHub through Habitat; we
   record an `account` link (`github`, numeric user id) with method
   `oauth`. Works on every plan. This is the only option for Free and Team
   organizations.

The connector resolves a collaborator by `account` link first, then by
email from 1 or 2. Everyone else is watched and gets nothing until they
link.

**Push.** One webhook URL per App; installing the App is the subscription.
Verify `X-Hub-Signature-256`, dedupe on `X-GitHub-Delivery`, respond within
10 seconds. Payloads carry the full object. Events: `issues`,
`issue_comment`, `pull_request`, `pull_request_review`,
`pull_request_review_comment`, `discussion`, `discussion_comment`,
`repository`, `member`, `membership`, `team`, `organization`,
`installation`, `installation_repositories`. Issue and discussion deletes
and transfers do arrive as events.

GitHub does **not** retry failed deliveries; the connector polls
`/app/hook/deliveries?status=failure` and asks for redelivery. Apps are
never sent `repository.deleted`, and a change to the org's base permission
emits nothing, so the periodic access sync and prune stay mandatory.

**Gaps and risks.** Whether the collaborators endpoint works with an
installation token holding only Metadata read *(unverified; the page also
says the caller needs push access)*. Internal repositories are mirrored
narrower than the truth. Wikis have no API.

---

## Google Drive

**Install.** A Google Cloud service account with **domain-wide
delegation**. A Workspace super admin enters the client id and scope list
in the Admin console; it can take up to 24 hours to apply. Scopes:
`drive.readonly`, `admin.directory.user.readonly`,
`admin.directory.group.readonly`,
`admin.directory.group.member.readonly`, optionally
`drive.activity.readonly`. There is no admin call that lists every file in
the domain: the connector **impersonates each user** for My Drive, and
reads shared drives with `useDomainAdminAccess` plus an impersonated
organizer.

**Scopes and policies.** A scope is the nearest container whose sharing
differs from its parent.

| Drive | Policy | How it is found |
| --- | --- | --- |
| Shared drive | `relationspace`, direct user relations | Permissions on the drive id. |
| Folder or file with its own extra sharing | `relationspace`: a space relation to the parent scope, plus user relations for the extras | Shared drives: `hasAugmentedPermissions`, or a `permissionDetails` entry with `inherited=false`. My Drive: a non-inherited permission, or a `permissionIds` set that differs from the parent's. |
| **Limited-access folder** (`inheritedPermissionsDisabled`) | `relationspace` with direct user relations only, **no relation to the parent** | The 2025 change: such a folder does not inherit, so a child can be narrower than its parent. |
| My Drive file shared with named people | `memberspace` | Inline `permissions`. |
| Unshared My Drive file | `memberspace`, the owner only | |
| `type=domain` | `org.atgrp.policy` granting the connection role | Everyone in the domain. A target audience (`…audience.googledomains.com`) is not the whole domain and is treated as unknown: nobody. |
| `type=anyone`, or link-only (`allowFileDiscovery=false`) | no effect | Link sharing is not an audience. |
| Externally owned file with unreadable permissions | nobody | Onyx grants the user in whose drive it was found; we do not. |

Entries with `view=metadata` are not readers. Groups are expanded with the
Directory API (`includeDerivedMembership` for nested groups); a group
member of type `CUSTOMER` means the whole domain; external members never
resolve.

**Records.** One `bridge.document` per file. Google Docs, Sheets and
Slides through `files.export`, which is capped at 10 MB; larger ones get
truncated text and a link. Other files by download, up to our 5 MiB blob
limit, with extracted text. Shortcuts are skipped: they grant nothing on
their target.

**Passes.**

| Pass | How |
| --- | --- |
| Full crawl | `files.list` per shared drive (`corpora=drive`) and per impersonated user (`corpora=user`, `'me' in owners`). Checkpoint is (principal, page token). Never `corpora=allDrives`: it can return incomplete results. |
| Incremental | `changes.list` from a saved start page token, per shared drive and per user. Token lifetime is undocumented, so `ErrCursorExpired` leads to a full crawl. |
| Prune | Metadata-only `files.list` (`id, parents, driveId, trashed, permissionIds`). In the change feed `removed=true` means deleted **or** access lost. A move re-evaluates permissions for the whole subtree, so the subtree is re-scoped. |
| Access sync | Shared drive items carry no inline permissions: one `permissions.list` per item whose sharing differs, found with `hasAugmentedPermissions`. My Drive items carry them inline. Keep each item's `permissionIds` as a fingerprint and re-read only when it changes. |
| Identity | Directory API `users.list` and `members.list`. Emails are authoritative. Suspended users cannot be impersonated; their files are reachable only through shared drives. |

**Push.** Two mechanisms, both hints with no content:

- `changes.watch`: one channel per impersonated user and per shared drive,
  at most 7 days, no automatic renewal. The body is empty; the connector
  then reads the change feed. Verified only by a token we choose.
- **Workspace Events API** (Drive support since 2026-05): subscriptions on
  a shared drive or a folder, delivered to Pub/Sub, including
  `permission.v3.created/edited/deleted`. No per-user target.

Both need `Subscriber` and a renewal job.

**Gaps and risks.** Whether sharing a My Drive file produces a change-feed
entry or changes `modifiedTime` is *(unverified)*; if it does not, the
10-minute full access sync is the only way My Drive sharing changes are
seen, and at one impersonated listing per user that sync is expensive for a
large domain. Drive scopes are "restricted"; whether an internal delegated
app is exempt from Google's security assessment is *(unverified)*. Quota
rules change on 2027-04-01. This is the connector most likely to approach
the 100,000-space target.

---

## Notion

**The finding: Notion's API does not expose who can access a page.** There
is no endpoint for page sharing, teamspace membership or guests. Onyx's
connector says the same in one line: "Notion has no permission sync". A
page restricted to three people inside a granted section looks identical
to its siblings.

What does exist:

- `GET /v1/users` lists workspace members (with email, if the connection
  has the capability) and bots. Not guests, not groups.
- `public_url` is set when a page is published to the web.
- A webhook `page.permissions_updated` (2026-11) fires when sharing
  changes, **without saying what changed**.
- Enterprise only: an Admin API with workspace users (including their
  membership type) and permission groups. Nothing about pages or
  teamspaces.
- Undocumented teamspace endpoints appear in a file Notion labels "not part
  of the public API… do not rely on these". We do not use them.

**Install.** An internal connection created by a workspace owner. It sees
nothing until someone grants it pages, in the developer portal or page by
page; granting a page grants its children. One connection per workspace.

**How it can still be bridged: declared audiences.** Since permissions
cannot be read, an admin states them. The connection runs in the new
`declared` access mode:

- Each **granted root page** is one scope and one space.
- For each root, the admin picks the audience when setting up the
  connection: everyone with a Notion account (the connection role, from
  `users.list`), an existing group role, a named list of members, or
  nobody.
- Everything under the root goes in that space.
- The admin is told plainly: grant only roots whose whole subtree has one
  audience. Anything restricted further inside Notion will be visible to
  the declared audience.
- A new root that appears with no declared audience is readable by nobody
  until the admin declares one.
- On `page.permissions_updated` for any page in a root, the connector
  raises an admin notice ("sharing changed inside *Engineering wiki*;
  check that its audience is still right"). It cannot do more.

On Enterprise, "a Notion permission group" can be offered as an audience,
kept current from the Admin API.

**Records.** One `bridge.document` per page, body from the page markdown
endpoint (truncates near 20,000 blocks) or block traversal. Database rows
are pages. File URLs expire after an hour, so files are copied at crawl
time.

**Passes.**

| Pass | How |
| --- | --- |
| Full crawl | Traverse from each granted root: block children and data source queries. Search is documented as incomplete and lagging, so it is only a hint. Slow: about 3 requests per second. |
| Incremental | Webhook events, plus a sweep of data source queries filtered on `last_edited_time` with overlap. No true incremental pass for free-form page trees, so a full crawl of each root runs daily. |
| Prune | `in_trash`, and 404 on fetch. Un-sharing a page from the connection, moving it out of a granted root and deleting it all look the same: 404, no event. |
| Access sync | Reads no ACLs. Refreshes `users.list` (and Admin API groups) so declared audiences stay current, and confirms each root is still reachable. It always completes, so the staleness clock is honest only about that. |
| Identity | `person.email` with `email_verified`. |

**Push.** Webhooks are created by hand in the developer portal: Notion
posts a verification token that a person pastes back, and that token is
then the HMAC key for `X-Notion-Signature`. Payloads carry ids only.
Delivery within about five minutes, possibly out of order, with retries
for a day; dedupe on the event id. No `Subscriber` is possible.

**Gaps and risks.** This is not permission mirroring and must not be
presented to admins as such. Whether a connection can be granted a whole
teamspace in one step is *(unverified)*.

---

## How Diderot does it

`external/diderot` is Bluesky's knowledge server: Go, one Postgres event
log, sources for Slack, Notion, Linear, Zendesk, Discord and Markdown. It
solves a nearer problem than Onyx does (same language, same sources) with a
different permission model. Read: `docs/adding-a-source.md`,
`docs/design.md`, `internal/source`, `internal/connector/{notion,slack,linear}`,
`internal/scopesync`, `internal/authorization`, `internal/identity`.

**Its shape.**

- **One small interface.** A source implements `Name`, `Fields`,
  `Validate`, `Test`, `Info`, `Run` and `Expand` (`internal/source/source.go`).
  Optional abilities are separate interfaces found by type assertion.
  Registration is one line, and the registry panics at startup on a
  duplicate or incomplete entry.
- **`Run` is long-lived.** The framework starts it on the leader and cancels
  and restarts it when settings change. The source owns its own loops. There
  is no job queue; a small supervisor runs intervals with backoff.
- **Test before enable.** A source cannot be turned on until its read-only
  `Test` passes. `Test` returns a list of checks, each with detail and a
  remedy the admin can act on.
- **An idempotent sink.** Sources write every item on every pass with a
  stable external id. The sink compares a content hash and returns
  "no change" at no cost. This is what lets Notion simply re-walk everything
  daily.
- **Deletes need a complete read.** Absence counts as deletion only after a
  pass that fully succeeded, and **an empty listing is treated as an
  outage**, not as "everything was deleted".
- **One scope string per item**, for example `slack-channel:C123`,
  `internal`, `owner:ana@acme.com`, and a deny value `unstamped` that is
  never granted. A reader's scope set is computed when they ask.

**Its Notion connector confirms our finding.** It reads no permissions.
An admin lists root pages; everything under them is stamped `internal`,
visible to everyone. Search fills an audit list only: "Search never
authorizes ingestion". There is no incremental pass and no webhook: every
root is re-walked in full every 24 hours. A page is removed only when no
fully walked root still reaches it; a page that is briefly unreachable
keeps its last good copy.

**Its Slack connector differs from our sketch in three useful ways.**

- **Socket Mode, not an HTTP endpoint.** The bot holds an outbound
  websocket. No public callback URL, no signature check, and events are
  acknowledged only after they are stored, so Slack redelivers anything the
  process lost.
- **A continuous sweep behind the live stream.** Each channel is re-read
  from its last sync minus 30 minutes, and once a day a 7-day deep sweep
  re-reads old threads. Live events handle edits and deletes; the sweep
  repairs what was missed. It never deletes a message just because a sweep
  did not return it.
- **Membership is the opt-in.** A channel is indexed because the bot is in
  it. A reconcile every five minutes disables channels the bot has left,
  and only after a complete listing.

**Where it does not fit us.**

- Access is one string per item, checked when a reader asks. We must
  materialize each audience as a space with a policy, because third-party
  apps sync the data and there is no query of ours to filter.
- It resolves a reader's private Slack channels on demand from Slack, with
  a five-minute cache. We need the member list stored and changes pushed.
- It flattens Notion and Linear to "everyone" and drops Linear's private
  teams instead of mirroring them.
- Identity is the verified email only, with no account linking.
- Ingest runs on a single leader with no fencing token. Ours is fenced per
  write.

**What we take from it** (folded into the design):

1. **A stream as a third way to receive changes**, beside polling and
   webhooks: a long-lived connection the connector holds (Slack Socket
   Mode, a Discord gateway). For Slack this replaces the webhook endpoint,
   which suits the customer-owned internal app we already need.
2. **`Validate` returns checks with remedies**, and a connection cannot be
   enabled until it passes.
3. **An empty listing is an outage.** Added to the "unreadable scope is
   skipped" obligation.
4. **Slack's sweep design**: 30-minute overlap on every incremental read,
   plus a daily 7-day re-read, and no delete on absence outside a complete
   prune.
5. **Notion: search never authorizes ingestion**; roots are declared, and a
   page under nested roots belongs to its nearest root.
6. **Reset cursors when the credential's identity changes** (a different
   bot or integration id means the old cursor describes someone else's
   view).
7. **A shared rate limiter** in the kit: a token bucket that pauses on
   `Retry-After`, with per-method tiers for Slack.

## How Airbyte does it

`external/airbyte` is Airbyte's connector monorepo (about 700 connectors).
We read the protocol and connector-development docs under `docs/platform`,
the Slack, Notion, GitHub and Google Drive sources under
`airbyte-integrations/connectors`, and the Kotlin bulk CDK under
`airbyte-cdk/bulk`. The Python CDK itself lives in another repository. The
repository is under the Elastic License 2.0 and all four connectors say
ELv2 in their `metadata.yaml`, so this is a source of patterns and no code
is copied.

**Its shape.** A source is a program with four commands: `spec` (a JSON
Schema for its settings), `check`, `discover` (the streams it offers) and
`read`. `read` prints a flat sequence of messages: records, state
checkpoints, logs, error traces classed as config, transient or system, and
a control message that hands rotated credentials back to the platform. The
platform owns scheduling and storage; a destination dedupes by primary key.
Most API connectors are not code: a `manifest.yaml` assembles each stream
from a requester, a paginator, a record selector, a partition router, an
incremental cursor and an error handler, with Python only where the YAML
runs out.

**Where it does not fit us.**

- Permissions are close to absent. Only the Drive source has them, as a
  mode that excludes syncing content: one flat record per file with the
  emails allowed, and a second stream of users and groups. Roles are
  dropped, domain shares collapse into "public", nested groups are not
  expanded, identity ids are random on each run, and nothing is
  incremental. There is no domain-wide delegation, so it sees only what is
  shared with the service account. Our Drive sketch already goes further on
  every point.
- No API source handles deletes. Slack edits and deletes are missed, and
  the Drive docs tell the user to run a refresh. Our prune pass and push
  have no counterpart to borrow.
- Output is a flat stream for someone else to store. Our connectors decide
  the audience and write into the space for it, with policy before content.
- It is pull-only batch. Webhooks and streams are not modelled.
- Reads have side effects: the Slack source joins channels while listing
  them. For us joining a channel changes what gets mirrored, so it stays an
  explicit admin setting.
- A declarative manifest pays off across 700 connectors. We have four, and
  the hard part of each is permission logic that does not reduce to YAML.
  We take the pieces as a Go helper library instead.

**What we take from it** (folded into the design):

1. **Three error classes**, attached to every terminal error: *config*
   (someone must fix the connection: suspend and show the remedy),
   *transient* (snooze, no retry consumed), *system* (retry, then record a
   failure). The plan's `CredentialsError` and `SnoozeError` are the first
   two; config also covers a revoked scope or a removed install.
2. **An ordered response classifier** per source: status, body predicate or
   header maps to success, retry, ignore, fail or rate-limited. Slack needs
   the body predicate because its errors arrive as HTTP 200 with
   `ok: false`. "Ignore" must be a named, logged decision per error code:
   Notion's source silently ignores 400 and 404, which for us would hide an
   unreadable scope.
3. **A backoff chain**: `Retry-After`, then a reset-at header with a floor
   and a ceiling, then exponential, applied only when the response really
   is a rate limit.
4. **A request budget with policies keyed by method and path**, corrected
   from the remaining and reset headers. GitHub needs separate pools for
   REST and GraphQL. Slack's source starts unlimited, drops to one request
   a minute on the first 429 and recovers after five clean calls.
5. **Checkpoints per partition**, not one blob per connection: a cursor for
   each scope (channel, repository, drive), saved after each slice of work
   once its writes have landed. With 100,000 scopes these are rows.
   Airbyte falls back to one global cursor above 10,000 partitions; we keep
   rows.
6. **A time-window cursor helper**: start, end, a step that cuts the range
   into slices read oldest first, a lookback that re-reads before the saved
   cursor, and a "stop paging once records are older than the cursor" mode
   for newest-first feeds (GitHub).
7. **A parent's cursor does not cover its children.** Slack thread replies
   on an old message do not move the message. Airbyte's Slack source admits
   it misses them beyond its lookback. This is the same finding as our
   Slack sketch, and why threads come from push with a deep sweep behind.
8. **Closed scopes are taken out of incremental partitions.** Archived
   channels are filtered because they stall the cursor. Ours are skipped by
   incremental crawls and still visited by full crawls and prune.
9. **Retry a truncated or unparseable body** instead of reading it as an
   empty page (GitHub). It is the request-level form of "an empty listing
   is an outage".
10. **Paging state lives in the page token**, so concurrent partitions
    share nothing.
11. **Settings as a JSON Schema with secrets marked**, which drives the
    admin form and validation.
12. **Tests**: replay recorded HTTP against the connector and compare with
    golden output; run twice and expect no change; stop a run at every
    checkpoint and expect the resumed result to equal an uninterrupted one.
    The last becomes a conformance subtest.

Airbyte migrates saved state between connector versions so a sync need not
start over. We keep `MappingVersion`, which forces a full crawl: the
content hash makes a re-walk cheap, and a migration is more code to get
wrong.
