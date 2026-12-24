// A client for Slack's Web API (https://api.slack.com/methods), over a
// SourceFetch: a path on the connection's host (slack.com), with the bot
// token added by pear's credential proxy. It never holds the token.
//
// Slack answers most failures with HTTP 200 and `{ ok: false, error }`, so
// the body decides, not the status:
// - HTTP 429, or `ratelimited` → RateLimited (the queue retries after
//   Retry-After).
// - `channel_not_found`, `not_in_channel`, `user_not_found`, ... → "gone"
//   where the caller asked for it: the connector can no longer see the item.
// - `not_authed`, `invalid_auth`, `account_inactive`, `token_revoked`,
//   `token_expired`, `missing_scope`, ... → SlackAuthError, a
//   ConnectionUnavailable: only an admin reconnecting the workspace fixes it.
// - Anything else (5xx, `internal_error`, `fatal_error`, ...) → Error (the
//   queue retries with backoff).

import {
  ConnectionUnavailable,
  RateLimited,
  type SourceFetch,
} from "@habitat-network/connector-sdk";

/**
 * The `source` setting: the credential store connection the group's admin
 * granted to the connector (the SDK reads it), and optionally a page size.
 */
export interface SlackSettings {
  connection: string;
  /** Items per Slack page (`limit`); Slack's default when unset. */
  pageSize?: number;
}

/** A conversation object, as conversations.list and conversations.info return it. */
export interface SlackChannel {
  id: string;
  name: string;
  is_channel?: boolean;
  is_group?: boolean;
  is_im?: boolean;
  is_mpim?: boolean;
  is_private: boolean;
  is_archived: boolean;
  /** Whether the token's user (the bot) is in the channel. */
  is_member?: boolean;
  created?: number;
  creator?: string;
  [k: string]: unknown;
}

/** A message object, as conversations.history and conversations.replies return it. */
export interface SlackMessage {
  type: string;
  ts: string;
  subtype?: string;
  user?: string;
  bot_id?: string;
  text?: string;
  thread_ts?: string;
  edited?: { user?: string; ts: string };
  [k: string]: unknown;
}

/** A user object, as users.list and users.info return it. */
export interface SlackUser {
  id: string;
  name: string;
  deleted?: boolean;
  is_bot?: boolean;
  is_app_user?: boolean;
  /** Multi-channel guest. */
  is_restricted?: boolean;
  /** Single-channel guest. */
  is_ultra_restricted?: boolean;
  real_name?: string;
  profile?: {
    email?: string;
    real_name?: string;
    display_name?: string;
    [k: string]: unknown;
  };
  [k: string]: unknown;
}

export interface Page<T> {
  items: T[];
  nextCursor?: string;
}

export const GONE = "gone" as const;
export type Gone = typeof GONE;

/** Errors that mean the item is not there for this token. */
const GONE_ERRORS = new Set([
  "channel_not_found",
  "not_in_channel",
  "user_not_found",
  "users_not_found",
  "thread_not_found",
  "message_not_found",
]);

/** Errors only an admin can fix: the token is gone, or lacks a scope. */
const AUTH_ERRORS = new Set([
  "not_authed",
  "invalid_auth",
  "account_inactive",
  "token_revoked",
  "token_expired",
  "no_permission",
  "missing_scope",
  "not_allowed_token_type",
  "team_access_not_granted",
  "ekm_access_denied",
]);

/** Slack refused the token: the connection needs an admin. */
export class SlackAuthError extends ConnectionUnavailable {
  readonly error: string;
  constructor(error: string, detail?: string) {
    super(`slack: ${error}${detail ? ` (${detail})` : ""}`);
    this.name = "SlackAuthError";
    this.error = error;
  }
}

/** Slack answered `ok: false` with an error that is neither gone nor auth. */
export class SlackApiError extends Error {
  readonly error: string;
  constructor(method: string, error: string) {
    super(`slack ${method}: ${error}`);
    this.name = "SlackApiError";
    this.error = error;
  }
}

/** Retry-After when Slack sends none. */
const DEFAULT_RETRY_SECONDS = 60;

/** The channel types the connector mirrors: never DMs or group DMs. */
const CHANNEL_TYPES = "public_channel,private_channel";

interface SlackEnvelope {
  ok: boolean;
  error?: string;
  needed?: string;
  response_metadata?: { next_cursor?: string; messages?: string[] };
}

const nextCursor = (out: SlackEnvelope) =>
  out.response_metadata?.next_cursor || undefined;

/**
 * Talks to Slack through a SourceFetch. Paths are relative to the
 * connection's host: `/api/<method>?<params>`.
 */
export class SlackClient {
  private readonly fetchFn: SourceFetch;
  private readonly pageSize?: number;

  constructor(fetchFn: SourceFetch, pageSize?: number) {
    this.fetchFn = fetchFn;
    this.pageSize = pageSize;
  }

  /**
   * One page of the workspace's public and private channels the token can
   * see, archived included. Slack filters after paging, so a page may be
   * empty and still have a next cursor.
   */
  async listChannels(cursor?: string): Promise<Page<SlackChannel>> {
    const out = await this.call<{ channels: SlackChannel[] }>(
      "conversations.list",
      {
        types: CHANNEL_TYPES,
        exclude_archived: "false",
        ...this.paging(cursor),
      },
    );
    return { items: out.channels, nextCursor: nextCursor(out) };
  }

  async getChannel(channel: string): Promise<SlackChannel | Gone> {
    const out = await this.call<{ channel: SlackChannel }>(
      "conversations.info",
      { channel },
      true,
    );
    return out === GONE ? GONE : out.channel;
  }

