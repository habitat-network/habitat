// The Notion connector's handlers: mirror the org's Notion pages that its
// members shared with Habitat, each read by the members whose own Notion
// connections reach it.
//
// Notion's API never says who can read a page. Each member signs in to
// Notion and, in Notion's page picker, chooses the pages Habitat's
// integration reaches (a chosen page brings its children). A member who
// lets the org's connectors read with that connection (pear's `shared`)
// appears in the group's usable connections with `member` set. A page's
// readers are the members whose connections' search returns it: at most
// what each can see in Notion, and only what each chose to share. An org
// connection (no member) stands for nobody and is not read.
//
// Spaces (relationspaces), one per reader set:
// - pages (keyed by a hash of the sorted reader DIDs): the page records of
//   every page whose readers are exactly that set, and a user relation to
//   each reader.
// A page whose reader set changes moves: deleted from its old space, then
// put in its new one. A space left with no pages is deleted.
//
// A sync re-reads everything (search per connection, then each page whose
// last_edited_time or space changed): removals and reader changes need the
// full set anyway. Content work writes records and creates and deletes
// spaces; access work sets each space's readers, which its key fixes, and
// never writes records. The host polls every few minutes and offers "Sync
// now"; both enqueue syncStart(). A sync supersedes any sync still running
// (GroupState crawls), so only the newest one removes pages and spaces.
// See docs/superpowers/specs/2026-12-18-notion-connector-design.md.

import type { Connector, Did, GroupContext, Lane, RecordPut } from "@habitat-network/connector-sdk";
import { ConnectionUnavailable, PearError } from "@habitat-network/connector-sdk";

import {
  blocksText,
  GONE,
  memberConnections,
  NotionClient,
  pageTitle,
  type NotionPage,
  type NotionParent,
  type NotionSettings,
  type NotionSources,
} from "./source.ts";

const NS = "network.habitat.connector.notion";
export const PAGES_SPACE_TYPE = `${NS}.pages`;
export const PAGE_COLLECTION = `${NS}.page`;

export type ContentBody = { t: "sync" };
export type AccessBody = { t: "space.access"; skey: string; readers: Did[] };
export type NotionBody = ContentBody | AccessBody;

export type Work = { lane: Lane; body: NotionBody };

/** Where a page's record is, as of the last sync that wrote it. */
interface Home {
  /** Its space's key. */
  skey: string;
  /** Notion's last_edited_time when the record was written. */
  edited?: string;
}

const PAGES_SCOPE = "pages";
const SPACES_SCOPE = "spaces";
const homeSetting = (id: string) => `home:${id}`;

/** The URI pear gives a space; for writing or deleting without creating it. */
const pagesSpace = (group: Did, skey: string) => `at:space/${group}/${PAGES_SPACE_TYPE}/${skey}`;

/** A sync: on start, on the host's poll, and on "Sync now". */
export function syncStart(): Work[] {
  return [{ lane: "content", body: { t: "sync" } }];
}

/**
 * A Notion id in its dashed, lowercase form (Notion accepts either), which
 * is also the page record's key. Anything else is kept as is.
 */
export function normalizeId(id: string): string {
  const hex = id.replace(/-/g, "").toLowerCase();
  if (!/^[0-9a-f]{32}$/.test(hex)) return id;
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

/**
 * The key of the space for a reader set: the first 128 bits of the SHA-256
 * of the sorted, distinct DIDs, one per line, in hex. The same set always
 * gives the same key.
 */
export async function readersKey(readers: readonly Did[]): Promise<string> {
  const text = [...new Set(readers)].sort().join("\n");
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(text));
  return [...new Uint8Array(digest).slice(0, 16)]
    .map((b) => b.toString(16).padStart(2, "0"))
    .join("");
}

/** The record's parent: Notion's parent type, and the id it names (none for the workspace). */
function parentOf(p: NotionParent | undefined): { type: string; id?: string } {
  if (!p?.type) return { type: "workspace" };
  const id = p[p.type];
  return typeof id === "string" ? { type: p.type, id: normalizeId(id) } : { type: p.type };
}

function pageRecord(page: NotionPage, text: string): RecordPut {
  const id = normalizeId(page.id);
  const value: Record<string, unknown> = {
    $type: PAGE_COLLECTION,
    id,
    title: pageTitle(page),
    parent: parentOf(page.parent),
    text,
  };
  if (page.url) value.url = page.url;
  if (page.last_edited_time) value.lastEditedTime = page.last_edited_time;
  return { collection: PAGE_COLLECTION, rkey: id, value };
}

const isSpaceNotFound = (err: unknown) => err instanceof PearError && err.error === "SpaceNotFound";

export interface NotionConnectorOptions {
  /** Where a group's Notion is read: its connections, and requests through each. */
  sources(ctx: GroupContext): NotionSources;
}

