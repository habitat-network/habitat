# External connectors: findings from the test implementation

Design: `docs/superpowers/specs/2026-12-15-external-connectors-design.md`.
Plans: `docs/superpowers/plans/2026-12-16-connectors-phase-*.md`.

Each entry: what was found, where, and what it changes. **decision** marks a
choice made during the test implementation that the owner should confirm.
Entries are numbered in the order found and never renumbered.

## Found while writing the plans

1. **No prefix wildcards in scopes.** `internal/scope` selectors match a
   value exactly or `*` (`Selector.covers`). A connector cannot ask for
   `space:network.habitat.connector.reference.*`; it lists each space type.
   Fine for connectors (few types each). The design's "consented to by NSID"
   wording should say "by each space type".
2. **Writes need explicit collections for undeclared types.** `expandSpace`
   grants a write on an unknown space type only to the `Declared` collection
   placeholder. A connector either names collections in its scope
   (`collection=...`) or ships a lexicon for its space type that declares
   them. The plans name collections in the scope.
3. **A group session may already create a memberspace.** `CreateSpace`
   routes every non-group policy to `lifecycle.Create` with the group as
   authority, after `GroupSession.ManageSpace(ManageCreate)` checks the
   authorizing admin's permissions. `putMembers` checks
   `ManageSpace(ManageMembers)`, which for a group session is the admin's
   permissions plus the memberspace policy's manage rule for the group (the
   authority). So the design's P1 may need no pear change for memberspace.
   To verify end to end. The owner confirmed (2026-12-16) that `putMembers`
   must accept the group as the space's authority.
4. **Identity links are not on main.** The identity space and
   `network.habitat.identity.link` exist only on the old branch. P2 is real
   work, not a scope change. **decision:** the reference connector maps
   source accounts with an admin-set table (email → DID) behind an
   `IdentityResolver` interface until P2 lands.
5. **The Habitat app is already the model.** `typescript/apps/app` is a
   Worker with one Durable Object per group (`GroupHost`) that holds the
   group's OAuth session, so rotating refresh tokens are used from one place,
   and follows pear's subscribe stream. The connector copies that shape.
6. **The OAuth client helper is in a private package.** `createOAuthClient`
   and `clientMetadata` live in `typescript/internal` (private). The SDK uses
   them for now; publishing the SDK needs them moved to
   `@habitat-network/habitat`.
7. **Every channel is a memberspace (decision).** The reference connector
   never uses the group policy. A public source container's readers are the
   source workspace's linked users, not every group member, so one policy
   kind covers both and a privacy change never changes policy kind. Cost: a
   new workspace user is added to every public container's list.
8. **The connector needs its own admin surface.** Connecting through OAuth
   proves an admin approved it, but configuring the source (token, webhook
   secret, identity table) needs an authenticated admin page on the
   connector. **decision:** the test implementation uses a shared admin
   token; a real connector signs the admin in with a member session.

## Found during implementation

9. **Sandbox only: Docker builds cannot download packages.** Build steps
   inside containers (`apk`, `npm`) do not trust the session's HTTPS proxy, so
   the e2e test bed's PLC, pear and app images fail to build here. Not a
   design issue; it shapes how this test implementation verifies.
10. **Pear alone is enough for connector e2e (decision).** Pear's `.test`
    passthrough login, SQLite default, create-group page and loopback OAuth
    clients cover everything the connector flow needs. The test bed is pear as
    a host binary, a small TLS front using `e2e/certs`, `/etc/hosts` entries,
    `wrangler dev` for the connector and the fake source in Node. The PDS, PLC,
    Habitat app and jetstream-spaces are not needed. Plan Task 8 changes
    accordingly: a script under `typescript/connectors/e2e/`, not new compose
    services.
11. **`applyWrites` has no upsert.** It takes create, update and delete only.
    A connector re-reads the source and writes "what it finds", so it needs
    put semantics. The SDK tries creates, falls back to updates on
    `RecordAlreadyExists`, then to one `putRecord` per record; a mixed batch
    costs up to N+2 calls. Pear should accept a put (create-or-update) write
    in `applyWrites`; small change, large saving for connectors.
12. **Pear sets no `applyWrites` batch limit.** The SDK uses 200 (atproto's
    `repo.applyWrites` cap, from memory, unverified). Pear should declare and
    enforce a limit so clients can size batches.
13. **The space's authority is in its own member list.** `removeMembers`
    refuses a whole batch that names the authority, so `setMembers` must skip
    the group DID when diffing. Any client that mirrors a reader list hits
    this.
14. **Clock in workerd does not advance without I/O.** Crawl bookkeeping
    cannot order "remembered after the crawl began" by `Date.now()`; the SDK
    uses a sequence counter in SQLite instead.
15. **The generation guard must be one critical section.** The plan had the
    handler call `claimGeneration` then `setMembers`; two access results for
    one channel can interleave between those calls inside the Durable Object
    and the older one lands last. The SDK's `guardedAccessPear` claims and
    writes under one per-key lock, and the access lane's `setMembers` takes
    the guard and returns whether it applied. The Durable Object must expose
    it as a single RPC.
16. **A space created with readers cannot happen through the typed API.**
    `createClosedSpace` takes no readers, so the test kit's check only catches
    plain-JS or cast callers. Rule 1 is enforced by the SDK's shape, not by a
    runtime check.
17. **Sources without single-user lookup make "one item" handlers read the
    whole user list.** Filling `authorDid` and computing a channel's readers
    both read every user per message. Real sources (Slack `users.info`) have
    lookups; the SDK should offer a per-group user cache in the Durable
    Object with a TTL.
18. **Saving identities must trigger an access crawl.** Otherwise new
    mappings take effect only at the next periodic sync. Applies equally once
    identity links arrive by subscription (P2). _Fixed:_ the settings route
    enqueues `identitiesChanged()` (a full crawl, see 32).
19. **GroupState needs `forgetScope`.** A deleted channel's message keys stay
    in state forever. _Fixed:_ `forgetScope(scope)` drops a scope's items and
    its crawls; a crawl still running fails its next `markSeen` and, on
    retry, finds the channel gone. The reference connector calls it on both
    delete paths (event and crawl).
20. **Access work must never create spaces (decision).** Under real
    concurrency an access sync could re-create a space a channel deletion had
    just removed and give it readers, and no crawl would remove it. Rule 1 in
    the design becomes: only content work creates spaces; access work for a
    space that does not exist yet does nothing, and the content handler that
    creates the space enqueues its access sync. The sequential test harness
    could not show this; it was found by reasoning, not by a failing test.
21. **Periodic sync runs each channel's access sync twice** (from
    `crawl.channels` and from `crawl.access`). Harmless, wasteful; the crawl
    should enqueue access only for channels it newly created.
22. **Pear accepted the connector's loopback client and exact scope.** A
    pushed authorization request with client id `http://localhost?scope=...`
    and the reference connector's `space:` scope succeeded, and pear sent the
    browser to its create-group page. Pear accepts loopback client ids only on
    host `localhost` with redirect URIs on `127.0.0.1`, so a local connector's
    base URL must be `http://127.0.0.1:PORT`.
23. **Durable Object RPC drops error types.** Only an error's message
    crosses RPC, so `err instanceof PearError` never matched in the Worker and
    `SpaceNotFound` would have retried until dead-lettered. The in-process
    test kit cannot see this. The SDK now tags errors in the object and
    rebuilds `PearError` on the Worker side. The test kit should run handlers
    through the same serialisation boundary.
24. **A webhook to any DID creates Durable Object storage for it.** The
    webhook route must check the registry of connected groups before
    touching a group's object. _Fixed:_ `ConnectorRegistry.hasGroup`; webhook
    and per-group admin routes answer 404 for a group that never connected
    (e2e step 10).