  /** One page of the channel's top-level messages, newest first. Thread replies are not included. */
  async listMessages(
    channel: string,
    cursor?: string,
  ): Promise<Page<SlackMessage> | Gone> {
    const out = await this.call<{ messages: SlackMessage[] }>(
      "conversations.history",
      { channel, ...this.paging(cursor) },
      true,
    );
    return out === GONE
      ? GONE
      : { items: out.messages, nextCursor: nextCursor(out) };
  }

  /**
   * The channel's message with this ts, if conversations.history still has
   * it: oldest = latest = ts, inclusive, limit 1.
   */
  async getMessage(channel: string, ts: string): Promise<SlackMessage | Gone> {
    const out = await this.call<{ messages: SlackMessage[] }>(
      "conversations.history",
      { channel, latest: ts, oldest: ts, inclusive: "true", limit: "1" },
      true,
    );
    if (out === GONE) return GONE;
    return out.messages.find((m) => m.ts === ts) ?? GONE;
  }

  /**
   * One page of a thread's replies, oldest first, without its parent
   * (conversations.replies starts each thread with it). "gone" once the
   * parent, or the channel, is.
   */
  async listReplies(
    channel: string,
    thread: string,
    cursor?: string,
  ): Promise<Page<SlackMessage> | Gone> {
    const out = await this.call<{ messages: SlackMessage[] }>(
      "conversations.replies",
      { channel, ts: thread, ...this.paging(cursor) },
      true,
    );
    return out === GONE
      ? GONE
      : {
          items: out.messages.filter((m) => m.ts !== thread),
          nextCursor: nextCursor(out),
        };
  }

  /** The thread's reply with this ts, if conversations.replies still has it. */
  async getReply(
    channel: string,
    thread: string,
    ts: string,
  ): Promise<SlackMessage | Gone> {
    if (ts === thread) return GONE;
    const out = await this.call<{ messages: SlackMessage[] }>(
      "conversations.replies",
      {
        channel,
        ts: thread,
        latest: ts,
        oldest: ts,
        inclusive: "true",
        limit: "1",
      },
      true,
    );
    if (out === GONE) return GONE;
    return out.messages.find((m) => m.ts === ts) ?? GONE;
  }

  async listMembers(
    channel: string,
    cursor?: string,
  ): Promise<Page<string> | Gone> {
    const out = await this.call<{ members: string[] }>(
      "conversations.members",
      { channel, ...this.paging(cursor) },
      true,
    );
    return out === GONE
      ? GONE
      : { items: out.members, nextCursor: nextCursor(out) };
  }

  /** Every member of the channel, every page; "gone" if the channel is. */
  async allMembers(channel: string): Promise<string[] | Gone> {
    const out: string[] = [];
    let cursor: string | undefined;
    do {
      const page = await this.listMembers(channel, cursor);
      if (page === GONE) return GONE;
      out.push(...page.items);
      cursor = page.nextCursor;
    } while (cursor);
    return out;
  }

  async listUsers(cursor?: string): Promise<Page<SlackUser>> {
    const out = await this.call<{ members: SlackUser[] }>(
      "users.list",
      this.paging(cursor),
    );
    return { items: out.members, nextCursor: nextCursor(out) };
  }

  /** Every user of the workspace, every page: bots and deactivated users included. */
  async allUsers(): Promise<SlackUser[]> {
    const out: SlackUser[] = [];
    let cursor: string | undefined;
    do {
      const page = await this.listUsers(cursor);
      out.push(...page.items);
      cursor = page.nextCursor;
    } while (cursor);
    return out;
  }

  async getUser(user: string): Promise<SlackUser | Gone> {
    const out = await this.call<{ user: SlackUser }>(
      "users.info",
      { user },
      true,
    );
    return out === GONE ? GONE : out.user;
  }

  private paging(cursor: string | undefined): Record<string, string> {
    const q: Record<string, string> = {};
    if (cursor !== undefined) q.cursor = cursor;
    if (this.pageSize) q.limit = String(this.pageSize);
    return q;
  }

  private call<T>(
    method: string,
    params: Record<string, string>,
    gone: true,
  ): Promise<(T & SlackEnvelope) | Gone>;
  private call<T>(
    method: string,
    params: Record<string, string>,
  ): Promise<T & SlackEnvelope>;
  private async call<T>(
    method: string,
    params: Record<string, string>,
    gone = false,
  ): Promise<(T & SlackEnvelope) | Gone> {
    const query = new URLSearchParams(params).toString();
    const path = `/api/${method}${query ? `?${query}` : ""}`;
    const res = await this.fetchFn(path);
    if (res.status === 429) {
      await res.body?.cancel();
      throw RateLimited.fromResponse(res, DEFAULT_RETRY_SECONDS);
    }
    if (!res.ok) {
      const text = await res.text().catch(() => "");
      throw new Error(`slack ${method}: HTTP ${res.status} ${text}`.trim());
    }
    const out = (await res.json()) as T & SlackEnvelope;
    if (out.ok) return out;
    const error = out.error ?? "unknown_error";
    if (error === "ratelimited")
      throw RateLimited.fromResponse(res, DEFAULT_RETRY_SECONDS);
    if (AUTH_ERRORS.has(error))
      throw new SlackAuthError(error, out.needed && `needs ${out.needed}`);
    if (gone && GONE_ERRORS.has(error)) return GONE;
    throw new SlackApiError(method, error);
  }
}
