# External connectors design

**Status:** draft for review, 2026-12-15. Replaces the in-process bridge host
in [the bridges design](./2026-12-07-external-bridges-design.md). That
document stays as the record of the first design and of what each source
needs; its host, kit and job sections no longer apply.

Items marked **(call)** are my choices and are open to change. Items marked
**(to verify)** are claims about pear I have not checked in code.

## Decision

A connector is an ordinary application. It runs outside pear, holds its own
credentials for the source, and writes into Habitat through the same spaces
APIs any app uses, authorized over OAuth as the group account.

Pear gains no connector host. It gains a small number of platform features
that any background app would need.

## Why

1. **Anyone can build one.** The connector contract becomes the public API.
   A third party needs no access to pear's code, no Go, and no release of
   pear to ship a connector for a new source.
2. **The hard parts of the first design were host parts.** The test
   implementation produced 326 findings. Most were about the job lock,
   fencing, resumable passes, the kit's guard rails and keeping several
   copies of "who can read" in step. None of that exists when the connector
   is outside.
3. **Pear enforces one set of rules.** Today's bridge code adds a second
   class of space with its own write rules. An external connector's spaces
   are ordinary spaces, and pear checks them the way it checks every app.
4. **Source secrets and webhooks stay out of pear.** A connector that is
   compromised exposes one source for the groups that installed it, not the
   host.

## What a connector is

- An OAuth client with published client metadata, as any atproto app has.
- A service someone runs: us for first-party connectors, anyone for theirs.
- It keeps its own state: source credentials, cursors, the map from source
  items to records, webhook endpoints, rate budgets, settings.
- It owns one or more space types under its own NSID, such as
  `com.example.slack.channel`. First-party connectors use
  `network.habitat.connector.<source>.*` **(call)**.

An admin installs it by approving the OAuth request. From then on the
connector acts as the group account within the scopes approved.

## What a connector does with today's APIs

| Need | API |
| --- | --- |
| Create a space for a source container | `com.atproto.space.createSpace` |
| Write, update, delete records in bulk | `com.atproto.space.applyWrites` |
| Set who reads a space by list | `com.atproto.memberspace.putMembers`, `removeMembers` |
| Set who reads a space by relation | `network.habitat.relationship.setUserRelation`, `setSpaceRelation`, `deleteRelation` |
| Change a policy | `com.atproto.space.updateSpace` |
| Remove a space | `com.atproto.space.deleteSpace` |
| List what it has written | `com.atproto.space.listSpaces`, `listRecords` |
| Follow changes in Habitat | `network.habitat.space.subscribe` |

The policy kinds are the real ones. Nothing is restricted for connectors:

- **Group policy** for a container every member (or a role) may read.
- **Memberspace** for a container with its own reader list, such as a
  private Slack channel.
- **Relationspace** for nested sharing, such as Drive: a folder is a space,
  a file's space relates to its folder's space, and readers follow.

**Source groups are spaces, not roles (call).** A GitHub team or a Google
group becomes a memberspace of the connector's type that holds the team's
members. A repository's space grants read to the team by a space relation.
The connector never writes group roles or memberships, so its session never
needs admin-level permissions.

## What pear must add

### P1. Open space types to group sessions

Remove the rule that only host code writes bridge space types
(`hostWrittenSpaceType`, `IsBridgeSpaceType`, `checkNoNewBridgeGrants`).
A connector's space types are consented to by NSID like any other app's.
The identity space stays host-reserved.

### P2. Group-owned memberspace and relationspace through the API

