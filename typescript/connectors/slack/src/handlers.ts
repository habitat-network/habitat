// The Slack connector's handlers: mirror a workspace's public and private
// channels as memberspaces, their messages as records shaped like Slack's
// message objects, and channel membership as readers. Modelled on the
// reference connector (typescript/connectors/reference).
//
// Content work writes records and never sets readers, and is the only work
// that creates spaces (always empty); access work sets readers on spaces
// that exist and never writes records. Every handler re-reads Slack and
// writes what it finds, so an event handled twice, or out of order, gives
// the same result.
//
// What is mirrored: the channels the token's bot is in (`is_member`); a
// bot token cannot read the history of a channel it is not in. DMs and
// group DMs never. Each channel space holds three collections:
// - message: conversations.history, top-level messages and thread
//   broadcasts, keyed by ts;
// - reply: conversations.replies, every reply in a thread (broadcasts too),
//   keyed by ts, with thread_ts naming the parent message;
// - conversation: the channel itself, as conversations.info returns it,
//   keyed self.
//
// Readers: a public channel's are every mapped Slack user ("all"); a private
// channel's are its conversations.members. Both are staged by Slack user id
// (GroupState.stageReaders) and turned into member DIDs through the group's
// identity mapping, which is published in an identity space every member
// reads. The mapping is the admin's links plus email matches: a Slack user
// whose profile email a member verified (pear's network.habitat.member.email
// records in the org's metadata space) is linked to that member. See docs/superpowers/specs/2026-12-15-external-connectors-design.md,
// "Identities, staged readers and record shape".
//
// Archived channels stay mirrored: the space and its records remain, and
// their readers are not re-read from Slack while a staged list exists (an
// archived channel's membership cannot change). Unarchiving re-reads them.

import type {
  Bookkeeping,
  Connector,
  Did,
  GroupContext,
  IdentityAccessBody,
  IdentityContentBody,
  Lane,
  RecordPut,
  SourceUser,
  SpaceUri,
} from "@habitat-network/connector-sdk";
import {
  closeCrawl,
  createIdentities,
  GONE_CHUNK,
  isSpaceNotFound,
  matchByEmail,
  removeGone,
  spaceUri,
  toRecordValue,
} from "@habitat-network/connector-sdk";

import {
  GONE,
  SlackClient,
  type SlackChannel,
  type SlackMessage,
  type SlackSettings,
  type SlackUser,
} from "./source.ts";

// Kept here for the tests and the app, which import them from the connector.
export {
  IDENTITIES_SKEY,
  MEMBER_EMAIL_COLLECTION,
  METADATA_SPACE_TYPE,
} from "@habitat-network/connector-sdk";

export const SPACE_TYPE = "network.habitat.connector.slack.channel";
export const MESSAGE_COLLECTION = "network.habitat.connector.slack.message";
export const REPLY_COLLECTION = "network.habitat.connector.slack.reply";
export const CONVERSATION_COLLECTION =
  "network.habitat.connector.slack.conversation";
/** The conversation record's key: one per channel space. */
export const CONVERSATION_RKEY = "self";
export const IDENTITIES_SPACE_TYPE =
  "network.habitat.connector.slack.identities";
export const IDENTITY_COLLECTION = "network.habitat.connector.slack.identity";

export type ContentBody =
  | { t: "crawl.channels"; crawl?: string; cursor?: string }
  | { t: "crawl.messages"; channel: string; crawl?: string; cursor?: string }
  | { t: "message"; channel: string; ts: string }
  | {
      t: "crawl.replies";
      channel: string;
      thread: string;
      crawl?: string;
      cursor?: string;
    }
  | { t: "reply"; channel: string; thread: string; ts: string }
  /** Deletes what a crawl found gone: channels, a channel's messages or a thread's replies. */
  | { t: "crawl.gone"; crawl: string; kind: "channels" }
  | { t: "crawl.gone"; crawl: string; kind: "messages"; channel: string }
  | {
      t: "crawl.gone";
      crawl: string;
      kind: "replies";
      channel: string;
      thread: string;
      /** The thread is gone too, not only replies in it. */
      whole?: boolean;
    }
  | { t: "channel"; channel: string }
  | { t: "conversation"; channel: string }
  | IdentityContentBody;

export type AccessBody =
  | { t: "crawl.access"; cursor?: string }
  | { t: "channel.access"; channel: string }
  | { t: "channel.apply"; channel: string }
  | IdentityAccessBody;

export type SlackBody = ContentBody | AccessBody;

