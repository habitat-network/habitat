// An in-memory Notion for tests: one workspace's users and pages, the
// endpoints the connector calls as each user's OAuth token sees them, with
// Notion's response shapes, cursor pagination and errors, and an admin API
// to change the workspace.
//
// FakeNotion.handle is a `(req: Request) => Promise<Response>` handler, so a
// test can call it in process and an e2e bed can wrap it in a server
// (server.ts, which adds OAuth). Requests carry the token as pear's
// credential proxy adds it: `Authorization: Bearer <token>`.
//
// What it models, as Notion documents it:
// - Users with an id, a name and an email. Each has one token for Habitat's
//   public integration (`secret_<user id>`): Notion's OAuth has no scopes.
// - Pages, each in the workspace or under another page, with a title,
//   first-level blocks and a last_edited_time.
// - What a token reaches: the pages its user chose in the page picker
//   (share), and every page below them. Nothing else exists for it: search
//   leaves it out and GET answers 404 object_not_found. No API says who
//   else can see a page.
// - POST /v1/search (pages only when filtered; trashed pages left out),
//   GET /v1/pages/{id}, GET /v1/blocks/{id}/children and GET /v1/users/me,
//   paged with page_size, start_cursor, next_cursor and has_more.
// - Every request must name the API version (Notion-Version), or 400.
//
// It imports nothing at runtime, so `node server-main.ts` runs it from a
// read-only mount (Node strips the types).

export const FAKE_NOTION_VERSION = "2026-12-01";
export const WORKSPACE_ID = "6d1c7a35-6a0b-4f1e-9f0a-7f2a1c3b5d00";
export const WORKSPACE_NAME = "Fake Workspace";

export interface FakeUser {
  id: string;
  name: string;
  email: string;
  /** The integration's bot for this user's authorization. */
  botId: string;
  /** Pages chosen in the page picker. */
  picked: Set<string>;
}

export interface FakeBlock {
  id: string;
  type: string;
  text: string;
  /** A child_page block's page. */
  page?: string;
}

export interface FakePage {
  id: string;
  title: string;
  /** Its parent page; the workspace when unset. */
  parent?: string;
  blocks: FakeBlock[];
  created: string;
  edited: string;
  inTrash: boolean;
}

/** The next `count` matching requests fail. */
export interface Fault {
  count: number;
  /** Only requests whose path starts with this; every request when unset. */
  path?: string;
  /** 429 sends Retry-After. */
  status: number;
}

const DEFAULT_PAGE = 100;
const MAX_PAGE = 100;

function json(status: number, body: unknown, headers: Record<string, string> = {}): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "content-type": "application/json", ...headers },
  });
}

function notionError(status: number, code: string, message: string): Response {
  return json(status, { object: "error", status, code, message });
}

const notFound = (id: string) =>
  notionError(
    404,
    "object_not_found",
    `Could not find page with ID: ${id}. Make sure the relevant pages and databases are shared with your integration.`,
  );

function richText(content: string) {
  return [
    {
      type: "text",
      text: { content, link: null },
      annotations: {
        bold: false,
        italic: false,
        strikethrough: false,
        underline: false,
        code: false,
        color: "default",
      },
      plain_text: content,
      href: null,
    },
  ];
}

/** A Notion id from a counter: a version-4-looking UUID. */
function uuid(n: number, kind: number): string {
  const hex = (n * 16 + kind).toString(16).padStart(12, "0");
  return `${kind.toString(16).padStart(8, "0")}-0000-4000-8000-${hex}`;
}

const undash = (id: string) => id.replace(/-/g, "").toLowerCase();

export class FakeNotion {
  readonly users = new Map<string, FakeUser>();
  readonly pages = new Map<string, FakePage>();
  private readonly faults: Fault[] = [];
  private seq = 0;
  private clock = Date.UTC(2026, 11, 1);

  // ---- admin API -------------------------------------------------------

  /** A workspace member; returns their id. */
  addUser(u: { name: string; email: string }): string {
    const email = u.email.toLowerCase();
    if (this.userByEmail(email)) throw new Error(`user ${email} exists`);
    const id = uuid(this.next(), 1);
    this.users.set(id, { id, name: u.name, email, botId: uuid(this.next(), 2), picked: new Set() });
    return id;
  }

  /** A page, in the workspace or under parentId, whose text is one paragraph per line. */
  addPage(p: { title: string; parentId?: string; text?: string }): string {
    if (p.parentId) this.page(p.parentId);
    const id = uuid(this.next(), 3);
    const now = this.now();
    this.pages.set(id, {
      id,
      title: p.title,
      parent: p.parentId,
      blocks: this.paragraphs(p.text ?? ""),
      created: now,
      edited: now,
      inTrash: false,
    });
    if (p.parentId) {
      const parent = this.page(p.parentId);
      parent.blocks.push({ id: uuid(this.next(), 4), type: "child_page", text: p.title, page: id });
      parent.edited = now;
    }
    return id;
  }

