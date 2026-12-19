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
// full set anyway. It runs in bounded steps, one queue message each: `sync`
// starts it, one `sync.list` per page of each connection's search records
// what it found in GroupState, and the last connection to finish enqueues
// `sync.settle`, which groups the pages by readers and writes. Content work
// writes records and creates and deletes spaces; access work sets each
// space's readers, which its key fixes, and never writes records. The host
// polls every few minutes, offers "Sync now", and syncs when a member shares
// or stops sharing; each enqueues syncStart(). A sync supersedes any sync
// still running (setting `sync:current`): the older one's messages do
// nothing, and its settle, if it is already running, stops at its next page.
// Settles never overlap: each holds the group's settle lease (GroupState's
// acquireLease) from before its first write until its last has returned, and
// one that finds it held is retried by the queue.
// See docs/superpowers/specs/2026-12-18-notion-connector-design.md.

import type { Connector, Did, GroupContext, Lane, RecordPut } from "@habitat-network/connector-sdk";
import {
  ConnectionUnavailable,
  isSpaceNotFound,
  RetryAfter,
  spaceUri,
} from "@habitat-network/connector-sdk";

import {
  blocksText,
  GONE,
  inTrash,
  memberConnections,
  NotionClient,
  pageTitle,
  type NotionPage,
  type NotionParent,
  type NotionSettings,
  type NotionSources,
  type Page,
} from "./source.ts";

const NS = "network.habitat.connector.notion";
export const PAGES_SPACE_TYPE = `${NS}.pages`;
export const PAGE_COLLECTION = `${NS}.page`;

export type ContentBody =
  /** Starts a sync. */
  | { t: "sync" }
  /** One page of one member connection's search. */
  | { t: "sync.list"; sync: string; connection: string; cursor?: string }
  /** Groups the pages the sync found by readers, and writes. */
  | { t: "sync.settle"; sync: string };
export type AccessBody = { t: "space.access"; skey: string; readers: Did[] };
export type NotionBody = ContentBody | AccessBody;

export type Work = { lane: Lane; body: NotionBody };

/** Where a page's record is, as of the last settle that wrote it. */
interface Home {
  /** Its space's key. */
  skey: string;
  /** Notion's last_edited_time when the record was written; none while it is being moved. */
  edited?: string;
  /**
   * Other spaces that may still hold a copy: set while a move runs, so it
   * stays only when the move failed part-way. A page with any is read and
   * written again.
   */
  from?: string[];
}

/** Every space a page's record may be in. */
const homeSpaces = (home: Home | undefined): string[] =>
  home ? [home.skey, ...(home.from ?? [])] : [];

const PAGES_SCOPE = "pages";
const SPACES_SCOPE = "spaces";
const homeSetting = (id: string) => `home:${id}`;

// A sync's bookkeeping, cleared when it settles. Its id is a generation of
// SYNC_GENERATION, so claiming it picks the one message that settles it.
const SYNC_GENERATION = "notion.sync";
/** The newest sync's id; any other sync's messages do nothing. */
const CURRENT_SYNC = "sync:current";
/**
 * Scope: the ids of syncs started and not yet cleared. An id leaves it only
 * once, so a sync not in it is over, whatever any slower message does.
 */
const SYNCS_SCOPE = "syncs";
/**
 * Scope: the ids of syncs that settled, so a settle delivered again does
 * nothing. Per id, not one setting: an older settle finishing late can't
 * mark a newer sync unsettled.
 */
const SETTLED_SCOPE = "settled";
/**
 * The lease a settle holds while it runs. A holder that died without
 * releasing it loses it after SETTLE_LEASE_MS, longer than a queue consumer
 * may run (15 minutes).
 */
const SETTLE_LEASE = "notion.settle";
export const SETTLE_LEASE_MS = 20 * 60 * 1000;
/** How soon a settle that found another running is tried again. */
const SETTLE_BUSY_SECONDS = 30;
/** Scope: the connections whose search has not finished. */
const pendingScope = (sync: string) => `pending:${sync}`;
/** Scope: the ids of the pages found. */
const foundScope = (sync: string) => `found:${sync}`;
/** Scope: the members whose connections found a page. */
const readersScope = (sync: string, id: string) => `found:${sync}:${id}`;
/** Setting: the first connection that found a page, to read it with. */
const viaSetting = (sync: string, id: string) => `via:${sync}:${id}`;
/** Setting: a page's last_edited_time as search returned it. */
const editedSetting = (sync: string, id: string) => `edited:${sync}:${id}`;

