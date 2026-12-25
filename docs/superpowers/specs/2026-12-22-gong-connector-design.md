# Gong connector: readers from Gong's permissions — design

Date: 2026-12-22. Status: built 2026-12-23, not yet run against a real Gong
account. Builds on
[external connectors](./2026-12-15-external-connectors-design.md). The
lexicons (`network.habitat.connector.gong.*`) and pear's `gong.io` provider
existed before. What building it taught is in the
[findings](../plans/2026-12-16-connectors-findings.md#gong-2026-12-23).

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
  and Insights statistics have settings of the same shape, and switches that
  close the whole page.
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
- A user two profiles list in one workspace gets only what both allow.
- Inactive users read nothing. Only Gong users linked to a member, by email,
  reach Habitat.

**What is written about a private call elsewhere.** An answered scorecard on a
private call goes only to those who can read the call. Statistics still count
private calls and list their ids, as Gong's own do; an id opens nothing.

**CRM data on calls is left out.** Gong can attach the account, contact and
deal fields it knows to each call and participant. Nothing says who may see
those, so the connector does not ask for them. **(call)** Nor for when in a
call each tracker came up: that cuts a page from 100 calls to 25. Which
trackers came up, how often, and the summaries are kept.

## Spaces

- **`gong.coverage`**: no records, only readers. One per (workspace, user) for
  calls: the viewers who may see that user's calls there. One more per
  workspace covers nobody in particular, so only viewers with `all`. Each is
  made when a call first needs it.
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
  which add up, so its readers are worked out and set directly. Of a user in
  no profile nothing is known, so nobody reads theirs. The three statistics
  share the space, so a profile gives access only with both the team
  statistics and the activity page open.
- **`gong.coachings`**, one per (workspace, manager and people in the record),
  keyed by a hash: `coaching`. A reader's coaching access there must cover all
  of them, and the profile must have the coaching page open. Keyed by the
  manager alone, one person changing teams would close the manager's whole
  history. Gong only reports managers who themselves report to someone.
- **`gong.tasks`**, one per user, read by that user: `task`. Only for linked,
  active users, as it costs a request per user and workspace.
- **`gong.catalog`**: one per workspace, read by linked users with a profile
  there, holding `workspace`, `keywordTracker`, `aiTracker`, `scorecard` and
  `briefType`; and one for the company, read by linked users with any
  profile, holding `user`, `callOutcome` and `flow` when its visibility is
  `Company`.
- **`gong.identities`**, as for every connector.

Statistics and coaching are one record per user (or manager) and calendar
month, as far back as calls go. The current month is replaced each day until
two days after it ends. **(call)**

**A record pear cannot hold is left out**, with a warning in the log, so that
it does not stop the pass: one over 1 MB, or one pear calls invalid. An
earlier copy of an invalid one is deleted. Empty fields and NUL characters are
left out of every record.

**Not mirrored at first (call):** audit logs, settings history, CRM uploads,
targets, flow prospects, and personal or shared flows, because Gong's API does
not say who may see them. `periodActivity` repeats the monthly activity. Library folders wait too, since each has its own access
list. Permission profiles are read to work out readers but not published. Their lexicons stay.

## Staying up to date

A cron queues a tick every 5 minutes. A tick runs whichever passes are due, in
this order, one request a second, and stops after 40. Progress is saved after
each step, so a crash repeats at most one, and a call made private never waits
behind a first sync.

| Pass                                  | Runs at most     | Requests a day |
| ------------------------------------- | ---------------- | -------------- |
| Users, profiles and who has them      | every hour       | 400            |
| Calls of the last 2 days, transcripts | every 15 minutes | 800            |
| Calls of the last 30 days             | every 4 hours    | 500            |
| Catalog                               | once a day       | 50             |
| Statistics, coaching, scorecards      | once a day       | 350 together   |
| Tasks                                 | once a day each  | 300            |
| Every call                            | once a day       | 600            |

- **The shares add up to 3,000 requests a day**, 30% of Gong's 10,000
  **(call)**, so none starves another. Several groups connected to one Gong
  company spend 3,000 each.
- **A pass that needs more than its share comes round less often.** The first
  three are spread over the day, so that nothing goes unseen until midnight.
  How long until a change in Gong shows, for 200 calls a user a year
  (calculated or simulated, not measured on a real account):

| Change                                          | 200 users     | 2,000 users   |
| ----------------------------------------------- | ------------- | ------------- |
| Profile, manager, deactivated user              | about an hour | 2 to 3 hours  |
| Call made private: up to 2 days old             | 15 minutes    | about an hour |
| … up to 30 days old                             | 4 hours       | 16 hours      |
| … older                                         | 1 day         | 7 days        |
| Scorecard hidden or deleted, 1 call in 5 scored | 1 day         | 5 to 6 days   |
| … every call scored                             | 2 days        | **41 days**   |
| Task changed or reassigned                      | 1 to 2 days   | 2 to 20 days  |
| First task of a user who had none               | 1 to 3 days   | 10 to 30 days |

- **When Gong limits requests** (429), the connector pauses for as long as Gong
  says, and goes on from the last step. The pass over users and profiles is
  one step, so it waits out up to a minute instead and sends the same request
  again, up to 3 times. Its delay so stays under 3 hours at 2,000 users when
  Gong refuses 1 request in 10 (simulated).
- The scorecard times are the least: Gong has no way to ask which changed, so
  they are swept week by week. **A scorecard hidden on an older call stays
  readable that long.** A larger share is the remedy.
- **First sync:** calls newest first, back to a date the admin picks (default
  one year **(call)**), and each user's tasks, with 2,000 requests a day on
  top until both are done **(call)**. 100,000 calls take about 3,000 requests:
  1.5 days. Tasks of 2,000 users in 3 workspaces take 3.6 days.
- "Sync now" looks at recent calls at once, and at users and profiles too
  while under half of their requests are used, so that pressing it cannot
  leave the rest of the day without a check for revoked access.

**Calls.** A pass that finds a call made private takes it, its transcript and
its scorecards out of their old space before anything else. The scorecards
come back with the next scorecards pass, which looks for them every 15
minutes. Gong answers a request for calls by id with an error as a whole if
one is gone or still being processed; those are left out and the rest asked
for again. Either way the call leaves Habitat, and returns if Gong lists it
again. An answer over the 5 MB pear passes on is
asked for in smaller parts; one call's content or transcript above it is left
out. A transcript that is not ready is asked for again
after 15 minutes, doubling to a day, 20 times in about two weeks.

**Flows and tasks hold prospects' personal data,** so they go once nothing
would correct them: a user's tasks when Gong has refused them for 30 days, a
company's flows and tasks when it refuses the company on two days. Both come
back if Gong Engage does.

**Readers.** The rules of the main design hold: spaces are created with no
readers, a partial listing removes nothing, and a failed sync keeps the last
readers. The connectors page says when who may see what was last read, once
that is more than 6 hours ago. Beyond them:

- Nothing new goes into a space while pear may still have older readers for
  it. Removals never wait. The connectors page says so if it takes long.
- Every space's readers are applied again once a day, in case a request that
  failed here reached pear late.
- A user missing from a workspace's profiles in one pass counts as having no
  access there until the next, as they may just be moving between two.

**Another Gong company.** When no workspace of the last answer is left, the
connection is another company's. The connector then forgets what it learned of
the first one, and its first sync begins anew, back to the same date. The first
company's readers go with that pass over users, its calls once the passes find
them gone. For those from before the chosen date, the pass over every call asks
by id, 100 a request: it lists nothing from before that date, so no call from
then is brought in. Statistics of its users stay, read by nobody, as those of a
deactivated user do. An answer without users or workspaces changes nothing of
this. Links of its users to members stay too, and give nothing: the new
company's users have other ids.

## What has to change elsewhere

- **App:** a Gong section on the connectors page: connect (admin), how far
  back to go, status, and unlinked Gong users to link by hand, as for Slack.
  The Worker's limit on subrequests is raised to 50,000 an invocation, which
  needs a paid Cloudflare plan.
- **Lexicons:** the space types above, listed in the connector's own
  permission set (`network.habitat.connector.gong.auth`), and in the member
  set for reading.
- **Pear:** answers `NotAuthorized` to a group session it refuses, where it
  said the space did not exist: the connector would have made the space again.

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
