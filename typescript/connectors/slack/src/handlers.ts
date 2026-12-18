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
  SlackClient,
  type SlackChannel,
  type SlackMessage,
  type SlackSettings,
  type SlackUser,
} from "./source.ts";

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
/** The identity space's key: one per group. */
export const IDENTITIES_SKEY = "self";

/** The org's metadata space, where pear records each member's verified email. */
export const METADATA_SPACE_TYPE = "network.habitat.metadata";
export const MEMBER_EMAIL_COLLECTION = "network.habitat.member.email";

const MEMBERS_SPACE_TYPE = "org.atgrp.members";
const MEMBERSHIP_COLLECTION = "org.atgrp.membership";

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
  | { t: "channel"; channel: string }
  | { t: "conversation"; channel: string }
  | { t: "identities.publish" };

export type AccessBody =
  | { t: "crawl.access"; cursor?: string }
  | { t: "channel.access"; channel: string }
  | { t: "channel.apply"; channel: string }
  | { t: "identities.set"; map: Record<string, Did> }
  | { t: "identities.access" }
  | { t: "identities.match" };

export type SlackBody = ContentBody | AccessBody;

export type Work = { lane: Lane; body: SlackBody };

const CHANNELS_SCOPE = "channels";
const messagesScope = (channel: string) => `messages:${channel}`;
/** A channel's threads; each thread's replies are a sub-scope of it. */
const repliesScope = (channel: string) => `replies:${channel}`;
const threadScope = (channel: string, thread: string) =>
  `${repliesScope(channel)}/${thread}`;
const accessKey = (channel: string) => `channel:${channel}`;
const IDENTITIES_ACCESS_KEY = "identities";

/** The URI pear gives a space; for writing or deleting without creating it. */
function spaceUri(group: Did, type: string, skey: string): SpaceUri {
  return `at:space/${group}/${type}/${skey}`;
}
const channelSpace = (group: Did, channel: string) =>
  spaceUri(group, SPACE_TYPE, channel);
export const identitiesSpace = (group: Did) =>
  spaceUri(group, IDENTITIES_SPACE_TYPE, IDENTITIES_SKEY);
const membersSpace = (group: Did) =>
  spaceUri(group, MEMBERS_SPACE_TYPE, "self");
const metadataSpace = (group: Did) =>
  spaceUri(group, METADATA_SPACE_TYPE, "self");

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
  return [{ lane: "access", body: { t: "identities.set", map } }];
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
  const byEmail = new Map<string, Did | null>();
  for (const m of members) {
    const email = m.email?.trim().toLowerCase();
    if (!email) continue;
    byEmail.set(
      email,
      byEmail.has(email) && byEmail.get(email) !== m.did ? null : m.did,
    );
  }
  const claims = new Map<string, string[]>();
  for (const u of users) {
    if (u.deleted || u.is_bot || u.is_app_user || u.id === "USLACKBOT")
      continue;
    const email = u.profile?.email?.trim().toLowerCase();
    if (!email || !byEmail.get(email)) continue;
    claims.set(email, [...(claims.get(email) ?? []), u.id]);
  }
  const out: Record<string, Did> = {};
  for (const [email, ids] of claims) {
    if (ids.length === 1) out[ids[0]!] = byEmail.get(email)!;
  }
  return out;
}

// --- Records ------------------------------------------------------------

/**
 * A value pear accepts: the atproto data model has no floats, so a number
 * that is not an integer is kept as its decimal string. Slack's message
 * objects are otherwise strings, integers, booleans, arrays and objects.
 */
function toRecordValue(v: unknown): unknown {
  if (typeof v === "number") return Number.isSafeInteger(v) ? v : String(v);
  if (Array.isArray(v)) return v.map(toRecordValue);
  if (v && typeof v === "object") {
    const out: Record<string, unknown> = {};
    for (const [k, x] of Object.entries(v))
      if (x !== undefined) out[k] = toRecordValue(x);
    return out;
  }
  return v;
}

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

function identityRecord(sourceId: string, did: Did): RecordPut {
  return {
    collection: IDENTITY_COLLECTION,
    rkey: sourceId,
    value: { $type: IDENTITY_COLLECTION, sourceId, did },
  };
}

/** A member email record's email, if it has one. */
function emailOf(value: unknown): string | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const email = (value as { email?: unknown }).email;
  return typeof email === "string" ? email : undefined;
}

