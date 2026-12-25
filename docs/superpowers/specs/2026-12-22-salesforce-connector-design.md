# Salesforce connector: members sign in — design

Date: 2026-12-22. Status: built 2026-12-23. Builds on
[external connectors](./2026-12-15-external-connectors-design.md) and follows
the [Notion connector](./2026-12-18-notion-connector-design.md), the other
one where each member signs in. The lexicons
(`network.habitat.connector.salesforce.*`) and pear's `salesforce.com`
provider exist.

Calls I made without asking are marked **(call)**. Where building it changed
a decision, this says what was built. Numbers marked _measured_ were measured
with a fake Salesforce and a fake clock, never with a real org; what is still
to be checked on one is in the
[findings](../plans/2026-12-16-connectors-findings.md).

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
  license, shared with everything else the company runs. Every REST answer
  says how many are used, in the header `Sforce-Limit-Info`
  (`api-usage=used/limit`). `/limits` says it too, but needs the permission
  "View Setup and Configuration", which most members lack.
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
  own copy. Everyone sees one copy, with exactly their fields; for a short
  time two, while a record moves (see "Placing a record"). The cost is
  storage: a record seen through three field views is stored three
  times. Most orgs have a few views per object.
- **B. One copy with only the fields every reader can see.** Less storage,
  but one restricted reader takes `Amount` away from everyone else.
- **C. One copy with everything.** Leaks, so ruled out.

## How it works

**Connecting.** An admin sets the connector up on the connectors page, which
authorizes its own client with `credential:salesforce.com?action=proxy`. Each
member connects Salesforce on pear's connection page and shares the connection
with the org's connectors, as with Notion. Shared member connections are proxy
only, so every request goes through pear.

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
offered: the three objects above that members cannot list, and
`CollaborationGroup` and `ForecastingItem`, which show different people
different values in the same fields. Tasks and events are mirrored for 12
months after they are created **(call)**: they are the largest objects, and
Salesforce archives older ones out of ordinary queries. Private events are not
mirrored, not even for their owner: whether Salesforce masks their details
over the API is not documented.

**Spaces.** A space (`network.habitat.connector.salesforce.records`) holds
records of one object, in one field view, with the same readers. It has a key
of its own rather than one made from its readers. When a round finds the same
change of readers for every record in a space, the space's members change and
no record moves. A space takes no new contents while a change of its members
is still to reach pear, or someone about to lose it could read them; and
nobody is added while a copy in it is out of date.
Records move only when a space's records part ways. So a member leaving moves
nothing, and a member who can see everything can join without the whole
mirror being written again.

**Rounds.** A round works out who reads what:

1. For each connection and object, page through
   `SELECT Id, SystemModstamp … WHERE Id > :last ORDER BY Id LIMIT 2000`.
2. Each page is complete for its range of ids. A record known in that range
   but missing from the page is one this member can no longer read; one on
   the page is one they can. A failed page is asked once more; a listing
   that still fails halfway leaves the rest as last known. All this rests on
   ids coming back in order, which Salesforce does not promise in writing. So
   every page is checked, and one out of order fails that listing and removes
   nobody.
3. **Losses apply at once.** A record someone can no longer read moves,
   as soon as the page shows it, to a space of its other readers.
4. **Gains wait until everyone has listed the object,** so a record is placed
   once, not once per member. Records whose readers, field views or
   `SystemModstamp` changed are then placed.

One connection counts per member, the oldest that works, so nobody gets two
copies. A connection that goes and comes back is a new one: it is listed again
before it reads anything.

**Placing a record.** Its readers are split by field view: the set of the
object's fields they can see, of those we mirror. Each group reads its own
copy, in a space of exactly that group. The copy is fetched through a
connection of someone in the group, so Salesforce applies the fields. A record
nobody reads is deleted, and so is an empty space.

**A record is put in its new space before it leaves the old one.** Were it
deleted first, a put that fails would take it from people who may read it. The
cost is a short time in which someone who reads both spaces has two copies.
Losses do not wait for that: a copy that someone in its space has lost is
deleted first. While a record cannot be fetched or put, its old copy stays for
those who may still read that version, and one member's or one space's trouble
never removes another's copies. A copy over 1 MB, which pear refuses, is left
out for that view alone.

**Edits between rounds.** Every 15 minutes, each object is polled for changed
and new records through a connection that reaches much of it. **Before
anything new is written, every connection is asked which of those records it
can read** (`WHERE Id IN …`), because an edit often changes access: a new
owner, for example. With its answer each connection says anew which fields it
sees, so nobody gets an edited record's new values in a field that was hidden
from them before. Records are then placed as in a round. A connection that
cannot be asked stops reading the edited record until its next listing, rather
than hold the edit back for everyone. A record deleted in Salesforce, and a new
or edited one that the connection that polls cannot see, wait for the next
round.

