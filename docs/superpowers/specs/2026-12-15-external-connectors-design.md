# External connectors design

**Status:** draft for review, 2026-12-16.

**Goal:** the best system for pulling permissioned data from external
sources (Slack, GitHub, Drive, Notion) into group spaces, with the source's
permissions mirrored.

**History:** an earlier design ran connectors inside pear behind a host and
kit. A test implementation of it (branch
`claude/external-data-connectors-atproto-raxmq6`, PR #1838, not for merge)
produced 326 findings, most of them about the host. That branch also holds
the per-source assessments, which still apply.

Items marked **(call)** are my choices and are open to change. Items marked
**(to verify)** are claims about pear I have not checked in code.

## Decision

A connector is an ordinary application. It runs outside pear, holds its own
credentials for the source, and writes into Habitat through the same spaces
APIs any app uses, authorized over OAuth as the group account.

Pear gains no connector host. It gains a few platform features.

## Why

1. **Anyone can build one.** The connector contract is the public API. A
   third party needs no access to pear's code and no release of pear to
   ship a connector for a new source.
2. **The hard parts of the first design were host parts:** the job lock,
   fencing, resumable passes, the kit's guard rails, and several copies of
   "who can read". None exist when the connector is outside.
3. **Pear enforces one set of rules.** A connector's spaces are ordinary
   spaces, checked the way every app's are.
4. **Source secrets and webhooks stay out of pear.**

## What a connector is

- An OAuth client with published client metadata, as any atproto app has.
- A service someone runs: us for first-party connectors, anyone for theirs.
- It keeps its own state: source credentials, cursors, the map from source
  items to records, webhook endpoints, rate budgets, settings.
- It owns one or more space types under its own NSID, such as
  `com.example.slack.channel`. First-party connectors use
  `network.habitat.connector.<source>.*` **(call)**.

An admin installs it by approving the OAuth request. The connector then
acts as the group account within the scopes approved.

## What a connector does with the APIs

| Need | API |
| --- | --- |
| Create a space for a source container | `com.atproto.space.createSpace` |
| Write, update, delete records in bulk | `com.atproto.space.applyWrites` |
| Set who reads a space by list | `com.atproto.memberspace.putMembers`, `removeMembers` |
| Set who reads a space by relation | `network.habitat.relationship.setUserRelation`, `setSpaceRelation`, `deleteRelation` |
| Change a policy | `com.atproto.space.updateSpace` |
| Remove a space | `com.atproto.space.deleteSpace` |
| List what it has written | `com.atproto.space.listSpaces`, `listRecords` |
| Map source accounts to members | read `network.habitat.identity.link` records |
| Follow changes in Habitat | `network.habitat.space.subscribe` |

The policy kinds are the real ones, with no connector-specific limits:

- **Group policy** for a container every member (or a role) may read.
- **Memberspace** for a container with its own reader list, such as a
  private Slack channel.
- **Relationspace** for nested sharing, such as Drive: a folder is a space,
  a file's space relates to its folder's space, and readers follow.

**Source groups are spaces, not roles (decided).** A GitHub team or a Google
group becomes a memberspace of the connector's type holding the team's
members. A repository's space grants read to the team by a space relation.
The connector never writes group roles or memberships.

## What pear must add

### P1. Group-owned memberspace and relationspace through the API

**Memberspace works on main (verified end to end 2026-12-16).** What remains
is relationspace, and a decision on whether non-members may be readers.

`CreateSpaceAs` accepts only the group policy today. It must accept
memberspace and relationspace policies for a group-owned space, and
`putMembers` and the relationship endpoints must accept a group account
session for those spaces **(to verify: `putMembers` says "auth as the space
authority"; the relationship endpoints say "manager role on the space")**.

The session must be able to add readers to a space its authorizing admin
cannot read as themselves. The groups spec's rule that a user may grant only
access they hold is written for role grants in a group policy; it must not
block member lists and relations on the connector's own spaces **(to
verify)**.

This builds on the access-tables work
([access index design](./2026-12-09-access-index-syncer-design.md)), which
makes relations transactional and space-to-space relations first-class.

### P2. Identity links are readable records

A connector learns source accounts as emails or account ids and needs
member DIDs. The group's identity links are records
(`network.habitat.identity.link`) in a host-written identity space. A group
account session may be granted **read** on it. The connector crawls the
links and follows the space by subscription, so a new link reaches it as an
event and it can re-check accounts it had left out.

- Pear's part: the identity space and its link records (not on main yet),
  read as a consentable scope, shown as "see members' linked emails and
  accounts".
- A connector cannot add or change links.
- The connector sees every link in the group. The admin accepts that at
  install.

### P3. Pause and removal that do not depend on the app

- **Pause:** an admin pauses a connector. Its session stops working and
  every space of its types is closed to members until resumed.
- **Remove:** the session is revoked. The admin chooses whether to keep the
  spaces (now static) or delete every space of the connector's types as a
  background job.

### P4. Volume and write ergonomics

- A put (create-or-update) write in `applyWrites`, and a declared batch
  limit; connectors write "what they find" and today pay N+2 calls for a
  mixed batch.

As connectors need it: `listSpaces` filtered by type and paged; write-rate
and size quotas per session; whatever breaks at 100,000 spaces in one
group; short-lived read credentials for space types marked sensitive.

## Decided limits for now

- **The session is an ordinary shared application session.** It is tied to
  the admin who approved it. If that admin leaves or loses the role, the
  connector stops until another admin re-approves. The spaces and their
  readers stay as they were. No installation concept is added.
- **Departed members may remain in member lists and relations.** Once
  sign-in goes through SSO they cannot sign in, so the dangling entries
  grant nothing in practice. Pear does not clean them up, and neither must
  the connector.

## What is the connector's own discipline

Pear cannot enforce these. They go in a connector guide and are the SDK's
defaults.

1. **Create empty, then grant.** Only content work creates spaces, with a
   policy that grants nobody. Only access work sets readers, and access work
   for a space that does not exist yet does nothing (the content work that
   creates it enqueues the access sync).
2. **Keep the last known readers when a sync fails.**
3. **Never treat a partial listing as complete.** Delete records and remove
   readers only after a listing that finished.
4. **Unlinked accounts get nothing.** A source user with no member DID is
   left out of the space's readers, but is kept in the connector's staged
   list so access follows as soon as a mapping arrives (next section).

Readers can be stale between a change at the source and the next event or
sync. That is true of any design.

## Identities, staged readers and record shape (decided)

**Where mappings come from.** When a group is onboarded, Habitat has each
member's DID and email. That covers every source that identifies accounts
by email: the connector reads the source's account directory (source id →
email) and joins it to the group's mappings (email → DID). For a source
with only its own account ids, the mapping for an account arrives later,
whenever it is made. Mappings change rarely.