export type Work = { lane: Lane; body: SlackBody };

const CHANNELS_SCOPE = "channels";
const messagesScope = (channel: string) => `messages:${channel}`;
/** A channel's threads; each thread's replies are a sub-scope of it. */
const repliesScope = (channel: string) => `replies:${channel}`;
const threadScope = (channel: string, thread: string) =>
  `${repliesScope(channel)}/${thread}`;
const accessKey = (channel: string) => `channel:${channel}`;

/** A channel's space; for writing or deleting without creating it. */
const channelSpace = (group: Did, channel: string) =>
  spaceUri(group, SPACE_TYPE, channel);

/** Whether the connector mirrors this channel: a channel (not a DM) its bot is in. */
export function mirrored(ch: SlackChannel): boolean {
  return !ch.is_im && !ch.is_mpim && ch.is_member !== false;
}

// --- Events API ---------------------------------------------------------

/** The parts of an Events API payload the connector reads. */
interface EventEnvelope {
  type?: string;
  challenge?: unknown;
  event?: SlackEvent;
  /** The installation's users this event was delivered for: the bot. */
  authorizations?: { user_id?: string; is_bot?: boolean }[];
}

interface SlackEvent {
  type?: string;
  subtype?: string;
  channel?: string | { id?: string };
  channel_type?: string;
  user?: string;
  ts?: string;
  thread_ts?: string;
  deleted_ts?: string;
  message?: { ts?: string; thread_ts?: string; subtype?: string };
  previous_message?: { ts?: string; thread_ts?: string; subtype?: string };
}

/**
 * The workspace an Events API request is about (its team_id), by which
 * the app routes events of Habitat's shared Slack app to the groups
 * connected to that workspace.
 */
export function webhookAccountOf(payload: unknown): string | undefined {
  const team = (payload as { team_id?: unknown } | null)?.team_id;
  return typeof team === "string" && team ? team : undefined;
}

/**
 * The challenge to answer a `url_verification` request with, or undefined
 * for any other payload. Answer it only after the request's signature
 * verified (network.habitat.credential.verifyWebhook): it is not work.
 */
export function urlVerificationChallenge(payload: unknown): string | undefined {
  const p = payload as EventEnvelope | null;
  if (p?.type === "url_verification" && typeof p.challenge === "string")
    return p.challenge;
  return undefined;
}

const channelId = (c: SlackEvent["channel"]): string | undefined =>
  typeof c === "string" ? c : c?.id;

/** A reply inside a thread (a broadcast one too): its thread_ts is its parent's. */
const isInThread = (
  m: { ts?: string; thread_ts?: string } | undefined,
): m is { ts: string; thread_ts: string } =>
  !!m?.ts && !!m.thread_ts && m.thread_ts !== m.ts;

/** Message subtypes that change the channel itself. */
const CHANNEL_CHANGES = new Set([
  "channel_topic",
  "channel_purpose",
  "channel_name",
  "group_topic",
  "group_purpose",
  "group_name",
]);

const channelWork = (channel: string): Work => ({
  lane: "content",
  body: { t: "channel", channel },
});
const conversationWork = (channel: string): Work => ({
  lane: "content",
  body: { t: "conversation", channel },
});
const accessWork = (channel: string): Work => ({
  lane: "access",
  body: { t: "channel.access", channel },
});

