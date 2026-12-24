// An in-memory Slack workspace for tests: the Web API methods the connector
// calls, with Slack's response shapes, cursor pagination and errors, an
// admin API to change the workspace, and the Events API payloads each
// change would deliver to the app's bot.
//
// It is a `(req: Request) => Promise<Response>` handler and nothing else,
// so a test can call it in process and an e2e bed can wrap it in a server.
// Requests carry the bot token as pear's credential proxy adds it:
// `Authorization: Bearer <token>`.
//
// What it models, as Slack documents it:
// - Answers are HTTP 200 with `{ ok: true, ... }` or `{ ok: false, error }`;
//   a rate limit is HTTP 429 with Retry-After and `error: "ratelimited"`.
// - conversations.list pages over every conversation, then filters by
//   `types` and `exclude_archived`, so a page can be empty with a cursor.
//   A private channel is listed only if the bot is in it; a public one
//   carries `is_member` for the bot.
// - conversations.info: `channel_not_found` for a private channel the bot
//   is not in. conversations.history: `not_in_channel` for a public one.
// - conversations.history: top-level messages and thread broadcasts, newest
//   first; replies live only in the thread.
// - conversations.replies: the parent, then its replies, oldest first;
//   `thread_not_found` once the parent is deleted (its thread goes with it).
// - `response_metadata.next_cursor` is "" on the last page.

import type { SlackChannel, SlackMessage, SlackUser } from "../source.ts";

export interface FakeSlackOptions {
  token?: string;
  teamId?: string;
  botUserId?: string;
}

/** An Events API `event_callback` payload. */
export interface EventCallback {
  token: string;
  team_id: string;
  api_app_id: string;
  type: "event_callback";
  event_id: string;
  event_time: number;
  event: Record<string, unknown> & { type: string };
  authorizations: {
    enterprise_id: null;
    team_id: string;
    user_id: string;
    is_bot: boolean;
    is_enterprise_install: boolean;
  }[];
}

/** The next `count` matching requests fail. */
export interface Fault {
  count: number;
  /** Only this Web API method; every method when unset. */
  method?: string;
  /** An HTTP status (429 sends Retry-After); else HTTP 200 with `error`. */
  status?: number;
  error?: string;
  retryAfter?: number;
}

interface FakeChannel {
  id: string;
  name: string;
  is_private: boolean;
  is_archived: boolean;
  created: number;
  creator: string;
  members: Set<string>;
  /** Top-level messages and broadcasts, oldest first. */
  messages: SlackMessage[];
  /** Thread replies by parent ts. */
  replies: Map<string, SlackMessage[]>;
}

const DEFAULT_LIMIT = 100;
const MAX_LIMIT = 1000;

const encodeCursor = (offset: number) => btoa(`next:${offset}`);
function decodeCursor(cursor: string | null): number | undefined {
  if (!cursor) return 0;
  try {
    const m = /^next:(\d+)$/.exec(atob(cursor));
    return m ? Number(m[1]) : undefined;
  } catch {
    return undefined;
  }
}

/** Compares two Slack ts strings ("<seconds>.<micros>") exactly. */
function compareTs(a: string, b: string): number {
  const [as, au = ""] = a.split(".");
  const [bs, bu = ""] = b.split(".");
  const d = BigInt(as!) - BigInt(bs!);
  if (d !== 0n) return d < 0n ? -1 : 1;
  const x = au.padEnd(6, "0");
  const y = bu.padEnd(6, "0");
  return x < y ? -1 : x > y ? 1 : 0;
}

export class FakeSlack {
  readonly token: string;
  readonly teamId: string;
  readonly botUserId: string;
  readonly users = new Map<string, SlackUser>();
  readonly channels = new Map<string, FakeChannel>();
  /** Events delivered to the bot, oldest first. Tests take them with takeEvents. */
  readonly events: EventCallback[] = [];
  /** Every Web API call, in order: method and params. */
  readonly calls: { method: string; params: Record<string, string> }[] = [];
  /** When set, every call fails with this error (say, token_revoked). */
  authError?: string;