`CreateSpaceAs` accepts only the group policy today. It must accept
memberspace and relationspace policies for a group-owned space, and
`putMembers` and the relationship endpoints must accept a group account
session for those spaces **(to verify: `putMembers` says "auth as the space
authority"; the relationship endpoints say "manager role on the space")**.

This depends on the access-tables work
([access index design](./2026-12-09-access-index-syncer-design.md)), which
makes relations transactional and space-to-space relations first-class.

### P3. Installations

The groups spec limits a session on every request to the current roles of
the user who authorized it. A connector's session would stop working when
that admin leaves, and it could not grant read on a private channel the
admin is not in.

An **installation** is a grant from the group to a client, recorded by the
host: client id, approved scopes, who approved it and when.

- An admin approves it through the normal two-sided OAuth flow. The approver
  must hold `manage=create` and `manage=delete` for the space types
  requested at that moment.
- Afterwards the session is checked against the installation, not against
  the approver's live roles. It survives the approver leaving.
- Scopes are limited to **(call)**: every action on spaces of the client's
  own declared space types; read of the `members` space; read of the
  identity space (P4).
  An installation cannot hold role, membership, policy-of-other-spaces or
  moderation permissions. Apps that need those use per-user sessions as now.
- Inside its own space types the installation may grant any member read or
  write. The "you may only grant what you hold" rule does not apply there,
  because the installation is the only writer of those spaces.
- Any member who could approve the installation can pause or remove it.
- The client must be confidential (`private_key_jwt`) **(call)**.

This is a Habitat extension to the groups spec. It should be proposed
upstream; until then other hosts will not have it.

### P4. Identity links are readable records

A connector learns source accounts as emails or source account ids. It needs
member DIDs.

The group's identity links are already records
(`network.habitat.identity.link`) in the group's identity space, written
only by the host. An installation may be granted **read** on that space. The
connector crawls the links to build its mapping and follows the space with
`network.habitat.space.subscribe`, so a new or removed link reaches it as an
event and it can re-check accounts it had left out.

- No new endpoint. Pear's part is to allow read of the identity space as an
  installation scope and to show it on the consent page as "see members'
  linked emails and accounts".
- The space stays host-written. A connector cannot add or change links.
- The connector sees every link in the group, not only those for accounts it
  already holds. That is the cost of having no lookup endpoint, and the
  admin accepts it at install.
- Links for source accounts without an email (a GitHub login with a private
  email) work the same way once the host records them. How the host comes to
  record such a link is unchanged from the bridges design and is not part of
  this document **(call)**.

### P5. Pause and removal that do not depend on the app

- **Pause:** the admin pauses an installation. Its session stops working and
  every space of its types is closed to members until resumed. This is the
  closed flag from the phase 0 plan, set by installation.
- **Remove:** the session is revoked. The admin chooses whether to keep the
  spaces (now static) or delete every space of the installation's types.
  Deleting 100,000 spaces must run as a background job.

### P6. Departed members drop out of lists

When a member leaves or is ejected, the host removes them from every
memberspace list and user relation in the group, in the same transaction as
the membership delete **(to verify whether the access design already does
this)**. The connector does not have to be running for a departure to take
effect.

### P7. General platform work

Needed for any app that writes at this volume:

- `listSpaces` filtered by type and paged, served from the access tables.
- Limits and quotas per installation: write rate, spaces, records, bytes.
- The fixes for 100,000 spaces in one group found in the test
  implementation.
- Short-lived credentials (ten minutes **(call)**) for space types marked
  sensitive, so a removed reader loses access quickly.

## What pear no longer needs

The job runner for connectors, lanes and leases, fencing, the kit,
checkpoints, the item map and sweep, the limiter, credential storage and
refresh, the settings schema, the event inbox, the watchdog, coverage
tables, the discovery tables, kind-change machinery, the account-link flow
and the conformance suite as a host gate. The test-implementation code in
`internal/bridge` is not merged.

## What becomes the connector's own discipline

Pear cannot enforce these. They go in a connector guide, and the SDK does
them by default.

1. **Create empty, then grant.** Create a space with a policy that grants
   nobody, then set readers. This replaces created-closed and needs no
   platform support.
2. **Readers before content on change.** When a source container becomes
   more private, shrink the reader list before writing new content.
3. **Keep the last known readers when a sync fails.** Do not open a space
   and do not empty it on a partial result.
4. **Never treat a partial listing as complete.** Delete records and remove
   readers only after a listing that finished.
5. **Unlinked accounts get nothing.** A source user with no member DID is
   left out; the connector re-checks when identities change.

Readers can still be stale between a change at the source and the next event
or sync. That was true in-process as well.

## SDK and first-party connectors

- **SDK (Go, in this repo, importable by others) (call):** a client for the
  APIs above with batching and retries, the item map, checkpoints, paging
  helpers, the rate limiter, and the five rules above as defaults. The
  `internal/bridge/source` helpers from the test implementation port here.
- **Test kit:** starts a pear test server, installs a connector, and checks
  the five rules against it. It replaces the conformance suite. Third
  parties can run it.
- **First-party connectors:** one binary per source under `cmd/`, each with
  its own database, deployed beside pear. Slack, GitHub, Drive and Notion
  keep the source-specific decisions already made in the assessments and
  the phase 4–7 plans.

## Trust

| A faulty or hostile connector can | It cannot |
| --- | --- |
| Show source data to the wrong members of the group | Read or write any space outside its own types |
| Fill its quota with junk | Change roles, memberships or other spaces' policies |
| Read every identity link in the group, if granted | Add or change identity links |
| Stop syncing | Keep access after the admin removes it |

The first row is inherent: the group trusts the connector to copy the
source's permissions correctly. Pause and removal (P5) are the remedy.

## Costs

- Someone operates each connector service.
- Backfills go over HTTP. A first crawl of a large workspace is slower than
  in-process. `applyWrites` batch size and rate limits set the ceiling.
- Changes in Habitat reach the connector by subscription, not in the same
  transaction. P6 covers the case that matters.
- Installations extend the groups spec.

## Open questions

1. Is the installation scope set in P3 right, or should a connector be
   allowed to create roles when an admin explicitly approves it?
2. Should a connector be able to propose an account link (for sources
   without emails) for the host to verify, or does the host's own link flow
   stay the only way?
3. Do first-party connectors live in this repository or their own?
4. Should record lexicons for common shapes (message, document, issue) be
   shared across connectors so search and rendering work without
   per-connector code?

## Phasing

1. **Platform A:** access tables land (already planned), then P1, P2, P6.
2. **Platform B:** P3 installations, P4 read of identity links, P5 pause
   and removal.
3. **SDK, test kit and a reference connector** against a fake source.
4. **Slack**, then **GitHub**, then **Drive** (first user of relations),
   then **Notion**.
5. **P7** items as the connectors' volume requires them.

Phases 1–3 replace phases 0–3 of the earlier plans. The plan files for the
in-process design are kept as reference and are superseded.
