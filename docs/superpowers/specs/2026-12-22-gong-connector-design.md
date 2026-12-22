# Gong connector: readers from Gong's permissions — design

Date: 2026-12-22. Status: approved 2026-12-22. Builds on
[external connectors](./2026-12-15-external-connectors-design.md). The
lexicons (`network.habitat.connector.gong.*`) and pear's `gong.io` provider
exist.

Calls I made without asking are marked **(call)**.

## Intent

Mirror a company's Gong calls, transcripts and related data into its spaces,
readable by the members who could open them in Gong. When Gong's API does not
say whether someone can see something, they do not see it.

Not goals: writing to Gong; copying recordings, whose URLs expire in hours.

## What Gong gives us

- One company-wide token, approved by a tech admin. It reads every call,
  private ones included, and never says who can see one.
- Each user has one permission profile per workspace. Its `callsAccess` is
  `all`, `managers-team`, `report-to-them`, `own`, `account` or `none`, plus
  `teamLeadIds`: managers whose whole teams the user can also see. Coaching
  and Insights statistics have settings of the same shape.
- Each user has a `managerId`, so reporting lines can be followed.
- A private call (`isPrivate`) is open only to its owner, the company's
  participants, and people the owner shared it with. Managers cannot open it.
- Shares made by hand in Gong are not in the API. Access given by a company's
  own integration is, but only by asking about each call.
- 3 requests a second and 10,000 a day, shared with everything else the
  company runs on Gong's API. Calls can only be listed by date, not by when
  they changed.

## Approaches

**Who reads (settled 2026-12-22):** computed from permission profiles,
reporting lines, participants and the private flag. People given a call by
hand may see less in Habitat than in Gong. No other source of readers
exists, since members cannot sign in to Gong.

**How to store it (approved 2026-12-22):**

- **A. A space per person covered (recommended).** For each Gong user, one
  space lists who may see _their_ calls. A call's readers are then "whoever
  may see any of its participants' calls". A new manager or changed profile
  updates a few of these lists and moves no calls.
- **B. A space per reader set, as for Notion and Salesforce.** One new
  executive with access to all calls would change every call's reader set and
  move every call.

## Who reads a call

A viewer reads a non-private call when any of these holds:

| The viewer's profile in the call's workspace | reads calls of                                   |
| -------------------------------------------- | ------------------------------------------------ |
| `all`                                        | everyone                                         |
| `managers-team`                              | themself and everyone under their manager        |
| `report-to-them`                             | themself and everyone under them                 |
| `own`                                        | themself                                         |
| `account`                                    | themself **(call)**                              |
| `none`, or no profile there                  | nobody                                           |
| any but `none`, with `teamLeadIds`           | also each of those users and everyone under them |

- "Calls of X" are those X owns, or attended (`Attendee`, not only invited)
  **(call)**.
- `account` means the accounts the user can open in the CRM, which Gong's API
  does not report. It is treated as `own`.
- **A private call is read only by its owner and the company's attendees.** No
  profile adds to that, and a profile of `none` takes it away.
- Access given through Gong's API is not read in this version **(call)**: it
  would cost a request per 100 calls on every pass. Those people see less, as
  with shares made by hand.
- Inactive users read nothing. Only Gong users linked to a member, by email,
  reach Habitat.

**What is written about a private call elsewhere.** An answered scorecard on a
private call goes only to those who can read the call. Statistics still count
private calls and list their ids, as Gong's own do; an id opens nothing.

**CRM data on calls is left out.** Gong can attach the account, contact and
deal fields it knows to each call and participant. Nothing says who may see
those, so the connector does not ask for them. **(call)**

## Spaces

- **`gong.coverage`**: no records, only readers. One per (workspace, user) for
  calls: the viewers who may see that user's calls there. One more per
  workspace covers nobody in particular, so only viewers with `all`.
- **`gong.calls`**, one per (workspace, private or not, set of owner and
  attendees), keyed by a hash: `call` and `transcript`. A non-private one
  relates to its people's coverage spaces, a private one to its people
  directly.
- **`gong.scorecards`**, one per reader set: `answeredScorecard`. Its readers
  are those its `visibilityType` names who can also read the call:
  - `PUBLIC`: every reader of the call;
  - `MANAGERS`: every manager above the scored user;
  - `MANAGERS_AND_REVIEWEE`: them and the scored user;
  - `PRIVATE`: the person who filled it in;
  - `OPT_IN_USERS`: also only the person who filled it in, because the chosen
    users are not in the API.