/** Classifies one Events API payload into queue work. */
export function eventToWork(payload: unknown): Work[] {
  const p = payload as EventEnvelope | null;
  if (p?.type !== "event_callback" || !p.event) return [];
  const e = p.event;
  // A new Slack user: link them if a member verified their email.
  if (e.type === "team_join") return identitiesMatch();
  const channel = channelId(e.channel);
  if (!channel) return [];
  switch (e.type) {
    case "message": {
      if (e.channel_type === "im" || e.channel_type === "mpim") return [];
      let ts: string | undefined;
      let probe:
        { ts?: string; thread_ts?: string; subtype?: string } | undefined;
      if (e.subtype === "message_changed") {
        ts = e.message?.ts;
        probe = e.message;
      } else if (e.subtype === "message_deleted") {
        ts = e.deleted_ts;
        probe = e.previous_message;
      } else {
        ts = e.ts;
        probe = e;
      }
      if (!ts) return [];
      const work: Work[] = [];
      const thread = isInThread(probe) ? probe.thread_ts : undefined;
      // A broadcast reply is in the channel's history too.
      if (!thread || probe?.subtype === "thread_broadcast")
        work.push({ lane: "content", body: { t: "message", channel, ts } });
      // A reply also changes its parent's reply_count, reply_users and
      // latest_reply, and Slack sends no separate event for that
      // (message_replied arrives as a plain message with thread_ts): re-read
      // the parent too.
      if (thread) {
        work.push(
          { lane: "content", body: { t: "reply", channel, thread, ts } },
          { lane: "content", body: { t: "message", channel, ts: thread } },
        );
      }
      if (e.subtype && CHANNEL_CHANGES.has(e.subtype))
        work.push(conversationWork(channel));
      return work;
    }
    case "member_joined_channel":
    case "member_left_channel": {
      // The bot itself joining or leaving starts or ends the mirror.
      const bots = new Set((p.authorizations ?? []).map((a) => a.user_id));
      if (e.user && bots.has(e.user))
        return [channelWork(channel), accessWork(channel)];
      // num_members changes.
      return [conversationWork(channel), accessWork(channel)];
    }
    case "channel_created":
    case "channel_unarchive":
    case "group_unarchive":
    case "channel_left":
    case "group_left":
      return [channelWork(channel), accessWork(channel)];
    case "channel_deleted":
    case "group_deleted":
      return [channelWork(channel)];
    case "channel_archive":
    case "group_archive":
    case "channel_rename":
    case "group_rename":
      // The space and its readers stay; the channel record changes.
      return [conversationWork(channel)];
    default:
      // user_change: an email change is picked up by the next sync's
      // identities.match. A public channel is staged for every Slack user,
      // so a newly mapped user reads it once identities.set applies.
      return [];
  }
}

/** The periodic sync: a full content crawl, an access crawl, and the identity space's readers. */
export function crawlStart(): Work[] {
  return [
    { lane: "content", body: { t: "crawl.channels" } },
    { lane: "access", body: { t: "crawl.access" } },
    { lane: "access", body: { t: "identities.match" } },
    { lane: "access", body: { t: "identities.access" } },
  ];
}

/**
 * Links Slack users to members by email: each Slack user whose profile email
 * matches exactly one member's verified email (the org's metadata space) is
 * mapped to that member, unless the mapping already has the Slack user. A
 * link the admin made is never replaced.
 */
export function identitiesMatch(): Work[] {
  return [{ lane: "access", body: { t: "identities.match" } }];
}

/**
 * Replaces the mapping of Slack user ids to member DIDs. Spaces staged for
 * a changed id get readers from the staged list, without a Slack read.
 */
export function identitiesSet(map: Record<string, Did>): Work[] {
  return [{ lane: "access", body: { t: "identities.set", map, at: Date.now() } }];
}

/**
 * Suggested mappings: each Slack user whose profile email matches exactly
 * one member's email (case-insensitive) → that member. Deactivated users,
 * bots and Slackbot are left out, and an email two Slack users share maps
 * neither. The admin confirms before they become identitiesSet's map.
 */
export function suggestIdentities(
  users: SlackUser[],
  members: { did: Did; email?: string }[],
): Record<string, Did> {
  return matchByEmail(linkableUsers(users), members);
}

/** The Slack users who may be linked: not deactivated, a bot, an app user or Slackbot. */
function linkableUsers(users: SlackUser[]): SourceUser[] {
  return users
    .filter(
      (u) =>
        !u.deleted && !u.is_bot && !u.is_app_user && u.id !== "USLACKBOT",
    )
    .map((u) => ({ id: u.id, email: u.profile?.email }));
}

// --- Records ------------------------------------------------------------

/** atproto record key syntax. A Slack ts ("1700000000.000200") fits as is. */
const RKEY = /^[A-Za-z0-9._:~-]{1,512}$/;
export function messageRkey(ts: string): string {
  if (!RKEY.test(ts) || ts === "." || ts === "..")
    throw new Error(`slack: ts ${JSON.stringify(ts)} is not a record key`);
  return ts;
}

/** A message record: Slack's message object as conversations.history returns it. */
function messageRecord(m: SlackMessage): RecordPut {
  return {
    collection: MESSAGE_COLLECTION,
    rkey: messageRkey(m.ts),
    value: {
      $type: MESSAGE_COLLECTION,
      ...(toRecordValue(m) as Record<string, unknown>),
    },
  };
}

/** A reply record: Slack's message object as conversations.replies returns it. */
function replyRecord(m: SlackMessage): RecordPut {
  return {
    collection: REPLY_COLLECTION,
    rkey: messageRkey(m.ts),
    value: {
      $type: REPLY_COLLECTION,
      ...(toRecordValue(m) as Record<string, unknown>),
    },
  };
}

