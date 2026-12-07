# api-docs Audience Restructure Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Restructure the `api-docs/` Docusaurus site so evaluators, builders and atproto readers each get a deliberate path.

**Architecture:** New standalone Evaluate pages (jargon-free), a new Protocol mapping page, and synced Build / Protocol tabs on the six concept pages. Structural rules are pinned by a new `node:test` file; correctness of links is pinned by the Docusaurus build (`onBrokenLinks: "throw"`, `onBrokenAnchors: "throw"`).

**Tech Stack:** Docusaurus 3.10 (preset-classic, `@theme/Tabs`), MDX, `node:test`, moon.

**Spec:** `docs/superpowers/specs/2026-12-07-api-docs-audiences-design.md`. Read it before any task; it holds the content decisions (the data-modeling rule and its test, the Habitat-versus-atproto positioning, the mapping table, the list of standards). This plan does not repeat them.

## Global Constraints

- No new dependencies. No changes to `docs/api` (generated), `hiddenGroups` in `sidebars.ts`, lexicons or server code.
- Every page declares a `slug:` in frontmatter, none ending in `.mdx` (`test/slugs.test.js`). Slugs are otherwise free to change; no redirects are added for moved pages.
- Features marked preview or not yet implemented today keep that marking.
- A concept is explained in full in one place only; other pages link to it.
- Claims in newly written or moved text are checked against code (`internal/atgrp`, `internal/spaces`, `lexicons/`). Where code disagrees with content the spec marks as the user's, write what the code supports and list the difference in the final hand-off.
- Hosting options, wherever listed: fully managed, managed in your own cloud, self-hosted. No pricing.
- Standards links: `https://atproto.com/docs` and specific `https://atproto.com/specs/*` pages; `https://www.atmospheregroups.org/`; `https://github.com/bluesky-social/proposals/tree/main/0016-permissioned-data`.
- `external/` submodules may be empty: run `git submodule update --init external/atgrp-spec external/atproto-proposals external/group-host` or read the specs on the web.
- Commands, from repo root: tests `moon run api-docs:test`; build `moon run api-docs:build` (run `pnpm install` first if `node_modules` is missing). Commit after each task; push to `claude/tender-mccarthy-k9swcx`.

## Review Focus

1. A reader arrives on a concept page from search with no tab chosen: the untabbed summary plus the default Build tab must make sense alone. Pinned by the Task 3 structure test (summary text precedes `<Tabs`, `default` on `build`).
2. A link to a heading inside the inactive tab scrolls nowhere. No page may link to an anchor that lives inside a `<TabItem>`; headings inside tabs are `###` or lower and are never link targets. Checked in Task 7 step 3.
3. `docusaurus-plugin-llms` emits a `.md` copy of each page: both tabs' text must appear in it, not just the default. Checked in Task 7 step 4.
4. Existing redirect table entries in `docusaurus.config.ts` whose target page was removed. Handled in Task 1; the build fails otherwise.
5. An evaluator clicks through from an Evaluate page into a jargon-heavy page unwarned. Every link out of `docs/evaluate/` to Concepts, Guides or Protocol sits in a clearly labelled "Go deeper" list at the end of the page, not inline. Pinned by the Task 1 test.

---

### Task 1: Evaluate section

**Files:**
- Create: `api-docs/docs/evaluate/why-habitat.mdx` (slug `/evaluate/why-habitat`), `api-docs/docs/evaluate/how-it-works.mdx` (slug `/evaluate/how-it-works`), `api-docs/docs/evaluate/adopting.mdx` (slug `/evaluate/adopting`)
- Delete: `api-docs/docs/architecture.mdx`
- Modify: `api-docs/sidebars.ts`, `api-docs/docusaurus.config.ts` (redirect table, navbar/footer links), every page linking to `architecture.mdx` (`docs/self-hosting.mdx`, `docs/concepts/overview.mdx`, `docs/build/internal-tools.mdx`, `docs/build/collaborative-apps.mdx`, `docs/quickstart.mdx`)
- Test: `api-docs/test/audiences.test.js` (new)

**Interfaces:**
- Produces: sidebar category `Evaluate` placed directly after the `habitat` doc; doc ids `evaluate/why-habitat`, `evaluate/how-it-works`, `evaluate/adopting`. The test file `test/audiences.test.js` with helper `read(rel)` returning a doc's text; later tasks append tests to it.

- [ ] **Step 1: Write the failing tests** in `test/audiences.test.js`