  private readonly faults: Fault[] = [];
  private clock = 1_700_000_000;
  private ids = 0;
  private eventIds = 0;

  constructor(opts: FakeSlackOptions = {}) {
    this.token = opts.token ?? "xoxb-fake-token";
    this.teamId = opts.teamId ?? "T0FAKE";
    this.botUserId = opts.botUserId ?? "UBOT";
    this.users.set(this.botUserId, {
      id: this.botUserId,
      team_id: this.teamId,
      name: "habitat",
      deleted: false,
      is_bot: true,
      is_app_user: false,
      real_name: "Habitat",
      profile: {
        real_name: "Habitat",
        display_name: "habitat",
        bot_id: "BBOT",
      },
    });
  }

  // --- Web API ------------------------------------------------------------

  /** Serves one Web API request: `https://slack.com/api/<method>`. */
  readonly handle = async (req: Request): Promise<Response> => {
    const url = new URL(req.url);
    const m = /^\/api\/([A-Za-z.]+)$/.exec(url.pathname);
    if (!m) return new Response("not found", { status: 404 });
    const method = m[1]!;
    const params: Record<string, string> = Object.fromEntries(url.searchParams);
    if (req.method === "POST") {
      const type = req.headers.get("content-type") ?? "";
      const text = await req.text();
      if (type.includes("application/json") && text)
        Object.assign(params, JSON.parse(text));
      else if (text)
        Object.assign(params, Object.fromEntries(new URLSearchParams(text)));
    }
    this.calls.push({ method, params });

    const auth = req.headers.get("authorization");
    if (!auth) return this.error("not_authed");
    if (auth !== `Bearer ${this.token}`) return this.error("invalid_auth");
    if (this.authError) return this.error(this.authError);

    const fault = this.faults.find(
      (f) => f.count > 0 && (!f.method || f.method === method),
    );
    if (fault) {
      fault.count--;
      if (fault.status === 429) {
        return Response.json(
          { ok: false, error: "ratelimited" },
          {
            status: 429,
            headers: { "retry-after": String(fault.retryAfter ?? 30) },
          },
        );
      }
      if (fault.status)
        return new Response("upstream error", { status: fault.status });
      return this.error(fault.error ?? "internal_error");
    }

    switch (method) {
      case "conversations.list":
        return this.conversationsList(params);
      case "conversations.info":
        return this.conversationsInfo(params);
      case "conversations.history":
        return this.conversationsHistory(params);
      case "conversations.members":
        return this.conversationsMembers(params);
      case "conversations.replies":
        return this.conversationsReplies(params);
      case "users.list":
        return this.usersList(params);
      case "users.info":
        return this.usersInfo(params);
      default:
        return this.error("unknown_method");
    }
  };

  private ok(body: Record<string, unknown>): Response {
    return Response.json({ ok: true, ...body });
  }

  private error(error: string): Response {
    return Response.json({ ok: false, error });
  }

  /** One page of items from a cursor, Slack-style; undefined for a bad cursor or limit. */
  private page<T>(items: T[], params: Record<string, string>) {
    const offset = decodeCursor(params.cursor ?? null);
    const limit =
      params.limit === undefined ? DEFAULT_LIMIT : Number(params.limit);
    if (offset === undefined || !Number.isInteger(limit) || limit < 0)
      return undefined;
    const n = limit === 0 ? MAX_LIMIT : Math.min(limit, MAX_LIMIT);
    const slice = items.slice(offset, offset + n);
    const next = offset + n < items.length ? encodeCursor(offset + n) : "";
    return { slice, next };
  }

  /** The channel as the bot sees it, or undefined if it cannot. */
  private visible(id: string | undefined): FakeChannel | undefined {
    const ch = id ? this.channels.get(id) : undefined;
    if (!ch) return undefined;
    if (ch.is_private && !ch.members.has(this.botUserId)) return undefined;
    return ch;
  }