Salesforce's stamps are whole seconds. A record stamped in the last 10 seconds
is asked for again. An edit that is saved more than 10 seconds after its stamp,
in the same second as another edit already checked, is not noticed until the
next round; until then someone who lost the record by it can still read it. A
clock of ours that is over 9 seconds ahead of Salesforce's does the same.

**Fields left out,** because two people with the same fields could be shown
different values: `encryptedstring` fields, which Salesforce masks per
person, and all calculated fields, whose formula may depend on who asks.
**(call)** That drops formula and roll-up fields, and the `object` record
says which. Also left out are `LastViewedDate`, `LastReferencedDate`,
`MayEdit`, `UserRecordAccessId`, `IsPriorityRecord` and
`HasPrivateFieldsAccess`, which say something about whoever asked, and
`base64` fields, which hold file contents. The `object` record holds only the
fields the view can see, and no child relationships. Of the fields left out it
names only those that everyone in the view can see, as a field's name may
itself be hidden.

**Pace and size.** The connector uses at most 20% of the org's daily calls
**(call)**. The limit comes from `Sforce-Limit-Info`, and the connector counts
its own calls over the last 24 hours.

- At most a twelfth of the share is used in two hours. Used all at once, there
  would be no calls left to list with, and people would lose what they read.
- While a round needs calls, polls and checks have a quarter of the share.
  They keep to it by polling less often: every 15 minutes, up to every hour.
- Of the rest, listings go before fetches, which get a third while there is
  something to list. A listing older than 18 hours goes first, and nothing is
  fetched meanwhile. So a first load takes longer, but takes nobody's view
  away.
- The connector stops while the whole org has used 90% of its calls, and asks
  once every 15 minutes whether that is over.
- An admin's choice of objects may use 50 calls a day beyond the share.

Work is done in ticks of at most 150 calls, 4 minutes and 200 MB of fetched
records; a cron starts one every 5 minutes, and a tick with work left queues
the next. While a round has work, polls take at most half of each of the three.
A round starts at most every hour.

With 100 members and 200,000 records, a round lists in 2,000 to 10,000 calls
(fewer the more evenly the records are spread over objects, as five listings
share a call). In an Enterprise org with 100 licenses (200,000 calls a day):

- an edit or a new record usually shows within 15 minutes, and within about an
  hour when polls have to be spaced out;
- a change to sharing alone takes two to eight hours;
- a first load takes from part of a day up to about three and a half days, for a
  choice whose rounds take nearly 12 hours.

_Measured,_ with 50 connections, 30 objects and a million records:

| records spread | calls a day | estimate | rounds took  | calls a round  |
| -------------- | ----------- | -------- | ------------ | -------------- |
| evenly         | 200,000     | 4.3 h    | 4.0 to 5.9 h | 5,500 to 5,600 |
| unevenly       | 200,000     | 6.8 h    | 6.1 to 8.0 h | 8,700 to 9,200 |
| evenly         | 1,000,000   | 0.9 h    | 0.4 to 1.0 h | 5,400 to 5,600 |
| unevenly       | 1,000,000   | 1.4 h    | 0.8 to 1.7 h | 8,600 to 9,200 |

(The hours are of the first four rounds, the calls of rounds that load no
records.) First loads whose rounds were estimated at 9 to 12 hours took 52 to
85 hours, and nobody lost what they had listed. A poll of the 30 objects takes
6 calls when nothing changed, 61 with edits in five objects and 336 with edits
in all of them. Every 15 minutes that is 600 to 32,000 calls a day, where this
design first guessed 10,000 at most. That is why polls are spaced out.

The object picker estimates a round from record counts, and refuses a choice
whose rounds would take over 12 hours. **(call)** A choice that only removes
objects is always accepted. The default objects are checked the same way when
an org is picked: if they take longer, or cannot be counted, nothing is
mirrored until the admin chooses. The limit is the size limit of this version:
for 100 members, somewhere between 300,000 and 1.5 million records, by the
same spread. It is checked only on choosing. If records or members are added
later, the page warns the admin once a round takes over 12 hours. It does not
while records are still being loaded, as any round is slow then: an org whose
first load never ends gets no warning.

**Losing access.**

- A member who unshares, disconnects or needs to sign in again stops reading
  everything at once: they leave every space, and no record moves.
- A failure that may pass (rate limit, 5xx) keeps the last known readers for
  up to 24 hours since that member's last complete listing. After that they
  stop reading until one completes. **(call)**