- **`gong.stats`**, one per user: `interactionStats`, `aggregateActivity` and
  `dailyActivity`. Gong does not split these by workspace, so a viewer's
  Insights access must cover the user in **every** workspace the user has a
  profile in. That cannot be said with relations to per-workspace spaces,
  which add up, so its readers are worked out and set directly.
- **`gong.coaching`**, one per (workspace, manager): `coaching`. A reader's
  coaching access there must cover the manager **and** everyone in the record.
- **`gong.tasks`**, one per user, read by that user: `task`.
- **`gong.catalog`**: one per workspace, read by linked users with a profile
  there, holding `workspace`, `keywordTracker`, `aiTracker`, `scorecard` and
  `briefType`; and one for the company, read by linked users with any
  profile, holding `user`, `callOutcome` and `flow` when its visibility is
  `Company`.
- **`gong.identities`**, as for every connector.

Statistics and coaching are one record per user (or manager) and calendar
month, as far back as calls go. The current month is replaced each day until
it ends. **(call)**

**Not mirrored at first (call):** audit logs, settings history, CRM uploads,
targets, flow prospects, and personal or shared flows, because Gong's API does
not say who may see them. `periodActivity` repeats the monthly activity. Library folders wait too, since each has its own access
list. Permission profiles are read to work out readers but not published. Their lexicons stay.

## Staying up to date

| When             | What                                                        | Requests a day, 100,000 calls and 500 users |
| ---------------- | ----------------------------------------------------------- | ------------------------------------------- |
| Every 15 minutes | Calls of the last two days, new ones with their transcripts | about 500                                   |
| Every hour       | Users, profiles and who has them, then the coverage spaces  | about 400                                   |
| Every 4 hours    | Calls of the last 30 days, checked for privacy and deletion | about 500                                   |
| Once a day       | Every call, checked the same way                            | about 1,000                                 |
| Once a day       | Catalog, tasks, scorecards, statistics, coaching            | about 400                                   |

- **So a recent call made private closes within 4 hours, and an older one
  within a day.** A changed profile or manager shows within an hour.
- That is about 2,800 requests a day, under a cap of 30% of Gong's 10,000
  **(call)**, at one a second. Each row keeps its own share, so none starves
  another. With more calls the daily pass takes longer than a day, and the
  connectors page says how long.
- **First sync:** calls newest first, back to a date the admin picks (default
  one year **(call)**). 100,000 calls take about 2,000 requests on top, with
  the cap raised to 50% until it ends **(call)**: about a day.
- A pass that finds a call made private takes it out of its old space there
  and then, before anything else. The first sync runs one page at a time, so
  it never holds a queue of work in front of that.

The rules of the main design hold: spaces are created with no readers, a
partial listing removes nothing, and a failed sync keeps the last readers. A
call whose people or private flag change moves: out of its old space, then
into its new one.

## What has to change elsewhere

- **App:** a Gong section on the connectors page: connect (admin), how far
  back to go, status, and unlinked Gong users to link by hand, as for Slack.
- **Lexicons:** the space types above, listed in the permission sets beside
  Notion's.
- **Pear:** nothing. Spaces already read through other spaces, as GitHub's
  team spaces do.

## Left to the builder

Queue message shapes, table layout, batch sizes, page wording.

## Testing

The rule for who may see whose calls is a pure function, tested by table:
every access level, team leads, deep and circular reporting lines, two
workspaces, inactive users. Against a fake Gong:

- each level reads exactly its calls;
- a manager cannot read a report's private call, nor can a viewer with `all`;
- making a call private removes its other readers, and `none` reads nothing;
- a new manager gains calls without any call moving;
- an invited person who did not attend gets nothing from the invitation;
- a listing that fails halfway deletes nothing;
- someone who covers a user in one of their two workspaces cannot read that
  user's statistics;
- a manager cannot read a scorecard on a report's private call;
- stored calls carry no CRM fields;
- making a call private takes effect during a first sync;
- end to end: a rep, their manager and an outsider each see the right calls.

## Later

Access given through Gong's API; library folders; targets; flow prospects; Gong's webhooks, for freshness.