25. **OAuth sessions sit unencrypted in Durable Object storage.** Acceptable
    for the test; a real connector seals them (the app's `seal.ts`) with a
    Worker secret.
26. **`internal/oauthClient` pulls in `@habitat-network/habitat`, which only
    publishes `dist/`.** The SDK needed a tsconfig `paths` entry to its
    source. Same root cause as finding 6.
27. **A Worker entry may export only handlers and classes.** Exporting a
    constant from the entry module crashed `wrangler dev` startup.

## End-to-end result (2026-12-16)

`typescript/connectors/e2e/run.mjs` against pear (pear-only test bed,
`testbed.sh`): 9/9 steps passed, twice, on fresh databases (13 s per run).
An admin created a group and connected the connector through pear's
create-group and consent pages; a full sync, then message create, edit and
delete, a member added to a private channel, a channel made private and a
channel deleted all showed up in pear. Checked independently in pear's
SQLite after run 1: the remaining channel space is a memberspace whose only
reader is the admin, the deleted channel is in `deleted_spaces`, and only the
surviving message records remain.

28. **P1 needs no pear change for memberspaces (confirms 3).** A group
    session created memberspaces of the connector's type, wrote records,
    and changed readers with `putMembers`/`removeMembers` as the space's
    authority, on main as it is. The design's P1 shrinks to relationspaces.
29. **Pear accepts readers who are not group members.** `did:web:bob.test`
    (not a member) became a reader of a memberspace. Phase 1's Review Focus 2
    assumed this would be refused. Owner call: should a group-owned
    memberspace accept only members as readers? With source mirroring, an
    identity link implies membership, so refusing non-members costs the
    connector nothing.
30. **Pear writes a `userRelation` record into a memberspace.** A
    `network.habitat.relationship.userRelation` record appeared in the
    channel space next to the message records, so `listRecords` across all
    collections in a connector's space returns pear's own records too. A
    connector must list by its own collection. Worth checking whether this is
    the access-tables migration's intent.
31. **The test kit passed things the live run would have failed** (23: error
    types across RPC). Running handlers in Node is fast and caught the
    ordering rules, but the Worker boundary needs its own check; the e2e
    script is that check.

## Follow-ups (2026-12-16, later)

32. **Identity mappings feed content, not only readers.** Records carry
    `authorDid`, so a new mapping must rewrite records too; an access crawl
    alone left the mirror stale (caught by the test kit's mirror check).
    Ruling: an identities change runs the full crawl. Cost: every record is
    rewritten on each mapping change. Alternative for the design: keep
    member DIDs out of records (store the source author id only) and let
    apps join against identity-link records (P2), which makes identity
    changes access-only.
33. **Effect is not used in the connector packages** (still true; the app's connector glue uses Effect where the app does). The repository's other
    TypeScript (`jetstream`, `internal`, `apps/app`, `apps/brain`) uses
    Effect; the SDK, test kit and reference connector are plain promises.
    Open: whether the SDK should adopt Effect before third parties build on
    it.

34. **Decision (owner): staged readers, source-shaped records, identity
    space.** Supersedes the ruling in 32. Design section "Identities, staged
    readers and record shape": readers are staged per space by source
    account id; a mapping change sets readers from the staged list without
    re-reading the source, and periodic permission syncs correct drift;
    records mirror the source's API response and carry no DIDs; each
    connector publishes source id → DID records in its own identity space.
    **Code status:** `GroupState` has the storage for this (`setIdentities`,
    `identities`, `stageReaders`, `stagedReaders`, `stagedSpaces`,
    `dropStaged`, with tests). The reference connector does not use it yet:
    it still writes `authorDid` into records, keeps `identities` as an
    email → DID setting, and runs a full crawl when identities are saved.
35. **Decision (owner): the identity space is readable by every group
    member.**
36. **Decision (owner): connectors use pear's credential store** (design on
    branch `claude/sharp-tesla-7059ej`) for source requests and webhook
    verification; they hold no source secret. Reverses "source secrets stay
    out of pear". Design section "Source credentials". Found while writing
    it:
    - A connector for a new source needs a Go provider in pear first, so
      third parties are limited to sources pear has a provider for (or
      `generic-api-key`).
    - Non-expiring credentials (Slack bot tokens) are proxy only, so their
      backfills run through pear.
    - The proxy refuses loopback hosts for external consumers, which blocks
      the fake source in the pear-only test bed.
    - `generic-api-key` has no webhook signing scheme, so the fake source
      needs its own provider or drops signed webhooks.
    - This changes the phase order: real connectors follow the credential
      store's phase 4, which itself needs pause and removal (P3).
      **Code status:** not built. The reference connector still keeps the
      fake source's token and webhook secret in its `source` setting and
      verifies webhooks itself; the SDK has no credential client. The SDK's
      OAuth sessions for pear stay in the group object (finding 25 stands).
37. **Credential store status (2026-12-17).** Its core, MCP gateway and LLM
    connections are on main (#1863, #1868), used in process only. No
    `network.habitat.credential.*` lexicon exists yet, so connectors cannot
    call it; that is its phase 4. The design now states that a connector
    manages no source session, and phase 2 Task 10 plans the SDK credential
    client and the reference connector's move. The store's `HMACWebhook`
    helper reads its secret from the integration, so the fake source's
    signing secret becomes an integration secret, not a per-group setting.

## The app hosts the reference connector (2026-12-17)

`e2e/tests/connectors.spec.ts` on the compose bed: an admin adds the
reference connector on the app's dev-only Connectors page, links a source
user to a member, and that member reads the channels the source lets them
read in the records explorer; a private channel they are not in stays
closed, and a message posted afterwards arrives by signed webhook. Passes.

38. **Ruling: first-party connectors run in the app's Worker.** The app
    already holds the group's OAuth session (`GroupHost`), so the connector
    reuses it rather than keeping a second one (finding 25 no longer
    applies to first-party connectors). Cost if wrong: moving a connector
    to its own Worker means giving it its own OAuth client and grant.
39. **Ruling: the admin links source users to members in the app.** The
    Connectors page lists the source's users through pear's proxy and
    saves links as an `identities.set` message, which applies staged
    readers. Email matching from onboarding is not built.
40. **Group session tokens lacked the client ID.** fosite's stateless
    introspection loads no client and overwrites `aud`, so pear saw an empty
    `ClientID` and the credential proxy refused the app. Tokens now carry an
    RFC 9068 `client_id` claim (`internal/oauthserver`).
41. **Each connector space type needs member read scope.** `authMember`
    granted space permissions for docs only, so listing a connector space
    as a member failed with `ScopeMissingError` even when the member was a
    reader. Every connector's space types must be added to the member
    permission set (or the set must grant read on group-owned spaces
    generally). Open: a wildcard read for spaces whose authority is the
    group.
42. **Existing groups must reconnect for new scopes.** The connector's
    `authGroup` additions (credential RPCs, connector space types) apply
    only to group sessions created afterwards.
43. **Deploying needs the queues.** `wrangler.jsonc` names four queues
    (`connector-reference-{access,content}` and their DLQs) that must exist
    before deploy; the `previews` block was not updated.
44. **The explorer's space list misses connector spaces.** `listSpaces`
    lists spaces where the member holds a repo; a reader of a group-owned
    space holds none, so the spec opens channels by URL.
45. **Identity space readers come from membership records.** The
    reference connector reads `org.atgrp.membership` rkeys from the
    members space, which may include invites not yet accepted.
46. **Records are listed by collection.** The explorer's channel view
    lists collections; the message text shows only one level down.

## Slack (2026-12-17)

47. **Slack's token type is not an Authorization scheme.** `oauth.v2.access`
    answers `token_type: "bot"`, and the shared OAuth 2 helper sends the
    token type as the scheme, so requests would carry `Authorization: bot
xoxb-…`. The Slack provider always sends `Bearer`. The helper's
    `AccessToken` (the token action) has the same flaw for Slack.
48. **The signing secret belongs to the Slack app, not the workspace.**
    It lives in the integration secret next to the client secret, so one
    pear Slack app (flags `slack_connector_*`) verifies every workspace's
    events. Slack signs `v0:<timestamp>:<body>`, not the body alone, so
    the store's `HMACWebhook` helper does not fit; the provider also
    refuses timestamps more than five minutes off, against replay.
49. **Pear already has a Slack app, for the Slack MCP preset.** The
    connector uses a separate one (bot scopes, Events API URL) because the
    MCP app signs members in with user scopes. Open: whether one Slack app
    could serve both.
50. **Org OAuth connections need the member on the callback.** The store
    refuses to finish an org flow from the state alone (otherwise anyone
    holding a link could attach their workspace to someone else's
    group). So the source redirects to the app, and the app, as the member,
    calls `credential.completeConnection` with the redirect's query; pear
    checks the caller started the flow. The redirect URI is the app's and
    must be registered with the Slack app; pear passes it through.
51. **The proxy needed the provider's host.** It read a `host` param that
    only fakechat sets; it now asks the provider (`Store.ConnectionHosts`)
    and proxies when there is exactly one literal host. A source with
    several API hosts (Slack file downloads on `files.slack.com`) will need
    the app to name the host.
52. **Slack's host is a flag** (`slack_host`, default `slack.com`) so a
    test bed can point the provider at a fake Slack.

### From building the Slack connector package (`typescript/connectors/slack`)

The package follows the reference connector (same lanes, staged readers,
identity space) and is tested against an in-process fake Slack
(`@habitat-network/connector-slack/testing`), 83 tests.

53. **Slack's 2025 rate limits rule out one Habitat-wide Slack app.** For
    commercially distributed apps not approved for the Marketplace,
    `conversations.history` and `conversations.replies` are limited to one
    call a minute and 15 messages a call (new installs from 2025-05-29,
    existing installs from 2026-03-03). Internal, customer-built apps keep
    the old limits. **Ruling:** each org registers its own internal Slack
    app as an integration (client ID, client secret, signing secret);
    pear's preset app (finding 48) stays for development. That also fixes
    webhook routing (56): each org's app has its own Request URL, so the
    per-group route works. Cost if wrong: admins do a Slack app setup step
    a Marketplace listing would spare them.
54. **Dead Slack tokens come back as HTTP 200.** `invalid_auth`,
    `token_revoked` and `account_inactive` are `{ok:false}` with status 200,
    so pear's proxy, which reacts to 401, never marks the connection
    `needs_reauth`. The connector raises `SlackAuthError` (a
    `ConnectionUnavailable`), which the queue retries into the dead-letter
    queue. Needed: a provider hook in pear that reads the source's error
    body, and a runner that pauses a group's work on
    `ConnectionUnavailable` instead of spending retries.
55. **Re-reading every event costs a history call per message.** Under 53's
    limits for distributed apps it would be unworkable; with internal apps it
    is affordable. Kept: handlers re-read. If needed, a verified
    `message_changed` payload could be written directly, with the periodic
    crawl as the correction.
56. **One Slack app has one Request URL for every workspace.** With pear's
    shared app, events would need a `team_id` → group registry, and the
    route must answer within 3 s including pear's `verifyWebhook`. Per-org
    apps (53) avoid the registry.
57. **A bot sees only the channels it is in.** The connector mirrors
    channels with `is_member` and deletes the space when the bot leaves;
    admins `/invite` the app to each channel. `conversations.join` would
    auto-join public channels but posts a visible join message, so it is
    not done.
58. **Thread replies are not mirrored.** They need a `conversations.replies`
    call per thread. Slack sends no event when a parent's `reply_count`
    changes, so a reply event re-reads its parent.
59. **The atproto data model rejects floats.** Pear's `atdata` refuses
    non-integer numbers, which Slack objects can contain (attachments,
    unfurls). The connector writes them as decimal strings, the only change
    from Slack's shape. The test kit's fake pear checks neither this nor
    record key syntax; it should check both.
60. **Public channels staged as `"all"` over-grant to guests.** Slack guests
    see only the channels they are invited to, but a mapped guest becomes a
    reader of every public channel. Open: stage "all but guests", or never
    map guests (`suggestIdentities` maps them today). Deactivated users
    keep access while their mapping stands.
61. **Nothing mirrors channel metadata.** No connector writes a channel
    record, so apps cannot show channel names. Proposal: a
    `…slack.channel` record (rkey `self`) in each channel space holding
    `conversations.info`.
62. **Privacy is not in the channel id.** New private channels have `C…` ids;
    only `is_private` tells. A public channel made private has no reliable
    event, so the next access crawl corrects readers.
63. **`conversations.list` filters after paging.** A page can be empty and
    still have a cursor, and the last cursor is `""`.
64. **`pnpm install --offline` re-pins unrelated packages.** Adding a
    workspace package moved the app's workerd resolution; it had to be
    reverted by hand.

### Slack in the app, end to end (2026-12-17)

`e2e/tests/slack-connector.spec.ts` passes on the compose bed against a
fake Slack (`fake-slack`, OAuth pages, Web API and signed Events API
delivery): the admin saves the group's Slack app, installs it through
Slack's redirect, links a Slack user to a member, and that member reads the
public and private channels Slack lets them read; a private channel they
are not in stays closed; a message posted afterwards arrives as a signed
event. The reference connector's spec still passes beside it.

65. **Slack checks the Request URL before the workspace is connected.**
    `url_verification` arrives when the admin types the URL into the Slack
    app's settings, when there is no connection yet for pear to verify
    against. The app answers the challenge unverified (echoing it discloses
    nothing) and verifies every `event_callback`.
66. **The admin needs two URLs before saving the app.** The Connectors page
    shows the Events Request URL and the OAuth redirect URL first, since
    both go into the Slack app's settings before its credentials exist.
67. **The app knows no member's email,** so `suggestIdentities` cannot run
    and Slack users are linked by hand, as for the reference connector.
    Email matching needs pear to tell the group's admins its members'
    emails (or a verified-email record).
68. **Hosting a second connector repeats the first.** `slack.ts` and
    `reference.ts` in the app differ only in names and the webhook body; a
    small host helper in the SDK (bindings in, queue/cron/webhook handlers
    out) would remove that.
69. **Sandbox note:** the agent proxy's port changes when the container
    restarts, so image builds and the Playwright sandbox config read it
    from the environment.

### Member emails, thread replies and channel records (2026-12-17)

Resolves 58, 61 and 67. Settles 60 for now: guests cannot sign in to
Habitat, so they are out of scope.

70. **Members' emails are records in an org metadata space.** Pear had
    each email-domain member's verified email only in its own
    `member_emails` table. It now also writes a `network.habitat.member.email`
    record (key: member DID) to `network.habitat.metadata/self`. Pear
    creates that space on first use with an atgrp policy (admins and members
    read; only the group writes). The members space is left to atgrp. The
    record goes when the member leaves. Members who joined before this get
    theirs at their next sign-in. Members who did not come through an email
    domain have no record.
71. **Slack links users by email on its own.** Every sync, and Slack's
    `team_join`, runs `identities.match`. It reads the email records through
    the group session, matches Slack profile emails (case-insensitive,
    unique on both sides, no bots or deactivated users) and adds the
    matches to the mapping. A Slack user the admin already linked keeps
    that link. Unlinking a matched user by hand does not hold: the next sync
    matches them again. That needs a "never match" mark if it matters.
72. **Replies are a collection of their own.** `network.habitat.connector.slack.reply`
    (key: ts, `thread_ts` → parent) holds `conversations.replies`.
    A broadcast reply is in both `message` and `reply`, as Slack returns it
    from both. Each thread parent seen by a history crawl gets its own
    paged reply crawl (crawl state `replies:<channel>/<thread>`). A reply
    event re-reads that reply and its parent. A deleted parent's thread
    reads as `thread_not_found`, which removes its replies.
73. **The SDK's `forgetScope` now takes sub-scopes too** (`scope/...`), so
    removing a channel also drops its per-thread crawl state.
74. **A resync costs one `conversations.replies` call per thread.** That's
    fine for an org's own Slack app (Tier 3). It would not be under 53's
    limits for a distributed app.
75. **The channel is a `conversation` record** (key `self`), from
    `conversations.list` on a crawl and `conversations.info` after
    rename, archive, topic or purpose changes and membership changes
    (`num_members`). The collection is not named `channel`, because that
    NSID is the space type. Real Slack's list and info objects differ in a
    few fields; the fake returns the same object from both, so the record
    can change shape between a crawl and an event.

### Credential scopes (PR #1874, 2026-12-17)

Built on top of #1874 (merged into this branch); the design doc's "Source
credentials" status lists what moved. Findings 76–81 were written before
the code; 82 onward come from building it.

76. **The grant goes away.** A connector asks for
    `credential:<provider domain>?action=…` at sign-in. Each use is checked
    against the session's scope and the authorizer's live roles. The
    branch's `grant` method and grant-row checks in `proxy` and
    `verifyWebhook` are to be replaced, and its connect pages by consent.
77. **Provider IDs become domains.** `slack` → `slack.com`. A provider
    without a domain ID cannot be requested by an app, so the `fakechat`
    test provider needs one.
78. **Hosted connectors share the app's org session.** Credential checks
    follow whoever signed the org in last. A non-admin re-signing the org in
    would leave every connector without its credential. Decided: a
    connector declares the scopes it needs, tells the member when the
    narrowed grant falls short, and the app never replaces a working
    session with a narrower one.
79. **Integrations are outside consent.** Slack needs the org's own app
    saved first; the scopes design has no method for that, so the branch's
    `putIntegration` stays, gated on `manage`.
80. **The use methods are not in the PR.** `listConnections`, `proxy`,
    `getAccessToken` and `verifyWebhook` by scope are its phase 3. The
    branch's `proxy` and `verifyWebhook` are the nearest thing built.
81. **Credential scopes cannot go in a permission set yet,** so the app
    lists them directly in its scope, not in `authGroup`.

### Moving the connectors onto credential scopes (2026-12-17)

82. **The app picks its connectors by configuration.** Pear refuses a
    sign-in naming a provider it doesn't offer, and the reference
    connector's `fakechat.test` exists only with test providers. So the
    scopes the app asks for (and registers in its client metadata) come from
    `APP_CONNECTORS`: `slack` in production, `slack,reference` in the e2e
    bed. A deployment that lists a connector its pear lacks can't sign the
    group in at all.
83. **"Narrower" is decided per connector.** The app compares the old and
    new session's credential scopes against each connector's needed actions.
    A new session that runs every connector the old one ran replaces it,
    even if it is narrower elsewhere (fewer connections ticked, other
    scopes). The session-wide space scopes aren't compared: only an admin
    may authorize the group, and admins hold them.
84. **Keeping the old session overwrites the new one in the store.** The
    new session's tokens stay valid at pear until they expire, unused. The
    app doesn't revoke them yet; doing so needs a revoke that can't touch
    the session being kept.
85. **The previous session is read through the pending OAuth state.** The
    callback stores the new session before the app sees it, so the app
    reads the pending request's state (it names the group) and the group's
    current session before running the callback.
86. **The connection is chosen by listing.** After authorizing, the app
    lists the connections its session may use (with their allowed actions)
    and keeps the one a running connector already uses while it is still
    listed, otherwise the first. Picking among several is not on the page
    yet: the admin narrows at consent by unticking.
87. **Configuring connectors means being a group admin** in the app
    (`isGroupAdmin`), since the connectors run on the group's one session
    and only an admin authorizes it. Saving the Slack app additionally needs
    `manage` on `slack.com`, which pear checks.
88. **The e2e specs use a group of their own.** Authorizing replaces the
    group's session, which the shared org's other tests rely on, and the
    two specs would race each other's authorizations under `fullyParallel`.
89. **The e2e sandbox's pear image had a stale pear-pages build.** The
    consent page showed the credential scopes under "Other access" with no
    "Connected accounts" until the pages were rebuilt into the image. CI
    builds them fresh, so only a local test bed can hit this.
90. **Not covered end to end:** the kept-session path (an admin whose role
    policy lacks a provider). Its decision is unit-tested
    (`test/connectorCatalog.test.ts`); an e2e case needs a role policy edit
    in the test.

### GitHub (2026-12-17)

91. **Each org registers its own GitHub App,** as with Slack. A GitHub App
    has one webhook URL and one Setup URL, so a shared App would need one
    endpoint that routes every org's deliveries by installation id, and
    pear would need the App's private key as a preset rather than per org.
    Per-org Apps keep both on the group's own integration and URL.
92. **The App's slug is stored as a secret.** `putIntegration` has a client
    ID and secrets but no field for plain configuration, and Begin needs
    the slug to build `github.com/apps/<slug>/installations/new`. The slug
    is not secret; an integration `config` map would be the right home.
93. **Pear trusts the `installation_id` the Setup URL brings back.** GitHub
    sends it unsigned. Pear checks it with the App's JWT (GET
    `/app/installations/{id}` must answer, so it is the App's own
    installation), but an admin could hand over another installation of
    the same App. With an org's own App the only other installations are
    ones that org's admins made. A shared App would have to bind the
    installation to the state, through GitHub's OAuth-during-install flow.
94. **Repositories are relationspaces, teams memberspaces.** A team's
    readers are its members; a repository grants read to each team with
    access through a space relation, so team membership changes touch one
    space instead of every repository. This is the connectors' first use of
    relations (`setReadRelations` in the SDK). Pear's relationspace policy
    checks access at read time, so a member added to a team reads its
    repositories without the repositories being touched. Relation record
    keys are derived from the subject, so setting a subject's relation
    replaces its earlier one.
95. **Relations name only teams that already have a space.** Content work
    creates team spaces. Pear accepts a space relation whose subject space
    doesn't exist (it grants nothing until it does), but the connector keeps
    to spaces it made, and the fake pear flags any other. A new team
    triggers an access crawl once its space exists, so repositories pick up
    its relation then.
96. **Who reads a private repository, approximated:** organization owners,
    direct collaborators and teams with access. Outside collaborators added
    through a team are covered by the team. A base permission other than
    `none` makes every organization member a reader (staged by member id,
    not "all", so a mapped outside collaborator doesn't gain it). Enterprise
    `internal` visibility is treated as private. GitHub sends no webhook
    for a base permission change; the next sync picks it up.
97. **The App needs organization read permissions:** members (for owners,
    members and teams) and administration (for the base permission). Without
    them GitHub answers 403, which the client reads as the connection
    needing an admin.
98. **Identities match by public email only.** An installation token can't
    read members' private emails, so most GitHub users won't match and the
    admin links them by hand. Matching reads each member's profile (one
    request per member per sync), which costs rate limit on large orgs.
99. **A transferred issue is not followed.** GitHub answers the old
    repository's issue with a redirect to the new one, which `fetch`
    follows, so the record could be rewritten from the other repository.
    The connector should check `repository_url` (or refuse redirects in the
    client); not done yet.
100. **The repository crawl re-reads the org per private repository** (base
     permission, owners). Fine for small orgs; a per-sync cache would save
     requests on large ones.
101. **Each connector's space types go in two permission sets.** The group
     session creates and writes them (`authGroup`: action and manage), and
     members read them (`authMember`: read). Pear embeds these sets
     (`lexicons/atgrp.go`) to check sessions, so a new connector needs a pear
     release as well as the published sets. The e2e run caught both: the
     crawl was refused creating the space, then the explorer was refused
     reading it.
102. **Relation writes need manage on the space,** which the `authGroup`
     space permission already grants (manage update); the relation records'
     own collections need no scope.
103. **The e2e bed's network numbered a container onto caddy's fixed
     address** once the fake GitHub was added: Docker doesn't keep fixed
     addresses from the containers it numbers itself. The networks now
     number from the upper half of each subnet (`ip_range`).

## Google Drive (2026-12-17)

104. **`google.com` was taken,** by Gemini API keys, so Drive's provider is
     `drive.google.com`. Domains name providers well until one company has
     several; the subdomain names the product.
105. **Pear's proxy needs a single host,** and Drive's APIs span
     `www.googleapis.com` (Drive) and `admin.googleapis.com` (Directory).
     `www.googleapis.com` still serves the Directory API under
     `/admin/directory/v1`, so the provider uses that one host. If Google
     drops the old path, the proxy will need the app to name the host.
106. **The org registers its own Google OAuth client,** as an internal app
     in its Google Cloud project. That avoids Google's verification of the
     restricted `drive.readonly` scope, which a shared client would need.
     The token is one Workspace admin's, so the connector sees what that
     admin sees. Domain-wide delegation (a service account impersonating
     each user) would see everything, but it needs a super admin to grant
     it in the Admin console, and pear has no service-account provider. Not
     done.
107. **Scopes:** `openid email` (who the admin is, and their domain), plus
     `drive.readonly`, `admin.directory.group.member.readonly` (group
     members) and `admin.directory.user.readonly` (the domain's users, to
     link to members). The two Directory scopes need the admin to be a
     Workspace admin. A regular user's connection is refused with 403
     there, which reads as "the connection needs an admin".
108. **The admin's ID token isn't verified.** Pear reads it straight from
     Google's token endpoint over TLS, which is how OpenID Connect allows
     a confidential client to trust it.
109. **One space per folder; a file joins its folder's space only when its
     permission ids are exactly the folder's.** Drive gives a grantee the
     same permission id wherever it appears, so equal id sets mean equal
     readers. A file shared more widely, or more narrowly (in a
     limited-access folder), or whose folder isn't mirrored (a file shared
     with the admin out of someone else's folder), gets its own space.
     Moving a file deletes its record from the old space. A content worker
     decides where a file goes from the folder's ids it recorded, so
     content work reads sharing too (ids only: it still sets no readers).
110. **Inheritance is a space relation, used only when it's safe.** A space
     relates to its parent's space when every permission on the parent is
     also on the item. That holds for ordinary Drive inheritance. It fails
     for a limited-access folder (`inheritedPermissionsDisabled`), which
     gets no parent relation. The remaining permissions add user relations
     (by email), relations to group memberspaces, and, for a share with the
     org's domain or with anyone, a relation to the org's metadata space.
     Every member reads that space, so this is "all members" without
     listing them. A share with another domain adds nobody. The handler
     tests check each mirrored space's effective readers against the fake's
     own answer for every member, and mutation checks confirmed they catch
     a dropped equality check, an unconditional parent relation and a
     missed "anyone".
111. **Google groups are memberspaces keyed by the group's id,** not its
     email: an skey is a record key, and `@` and `'` aren't allowed. The
     connector learns a group from a permission (by email), so its access
     work asks content work to create the group's space and waits.
     Content work then applies the waiting items again. Groups no longer
     shared with anything are kept until the Directory API says they're
     gone. Nested groups are flattened (`includeDerivedMembership`).
112. **No webhooks: the changes feed is polled.** Drive's push channels
     (`changes.watch`) expire within a week and need renewing, and they
     only say "something changed", so the connector would read the feed
     anyway. The app polls every five minutes on a second cron, and an
     admin can press "Sync now". The first poll only records where the
     feed starts: the full crawl covers what came before. A group's
     membership changes aren't in the feed (no file changed); the 30-minute
     sync picks them up.
113. **The changes feed is assumed to list a folder's descendants when the
     folder's sharing changes,** since their permission ids change. If it
     doesn't, descendants with their own spaces keep stale readers until
     the next full crawl. The fake models it the assumed way.
114. **Domain and anyone shares are seen only on items the admin can
     already see.** `corpora=allDrives` lists what is owned by, shared with,
     or in a shared drive of the admin. A file shared with the whole domain
     but never opened by the admin isn't listed; `corpora=domain` would
     list it. Not done.
115. **Identities are emails.** A member's verified email maps them
     directly. There's no need to list Google users to match, and an email
     two members claim maps neither. A user's email can change (renames in
     Workspace); the stable `permissionId` would be a better key, but
     permissions only carry it alongside the email for users who have one.
116. **Each connector's permission entries grew the group's token until
     requests failed.** Pear's access tokens are stateless JWTs that carry
     the granted scopes. A group session's scopes were the authorizer's
     roles intersected with the request, written out one operation per
     scope, so `include:network.habitat.authGroup` alone became 138 scopes
     (12.7 KB). With Drive's entries, first the authorize redirect passed
     the 16 KB URL limit, then the `Authorization` header passed Caddy's
     limit (431 on every call); Cloudflare's limits are similar. Fixed in
     pear:
     - The authorize redirect no longer echoes `scope`; the token response
       carries it.
     - `AuthorizeGroupScopes` keeps a requested scope as written when the
       authorizer holds all of its space and credential operations in the
       group's own spaces and pear offers every part to sessions. Only a
       scope held in part is expanded. An admin's token is now as short as
       the request, however many connectors there are.
     This grants nothing more: every use of a group session's token
     (writes, space create and delete, policies, RPCs, credential use)
     intersects it with the authorizer's live roles. One change in
     behavior: a kept `include:` expands from the lexicons pear bundles at
     each request, so a set that gains a space type after a deploy covers
     it in existing sessions too, still bounded by live roles.
117. **The metadata space existed only once a member's email was
     recorded.** Drive relates a domain-shared file's space to the
     metadata space ("every member reads"), so in a group whose members
     signed in through their PDS, the relation pointed at nothing and no
     member could read the file. Pear now creates the metadata space
     when it creates the group, unlisted like the members space. Groups
     made earlier still get it when the first email is recorded; a
     backfill would close that gap for them.
118. **The pear provider adds `admin.directory.user.readonly`** so the
     connectors page can list the domain's users for linking (finding
     107).