```js
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const DOCS = path.join(__dirname, "..", "docs");
const read = (rel) => fs.readFileSync(path.join(DOCS, rel), "utf8");
const EVALUATE = ["why-habitat", "how-it-works", "adopting"].map(
  (n) => `evaluate/${n}.mdx`,
);
// Body = everything before the "Go deeper" list.
const body = (rel) => read(rel).split(/^## Go deeper$/m)[0];

test("evaluate pages avoid atproto vocabulary", () => {
  const banned = /\b(DIDs?|PDS|Lexicons?|NSIDs?|XRPC|CIDs?|repos?|repositor(y|ies))\b/;
  for (const f of EVALUATE) assert.doesNotMatch(body(f), banned, f);
});

test("evaluate pages link to technical pages only under Go deeper", () => {
  for (const f of EVALUATE) {
    assert.match(read(f), /^## Go deeper$/m, f);
    assert.doesNotMatch(body(f), /\]\((\.\.\/)?(concepts|guides|protocol)\//, f);
  }
});

test("adopting lists the three hosting options and no pricing", () => {
  const t = read("evaluate/adopting.mdx");
  for (const o of [/fully managed/i, /managed in your own cloud/i, /self-hosted/i])
    assert.match(t, o);
  assert.doesNotMatch(t, /\$\d|pricing|per seat/i);
});

test("architecture page is gone", () => {
  assert.ok(!fs.existsSync(path.join(DOCS, "architecture.mdx")));
});
```

- [ ] **Step 2: Run** `moon run api-docs:test`. Expected: the four new tests FAIL (files missing).

- [ ] **Step 3: Write the three pages.** Content per spec "Site structure" item 2. Sources: `architecture.mdx` "Why Habitat is built this way" → *Why Habitat*; its intro and diagram → *How it works*; *Adopting* is new (sign-in options from `concepts/identity.mdx` "Login methods"; app approval from `concepts/groups-and-roles.mdx` "Authorizing apps"; what happens to data when an app or member leaves, derived from code, omitted where the code is unclear; cost described as engineering effort). Each page: plain-language body, one sentence explaining "built on an open protocol" with a link to `https://atproto.com`, then `## Go deeper` with links to the matching concept pages, the Protocol page (`/docs/protocol/atproto-developers`, written as an absolute path because Task 2 creates it; add this link in Task 2, not here) and `self-hosting.mdx`.

- [ ] **Step 4: Delete `architecture.mdx`; repoint inbound links** to `evaluate/how-it-works.mdx` (or `why-habitat.mdx` where the link is about motivation). In `docusaurus.config.ts`, drop or retarget redirect entries and navbar/footer items that point at `/docs/architecture`.

- [ ] **Step 5: Sidebar.** In `sidebars.ts`, after `habitat` add `{ type: "category", label: "Evaluate", items: ["evaluate/why-habitat", "evaluate/how-it-works", "evaluate/adopting"] }`; remove the `architecture` entry.

- [ ] **Step 6: Run** `moon run api-docs:test` (PASS) and `moon run api-docs:build` (succeeds, no broken links).

- [ ] **Step 7: Commit** `docs(api-docs): add Evaluate section, dissolve architecture page`.

### Task 2: Protocol section

**Files:**
- Create: `api-docs/docs/protocol/atproto-developers.mdx` (slug `/protocol/atproto-developers`, title "Habitat for atproto developers")
- Modify: `api-docs/sidebars.ts`, the three `docs/evaluate/*.mdx` (add the Go deeper link)
- Test: `api-docs/test/audiences.test.js`

**Interfaces:**
- Consumes: `read(rel)` from Task 1.
- Produces: doc id `protocol/atproto-developers`; sidebar category `Protocol` (items: this page, `self-hosting`) placed after Guides and before HTTP Reference. Concept Protocol tabs (Tasks 3–6) link here for the positioning rather than restating it.

- [ ] **Step 1: Write the failing test**

```js
test("protocol page states the mapping and links the standards", () => {
  const t = read("protocol/atproto-developers.mdx");
  for (const s of [
    "https://atproto.com/docs",
    "https://www.atmospheregroups.org",
    "0016-permissioned-data",
    "network.habitat.relationship",
    "| Habitat |",
  ]) assert.ok(t.includes(s), s);
});
```

- [ ] **Step 2: Run** `moon run api-docs:test`. Expected: FAIL (file missing).

