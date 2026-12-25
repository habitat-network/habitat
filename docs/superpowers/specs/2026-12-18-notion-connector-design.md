# Notion connector: members sign in — design

Date: 2026-12-18. Builds on
[credential providers](./2026-12-18-credential-providers-design.md),
[the pear session and connection page](./2026-12-18-pear-session-and-connection-page-design.md)
and [external connectors](./2026-12-15-external-connectors-design.md).

Calls I made without asking are marked **(call)**.

## Intent

Mirror an org's Notion pages into its spaces with the right readers. Notion's
API never says who can read a page, so the readers come from the members
themselves: each member signs in to Notion with their own account, and a page
is read in Habitat by the members whose connections reach it.

## What Notion gives us

From developers.notion.com (read 2026-12-18):

- A public integration's OAuth (`/v1/oauth/authorize?owner=user`, token at
  `/v1/oauth/token` with HTTP Basic and a JSON body) has **no scopes**. In
  Notion's page picker, the member chooses which pages and databases the
  token reaches. A chosen page brings its children, and the member can
  change the choice later in Notion.
- Each member authorizes on their own and gets their own token. The token
  answers with `access_token`, `refresh_token`, `bot_id`, `workspace_id`
  and `owner` (the member's user), and refreshes with
  `grant_type=refresh_token`.
- `POST /v1/search` lists the pages and data sources the token reaches,
  paged with `start_cursor`/`next_cursor`/`has_more`, sortable by
  `last_edited_time`. Notion says it is not a full inventory: linked
  duplicate databases are left out.
- `GET /v1/pages/{id}` gives `parent`, `properties.title`, `url`,
  `last_edited_time` and `in_trash`. `GET /v1/blocks/{id}/children` gives
  first-level blocks, paged.
- `GET /v1/users/me` gives the bot, whose `owner.user.person.email` is the
  member's email when the integration has the "user information with email"
  capability.
- No page permissions or sharing lists are exposed.
- Webhooks exist (`X-Notion-Signature: sha256=` HMAC of the body), but are
  configured per integration in Notion's UI. **(call)** Not used here; the
  connector polls.
- `Notion-Version: 2026-12-01`.

**So a page's readers are an approximation.** A member's token reaches what
they shared with Habitat's integration in the picker, which is at most what
they can see in Notion. A member who picks nothing reads nothing. A member
who picks a page that others in Notion can't see shares it with nobody in
Habitat: readers are only the members whose own tokens reach the page.

## Decisions

1. **A member opts in to let the org's connectors read with their
   connection** (the user's choice, 2026-12-18). #1880 lets only pear's own
   gateways, acting as the member, use a member connection. This adds one
   more use:
   - A member connection has `shared` (default false). Only its member sets
     it: when connecting on the connection page, and later through
     `network.habitat.credential.setShared`.
   - An external consumer may use a shared member connection only for
     `proxy` (never `token`, so the token never leaves pear), and only
     through an org session whose scope and live roles allow it, as for an
     org connection. The member must still be a member. Unsharing, leaving
     the org or disconnecting stops it at the next call.
   - `listUsable` lists the shared member connections the session may use,
     with `member` (the DID) and `account`. That is how the connector knows
     whose access each connection stands for.
   - Each use is audited as today, with the connection's member in the event.
2. **Members connect on pear's connection page**, as the session design
   specifies: pear's own browser session, standalone sign-in and sign-out,
   and `GET/POST /ui/connections/connect` with `owner=member|org`,
   `return_to` checked against the app's registered redirect URIs. For a
   provider that can be shared, an `owner=member` page shows a "Let
   <org>'s connectors read with this account" checkbox, checked by default
   when the link carries `share=1`. **(call)** The client page is not built
   here.
3. **`notion.com` provider.** App `notion`, redirect connect for members
   (Notion has no org-wide install, **(call)** so `owner=org` is offered
   too and simply connects one member's view for the org). It refreshes,
   reads `account` from `/v1/users/me`, and allows host `api.notion.com`.
   Habitat's client comes from flags (`credential_notion_client_id`,
   `credential_notion_client_secret`), and `notion_host` points at a fake.
   It can be shared.
4. **The connector reads per member and computes readers.**
   - Its source is the group's shared Notion member connections.
   - For each connection, it lists the pages search returns and fetches
     each page and its first-level blocks.
   - A page's readers are the set of members whose connections returned it.
   - Pages are grouped by reader set: one relationspace
     (`network.habitat.connector.notion.pages`, skey = hash of the set)
     with a user relation to each reader. A page whose reader set changes
     moves spaces (delete, then put).
   - Records: `network.habitat.connector.notion.page` (id, title, url,
     parent, lastEditedTime, text of first-level blocks).
   - Identities are the connections' members, so there is no email linking.
   - It polls every few minutes, and the admin can "Sync now". A full
     re-read per sync. **(call)** Incremental by `last_edited_time` is a
     later step: removals and reader changes need the full set anyway.
5. **The app.**
   - An admin starts the connector by setting it up on the connectors page,
     which authorizes the Notion connector's own client with
     `credential:notion.com?action=proxy`.
   - Every member sees "Connect your Notion", a link to pear's connection
     page (`owner=member`, `share=1`, `return_to` the connectors page), and
     whether their connection is shared.
   - The list of members who shared comes from the connector's sources.

## Out of scope

The client page, Notion webhooks, databases' rows as records, and blocks
below the first level (a page's own children are pages of their own when
shared).

## Testing

- Store: shared member connection rules (proxy only, external only with
  `shared`, member still a member, unshare stops use).
- Session: fixation (ID regenerated at sign-in), 12-hour limit, sign-out.
- Connection page: each check in order, `return_to` validation.
- Provider: authorize URL, token exchange with Basic auth, refresh,
  account from `users/me`, against a fake.
- Connector: reader sets from two members' views, moves when a view
  changes, against a fake Notion.
- E2E: two members connect their Notion on pear's page and each sees only
  the pages their own view reaches. A page both reach is read by both.