async function sourceFor(ctx: GroupContext): Promise<SlackClient> {
  const settings = await ctx.state.getSetting<SlackSettings>("source");
  return new SlackClient(ctx.source, settings?.pageSize);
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
    if (channels.length) {
      await ctx.state.markSeen(
        crawl,
        channels.map((ch) => ch.id),
      );
    }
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
    for (const gone of await ctx.state.finishCrawl(crawl))
      await removeChannel(ctx, gone);
  }

  async function removeChannel(
    ctx: GroupContext<"content">,
    channel: string,
  ): Promise<void> {
    await ctx.pear.deleteSpace(channelSpace(ctx.group, channel));
    await ctx.state.forget(CHANNELS_SCOPE, channel);
    await ctx.state.forgetScope(messagesScope(channel));
    await ctx.state.forgetScope(repliesScope(channel));
    await ctx.state.dropStaged(channel);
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
    if (page.items.length) {
      const records = page.items.map(messageRecord);
      await ctx.pear.putRecords(space, records);
      await ctx.state.markSeen(
        crawl,
        records.map((r) => r.rkey),
      );
    }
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
    const gone = await ctx.state.finishCrawl(crawl);
    if (gone.length) {
      await ctx.pear.deleteRecords(
        space,
        gone.map((rkey) => ({ collection: MESSAGE_COLLECTION, rkey })),
      );
    }
    for (const ts of gone) await dropThread(ctx, body.channel, ts);
  }

  /** A deleted message's thread, if it had one: its replies go too. */
  async function dropThread(
    ctx: GroupContext<"content">,
    channel: string,
    ts: string,
  ): Promise<void> {
    if (await ctx.state.isKnown(repliesScope(channel), ts))
      await ctx.enqueue("content", { t: "crawl.replies", channel, thread: ts });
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
      const gone = await ctx.state.finishCrawl(
        await ctx.state.beginCrawl(scope),
      );
      if (gone.length) {
        await ctx.pear.deleteRecords(
          channelSpace(ctx.group, body.channel),
          gone.map((rkey) => ({ collection: REPLY_COLLECTION, rkey })),
        );
      }
      await ctx.state.forget(repliesScope(body.channel), body.thread);
      return;
    }
    const crawl = body.crawl ?? (await ctx.state.beginCrawl(scope));
    const space = await ctx.pear.createClosedSpace(SPACE_TYPE, body.channel);
    await ctx.state.remember(repliesScope(body.channel), body.thread);
    if (page.items.length) {
      const records = page.items.map(replyRecord);
      await ctx.pear.putRecords(space, records);
      await ctx.state.markSeen(
        crawl,
        records.map((r) => r.rkey),
      );
    }
    if (page.nextCursor) {
      await ctx.enqueue("content", { ...body, crawl, cursor: page.nextCursor });
      return;
    }
    const gone = await ctx.state.finishCrawl(crawl);
    if (gone.length) {
      await ctx.pear.deleteRecords(
        space,
        gone.map((rkey) => ({ collection: REPLY_COLLECTION, rkey })),
      );
    }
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
      await dropThread(ctx, body.channel, body.ts);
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

  /** Writes the identity mapping as records: one per mapped Slack user. */
  async function publishIdentities(
    ctx: GroupContext<"content">,
  ): Promise<void> {
    const ids = await ctx.state.identities();
    const space = await ctx.pear.createClosedSpace(
      IDENTITIES_SPACE_TYPE,
      IDENTITIES_SKEY,
    );
    const existing = await ctx.pear.listRecords(space, IDENTITY_COLLECTION);
    const puts = Object.entries(ids).map(([sourceId, did]) =>
      identityRecord(sourceId, did),
    );
    if (puts.length) await ctx.pear.putRecords(space, puts);
    const stale = existing.filter((r) => !Object.hasOwn(ids, r.rkey));
    if (stale.length) {
      await ctx.pear.deleteRecords(
        space,
        stale.map((r) => ({ collection: IDENTITY_COLLECTION, rkey: r.rkey })),
      );
    }
    await ctx.enqueue("access", { t: "identities.access" });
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

  /** Members' verified emails; none while pear has not made the metadata space. */
  async function memberEmails(
    ctx: GroupContext,
  ): Promise<{ did: Did; email?: string }[]> {
    try {
      const records = await ctx.pear.listRecords(
        metadataSpace(ctx.group),
        MEMBER_EMAIL_COLLECTION,
      );
      return records.map((r) => ({
        did: r.rkey as Did,
        email: emailOf(r.value),
      }));
    } catch (err) {
      if (err instanceof PearError && err.error === "SpaceNotFound") return [];
      throw err;
    }
  }

  async function identitiesMatchHandler(
    ctx: GroupContext<"access">,
  ): Promise<void> {
    const members = await memberEmails(ctx);
    if (!members.length) return;
    const source = await sourceFor(ctx);
    const suggested = suggestIdentities(await source.allUsers(), members);
    const current = await ctx.state.identities();
    const added = Object.keys(suggested).filter(
      (id) => !Object.hasOwn(current, id),
    );
    if (!added.length) return;
    await identitiesSetHandler(ctx, {
      t: "identities.set",
      map: { ...suggested, ...current },
    });
  }

  /** Every member of the group reads the identity space. */
  async function identitiesAccess(ctx: GroupContext<"access">): Promise<void> {
    const gen = await ctx.state.nextGeneration(IDENTITIES_ACCESS_KEY);
    const memberships = await ctx.pear.listRecords(
      membersSpace(ctx.group),
      MEMBERSHIP_COLLECTION,
    );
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
        case "crawl.replies":
          return crawlReplies(ctx, body);
        case "reply":
          return reply(ctx, body);
        case "conversation":
          return conversation(ctx, body);
        case "channel":
          return channel(ctx, body);
        case "identities.publish":
          return publishIdentities(ctx);
        default:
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
        case "identities.set":
          return identitiesSetHandler(ctx, body);
        case "identities.access":
          return identitiesAccess(ctx);
        case "identities.match":
          return identitiesMatchHandler(ctx);
        default:
          throw new Error(
            `slack connector: no access handler for ${JSON.stringify(body)}`,
          );
      }
    },
  };
}

export const slackConnector: Connector<SlackBody> = createSlackConnector();