### Credential providers and clients (PR #1880)

119. **The connectors moved onto #1880's providers and clients.** An
     org's own OAuth client is now a `credential_clients` row that pear
     keeps, and Habitat's own client for each app comes from pear's flags.
     Integrations, presets and grant rows are gone. The connectors page no
     longer takes client IDs or secrets: #1880's design keeps secrets off
     apps, so the "save your Slack app / GitHub App / Google client" forms
     are gone. The page now asks pear (`listProviders`, `orgAvailable`)
     whether a client exists. Until pear's client page is built, an org can
     only connect through Habitat's clients. In the e2e bed, those clients
     are the fakes' apps, passed to pear and the fakes from one set of
     values in `harness/pear.ts`; the GitHub App's key is generated per
     run.
120. **GitHub connects two ways, so the connect option depends on who
     connects.** The org installs a GitHub App (a redirect, needing the
     App's client), while a member connects a personal token (a form,
     needing no client). #1880 had GitHub as a token form only. The store
     now answers `MemberConnectOptionFor` and `ConnectOptionFor`
     separately. `listProviders` reports both: `connect`/`available` for a
     member and `orgConnect`/`orgAvailable` for the org. A member's form on
     a provider that also has a redirect records no client, so a personal
     token doesn't pin the org's GitHub App client (deleting that client
     would otherwise fail as in use).