  private channelObject(ch: FakeChannel): SlackChannel {
    return {
      id: ch.id,
      name: ch.name,
      is_channel: true,
      is_group: false,
      is_im: false,
      is_mpim: false,
      is_private: ch.is_private,
      created: ch.created,
      is_archived: ch.is_archived,
      is_general: false,
      unlinked: 0,
      name_normalized: ch.name,
      is_shared: false,
      is_org_shared: false,
      is_member: ch.members.has(this.botUserId),
      creator: ch.creator,
      topic: { value: "", creator: "", last_set: 0 },
      purpose: { value: "", creator: "", last_set: 0 },
      num_members: ch.members.size,
    };
  }

  private conversationsList(params: Record<string, string>): Response {
    const types = new Set((params.types ?? "public_channel").split(","));
    const excludeArchived =
      params.exclude_archived === "true" || params.exclude_archived === "1";
    // Slack pages first and filters after: pages can come back short or empty.
    const all = [...this.channels.values()];
    const page = this.page(all, params);
    if (!page) return this.error("invalid_cursor");
    const channels = page.slice
      .filter((ch) =>
        types.has(ch.is_private ? "private_channel" : "public_channel"),
      )
      .filter((ch) => !(excludeArchived && ch.is_archived))
      .filter((ch) => this.visible(ch.id))
      .map((ch) => this.channelObject(ch));
    return this.ok({ channels, response_metadata: { next_cursor: page.next } });
  }

  private conversationsInfo(params: Record<string, string>): Response {
    const ch = this.visible(params.channel);
    if (!ch) return this.error("channel_not_found");
    return this.ok({ channel: this.channelObject(ch) });
  }

  private conversationsHistory(params: Record<string, string>): Response {
    const ch = this.visible(params.channel);
    if (!ch) return this.error("channel_not_found");
    if (!ch.members.has(this.botUserId)) return this.error("not_in_channel");
    const inclusive = params.inclusive === "true" || params.inclusive === "1";
    const latest = params.latest;
    const oldest = params.oldest ?? "0";
    const inRange = (ts: string) => {
      const lo = compareTs(ts, oldest);
      if (lo < 0 || (lo === 0 && !inclusive)) return false;
      if (latest === undefined) return true;
      const hi = compareTs(ts, latest);
      return hi < 0 || (hi === 0 && inclusive);
    };
    const messages = ch.messages.filter((m) => inRange(m.ts)).reverse();
    const page = this.page(messages, params);
    if (!page) return this.error("invalid_cursor");
    return this.ok({
      messages: structuredClone(page.slice),
      has_more: page.next !== "",
      pin_count: 0,
      channel_actions_ts: null,
      channel_actions_count: 0,
      response_metadata: { next_cursor: page.next },
    });
  }

  /**
   * A thread: its parent, then its replies, oldest first, paged; the range
   * applies to both. A message with no replies is a thread of one.
   */
  private conversationsReplies(params: Record<string, string>): Response {
    const ch = this.visible(params.channel);
    if (!ch) return this.error("channel_not_found");
    if (!ch.members.has(this.botUserId)) return this.error("not_in_channel");
    const parent = ch.messages.find((m) => m.ts === params.ts);
    if (!parent) return this.error("thread_not_found");
    const inclusive = params.inclusive === "true" || params.inclusive === "1";
    const inRange = (ts: string) => {
      const lo = compareTs(ts, params.oldest ?? "0");
      if (lo < 0 || (lo === 0 && !inclusive)) return false;
      if (params.latest === undefined) return true;
      const hi = compareTs(ts, params.latest);
      return hi < 0 || (hi === 0 && inclusive);
    };
    const thread = [parent, ...(ch.replies.get(parent.ts) ?? [])].filter((m) =>
      inRange(m.ts),
    );
    const page = this.page(thread, params);
    if (!page) return this.error("invalid_cursor");
    return this.ok({
      messages: structuredClone(page.slice),
      has_more: page.next !== "",
      response_metadata: { next_cursor: page.next },
    });
  }

