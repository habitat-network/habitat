# Integrations platform: architecture

Status: draft for discussion, 2026-12-22. Not approved, nothing built. This
sets the overall shape and the list of pieces; each piece gets its own design.

Builds on the [external connectors design][connectors] (branch
`claude/external-connectors-design`, "the connectors branch" below),
[credential scopes](./2026-12-17-credential-scopes-design.md) and
[credential providers](./2026-12-18-credential-providers-design.md).

Choices I made that you did not state are marked **(call)**.

[connectors]: https://github.com/habitat-network/habitat/blob/claude/external-connectors-design/docs/superpowers/specs/2026-12-15-external-connectors-design.md

## Intent

Let product developers use Habitat as their integrations backend. A developer
adds a customer by domain. The customer approves access to a slice of their
data over OAuth. The developer then gets two things without building either:
working credentials for the customer's Slack, GitHub, Drive and so on, and
those tools' data already synced. They manage it from a console like those of
Nango, Merge and WorkOS.

It is also a way in for customers. Because each customer has one org of their
own, Habitat can later onboard them directly with their data already there.

## Summary

- **The customer owns the org, not the developer.** There is one Habitat org
  per customer company. Several developers can hold separate grants on it.
- **Pear stays the data and credential store and learns nothing about
  developers.** A new **platform service** holds developer teams, API keys,
  customer lists, app keys and webhooks. To pear, each developer app and
  environment is its own OAuth client.
- **An approval creates an installation in pear**, owned by the org. Apps get
  short-lived tokens against it by signing requests with their key.
- **Directory sync is optional per customer.** It creates members ahead of
  sign-in, so source permissions work from the start.
- **Connectors move out of the Habitat app** into their own service, because a
  developer's customer may never open the Habitat app.
- **Pear needs work first**, mainly installations, choosing what is shared, and
  sign-in beyond Google.
- **Slack needs a legal answer before we build on it.** See "Vendor terms".

## What the others do

| | Nango | Merge | WorkOS | Habitat (proposed) |
|---|---|---|---|---|
| Customer is | Tags on a connection | Fields on a linked account | An organization with domains | An org the customer owns |
| Unit of access | Connection | Linked account, one per category | Connected account, owned by a user or org | Grant: app × org, with scopes |
| Customer approves through | Connect UI or link (30 min) | Merge Link, or Magic Link (up to 7 days) | Admin Portal link (5 min by API, 30 days from dashboard) | Hosted connect page or link |
| Developer credential | Environment API key | API key + account token | API key | API key + org ID |
| Raw credential access | Token or proxy | Not covered in the pages read | Token (Pipes) or relay | Proxy only, held to the slice |
| Synced data | Records with a cursor, provider-shaped | Common models, `modified_after` | None; Pipes is credentials only | Records with a cursor, provider-shaped |
| Source permissions | None documented | Listed on files and folders | n/a | Mirrored per space |
| Priced on | Connections + usage | Production linked accounts | Not researched | Open |

Sources: Nango [overview][n1], [setup][n2], [tags][n3], [records][n4],
[webhooks][n5], [pricing][n6]. Merge [linked accounts][m1], [Magic Link][m2],
[sync practice][m3], [file object][m4], [pricing][m5]. WorkOS [Admin
Portal][w1], [domain verification][w2], [Pipes][w3], [events][w4],
[environments][w5].

**Worth copying**

- WorkOS: the organization as the main object, a developer-supplied
  `external_id`, hosted setup links, and an ordered events API beside
  webhooks, which arrive in no fixed order.
- Nango: test and live environments that share nothing, reconnecting without
  changing the connection ID, and a log of every operation per connection.
- Merge: an Issues page that lists what is broken across customers, and
  scopes with app-wide defaults.

**Where we differ.** In all three, each developer's customer connects from
scratch. Here a customer connects Slack to their own org once, and each
further developer needs only approval. We also mirror who can see each item,
which Nango does not document at all.