export function createNotionConnector(opts: NotionConnectorOptions): Connector<NotionBody> {
  /** What a sync found: per page, its readers and a connection that reaches it. */
  interface Found {
    readers: Set<Did>;
    /** The first connection (by id) that returned it, to read it with. */
    client: NotionClient;
    /** The page as search returned it. */
    page: NotionPage;
  }

  async function sync(ctx: GroupContext<"content">): Promise<void> {
    const sources = opts.sources(ctx);
    const settings = await ctx.state.getSetting<NotionSettings>("source");
    const connections = memberConnections(await sources.connections());
    // Each connection stands for its member: the identities a reader may be.
    await ctx.state.setIdentities(Object.fromEntries(connections.map((c) => [c.id, c.member])));

    const pagesCrawl = await ctx.state.beginCrawl(PAGES_SCOPE);
    const spacesCrawl = await ctx.state.beginCrawl(SPACES_SCOPE);

    const found = new Map<string, Found>();
    for (const c of connections) {
      const client = new NotionClient(sources.fetch(c.id), settings?.pageSize);
      let pages: NotionPage[];
      try {
        pages = await client.allPages();
      } catch (err) {
        // Unshared, disconnected, revoked in Notion, or the member left:
        // their connection reaches nothing now.
        if (!(err instanceof ConnectionUnavailable)) throw err;
        console.warn("notion connector: connection unavailable", {
          group: ctx.group,
          connection: c.id,
          error: err.message,
        });
        continue;
      }
      for (const page of pages) {
        const id = normalizeId(page.id);
        const f = found.get(id) ?? { readers: new Set<Did>(), client, page };
        f.readers.add(c.member);
        found.set(id, f);
      }
    }

    const spaces = new Map<string, Did[]>();
    for (const [id, f] of found) {
      const readers = [...f.readers].sort();
      const skey = await readersKey(readers);
      const prev = await ctx.state.getSetting<Home>(homeSetting(id));
      const edited = f.page.last_edited_time;
      if (prev && prev.skey === skey && edited && prev.edited === edited) {
        // Unchanged, and read by the same members.
        spaces.set(skey, readers);
        await ctx.state.markSeen(pagesCrawl, [id]);
        continue;
      }
      const page = await f.client.getPage(id);
      const blocks = page === GONE ? GONE : await f.client.allChildren(id);
      // Gone since search listed it: left unseen, so removed below.
      if (page === GONE || blocks === GONE) continue;
      if (!spaces.has(skey)) {
        await ctx.pear.createRelationSpace(PAGES_SPACE_TYPE, skey);
        spaces.set(skey, readers);
      }
      if (prev && prev.skey !== skey) {
        // Its readers changed: out of the old space before it is in the new one.
        await ctx.pear.deleteRecords(pagesSpace(ctx.group, prev.skey), [
          { collection: PAGE_COLLECTION, rkey: id },
        ]);
      }
      await ctx.pear.putRecords(pagesSpace(ctx.group, skey), [pageRecord(page, blocksText(blocks))]);
      await ctx.state.setSetting(homeSetting(id), {
        skey,
        ...(page.last_edited_time ? { edited: page.last_edited_time } : {}),
      } satisfies Home);
      await ctx.state.markSeen(pagesCrawl, [id]);
    }

    // Every space in use gets its readers (fixed by its key; setting them
    // again repairs a space whose access work was lost).
    for (const [skey, readers] of spaces) {
      await ctx.state.markSeen(spacesCrawl, [skey]);
      await ctx.enqueue("access", { t: "space.access", skey, readers } satisfies AccessBody);
    }

    // Pages no connection returns any more.
    for (const id of await ctx.state.finishCrawl(pagesCrawl)) {
      const home = await ctx.state.getSetting<Home>(homeSetting(id));
      if (home) {
        await ctx.pear.deleteRecords(pagesSpace(ctx.group, home.skey), [
          { collection: PAGE_COLLECTION, rkey: id },
        ]);
      }
      await ctx.state.setSetting(homeSetting(id), undefined);
    }
    // Spaces with no page left.
    for (const skey of await ctx.state.finishCrawl(spacesCrawl)) {
      await ctx.pear.deleteSpace(pagesSpace(ctx.group, skey));
    }
  }

  async function spaceAccess(ctx: GroupContext<"access">, body: AccessBody): Promise<void> {
    const readers = [...new Set(body.readers)].sort();
    if ((await readersKey(readers)) !== body.skey) {
      throw new Error(`notion connector: readers do not match space ${body.skey}`);
    }
    try {
      await ctx.pear.setReadRelations(pagesSpace(ctx.group, body.skey), {
        users: readers,
        spaces: [],
      });
    } catch (err) {
      // Its last page moved or went since: the space was deleted.
      if (!isSpaceNotFound(err)) throw err;
    }
  }

  return {
    async handleContent(ctx, body) {
      switch (body.t) {
        case "sync":
          return sync(ctx);
        default:
          throw new Error(`notion connector: no content handler for ${JSON.stringify(body)}`);
      }
    },
    async handleAccess(ctx, body) {
      switch (body.t) {
        case "space.access":
          return spaceAccess(ctx, body);
        default:
          throw new Error(`notion connector: no access handler for ${JSON.stringify(body)}`);
      }
    },
  };
}