  private conversationsMembers(params: Record<string, string>): Response {
    const ch = this.visible(params.channel);
    if (!ch) return this.error("channel_not_found");
    const page = this.page([...ch.members], params);
    if (!page) return this.error("invalid_cursor");
    return this.ok({
      members: page.slice,
      response_metadata: { next_cursor: page.next },
    });
  }

  private usersList(params: Record<string, string>): Response {
    const page = this.page([...this.users.values()], params);
    if (!page) return this.error("invalid_cursor");
    return this.ok({
      members: structuredClone(page.slice),
      cache_ts: this.clock,
      response_metadata: { next_cursor: page.next },
    });
  }

  private usersInfo(params: Record<string, string>): Response {
    const u = params.user ? this.users.get(params.user) : undefined;
    if (!u) return this.error("user_not_found");
    return this.ok({ user: structuredClone(u) });
  }

  // --- Admin API ----------------------------------------------------------

  /** The next `count` requests (of `method`, if given) fail. */
  fault(f: Fault): void {
    this.faults.push({ ...f });
  }

  /** Removes and returns the events delivered so far. */
  takeEvents(): EventCallback[] {
    return this.events.splice(0);
  }

  addUser(u: {
    id?: string;
    name: string;
    email?: string;
    is_bot?: boolean;
    deleted?: boolean;
    is_restricted?: boolean;
    is_ultra_restricted?: boolean;
  }): SlackUser {
    const id = u.id ?? `U${String(++this.ids).padStart(8, "0")}`;
    const user: SlackUser = {
      id,
      team_id: this.teamId,
      name: u.name,
      deleted: u.deleted ?? false,
      is_bot: u.is_bot ?? false,
      is_app_user: false,
      is_admin: false,
      is_restricted: u.is_restricted ?? false,
      is_ultra_restricted: u.is_ultra_restricted ?? false,
      real_name: u.name,
      tz: "America/Los_Angeles",
      tz_offset: -28800,
      updated: this.tick(),
      profile: {
        real_name: u.name,
        display_name: u.name,
        ...(u.email !== undefined ? { email: u.email } : {}),
      },
    };
    const existed = this.users.has(id);
    this.users.set(id, user);
    this.emit({
      type: existed ? "user_change" : "team_join",
      user: structuredClone(user),
    });
    return user;
  }

  /** Deactivates a user: still listed, `deleted: true`, out of every channel. */
  deactivateUser(id: string): void {
    const u = this.mustUser(id);
    u.deleted = true;
    for (const ch of this.channels.values()) ch.members.delete(id);
    this.emit({ type: "user_change", user: structuredClone(u) });
  }

  addChannel(c: {
    name: string;
    private?: boolean;
    members?: string[];
    bot?: boolean;
    creator?: string;
  }): string {
    const id = `C${String(++this.ids).padStart(8, "0")}`;
    const members = new Set(c.members ?? []);
    if (c.bot ?? true) members.add(this.botUserId);
    const ch: FakeChannel = {
      id,
      name: c.name,
      is_private: c.private ?? false,
      is_archived: false,
      created: this.tick(),
      creator: c.creator ?? [...members][0] ?? this.botUserId,
      members,
      messages: [],
      replies: new Map(),
    };
    this.channels.set(id, ch);
    if (!ch.is_private) {
      this.emit({
        type: "channel_created",
        channel: {
          id,
          name: ch.name,
          created: ch.created,
          creator: ch.creator,
        },
      });
    } else if (members.has(this.botUserId)) {
      this.emit(this.memberEvent("member_joined_channel", ch, this.botUserId));
    }
    return id;
  }

