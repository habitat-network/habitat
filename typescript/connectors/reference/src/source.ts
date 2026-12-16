// A client for the fake chat source's API (typescript/connectors/fake-source).
// 429 → RateLimited (the queue retries after the source's delay); 404 on a
// single item → "gone"; any other non-2xx → Error (the queue retries with
// backoff).

import { RateLimited } from "@habitat-network/connector-sdk";

/** The `source` setting. */
export interface SourceSettings {
  baseUrl: string;
  token: string;
  webhookSecret: string;
  /** Items per source page; the source's default when unset. */
  pageSize?: number;
}

export interface SourceChannel {
  id: string;
  name: string;
  private: boolean;
}

export interface SourceMessage {
  id: string;
  channelId: string;
  authorId: string;
  text: string;
  ts: string;
  editedTs?: string;
}

export interface SourceUser {
  id: string;
  email: string;
  name: string;
}

export interface Page<T> {
  items: T[];
  nextCursor?: string;
}

export const GONE = "gone" as const;
export type Gone = typeof GONE;

export type FetchFn = (input: string, init?: RequestInit) => Promise<Response>;

export class SourceClient {
  private readonly settings: SourceSettings;
  private readonly fetchFn: FetchFn;

  constructor(settings: SourceSettings, fetchFn: FetchFn = (input, init) => fetch(input, init)) {
    this.settings = settings;
    this.fetchFn = fetchFn;
  }

  async listChannels(cursor?: string): Promise<Page<SourceChannel>> {
    const out = await this.list<{ channels: SourceChannel[]; nextCursor?: string }>(
      "/api/channels",
      cursor,
    );
    return { items: out.channels, nextCursor: out.nextCursor };
  }

  getChannel(id: string): Promise<SourceChannel | Gone> {
    return this.getOne(`/api/channels/${encodeURIComponent(id)}`);
  }

  async listMessages(channel: string, cursor?: string): Promise<Page<SourceMessage> | Gone> {
    const out = await this.list<{ messages: SourceMessage[]; nextCursor?: string }>(
      `/api/channels/${encodeURIComponent(channel)}/messages`,
      cursor,
      true,
    );
    return out === GONE ? GONE : { items: out.messages, nextCursor: out.nextCursor };
  }

  getMessage(id: string): Promise<SourceMessage | Gone> {
    return this.getOne(`/api/messages/${encodeURIComponent(id)}`);
  }

  async listUsers(cursor?: string): Promise<Page<SourceUser>> {
    const out = await this.list<{ users: SourceUser[]; nextCursor?: string }>("/api/users", cursor);
    return { items: out.users, nextCursor: out.nextCursor };
  }

  /** Every member of the channel, every page; "gone" if the channel is. */
  async allMembers(channel: string): Promise<string[] | Gone> {
    const out: string[] = [];
    let cursor: string | undefined;
    do {
      const page = await this.list<{ members: string[]; nextCursor?: string }>(
        `/api/channels/${encodeURIComponent(channel)}/members`,
        cursor,
        true,
      );
      if (page === GONE) return GONE;
      out.push(...page.members);
      cursor = page.nextCursor;
    } while (cursor);
    return out;
  }

  /** Every user of the workspace, every page. */
  async allUsers(): Promise<SourceUser[]> {
    const out: SourceUser[] = [];
    let cursor: string | undefined;
    do {
      const page = await this.listUsers(cursor);
      out.push(...page.items);
      cursor = page.nextCursor;
    } while (cursor);
    return out;
  }

  private async getOne<T>(path: string): Promise<T | Gone> {
    return this.request<T>(path, { gone: true });
  }

  private async list<T>(path: string, cursor: string | undefined, gone: true): Promise<T | Gone>;
  private async list<T>(path: string, cursor: string | undefined): Promise<T>;
  private async list<T>(path: string, cursor: string | undefined, gone = false): Promise<T | Gone> {
    const query: Record<string, string> = {};
    if (cursor !== undefined) query.cursor = cursor;
    if (this.settings.pageSize) query.limit = String(this.settings.pageSize);
    return this.request<T>(path, { query, gone });
  }

  private async request<T>(
    path: string,
    opts: { query?: Record<string, string>; gone?: boolean },
  ): Promise<T | Gone> {
    const url = new URL(path, this.settings.baseUrl);
    for (const [k, v] of Object.entries(opts.query ?? {})) url.searchParams.set(k, v);
    const res = await this.fetchFn(url.toString(), {
      headers: { authorization: `Bearer ${this.settings.token}` },
    });
    if (res.status === 429) {
      await res.body?.cancel();
      throw RateLimited.fromResponse(res);
    }
    if (res.status === 404 && opts.gone) {
      await res.body?.cancel();
      return GONE;
    }
    if (!res.ok) {
      const text = await res.text().catch(() => "");
      throw new Error(`source GET ${url.pathname}: HTTP ${res.status} ${text}`.trim());
    }
    return (await res.json()) as T;
  }
}
