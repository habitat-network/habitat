// A client for Notion's REST API over a SourceFetch: a path on the
// connection's host (api.notion.com), with the member's OAuth token added by
// pear's credential proxy. It never holds the token. Every request names
// Notion's API version (Notion-Version), and bodies are JSON.
//
// And the connector's sources: the group's notion.com connections its
// session may use (network.habitat.credential.listUsable), one per member
// who signed in to Notion and let the org's connectors read with it, each
// reached through pear's proxy. See
// docs/superpowers/specs/2026-12-18-notion-connector-design.md.
//
// Failures, by status:
// - 429 → RateLimited (Retry-After, else a minute).
// - 404 → "gone" where the caller asked for it: the member's token no
//   longer reaches the page (they unshared it in Notion's page picker, or it
//   was deleted).
// - 401, 403 → NotionAuthError, a ConnectionUnavailable: the member revoked
//   Habitat's access in Notion, or the token can't be refreshed. Only the
//   member fixes it, by connecting again.
// - Anything else → Error (the queue retries with backoff).

import {
  ConnectionUnavailable,
  PearError,
  proxySource,
  RateLimited,
  sourceFetch,
  type Did,
  type FetchHandler,
  type SourceFetch,
} from "@habitat-network/connector-sdk";

/** The Notion API version the connector speaks. */
export const NOTION_VERSION = "2026-12-01";
/** Pear's provider for Notion connections. */
export const NOTION_PROVIDER = "notion.com";

/** The `source` setting: optional tuning; the connections come from pear. */
export interface NotionSettings {
  /** Results per page for search and block children (Notion's max is 100). */
  pageSize?: number;
}

/**
 * A connection the group's session may use, as listUsable answers it.
 * `member` and `account` are on a member's connection that its member
 * shared with the org's connectors; an org connection has neither.
 */
export interface NotionConnection {
  id: string;
  provider: string;
  name?: string;
  status?: string;
  /** What the group's session may do with it: proxy, token, verify. */
  actions?: string[];
  /** The member whose Notion account it is. */
  member?: Did;
  /** The member's Notion email. */
  account?: string;
}

/** Where the connector reads Notion: the connections, and requests through each. */
export interface NotionSources {
  /** The group's connections its session may use, any provider. */
  connections(): Promise<NotionConnection[]>;
  /** Requests to Notion through pear's proxy, with this connection's token. */
  fetch(connection: string): SourceFetch;
}

/** Rich text, as Notion returns it in titles and blocks. */
export interface RichText {
  plain_text?: string;
  [k: string]: unknown;
}

/** Where a page lives: a page, a database or data source, a block, or the workspace. */
export interface NotionParent {
  type: string;
  page_id?: string;
  database_id?: string;
  data_source_id?: string;
  block_id?: string;
  workspace?: boolean;
  [k: string]: unknown;
}

/** A page, as search and GET /v1/pages/{id} return it. */
export interface NotionPage {
  object: "page";
  id: string;
  url?: string;
  parent?: NotionParent;
  last_edited_time?: string;
  in_trash?: boolean;
  /** Older versions' name for in_trash. */
  archived?: boolean;
  properties?: Record<string, { type?: string; title?: RichText[]; [k: string]: unknown }>;
  [k: string]: unknown;
}

/** A block, as GET /v1/blocks/{id}/children returns it. */
export interface NotionBlock {
  object: "block";
  id: string;
  type: string;
  [k: string]: unknown;
}

export interface Page<T> {
  items: T[];
  nextCursor?: string;
}

export const GONE = "gone" as const;
export type Gone = typeof GONE;

/** Notion refused the member's token: the member must connect again. */
export class NotionAuthError extends ConnectionUnavailable {
  readonly status: number;
  constructor(path: string, status: number, detail?: string) {
    super(`notion ${path}: HTTP ${status}${detail ? ` (${detail})` : ""}`);
    this.name = "NotionAuthError";
    this.status = status;
  }
}

/** Retry-After when Notion sends none. */
const DEFAULT_RETRY_SECONDS = 60;
/** Notion's largest page_size. */
const MAX_PAGE_SIZE = 100;

