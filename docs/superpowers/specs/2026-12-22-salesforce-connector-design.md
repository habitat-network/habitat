# Salesforce connector: members sign in — design

Date: 2026-12-22. Status: approved 2026-12-22. Builds on
[external connectors](./2026-12-15-external-connectors-design.md) and follows
the [Notion connector](./2026-12-18-notion-connector-design.md), the other
one where each member signs in. The lexicons
(`network.habitat.connector.salesforce.*`) and pear's `salesforce.com`
provider exist.

Calls I made without asking are marked **(call)**.

## Intent

Mirror an org's Salesforce records into its spaces so members and their apps
can search and use them in Habitat. Nobody sees a record, or a field of a
record, that Salesforce would not show them.

Not goals: writing to Salesforce; copying file contents; working out
Salesforce's sharing rules ourselves.

## What Salesforce gives us

- Every query runs as the person who signed in. It returns only the records
  they can read, and `describe` names only the fields they can read.
- **Two members who can both read an opportunity may see different fields of
  it.** An admin can hide `Amount` from one profile and not another. One
  shared copy of the record would leak it.
- A record's `SystemModstamp` moves when the record is edited. It does not
  move when only its sharing changes, so sharing changes are found by listing
  again.
- A query returns up to 2,000 rows. One Composite request holds up to 5
  queries and counts as one call. Composite Batch does not get that
  treatment: each of its parts counts.
- An Enterprise org has 100,000 calls a day plus 1,000 per Salesforce
  license, shared with everything else the company runs. `/limits` reports
  what is left.
- Some objects cannot be listed by an ordinary member: `ContentDocumentLink`
  needs a filter, and `FeedItem` and `FeedComment` need View All Data.

## Approaches

**Who reads (settled 2026-12-22):** members sign in, rather than one org
connection with our own copy of the sharing rules. Chosen because Salesforce
then answers the question itself, restriction rules included. The cost is
that a member who has not connected sees nothing.

**Different fields for different people (approved 2026-12-22):**

- **A. A copy per field view (recommended).** Members who read a record are
  split by which of its object's fields they can see, and each group gets its
  own copy. Everyone sees exactly one copy, with exactly their fields. The
  cost is storage: a record seen through three field views is stored three
  times. Most orgs have a few views per object.
- **B. One copy with only the fields every reader can see.** Less storage,
  but one restricted reader takes `Amount` away from everyone else.
- **C. One copy with everything.** Leaks, so ruled out.

## How it works

**Connecting.** An admin authorizes the group with
`credential:salesforce.com?action=proxy`. Each member connects Salesforce on
pear's connection page and shares the connection with the org's connectors,
as with Notion. Shared member connections are proxy only, so every request
goes through pear.

**One Salesforce org per group.** Salesforce copies record ids into full
sandboxes, so two orgs could collide. The admin picks the org on the
connectors page, from those the shared connections belong to, and nothing
syncs until then. Connections to any other org are ignored, and their member
is told so. **(call)**

**Choosing objects.** The admin picks which objects to mirror from those the
shared connections can list, custom ones included. On by default: Account,
Contact, Lead, Opportunity, OpportunityLineItem, OpportunityContactRole,
Case, CaseComment, Task, Event, Campaign, CampaignMember, Product2, Contract,
Quote, Order, User. **(call)** An object with its own lexicon uses it; any
other is stored as `record`, with an `object` record for its schema. Not
offered: the three objects above that members cannot list. Tasks and events
are mirrored for 12 months after they are created **(call)**: they are the
largest objects, and Salesforce archives older ones out of ordinary queries.

**Spaces.** A space (`network.habitat.connector.salesforce.records`) holds
records with the same readers, and has a key of its own rather than one made
from its readers. When a round finds the same change of readers for every
record in a space, the space's read relations change and no record moves.
Records move only when a space's records part ways. So a member leaving moves
nothing, and a member who can see everything can join without the whole
mirror being written again.

**Rounds.** A round works out who reads what:

1. For each connection and object, page through
   `SELECT Id, SystemModstamp … WHERE Id > :last ORDER BY Id LIMIT 2000`.
2. Each page is complete for its range of ids. A record known in that range
   but missing from the page is one this member can no longer read; one on
   the page is one they can. A listing that fails halfway leaves the rest as
   last known.
3. **Losses apply at once.** A record someone can no longer read moves,
   as soon as the page shows it, to a space of its other readers.
4. **Gains wait for the end of the round,** so a record is placed once, not
   once per member. Records whose readers, field views or `SystemModstamp`
   changed are then placed.