121. **With Habitat's shared app, webhooks have nowhere per-org to go.**
     A vendor app has one webhook or Request URL. The connectors' webhook
     routes are per group (`/connectors/<source>/webhook/<group DID>`),
     which only works for an org's own app. With Habitat's shared Slack
     app or GitHub App, the URL is fixed and every org's events arrive
     there. Something must route them by Slack `team_id` or GitHub
     `installation.id` to the group whose connection has that account, and
     verify them with Habitat's signing secret. The e2e bed sidesteps this,
     because each fake's event URL is set per test. Done: see 131–133.
122. **#1880's providers list their MCP host beside the API host**, and the
     proxy refused any provider with more than one host. Slack and GitHub
     broke as a result. `proxy` now takes an optional `host`, which must be
     one of the provider's hosts and not a wildcard. Without one, the
     request goes to the provider's first host, its API.
123. **Consent shows a provider's name, not its ID.** The e2e harness
     finds a provider's entry by name now.
124. **The app's member sign-in asked for `putIntegration` and
     `listIntegrations`**, which no longer exist. `authMember` now asks for
     `listProviders` and `listConnections` instead.

### Notion (members sign in)

125. **Notion's API never says who can read a page.** There are no
     permissions on a page and no sharing list. A public integration's
     OAuth token reaches what its member picked in Notion's page picker,
     plus those pages' children, and nothing else. So the connector reads
     each member's view through their own connection: a page's readers are
     the members whose views reach it. This is narrower than Notion's own
     access, because a member reads in Habitat only what they chose to
     share with Habitat's integration. It is never wider.
