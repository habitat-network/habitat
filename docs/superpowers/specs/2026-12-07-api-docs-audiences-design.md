# api-docs: restructure around three audiences

## Intent

The docs in `api-docs/` read as vague because every page addresses three
readers at once. Restructure so each reader is served on purpose:

- **Evaluators** (enterprises deciding whether to adopt Habitat) learn what
  Habitat gives an organization. They should understand the affordances
  atproto grants (ownership, portability, cross-org sharing, one identity and
  permission model across apps) without learning atproto vocabulary.
- **Builders** get concrete guidance. Two kinds: a SaaS team building a
  product for many organizations, and an internal developer building for
  their own organization.
- **Protocol readers** (people who know atproto) see how each Habitat concept
  maps to an atproto or Atmosphere Groups concept, and where Habitat extends
  it.

Pages re-explain what is needed to understand Habitat and link out for the
rest: atproto docs (https://atproto.com/docs), Atmosphere Groups
(https://www.atmospheregroups.org/), and the RFCs and standards in use.

## Goals

- A reader can tell within the landing page which path is theirs.
- An evaluator can read their whole path without meeting unexplained atproto
  terms (DID, PDS, Lexicon, NSID, repo, XRPC).
- Every concept page states its atproto / Atmosphere Groups equivalent and
  links the governing spec.
- Builders are prompted to think about data modeling early, with one clear
  rule and a worked example (below).
- The Habitat-versus-atproto positioning is stated once, plainly (below).

## Non-goals

- Changing the generated HTTP reference (`docs/api`, `sidebars.ts`
  `hiddenGroups`) or any lexicon or server code.
- Documenting unshipped features. Where the docs today mark something as
  preview or not yet implemented, keep that marking.
- A visual redesign of the site.

## Anti-goals

- The same concept explained in full in two places. If two pages need it, one
  owns it and the other links.
- Evaluator pages that are marketing copy with no substance; they should say
  concretely what the organization gets and what it costs to adopt.
- Protocol tabs that just say "this uses atproto". Each must name the
  specific concept and link the specific spec section.

## Approaches considered

- **A. Three synced tabs (Evaluate / Build / Protocol) on every concept
  page.** One place per concept answers all three readers; but long tabbed
  sections work poorly with the table of contents and evaluators get
  fragments instead of a narrative.
- **B. Three sidebar sections, no tabs.** Cleanest paths, but each concept is
  explained three times and the copies drift.
- **C. Tabs for Build and Protocol on concept pages; evaluator content on a
  few standalone pages.** Chosen by the user. Evaluators get a short
  jargon-free narrative; the two technical audiences share concept pages and
  pick their view once.

## Design

### Site structure (sidebar)

1. **What is Habitat?** (`habitat.mdx`) becomes the router: two or three
   sentences on what Habitat is, then three entry cards: Evaluate, Build,
   Protocol. The Build and Protocol cards link into Concepts with the tab
   preselected by query string.
2. **Evaluate** (new category, standalone pages, no atproto vocabulary
   beyond one "built on an open protocol" explanation with a link):
   - *Why Habitat*: the affordances for an organization. Absorbs the "Why
     Habitat is built this way" section of `architecture.mdx`.
   - *How it works*: the Organizational Data Server in plain terms, the
     diagram from `architecture.mdx`, cross-org sharing.
   - *Adopting Habitat*: sign-in options; the three hosting options that
     exist today (confirmed by the user): fully managed, managed in your
     own cloud, and self-hosted (link `self-hosting.mdx`); how apps get
     approved by an admin; what happens to data when an app or member
     leaves (derive from code; omit anything the code does not clearly
     support). "Cost" means engineering effort to adopt. No pricing.
     Wherever hosting options are listed elsewhere (the old
     `architecture.mdx` text says only "self-hosted or managed"), use the
     same three.
3. **Build**
   - Quickstart, Application development overview (existing).
   - A short page or section distinguishing the two builder kinds (SaaS
     team: multi-org, app approval per org, own lexicon namespace; internal
     developer: one org, can lean on org-owned records and existing
     groups) and pointing each at the guides that matter to them.
   - Guides (existing, untabbed, builder-only).
   - Use cases: the three `build/*.mdx` pages stay here, unchanged in
     substance. They are written for builders today (how-to tasks,
     getting-started steps) and `internal-tools.mdx` is the natural entry
     for the internal developer. Evaluate pages link to them rather than
     absorbing them. [my call]
4. **Concepts** (tabbed, see below).
5. **Protocol**
   - *Habitat for atproto developers* (new): the positioning and a mapping
     table (below), plus a list of every standard Habitat relies on with
     links.
   - Self-hosting.
   - `architecture.mdx` does not survive as a separate page: its content
     becomes *How it works* and *Why Habitat* under Evaluate.
     Protocol-level architecture lives in the mapping page; no
     new protocol architecture content is in scope. [my call]
6. **HTTP Reference** (unchanged).

### Concept pages

Applies to identity, groups & roles, permissions, data model, sync, search &
context. Each page:

1. Opens with an untabbed plain-language summary (a paragraph or two) that
   any of the three readers can follow.
2. Then one Docusaurus `Tabs` block with `groupId="audience"` and
   `queryString="audience"`, values `build` and `protocol`, default `build`:
   - **Build**: how to use and model with this concept, the decisions the
     developer has to make, links to the relevant guides and reference
     endpoints.
   - **Protocol**: the atproto / Atmosphere Groups concept this implements,
     what Habitat adds or constrains, and links to the specific spec
     sections.
3. Ends with an untabbed "Standards" list of links.

Tabs are built into Docusaurus (`@theme/Tabs`); no new dependency. Keep
tabbed sections short enough that the weak table-of-contents support for
headings inside tabs does not matter; push long how-to material to guides and
long endpoint detail to the HTTP reference. In particular
`concepts/permissions.mdx` (about 2,100 words, includes endpoint reference)
is cut down: endpoint-by-endpoint material moves to
`guides/set-up-permissions.mdx` or links to the reference.

### Data modeling guidance (user's content, to be written as stated)

The rule to teach, prominently, in the data-model concept page (Build tab)
and `guides/data-model.mdx`:

- **Shared state lives in the organization's repo. A person's contributions
  live in that person's repo.**

Worked example: the collaborative docs editor in `typescript/apps/app`.
Each document is its own space. The document state
(`network.habitat.docs.crdt`), rendered markdown
(`network.habitat.docs.markdown`) and creation info
(`network.habitat.docs.info`) are single records written by the org.
Comments and replies (`network.habitat.docs.comment`, `.commentReply`) are
written into each commenter's own repo, inside a companion comments space
that inherits the doc space's readers and writers through
`network.habitat.relationship.spaceRelation` records. Lexicon descriptions
in `lexicons/network/habitat/docs/` are the source of truth.

The test to state explicitly (confirmed by the user): **if several people
edit the same record, it is shared state and the org writes it; if one
person authors it, it is their contribution and goes in their repo.** The
existing notes-app example in both data-model pages stays: a note has one
author, so it sits in the author's repo. Present the docs editor alongside
it as the contrasting case (co-edited document = org; comment = commenter).

The page should prompt the reader with the questions this raises: what is a
space in my app, which records are shared state versus individual
contribution, who writes each, who reads each.

The two data-model pages stay separate but stop overlapping:
`concepts/data-model.mdx` explains the model and the rule;
`guides/data-model.mdx` is the step-by-step for deciding your own.

### Habitat versus atproto positioning (user's content)

To state in *Habitat for atproto developers* and echo in relevant Protocol
tabs:

- atproto centers the individual account. **Habitat centers the
  organization**, so app developers can take more for granted: every member
  has an identity on the org's server, groups and roles already exist, apps
  are approved once per org by an admin.
- **Habitat acts as the group host** (Atmosphere Groups) **and extends it.**
  Because it crawls all member repos, it can answer permission queries a
  plain group host cannot, such as "list all the spaces this user can
  access". Today that is the relations API
  (`network.habitat.relationship.*`: `listRelatedSpaces`,
  `resolveRelations`, `resolveSpaces`, `checkUserRelation`,
  `checkSpaceRelation`, and so on).

Mapping table to include (builder verifies each row against the code and
specs before publishing):

| Habitat | atproto / Atmosphere Groups |
| --- | --- |
| Organizational Data Server | PDS + group host + space host |
| Organization, member | account (DID); `org.atgrp` group and membership |
| Roles, admin | `org.atgrp.role`, `org.atgrp.policy` |
| Space | permissioned-data space (proposal 0016) |
| Record type | Lexicon schema under an NSID |
| App approval | OAuth client + client attestation; `network.habitat.space.appAccess` |
| Sync | space sync / space stream; jetstream |
| Relations API | Habitat extension, no atproto equivalent |

### Links to standards

- atproto: https://atproto.com/docs and the specific `atproto.com/specs/*`
  pages (repository, lexicon, nsid, blob, did, oauth, xrpc).
- Atmosphere Groups: https://www.atmospheregroups.org/ . Replace the current
  tangled.org spec link where the website is the better reader destination;
  keep a link to the spec source where a specific section is cited.
- Permissioned data: bluesky-social/proposals 0016.
- Others as actually used: OAuth 2.0 / PKCE / DPoP RFCs, W3C DID, did:web,
  MCP for the agent context server.

### Housekeeping

- `coding-agents.mdx` (marked "needs review" in the sidebar): place under
  Build without the warning label. Content review is out of scope.
- Replace the stock Docusaurus `api-docs/README.md` with the real commands
  (moon tasks in `api-docs/moon.yml`). [my call]
- URLs are free to change: no need to preserve slugs or add redirects for
  pages this work moves or renames (user's decision). The existing
  redirect table in `docusaurus.config.ts` only needs to keep building:
  drop or retarget any entry whose target page no longer exists.
  `api-docs/test/slugs.test.js` (every page declares a slug, none ends in
  `.mdx`) must keep passing.

## Constraints

- Docusaurus 3.10, existing preset; no new dependencies.
- `moon run api-docs:build` and `api-docs:test` pass; the build fails on
  broken links, which is the main check.
- `external/` submodules are reference material and may be uninitialised;
  `git submodule update --init` or read the specs on the web.
- Verification scope: every claim in text that is newly written or moved
  is checked against the code (`internal/atgrp`, `internal/spaces`,
  `lexicons/`). Untouched pages are not audited. If the code disagrees
  with content this document marks as the user's (for example "crawls all
  member repos", or the `info` lexicon saying the record is written by the
  doc's owner, "usually the org"), write what the code supports and flag
  the difference to the user in the hand-off; do not silently drop or
  assert it. [my call]

## Left to the builder

- Exact page titles, slugs and wording.
- How the landing cards are implemented (plain MDX links are fine).
- Whether "builder kinds" is its own page or a section of the app
  development overview.
- Which paragraphs of existing pages land in which tab, and what is cut.