## Decision 1: one org per customer, shared across developers (decided)

Decided 2026-12-22: there is one Acme org, several developers hold grants on
it, and Acme can later be onboarded into that same org. The code already points
this way: an email domain maps to exactly one org
(`internal/emaildomain/store.go`), though an org may have several domains.

What follows from it:

- **Adding a domain gives the developer nothing.** It creates a pending entry
  in their list. The console must look the same whether or not Acme already
  has an org, or it tells developers who our customers are.
- **The pear org is created when the customer first signs in, not when the
  developer types the domain (call).** Otherwise any developer can reserve
  names. `createOrg` is unauthenticated today and its own design notes
  squatting as unaddressed.
- **A developer sees only their own grants.** Only the customer's admins see
  every app with access.
- **Data is synced once per org and source.** When the last app with a grant
  leaves, the sync pauses and the data stays, until the customer deletes it or
  resumes it.

What later onboarding adds:

- **The org is a real Habitat org from the first approval**, with the same
  handle, roles and spaces as any other. There is no conversion step.
- **Members should see the right things when they first sign in.** Connectors
  already keep each space's readers by source account and apply them once an
  account is matched to a member. An org-domain sign-in supplies the email
  that match uses. So the data waits, closed, until its reader arrives. This
  must be tested with a large first wave of members.
- **The approval page must say the data stays in Acme's own org**, for Acme's
  use as well as the developer's. Approval for one developer's app does not
  cover that by itself.
- **Whoever approves first becomes admin of the company's permanent org.**
  That makes proving the domain more important, not less.
- **"All their data" is only what was synced.** See Decision 3.

Rejected: a separate org per developer and customer. It is easier to isolate
and matches Nango, but customers connect everything again for each developer,
and there is no single org to onboard them into.

## Decision 2: the platform sits in front of pear

| Approach | For | Against |
|---|---|---|
| **A. Platform service as OAuth client (recommended)** | Developers use an API key and REST. Pear's scopes, consent and audit apply unchanged, per developer app. | A new service that holds every app's signing key. |
| B. Developers are pear OAuth clients themselves | Almost no new backend; purest atproto. | Each developer runs client metadata, PAR, PKCE and token refresh per customer. That is the work they are paying to avoid. |
| C. Build developers and API keys into pear | One service. | A second permission system in pear, beside scopes and roles. |

With A, the platform publishes client metadata for each app and environment,
for example `https://connect.habitat.network/clients/<id>/metadata.json`.
Consent at pear then shows the developer's name and logo, and pear's audit
names the developer's app. B can be offered later to developers who want it,
since they use the same grants.

```
 Developer's product            Customer's admin
   │ API key, webhooks             │ hosted connect page
   ▼                               ▼
┌─────────────────────────────────────────────┐
│ Platform service (new)                      │
│ teams · apps · keys · customers · links     │
│ REST API · webhooks · logs                  │      Console (new)
└──────────────────┬──────────────────────────┘ ◀──  developers' UI
                   │ OAuth, one client per app + environment
                   ▼
┌─────────────────────────────────────────────┐
│ Pear                                        │
│ orgs · roles · consent · credential store   │
│ spaces and records · change log             │
└──────────────────▲──────────────────────────┘
                   │ OAuth, its own client
┌──────────────────┴──────────────────────────┐
│ Connector service (moved out of the app)    │ ◀── Slack, GitHub, Drive…
└─────────────────────────────────────────────┘
```

## Decision 3: the admin chooses how much is synced (decided)

By default we sync only what the approved grants need. The approval page has a
separate box, unticked, to also keep the rest of a source ready for the
customer in Habitat.

- **The choice belongs to the org and source, not to a developer's grant.** It
  survives that developer leaving, and an admin can change it at any time in
  the Habitat app.