126. **#1880 let only pear's own gateways use a member's connection.** A
     member now opts in, on pear's connection page or later with
     `setShared`, to let the org's connectors read with it. That use is
     `proxy` only, never token export, and needs an org session whose
     scope and live roles allow it. Unsharing, leaving the org or
     disconnecting stops it at the next call.
127. **Consent dropped a credential scope with no org connection to pick.**
     Notion could never be granted before members shared their accounts. A
     shareable provider's scope is now kept as the roles hold it, and
     consent says the members' own accounts serve it.
128. **Members connect on pear's connection page**, which needed the pear
     session from the session and connection page design. Both are built
     now, apart from the client page. The app only links to the page: no
     secret or vendor redirect passes through it.
129. **Pages are grouped by reader set**, one relationspace per set, keyed
     by a hash of the readers. A page whose readers change moves spaces,
     and a set nobody holds anymore loses its space. Many members with
     overlapping views can make many small spaces. A space per top-level
     shared page, with per-page exceptions as Drive has, may be better
     once real workspaces show their shape.
130. **The connector re-reads every member's view on each sync.** It only
     refetches pages whose edit time or readers changed. Notion's
     webhooks are configured per integration in Notion's own UI, so
     polling is the only option for Habitat's shared integration.
     Notion's search is also not a full inventory: it leaves out linked
     duplicate databases.

