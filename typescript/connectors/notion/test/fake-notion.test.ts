import { describe, expect, it } from "vitest";

import { FakeNotion } from "../src/testing/fake-notion.ts";

const ALICE = "alice@example.com";
const BOB = "bob@example.com";

function seed() {
  const n = new FakeNotion();
  n.addUser({ name: "Alice", email: ALICE });
  n.addUser({ name: "Bob", email: BOB });
  const p: Record<string, string> = {};
  p.wiki = n.addPage({ title: "Wiki", text: "Welcome" });
  p.howto = n.addPage({ title: "How to", parentId: p.wiki, text: "Step one\nStep two" });
  p.deep = n.addPage({ title: "Deep", parentId: p.howto });
  p.notes = n.addPage({ title: "Notes" });
  return { n, p };
}

function call(n: FakeNotion, email: string, path: string, init: { method?: string; body?: unknown; version?: boolean } = {}) {
  return n.handle(
    new Request(`https://api.notion.com${path}`, {
      method: init.method ?? "GET",
      headers: {
        authorization: `Bearer ${n.tokenFor(email)}`,
        ...(init.version === false ? {} : { "notion-version": "2026-12-01" }),
        "content-type": "application/json",
      },
      ...(init.body !== undefined ? { body: JSON.stringify(init.body) } : {}),
    }),
  );
}

async function search(n: FakeNotion, email: string, body: Record<string, unknown> = {}) {
  const res = await call(n, email, "/v1/search", {
    method: "POST",
    body: { filter: { property: "object", value: "page" }, ...body },
  });
  expect(res.status).toBe(200);
  return (await res.json()) as { results: { id: string }[]; has_more: boolean; next_cursor: string | null };
}

describe("FakeNotion", () => {
  it("searches the pages a user picked and every page below them, nothing else", async () => {
    const { n, p } = seed();
    n.share(ALICE, p.wiki!);
    n.share(BOB, p.howto!);
    n.share(BOB, p.notes!);
    const ids = async (email: string) => (await search(n, email)).results.map((r) => r.id).sort();
    expect(await ids(ALICE)).toEqual([p.wiki, p.howto, p.deep].sort());
    expect(await ids(BOB)).toEqual([p.howto, p.deep, p.notes].sort());
    n.unshare(BOB, p.howto!);
    expect(await ids(BOB)).toEqual([p.notes]);
    n.trash(p.howto!);
    expect(await ids(ALICE)).toEqual([p.wiki]);
  });

  it("pages search and block children with start_cursor until has_more is false", async () => {
    const { n, p } = seed();
    n.share(ALICE, p.wiki!);
    const first = await search(n, ALICE, { page_size: 2 });
    expect(first.results).toHaveLength(2);
    expect(first.has_more).toBe(true);
    const second = await search(n, ALICE, { page_size: 2, start_cursor: first.next_cursor });
    expect(second).toMatchObject({ has_more: false, next_cursor: null });
    expect([...first.results, ...second.results].map((r) => r.id).sort()).toEqual([p.wiki, p.howto, p.deep].sort());

    const blocks = await call(n, ALICE, `/v1/blocks/${p.howto}/children?page_size=1`).then((r) => r.json() as Promise<any>);
    expect(blocks.results[0]).toMatchObject({ type: "paragraph", paragraph: { rich_text: [{ plain_text: "Step one" }] } });
    expect(blocks.has_more).toBe(true);
    const rest = await call(n, ALICE, `/v1/blocks/${p.howto}/children?start_cursor=${blocks.next_cursor}`).then(
      (r) => r.json() as Promise<any>,
    );
    expect(rest.results.map((b: any) => b.type)).toEqual(["paragraph", "child_page"]);
    expect(rest.results[1].id).toBe(p.deep);
  });

  it("gets a page it reaches, with Notion's shape; 404 for one it doesn't", async () => {
    const { n, p } = seed();
    n.share(ALICE, p.wiki!);
    const page = await call(n, ALICE, `/v1/pages/${p.howto!.replace(/-/g, "")}`).then((r) => r.json() as Promise<any>);
    expect(page).toMatchObject({
      object: "page",
      id: p.howto,
      in_trash: false,
      parent: { type: "page_id", page_id: p.wiki },
      properties: { title: { type: "title", title: [{ plain_text: "How to" }] } },
    });
    expect(page.url).toMatch(/^https:\/\/www\.notion\.so\/How-to-[0-9a-f]{32}$/);
    const missing = await call(n, ALICE, `/v1/pages/${p.notes}`);
    expect(missing.status).toBe(404);
    expect(await missing.json()).toMatchObject({ object: "error", code: "object_not_found" });
    expect((await call(n, ALICE, `/v1/blocks/${p.notes}/children`)).status).toBe(404);
  });

  it("needs a token and the Notion-Version header", async () => {
    const { n } = seed();
    expect((await call(n, ALICE, "/v1/users/me", { version: false })).status).toBe(400);
    const anon = await n.handle(new Request("https://api.notion.com/v1/users/me", { headers: { "notion-version": "2026-12-01" } }));
    expect(anon.status).toBe(401);
    const me = await call(n, BOB, "/v1/users/me").then((r) => r.json() as Promise<any>);
    expect(me).toMatchObject({ type: "bot", bot: { owner: { type: "user", user: { person: { email: BOB } } } } });
  });
});