- **What is synced** is everything the grants cover, plus the whole source if
  the box is ticked. A new grant widens it. When a grant goes, or the box is
  unticked, the extra data stops updating and is kept until the customer
  deletes it, as in Decision 1.
- **Developers never learn the answer.** They see only what their grant covers,
  and the console does not mention the rest.
- **Onboarding offers it again** to customers who left it unticked.

Rejected: always syncing only the slice, which leaves onboarding with partial
data; and always syncing the whole source, which stores data nobody agreed to.

Two consequences in code:

- **Grants can already be this narrow.** A `space:` scope can name one space by
  key, and a Slack channel's space key is its channel ID.
- **Syncs cannot.** The Slack, GitHub and Drive connectors have no selection
  setting; they mirror everything the connected account can reach. Selection
  has to be built. Letting the admin pick channels or repositories also means
  listing them on the approval page after the source is connected.

## Decision 4: full scopes at the source, a slice for the developer (decided)

For now, Habitat's own connection to a source asks for that source's full
scopes. A developer's grant covers only what they need.

- **Why it helps.** The customer connects a source once. A second developer who
  needs more does not send them back to Slack to approve again.
- **Pear is then the only thing holding a developer to their slice.** The
  source would allow anything the connection can do.
- **Developers never receive the connection's token.** It carries the full
  scopes. An exception needs a source that can issue a narrower one.
- **The proxy must check each request against the slice**: which channel, which
  repository, read or write. Today it checks only the provider, connection and
  host. Each provider has to work out what a request touches, and refuse what
  it cannot place. Until then developers get synced records only.
- **The two approval screens will differ.** The source shows full access while
  ours shows a slice, so our page must explain it.
- **"Full" is wider than today.** Slack's org connection is read-only now, as
  is Drive's. Existing connections must be reconnected to gain scopes. Wider
  scopes can also mean more vendor review; see "Vendor terms".

This is separate from Decision 3: what we may read is wide, what we sync is
still the admin's choice.

## Decision 5: directory sync, optional per customer (decided)

Pear reads the customer's Google Workspace, Entra or SCIM
directory and creates members, roles and removals from it.

- Source readers can be matched to members before anyone signs in, so a
  developer can ask what one person may read.
- People who leave the company lose access without anyone acting in Habitat.
- Google and Microsoft verify their customers' domains, so an admin's approval
  there can stand in for our DNS check. An Okta tenant does not prove a domain.
- Not covered: guests, and sources that hide emails, as GitHub often does.
  Connectors still publish source readers for those.
- It needs the customer's IT admin, so it must be optional.
- Pear today adds a member only when they sign in, on purpose, so mistyped
  emails do not become members. A directory is a safe exception.
- Drive's org connection already asks to read the Workspace user directory.

## Decision 6: apps authenticate with signed assertions (decided)

An app proves itself to pear with a JWT signed by its
own key (RFC 7523) and gets a short-lived token, instead of pear issuing a
refresh token per customer that the platform must store.

- The customer's approval becomes an installation in pear: org, app, slice.
  Every token request and every use checks it. This gives us revocation, and
  grants that outlive the admin, in one piece.
- The platform no longer stores a session per customer, only app keys.
- **The platform holds and uses each app's key by default (call)**, so a
  developer still only needs an API key and REST. Later a developer can
  register their own public key and call pear directly.
- The assertion may name one person, by work email. That person must already be
  a member, from the directory or by signing in. Pear then returns only what both the
  grant and that person may read, so developers need not filter themselves.
  It only ever narrows, so it needs no new trust in the developer.
- It does not replace the customer's approval.
- Pear has this grant for a fixed list of built-in apps. It is not usable for
  developers as it stands: it is not tied to an installation, and it does not
  record used assertions, so one can be replayed until it expires.

**Assertions from the customer's identity provider** (ID-JAG, Okta's Cross App
Access) are a later option. They stand for a person, not an org, so they
cannot run background sync, and the developer's app must use the same identity
provider. It is still an [IETF draft][i1].