/** The channel record: Slack's conversation object as conversations.info returns it. */
function conversationRecord(ch: SlackChannel): RecordPut {
  return {
    collection: CONVERSATION_COLLECTION,
    rkey: CONVERSATION_RKEY,
    value: {
      $type: CONVERSATION_COLLECTION,
      ...(toRecordValue(ch) as Record<string, unknown>),
    },
  };
}

/** A thread parent: a message whose thread_ts is its own ts. */
const isParent = (m: SlackMessage) => m.thread_ts === m.ts;

async function sourceFor(ctx: GroupContext): Promise<SlackClient> {
  const settings = await ctx.state.getSetting<SlackSettings>("source");
  return new SlackClient(ctx.source, settings?.pageSize);
}

const identities = createIdentities({
  spaceType: IDENTITIES_SPACE_TYPE,
  collection: IDENTITY_COLLECTION,
  users: async (ctx) => linkableUsers(await (await sourceFor(ctx)).allUsers()),
  // A changed mapping changes the readers of every channel staged for it.
  restage: async (ctx, changed) => {
    const channels = await ctx.state.stagedSpaces(changed);
    await ctx.enqueueAll(
      "access",
      channels.map((channel) => ({ t: "channel.apply", channel })),
    );
  },
});
export const identitiesSpace = identities.space;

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
    if (isSpaceNotFound(err)) return;
    throw err;
  }
}

