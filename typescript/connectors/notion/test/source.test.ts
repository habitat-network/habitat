import { describe, expect, it } from "vitest";

import { ConnectionUnavailable, RateLimited, type SourceFetch } from "@habitat-network/connector-sdk";

import {
  blocksText,
  GONE,
  memberConnections,
  NotionClient,
  pageTitle,
  parseConnections,
  pearNotionSources,
  type NotionBlock,
} from "../src/source.ts";

function reply(status: number, body: unknown, headers: Record<string, string> = {}): SourceFetch {
  return async () => new Response(JSON.stringify(body), { status, headers });
}

const rich = (s: string) => [{ plain_text: s }];

describe("notion client", () => {
  it("searches pages with start_cursor until has_more is false, naming the API version", async () => {
    const calls: { path: string; method?: string; headers?: Record<string, string>; body?: any }[] = [];
    const client = new NotionClient(async (path, init = {}) => {
      const body = init.body ? JSON.parse(init.body) : undefined;
      calls.push({ path, method: init.method, headers: init.headers, body });
      return new Response(
        JSON.stringify(
          body.start_cursor
            ? { results: [{ object: "page", id: "b" }, { object: "page", id: "t", in_trash: true }], has_more: false, next_cursor: null }
            : { results: [{ object: "page", id: "a" }, { object: "data_source", id: "d" }], has_more: true, next_cursor: "c2" },
        ),
      );
    }, 2);
    expect((await client.allPages()).map((p) => p.id)).toEqual(["a", "b"]);
    expect(calls[0]).toMatchObject({
      path: "/v1/search",
      method: "POST",
      headers: { "notion-version": "2026-12-01", "content-type": "application/json" },
      body: { filter: { property: "object", value: "page" }, page_size: 2 },
    });
    expect(calls[1]!.body.start_cursor).toBe("c2");
  });

  it("pages a page's first-level blocks", async () => {
    const paths: string[] = [];
    const client = new NotionClient(async (path) => {
      paths.push(path);
      const cursor = new URL(path, "https://x").searchParams.get("start_cursor");
      return new Response(
        JSON.stringify(
          cursor
            ? { results: [{ object: "block", id: "2", type: "quote" }], has_more: false, next_cursor: null }
            : { results: [{ object: "block", id: "1", type: "paragraph" }], has_more: true, next_cursor: "2" },
        ),
      );
    }, 1);
    expect(await client.allChildren("p")).toHaveLength(2);
    expect(paths).toEqual(["/v1/blocks/p/children?page_size=1", "/v1/blocks/p/children?page_size=1&start_cursor=2"]);
  });

  it("finds a missing or trashed page gone", async () => {
    expect(await new NotionClient(reply(404, { object: "error", code: "object_not_found" })).getPage("x")).toBe(GONE);
    expect(await new NotionClient(reply(200, { object: "page", id: "x", in_trash: true })).getPage("x")).toBe(GONE);
    expect(await new NotionClient(reply(404, {})).allChildren("x")).toBe(GONE);
  });

  it("turns 429 into RateLimited and 401 into a ConnectionUnavailable", async () => {
    const limited = new NotionClient(reply(429, {}, { "retry-after": "7" }));
    await expect(limited.searchPages()).rejects.toMatchObject({ retryAfterSeconds: 7 });
    await expect(limited.searchPages()).rejects.toBeInstanceOf(RateLimited);
    const revoked = new NotionClient(reply(401, { object: "error", code: "unauthorized", message: "API token is invalid." }));
    await expect(revoked.searchPages()).rejects.toBeInstanceOf(ConnectionUnavailable);
    await expect(new NotionClient(reply(500, {})).searchPages()).rejects.toThrow(/HTTP 500/);
  });
});

describe("page text", () => {
  it("takes the title from the title-typed property", () => {
    expect(
      pageTitle({
        object: "page",
        id: "x",
        properties: { Status: { type: "select" }, Name: { type: "title", title: [...rich("Road"), ...rich("map")] } },
      }),
    ).toBe("Roadmap");
    expect(pageTitle({ object: "page", id: "x" })).toBe("");
  });

  it("joins the text blocks' plain text, one line each, and skips other blocks", () => {
    const block = (type: string, text: string): NotionBlock => ({ object: "block", id: type, type, [type]: { rich_text: rich(text) } });
    expect(
      blocksText([
        block("heading_1", "Title"),
        block("paragraph", "Body"),
        { object: "block", id: "i", type: "image", image: {} },
        { object: "block", id: "c", type: "child_page", child_page: { title: "Sub" } },
        block("to_do", "Task"),
        block("callout", "Note"),
      ]),
    ).toBe("Title\nBody\nTask\nNote");
  });
});

describe("connections", () => {
  it("reads listUsable defensively, member and account optional", () => {
    expect(
      parseConnections({
        connections: [
          { id: "c1", provider: "notion.com", name: "Notion", status: "active", actions: ["proxy"], member: "did:plc:a", account: "a@x.com" },
          { id: "c2", provider: "notion.com", actions: ["proxy", 3] },
          { provider: "notion.com" },
          { id: "c3", provider: "notion.com", member: "not-a-did" },
        ],
      }),
    ).toEqual([
      { id: "c1", provider: "notion.com", name: "Notion", status: "active", actions: ["proxy"], member: "did:plc:a", account: "a@x.com" },
      { id: "c2", provider: "notion.com", actions: ["proxy"] },
      { id: "c3", provider: "notion.com" },
    ]);
    expect(parseConnections({})).toEqual([]);
  });

  it("reads with active Notion member connections that allow proxy", () => {
    const all = parseConnections({
      connections: [
        { id: "z", provider: "notion.com", actions: ["proxy"], member: "did:plc:b" },
        { id: "org", provider: "notion.com", actions: ["proxy"] },
        { id: "slack", provider: "slack.com", actions: ["proxy"], member: "did:plc:a" },
        { id: "tok", provider: "notion.com", actions: ["token"], member: "did:plc:a" },
        { id: "old", provider: "notion.com", actions: ["proxy"], member: "did:plc:a", status: "needs_reauth" },
        { id: "a", provider: "notion.com", actions: ["proxy"], member: "did:plc:a" },
      ],
    });
    expect(memberConnections(all).map((c) => c.id)).toEqual(["a", "z"]);
  });

  it("lists and proxies through pear's credential XRPCs", async () => {
    const seen: { path: string; body?: any }[] = [];
    const sources = pearNotionSources(async (path, init) => {
      seen.push({ path, body: init.body ? JSON.parse(String(init.body)) : undefined });
      if (path.includes("listUsable")) {
        return Response.json({ connections: [{ id: "c1", provider: "notion.com", member: "did:plc:a" }] });
      }
      return Response.json({ status: 200, headers: [{ name: "content-type", value: "application/json" }], body: '{"ok":true}' });
    });
    expect(await sources.connections()).toEqual([{ id: "c1", provider: "notion.com", member: "did:plc:a" }]);
    const res = await sources.fetch("c1")("/v1/users/me", { headers: { "notion-version": "2026-12-01" } });
    expect(await res.json()).toEqual({ ok: true });
    // Named, so pear says when the group's session may use none of them.
    expect(seen[0]!.path).toBe("/xrpc/network.habitat.credential.listUsable?provider=notion.com");
    expect(seen[1]).toMatchObject({
      path: "/xrpc/network.habitat.credential.proxy",
      body: { connection: "c1", method: "GET", path: "/v1/users/me", headers: [{ name: "notion-version", value: "2026-12-01" }] },
    });
  });
});
