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