### Webhooks of Habitat's shared apps

131. **Habitat's Slack app and GitHub App post to one URL each**:
     `/connectors/slack/webhook` and `/connectors/github/webhook`. The
     app routes each event by the account it names (Slack's `team_id`,
     GitHub's `installation.id`) to the groups whose connection holds that
     account. An org's own app keeps its per-group URL. Pear's `listUsable`
     tells the app each connection's `webhookAccount` and whether it is
     `habitatApp`. The connector registry keeps an account → groups index,
     set when the connector starts and refreshed at each periodic crawl, so
     a group that was already running gets its route at its next crawl.
132. **A signature alone no longer says whose event it is.** Habitat's app
     signs every org's events with one secret, so any group's connection
     would have verified any workspace's event. Slack's and GitHub's
     verifiers now also require the event's account to be the
     connection's own, for org-owned apps too. GitHub's `ping` and Slack's
     `url_verification` name no account and are answered before
     verification, as before.
133. **The shared URL answers 200 to events for no connected group**, and
     drops them. A source turns off an app's webhooks after enough failed
     deliveries, which would cut off every org. It answers 401 only when
     no candidate group's connection verifies the event, and 503 (so the
     source retries) when verification was unavailable and nothing was
     delivered. Not handled: Slack Enterprise Grid org-wide installs,
     whose events can name a different `team_id` than the installing
     workspace; they would need routing by `enterprise_id` or
     `authorizations[]`.

### Connectors simplification review

134. **Pear's credential store now checks a webhook is about the
     connection's own account.** Providers declare `WebhookEventAccount`
     (how to read the account from an event) next to `WebhookAccount`; a
     provider that sets only one is refused when the registry is built,
     so it cannot accept every org's events. `VerifyWebhook` refuses with
     `ErrInvalidSignature`, audited as denied with `wrong_account`, when
     the signature verifies but the event names no account, the
     connection has none, or they differ. Slack and GitHub moved their
     in-verifier account checks into the store. Not changed: webhook
     intake stays in the app (Ruling 1). Pear-side intake needs an
     app-to-pear trust path, since pear can verify only for a caller
     holding a group session. Slack Enterprise Grid org-wide installs
     are still not routed (see 133).
135. **Verified webhooks no longer write one audit row each.** An OK
     `verify` event from an internal consumer is buffered and flushed
     with the other OK events. Denied verifications are still written at
     once. Shared-app volume was the reason pear-side intake was
     proposed; this fixes it where it was.
136. **A connector starts even when refreshing its webhook account
     fails.** The connector host (`refreshWebhookAccount` in
     `typescript/apps/app/src/server/connectors/host.ts`) logs
     `refreshing the webhook account failed` and still enqueues the first
     crawl, so pear being unreachable at start no longer leaves the
     group without one. The route is then set at the next periodic
     crawl.
137. **A group that ran before shared routing is delivered, not
     dropped.** The account → groups index moved into `WebhookAccounts`
     over the registry's SQL. When a shared webhook finds no route for
     an account, it once asks each group that was never asked to refresh
     its account and reads the index again. A failed backfill is logged
     and the answer is still 200. Such a webhook is not verified yet,
     so what it can cause is bounded: the registry hands out the groups
     to ask (`claimWebhookBackfill`), at most 20 per webhook
     (`BACKFILL_MAX_GROUPS`), and each group at most once per 10 minutes
     (`BACKFILL_COOLDOWN_MS`), marked as tried in the same call, whether
     or not its account could then be read. The long cron still asks
     every group. Not handled: a group whose refresh keeps failing stays
     unrouted until pear answers.
138. **The proxy can return a binary response.** The lexicon adds
     `responseEncoding` (`text` default, or `base64`) to the proxy input
     and `encoding` to its output; other values are a 400. The output's
     `encoding` is required in the lexicon, so a third party validating
     answers against it would fail against an older pear, which sends
     none; the SDK tolerates its absence and reads the body as text. The SDK's
     `binary` request option sends it and `sourceFetch` decodes the
     bytes. Not done: Drive does not yet download binary file content
     through it, so Drive still mirrors text it can read. The 5 MiB
     proxy cap stands, so a larger file is refused as before.
139. **The connectors share one SDK and one app definition.** Removed
     the OAuth standalone mode nothing used (`oauth.ts`,
     `oauth-group.ts`, the registry's OAuth state; the
     `connector_oauth_state` table is not dropped, and the SDK's
     `@atproto/oauth-client`, `@atproto/jwk-jose` and `internal`
     workspace dependencies are now unused in its `package.json`). Added an SDK
     records module and an identities module (publish, set, match,
     access; an identity source ID that is not a valid record key is
     published under an escaped key, and Slack's and GitHub's existing
     keys are unchanged). The app has one `hostConnector` definition
     that produces each connector's queue, webhook, cron and start
     logic. The three source connector server-function bodies and pages
     share `connectorShared.ts` and `SourceConnectorCard`. Server
     functions stay one file per connector (Ruling 2). No record, space
     type, collection, queue or binding name changed. The full e2e suite
     (31 specs) passed after each of Tasks 8–11.
140. **Notion syncs in bounded steps, and at once when a member changes
     what they share.** A sync is now `sync`, then one `sync.list` per
     member connection and search page, then one `sync.settle`; a
     superseded sync writes nothing, and its bookkeeping is cleared. A
     group state lease makes one settle run at a time, and a settle that
     finds it held is retried by the queue in 30 s. `setMyNotionShared`
     enqueues a sync after pear accepts the change.
     Each call to the group's state is a subrequest to its Durable
     Object, and an invocation may make 10,000: a settle made about
     seven per page, so past some 1,400 pages none settled. Now a search
     page's findings are recorded in one call (`rememberAll`), the
     settle reads them in one and makes three calls per page it writes
     and none per unchanged page (`GroupState.batch`), and a sync's rows
     are under one scope (`sync/<id>`), forgotten in one call. A sync
     the earlier code left running is over (started syncs are now in
     the scope `syncs.2`); the next settle clears its rows.
     The host's poll enqueues `syncPoll()`, which does not supersede a
     sync that made a step in the last 15 minutes (`SYNC_FRESH_MS`); a
     share change, "Sync now" and a start (`syncStart()`) still do. The
     settle lease lasts 2 minutes (`SETTLE_LEASE_MS`) and its holder
     extends it before each page it writes and each removal, so a settle
     that died holds the others up for 2 minutes at most. Remaining:
     - if `releaseLease` fails, it is logged and the next settle waits
       out the 2 minute lease;
     - a waiting settle is dead-lettered after 10 refusals, and a later
       poll covers it;
     - a sync whose message was lost (say, its settle dead-lettered) is
       replaced by a poll only 15 minutes after its last step;
     - the settle is still one queue message: it reads what the sync
       found in one state call and must finish within one invocation.

