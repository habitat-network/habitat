// The reference connector's handlers: mirror the fake chat source's channels
// as memberspaces, its messages as records shaped like the source's API
// response, and channel membership as readers.
//
// Content work writes records and never sets readers, and is the only work
// that creates spaces (always empty); access work sets readers on spaces
// that exist and never writes records. Every handler re-reads the source and
// writes what it finds, so a message handled twice, or out of order, gives
// the same result.
//
// Readers are staged by source user id (GroupState.stageReaders) and turned
// into member DIDs through the group's identity mapping, so a mapping that
// arrives later is applied from the staged list without asking the source
// again. The mapping itself is published in an identity space every member
// reads. See docs/superpowers/specs/2026-12-15-external-connectors-design.md,
// "Identities, staged readers and record shape".

import type {
  Connector,
  Did,
  GroupContext,
  Lane,
  RecordPut,
  SpaceUri,
} from "@habitat-network/connector-sdk";
import { PearError } from "@habitat-network/connector-sdk";

import { GONE, SourceClient, type SourceMessage, type SourceSettings } from "./source.ts";

export const SPACE_TYPE = "network.habitat.connector.reference.channel";
export const MESSAGE_COLLECTION = "network.habitat.connector.reference.message";
export const IDENTITIES_SPACE_TYPE = "network.habitat.connector.reference.identities";
export const IDENTITY_COLLECTION = "network.habitat.connector.reference.identity";
/** The identity space's key: one per group. */
export const IDENTITIES_SKEY = "self";

const MEMBERS_SPACE_TYPE = "org.atgrp.members";
const MEMBERSHIP_COLLECTION = "org.atgrp.membership";

export type ContentBody =
  | { t: "crawl.channels"; crawl?: string; cursor?: string }
  | { t: "crawl.messages"; channel: string; crawl?: string; cursor?: string }
  | { t: "message"; channel: string; message: string }
  | { t: "channel"; channel: string }
  | { t: "identities.publish" };

export type AccessBody =
  | { t: "crawl.access"; cursor?: string }
  | { t: "channel.access"; channel: string }
  | { t: "channel.apply"; channel: string }
  | { t: "identities.set"; map: Record<string, Did> }
  | { t: "identities.access" };

export type ReferenceBody = ContentBody | AccessBody;

export type Work = { lane: Lane; body: ReferenceBody };

const CHANNELS_SCOPE = "channels";
const messagesScope = (channel: string) => `messages:${channel}`;
const accessKey = (channel: string) => `channel:${channel}`;
const IDENTITIES_ACCESS_KEY = "identities";

/** The URI pear gives a space; for writing or deleting without creating it. */
function spaceUri(group: Did, type: string, skey: string): SpaceUri {
  return `at:space/${group}/${type}/${skey}`;
}
const channelSpace = (group: Did, channel: string) => spaceUri(group, SPACE_TYPE, channel);
export const identitiesSpace = (group: Did) =>
  spaceUri(group, IDENTITIES_SPACE_TYPE, IDENTITIES_SKEY);
const membersSpace = (group: Did) => spaceUri(group, MEMBERS_SPACE_TYPE, "self");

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
    default:
      // user.created: public channels are staged for every source user, and
      // a new user reads them once mapped (identities.set applies it).
      return [];
  }
}

/** The periodic sync: a full content crawl, an access crawl, and the identity space's readers. */
export function crawlStart(): Work[] {
  return [
    { lane: "content", body: { t: "crawl.channels" } },
    { lane: "access", body: { t: "crawl.access" } },
    { lane: "access", body: { t: "identities.access" } },
  ];
}

/**
 * Replaces the mapping of source user ids to member DIDs. Spaces staged for
 * a changed id get readers from the staged list, without a source read.
 */
export function identitiesSet(map: Record<string, Did>): Work[] {
  return [{ lane: "access", body: { t: "identities.set", map } }];
}