  /** Blocks of any type, for tests of what the connector keeps. */
  setBlocks(pageId: string, blocks: { type: string; text: string }[]): void {
    const page = this.page(pageId);
    page.blocks = blocks.map((b) => ({ id: uuid(this.next(), 4), ...b }));
    page.edited = this.now();
  }

  /** The user chooses the page in Notion's page picker. */
  share(email: string, pageId: string): void {
    this.page(pageId);
    this.user(email).picked.add(pageId);
  }

  /** The user takes the page out of the integration's access. */
  unshare(email: string, pageId: string): void {
    this.user(email).picked.delete(pageId);
  }

  edit(pageId: string, e: { title?: string; text?: string }): void {
    const page = this.page(pageId);
    if (e.title !== undefined) page.title = e.title;
    if (e.text !== undefined) {
      page.blocks = [...this.paragraphs(e.text), ...page.blocks.filter((b) => b.type === "child_page")];
    }
    page.edited = this.now();
  }

  /** Moves the page to the trash (Notion's delete). */
  trash(pageId: string): void {
    const page = this.page(pageId);
    page.inTrash = true;
    page.edited = this.now();
  }

  fail(fault: Fault): void {
    this.faults.push({ ...fault });
  }

  /** The user's token for Habitat's integration. */
  tokenFor(email: string): string {
    return `secret_${undash(this.user(email).id)}`;
  }

  userByEmail(email: string): FakeUser | undefined {
    const e = email.toLowerCase();
    return [...this.users.values()].find((u) => u.email === e);
  }

  userByToken(token: string): FakeUser | undefined {
    if (!token.startsWith("secret_")) return undefined;
    const id = token.slice("secret_".length);
    return [...this.users.values()].find((u) => undash(u.id) === id);
  }

  // ---- what Notion decides ---------------------------------------------

  /** Whether the user's token reaches the page: it or a page above it was picked. */
  reaches(user: FakeUser, pageId: string): boolean {
    const seen = new Set<string>();
    for (let cur = this.pages.get(pageId); cur && !seen.has(cur.id); ) {
      if (user.picked.has(cur.id)) return true;
      seen.add(cur.id);
      cur = cur.parent ? this.pages.get(cur.parent) : undefined;
    }
    return false;
  }

  /** Whether the page, or a page above it, is in the trash. */
  trashed(pageId: string): boolean {
    const seen = new Set<string>();
    for (let cur = this.pages.get(pageId); cur && !seen.has(cur.id); ) {
      if (cur.inTrash) return true;
      seen.add(cur.id);
      cur = cur.parent ? this.pages.get(cur.parent) : undefined;
    }
    return false;
  }

  /** The page object, as Notion returns it. */
  pageObject(page: FakePage): Record<string, unknown> {
    const slug = page.title.replace(/[^A-Za-z0-9]+/g, "-").replace(/^-|-$/g, "");
    const inTrash = this.trashed(page.id);
    return {
      object: "page",
      id: page.id,
      created_time: page.created,
      last_edited_time: page.edited,
      created_by: { object: "user", id: [...this.users.keys()][0] ?? WORKSPACE_ID },
      last_edited_by: { object: "user", id: [...this.users.keys()][0] ?? WORKSPACE_ID },
      cover: null,
      icon: null,
      parent: page.parent ? { type: "page_id", page_id: page.parent } : { type: "workspace", workspace: true },
      archived: inTrash,
      in_trash: inTrash,
      is_locked: false,
      properties: {
        title: { id: "title", type: "title", title: richText(page.title) },
      },
      url: `https://www.notion.so/${slug ? `${slug}-` : ""}${undash(page.id)}`,
      public_url: null,
    };
  }

  blockObject(page: FakePage, b: FakeBlock): Record<string, unknown> {
    const content =
      b.type === "child_page"
        ? { title: b.text }
        : b.type === "to_do"
          ? { rich_text: richText(b.text), checked: false, color: "default" }
          : { rich_text: richText(b.text), color: "default" };
    return {
      object: "block",
      id: b.page ?? b.id,
      parent: { type: "page_id", page_id: page.id },
      created_time: page.created,
      last_edited_time: page.edited,
      has_children: b.type === "child_page",
      archived: false,
      in_trash: false,
      type: b.type,
      [b.type]: content,
    };
  }

  /** The /v1/users/me answer for the user's token: the integration's bot, owned by the user. */
  botObject(user: FakeUser): Record<string, unknown> {
    return {
      object: "user",
      id: user.botId,
      name: "Habitat",
      avatar_url: null,
      type: "bot",
      bot: {
        owner: { type: "user", user: this.userObject(user) },
        workspace_name: WORKSPACE_NAME,
      },
    };
  }

  userObject(user: FakeUser): Record<string, unknown> {
    return {
      object: "user",
      id: user.id,
      name: user.name,
      avatar_url: null,
      type: "person",
      person: { email: user.email },
    };
  }

  // ---- the API ---------------------------------------------------------

