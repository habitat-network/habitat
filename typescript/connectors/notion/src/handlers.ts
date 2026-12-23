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
// polls every few minutes (syncPoll()), and offers "Sync now" and syncs when
// a member shares or stops sharing (syncStart()). A sync supersedes any sync
// still running (setting `sync:current`): the older one's messages do
// nothing, and its settle, if it is already running, stops at its next page.
// A poll's sync does not, while the running one made a step in the last
// SYNC_FRESH_MS: otherwise a sync that takes longer than the poll's interval
// would never settle.
// Settles never overlap: each holds the group's settle lease (GroupState's
// acquireLease) from before its first write until its last has returned, and
// one that finds it held is retried by the queue.
//
// Each call to GroupState is a subrequest to the group's Durable Object, and
// an invocation may make a limited number (10,000 by default). So a search
// page's findings are recorded in one call, the settle reads them in one,
// makes at most three calls per page it writes, and a sync's bookkeeping is
// all under one scope, forgotten in one.
// See docs/superpowers/specs/2026-12-18-notion-connector-design.md.

import type { Connector, Did, GroupContext, Lane, RecordPut } from "@habitat-network/connector-sdk";
import {
  ConnectionUnavailable,
  isSpaceNotFound,
  RetryAfter,
  spaceUri,
  tryEach,
  type StateCall,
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
  /** Starts a sync; a poll's leaves a sync that is still making steps to finish. */
  | { t: "sync"; poll?: true }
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
/** How many keys or calls go to GroupState at once. */
const STATE_CHUNK = 500;

function chunks<T>(items: readonly T[], size = STATE_CHUNK): T[][] {
  const out: T[][] = [];
  for (let i = 0; i < items.length; i += size) out.push(items.slice(i, i + size));
  return out;
}

// A sync's bookkeeping, cleared when it settles. Its id is a generation of
// SYNC_GENERATION, so claiming it picks the one message that settles it.
const SYNC_GENERATION = "notion.sync";
/** The newest sync's id; any other sync's messages do nothing. */
const CURRENT_SYNC = "sync:current";
/**
 * The current sync's last step: `{ sync, at }`, at in ms. A poll leaves a
 * sync alone while its last step is newer than SYNC_FRESH_MS.
 */
const ACTIVE_SYNC = "sync:active";
/**
 * How long after its last step a sync still counts as running, to a poll. A
 * step is one queue message, which runs 15 minutes at most; a sync silent
 * for longer has lost a message, and the next poll's sync replaces it.
 */
export const SYNC_FRESH_MS = 15 * 60 * 1000;
/**
 * Scope: the ids of syncs started and not yet cleared. An id leaves it only
 * once, so a sync not in it is over, whatever any slower message does.
 * ("syncs", LEGACY_SYNCS_SCOPE, held the syncs whose findings were kept the
 * older way: one still running when this code took over is not in this
 * scope, so it is over, and the next sync starts afresh.)
 */
const SYNCS_SCOPE = "syncs.2";
/**
 * Scope: the ids of syncs that settled, so a settle delivered again does
 * nothing. Per id, not one setting: an older settle finishing late can't
 * mark a newer sync unsettled.
 */
const SETTLED_SCOPE = "settled";
/**
 * The lease a settle holds while it runs, and extends before each page it
 * writes and each removal. A holder that died without releasing it loses it
 * SETTLE_LEASE_MS after its last extension: short, so the settles behind it
 * (retried for about five minutes) get to run, and longer than reading one
 * page from Notion takes.
 */
const SETTLE_LEASE = "notion.settle";
export const SETTLE_LEASE_MS = 2 * 60 * 1000;
/** How soon a settle that found another running is tried again. */
const SETTLE_BUSY_SECONDS = 30;
/**
 * Scope: nothing itself; a sync's bookkeeping is in its sub-scopes, so
 * forgetScope drops it all in one call.
 */
const syncScope = (sync: string) => `sync/${sync}`;
/** Scope: the connections whose search has not finished. */
const pendingScope = (sync: string) => `${syncScope(sync)}/pending`;
/** Scope: what the searches found, one key per page and connection (foundKey). */
const foundScope = (sync: string) => `${syncScope(sync)}/found`;

/** A page as one connection's search returned it. */
interface Found {
  id: string;
  /** The connection, to read the page with, and the member it stands for. */
  connection: string;
  member: Did;
  /** Notion's last_edited_time. */
  edited?: string;
}

const foundKey = (f: Found) => JSON.stringify([f.id, f.connection, f.member, f.edited ?? ""]);

function parseFound(key: string): Found {
  const [id, connection, member, edited] = JSON.parse(key) as [string, string, Did, string];
  return { id, connection, member, ...(edited ? { edited } : {}) };
}

// The bookkeeping of syncs started before a sync's rows were all under one
// scope: cleared by the first settle after.
const LEGACY_SYNCS_SCOPE = "syncs";
const legacyPendingScope = (sync: string) => `pending:${sync}`;
const legacyFoundScope = (sync: string) => `found:${sync}`;
const legacyReadersScope = (sync: string, id: string) => `found:${sync}:${id}`;
const legacyViaSetting = (sync: string, id: string) => `via:${sync}:${id}`;
const legacyEditedSetting = (sync: string, id: string) => `edited:${sync}:${id}`;

/** The URI pear gives a space; for writing or deleting without creating it. */
const pagesSpace = (group: Did, skey: string) => spaceUri(group, PAGES_SPACE_TYPE, skey);

/** A sync now, whatever sync is running: on start, on "Sync now", and when a member's sharing changes. */
export function syncStart(): Work[] {
  return [{ lane: "content", body: { t: "sync" } }];
}

/** The host's poll: a sync, unless one is running and still making steps. */
export function syncPoll(): Work[] {
  return [{ lane: "content", body: { t: "sync", poll: true } }];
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
  /** The clock a sync's steps are timed by, in ms. Default Date.now. */
  now?: () => number;
}

export function createNotionConnector(opts: NotionConnectorOptions): Connector<NotionBody> {
  const now = opts.now ?? Date.now;

  /** The calls that say whether sync is the current one, and what they answered. */
  const currentCalls = (sync: string): StateCall[] => [
    ["getSetting", CURRENT_SYNC],
    ["isKnown", SYNCS_SCOPE, sync],
    ["isKnown", SETTLED_SCOPE, sync],
  ];
  const currentOf = (sync: string, [current, started, settled]: unknown[]) =>
    current === sync && started === true && settled !== true;
  const isCurrent = async (ctx: GroupContext, sync: string) =>
    currentOf(sync, await ctx.state.batch(currentCalls(sync)));
  /** Records that sync made a step now. */
  const stepCall = (sync: string): StateCall => ["setSetting", ACTIVE_SYNC, { sync, at: now() }];

  const clientFor = async (ctx: GroupContext, connection: string) => {
    const settings = await ctx.state.getSetting<NotionSettings>("source");
    return new NotionClient(opts.sources(ctx).fetch(connection), settings?.pageSize);
  };

  /** Whether a sync is running and made a step within SYNC_FRESH_MS. */
  async function syncRunning(ctx: GroupContext): Promise<boolean> {
    const [current, active] = (await ctx.state.batch([
      ["getSetting", CURRENT_SYNC],
      ["getSetting", ACTIVE_SYNC],
    ])) as [string | undefined, { sync: string; at: number } | undefined];
    if (!current || active?.sync !== current) return false;
    if (now() - active.at >= SYNC_FRESH_MS) return false;
    return isCurrent(ctx, current);
  }

  async function startSync(ctx: GroupContext<"content">, poll: boolean): Promise<void> {
    if (poll && (await syncRunning(ctx))) return;
    // The id first: of two syncs starting together, the newer read the
    // connections later.
    const sync = String(await ctx.state.nextGeneration(SYNC_GENERATION));
    const connections = memberConnections(await opts.sources(ctx).connections());
    // Each connection stands for its member: the identities a reader may be.
    const owed = await ctx.state.setIdentities(
      Object.fromEntries(connections.map((c) => [c.id, c.member])),
    );
    // Nothing is staged for them: each sync works its readers out itself.
    await ctx.state.clearRestage(owed);
    await ctx.state.batch([
      ["remember", SYNCS_SCOPE, sync],
      ["rememberAll", pendingScope(sync), connections.map((c) => c.id)],
      ["setSetting", CURRENT_SYNC, sync],
      stepCall(sync),
    ]);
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
      // their connection reaches nothing now, nor what its earlier search
      // pages found.
      if (!(err instanceof ConnectionUnavailable)) throw err;
      console.warn("notion connector: connection unavailable", {
        group: ctx.group,
        connection,
        error: err.message,
      });
      const mine = (await ctx.state.keys(foundScope(sync))).filter(
        (key) => parseFound(key).connection === connection,
      );
      if (mine.length > 0) {
        await ctx.state.batch(mine.map((key): StateCall => ["forget", foundScope(sync), key]));
      }
      return finished(ctx, sync, connection);
    }
    const keys = found.items
      .filter((page) => !inTrash(page))
      .map((page) =>
        foundKey({ id: normalizeId(page.id), connection, member, edited: page.last_edited_time }),
      );
    const after = await ctx.state.batch([
      ["rememberAll", foundScope(sync), keys],
      ...currentCalls(sync),
    ]);
    // Superseded while searching: what was just recorded is nobody's.
    if (!currentOf(sync, after.slice(1))) return clearSyncs(ctx, [sync]);
    if (found.nextCursor) {
      await ctx.state.batch([stepCall(sync)]);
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
    await ctx.state.batch([["forget", pendingScope(sync), connection], stepCall(sync)]);
    return listed(ctx, sync);
  }

  async function listed(ctx: GroupContext<"content">, sync: string): Promise<void> {
    if ((await ctx.state.keys(pendingScope(sync))).length > 0) return;
    // Two connections can finish at once and both see none pending: the
    // claim, one state call, lets exactly one of them settle.
    if (!(await ctx.state.claimGeneration(SYNC_GENERATION, Number(sync)))) return;
    // A settle lost after the claim (the enqueue fails) is never retried:
    // deliberate, as a later poll's sync settles instead.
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
      await settleCurrent(ctx, sync, holder);
    } catch (err) {
      // It stops there; the newer sync's settle decides, and clears this
      // sync's bookkeeping.
      if (!(err instanceof Superseded)) throw err;
    } finally {
      try {
        await ctx.state.releaseLease(SETTLE_LEASE, holder);
      } catch (err) {
        // The settle's own outcome stands; the lease runs out by itself.
        console.error("notion connector: the settle lease was not released", {
          group: ctx.group,
          error: err instanceof Error ? err.message : String(err),
        });
      }
    }
  }

  /**
   * Settles sync, holding the settle lease as holder; throws Superseded if
   * it finds the sync no longer current. That is checked at the start,
   * before each page's move and before the removals: a settle overtaken by
   * a newer sync stops early rather than write reader sets that are out of
   * date, and what it wrote till then the newer sync's settle, which runs
   * after it, puts right. Each check also extends the lease; a settle that
   * finds it lost (it took longer than SETTLE_LEASE_MS over one page, and
   * another settle began) stops before its next write and is run again.
   */
  async function settleCurrent(
    ctx: GroupContext<"content">,
    sync: string,
    holder: string,
  ): Promise<void> {
    const extend: StateCall = ["acquireLease", SETTLE_LEASE, holder, SETTLE_LEASE_MS];
    const held = (ok: unknown) => {
      if (ok !== true) {
        throw new RetryAfter(SETTLE_BUSY_SECONDS, "notion connector: the settle lease was lost");
      }
    };
    /** Stops a settle that is superseded or lost the lease; else it holds the lease anew. */
    const current = async () => {
      const out = await ctx.state.batch([...currentCalls(sync), extend]);
      if (!currentOf(sync, out)) throw new Superseded();
      held(out[3]);
    };
    const homesOf = async (ids: string[]) => {
      const homes = new Map<string, Home | undefined>();
      for (const part of chunks(ids)) {
        const out = await ctx.state.batch(
          part.map((id): StateCall => ["getSetting", homeSetting(id)]),
        );
        part.forEach((id, i) => homes.set(id, out[i] as Home | undefined));
      }
      return homes;
    };

    await current();
    await ctx.state.batch([stepCall(sync)]);
    // What the searches found, by page: its readers, and a connection and
    // the newest edit time that found it.
    const pages = new Map<string, { readers: Set<Did>; via: string; edited?: string }>();
    for (const f of (await ctx.state.keys(foundScope(sync))).map(parseFound)) {
      const page = pages.get(f.id);
      if (!page) {
        pages.set(f.id, { readers: new Set([f.member]), via: f.connection, edited: f.edited });
        continue;
      }
      page.readers.add(f.member);
      if (f.connection < page.via) page.via = f.connection;
      if (f.edited && (!page.edited || f.edited > page.edited)) page.edited = f.edited;
    }
    const homes = await homesOf([...pages.keys()]);
    const clients = new Map<string, NotionClient>();

    // The pages and spaces this settle keeps; the rest are removed below.
    const keptPages: string[] = [];
    const keptSpaces = new Set<string>();
    const spaces = new Map<string, Did[]>();
    for (const [id, found] of pages) {
      const readers = [...found.readers].sort();
      const skey = await readersKey(readers);
      const prev = homes.get(id);
      const { edited, via } = found;
      if (prev && !prev.from?.length && prev.skey === skey && edited && prev.edited === edited) {
        // Unchanged, and read by the same members.
        spaces.set(skey, readers);
        keptPages.push(id);
        continue;
      }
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
          keptPages.push(id);
          for (const k of homeSpaces(prev)) keptSpaces.add(k);
        }
        continue;
      }
      // Gone since search listed it: not kept, so removed below.
      if (page === GONE || blocks === GONE) continue;
      await current();
      // The move can fail part-way and be picked up by a later settle,
      // maybe with other readers. So before the first write the page and
      // its new space are known, and home names every space the record may
      // be in, with no edited time: whichever settle comes next reads the
      // page again, and a crawl that no longer finds it removes it.
      const olds = homeSpaces(prev).filter((k) => k !== skey);
      const fresh = !spaces.has(skey);
      await ctx.state.batch([
        ["remember", PAGES_SCOPE, id],
        ["setSetting", homeSetting(id), { skey, ...(olds.length ? { from: olds } : {}) } satisfies Home],
        ...(fresh ? [["remember", SPACES_SCOPE, skey] satisfies StateCall] : []),
      ]);
      keptPages.push(id);
      if (fresh) {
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

    // From here on this settle removes what its sync did not find: a crawl
    // of the pages and one of the spaces, each having seen what is kept.
    // They begin here, past the last point a superseded settle stops at, so
    // such a settle leaves no crawl behind.
    await current();
    for (const skey of spaces.keys()) keptSpaces.add(skey);
    const [pagesCrawl, spacesCrawl] = (await ctx.state.batch([
      ["beginCrawl", PAGES_SCOPE],
      ["beginCrawl", SPACES_SCOPE],
    ])) as [string, string];
    for (const part of chunks(keptPages)) await ctx.state.markSeen(pagesCrawl, part);
    for (const part of chunks([...keptSpaces])) await ctx.state.markSeen(spacesCrawl, part);
    // Every space in use gets its readers (fixed by its key; setting them
    // again repairs a space whose access work was lost).
    for (const part of chunks([...spaces])) {
      for (const [skey, readers] of part) {
        await ctx.enqueue("access", { t: "space.access", skey, readers } satisfies AccessBody);
      }
      held(await ctx.state.acquireLease(SETTLE_LEASE, holder, SETTLE_LEASE_MS));
    }

    // Each removal is forgotten once made, and extends the lease either way.
    // One that fails holds up no other; the retry makes it. Not removeGone:
    // only a settle adds pages and spaces, and the lease keeps others out,
    // so none can come back meanwhile and need no asking about.
    const removal = async (remove: () => Promise<void>, forget: StateCall) => {
      try {
        await remove();
      } catch (err) {
        held(await ctx.state.acquireLease(SETTLE_LEASE, holder, SETTLE_LEASE_MS));
        throw err;
      }
      held((await ctx.state.batch([extend, forget]))[0]);
    };
    // Pages no connection returns any more.
    const gone = await ctx.state.finishCrawl(pagesCrawl);
    const goneHomes = await homesOf(gone);
    const pageFailed = await tryEach(gone, (id) =>
      removal(
        async () => {
          for (const skey of homeSpaces(goneHomes.get(id))) await deletePage(ctx, skey, id);
        },
        ["forgetGone", pagesCrawl, [id], { [id]: [["setSetting", homeSetting(id), undefined]] }],
      ),
    );
    // Spaces with no page left.
    const emptied = await ctx.state.finishCrawl(spacesCrawl);
    const spaceFailed = await tryEach(emptied, (skey) =>
      removal(
        () => ctx.pear.deleteSpace(pagesSpace(ctx.group, skey)),
        ["forgetGone", spacesCrawl, [skey]],
      ),
    );
    // Not settled then: a settled sync is never settled again.
    const failed = pageFailed ?? spaceFailed;
    if (failed) throw failed.error;

    // Settled: a settle delivered again does nothing, so the bookkeeping can go.
    await ctx.state.remember(SETTLED_SCOPE, sync);
    const [, , started, settled, legacy] = (await ctx.state.batch([
      ["endCrawl", pagesCrawl],
      ["endCrawl", spacesCrawl],
      ["keys", SYNCS_SCOPE],
      ["keys", SETTLED_SCOPE],
      ["keys", LEGACY_SYNCS_SCOPE],
    ])) as [void, void, string[], string[], string[]];
    // A newer sync may have started meanwhile; its bookkeeping stays.
    const older = [...new Set([...started, ...settled])].filter((n) => Number(n) <= Number(sync));
    await clearSyncs(ctx, older);
    for (const n of legacy) await clearLegacySync(ctx, n);
  }

  /**
   * Forgets the syncs' bookkeeping, in one call however much each found.
   * Its ids go last, so a crash midway leaves it to the next settle, and a
   * sync no longer in SYNCS_SCOPE is never current again.
   */
  async function clearSyncs(ctx: GroupContext, syncs: string[]): Promise<void> {
    if (syncs.length === 0) return;
    await ctx.state.batch(
      syncs.flatMap((sync): StateCall[] => [
        ["forgetScope", syncScope(sync)],
        ["forget", SYNCS_SCOPE, sync],
        ["forget", SETTLED_SCOPE, sync],
      ]),
    );
  }

  /** Forgets what a sync started before syncScope left behind. */
  async function clearLegacySync(ctx: GroupContext, sync: string): Promise<void> {
    const ids = await ctx.state.keys(legacyFoundScope(sync));
    await ctx.state.batch([
      ...ids.flatMap((id): StateCall[] => [
        ["forgetScope", legacyReadersScope(sync, id)],
        ["setSetting", legacyViaSetting(sync, id), undefined],
        ["setSetting", legacyEditedSetting(sync, id), undefined],
      ]),
      ["forgetScope", legacyFoundScope(sync)],
      ["forgetScope", legacyPendingScope(sync)],
      ["forget", SETTLED_SCOPE, sync],
      ["forget", LEGACY_SYNCS_SCOPE, sync],
    ]);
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
          return startSync(ctx, body.poll === true);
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