/** The URI pear gives a space; for writing or deleting without creating it. */
const pagesSpace = (group: Did, skey: string) => spaceUri(group, PAGES_SPACE_TYPE, skey);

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

export interface NotionConnectorOptions {
  /** Where a group's Notion is read: its connections, and requests through each. */
  sources(ctx: GroupContext): NotionSources;
}

export function createNotionConnector(opts: NotionConnectorOptions): Connector<NotionBody> {
  const isCurrent = async (ctx: GroupContext, sync: string) =>
    (await ctx.state.getSetting<string>(CURRENT_SYNC)) === sync &&
    (await ctx.state.isKnown(SYNCS_SCOPE, sync)) &&
    !(await ctx.state.isKnown(SETTLED_SCOPE, sync));

  const clientFor = async (ctx: GroupContext, connection: string) => {
    const settings = await ctx.state.getSetting<NotionSettings>("source");
    return new NotionClient(opts.sources(ctx).fetch(connection), settings?.pageSize);
  };

  async function startSync(ctx: GroupContext<"content">): Promise<void> {
    const connections = memberConnections(await opts.sources(ctx).connections());
    // Each connection stands for its member: the identities a reader may be.
    await ctx.state.setIdentities(Object.fromEntries(connections.map((c) => [c.id, c.member])));
    const sync = String(await ctx.state.nextGeneration(SYNC_GENERATION));
    await ctx.state.remember(SYNCS_SCOPE, sync);
    for (const c of connections) await ctx.state.remember(pendingScope(sync), c.id);
    await ctx.state.setSetting(CURRENT_SYNC, sync);
    if (connections.length === 0) return listed(ctx, sync);
    for (const c of connections) {
      await ctx.enqueue("content", { t: "sync.list", sync, connection: c.id } satisfies ContentBody);
    }
  }

  async function list(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "sync.list" }>,
  ): Promise<void> {
    const { sync, connection } = body;
    if (!(await isCurrent(ctx, sync))) return;
    const member = (await ctx.state.identities())[connection];
    if (!member) return finished(ctx, sync, connection);
    let found: Page<NotionPage>;
    try {
      found = await (await clientFor(ctx, connection)).searchPages(body.cursor);
    } catch (err) {
      // Unshared, disconnected, revoked in Notion, or the member left:
      // their connection reaches nothing now.
      if (!(err instanceof ConnectionUnavailable)) throw err;
      console.warn("notion connector: connection unavailable", {
        group: ctx.group,
        connection,
        error: err.message,
      });
      return finished(ctx, sync, connection);
    }
    for (const page of found.items) {
      if (inTrash(page)) continue;
      const id = normalizeId(page.id);
      await ctx.state.remember(foundScope(sync), id);
      await ctx.state.remember(readersScope(sync, id), member);
      if (!(await ctx.state.getSetting<string>(viaSetting(sync, id)))) {
        await ctx.state.setSetting(viaSetting(sync, id), connection);
      }
      if (page.last_edited_time) {
        await ctx.state.setSetting(editedSetting(sync, id), page.last_edited_time);
      }
    }
    // Superseded while searching: what was just recorded is nobody's.
    if (!(await isCurrent(ctx, sync))) return clearSync(ctx, sync);
    if (found.nextCursor) {
      await ctx.enqueue("content", {
        t: "sync.list",
        sync,
        connection,
        cursor: found.nextCursor,
      } satisfies ContentBody);
      return;
    }
    return finished(ctx, sync, connection);
  }

  /** A connection's search is done; the last one to finish enqueues the settle. */
  async function finished(ctx: GroupContext<"content">, sync: string, connection: string) {
    await ctx.state.forget(pendingScope(sync), connection);
    return listed(ctx, sync);
  }

  async function listed(ctx: GroupContext<"content">, sync: string): Promise<void> {
    if ((await ctx.state.keys(pendingScope(sync))).length > 0) return;
    // Two connections can finish at once and both see none pending: the
    // claim, one state call, lets exactly one of them settle.
    if (!(await ctx.state.claimGeneration(SYNC_GENERATION, Number(sync)))) return;
    // A settle lost after the claim (the enqueue fails) is never retried:
    // deliberate, as the next poll's sync settles instead.
    await ctx.enqueue("content", { t: "sync.settle", sync } satisfies ContentBody);
  }

  /** A newer sync took over while a settle ran. */
  class Superseded extends Error {}

  /**
   * Settles sync, if it is current, under the group's settle lease: at most
   * one settle runs in a group at a time, so what one reads of a page's home
   * and of pear is what the one before it left. The lease goes back only
   * once this settle's last call has returned, whether it finished, failed
   * or was superseded. A settle that finds it held writes nothing and asks
   * the queue to run it again shortly.
   */
  async function settle(ctx: GroupContext<"content">, sync: string): Promise<void> {
    // Nothing to settle, so nothing to wait for.
    if (!(await isCurrent(ctx, sync))) return;
    const holder = crypto.randomUUID();
    if (!(await ctx.state.acquireLease(SETTLE_LEASE, holder, SETTLE_LEASE_MS))) {
      throw new RetryAfter(SETTLE_BUSY_SECONDS, "notion connector: another settle is running");
    }
    try {
      await settleCurrent(ctx, sync);
    } catch (err) {
      // It stops there; the newer sync's settle decides, and clears this
      // sync's bookkeeping.
      if (!(err instanceof Superseded)) throw err;
    } finally {
      await ctx.state.releaseLease(SETTLE_LEASE, holder);
    }
  }

  /**
   * Settles sync, holding the settle lease; throws Superseded if it finds
   * the sync no longer current. That is checked at the start, before each
   * page's move and before the removals: a settle overtaken by a newer sync
   * stops early rather than write reader sets that are out of date, and
   * what it wrote till then the newer sync's settle, which runs after it,
   * puts right.
   */
  async function settleCurrent(ctx: GroupContext<"content">, sync: string): Promise<void> {
    const current = async () => {
      if (!(await isCurrent(ctx, sync))) throw new Superseded();
    };
    await current();
    const pagesCrawl = await ctx.state.beginCrawl(PAGES_SCOPE);
    const spacesCrawl = await ctx.state.beginCrawl(SPACES_SCOPE);
    const clients = new Map<string, NotionClient>();

    const spaces = new Map<string, Did[]>();
    for (const id of await ctx.state.keys(foundScope(sync))) {
      const readers = (await ctx.state.keys(readersScope(sync, id))) as Did[];
      const skey = await readersKey(readers);
      const prev = await ctx.state.getSetting<Home>(homeSetting(id));
      const edited = await ctx.state.getSetting<string>(editedSetting(sync, id));
      if (prev && !prev.from?.length && prev.skey === skey && edited && prev.edited === edited) {
        // Unchanged, and read by the same members.
        spaces.set(skey, readers);
        await ctx.state.markSeen(pagesCrawl, [id]);
        continue;
      }
      const via = await ctx.state.getSetting<string>(viaSetting(sync, id));
      // Cleared under it by a late list of this sync, which found it
      // superseded: the check before any write stops this settle.
      if (readers.length === 0 || !via) continue;
      let client = clients.get(via);
      if (!client) clients.set(via, (client = await clientFor(ctx, via)));
      let page: NotionPage | typeof GONE;
      let blocks: Awaited<ReturnType<NotionClient["allChildren"]>>;
      try {
        page = await client.getPage(id);
        blocks = page === GONE ? GONE : await client.allChildren(id);
      } catch (err) {
        // The connection that found it went since: keep the page as it is
        // until the next sync, which reads it with another or removes it.
        if (!(err instanceof ConnectionUnavailable)) throw err;
        if (prev) {
          await ctx.state.markSeen(pagesCrawl, [id]);
          await ctx.state.markSeen(spacesCrawl, homeSpaces(prev));
        }
        continue;
      }
      // Gone since search listed it: left unseen, so removed below.
      if (page === GONE || blocks === GONE) continue;
      await current();
      // The move can fail part-way and be picked up by a later settle,
      // maybe with other readers. So before the first write the page and
      // its new space are known, and home names every space the record may
      // be in, with no edited time: whichever settle comes next reads the
      // page again, and a crawl that no longer finds it removes it.
      const olds = homeSpaces(prev).filter((k) => k !== skey);
      await ctx.state.markSeen(pagesCrawl, [id]);
      await ctx.state.setSetting(homeSetting(id), {
        skey,
        ...(olds.length ? { from: olds } : {}),
      } satisfies Home);
      if (!spaces.has(skey)) {
        await ctx.state.markSeen(spacesCrawl, [skey]);
        await ctx.pear.createRelationSpace(PAGES_SPACE_TYPE, skey);
        spaces.set(skey, readers);
      }
      // Out of its old spaces before it is in the new one.
      for (const old of olds) await deletePage(ctx, old, id);
      await ctx.pear.putRecords(pagesSpace(ctx.group, skey), [pageRecord(page, blocksText(blocks))]);
      await ctx.state.setSetting(homeSetting(id), {
        skey,
        ...(page.last_edited_time ? { edited: page.last_edited_time } : {}),
      } satisfies Home);
    }

    // From here on this settle removes what its sync did not find.
    await current();
    // Every space in use gets its readers (fixed by its key; setting them
    // again repairs a space whose access work was lost).
    for (const [skey, readers] of spaces) {
      await ctx.state.markSeen(spacesCrawl, [skey]);
      await ctx.enqueue("access", { t: "space.access", skey, readers } satisfies AccessBody);
    }

    // Pages no connection returns any more.
    for (const id of await ctx.state.finishCrawl(pagesCrawl)) {
      const home = await ctx.state.getSetting<Home>(homeSetting(id));
      for (const skey of homeSpaces(home)) await deletePage(ctx, skey, id);
      await ctx.state.setSetting(homeSetting(id), undefined);
    }
    // Spaces with no page left.
    for (const skey of await ctx.state.finishCrawl(spacesCrawl)) {
      await ctx.pear.deleteSpace(pagesSpace(ctx.group, skey));
    }

    // Settled: a settle delivered again does nothing, so the bookkeeping can go.
    await ctx.state.remember(SETTLED_SCOPE, sync);
    const ids = new Set([
      ...(await ctx.state.keys(SYNCS_SCOPE)),
      ...(await ctx.state.keys(SETTLED_SCOPE)),
    ]);
    for (const older of ids) {
      // A newer sync may have started meanwhile; its bookkeeping stays.
      if (Number(older) <= Number(sync)) await clearSync(ctx, older);
    }
  }

  /**
   * Forgets a sync's bookkeeping. Its ids go last, so a crash midway leaves
   * it to the next settle, and a sync no longer in SYNCS_SCOPE is never
   * current again.
   */
  async function clearSync(ctx: GroupContext, sync: string): Promise<void> {
    for (const id of await ctx.state.keys(foundScope(sync))) {
      await ctx.state.forgetScope(readersScope(sync, id));
      await ctx.state.setSetting(viaSetting(sync, id), undefined);
      await ctx.state.setSetting(editedSetting(sync, id), undefined);
    }
    await ctx.state.forgetScope(foundScope(sync));
    await ctx.state.forgetScope(pendingScope(sync));
    await ctx.state.forget(SYNCS_SCOPE, sync);
    await ctx.state.forget(SETTLED_SCOPE, sync);
  }

  /** Deletes a page's record from a space; a space already deleted holds none. */
  async function deletePage(ctx: GroupContext<"content">, skey: string, id: string): Promise<void> {
    try {
      await ctx.pear.deleteRecords(pagesSpace(ctx.group, skey), [{ collection: PAGE_COLLECTION, rkey: id }]);
    } catch (err) {
      if (!isSpaceNotFound(err)) throw err;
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
          return startSync(ctx);
        case "sync.list":
          return list(ctx, body);
        case "sync.settle":
          return settle(ctx, body.sync);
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