## Gong (2026-12-23)

Design: `docs/superpowers/specs/2026-12-22-gong-connector-design.md`.

### Before a deploy

141. **Pear is deployed before the app.** It now answers a group session it
     refuses with `NotAuthorized`, where it said `SpaceNotFound`. The
     connector takes `SpaceNotFound` as "make the space again", so with an
     older pear it does that, and writes the space's records again, whenever
     it is refused. The space types and permission sets are new too, and a
     group session gets them only from a pear that has them (101).
142. **The Worker needs a paid Cloudflare plan.** A tick makes one to a few
     thousand calls to pear and its Durable Object, near the default limit of
     10,000 subrequests with full pages, so `limits.subrequests` is 50,000. A
     free plan allows 50. The limit holds for every invocation of the app.
143. **Four queues have to exist:** `connector-gong-access`,
     `connector-gong-content`, and the `-dlq` of each. `APP_CONNECTORS` lists
     only Slack in `wrangler.jsonc`: Gong stays off until a deployment adds
     `gong`. Pear needs Habitat's Gong client
     (`HABITAT_CREDENTIAL_GONG_CLIENT_ID` and `_SECRET`), registered at Gong
     with every scope of pear's `gong.io` provider.

### Not tested against a real Gong account

144. **Everything ran against a fake written from Gong's API reference.** What
     the reference leaves open, and what the connector does either way:
     - whether scorecards refuse a date after today: then it asks again up to
       today at UTC-12, and tries the longer range again after 30 days;
     - whether coaching refuses a deactivated manager: after refusals on 5
       days the month is taken as read;
     - the company's time zone: listings by day ask for a day more on both
       sides;
     - the real size of pages with content, and so how often the 5 MB of
       pear's proxy is passed. Then it asks in smaller parts, and a single
       call or transcript above it is left without that content;
     - whether permission profiles say what Gong's own pages allow. Compare a
       few people's calls in both before a company relies on it.
145. **How long changes take was calculated or simulated.** At 200 users: about
     an hour for a profile or manager, 4 hours for a call of the last month made
     private, a day for an older one, 1 to 2 days for a scorecard hidden on
     an old call. At 2,000 users, with 200 calls each a year: 2 to 3 hours,
     16 hours, 7 days, and 5 to 6 days, or 41 if every call is scored. The
     design has the whole table. **decision**: the scorecards' delay is
     accepted; a larger share of requests shortens it.

### From building it

146. **Computing readers needs doubt to count as "no".** Gong says nothing of
     who can open a call, so a profile read while someone moves between two,
     a level with an unknown name, or a privacy flag that is not exactly
     `false` each had to close something. People shown less than in Gong:
     those a call was shared with by hand, and those with `account` access.
147. **Changing who reads and adding records race.** A record written while a
     space's older readers were still applied would be read by someone who
     had just lost access. So nothing new goes into such a space until pear
     has the new readers. Removals are never held.
148. **A share per kind of data, not one allowance.** With one, a first sync
     or a large company's tasks would leave none for privacy checks. A pass
     that costs more than its share has to be spread over the day, or nothing
     is seen between its last request and midnight.
149. **One record pear always refuses must not hold up the rest.** The
     connector leaves out a record only when pear's message begins with
     `invalid record: ` or `writes[<n>]: invalid record: `. Go tests pin that
     wording, and the e2e spec puts a call with `{"$link": 1}` through the
     real pear beside a good one. Any other failure is tried again, as it may
     pass: leaving the record out would lose it.
150. **NUL characters are taken out of every connector's records.** Pear
     stores records as Postgres JSONB. Postgres 16 refuses `\u0000` in a
     string or a key ("unsupported Unicode escape sequence"), so pear would
     fail the same page each time. `toRecordValue` in the SDK removes them.
151. **Gong's ids are 64-bit numbers in scorecards and tasks,** too large for
     a JavaScript number. They are made strings in the text of the answer,
     before it is parsed.

### End to end

152. **The e2e spec** (`e2e/tests/gong-connector.spec.ts`) has a manager, a
     rep and an outsider sign in: the rep reads both their calls and the
     transcript, the manager the open one, the outsider neither, and the
     manager loses the open call once it is made private.
153. **CPU time of a tick is not known for a large company.** The Worker's
     logs in the test bed give only a queue message's duration: 40 s for a
     first tick, nearly all of it waiting. The whole workerd process, which
     also served three browsers, used about 6 s of CPU meanwhile, for a
     company of three calls. The limit is 30 s an invocation. Watch it in
     Cloudflare's dashboard for the first company: full pages of 100 calls
     cost more.

### Next

154. **Gong's audit log could shorten the delays at large companies.**
     `GET /v2/logs?logType=UserActivityLog` gives 300 entries a request, with
     "audited actions users took, such as sharing a call or changing
     permissions". Pear's provider already asks for its scope,
     `api:logs:read`. Read once an hour, it could name the calls to ask for by
     id and make the pass over users due at once, for a few dozen requests a
     day: about an hour instead of the 16 hours and 7 days of 145, for what is
     logged. Gong says that not every action is audited, and does not list
     which are, so the sweeps stay. Look at a real log first, after doing each
     of these in Gong:
     - making a call private, and open again: is it logged, and does
       `logRecord` hold the call's id? The reference gives the fields of other
       log types only, where it is `call_id`. Without the id it is no use for
       calls;
     - deleting a call, and hiding or deleting a scorecard;
     - moving someone to another profile, changing a profile, changing a
       manager, deactivating a user;
     - how soon an entry appears after the action, and how many entries a day
       a large company has: at 300 a request they must fit in the day's
       requests.

## Salesforce (2026-12-23)

Design: `docs/superpowers/specs/2026-12-22-salesforce-connector-design.md`.

Each entry says how it is known: **verified** (in Salesforce's documentation,
or by a test against the real pear), **measured with a fake** (a fake
Salesforce and a fake clock), or **to be checked on a real org**. Nothing here
ran against a real Salesforce org.

### Before a deploy of Salesforce

155. **Pear is deployed before the app** (verified). The connector takes
     `NotAuthorized` as "change nothing" (141). An older pear answers a
     session it refuses as if no member shared anything, and then every
     mirrored record would go. The space type and permission sets are new
     too, and only the new pear's connection page takes `login_host`, which
     sandboxes need.
156. **What an operator does, in this order:**
     - At Salesforce, make an External Client App, or a Connected App: the
       OAuth web server flow with PKCE, pear's
       `https://<pear>/oauth/credential-callback` as callback URL, and the
       scopes `api`, `refresh_token` and `openid`.
     - Deploy pear with that app's consumer key and secret:
       `HABITAT_CREDENTIAL_SALESFORCE_CLIENT_ID` and
       `HABITAT_CREDENTIAL_SALESFORCE_CLIENT_SECRET`. Without them only orgs
       with a client of their own can connect. `HABITAT_SALESFORCE_HOST`
       stays unset; it is for test beds.
     - At Cloudflare, create four queues: `connector-salesforce-access`,
       `connector-salesforce-content`, and the `-dlq` of each. As far as we
       know `wrangler deploy` fails if a queue it consumes does not exist,
       whatever `APP_CONNECTORS` says. Then every deploy of the app is
       blocked until they are there (not tested). The paid plan of 142 is
       needed here too.
     - Deploy the app.
     - Add `salesforce` to `APP_CONNECTORS`, which lists only Slack in
       `wrangler.jsonc`. If it is listed while pear lacks the provider, no
       group can sign in for any connector (82).
     - The admin of each org authorizes the connectors again: the session
       they gave before does not cover Salesforce.

     Taking `salesforce` out of `APP_CONNECTORS` again hides the page, but does
     not stop the mirror.

157. **What each customer does** (to be checked on a real org): an admin
     installs Habitat's app in their Salesforce, as since September 2025
     members may not use an app nobody installed. Members' profiles need "API
     Enabled".