**Stage readers by source id.** Each time access work computes a space's
readers, it saves the list in the group's connector storage as source
account ids, mapped or not. A container everyone may read is saved as one
"all accounts" marker, not a row per account. Only mapped accounts are
written to pear (rule 4).

**Apply a mapping from the staged list.** When a mapping is added, changed
or removed, the connector finds the spaces that account is staged in and
sets each space's readers from its staged list and the current mappings. It
does not re-read the source. The staged list is taken to be current as of
the last sync or event for that space; if it is out of date, the periodic
permission sync corrects it. This is the one kind of work that writes from
stored state instead of from a fresh read.

**Records match the source's API response.** A record's fields are the
source's fields for that item, as close as the record format allows, with
source account ids left as they are. Records carry no Habitat DIDs, so a
mapping change never rewrites content. There are no shared lexicons across
connectors; each connector's collections mirror its source.

**Each connector publishes its mappings in a space.** The connector defines
an identity space of its own type holding one record per mapped source
account: source account id → member DID. Apps resolve an author or assignee
in a record by reading that space. Content work writes the records; the
space is readable by every member of the group **(call)**.

## Runtime for first-party connectors (decided)

TypeScript on Cloudflare Workers, with Queues for work and one Durable
Object per group per connector for state. Third parties run theirs anywhere.
Platform limits quoted in plans must be checked against Cloudflare's current
documentation **(to verify)**.