export function createSlackConnector(): Connector<SlackBody> {
  async function crawlChannels(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "crawl.channels" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    const crawl = body.crawl ?? (await ctx.state.beginCrawl(CHANNELS_SCOPE));
    const page = await source.listChannels(body.cursor);
    // A channel the bot is not in is not mirrored; a known one is removed
    // when the crawl finishes without seeing it.
    const channels = page.items.filter(mirrored);
    const fresh: string[] = [];
    for (const ch of channels) {
      if (!(await ctx.state.isKnown(CHANNELS_SCOPE, ch.id))) fresh.push(ch.id);
      const space = await ctx.pear.createClosedSpace(SPACE_TYPE, ch.id);
      // conversations.list gives the same conversation object as
      // conversations.info.
      await ctx.pear.putRecords(space, [conversationRecord(ch)]);
    }
    // Marking a channel seen also makes it known, which is what lets access
    // work give its space readers (see applyStaged).
    await ctx.state.markSeen(
      crawl,
      channels.map((ch) => ch.id),
    );
    for (const ch of channels) {
      await ctx.enqueue("content", { t: "crawl.messages", channel: ch.id });
    }
    // Channels already known get their access sync from crawl.access; only a
    // new one needs it now.
    for (const id of fresh)
      await ctx.enqueue("access", { t: "channel.access", channel: id });
    if (page.nextCursor) {
      await ctx.enqueue("content", {
        t: "crawl.channels",
        crawl,
        cursor: page.nextCursor,
      });
      return;
    }
    await closeCrawl(ctx, crawl, { t: "crawl.gone", crawl, kind: "channels" });
  }

  /** Deletes what a crawl found gone. */
  async function crawlGone(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "crawl.gone" }>,
  ): Promise<void> {
    if (body.kind === "channels") {
      return removeGone(ctx, body.crawl, {
        size: 1,
        remove: ([channel]) => ctx.pear.deleteSpace(channelSpace(ctx.group, channel!)),
        forget: channelState,
      });
    }
    const { channel, kind } = body;
    const collection = kind === "messages" ? MESSAGE_COLLECTION : REPLY_COLLECTION;
    await removeGone(ctx, body.crawl, {
      size: GONE_CHUNK,
      remove: async (keys) => {
        await ctx.pear.deleteRecords(
          channelSpace(ctx.group, channel),
          keys.map((rkey) => ({ collection, rkey })),
        );
        if (kind === "messages") await dropThreads(ctx, channel, keys);
      },
      done:
        kind === "replies" && body.whole
          ? threadState(channel, body.thread)
          : [],
    });
  }

  async function removeChannel(
    ctx: GroupContext<"content">,
    channel: string,
  ): Promise<void> {
    await ctx.pear.deleteSpace(channelSpace(ctx.group, channel));
    await ctx.state.batch([
      ["forget", CHANNELS_SCOPE, channel],
      ...channelState(channel),
    ]);
  }

  /** What is kept of a mirrored channel, and goes with it. */
  function channelState(channel: string): Bookkeeping[] {
    return [
      ["forgetScope", messagesScope(channel)],
      ["forgetScope", repliesScope(channel)],
      ["dropStaged", channel],
    ];
  }

  async function crawlMessages(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "crawl.messages" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    const page = await source.listMessages(body.channel, body.cursor);
    // The channel is gone, or the bot left it: its `channel` work or the
    // channel crawl removes the space.
    if (page === GONE) return;
    const crawl =
      body.crawl ?? (await ctx.state.beginCrawl(messagesScope(body.channel)));
    const space = await ctx.pear.createClosedSpace(SPACE_TYPE, body.channel);
    const records = page.items.map(messageRecord);
    if (records.length) await ctx.pear.putRecords(space, records);
    await ctx.state.markSeen(
      crawl,
      records.map((r) => r.rkey),
    );
    for (const m of page.items.filter(isParent)) {
      await ctx.enqueue("content", {
        t: "crawl.replies",
        channel: body.channel,
        thread: m.ts,
      });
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
    await closeCrawl(ctx, crawl, {
      t: "crawl.gone",
      crawl,
      kind: "messages",
      channel: body.channel,
    });
  }

  /** What is kept of a thread besides its replies, and goes with it. */
  function threadState(channel: string, thread: string): Bookkeeping[] {
    return [["forget", repliesScope(channel), thread]];
  }

  /** The threads deleted messages had: their replies go too. */
  async function dropThreads(
    ctx: GroupContext<"content">,
    channel: string,
    messages: string[],
  ): Promise<void> {
    const threaded = await ctx.state.batch(
      messages.map((ts) => ["isKnown", repliesScope(channel), ts]),
    );
    await ctx.enqueueAll(
      "content",
      messages
        .filter((_, i) => threaded[i])
        .map((thread) => ({ t: "crawl.replies", channel, thread })),
    );
  }

  async function crawlReplies(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "crawl.replies" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    const scope = threadScope(body.channel, body.thread);
    const page = await source.listReplies(
      body.channel,
      body.thread,
      body.cursor,
    );
    if (page === GONE) {
      // The parent (or the channel) is gone: so is every reply in the
      // thread. A crawl that sees nothing finds them all gone.
      const crawl = await ctx.state.beginCrawl(scope);
      await closeCrawl(
        ctx,
        crawl,
        {
          t: "crawl.gone",
          crawl,
          kind: "replies",
          channel: body.channel,
          thread: body.thread,
          whole: true,
        },
        { done: threadState(body.channel, body.thread) },
      );
      return;
    }
    const crawl = body.crawl ?? (await ctx.state.beginCrawl(scope));
    const space = await ctx.pear.createClosedSpace(SPACE_TYPE, body.channel);
    await ctx.state.remember(repliesScope(body.channel), body.thread);
    const records = page.items.map(replyRecord);
    if (records.length) await ctx.pear.putRecords(space, records);
    await ctx.state.markSeen(
      crawl,
      records.map((r) => r.rkey),
    );
    if (page.nextCursor) {
      await ctx.enqueue("content", { ...body, crawl, cursor: page.nextCursor });
      return;
    }
    await closeCrawl(ctx, crawl, {
      t: "crawl.gone",
      crawl,
      kind: "replies",
      channel: body.channel,
      thread: body.thread,
    });
  }

  async function reply(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "reply" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    const scope = threadScope(body.channel, body.thread);
    const rkey = messageRkey(body.ts);
    const m = await source.getReply(body.channel, body.thread, body.ts);
    if (m === GONE) {
      await ctx.pear.deleteRecords(channelSpace(ctx.group, body.channel), [
        { collection: REPLY_COLLECTION, rkey },
      ]);
      await ctx.state.forget(scope, rkey);
      return;
    }
    const space = await ctx.pear.createClosedSpace(SPACE_TYPE, body.channel);
    await ctx.pear.putRecords(space, [replyRecord(m)]);
    await ctx.state.remember(repliesScope(body.channel), body.thread);
    await ctx.state.remember(scope, rkey);
  }

  /** Rewrites a mirrored channel's conversation record. */
  async function conversation(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "conversation" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    const ch = await source.getChannel(body.channel);
    // Gone, or not mirrored: `channel` work removes the space. Not yet
    // known: the work that creates the space writes the record with it.
    if (ch === GONE || !mirrored(ch)) return;
    if (!(await ctx.state.isKnown(CHANNELS_SCOPE, ch.id))) return;
    await ctx.pear.putRecords(channelSpace(ctx.group, ch.id), [
      conversationRecord(ch),
    ]);
  }

  async function message(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "message" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    const scope = messagesScope(body.channel);
    const rkey = messageRkey(body.ts);
    const m = await source.getMessage(body.channel, body.ts);
    if (m === GONE) {
      await ctx.pear.deleteRecords(channelSpace(ctx.group, body.channel), [
        { collection: MESSAGE_COLLECTION, rkey },
      ]);
      await ctx.state.forget(scope, rkey);
      await dropThreads(ctx, body.channel, [body.ts]);
      return;
    }
    const space = await ctx.pear.createClosedSpace(SPACE_TYPE, body.channel);
    await ctx.pear.putRecords(space, [messageRecord(m)]);
    await ctx.state.remember(scope, rkey);
  }

  async function channel(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "channel" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    const ch = await source.getChannel(body.channel);
    if (ch === GONE || !mirrored(ch)) {
      await removeChannel(ctx, body.channel);
      return;
    }
    const space = await ctx.pear.createClosedSpace(SPACE_TYPE, ch.id);
    await ctx.pear.putRecords(space, [conversationRecord(ch)]);
    await ctx.state.remember(CHANNELS_SCOPE, ch.id);
    await ctx.enqueue("access", { t: "channel.access", channel: ch.id });
    await ctx.enqueue("content", { t: "crawl.messages", channel: ch.id });
  }

  async function channelAccess(
    ctx: GroupContext<"access">,
    body: Extract<AccessBody, { t: "channel.access" }>,
  ): Promise<void> {
    const key = accessKey(body.channel);
    // Taken before reading Slack, so an older read never lands last.
    const gen = await ctx.state.nextGeneration(key);
    const source = await sourceFor(ctx);
    const ch = await source.getChannel(body.channel);
    // Gone or no longer mirrored: the content lane removes the space.
    if (ch === GONE || !mirrored(ch)) return;
    // Archived: membership is frozen; keep what was staged.
    if (
      ch.is_archived &&
      (await ctx.state.stagedReaders(ch.id)) !== undefined
    ) {
      await applyStaged(ctx, ch.id, key, gen);
      return;
    }
    if (ch.is_private) {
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
   * Slack user with no mapping gets nothing. Only content work creates
   * spaces: until it has, there is nothing to give readers to, and the
   * content work that creates the space enqueues the access sync.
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
      // Never staged: read Slack.
      await ctx.enqueue("access", { t: "channel.access", channel });
      return;
    }
    await setReaders(ctx, channelSpace(ctx.group, channel), readers, {
      key,
      gen,
    });
  }

  async function channelApply(
    ctx: GroupContext<"access">,
    body: Extract<AccessBody, { t: "channel.apply" }>,
  ): Promise<void> {
    const key = accessKey(body.channel);
    await applyStaged(
      ctx,
      body.channel,
      key,
      await ctx.state.nextGeneration(key),
    );
  }

  async function crawlAccess(
    ctx: GroupContext<"access">,
    body: Extract<AccessBody, { t: "crawl.access" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    const page = await source.listChannels(body.cursor);
    for (const ch of page.items.filter(mirrored)) {
      await ctx.enqueue("access", { t: "channel.access", channel: ch.id });
    }
    if (page.nextCursor)
      await ctx.enqueue("access", {
        t: "crawl.access",
        cursor: page.nextCursor,
      });
  }

  return {
    async handleContent(ctx, body) {
      switch (body.t) {
        case "crawl.channels":
          return crawlChannels(ctx, body);
        case "crawl.messages":
          return crawlMessages(ctx, body);
        case "crawl.gone":
          return crawlGone(ctx, body);
        case "message":
          return message(ctx, body);
        case "crawl.replies":
          return crawlReplies(ctx, body);
        case "reply":
          return reply(ctx, body);
        case "conversation":
          return conversation(ctx, body);
        case "channel":
          return channel(ctx, body);
        default:
          if (await identities.handleContent(ctx, body)) return;
          throw new Error(
            `slack connector: no content handler for ${JSON.stringify(body)}`,
          );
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
        default:
          if (await identities.handleAccess(ctx, body)) return;
          throw new Error(
            `slack connector: no access handler for ${JSON.stringify(body)}`,
          );
      }
    },
  };
}

export const slackConnector: Connector<SlackBody> = createSlackConnector();
