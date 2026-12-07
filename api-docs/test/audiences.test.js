const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");

const DOCS = path.join(__dirname, "..", "docs");
const read = (rel) => fs.readFileSync(path.join(DOCS, rel), "utf8");

// Evaluate pages are for readers who should not need atproto vocabulary.
const EVALUATE = ["why-habitat", "how-it-works", "adopting"].map(
  (n) => `evaluate/${n}.mdx`,
);
// Body = everything before the "Go deeper" list.
const body = (rel) => read(rel).split(/^## Go deeper$/m)[0];

test("evaluate pages avoid atproto vocabulary", () => {
  const banned =
    /\b(DIDs?|PDS|Lexicons?|NSIDs?|XRPC|CIDs?|repos?|repositor(y|ies))\b/;
  for (const f of EVALUATE) assert.doesNotMatch(body(f), banned, f);
});

test("evaluate pages link to technical pages only under Go deeper", () => {
  for (const f of EVALUATE) {
    assert.match(read(f), /^## Go deeper$/m, f);
    assert.doesNotMatch(
      body(f),
      /\]\((\.\.\/)?(concepts|guides|protocol)\//,
      f,
    );
  }
});

test("adopting lists the three hosting options and no pricing", () => {
  const t = read("evaluate/adopting.mdx");
  for (const o of [
    /fully managed/i,
    /managed in your own cloud/i,
    /self-hosted/i,
  ])
    assert.match(t, o);
  assert.doesNotMatch(t, /\$\d|pricing|per seat/i);
});

test("architecture page is gone", () => {
  assert.ok(!fs.existsSync(path.join(DOCS, "architecture.mdx")));
});

test("protocol page states the mapping and links the standards", () => {
  const t = read("protocol/atproto-developers.mdx");
  for (const s of [
    "https://atproto.com/docs",
    "https://www.atmospheregroups.org",
    "0016-permissioned-data",
    "network.habitat.relationship",
    "| Habitat |",
  ])
    assert.ok(t.includes(s), s);
});

// Concept pages: a plain summary, then one Build / Protocol tabs block whose
// choice is shared across pages, then a list of the standards involved.
const TABBED = ["identity", "groups-and-roles", "permissions", "data-model", "sync", "search-and-context"];

test("concept pages follow the audience tab pattern", () => {
  for (const n of TABBED) {
    const t = read(`concepts/${n}.mdx`);
    const tabs = t.indexOf('<Tabs groupId="audience" queryString="audience">');
    assert.ok(tabs > 0, `${n}: tabs block`);
    assert.equal(t.split("<Tabs").length, 2, `${n}: exactly one tabs block`);
    assert.match(t, /<TabItem value="build" label="Build" default>/, n);
    assert.match(t, /<TabItem value="protocol" label="Protocol">/, n);
    // A plain summary sits between the title and the tabs.
    const h1 = t.indexOf("\n# ");
    assert.ok(
      t.slice(h1, tabs).replace(/^# .*$/m, "").trim().length > 150,
      `${n}: summary`,
    );
    // Headings inside tabs don't reach the table of contents: h3 or lower.
    const end = t.indexOf("</Tabs>");
    assert.doesNotMatch(t.slice(tabs, end), /^#{1,2} /m, `${n}: headings`);
    assert.match(t.slice(end), /^## Standards$/m, `${n}: standards`);
    assert.match(t.split("## Standards")[1], /https:\/\//, `${n}: links`);
  }
});

// Endpoint-by-endpoint material belongs in the guide and the HTTP reference.
test("permissions concept page carries no endpoint walkthrough", () => {
  const t = read("concepts/permissions.mdx");
  assert.ok(t.split(/\s+/).length < 1200, "under 1200 words");
  assert.doesNotMatch(
    t,
    /^#+ (Endpoints|Writing relations|Checking access|Listing)$/m,
  );
});

// The modeling rule: co-edited records go in the org's repo, individually
// authored ones in the author's. Both pages state it; the concept page shows
// the docs editor as the worked example.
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

test("landing page routes the three audiences", () => {
  const t = read("habitat.mdx");
  assert.ok(t.includes("evaluate/why-habitat"));
  assert.ok(t.includes("?audience=build"));
  assert.ok(t.includes("?audience=protocol"));
  assert.ok(t.split(/\s+/).length < 300, "router stays short");
});
