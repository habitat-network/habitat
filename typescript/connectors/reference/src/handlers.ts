// The reference connector's handlers: mirror the fake chat source's channels
// as memberspaces, its messages as records, and channel membership as
// readers. Content work writes records and never sets readers, and is the
// only work that creates spaces (always empty); access work sets readers on
// spaces that exist and never writes records. Every handler re-reads the source and writes what it finds, so a
// message handled twice, or out of order, gives the same result.

import type {
  Connector,
  Did,
  GroupContext,
  Lane,
  RecordPut,
  SpaceUri,
} from "@habitat-network/connector-sdk";
import { PearError } from "@habitat-network/connector-sdk";

import {
  GONE,
  SourceClient,
  type FetchFn,
  type SourceMessage,
  type SourceSettings,
  type SourceUser,
} from "./source.ts";

export const SPACE_TYPE = "network.habitat.connector.reference.channel";
export const MESSAGE_COLLECTION = "network.habitat.connector.reference.message";

export type ContentBody =
  | { t: "crawl.channels"; crawl?: string; cursor?: string }
  | { t: "crawl.messages"; channel: string; crawl?: string; cursor?: string }
  | { t: "message"; channel: string; message: string }
  | { t: "channel"; channel: string };

export type AccessBody =
  | { t: "crawl.access"; cursor?: string }
  | { t: "channel.access"; channel: string };

export type ReferenceBody = ContentBody | AccessBody;

export type Work = { lane: Lane; body: ReferenceBody };

/** The `identities` setting: source account email → member DID. */
export type Identities = Record<string, Did>;

const CHANNELS_SCOPE = "channels";
const messagesScope = (channel: string) => `messages:${channel}`;
const accessKey = (channel: string) => `channel:${channel}`;

/** The URI pear gives a channel's space; for deleting without creating it. */
function channelSpace(group: Did, channel: string): SpaceUri {
  return `at:space/${group}/${SPACE_TYPE}/${channel}`;
}

/** Classifies one fake-source webhook event into queue work. */
export function eventToWork(event: {
  type: string;
  channelId?: string;
  messageId?: string;
  userId?: string;
}): Work[] {
  const channel = event.channelId;
  switch (event.type) {
    case "message.created":
    case "message.updated":
    case "message.deleted":
      if (!channel || !event.messageId) return [];
      return [{ lane: "content", body: { t: "message", channel, message: event.messageId } }];
    case "channel.created":
      if (!channel) return [];
      return [
        { lane: "content", body: { t: "channel", channel } },
        { lane: "access", body: { t: "channel.access", channel } },
      ];
    case "channel.deleted":
      if (!channel) return [];
      return [{ lane: "content", body: { t: "channel", channel } }];
    case "channel.members_changed":
    case "channel.privacy_changed":
      if (!channel) return [];
      return [{ lane: "access", body: { t: "channel.access", channel } }];
    case "user.created":
      // A new user reads every public channel.
      return [{ lane: "access", body: { t: "crawl.access" } }];
    default:
      return [];
  }
}

/** The periodic sync: a full content crawl and an access crawl. */
export function crawlStart(): Work[] {
  return [
    { lane: "content", body: { t: "crawl.channels" } },
    { lane: "access", body: { t: "crawl.access" } },
  ];
}

/**
 * After the identities setting changes: a full crawl, so new mappings take
 * effect now rather than at the next periodic sync (findings 18). Both
 * lanes: readers come from identities, and so does each record's authorDid
 * (findings 32).
 */
export function identitiesChanged(): Work[] {
  return crawlStart();
}

async function sourceFor(ctx: GroupContext, fetchFn?: FetchFn): Promise<SourceClient> {
  const settings = await ctx.state.getSetting<SourceSettings>("source");
  if (!settings) throw new Error("reference connector: the source setting is not configured");
  return new SourceClient(settings, fetchFn);
}

async function identities(ctx: GroupContext): Promise<Identities> {
  return (await ctx.state.getSetting<Identities>("identities")) ?? {};
}