- **When the admin who authorized the connector loses their role,** the connector
  may use no connection at all. It keeps every space and reader as they were,
  as the main design decided, and asks for an admin to authorize again. Only
  losses it had already learned of are still carried out. The 24 hours do not
  run meanwhile.

**What the 24 hours count.** Only time in which the connector ran and pear
answered, or an outage of Habitat's own would empty everyone's view:

- a gap between ticks counts as one hour at most;
- pear listing the connections but failing to pass calls on counts as running;
- a limit or a 503 sets only that connection aside. The clock stands still
  only when every connection that counts was last told to wait, so one person
  can neither keep their own access nor stop the others;
- while the org has used 90% of its calls the clock stands still too, out of an
  account of 24 hours. Standing still uses it up, and time in which the clock
  runs gives back as much, never above 24 hours. Picking another org does not
  refill it.

**How long lost access can last.** Longer than the usual two to eight hours in
these cases:

- A connection that keeps failing, with a 5xx say, or for one object: 24 hours
  since its last complete listing.
- An outage of pear or Habitat: as long as it lasts, and what was left of the 24
  hours, as above.
- While no admin's authorization stands: as long as that lasts, as above.
- An org that is often at 90%: at most about 72 hours of running time.
- A connection that is limited again and again: about 48 hours, as one listing
  may then span rounds.
- The only connection of a group, or the only one that has not ended, stays
  limited: that is the whole org waiting, so the clock stands still, and its
  member keeps what they read for as long as it lasts.
- A member's fields change, so they move to another view. They keep the
  records last listed for them, and may see in the new view one they lost since
  then, or an older version of one they may read, until their next listing.
  That listing goes first in line.
- A field is hidden from a member. Until the connector next reads which fields
  they see, they keep its values in the records already mirrored, and get them
  in records that are new to them. Only for an edited record are their fields
  read anew before it is written.

**A refusal by the whole org** that is not a limit, such as sessions refused or
the API switched off, ends every connection at the second refusal that comes 5
minutes or more after the first: within about 5 to 20 minutes, by when it is next
asked. Nothing then shows who may read what, so nobody reads Salesforce data until it
is over and the listings after it are done.

**What the page tells of failures.** An object that keeps failing for one member,
as a query takes too long for them or needs a field they cannot see, does not
stop the others. That member is told which objects cannot be read with their
Salesforce, and the admin sees the same for each member, with Salesforce's code.
An object that Salesforce shows without `SystemModstamp` cannot be mirrored for
that member, and is named in the same places. A member is told the name only of
an object that Salesforce showed to their own connection. Of any other that
fails they are told that there are some, as Salesforce may hide it from them.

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
Every space's members are given to pear again once a day, in case a request
that failed here still reached pear.

## What has to change elsewhere

- **Pear (done 2026-12-22):** a session that may use none of a provider's
  connections is answered `NotAuthorized`, by `listUsable` when it names the
  provider and by `proxy`, so the connector can tell that from members who
  stopped sharing. Before this, Notion deleted every mirrored page when its
  authorizing admin lost the role. The connector relies on it, so this pear is
  deployed before the app.
- **Pear's connection page (done):** a link may name a sign-in host,
  `login_host`, for sandboxes. The page takes it only if the provider allows
  it, and shows it.
- **Connector SDK (done):** Notion's "use any of the group's shared
  connections" moved from the Notion package into the SDK, for both to use.
- **App (done):** a Salesforce section on the connectors page: connect, pick
  the org, pick objects, status. "Connect a sandbox" sets `login_host`.
  Picking another org, or removing objects, asks first, as records go.
- **Lexicons (done):** the `records` space type, listed in the connector's own
  permission set (`network.habitat.connector.salesforce.auth`), and in the
  member set for reading.

What an operator must set is in the
[findings](../plans/2026-12-16-connectors-findings.md#before-a-deploy-of-salesforce).

## What the customer must do

- An admin installs Habitat's app in their Salesforce. Since September 2025
  Salesforce blocks members from using an app nobody installed.
- Members' profiles need Salesforce's "API Enabled" permission. A member
  without it is told so when their connection fails.
- Members of a sandbox use "Connect a sandbox".

## Left to the builder

Queue message shapes, table layout, batch sizes, how listings share Composite
requests, and the wording on the page.

## Testing

A fake Salesforce with users, record access, hidden fields and custom
objects, holding each query to its caller. Covered:

- two members see different records, and different fields of one record;
- each member reads one copy of a record once it is placed, and at no time a
  version or field that is not for them;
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
- end to end: two members connect and see their own view, one of them stops
  sharing, and the admin removes an object and then changes the org.

## Later

Formula fields that do not depend on who asks; Change Data Capture instead of
polling; text of files; Chatter; more than one Salesforce org per group.