### Queues carry the work

- Two queues per connector, **access** and **content**, each with a
  dead-letter queue. A backfill in the content queue never delays a
  permission change. Content and access work are independent (rule 1), so
  neither waits on the other.
- **A message names what to look at, not what to write:** "item X changed",
  "container Y's permissions changed", "crawl page with cursor C". The
  handler re-reads the source and writes what it finds. Handling a message
  twice, or two messages out of order, gives the same result, which is what
  at-least-once delivery requires. The exception is applying a mapping
  change, which sets readers from the staged list (see above); it is still
  idempotent.
- **A crawl is a chain.** A page message handles one page and enqueues the
  next. Records and readers not seen are removed only by the last page
  (rule 3).
- Retries, delay after a rate-limit response, and poison messages use the
  queue's own retry, delay and dead-letter features. No inbox table and no
  alarm-driven job loop.
- A receiving Worker verifies each webhook and enqueues it to access or
  content by event type. A cron trigger enqueues periodic syncs.

### The Durable Object is the group's state

One per group per connector, with its own SQLite database:

- Source credentials (encrypted), cursors, settings, the map from source
  items to records, and which items each crawl has seen.
- The source account → member DID mappings as last received, and each
  space's staged readers by source account id.
- **Stale-write guard.** Two handlers can read the same container at
  different moments and the older read can land last. A handler takes a
  generation number for the container before reading the source; the object
  accepts only the newest generation's result.
- **Rate budget** for the source, shared by handlers running in parallel.
- Staged results of a listing in progress, applied when it finishes.

A small registry lists the groups that have installed each connector, for
the cron trigger and for health across groups.

### Rules that follow from the platform

- Content streams through to pear and is not staged whole in the object.
- Every handler is idempotent and bounded to one page or one item.
- Changes in Habitat (identity links) are read by polling
  `network.habitat.space.subscribe` from a saved cursor on the periodic
  sync, not over a held-open connection **(call)**.
- Text extraction from large files runs as its own content-queue message
  and may need a service outside Workers.

## SDK and first-party connectors

- **First-party connectors live in this repository (decided).**
- **SDK (TypeScript):** a client for the APIs above with batching and
  retries, the queue message types and handler skeleton, the object with
  its item map, generation guard and rate budget, and the four rules as
  defaults.
- **Test kit:** runs a connector's Workers locally against a pear test
  server and a fake source, and checks the four rules. Third parties can
  run it.

## Trust

| A faulty or hostile connector can | It cannot |
| --- | --- |
| Show source data to the wrong members of the group | Read or write spaces outside the scopes approved |
| Fill its quota with junk | Change roles or memberships |
| Read every identity link in the group, if granted | Add or change identity links |
| Stop syncing | Keep access after an admin removes it |

The first row is inherent: the group trusts the connector to copy the
source's permissions correctly. Pause and removal are the remedy.

## Costs

- Someone operates each connector. First-party ones depend on Cloudflare.
- Backfills go over HTTP, so a first crawl of a large workspace is slower
  than in-process.
- Changes in Habitat reach the connector by subscription, not in the same
  transaction.

## Open questions

1. For sources without emails, may a connector propose an account link for
   the host to verify, or does the host's own link flow stay the only way?
2. Who reads a connector's identity space: every group member, or only
   members with a mapped account?

## Phasing

1. **Platform:** access tables land (already planned), then P1 and P2.
2. **SDK, test kit and a reference connector** against a fake source, on
   Workers, Queues and Durable Objects.
3. **Slack**, then **GitHub**, then **Drive** (first user of relations),
   then **Notion**.
4. **P3** before any connector is offered to a real group. **P4** as volume
   requires.