  /** Posts a message; returns its ts. With thread_ts, a reply (broadcast if asked). */
  post(
    channel: string,
    user: string,
    text: string,
    opts: {
      thread_ts?: string;
      broadcast?: boolean;
      extra?: Record<string, unknown>;
    } = {},
  ): string {
    const ch = this.mustChannel(channel);
    const ts = this.nextTs();
    const m: SlackMessage = {
      type: "message",
      user,
      text,
      ts,
      team: this.teamId,
      blocks: [
        {
          type: "rich_text",
          block_id: `b${ts.replace(".", "")}`,
          elements: [
            { type: "rich_text_section", elements: [{ type: "text", text }] },
          ],
        },
      ],
      ...opts.extra,
    };
    if (opts.thread_ts) {
      const parent = ch.messages.find((x) => x.ts === opts.thread_ts);
      if (!parent) throw new Error(`fake slack: no thread ${opts.thread_ts}`);
      m.thread_ts = opts.thread_ts;
      if (opts.broadcast) m.subtype = "thread_broadcast";
      ch.replies.set(opts.thread_ts, [
        ...(ch.replies.get(opts.thread_ts) ?? []),
        m,
      ]);
      this.threadMeta(ch, parent);
      if (opts.broadcast) ch.messages.push(m);
    } else {
      ch.messages.push(m);
    }
    this.emitInChannel(ch, {
      ...structuredClone(m),
      type: "message",
      channel: ch.id,
      channel_type: ch.is_private ? "group" : "channel",
      event_ts: ts,
    });
    return ts;
  }

  edit(channel: string, ts: string, text: string, by?: string): void {
    const ch = this.mustChannel(channel);
    const m = this.mustMessage(ch, ts);
    const previous = structuredClone(m);
    m.text = text;
    m.edited = { user: by ?? m.user ?? this.botUserId, ts: this.nextTs() };
    m.blocks = [
      {
        type: "rich_text",
        block_id: `b${ts.replace(".", "")}`,
        elements: [
          { type: "rich_text_section", elements: [{ type: "text", text }] },
        ],
      },
    ];
    this.emitInChannel(ch, {
      type: "message",
      subtype: "message_changed",
      hidden: true,
      channel: ch.id,
      channel_type: ch.is_private ? "group" : "channel",
      message: structuredClone(m),
      previous_message: previous,
      event_ts: m.edited.ts,
      ts: m.edited.ts,
    });
  }

  remove(channel: string, ts: string): void {
    const ch = this.mustChannel(channel);
    const m = this.mustMessage(ch, ts);
    ch.messages = ch.messages.filter((x) => x !== m);
    // A deleted parent takes its thread with it (Slack can leave a
    // tombstone instead; the connector handles both).
    if (!m.thread_ts || m.thread_ts === m.ts) ch.replies.delete(m.ts);
    for (const [parent, replies] of ch.replies) {
      if (!replies.includes(m)) continue;
      ch.replies.set(
        parent,
        replies.filter((x) => x !== m),
      );
      const p = ch.messages.find((x) => x.ts === parent);
      if (p) this.threadMeta(ch, p);
    }
    const now = this.nextTs();
    this.emitInChannel(ch, {
      type: "message",
      subtype: "message_deleted",
      hidden: true,
      channel: ch.id,
      channel_type: ch.is_private ? "group" : "channel",
      deleted_ts: ts,
      previous_message: structuredClone(m),
      event_ts: now,
      ts: now,
    });
  }

  join(channel: string, user: string): void {
    const ch = this.mustChannel(channel);
    ch.members.add(user);
    this.emitInChannel(ch, this.memberEvent("member_joined_channel", ch, user));
  }

  /** A member leaves or is removed. The bot leaving gets channel_left / group_left. */
  leave(channel: string, user: string): void {
    const ch = this.mustChannel(channel);
    if (user === this.botUserId) {
      ch.members.delete(user);
      this.emit({
        type: ch.is_private ? "group_left" : "channel_left",
        channel: ch.id,
        actor_id: "U_ADMIN",
      });
      return;
    }
    this.emitInChannel(ch, this.memberEvent("member_left_channel", ch, user));
    ch.members.delete(user);
  }

  archive(channel: string): void {
    const ch = this.mustChannel(channel);
    ch.is_archived = true;
    this.emitInChannel(ch, {
      type: ch.is_private ? "group_archive" : "channel_archive",
      channel: ch.id,
      user: "U_ADMIN",
    });
  }