- [ ] **Step 3: Write the page.** Sections, in order: positioning (spec "Habitat versus atproto positioning": org-centred, what developers can take for granted, group host plus extension from crawling member repos, relations API as the example); mapping table (spec table, each row verified against `internal/atgrp`, `internal/spaces`, `lexicons/` and the specs, each right-hand cell linked to its spec section); "Standards Habitat relies on" (spec "Links to standards"; include only ones the code actually uses). Verify "crawls all member repos" and what the relations endpoints return against `lexicons/network/habitat/relationship/` and their handlers before writing.

- [ ] **Step 4: Sidebar and Evaluate links** as in Interfaces.

- [ ] **Step 5: Run** tests (PASS) and build (succeeds).

- [ ] **Step 6: Commit** `docs(api-docs): add Habitat for atproto developers page`.

### Task 3: Tab pattern on identity and groups & roles

**Files:**
- Modify: `api-docs/docs/concepts/identity.mdx`, `api-docs/docs/concepts/groups-and-roles.mdx`
- Test: `api-docs/test/audiences.test.js`

**Interfaces:**
- Consumes: `read(rel)`; Protocol page path `/docs/protocol/atproto-developers`.
- Produces: the concept-page pattern below and the `TABBED` array in the test file. Tasks 4–6 append their pages to `TABBED` and follow the same pattern exactly.

Page pattern (exact markup):

```mdx
import Tabs from "@theme/Tabs";
import TabItem from "@theme/TabItem";

# Title

One or two plain paragraphs any reader can follow.

<Tabs groupId="audience" queryString="audience">
<TabItem value="build" label="Build" default>

...

</TabItem>
<TabItem value="protocol" label="Protocol">

...

</TabItem>
</Tabs>

## Standards

- [links]
```

Build tab: how to use the concept, decisions the developer makes, links to guides and reference endpoints. Protocol tab: the atproto / Atmosphere Groups concept it implements, what Habitat adds or constrains, links to specific spec sections. Headings inside tabs are `###` or lower. Long how-to goes to guides; endpoint detail links to the HTTP reference.

- [ ] **Step 1: Write the failing test**

```js
const TABBED = ["identity", "groups-and-roles"]; // later tasks append

test("concept pages follow the audience tab pattern", () => {
  for (const n of TABBED) {
    const t = read(`concepts/${n}.mdx`);
    const tabs = t.indexOf('<Tabs groupId="audience" queryString="audience">');
    assert.ok(tabs > 0, `${n}: tabs block`);
    assert.equal(t.split("<Tabs").length, 2, `${n}: exactly one tabs block`);
    assert.match(t, /<TabItem value="build" label="Build" default>/, n);
    assert.match(t, /<TabItem value="protocol" label="Protocol">/, n);
    // plain summary before the tabs
    const h1 = t.indexOf("\n# ");
    assert.ok(t.slice(h1, tabs).replace(/^# .*$/m, "").trim().length > 150, `${n}: summary`);
    // nothing above h3 inside tabs; Standards after
    const inside = t.slice(tabs, t.indexOf("</Tabs>"));
    assert.doesNotMatch(inside, /^#{1,2} /m, `${n}: headings in tabs`);
    assert.match(t.slice(t.indexOf("</Tabs>")), /^## Standards$/m, `${n}: standards`);
    assert.match(t.split("## Standards")[1], /https:\/\//, `${n}: standards links`);
  }
});
```

- [ ] **Step 2: Run** tests. Expected: FAIL on `identity: tabs block`.

- [ ] **Step 3: Rewrite `identity.mdx`.** Summary: every organization and member has an identity the org's server issues; apps sign people in through it. Build: login methods, OAuth, admin-approved apps, service auth, linking `guides/sign-in.mdx`, `guides/managing-auth.mdx`, `guides/get-app-approved.mdx`. Protocol: DIDs and `did:web`, handles, the `#atgrp` service entry, atproto OAuth, service proxying; link `atproto.com/specs/did`, `/specs/oauth`, `/specs/xrpc`. Fix the page's duplicate `#` headings.