## Objects

- **Team**: a developer company, its members and billing.
- **App**: one product of theirs. Holds name, logo, and the **access profile**:
  the sources and data types it asks for by default.
- **Environment**: `test` or `live` on an app. Each has its own OAuth client,
  API keys, webhook endpoints and customers.
- **Customer**: a domain plus the developer's `external_id`. Becomes linked to
  an org DID after approval.
- **Grant**: the scopes one environment holds on one org, stored in pear as an
  installation (Decision 6). Pear is the source
  of truth; the platform keeps a copy for display.
- **Connection**: an authorized account at a source, in pear's credential
  store. Belongs to the org, so it survives any one developer's removal.
- **Sync**: one connector running for one org.

The first four live in the platform, the rest in pear or the connector
service.

## Adding a customer

1. The developer adds `acme.com`, by console or API, and gets a connect link.
   They can send it or embed it in their product.
2. Acme's admin opens it and signs in with a work email at that domain.
3. One page asks for everything: the app, the data it wants, and any source
   not connected yet. The admin connects those there.
4. On approval pear records **two** grants: one for the connector service, if
   it does not have one, and one for the developer's app.
5. The first sync starts. The developer gets `customer.connected`, then
   `sync.completed`.

```
┌ Northwind wants access to Acme ───────────────────┐
│ Data it will read                                 │
│  [x] Slack    channels and messages   Connected   │
│  [x] GitHub   issues, pull requests   [Connect]   │
│  [ ] Drive    file names and text     [Connect]   │
│ Actions it can take                               │
│  [ ] Post to Slack                                │
│ Kept in Acme's own Habitat org                    │
│  [ ] Also keep the rest of Slack and GitHub ready │
│      for Acme. Northwind won't see it.            │
│                            [Cancel]  [Approve]    │
└───────────────────────────────────────────────────┘
```

**Who may approve is a real gap.** Today the first person to sign in at a
domain becomes the org's admin (`atgrp.Store.admit`). That is tolerable when
Acme signs up by itself. It is not when developers send links to whoever they
know there. Proposal **(call)**: the link is tied to one invited email, and
proving the domain with a DNS record lets Acme's IT take over as admin. WorkOS
uses the same DNS method.

## Using the data and credentials

```
GET  /v1/customers/{id}/records?type=slack.message&cursor=…
GET  /v1/customers/{id}/records/{record}/readers
GET  /v1/customers/{id}/connections
POST /v1/customers/{id}/connections/{conn}/proxy
POST /v1/customers/{id}/connect-links
GET  /v1/events?cursor=…
```

- **Records** wrap pear's `getSnapshot`, which already pages a change log
  including deletes over plain HTTP. The log keeps only each record's latest
  version, so readers converge on the current state but do not see history.
- **Webhooks say that something changed, not what.** The developer then reads
  from their cursor. Losing a webhook loses nothing.
- **Records keep the source's shape**, as the connectors design decided. No
  common models across sources in v1 **(call)**. Merge competes on those, and
  they can be added on top later.
- **Credentials are used through the proxy only**, once it can hold a request to
  the slice (Decision 4).

**The developer receives the whole org's view.** An app session reads as the
org, so it sees every synced channel in its scopes, private ones included. The
developer must filter for their own users, so we must give them the readers.
That does not work yet: connectors grant access only to people with a Habitat
identity, and at a developer's customer that may be just the admin. The full
list, by source account, sits in the connector's private storage. Proposal
**(call)**: connectors also publish each space's source readers as a record,
with emails where the source gives them. Where the customer turns on directory
sync, the developer can instead ask as one person and let pear filter
(Decisions 5 and 6); the published readers then cover only guests and people
without a known email.

## Console

Sidebar: Home, Customers, Issues, Sources, Logs, Webhooks, API keys, Settings,
with an app and test/live switch at the top.