**Placing a record.** Its readers are split by field view: the set of the
object's fields they can see, of those we mirror. Each group reads its own
copy, in a space of exactly that group. The copy is fetched through a
connection of someone in the group, so Salesforce applies the fields. It is
deleted from spaces it leaves before it is put in new ones. A record nobody
reads is deleted, and so is an empty space.

**Edits between rounds.** Every 15 minutes, each object is polled for changed
and new records through the one connection that reaches most of it. **Before
anything new is written, every connection is asked which of those records it
can read** (`WHERE Id IN …`), because an edit often changes access: a new
owner, for example. Records are then placed as in a round. A record that one
connection cannot see waits for the next round.

**Fields left out,** because two people with the same fields could be shown
different values: `encryptedstring` fields, which Salesforce masks per
person, and all calculated fields, whose formula may depend on who asks.
**(call)** That drops formula and roll-up fields, and the `object` record
says which. For the same reason it holds only the fields the view can see,
and no child relationships.

**Pace and size.** The connector uses at most 20% of the org's daily calls
**(call)**, read from `/limits`, and starts a round at most every hour. With
100 members and 200,000 records, a round lists in 2,000 to 10,000 calls (fewer
the more evenly the records are spread over objects, as five listings share a
call), and the 15-minute checks take up to 10,000 a day. In an Enterprise org with
100 licenses (200,000 calls a day):

- an edit or a new record usually shows within 15 minutes;
- a change to sharing alone takes two to eight hours;
- the first load also fetches the records and runs over the first day.

The object picker estimates a round from record counts, and refuses a choice
whose rounds would take over 12 hours. **(call)** The default objects are
checked the same way when an org is picked: if they take longer, or cannot be
counted, nothing is mirrored until the admin chooses. The limit is the size
limit of this version: for 100 members, somewhere between 300,000 and 1.5
million records, by the same spread.

**Losing access.**

- A member who unshares, disconnects or needs to sign in again stops reading
  everything at once: their read relations go, and no record moves.
- A failure that may pass (rate limit, 5xx) keeps the last known readers for
  up to 24 hours since that member's last complete listing. After that they
  stop reading until one completes. **(call)**
- **When the admin who authorized the group loses their role,** the connector
  may use no connection at all. It keeps every space and reader as they were,
  as the main design decided, and asks for an admin to authorize again. The
  24 hours do not run meanwhile.

**Identities.** Salesforce's userinfo, asked through each connection, names
its org and user, so that user is linked to its member. Other Salesforce users are linked by
matching email, as for the other sources. That only names them in records; it
grants nothing.

## State

In the group's Durable Object, one row per record: object, id,
`SystemModstamp`, who reads it (one bit per connection), and the spaces it is
in. One bit per connection, not a row per member and record, keeps 500,000
records at 500,000 rows. Before its first write a move records every space
the record may be in, so an interrupted one can be finished, as Notion does.

## What has to change elsewhere

- **Pear (done 2026-12-22):** a session that may use none of a provider's
  connections is answered `NotAuthorized`, by `listUsable` when it names the
  provider and by `proxy`, so the connector can tell that from members who
  stopped sharing. Before this, Notion deleted every mirrored page when its
  authorizing admin lost the role.
- **Connector SDK:** Notion's "use any of the group's shared connections"
  moves from the Notion package into the SDK, for both to use.
- **App:** a Salesforce section on the connectors page: connect, pick the
  org, pick objects, status. A choice of sandbox when connecting sets the
  provider's `loginHost`.
- **Lexicons:** the `records` space type, listed in the permission sets
  beside Notion's.

## What the customer must do

- An admin installs Habitat's app in their Salesforce. Since September 2025
  Salesforce blocks members from using an app nobody installed.
- Members' profiles need Salesforce's "API Enabled" permission. A member
  without it is told so when their connection fails.

## Left to the builder

Queue message shapes, table layout, batch sizes, how listings share Composite
requests, and the wording on the page.

## Testing

A fake Salesforce with users, record access, hidden fields and custom
objects, holding each query to its caller. Covered:

- two members see different records, and different fields of one record;
- each member can read exactly one copy of a record;
- losing access without the record changing removes it;
- a listing that fails halfway removes nobody past where it stopped;
- an edit that also changes the owner never sends its new contents to someone
  who lost the record;
- a member who joins or leaves moves no record whose readers changed alike;
- the authorizing admin losing their role deletes nothing and changes no
  reader, for Notion too;
- formula and encrypted fields are never stored;
- a member whose connection goes stops reading;
- a connection to another org is ignored;
- a custom object arrives as `record`;
- the budget holds a round back;
- end to end: two members connect and see their own view.

## Later

Formula fields that do not depend on who asks; Change Data Capture instead of
polling; text of files; Chatter; more than one Salesforce org per group.