  handle = async (req: Request): Promise<Response> => {
    const auth = req.headers.get("authorization") ?? "";
    const user = auth.startsWith("Bearer ") ? this.userByToken(auth.slice(7)) : undefined;
    if (!user) return notionError(401, "unauthorized", "API token is invalid.");
    if (!req.headers.get("notion-version")) {
      return notionError(
        400,
        "missing_version",
        "Notion-Version header failed validation: Notion-Version header should be defined.",
      );
    }
    const url = new URL(req.url);
    const path = url.pathname;
    const fault = this.faults.find((f) => f.count > 0 && (!f.path || path.startsWith(f.path)));
    if (fault) {
      fault.count--;
      return fault.status === 429
        ? json(429, { object: "error", status: 429, code: "rate_limited", message: "You have been rate limited." }, {
            "retry-after": "1",
          })
        : notionError(fault.status, "internal_server_error", "Unexpected error.");
    }

    if (req.method === "GET" && path === "/v1/users/me") return json(200, this.botObject(user));

    if (req.method === "POST" && path === "/v1/search") {
      let body: { filter?: { property?: string; value?: string }; page_size?: number; start_cursor?: string; query?: string };
      try {
        body = (await req.json()) as typeof body;
      } catch {
        return notionError(400, "invalid_json", "Error parsing JSON body.");
      }
      if (body.filter && (body.filter.property !== "object" || !["page", "data_source"].includes(body.filter.value ?? ""))) {
        return notionError(400, "validation_error", "body.filter.value should be `page` or `data_source`.");
      }
      const query = (body.query ?? "").toLowerCase();
      // Most recently edited first, as Notion's default search order roughly is.
      const pages =
        body.filter?.value === "data_source"
          ? []
          : [...this.pages.values()]
              .filter((p) => this.reaches(user, p.id) && !this.trashed(p.id))
              .filter((p) => !query || p.title.toLowerCase().includes(query))
              .sort((a, b) => (a.edited < b.edited ? 1 : a.edited > b.edited ? -1 : a.id < b.id ? -1 : 1));
      return this.paged(pages, body.page_size, body.start_cursor, (p) => this.pageObject(p), "page_or_data_source");
    }

    const pageMatch = /^\/v1\/pages\/([^/]+)$/.exec(path);
    if (req.method === "GET" && pageMatch) {
      const page = this.find(decodeURIComponent(pageMatch[1]!));
      if (!page || !this.reaches(user, page.id)) return notFound(pageMatch[1]!);
      return json(200, this.pageObject(page));
    }

    const childrenMatch = /^\/v1\/blocks\/([^/]+)\/children$/.exec(path);
    if (req.method === "GET" && childrenMatch) {
      const page = this.find(decodeURIComponent(childrenMatch[1]!));
      if (!page || !this.reaches(user, page.id)) return notFound(childrenMatch[1]!);
      const q = url.searchParams;
      const size = q.has("page_size") ? Number(q.get("page_size")) : undefined;
      return this.paged(page.blocks, size, q.get("start_cursor") ?? undefined, (b) => this.blockObject(page, b), "block", (b) => b.page ?? b.id);
    }

    return notionError(400, "invalid_request_url", "Invalid request URL.");
  };

  // ---- internals -------------------------------------------------------

  private paged<T extends { id: string }>(
    items: T[],
    pageSize: number | undefined,
    cursor: string | undefined,
    view: (item: T) => Record<string, unknown>,
    type: string,
    idOf: (item: T) => string = (i) => i.id,
  ): Response {
    const size = pageSize ?? DEFAULT_PAGE;
    if (!Number.isInteger(size) || size < 1 || size > MAX_PAGE) {
      return notionError(400, "validation_error", "body.page_size should be a number between 1 and 100.");
    }
    let start = 0;
    if (cursor) {
      start = items.findIndex((i) => undash(idOf(i)) === undash(cursor));
      if (start < 0) return notionError(400, "validation_error", "start_cursor provided is invalid.");
    }
    const slice = items.slice(start, start + size);
    const next = items[start + size];
    return json(200, {
      object: "list",
      results: slice.map(view),
      next_cursor: next ? idOf(next) : null,
      has_more: !!next,
      type,
      [type]: {},
    });
  }

  private paragraphs(text: string): FakeBlock[] {
    if (!text) return [];
    return text.split("\n").map((line) => ({ id: uuid(this.next(), 4), type: "paragraph", text: line }));
  }

  /** A page by id, dashed or not. */
  private find(id: string): FakePage | undefined {
    const key = undash(id);
    return [...this.pages.values()].find((p) => undash(p.id) === key);
  }

  private page(id: string): FakePage {
    const p = this.find(id);
    if (!p) throw new Error(`no page ${id}`);
    return p;
  }

  private user(email: string): FakeUser {
    const u = this.userByEmail(email);
    if (!u) throw new Error(`no user ${email}`);
    return u;
  }

  private next(): number {
    return ++this.seq;
  }

  /** A clock that moves a second per change, so last_edited_time always changes. */
  private now(): string {
    this.clock += 1000;
    return new Date(this.clock).toISOString().replace(/\.\d{3}Z$/, ".000Z");
  }
}