  unarchive(channel: string): void {
    const ch = this.mustChannel(channel);
    ch.is_archived = false;
    this.emitInChannel(ch, {
      type: ch.is_private ? "group_unarchive" : "channel_unarchive",
      channel: ch.id,
      user: "U_ADMIN",
    });
  }

  rename(channel: string, name: string): void {
    const ch = this.mustChannel(channel);
    ch.name = name;
    this.emitInChannel(ch, {
      type: ch.is_private ? "group_rename" : "channel_rename",
      channel: { id: ch.id, name, created: ch.created },
    });
  }

  deleteChannel(channel: string): void {
    const ch = this.mustChannel(channel);
    this.emitInChannel(ch, {
      type: ch.is_private ? "group_deleted" : "channel_deleted",
      channel: ch.id,
    });
    this.channels.delete(channel);
  }

  /** A stable view of one channel's messages, oldest first, for assertions. */
  /** Every reply in the channel's threads (broadcasts included), oldest first. */
  repliesOf(channel: string): SlackMessage[] {
    const ch = this.mustChannel(channel);
    return [...ch.replies.values()]
      .flat()
      .sort((a, b) => compareTs(a.ts, b.ts))
      .map((m) => structuredClone(m));
  }

  /** The channel as conversations.info returns it. */
  conversationOf(channel: string): SlackChannel {
    return this.channelObject(this.mustChannel(channel));
  }

  messagesOf(channel: string): SlackMessage[] {
    return structuredClone(this.mustChannel(channel).messages);
  }

  // --- internals ----------------------------------------------------------

  private tick(): number {
    return ++this.clock;
  }

  private nextTs(): string {
    return `${this.tick()}.000${String(this.eventIds % 1000).padStart(3, "0")}`;
  }

  /** A thread parent's reply metadata, from its replies. */
  private threadMeta(ch: FakeChannel, parent: SlackMessage): void {
    const replies = ch.replies.get(parent.ts) ?? [];
    parent.thread_ts = parent.ts;
    parent.reply_count = replies.length;
    parent.reply_users = [...new Set(replies.map((r) => r.user))];
    parent.reply_users_count = (parent.reply_users as string[]).length;
    if (replies.length) parent.latest_reply = replies.at(-1)!.ts;
    else delete parent.latest_reply;
  }

  private mustUser(id: string): SlackUser {
    const u = this.users.get(id);
    if (!u) throw new Error(`fake slack: no user ${id}`);
    return u;
  }

  private mustChannel(id: string): FakeChannel {
    const ch = this.channels.get(id);
    if (!ch) throw new Error(`fake slack: no channel ${id}`);
    return ch;
  }

  private mustMessage(ch: FakeChannel, ts: string): SlackMessage {
    const m =
      ch.messages.find((x) => x.ts === ts) ??
      [...ch.replies.values()].flat().find((x) => x.ts === ts);
    if (!m) throw new Error(`fake slack: no message ${ts} in ${ch.id}`);
    return m;
  }

  private memberEvent(
    type: string,
    ch: FakeChannel,
    user: string,
  ): Record<string, unknown> & { type: string } {
    return {
      type,
      user,
      channel: ch.id,
      channel_type: ch.is_private ? "G" : "C",
      team: this.teamId,
      event_ts: `${this.clock}.000000`,
    };
  }

  /** Delivered only if the bot is in the channel: Slack sends channel events to members. */
  private emitInChannel(
    ch: FakeChannel,
    event: Record<string, unknown> & { type: string },
  ): void {
    if (ch.members.has(this.botUserId)) this.emit(event);
  }

  private emit(event: Record<string, unknown> & { type: string }): void {
    this.events.push({
      token: "verification-token-unused",
      team_id: this.teamId,
      api_app_id: "AFAKEAPP",
      type: "event_callback",
      event_id: `Ev${String(++this.eventIds).padStart(8, "0")}`,
      event_time: this.clock,
      event,
      authorizations: [
        {
          enterprise_id: null,
          team_id: this.teamId,
          user_id: this.botUserId,
          is_bot: true,
          is_enterprise_install: false,
        },
      ],
    });
  }
}