/**
 * Talks to Notion through a SourceFetch. Paths are relative to the
 * connection's host. A cursor is Notion's next_cursor.
 */
export class NotionClient {
  private readonly fetchFn: SourceFetch;
  private readonly pageSize: number;
  private readonly now: () => number;

  constructor(fetchFn: SourceFetch, pageSize?: number, now: () => number = Date.now) {
    this.fetchFn = fetchFn;
    this.pageSize = Math.min(Math.max(pageSize ?? MAX_PAGE_SIZE, 1), MAX_PAGE_SIZE);
    this.now = now;
  }

  /** One page of the pages the token reaches (search, pages only). */
  async searchPages(cursor?: string): Promise<Page<NotionPage>> {
    const body = await this.call<{
      results?: { object?: string }[];
      next_cursor?: string | null;
      has_more?: boolean;
    }>("POST", "/v1/search", {
      filter: { property: "object", value: "page" },
      page_size: this.pageSize,
      ...(cursor ? { start_cursor: cursor } : {}),
    });
    return {
      items: (body.results ?? []).filter((r): r is NotionPage => r.object === "page"),
      nextCursor: body.has_more && body.next_cursor ? body.next_cursor : undefined,
    };
  }

  /** Every page the token reaches, trashed ones aside. */
  async allPages(): Promise<NotionPage[]> {
    const out: NotionPage[] = [];
    let cursor: string | undefined;
    do {
      const page = await this.searchPages(cursor);
      out.push(...page.items.filter((p) => !inTrash(p)));
      cursor = page.nextCursor;
    } while (cursor);
    return out;
  }

  /** One page; a trashed one, or one the token no longer reaches, is gone. */
  async getPage(id: string): Promise<NotionPage | Gone> {
    const page = await this.call<NotionPage>(
      "GET",
      `/v1/pages/${encodeURIComponent(id)}`,
      undefined,
      true,
    );
    return page !== GONE && inTrash(page) ? GONE : page;
  }

  /** Every first-level block of a page (or block). */
  async allChildren(id: string): Promise<NotionBlock[] | Gone> {
    const out: NotionBlock[] = [];
    let cursor: string | undefined;
    do {
      const q = new URLSearchParams({ page_size: String(this.pageSize) });
      if (cursor) q.set("start_cursor", cursor);
      const body = await this.call<{
        results?: NotionBlock[];
        next_cursor?: string | null;
        has_more?: boolean;
      }>("GET", `/v1/blocks/${encodeURIComponent(id)}/children?${q}`, undefined, true);
      if (body === GONE) return GONE;
      out.push(...(body.results ?? []));
      cursor = body.has_more && body.next_cursor ? body.next_cursor : undefined;
    } while (cursor);
    return out;
  }

  private call<T>(method: string, path: string, body: unknown, gone: true): Promise<T | Gone>;
  private call<T>(method: string, path: string, body?: unknown): Promise<T>;
  private async call<T>(
    method: string,
    path: string,
    body?: unknown,
    gone = false,
  ): Promise<T | Gone> {
    const res = await this.fetchFn(path, {
      method,
      headers: {
        accept: "application/json",
        "notion-version": NOTION_VERSION,
        ...(body !== undefined ? { "content-type": "application/json" } : {}),
      },
      ...(body !== undefined ? { body: JSON.stringify(body) } : {}),
    });
    if (res.status === 429) {
      await res.body?.cancel();
      throw RateLimited.fromResponse(res, DEFAULT_RETRY_SECONDS, this.now());
    }
    if (gone && res.status === 404) {
      await res.body?.cancel();
      return GONE;
    }
    if (res.status === 401 || res.status === 403) {
      const text = await res.text().catch(() => "");
      throw new NotionAuthError(path, res.status, errorMessage(text));
    }
    if (!res.ok) {
      const text = await res.text().catch(() => "");
      throw new Error(`notion ${path}: HTTP ${res.status} ${text}`.trim());
    }
    return (await res.json()) as T;
  }
}