/** A message record: the source's message as its API returns it. */
function messageRecord(m: SourceMessage): RecordPut {
  return { collection: MESSAGE_COLLECTION, rkey: m.id, value: { $type: MESSAGE_COLLECTION, ...m } };
}

function identityRecord(sourceId: string, did: Did): RecordPut {
  return {
    collection: IDENTITY_COLLECTION,
    rkey: sourceId,
    value: { $type: IDENTITY_COLLECTION, sourceId, did },
  };
}

async function sourceFor(ctx: GroupContext): Promise<SourceClient> {
  const settings = await ctx.state.getSetting<SourceSettings>("source");
  return new SourceClient(ctx.source, settings?.pageSize);
}

/** Sets readers, unless the space is gone (its content work deleted it while this ran). */
async function setReaders(
  ctx: GroupContext<"access">,
  space: SpaceUri,
  readers: Did[],
  guard: { key: string; gen: number },
): Promise<void> {
  try {
    await ctx.pear.setMembers(space, readers, guard);
  } catch (err) {
    if (err instanceof PearError && err.error === "SpaceNotFound") return;
    throw err;
  }
}

export function createReferenceConnector(): Connector<ReferenceBody> {
  async function crawlChannels(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "crawl.channels" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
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
    for (const gone of await ctx.state.finishCrawl(crawl)) await removeChannel(ctx, gone);
  }

  async function removeChannel(ctx: GroupContext<"content">, channel: string): Promise<void> {
    await ctx.pear.deleteSpace(channelSpace(ctx.group, channel));
    await ctx.state.forget(CHANNELS_SCOPE, channel);
    await ctx.state.forgetScope(messagesScope(channel));
    await ctx.state.dropStaged(channel);
  }

  async function crawlMessages(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "crawl.messages" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    const page = await source.listMessages(body.channel, body.cursor);
    // The channel is gone: its `channel` work or the channel crawl removes the space.
    if (page === GONE) return;
    const crawl = body.crawl ?? (await ctx.state.beginCrawl(messagesScope(body.channel)));
    const space = await ctx.pear.createClosedSpace(SPACE_TYPE, body.channel);
    if (page.items.length) {
      await ctx.pear.putRecords(space, page.items.map(messageRecord));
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
    const source = await sourceFor(ctx);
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
    await ctx.pear.putRecords(space, [messageRecord(m)]);
    await ctx.state.remember(messagesScope(m.channelId), m.id);
  }

  async function channel(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "channel" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    const ch = await source.getChannel(body.channel);
    if (ch === GONE) {
      await removeChannel(ctx, body.channel);
      return;
    }
    await ctx.pear.createClosedSpace(SPACE_TYPE, ch.id);
    await ctx.state.remember(CHANNELS_SCOPE, ch.id);
    await ctx.enqueue("access", { t: "channel.access", channel: ch.id });
    await ctx.enqueue("content", { t: "crawl.messages", channel: ch.id });
  }

  /** Writes the identity mapping as records: one per mapped source user. */
  async function publishIdentities(ctx: GroupContext<"content">): Promise<void> {
    const ids = await ctx.state.identities();
    const space = await ctx.pear.createClosedSpace(IDENTITIES_SPACE_TYPE, IDENTITIES_SKEY);
    const existing = await ctx.pear.listRecords(space, IDENTITY_COLLECTION);
    const puts = Object.entries(ids).map(([sourceId, did]) => identityRecord(sourceId, did));
    if (puts.length) await ctx.pear.putRecords(space, puts);
    const stale = existing.filter((r) => !Object.hasOwn(ids, r.rkey));
    if (stale.length) {
      await ctx.pear.deleteRecords(
        space,
        stale.map((r) => ({ collection: IDENTITY_COLLECTION, rkey: r.rkey })),
      );
    }
    // Readers wait for the space to exist (findings 20), as channels' do.
    await ctx.enqueue("access", { t: "identities.access" });
  }

  async function channelAccess(
    ctx: GroupContext<"access">,
    body: Extract<AccessBody, { t: "channel.access" }>,
  ): Promise<void> {
    const key = accessKey(body.channel);
    // Taken before reading the source, so an older read never lands last.
    const gen = await ctx.state.nextGeneration(key);
    const source = await sourceFor(ctx);
    const ch = await source.getChannel(body.channel);
    // Gone: the content lane removes the space.
    if (ch === GONE) return;
    if (ch.private) {
      const members = await source.allMembers(ch.id);
      if (members === GONE) return;
      await ctx.state.stageReaders(ch.id, members);
    } else {
      await ctx.state.stageReaders(ch.id, "all");
    }
    await applyStaged(ctx, ch.id, key, gen);
  }

  /**
   * Gives a channel's space the readers staged for it, as member DIDs; a
   * source user with no mapping gets nothing. Only content work creates
   * spaces (findings 20): until it has, there is nothing to give readers to,
   * and the content work that creates the space enqueues the access sync.
   */
  async function applyStaged(
    ctx: GroupContext<"access">,
    channel: string,
    key: string,
    gen: number,
  ): Promise<void> {
    if (!(await ctx.state.isKnown(CHANNELS_SCOPE, channel))) return;
    const readers = await ctx.state.stagedReaders(channel);
    if (readers === undefined) {
      // Never staged: read the source.
      await ctx.enqueue("access", { t: "channel.access", channel });
      return;
    }
    await setReaders(ctx, channelSpace(ctx.group, channel), readers, { key, gen });
  }

  async function channelApply(
    ctx: GroupContext<"access">,
    body: Extract<AccessBody, { t: "channel.apply" }>,
  ): Promise<void> {
    const key = accessKey(body.channel);
    await applyStaged(ctx, body.channel, key, await ctx.state.nextGeneration(key));
  }

  async function crawlAccess(
    ctx: GroupContext<"access">,
    body: Extract<AccessBody, { t: "crawl.access" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    const page = await source.listChannels(body.cursor);
    for (const ch of page.items) {
      await ctx.enqueue("access", { t: "channel.access", channel: ch.id });
    }
    if (page.nextCursor) await ctx.enqueue("access", { t: "crawl.access", cursor: page.nextCursor });
  }

  async function identitiesSetHandler(
    ctx: GroupContext<"access">,
    body: Extract<AccessBody, { t: "identities.set" }>,
  ): Promise<void> {
    const changed = await ctx.state.setIdentities(body.map);
    for (const channel of await ctx.state.stagedSpaces(changed)) {
      await ctx.enqueue("access", { t: "channel.apply", channel });
    }
    await ctx.enqueue("content", { t: "identities.publish" });
  }

  /** Every member of the group reads the identity space. */
  async function identitiesAccess(ctx: GroupContext<"access">): Promise<void> {
    const gen = await ctx.state.nextGeneration(IDENTITIES_ACCESS_KEY);
    const memberships = await ctx.pear.listRecords(membersSpace(ctx.group), MEMBERSHIP_COLLECTION);
    const readers = memberships.map((r) => r.rkey as Did).sort();
    await setReaders(ctx, identitiesSpace(ctx.group), readers, {
      key: IDENTITIES_ACCESS_KEY,
      gen,
    });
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
        case "identities.publish":
          return publishIdentities(ctx);
        default:
          throw new Error(`reference connector: no content handler for ${JSON.stringify(body)}`);
      }
    },
    async handleAccess(ctx, body) {
      switch (body.t) {
        case "channel.access":
          return channelAccess(ctx, body);
        case "channel.apply":
          return channelApply(ctx, body);
        case "crawl.access":
          return crawlAccess(ctx, body);
        case "identities.set":
          return identitiesSetHandler(ctx, body);
        case "identities.access":
          return identitiesAccess(ctx);
        default:
          throw new Error(`reference connector: no access handler for ${JSON.stringify(body)}`);
      }
    },
  };
}

export const referenceConnector: Connector<ReferenceBody> = createReferenceConnector();
