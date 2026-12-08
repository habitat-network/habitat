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
    /\b(DIDs?|PDS|lexicons?|NSIDs?|XRPC|CIDs?|repos?|repositor(y|ies)|atproto|did:|at:\/\/)/i;
  // Link targets may name the protocol; the prose may not.
  for (const f of EVALUATE)
    assert.doesNotMatch(body(f).replace(/\]\([^)]*\)/g, "]"), banned, f);
});

test("evaluate pages link to technical pages only under Go deeper", () => {
  for (const f of EVALUATE) {
    assert.match(read(f), /^## Go deeper$/m, f);
    // Before "Go deeper", only sibling Evaluate pages and external sites.
    const links = [...body(f).matchAll(/\]\(([^)]+)\)/g)].map((m) => m[1]);
    for (const l of links)
      assert.match(l, /^(\.\/[a-z-]+\.mdx|https:\/\/)/, `${f}: ${l}`);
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
const TABBED = fs
  .readdirSync(path.join(DOCS, "concepts"))
  .filter((f) => f.endsWith(".mdx") && f !== "overview.mdx")
  .map((f) => f.replace(/\.mdx$/, ""));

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
    // The Protocol tab names a spec, not just "this uses atproto".
    const protocol = t.slice(t.indexOf('<TabItem value="protocol"'), end);
    assert.match(
      protocol,
      /https:\/\/(atproto\.com\/specs|github\.com\/bluesky-social\/proposals|www\.atmospheregroups\.org|tangled\.org|modelcontextprotocol\.io)/,
      `${n}: protocol tab links a spec`,
    );
    assert.equal(t.split("<TabItem").length, 3, `${n}: two tab items`);
    assert.equal(t.split("</TabItem>").length, 3, `${n}: tab items closed`);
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

// Headings inside a tab can't be linked to: the target may be hidden.
test("no page links to an anchor on a concept page", () => {
  const walk = (dir) =>
    fs.readdirSync(dir, { withFileTypes: true }).flatMap((e) =>
      e.isDirectory()
        ? e.name === "api"
          ? []
          : walk(path.join(dir, e.name))
        : e.name.endsWith(".mdx")
          ? [path.join(dir, e.name)]
          : [],
    );
  for (const f of walk(DOCS)) {
    const hits = fs
      .readFileSync(f, "utf8")
      .match(/\]\([^)]*concepts\/[a-z-]+(\.mdx)?(\?[^)#]*)?#(?!standards)[^)]*\)/g);
    assert.equal(hits, null, `${path.relative(DOCS, f)}: ${hits}`);
  }
});

// Claims earlier drafts made that the server does not back up.
test("pages do not overstate what the server enforces", () => {
  const no = (rel, re) => assert.doesNotMatch(read(rel), re, `${rel}: ${re}`);
  // Members who sign in with an existing account keep their own identity.
  no("evaluate/adopting.mdx", /each member gets an identity that belongs/i);
  no("evaluate/how-it-works.mdx", /gives each member an identity belonging/i);
  // The appAccess record is a note; space policy decides access.
  no("evaluate/adopting.mdx", /No app can touch/i);
  no("concepts/groups-and-roles.mdx", /checks its attestation against that record/i);
  no("concepts/groups-and-roles.mdx", /can't read any of the organization's spaces/i);
  no("protocol/atproto-developers.mdx", /attestation checked against/i);
  // No way to withdraw an app's approval exists yet.
  no("evaluate/adopting.mdx", /can no longer read or write/i);
  // DPoP is advertised but not enforced; org DIDs use an opaque id.
  no("concepts/identity.mdx", /DPoP-bound tokens/);
  no("concepts/identity.mdx", /identities on the domain the ODS runs on: `<org-name>/);
  // Roles come from the membership record alone.
  no("concepts/permissions.mdx", /plus any the group marks as default/i);
  // The relations API reads grants, not synced member repos.
  no("protocol/atproto-developers.mdx", /So it can answer questions across repos/i);
});

// A developer reading only the Build tab needs the role meanings and the
// space sync steps.
test("build tabs stand alone", () => {
  const build = (n) => {
    const t = read(`concepts/${n}.mdx`);
    return t.slice(t.indexOf('<TabItem value="build"'), t.indexOf('<TabItem value="protocol"'));
  };
  assert.match(build("permissions"), /\| `manager`/);
  assert.match(build("sync"), /authorizeSpaceSync/);
  assert.doesNotMatch(build("sync"), /The Protocol tab describes/);
});