```
Customers                                            [+ Add customer]
Domain       ID        Slack     GitHub    Drive     Last sync
acme.com     cus_81    Synced    Synced    Off       2 min ago
globex.com   cus_82    Synced    Reconnect –         3 h ago
initech.com  cus_83    Invited, not approved yet     –

acme.com
 Overview | Access | Connections | Records | Logs
 Access     read  slack: channels, messages     approved by dana@ 12 Dec
            read  github: issues, pull requests approved by dana@ 12 Dec
            not granted  drive
```

- **Customer → Access** answers "which apps have granted access to what". I
  read "apps" as sources such as Slack. Other developers' access is never
  shown.
- **Issues** collects what needs action: reconnects, failing syncs, declined
  scopes, failing webhooks. Each offers a link to send to the customer.
- **Sources** sets the access profile.
- **Records** is a browser for debugging. Viewing customer data here should be
  a separate team permission and be logged **(call)**.

The customer needs a page too: every app with access, what it reads, when it
last did, and Remove. That belongs in the Habitat app.

## What to build

### Pear

| Piece | Today | Needed |
|---|---|---|
| Installations | None. A session works only while the member who approved it stays and keeps the role, and token revocation returns "not supported". | An org-owned record of app and slice, checked on every use, that an admin can pause or remove. Covers P3 of the connectors design and reverses its "decided for now" limit on admins leaving. |
| Signed assertions | Only for a fixed list of built-in apps, with no replay check. | Any app with an installation, limited to that installation, each assertion usable once, optionally naming a person. |
| Directory sync | None. Members join by signing in or by invitation. | Google Workspace first, then Entra, then SCIM. Creates, updates and removes members, and maps directory groups to roles. |
| Two grants from one approval | One consent, one client. | An install page, or two linked consents to begin with. |
| Choosing what is shared | Consent narrows credentials only. | Pick channels, repositories and so on, and the "keep the rest" box. |
| Holding credential use to a slice | `proxy` allows anything the token allows, and an un-narrowed scope covers future connections. | Per-request checks of what is touched, a read action, and grants to outside apps that always name connections. |
| Sign-in | Google only. | Microsoft first, then SAML. Without it, Microsoft 365 companies cannot approve anything. |
| Domain ownership | Unauthenticated claim; `createOrg` does not refuse public email domains itself. | Invited email, DNS proof, blocked public domains. |
| Reading credentials by scope | `proxy`, `listUsable` and `verifyWebhook` are on the connectors branch. `getAccessToken` is designed, not built. | Merge the branch. Leave `getAccessToken` unavailable to developers. |

Read-only is harder than allowing only GET: some sources read over POST, so
each provider has to classify its own calls.

### Connector service

- Host the existing connector packages in their own Worker with their own
  OAuth client. The Habitat app then uses it like any other app. Two hosts
  must never sync the same org and source, as they would write the same
  spaces.
- Sync a chosen part of a source, and work out that part from the grants plus
  the admin's choice (Decision 3). New work in every connector.
- Report status, progress and errors in a form the console can show.
- Publish source readers.

### Platform service (new)

- Teams, apps, environments, API keys, customers.
- Hosted client metadata, connect links and the encrypted store of app keys.
- The REST API, events and signed webhooks with retries.
- Logs, usage counts and rate limits per customer.
- Same stack as the Habitat app **(call)**: TypeScript on Workers, and D1.
  With no refresh tokens, nothing has to be kept single-threaded.

An app's key can act on every customer that installed it, so treat this store
like the credential store: encrypted, rotatable, never readable from the console, audited.

### Console and developer kit (new)

- `typescript/apps/console`, reusing the shared UI components.
- A TypeScript SDK, an embeddable connect button, and docs.
- Test mode backed by the connectors branch's fake source, so a developer can
  finish an integration before any real customer approves.

## Vendor terms

This is the largest risk outside our code. It needs a lawyer; the points below
are only what the published pages say.