### To be checked on a real org

158. **Events of calendars shared with "Hide Details": settle this before the
     first customer.** It is the one gap that could be a leak. Salesforce can
     share a calendar so that others see when someone is busy, but not with
     what. Does the API mask such events for each person? If it does, a copy
     fetched through someone who sees the details could show them to someone
     who does not. `IsPrivate = false` does not cover it. Until it is known, an
     org can leave out Event.
159. **Roll-up fields are assumed to have `calculated: true`,** as formulas
     do. The documentation says it only of formulas. If it is wrong they are
     mirrored; but Salesforce computes them alike for everyone, so nothing
     leaks.
160. **Custom and rare objects may have fields whose value depends on who
     asks,** beyond the names we leave out. One copy is shared by everyone
     with the same fields, so such a value would be shown to others. Look at
     the fields of an object stored as `record` before a company relies on
     it. `CollaborationGroup` and `ForecastingItem` are not offered for this
     reason.
161. **External users can be shown `#N/A` in place of a name.** That is not
     handled: a copy fetched through such a user could give it to others with
     the same fields.
162. **Whether private events are masked over the API is not documented.** So
     they are not mirrored at all.
163. **Which codes mean "no access" comes from excerpts found by search,** not
     from pages we could read whole. Only a code on that list takes readers
     away, once a describe confirms it; any other error keeps them for the 24
     hours. A missing code costs a delay, a wrong one a member's view of that
     object.
164. **`API_DISABLED_FOR_ORG` is taken as one person's trouble:** as far as we
     know Salesforce also gives it to a single user without "API Enabled". The
     page then tells that member to ask for the permission. If a whole org is
     switched off, everyone's view is empty after about 5 to 20 minutes: at the
     second refusal that comes 5 minutes or more after the first. That it comes
     as HTTP 403 is assumed too.
165. **Pages are assumed to come in the order of their ids,** compared letter
     by letter. Every page is checked, and one out of order fails the listing
     and removes nobody. Ids that differ only by case are what to look at: does
     `ORDER BY Id` put them in our order, and does `Id >` compare them the same
     way? If real orgs do otherwise, nothing would be listed at all, so this is
     the first thing to look at after the calendars.
166. **How large real describes are was not measured.** Those of Account,
     Opportunity and Case are the ones to look at. Pear passes on at most 5
     MB. Above that the connector asks in halves, which costs more calls, and a
     single describe above it fails.
167. **"The last 12 months" of tasks and events begins at midnight in the
     caller's time zone,** we think. Then two members may differ for a day at
     the far end.
168. **Whether large orgs answer in time.** Three queries may end in
     `QUERY_TIMEOUT`: the one for changed records (if it does, try
     `SystemModstamp >= t AND` in front of its `OR`), `COUNT()`, and a listing
     for someone with complex sharing. Such a member is told which objects
     cannot be read.
169. **The length of a URL inside a Composite body.** A query with 400 ids is
     about 11,000 characters. The documented limit is 16,384 bytes for the URI
     of a request; that it holds inside a body too is assumed.
170. **Some objects can only be queried with a filter,** such as `Vote` and
     `KnowledgeArticleVersion`. They can be chosen, and then fail for everyone
     with Salesforce's code on the page.
171. **Changes that may not move `SystemModstamp`:** merges, archived tasks,
     recalculated values. If one does not, the copy stays old for good, or
     until the record is edited, as the stamp is all that says it is old.
172. **Fields of User under Enhanced Personal Information Management:** whether
     describe leaves them out for those who may not see them, or only the
     values are hidden.
173. **What a collections fetch gives** for person accounts, state and country
     picklists, compound addresses and geolocation.
174. **Whether an ordinary member can read `Organization`,** which gives the
     org's name and whether it is a sandbox, and whether userinfo answers on
     the instance's own host.
175. **A sixth approval of the app by one user is reported to revoke the
     oldest.** Someone who connects one Salesforce user to several Habitat
     orgs, or again and again, would lose the first ones.
176. **That a Composite request counts as one call.** It is documented (see
     below), but every estimate rests on it. Watch `Sforce-Limit-Info`.

### From building it

177. **The day's use of calls comes with every REST answer** (verified in the
     documentation), in `Sforce-Limit-Info: api-usage=used/limit`. `/limits`
     needs "View Setup and Configuration", which most members lack.
178. **One Composite request with five queries counts as one call** (verified
     in the documentation). So five listings share a call, and an object far
     larger than the others makes a round slower than its records alone
     would.
179. **A round's calls follow the design's formula within 5%, or 8% when the
     records are spread unevenly; its hours do not always** (measured with a fake: 50 connections, 30 objects, a million
     records). Estimates of 4.3 and 6.8 hours became 4.0 to 5.9 and 6.1 to 8.0
     hours. The design has the table.
180. **A load must not take the calls from the listings** (measured with a
     fake). What people read lasts 24 hours from when they last listed it.
     With one allowance for both, the first load of a large choice used up the
     day, readers ran out, and it never ended. With listings first, loads whose
     rounds are estimated at 9 to 12 hours end after 52 to 85 hours and nobody
     loses anything.
181. **Polls can cost more than the design guessed** (measured with a fake: 50
     connections, 30 objects): 6 calls when nothing changed, 336 with edits in
     every object. That would be 32,000 a day, not 10,000. So they are spaced
     out up to an hour while a round needs calls.
182. **An org with more edits than the share can fetch never ends its first
     load,** and the page does not say so. By calculation that is about a
     million edits a day at a limit of 15,000 calls.
183. **"24 hours" needs a clock of its own** (measured with a fake). By plain
     time, an outage of Habitat would empty everyone's view, and an org always
     near its limit would keep lost access readable for good. The clock counts
     running time, and stands still at 90% use for 24 hours in all. An org that
     is always busy loses such access after 47 hours, one with 30 free minutes
     every 12 hours after 49; the bound is about 72.
184. **Put before leave, not delete before put.** With the design's first
     order, a put that failed took a record from people who may read it.
     Changing readers and writing records still race as in 147, so a space
     takes nothing new while its readers wait to be applied.
185. **CPU time was measured in Node only.** 150 calls of 4 MB of records took
     26 to 29 s, and a Worker has 30. So a tick stops after 200 MB, which by
     that rate is about 10 s. Watch it in Cloudflare's dashboard for the first
     company with wide records.
186. **Pear's message for a refused record could replace some probing.** The
     connector finds the bad record of a batch by halving it; pear names it
     (`writes[<n>]: invalid record`, 149). Not changed.
187. **A fetch could take more records.** Up to 2,000 for each are documented,
     and we ask for 200. Worth a measurement: it could make first loads much
     shorter, unless size is what limits them.
188. **Pausing a consumer in pear needs an answer of its own.** Nothing sets a
     pause yet (`denyPaused`). A paused connector would be told that each
     connection is denied, take them all for ended, and empty everyone's view
     within 10 minutes. Whoever builds pausing must have pear answer something
     that the connector takes as "change nothing", as it does `NotAuthorized`.

### End to end, Salesforce

189. **The e2e spec** (`e2e/tests/salesforce-connector.spec.ts`) has two
     members sign in: both read one deal, one of them without its amount, and
     the other deal only once it is shared with them; one stops sharing and
     reads nothing. Then the admin removes an object, and mirrors another org
     where an account has the id of one mirrored before. Both ask first, and
     Cancel sends nothing.
190. **After a member connects, up to five minutes pass before their Salesforce
     org is offered to the admin:** nothing starts a tick when they come back
     from pear, only the cron. The page says so. The test bed runs no crons, so
     the spec calls the Worker's `/cdn-cgi/handler/scheduled`, which only
     `vite preview` and `wrangler dev` serve.
191. **"Sync now" right after an edit does not finish the edit.** The poll finds
     it, but who reads a version is asked only once its stamp is 10 seconds
     old, as an edit in the same second would have the same stamp. The next
     cron does that, so the edit shows up to five minutes later. Found by the
     e2e run, where no cron came; the spec now runs it.