/** Source user id → member DID, for users with a mapped email. */
function didsByUser(users: SourceUser[], ids: Identities): Map<string, Did> {
  const out = new Map<string, Did>();
  for (const u of users) {
    const did = Object.hasOwn(ids, u.email) ? ids[u.email] : undefined;
    if (did) out.set(u.id, did);
  }
  return out;
}

function messageRecord(m: SourceMessage, authors: Map<string, Did>): RecordPut {
  const value: Record<string, unknown> = {
    $type: MESSAGE_COLLECTION,
    text: m.text,
    author: m.authorId,
    createdAt: m.ts,
    sourceId: m.id,
    channelId: m.channelId,
  };
  const authorDid = authors.get(m.authorId);
  if (authorDid) value.authorDid = authorDid;
  if (m.editedTs) value.editedAt = m.editedTs;
  return { collection: MESSAGE_COLLECTION, rkey: m.id, value };
}

/** The connector, with the source reached through fetchFn (tests). */
export function createReferenceConnector(opts: { fetch?: FetchFn } = {}): Connector<ReferenceBody> {
  const fetchFn = opts.fetch;

  async function authorDids(ctx: GroupContext, source: SourceClient): Promise<Map<string, Did>> {
    const ids = await identities(ctx);
    // The source has no single-user lookup; skip the directory when nothing is mapped.
    if (Object.keys(ids).length === 0) return new Map();
    return didsByUser(await source.allUsers(), ids);
  }

  async function crawlChannels(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "crawl.channels" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx, fetchFn);
    const crawl = body.crawl ?? (await ctx.state.beginCrawl(CHANNELS_SCOPE));
    const page = await source.listChannels(body.cursor);
    const fresh: string[] = [];
    for (const ch of page.items) {
      if (!(await ctx.state.isKnown(CHANNELS_SCOPE, ch.id))) fresh.push(ch.id);
      await ctx.pear.createClosedSpace(SPACE_TYPE, ch.id);
    }
    // Marking a channel seen also makes it known, which is what lets access
    // work give its space readers (see channelAccess).
    await ctx.state.markSeen(
      crawl,
      page.items.map((ch) => ch.id),
    );
    for (const ch of page.items) {
      await ctx.enqueue("content", { t: "crawl.messages", channel: ch.id });
    }
    // Channels already known get their access sync from crawl.access; only a
    // new one needs it now (findings 21).
    for (const id of fresh) await ctx.enqueue("access", { t: "channel.access", channel: id });
    if (page.nextCursor) {
      await ctx.enqueue("content", { t: "crawl.channels", crawl, cursor: page.nextCursor });
      return;
    }
    for (const gone of await ctx.state.finishCrawl(crawl)) {
      await ctx.pear.deleteSpace(channelSpace(ctx.group, gone));
      await ctx.state.forgetScope(messagesScope(gone));
    }
  }

  async function crawlMessages(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "crawl.messages" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx, fetchFn);
    const page = await source.listMessages(body.channel, body.cursor);
    // The channel is gone: its `channel` work or the channel crawl removes the space.
    if (page === GONE) return;
    const crawl = body.crawl ?? (await ctx.state.beginCrawl(messagesScope(body.channel)));
    const space = await ctx.pear.createClosedSpace(SPACE_TYPE, body.channel);
    if (page.items.length) {
      const authors = await authorDids(ctx, source);
      await ctx.pear.putRecords(
        space,
        page.items.map((m) => messageRecord(m, authors)),
      );
      await ctx.state.markSeen(
        crawl,
        page.items.map((m) => m.id),
      );
    }
    if (page.nextCursor) {
      await ctx.enqueue("content", {
        t: "crawl.messages",
        channel: body.channel,
        crawl,
        cursor: page.nextCursor,
      });
      return;
    }
    const gone = await ctx.state.finishCrawl(crawl);
    if (gone.length) {
      await ctx.pear.deleteRecords(
        space,
        gone.map((rkey) => ({ collection: MESSAGE_COLLECTION, rkey })),
      );
    }
  }

  async function message(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "message" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx, fetchFn);
    const scope = messagesScope(body.channel);
    const m = await source.getMessage(body.message);
    if (m === GONE) {
      await ctx.pear.deleteRecords(channelSpace(ctx.group, body.channel), [
        { collection: MESSAGE_COLLECTION, rkey: body.message },
      ]);
      await ctx.state.forget(scope, body.message);
      return;
    }
    // The source's channel wins over the event's.
    const space = await ctx.pear.createClosedSpace(SPACE_TYPE, m.channelId);
    await ctx.pear.putRecords(space, [messageRecord(m, await authorDids(ctx, source))]);
    await ctx.state.remember(messagesScope(m.channelId), m.id);
  }

  async function channel(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "channel" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx, fetchFn);
    const ch = await source.getChannel(body.channel);
    if (ch === GONE) {
      await ctx.pear.deleteSpace(channelSpace(ctx.group, body.channel));
      await ctx.state.forget(CHANNELS_SCOPE, body.channel);
      await ctx.state.forgetScope(messagesScope(body.channel));
      return;
    }
    await ctx.pear.createClosedSpace(SPACE_TYPE, ch.id);
    await ctx.state.remember(CHANNELS_SCOPE, ch.id);
    await ctx.enqueue("access", { t: "channel.access", channel: ch.id });
    await ctx.enqueue("content", { t: "crawl.messages", channel: ch.id });
  }

  async function channelAccess(
    ctx: GroupContext<"access">,
    body: Extract<AccessBody, { t: "channel.access" }>,
  ): Promise<void> {
    const key = accessKey(body.channel);
    // Taken before reading the source, so an older read never lands last.
    const gen = await ctx.state.nextGeneration(key);
    const source = await sourceFor(ctx, fetchFn);
    const ch = await source.getChannel(body.channel);
    // Gone: the content lane removes the space.
    if (ch === GONE) return;
    let userIds: string[];
    let users: SourceUser[];
    if (ch.private) {
      const members = await source.allMembers(ch.id);
      if (members === GONE) return;
      userIds = members;
      users = await source.allUsers();
    } else {
      users = await source.allUsers();
      userIds = users.map((u) => u.id);
    }
    const dids = didsByUser(users, await identities(ctx));
    // A source user with no member DID gets nothing.
    const readers = [...new Set(userIds.flatMap((id) => dids.get(id) ?? []))].sort();
    // Only content work creates spaces (findings 20): until it has, there is
    // nothing to give readers to, and the content work that creates the
    // space enqueues this sync again. A space deleted while this ran answers
    // SpaceNotFound, which is done too.
    if (!(await ctx.state.isKnown(CHANNELS_SCOPE, ch.id))) return;
    try {
      await ctx.pear.setMembers(channelSpace(ctx.group, ch.id), readers, { key, gen });
    } catch (err) {
      if (err instanceof PearError && err.error === "SpaceNotFound") return;
      throw err;
    }
  }

  async function crawlAccess(
    ctx: GroupContext<"access">,
    body: Extract<AccessBody, { t: "crawl.access" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx, fetchFn);
    const page = await source.listChannels(body.cursor);
    for (const ch of page.items) {
      await ctx.enqueue("access", { t: "channel.access", channel: ch.id });
    }
    if (page.nextCursor) await ctx.enqueue("access", { t: "crawl.access", cursor: page.nextCursor });
  }

  return {
    async handleContent(ctx, body) {
      switch (body.t) {
        case "crawl.channels":
          return crawlChannels(ctx, body);
        case "crawl.messages":
          return crawlMessages(ctx, body);
        case "message":
          return message(ctx, body);
        case "channel":
          return channel(ctx, body);
        default:
          throw new Error(`reference connector: no content handler for ${JSON.stringify(body)}`);
      }
    },
    async handleAccess(ctx, body) {
      switch (body.t) {
        case "channel.access":
          return channelAccess(ctx, body);
        case "crawl.access":
          return crawlAccess(ctx, body);
        default:
          throw new Error(`reference connector: no access handler for ${JSON.stringify(body)}`);
      }
    },
  };
}

export const referenceConnector: Connector<ReferenceBody> = createReferenceConnector();