- [ ] **Step 4: Rewrite `groups-and-roles.mdx`.** Summary: an organization has members, roles and spaces that every connected app sees the same way. Build: what an app can rely on (membership, roles, creating spaces on the org's behalf, app approval). Protocol: the `org.atgrp.*` spaces and records now on the page, client attestation, `network.habitat.space.appAccess`; link `https://www.atmospheregroups.org/` and proposal 0016.

- [ ] **Step 5: Run** tests (PASS) and build (succeeds; fix any anchor links that pointed at headings now inside tabs by retargeting them to the page).

- [ ] **Step 6: Commit** `docs(api-docs): audience tabs on identity and groups pages`.

### Task 4: Permissions

**Files:**
- Modify: `api-docs/docs/concepts/permissions.mdx`, `api-docs/docs/guides/set-up-permissions.mdx`
- Test: `api-docs/test/audiences.test.js`

**Interfaces:**
- Consumes: Task 3 pattern and `TABBED`.

- [ ] **Step 1: Extend the test.** Append `"permissions"` to `TABBED`; add:

```js
test("permissions concept page carries no endpoint walkthrough", () => {
  const t = read("concepts/permissions.mdx");
  assert.ok(t.split(/\s+/).length < 1200, "under 1200 words");
  assert.doesNotMatch(t, /^#+ (Endpoints|Writing relations|Checking access|Listing)$/m);
});
```

- [ ] **Step 2: Run** tests. Expected: FAIL.

- [ ] **Step 3: Restructure.** Move the "Endpoints" section (Authentication, Writing relations, Checking access, Listing, Not yet implemented) into `guides/set-up-permissions.mdx`, merging with what is there, not duplicating; keep the "not yet implemented" marking. Concept page — Summary: access is granted per space, by role or by relationship. Build: choosing a space policy, group spaces versus relationship spaces, roles, one role per subject, and that Habitat can answer "which spaces can this user access" through the relations API (link the guide and the reference). Protocol: space policy in proposal 0016, `org.atgrp.policy`, the `userRelation` / `spaceRelation` records as a Habitat extension, link to the Protocol page for why Habitat can answer cross-repo queries.

- [ ] **Step 4: Run** tests (PASS) and build (succeeds).

- [ ] **Step 5: Commit** `docs(api-docs): audience tabs on permissions, move endpoint detail to guide`.

### Task 5: Data model and the modeling rule

**Files:**
- Modify: `api-docs/docs/concepts/data-model.mdx`, `api-docs/docs/guides/data-model.mdx`
- Test: `api-docs/test/audiences.test.js`

**Interfaces:**
- Consumes: Task 3 pattern and `TABBED`.

- [ ] **Step 1: Extend the test.** Append `"data-model"` to `TABBED`; add:

```js
test("data model pages teach the shared-state rule with both examples", () => {
  for (const f of ["concepts/data-model.mdx", "guides/data-model.mdx"]) {
    const t = read(f);
    assert.match(t, /shared state/i, f);
    assert.match(t, /several people edit/i, f);
  }
  const c = read("concepts/data-model.mdx");
  assert.ok(c.includes("network.habitat.docs.crdt"));
  assert.ok(c.includes("network.habitat.docs.comment"));
});
```

- [ ] **Step 2: Run** tests. Expected: FAIL.

- [ ] **Step 3: Rewrite `concepts/data-model.mdx`.** Summary (plain): data is stored once, with the organization, as typed records and files that any approved app can read; every record has an author. Build: the rule and its test exactly as the spec's "Data modeling guidance" states them; the notes app (one author → author's repo) and the docs editor (co-edited document → org; comment → commenter; companion comments space inheriting readers and writers) as the contrasting pair, taken from `lexicons/network/habitat/docs/*.json`; the four prompting questions from the spec; link to the guide. Note the `info` lexicon says "written by the doc's owner (usually the org)": write it that way. Protocol: repository, records, Lexicon and NSIDs, blobs and CIDs (the material now in the page's opening), spaces from proposal 0016, with the existing `atproto.com/specs/*` links.

- [ ] **Step 4: Update `guides/data-model.mdx`.** Step 3 ("Decide who writes each record") states the same test in one sentence and links to the concept page for the explanation; add the docs editor as a second example beside the notes app. Remove any model explanation that now duplicates the concept page.

- [ ] **Step 5: Run** tests (PASS) and build (succeeds).

- [ ] **Step 6: Commit** `docs(api-docs): data model tabs and shared-state modeling rule`.

### Task 6: Sync and search & context

**Files:**
- Modify: `api-docs/docs/concepts/sync.mdx`, `api-docs/docs/concepts/search-and-context.mdx`
- Test: `api-docs/test/audiences.test.js`

**Interfaces:**
- Consumes: Task 3 pattern and `TABBED`.

- [ ] **Step 1:** Append `"sync"`, `"search-and-context"` to `TABBED`. Run tests. Expected: FAIL.

- [ ] **Step 2: Rewrite `sync.mdx`.** Summary: apps keep their own copy of the data they may see and are told when it changes or when access ends. Build: what an app can sync, choosing a way to sync, the app's responsibilities (delete on revocation, deleted spaces, history), link `guides/live-updates.mdx`. Protocol: AT Protocol space sync (proposal 0016), jetstream, the Habitat space stream as an extension, still marked "in preview".

- [ ] **Step 3: Rewrite `search-and-context.mdx`.** Summary: one permission-aware search across every connected app, also available to the organization's AI agents. Build: what gets indexed, which collections an org surfaces, the three ways to search, the MCP server, link `guides/configure-search.mdx`. Protocol: indexing by collection NSID, how space permissions carry into results, MCP (link `https://modelcontextprotocol.io`); this page has little atproto mapping, keep the tab short and honest.

- [ ] **Step 4: Run** tests (PASS) and build (succeeds).

- [ ] **Step 5: Commit** `docs(api-docs): audience tabs on sync and search pages`.

### Task 7: Router, Build section, housekeeping, whole-site checks

**Files:**
- Modify: `api-docs/docs/habitat.mdx`, `api-docs/docs/concepts/overview.mdx`, `api-docs/docs/app-development.mdx`, `api-docs/sidebars.ts`, `api-docs/README.md`
- Test: `api-docs/test/audiences.test.js`

**Interfaces:**
- Consumes: all doc ids above.
- Produces: final sidebar order: `habitat`; Evaluate; Build (category: `quickstart`, `app-development`, Guides subcategory autogenerated from `guides`, Use cases subcategory autogenerated from `build`, `coding-agents` with no warning label); Concepts (unchanged list); Protocol; HTTP Reference.

- [ ] **Step 1: Write the failing test**

```js
test("landing page routes the three audiences", () => {
  const t = read("habitat.mdx");
  assert.ok(t.includes("evaluate/why-habitat"));
  assert.ok(t.includes("?audience=build"));
  assert.ok(t.includes("?audience=protocol"));
  assert.ok(t.split(/\s+/).length < 300, "router stays short");
});
```

Run tests. Expected: FAIL.

- [ ] **Step 2: Write the pages.**
  - `habitat.mdx`: two or three sentences on what Habitat is, then three entries. Evaluate → `/docs/evaluate/why-habitat`. Build → `/docs/quickstart` and `/docs/concepts?audience=build`. Protocol → `/docs/protocol/atproto-developers` and `/docs/concepts?audience=protocol`. Plain MDX links; move the "Who should use Habitat" list into the entries.
  - `concepts/overview.mdx`: one paragraph, a one-line description of each of the six concepts, and a sentence telling the reader the Build / Protocol tabs exist and stick across pages.
  - `app-development.mdx`: add a section "Which kind of builder are you?" with the two kinds from the spec (SaaS team; internal developer) and, for each, the guides and use-case page to start from.
  - `sidebars.ts`: final order as in Interfaces; drop the "Needs review" comment and the ⚠️ label.
  - `README.md`: replace the stock text with what the site is and the moon commands from `moon.yml` (`api-docs:dev`, `api-docs:build`, `api-docs:test`, `api-docs:generate`).

- [ ] **Step 3: Anchor check.** Run `grep -rn '](\([^)]*\)#' api-docs/docs --include=*.mdx | grep -v docs/api`; for each link into a concept page, confirm the target heading is outside the tabs block. Retarget any that are not.

- [ ] **Step 4: Full verification.** Run `moon run api-docs:test` (all PASS) and `moon run api-docs:build` (succeeds). In the build output, open the `.md` copy of `concepts/data-model` emitted by `docusaurus-plugin-llms` and confirm text from both tabs is present; if only the default tab appears, report it in the hand-off rather than restructuring. Start `moon run api-docs:dev`, load `/docs/concepts/permissions?audience=protocol` in the pre-installed Chromium, confirm the Protocol tab is selected, navigate to another concept page and confirm the choice persists.

- [ ] **Step 5: Commit** `docs(api-docs): audience router, Build section, README`; push.

- [ ] **Step 6: Hand-off note** listing every place the code disagreed with the spec's stated content, and anything omitted from *Adopting* for lack of support in code.