- **Slack.** The [API terms][s1] bar apps offered to other organizations from
  bulk-exporting messages and files without a further agreement, and from
  using one organization's data to directly benefit "any third party". For
  its Data Access and Real-Time Search APIs they also bar persistent copies
  and indexes. A synced copy passed to a developer plausibly conflicts.
- **Slack limits.** A commercial app outside the Marketplace gets [one
  history request a minute, 15 messages each][s2]: at most 21,600 messages a
  day. An app the customer creates for its own workspace gets 50+ requests a
  minute of up to 1,000. The credential store already lets an org register its
  own client, so that is the workable route technically, not a legal answer.
- **Google.** Apps that handle restricted scopes on a server need a [security
  assessment, renewed yearly][g1]. Asking for full scopes makes it likely that
  this applies.
- GitHub, Notion, Salesforce and Gong terms are not checked.

**Developers' own OAuth apps.** Nango and WorkOS let developers supply their
own, for branding and to carry the vendor relationship. Our credential store
rules this out today. I would leave it out of v1, but expect the request. Such
a connection would have to be private to that developer, which gives up
"connect once" for it.

## Order of work

1. **Foundations.** Land the connectors branch. Build installations and signed
   assertions in pear. Move connectors into their own service, authenticating
   the same way.
2. **Pilot.** One developer, one source, a few customers. Platform service with
   customers, connect links and records; no proxy. Console with Customers and
   Access. Linked consents and Google sign-in only. Check each customer's
   approver by hand, since they become admin of the permanent org. Sync by
   selected repository, with the "keep the rest" box.
3. **Usable by strangers.** Google Workspace directory sync and reading as one
   person, domain proof, Microsoft sign-in, published source readers, webhooks,
   logs, Issues, test mode.
4. **General release.** Credential proxy held to the slice, Entra and SCIM
   directories, SAML, self-serve sign-up, billing, quotas, SDK and docs,
   embedded connect.

For the pilot I would use GitHub, once its terms are checked. It is already
built, and it avoids the Slack and Google questions above.

## Open questions

1. **Who pays for a sync?** I would charge each developer for the customers and
   sources they have a grant on, even when two share one sync, and have Habitat
   carry the cost of anything the admin opted into.

The pilot is read-only, because the proxy cannot hold a developer to their slice
yet (Decision 4).

Settled by Decision 1: the customer sees Habitat on the approval page, because
they own the org; and synced data is kept when the last developer leaves.

[n1]: https://nango.dev/docs/guides/auth/overview.md
[n2]: https://nango.dev/docs/guides/auth/setup.md
[n3]: https://nango.dev/docs/guides/auth/connection-tags-configuration-metadata.md
[n4]: https://nango.dev/docs/guides/syncs/records-cache.md
[n5]: https://nango.dev/docs/guides/platform/webhooks-from-nango.md
[n6]: https://nango.dev/pricing
[m1]: https://docs.merge.dev/merge-unified/platform-and-account-metadata/linked-accounts
[m2]: https://docs.merge.dev/merge-unified/authentication/magic-link.md
[m3]: https://docs.merge.dev/merge-unified/reading-data/syncing-best-practices.md
[m4]: https://docs.merge.dev/merge-unified/filestorage/common-models/files/the-file-object.md
[m5]: https://www.merge.dev/pricing/unified
[w1]: https://workos.com/docs/admin-portal/guide.md
[w2]: https://workos.com/docs/domain-verification
[w3]: https://workos.com/docs/pipes
[w4]: https://workos.com/docs/events/data-syncing
[w5]: https://workos.com/docs/authkit/environments.md
[s1]: https://slack.com/terms-of-service/api
[s2]: https://docs.slack.dev/changelog/2025/05/29/rate-limit-changes-for-non-marketplace-apps
[i1]: https://datatracker.ietf.org/doc/draft-ietf-oauth-identity-assertion-authz-grant/
[g1]: https://support.google.com/cloud/answer/13465431