function errorMessage(text: string): string | undefined {
  try {
    const e = JSON.parse(text) as { code?: unknown; message?: unknown };
    return [e.code, e.message].filter((x) => typeof x === "string").join(": ") || undefined;
  } catch {
    return text || undefined;
  }
}

export const inTrash = (p: NotionPage) => p.in_trash === true || p.archived === true;

/** A page's title: its title-typed property's rich text, concatenated. */
export function pageTitle(page: NotionPage): string {
  for (const prop of Object.values(page.properties ?? {})) {
    if (prop?.type === "title") return plainText(prop.title);
  }
  return "";
}

/** The block types whose rich text is a page's text. */
export const TEXT_BLOCKS = new Set([
  "paragraph",
  "heading_1",
  "heading_2",
  "heading_3",
  "bulleted_list_item",
  "numbered_list_item",
  "to_do",
  "quote",
  "callout",
]);

/** The text of first-level blocks, one line per block; other block types are left out. */
export function blocksText(blocks: NotionBlock[]): string {
  const lines: string[] = [];
  for (const b of blocks) {
    if (!TEXT_BLOCKS.has(b.type)) continue;
    const content = b[b.type] as { rich_text?: RichText[] } | undefined;
    lines.push(plainText(content?.rich_text));
  }
  return lines.join("\n");
}

function plainText(rich: RichText[] | undefined): string {
  return (rich ?? []).map((r) => (typeof r.plain_text === "string" ? r.plain_text : "")).join("");
}

// ---- Sources, through pear ----------------------------------------------------

/** The connections in a listUsable answer, read defensively. */
export function parseConnections(body: unknown): NotionConnection[] {
  const list = (body as { connections?: unknown } | undefined)?.connections;
  if (!Array.isArray(list)) return [];
  const out: NotionConnection[] = [];
  for (const c of list as Record<string, unknown>[]) {
    if (typeof c?.id !== "string" || typeof c.provider !== "string") continue;
    out.push({
      id: c.id,
      provider: c.provider,
      ...(typeof c.name === "string" ? { name: c.name } : {}),
      ...(typeof c.status === "string" ? { status: c.status } : {}),
      ...(Array.isArray(c.actions)
        ? { actions: c.actions.filter((a): a is string => typeof a === "string") }
        : {}),
      ...(typeof c.member === "string" && c.member.startsWith("did:")
        ? { member: c.member as Did }
        : {}),
      ...(typeof c.account === "string" ? { account: c.account } : {}),
    });
  }
  return out;
}

/** The group's connections its session may use (network.habitat.credential.listUsable). */
export async function listUsableConnections(pear: FetchHandler): Promise<NotionConnection[]> {
  const res = await pear("/xrpc/network.habitat.credential.listUsable", { method: "GET" });
  const text = await res.text();
  let body: { error?: string; message?: string } & Record<string, unknown> = {};
  try {
    body = text ? (JSON.parse(text) as typeof body) : {};
  } catch {
    // A non-JSON answer is reported by status below.
  }
  if (!res.ok) throw new PearError(res.status, body.error ?? `HTTP${res.status}`, body.message);
  return parseConnections(body);
}

/** NotionSources over a fetch to pear as the group (in the group's Durable Object, or in process). */
export function pearNotionSources(pear: FetchHandler): NotionSources {
  return {
    connections: () => listUsableConnections(pear),
    fetch: (connection) => sourceFetch((req) => proxySource(pear, connection, req)),
  };
}

/**
 * The connections the connector reads with: Notion's, usable through the
 * proxy, active, and a member's. An org connection has no member, so no one
 * would read what it reaches: it is left out.
 */
export function memberConnections(all: NotionConnection[]): (NotionConnection & { member: Did })[] {
  return all
    .filter(
      (c): c is NotionConnection & { member: Did } =>
        c.provider === NOTION_PROVIDER &&
        !!c.member &&
        (c.actions ?? []).includes("proxy") &&
        (c.status ?? "active") === "active",
    )
    .sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
}
