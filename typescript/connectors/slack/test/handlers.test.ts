import { describe, expect, it } from "vitest";

import {
  ConnectionUnavailable,
  RateLimited,
  retryDelaySeconds,
  type Did,
  type SourceFetch,
} from "@habitat-network/connector-sdk";
import { Harness } from "@habitat-network/connector-testkit";

import {
  crawlStart,
  eventToWork,
  identitiesSet,
  identitiesSpace,
  CONVERSATION_COLLECTION,
  IDENTITY_COLLECTION,
  identitiesMatch,
  MEMBER_EMAIL_COLLECTION,
  MESSAGE_COLLECTION,
  METADATA_SPACE_TYPE,
  REPLY_COLLECTION,
  slackConnector,
  SPACE_TYPE,
  suggestIdentities,
  urlVerificationChallenge,
  webhookAccountOf,
  type SlackBody,
  type Work,
} from "../src/handlers.ts";
import { SlackAuthError } from "../src/source.ts";
import { FakeSlack } from "../src/testing/fake-slack.ts";

const SEEDS = [1, 2, 3, 42];
const GROUP: Did = "did:plc:group";
const ALICE: Did = "did:plc:alice";
const BOB: Did = "did:plc:bob";
const DAVE: Did = "did:plc:dave";
const ERIN: Did = "did:plc:erin";
const CAROL: Did = "did:plc:carol";
/** The group's members: everyone mapped, plus one who has no Slack account. */
const MEMBERS: Did[] = [ALICE, BOB, CAROL, DAVE, "did:plc:frank"];

/** atproto record key syntax. */
const RKEY = /^[A-Za-z0-9._:~-]{1,512}$/;

interface Workspace {
  slack: FakeSlack;
  /** Channel name → id. */
  ch: Record<string, string>;
  /** Message label → ts. */
  msg: Record<string, string>;
}

/**
 * Users: alice (U1), bob (U2), dave (U4) mapped; carol (U3) unmapped; the
 * bot (UBOT). Channels the bot is in: general and random public; secret
 * (alice, carol), ops (bob, dave) and empty private. Channels it is not in:
 * outside (public) and hidden (private), neither mirrored.
 */
function seedWorkspace(): Workspace {
  const slack = new FakeSlack();
  for (const [id, name] of [
    ["U1", "alice"],
    ["U2", "bob"],
    ["U3", "carol"],
    ["U4", "dave"],
  ] as const) {
    slack.addUser({ id, name, email: `${name}@example.com` });
  }
  const ch: Record<string, string> = {};
  for (const [name, priv, members, bot] of [
    ["general", false, ["U1", "U2"], true],
    ["outside", false, ["U1"], false],
    ["random", false, [], true],
    ["secret", true, ["U1", "U3"], true],
    ["hidden", true, ["U2"], false],
    ["ops", true, ["U2", "U4"], true],
    ["empty", true, [], true],
  ] as const) {
    ch[name] = slack.addChannel({
      name,
      private: priv,
      members: [...members],
      bot,
    });
  }
  const msg: Record<string, string> = {};
  const posts: [string, string, string][] = [
    ["g1", "general", "U1"],
    ["g2", "general", "U2"],
    ["g3", "general", "U3"],
    ["g4", "general", "U4"],
    ["g5", "general", "U1"],
    ["s1", "secret", "U1"],
    ["s2", "secret", "U3"],
    ["s3", "secret", "U1"],
    ["o1", "ops", "U2"],
    ["x1", "outside", "U1"],
    ["h1", "hidden", "U2"],
  ];
  for (const [label, channel, author] of posts)
    msg[label] = slack.post(ch[channel]!, author, label);
  // A thread in general: one reply in the thread only, one also sent to the channel.
  msg.r1 = slack.post(ch.general!, "U2", "r1", { thread_ts: msg.g1 });
  msg.b1 = slack.post(ch.general!, "U4", "b1", {
    thread_ts: msg.g1,
    broadcast: true,
  });
  slack.takeEvents();
  return { slack, ch, msg };
}

/** Slack user id → member DID. Carol (U3) is unmapped. */
function identities(): Record<string, Did> {
  return { U1: ALICE, U2: BOB, U4: DAVE };
}

/**
 * Slack's Web API as pear's credential proxy gives it to the connector: a
 * path on slack.com, with the bot token added. `before` runs ahead of each
 * request.
 */
function sourceOf(
  slack: FakeSlack,
  before?: (path: string) => Promise<void> | void,
): SourceFetch {
  return async (path, init = {}) => {
    await before?.(path);
    return slack.handle(
      new Request(`https://slack.com${path}`, {
        method: init.method ?? "GET",
        body: init.body,
        headers: { ...init.headers, authorization: `Bearer ${slack.token}` },
      }),
    );
  };
}

async function harness(
  ws: Workspace,
  opts: {
    shuffle?: boolean;
    seed?: number;
    maxAttempts?: number;
    source?: SourceFetch;
    pageSize?: number;
  } = {},
) {
  const h = new Harness<SlackBody>(slackConnector, {
    group: GROUP,
    shuffle: opts.shuffle,
    seed: opts.seed,
    maxAttempts: opts.maxAttempts,
    source: opts.source ?? sourceOf(ws.slack),
    allowedReaders: (state) => [
      ...Object.values(state.identities()),
      ...MEMBERS,
    ],
  });
  h.state.setSetting("source", {
    connection: "conn-1",
    pageSize: opts.pageSize ?? 2,
  });
  h.state.setIdentities(identities());
  // The group's members space, as atgrp keeps it: one membership per member DID.
  const members = await h.pear.createClosedSpace("org.atgrp.members", "self");
  await h.pear.putRecords(
    members,
    MEMBERS.map((did) => ({
      collection: "org.atgrp.membership",
      rkey: did,
      value: { role: "member" },
    })),
  );
  h.pear.calls.length = 0;
  return h;
}

function enqueueAll(h: Harness<SlackBody>, work: Work[]) {
  for (const w of work) h.enqueue(w.lane, w.body);
}

/** Feeds every event delivered so far through eventToWork. */
function deliver(h: Harness<SlackBody>, slack: FakeSlack): Work[] {
  const work = slack.takeEvents().flatMap(eventToWork);
  enqueueAll(h, work);
  return work;
}

const space = (channel: string) => `at:space/${GROUP}/${SPACE_TYPE}/${channel}`;

/** Asserts pear mirrors the workspace exactly, and the run was clean. */
function expectMirror(h: Harness<SlackBody>, slack: FakeSlack) {
  expect(h.violations).toEqual([]);
  expect(h.deadLetters).toEqual([]);
  expect(h.pending()).toBe(0);
  const ids = h.state.identities();
  const mirrored = [...slack.channels.values()].filter((c) =>
    c.members.has(slack.botUserId),
  );
  expect(h.pear.spaceKeys(SPACE_TYPE)).toEqual(
    mirrored.map((c) => c.id).sort(),
  );
  for (const ch of mirrored) {
    const uri = space(ch.id);
    const messages = slack.messagesOf(ch.id);
    const records = h.pear.records(uri, MESSAGE_COLLECTION);
    expect([...records.keys()].sort(), `records of ${ch.id}`).toEqual(
      messages.map((m) => m.ts).sort(),
    );
    for (const m of messages) {
      expect(m.ts).toMatch(RKEY);
      // The record is Slack's message object as conversations.history returns it.
      expect(records.get(m.ts)).toEqual({ $type: MESSAGE_COLLECTION, ...m });
    }
    // Thread replies, as conversations.replies returns them.
    const replies = slack.repliesOf(ch.id);
    const replyRecords = h.pear.records(uri, REPLY_COLLECTION);
    expect([...replyRecords.keys()].sort(), `replies of ${ch.id}`).toEqual(
      replies.map((m) => m.ts).sort(),
    );
    for (const m of replies)
      expect(replyRecords.get(m.ts)).toEqual({ $type: REPLY_COLLECTION, ...m });
    // The channel itself, as conversations.info returns it.
    expect(
      Object.fromEntries(h.pear.records(uri, CONVERSATION_COLLECTION)),
      `conversation of ${ch.id}`,
    ).toEqual({
      self: { $type: CONVERSATION_COLLECTION, ...slack.conversationOf(ch.id) },
    });
    const userIds = ch.is_private ? [...ch.members] : Object.keys(ids);
    const readers = [
      ...new Set(
        userIds.flatMap((u) => (Object.hasOwn(ids, u) ? [ids[u]!] : [])),
      ),
    ].sort();
    expect(h.pear.readers(uri), `readers of ${ch.id}`).toEqual(readers);
  }
}

/** An event_callback payload around one event. */
function cb(event: Record<string, unknown>, bot = "UBOT") {
  return {
    type: "event_callback",
    team_id: "T1",
    event,
    authorizations: [{ user_id: bot, is_bot: true }],
  };
}

describe("eventToWork", () => {
  const content = (body: SlackBody): Work => ({ lane: "content", body });
  const reply = (ts: string, thread = "1.000001"): Work =>
    content({ t: "reply", channel: "C1", thread, ts });
  const conversation = (channel: string): Work =>
    content({ t: "conversation", channel });
  const access = (channel: string): Work => ({
    lane: "access",
    body: { t: "channel.access", channel },
  });
  const channel = (channel: string): Work => content({ t: "channel", channel });

  it.each<[string, unknown, Work[]]>([
    [
      "new message",
      cb({
        type: "message",
        channel: "C1",
        channel_type: "channel",
        ts: "1.000001",
        user: "U1",
      }),
      [content({ t: "message", channel: "C1", ts: "1.000001" })],
    ],
    [
      "bot message",
      cb({
        type: "message",
        subtype: "bot_message",
        channel: "C1",
        ts: "1.000002",
        bot_id: "B1",
      }),
      [content({ t: "message", channel: "C1", ts: "1.000002" })],
    ],
    [
      "edit",
      cb({
        type: "message",
        subtype: "message_changed",
        channel: "C1",
        ts: "9.000000",
        message: { ts: "1.000001", text: "x" },
        previous_message: { ts: "1.000001" },
      }),
      [content({ t: "message", channel: "C1", ts: "1.000001" })],
    ],
    [
      "delete",
      cb({
        type: "message",
        subtype: "message_deleted",
        channel: "C1",
        ts: "9.000000",
        deleted_ts: "1.000001",
        previous_message: { ts: "1.000001" },
      }),
      [content({ t: "message", channel: "C1", ts: "1.000001" })],
    ],
    [
      "thread broadcast",
      cb({
        type: "message",
        subtype: "thread_broadcast",
        channel: "C1",
        ts: "2.000000",
        thread_ts: "1.000001",
      }),
      [
        content({ t: "message", channel: "C1", ts: "2.000000" }),
        reply("2.000000"),
        content({ t: "message", channel: "C1", ts: "1.000001" }),
      ],
    ],
    [
      "thread parent's reply metadata",
      cb({
        type: "message",
        subtype: "message_changed",
        channel: "C1",
        message: { ts: "1.000001", thread_ts: "1.000001" },
      }),
      [content({ t: "message", channel: "C1", ts: "1.000001" })],
    ],
    [
      "topic set",
      cb({
        type: "message",
        subtype: "channel_topic",
        channel: "C1",
        ts: "3.000000",
        topic: "launch",
      }),
      [
        content({ t: "message", channel: "C1", ts: "3.000000" }),
        conversation("C1"),
      ],
    ],
    // A thread reply is re-read, and so is its parent's reply metadata.
    [
      "thread reply",
      cb({
        type: "message",
        channel: "C1",
        ts: "2.000000",
        thread_ts: "1.000001",
      }),
      [
        reply("2.000000"),
        content({ t: "message", channel: "C1", ts: "1.000001" }),
      ],
    ],
    [
      "thread reply edited",
      cb({
        type: "message",
        subtype: "message_changed",
        channel: "C1",
        message: { ts: "2.000000", thread_ts: "1.000001" },
      }),
      [
        reply("2.000000"),
        content({ t: "message", channel: "C1", ts: "1.000001" }),
      ],
    ],
    [
      "thread reply deleted",
      cb({
        type: "message",
        subtype: "message_deleted",
        channel: "C1",
        deleted_ts: "2.000000",
        previous_message: { ts: "2.000000", thread_ts: "1.000001" },
      }),
      [
        reply("2.000000"),
        content({ t: "message", channel: "C1", ts: "1.000001" }),
      ],
    ],
    [
      "DM",
      cb({
        type: "message",
        channel: "D1",
        channel_type: "im",
        ts: "1.000001",
      }),
      [],
    ],
    [
      "group DM",
      cb({
        type: "message",
        channel: "G1",
        channel_type: "mpim",
        ts: "1.000001",
      }),
      [],
    ],
    [
      "member joined",
      cb({ type: "member_joined_channel", channel: "C1", user: "U1" }),
      [conversation("C1"), access("C1")],
    ],
    [
      "member left",
      cb({ type: "member_left_channel", channel: "C1", user: "U1" }),
      [conversation("C1"), access("C1")],
    ],
    [
      "bot joined",
      cb({ type: "member_joined_channel", channel: "C1", user: "UBOT" }),
      [channel("C1"), access("C1")],
    ],
    [
      "bot left",
      cb({ type: "member_left_channel", channel: "C1", user: "UBOT" }),
      [channel("C1"), access("C1")],
    ],
    [
      "channel_left",
      cb({ type: "channel_left", channel: "C1" }),
      [channel("C1"), access("C1")],
    ],
    [
      "group_left",
      cb({ type: "group_left", channel: "C1" }),
      [channel("C1"), access("C1")],
    ],
    [
      "channel_created",
      cb({ type: "channel_created", channel: { id: "C1", name: "x" } }),
      [channel("C1"), access("C1")],
    ],
    [
      "channel_deleted",
      cb({ type: "channel_deleted", channel: "C1" }),
      [channel("C1")],
    ],
    [
      "group_deleted",
      cb({ type: "group_deleted", channel: "C1" }),
      [channel("C1")],
    ],
    [
      "channel_archive",
      cb({ type: "channel_archive", channel: "C1" }),
      [conversation("C1")],
    ],
    [
      "group_archive",
      cb({ type: "group_archive", channel: "C1" }),
      [conversation("C1")],
    ],
    [
      "channel_unarchive",
      cb({ type: "channel_unarchive", channel: "C1" }),
      [channel("C1"), access("C1")],
    ],
    [
      "group_unarchive",
      cb({ type: "group_unarchive", channel: "C1" }),
      [channel("C1"), access("C1")],
    ],
    [
      "channel_rename",
      cb({ type: "channel_rename", channel: { id: "C1", name: "y" } }),
      [conversation("C1")],
    ],
    [
      "group_rename",
      cb({ type: "group_rename", channel: { id: "C1", name: "y" } }),
      [conversation("C1")],
    ],
    ["user_change", cb({ type: "user_change", user: { id: "U1" } }), []],
    [
      "url_verification",
      { type: "url_verification", challenge: "abc", token: "t" },
      [],
    ],
    [
      "app_rate_limited",
      { type: "app_rate_limited", minute_rate_limited: 1 },
      [],
    ],
    ["message without ts", cb({ type: "message", channel: "C1" }), []],
    ["no event", { type: "event_callback" }, []],
    [
      "team_join",
      cb({ type: "team_join", user: { id: "U9" } }),
      [{ lane: "access", body: { t: "identities.match" } }],
    ],
    ["not an object", "nope", []],
    ["null", null, []],
  ])("%s", (_name, payload, want) => {
    expect(eventToWork(payload)).toEqual(want);
  });

  it("crawlStart is a content crawl, an access crawl, email matching and the identity space's readers", () => {
    expect(crawlStart()).toEqual([
      { lane: "content", body: { t: "crawl.channels" } },
      { lane: "access", body: { t: "crawl.access" } },
      { lane: "access", body: { t: "identities.match" } },
      { lane: "access", body: { t: "identities.access" } },
    ]);
  });
});

describe("webhookAccountOf", () => {
  it("is the workspace an event is about, by which Habitat's shared app routes it", () => {
    expect(webhookAccountOf({ type: "event_callback", team_id: "T1" })).toBe(
      "T1",
    );
    expect(webhookAccountOf({ type: "event_callback" })).toBeUndefined();
    expect(webhookAccountOf({ team_id: 7 })).toBeUndefined();
    expect(webhookAccountOf(null)).toBeUndefined();
  });
});

describe("urlVerificationChallenge", () => {
  it("returns the challenge of a url_verification payload only", () => {
    expect(
      urlVerificationChallenge({
        type: "url_verification",
        token: "t",
        challenge: "3eZbrw1aBm2rZgRNFdxV2595E9CY3gmdALWMmHkvFXO7tYXAYM8P",
      }),
    ).toBe("3eZbrw1aBm2rZgRNFdxV2595E9CY3gmdALWMmHkvFXO7tYXAYM8P");
    expect(
      urlVerificationChallenge({ type: "url_verification" }),
    ).toBeUndefined();
    expect(
      urlVerificationChallenge({ type: "url_verification", challenge: 5 }),
    ).toBeUndefined();
    expect(
      urlVerificationChallenge({ type: "event_callback", challenge: "x" }),
    ).toBeUndefined();
    expect(urlVerificationChallenge(null)).toBeUndefined();
    expect(urlVerificationChallenge("x")).toBeUndefined();
  });
});

describe("suggestIdentities", () => {
  it("matches profile emails to member emails, case-insensitively", () => {
    const slack = new FakeSlack();
    slack.addUser({ id: "U1", name: "alice", email: "Alice@Example.com" });
    slack.addUser({ id: "U2", name: "bob", email: "bob@example.com" });
    slack.addUser({ id: "U3", name: "carol" }); // no email (no users:read.email scope, or none set)
    slack.addUser({
      id: "U4",
      name: "dave",
      email: "dave@example.com",
      deleted: true,
    });
    slack.addUser({
      id: "U5",
      name: "bot",
      email: "bot@example.com",
      is_bot: true,
    });
    slack.addUser({ id: "U6", name: "erin", email: "erin@example.com" });
    slack.addUser({ id: "U7", name: "erin2", email: "ERIN@example.com" }); // two Slack users, one email
    slack.addUser({
      id: "U8",
      name: "guest",
      email: "guest@example.com",
      is_restricted: true,
    });
    const users = [...slack.users.values()];
    expect(
      suggestIdentities(users, [
        { did: ALICE, email: "alice@example.com" },
        { did: BOB, email: " BOB@example.com " },
        { did: CAROL, email: "carol@example.com" },
        { did: DAVE, email: "dave@example.com" },
        { did: "did:plc:bot", email: "bot@example.com" },
        { did: ERIN, email: "erin@example.com" },
        { did: "did:plc:guest", email: "guest@example.com" },
        { did: "did:plc:noemail" },
      ]),
    ).toEqual({ U1: ALICE, U2: BOB, U8: "did:plc:guest" });
  });

  it("an email two members share maps no one", () => {
    const users = [
      { id: "U1", name: "a", profile: { email: "a@example.com" } },
    ];
    expect(
      suggestIdentities(users, [
        { did: ALICE, email: "a@example.com" },
        { did: BOB, email: "A@example.com" },
      ]),
    ).toEqual({});
    expect(
      suggestIdentities(users, [
        { did: ALICE, email: "a@example.com" },
        { did: ALICE, email: "a@example.com" },
      ]),
    ).toEqual({ U1: ALICE });
  });
});

describe("full crawl", () => {
  it("mirrors the workspace exactly, in order", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    expectMirror(h, ws.slack);
    // Spot checks against the seed, independent of expectMirror's derivation.
    expect(h.pear.readers(space(ws.ch.secret!))).toEqual([ALICE]); // carol is unmapped
    expect(h.pear.readers(space(ws.ch.ops!))).toEqual([BOB, DAVE]);
    expect(h.pear.readers(space(ws.ch.general!))).toEqual([ALICE, BOB, DAVE]);
    expect(h.pear.readers(space(ws.ch.random!))).toEqual([ALICE, BOB, DAVE]);
    expect(h.pear.readers(space(ws.ch.empty!))).toEqual([]);
    // Not in: not mirrored.
    expect(h.pear.spaces.has(space(ws.ch.outside!))).toBe(false);
    expect(h.pear.spaces.has(space(ws.ch.hidden!))).toBe(false);
    // Five posts and the broadcast reply; the thread-only reply is a reply record only.
    const general = h.pear.records(space(ws.ch.general!), MESSAGE_COLLECTION);
    expect(general.size).toBe(6);
    expect(general.has(ws.msg.r1!)).toBe(false);
    expect(general.get(ws.msg.b1!)).toMatchObject({
      subtype: "thread_broadcast",
      thread_ts: ws.msg.g1,
    });
    expect(general.get(ws.msg.g1!)).toMatchObject({
      $type: MESSAGE_COLLECTION,
      type: "message",
      user: "U1",
      text: "g1",
      ts: ws.msg.g1,
      thread_ts: ws.msg.g1,
      reply_count: 2,
    });
  });

  it("pages through channels, messages and members with Slack cursors", async () => {
    const ws = seedWorkspace();
    // Eleven members in ops, and enough messages in general for several pages.
    for (let i = 0; i < 9; i++) ws.slack.join(ws.ch.ops!, `UX${i}`);
    ws.slack.takeEvents();
    const h = await harness(ws, { pageSize: 2 });
    enqueueAll(h, crawlStart());
    await h.drain();
    expectMirror(h, ws.slack);
    const calls = (method: string) =>
      ws.slack.calls.filter((c) => c.method === method);
    // 7 channels, 2 a page: 4 pages, for the content crawl and the access crawl.
    expect(calls("conversations.list")).toHaveLength(8);
    expect(
      calls("conversations.list").every(
        (c) => c.params.exclude_archived === "false",
      ),
    ).toBe(true);
    expect(calls("conversations.list")[0]!.params.types).toBe(
      "public_channel,private_channel",
    );
    // general: 6 top-level messages, 3 pages.
    expect(
      calls("conversations.history").filter(
        (c) => c.params.channel === ws.ch.general,
      ),
    ).toHaveLength(3);
    // ops: 12 members (2 + bot + 9), 6 pages.
    // (A new channel's access is synced by both crawls on the first run.)
    const opsPages = calls("conversations.members").filter(
      (c) => c.params.channel === ws.ch.ops,
    );
    expect(opsPages.length % 6).toBe(0);
    expect(opsPages.filter((c) => c.params.cursor === undefined).length).toBe(
      opsPages.length / 6,
    );
  });

  it("a page Slack filtered to nothing still continues to the next cursor", async () => {
    const slack = new FakeSlack();
    slack.addUser({ id: "U1", name: "alice" });
    // The first page (2 channels) has only channels the bot cannot see.
    slack.addChannel({
      name: "h1",
      private: true,
      members: ["U1"],
      bot: false,
    });
    slack.addChannel({
      name: "h2",
      private: true,
      members: ["U1"],
      bot: false,
    });
    const id = slack.addChannel({ name: "seen", members: ["U1"] });
    slack.post(id, "U1", "hi");
    slack.takeEvents();
    const h = await harness({ slack, ch: {}, msg: {} });
    enqueueAll(h, crawlStart());
    await h.drain();
    expect(h.pear.spaceKeys(SPACE_TYPE)).toEqual([id]);
    expectMirror(h, slack);
  });

  it.each(SEEDS)(
    "mirrors the workspace exactly, shuffled (seed %i)",
    async (seed) => {
      const ws = seedWorkspace();
      const h = await harness(ws, { shuffle: true, seed });
      enqueueAll(h, crawlStart());
      await h.drain();
      expectMirror(h, ws.slack);
    },
  );

  it.each(SEEDS)(
    "a later crawl removes what changed without an event (seed %i)",
    async (seed) => {
      const ws = seedWorkspace();
      const h = await harness(ws, { shuffle: true, seed });
      enqueueAll(h, crawlStart());
      await h.drain();
      // Events are dropped: only the crawl sees these.
      ws.slack.deleteChannel(ws.ch.random!);
      ws.slack.remove(ws.ch.general!, ws.msg.g2!);
      ws.slack.leave(ws.ch.ops!, "U2");
      ws.slack.post(ws.ch.ops!, "U4", "new");
      ws.slack.leave(ws.ch.secret!, ws.slack.botUserId);
      ws.slack.takeEvents();
      expect(h.pear.spaceKeys(SPACE_TYPE)).toContain(ws.ch.random);
      enqueueAll(h, crawlStart());
      await h.drain();
      expectMirror(h, ws.slack);
      expect(h.pear.readers(space(ws.ch.ops!))).toEqual([DAVE]);
      expect(h.pear.spaces.has(space(ws.ch.secret!))).toBe(false);
    },
  );

  it("a crawl that finds a channel gone forgets its messages", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    expect(h.state.isKnown(`messages:${ws.ch.secret}`, ws.msg.s1!)).toBe(true);
    ws.slack.deleteChannel(ws.ch.secret!);
    enqueueAll(h, crawlStart());
    await h.drain();
    expect(h.state.isKnown(`messages:${ws.ch.secret}`, ws.msg.s1!)).toBe(false);
    expectMirror(h, ws.slack);
  });

  it("keeps a non-integer number as a string: pear's data model has no floats", async () => {
    const ws = seedWorkspace();
    const ts = ws.slack.post(ws.ch.general!, "U1", "link", {
      extra: {
        attachments: [
          { id: 1, ts: 1700000000.5, title: "x", nothing: undefined },
        ],
      },
    });
    ws.slack.takeEvents();
    const h = await harness(ws);
    h.enqueue("content", { t: "message", channel: ws.ch.general!, ts });
    await h.drain();
    expect(
      h.pear.records(space(ws.ch.general!), MESSAGE_COLLECTION).get(ts),
    ).toMatchObject({
      attachments: [{ id: 1, ts: "1700000000.5", title: "x" }],
    });
  });
});

describe("threads and channels", () => {
  it("a reply, its edit and its deletion reach the reply collection", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    const s = ws.slack;
    const general = ws.ch.general!;
    const r = s.post(general, "U2", "a reply", { thread_ts: ws.msg.g2! });
    deliver(h, s);
    await h.drain();
    expect(
      h.pear.records(space(general), REPLY_COLLECTION).get(r),
    ).toMatchObject({ text: "a reply", thread_ts: ws.msg.g2 });
    expectMirror(h, s);
    s.edit(general, r, "edited reply");
    deliver(h, s);
    await h.drain();
    expectMirror(h, s);
    s.remove(general, r);
    deliver(h, s);
    await h.drain();
    expect(h.pear.records(space(general), REPLY_COLLECTION).has(r)).toBe(false);
    expectMirror(h, s);
  });

  it("deleting a thread's parent removes its replies", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    expect(h.pear.records(space(ws.ch.general!), REPLY_COLLECTION).size).toBe(
      2,
    );
    ws.slack.remove(ws.ch.general!, ws.msg.g1!);
    deliver(h, ws.slack);
    await h.drain();
    expect(h.pear.records(space(ws.ch.general!), REPLY_COLLECTION).size).toBe(
      0,
    );
    expectMirror(h, ws.slack);
  });

  it("a resync finds replies and threads that changed without an event", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    const s = ws.slack;
    s.remove(ws.ch.general!, ws.msg.r1!);
    s.post(ws.ch.secret!, "U3", "new reply", { thread_ts: ws.msg.s1! });
    s.rename(ws.ch.ops!, "ops-renamed");
    s.takeEvents();
    enqueueAll(h, crawlStart());
    await h.drain();
    expectMirror(h, s);
  });

  it("renaming, archiving and membership changes update the channel record", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    const s = ws.slack;
    s.rename(ws.ch.general!, "town-square");
    s.archive(ws.ch.ops!);
    s.join(ws.ch.secret!, "U2");
    deliver(h, s);
    await h.drain();
    expect(
      h.pear
        .records(space(ws.ch.general!), CONVERSATION_COLLECTION)
        .get("self"),
    ).toMatchObject({ name: "town-square" });
    expectMirror(h, s);
  });
});

describe("identities", () => {
  it("a new mapping gives readers from the staged list, without asking Slack", async () => {
    const ws = seedWorkspace();
    const requests: string[] = [];
    const h = await harness(ws, {
      source: sourceOf(ws.slack, (path) => void requests.push(path)),
    });
    enqueueAll(h, crawlStart());
    await h.drain();
    expect(h.pear.readers(space(ws.ch.secret!))).toEqual([ALICE]);
    requests.length = 0;

    enqueueAll(h, identitiesSet({ ...identities(), U3: CAROL }));
    await h.drain();
    expect(requests).toEqual([]);
    expect(h.pear.readers(space(ws.ch.secret!))).toEqual([ALICE, CAROL]);
    // Carol reads every public channel too.
    expect(h.pear.readers(space(ws.ch.general!))).toEqual([
      ALICE,
      BOB,
      CAROL,
      DAVE,
    ]);
    // Ops never had carol: untouched.
    expect(h.pear.readers(space(ws.ch.ops!))).toEqual([BOB, DAVE]);
    expectMirror(h, ws.slack);
  });

  it("removing a mapping takes the member out of every staged space", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    enqueueAll(h, identitiesSet({ U1: ALICE, U4: DAVE }));
    await h.drain();
    expect(h.pear.readers(space(ws.ch.general!))).toEqual([ALICE, DAVE]);
    expect(h.pear.readers(space(ws.ch.ops!))).toEqual([DAVE]);
    expectMirror(h, ws.slack);
  });

  it("the identity space holds the mapping and every member reads it", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    enqueueAll(h, identitiesSet({ ...identities(), U3: CAROL }));
    await h.drain();
    const uri = identitiesSpace(GROUP);
    expect(
      Object.fromEntries(h.pear.records(uri, IDENTITY_COLLECTION)),
    ).toEqual({
      U1: { $type: IDENTITY_COLLECTION, sourceId: "U1", did: ALICE },
      U2: { $type: IDENTITY_COLLECTION, sourceId: "U2", did: BOB },
      U3: { $type: IDENTITY_COLLECTION, sourceId: "U3", did: CAROL },
      U4: { $type: IDENTITY_COLLECTION, sourceId: "U4", did: DAVE },
    });
    expect(h.pear.readers(uri)).toEqual([...MEMBERS].sort());

    enqueueAll(h, identitiesSet({ U1: ALICE }));
    await h.drain();
    expect([...h.pear.records(uri, IDENTITY_COLLECTION).keys()]).toEqual([
      "U1",
    ]);
    expect(h.violations).toEqual([]);
    expect(h.deadLetters).toEqual([]);
  });

  /** The org's metadata space, as pear keeps it: one verified email per member DID. */
  async function seedEmails(
    h: Harness<SlackBody>,
    emails: Record<Did, string>,
  ) {
    const meta = await h.pear.createClosedSpace(METADATA_SPACE_TYPE, "self");
    await h.pear.putRecords(
      meta,
      Object.entries(emails).map(([did, email]) => ({
        collection: MEMBER_EMAIL_COLLECTION,
        rkey: did,
        value: {
          $type: MEMBER_EMAIL_COLLECTION,
          email,
          createdAt: "2026-12-17T00:00:00Z",
        },
      })),
    );
  }

  it("a sync links Slack users to members by their verified email", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    await seedEmails(h, { [CAROL]: "Carol@Example.com" });
    enqueueAll(h, crawlStart());
    await h.drain();
    expect(h.state.identities()).toEqual({ ...identities(), U3: CAROL });
    expect(h.pear.readers(space(ws.ch.secret!))).toEqual([ALICE, CAROL]);
    expect(
      [
        ...h.pear.records(identitiesSpace(GROUP), IDENTITY_COLLECTION).keys(),
      ].sort(),
    ).toEqual(["U1", "U2", "U3", "U4"]);
    expectMirror(h, ws.slack);
  });

  it("a link the admin made wins over an email match", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    // Erin verified alice's Slack email, but the admin linked U1 to alice.
    await seedEmails(h, { [ERIN]: "alice@example.com" });
    enqueueAll(h, identitiesMatch());
    await h.drain();
    expect(h.state.identities()).toEqual(identities());
    expect(h.violations).toEqual([]);
    expect(h.deadLetters).toEqual([]);
  });

  it("without a metadata space nothing is matched", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    expect(h.state.identities()).toEqual(identities());
    expectMirror(h, ws.slack);
  });

  it("suggestIdentities over users.list feeds identitiesSet", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    const { SlackClient } = await import("../src/source.ts");
    const users = await new SlackClient(sourceOf(ws.slack), 2).allUsers();
    expect(users.map((u) => u.id)).toEqual(["UBOT", "U1", "U2", "U3", "U4"]);
    const map = suggestIdentities(users, [
      { did: ALICE, email: "alice@example.com" },
      { did: CAROL, email: "carol@example.com" },
    ]);
    expect(map).toEqual({ U1: ALICE, U3: CAROL });
    enqueueAll(h, identitiesSet(map));
    await h.drain();
    expect(h.pear.readers(space(ws.ch.secret!))).toEqual([ALICE, CAROL]);
    expectMirror(h, ws.slack);
  });
});

describe("events", () => {
  it.each(SEEDS)(
    "a burst of changes, delivered shuffled, ends mirrored (seed %i)",
    async (seed) => {
      const ws = seedWorkspace();
      const h = await harness(ws, { shuffle: true, seed });
      enqueueAll(h, crawlStart());
      await h.drain();
      enqueueAll(h, identitiesSet({ ...identities(), U5: ERIN }));
      const s = ws.slack;

      s.addUser({ id: "U5", name: "erin", email: "erin@example.com" });
      const launch = s.addChannel({
        name: "launch",
        private: true,
        members: ["U5", "U1"],
      });
      s.post(launch, "U5", "hi");
      s.edit(ws.ch.general!, ws.msg.g1!, "g1 edited");
      s.remove(ws.ch.secret!, ws.msg.s2!);
      s.deleteChannel(ws.ch.random!);
      s.leave(ws.ch.secret!, "U1");
      s.join(ws.ch.ops!, "U1");
      s.post(ws.ch.general!, "U2", "reply", { thread_ts: ws.msg.g2 });
      // A message posted and deleted before the connector sees either event.
      const flash = s.post(ws.ch.ops!, "U2", "oops");
      s.remove(ws.ch.ops!, flash);

      deliver(h, s);
      await h.drain();
      expectMirror(h, s);
      expect(h.pear.readers(space(launch))).toEqual([ALICE, ERIN]);
      expect(h.pear.readers(space(ws.ch.secret!))).toEqual([]);
      expect(h.pear.readers(space(ws.ch.ops!))).toEqual([ALICE, BOB, DAVE]);
      expect(
        h.pear
          .records(space(ws.ch.general!), MESSAGE_COLLECTION)
          .get(ws.msg.g1!),
      ).toMatchObject({
        text: "g1 edited",
        edited: { user: "U1", ts: expect.any(String) },
      });
    },
  );

  it("edit and delete events update and remove the record", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    const uri = space(ws.ch.secret!);

    ws.slack.edit(ws.ch.secret!, ws.msg.s1!, "changed");
    expect(deliver(h, ws.slack)).toEqual([
      {
        lane: "content",
        body: { t: "message", channel: ws.ch.secret, ts: ws.msg.s1 },
      },
    ]);
    ws.slack.calls.length = 0;
    await h.drain();
    // One history read, of exactly that ts.
    expect(ws.slack.calls).toEqual([
      {
        method: "conversations.history",
        params: {
          channel: ws.ch.secret,
          latest: ws.msg.s1,
          oldest: ws.msg.s1,
          inclusive: "true",
          limit: "1",
        },
      },
    ]);
    expect(
      h.pear.records(uri, MESSAGE_COLLECTION).get(ws.msg.s1!),
    ).toMatchObject({
      text: "changed",
      user: "U1",
      edited: { ts: expect.any(String) },
    });

    ws.slack.remove(ws.ch.secret!, ws.msg.s1!);
    deliver(h, ws.slack);
    await h.drain();
    expect(h.pear.records(uri, MESSAGE_COLLECTION).has(ws.msg.s1!)).toBe(false);
    expect(h.state.isKnown(`messages:${ws.ch.secret}`, ws.msg.s1!)).toBe(false);
    expectMirror(h, ws.slack);
  });

  it("a thread reply posted or deleted re-reads the reply and its parent's reply metadata", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    const records = () =>
      h.pear.records(space(ws.ch.general!), MESSAGE_COLLECTION);
    const reply = ws.slack.post(ws.ch.general!, "U4", "first reply", {
      thread_ts: ws.msg.g3,
    });
    expect(deliver(h, ws.slack)).toEqual([
      {
        lane: "content",
        body: {
          t: "reply",
          channel: ws.ch.general,
          thread: ws.msg.g3,
          ts: reply,
        },
      },
      {
        lane: "content",
        body: { t: "message", channel: ws.ch.general, ts: ws.msg.g3 },
      },
    ]);
    await h.drain();
    expect(records().get(ws.msg.g3!)).toMatchObject({
      reply_count: 1,
      latest_reply: reply,
      reply_users: ["U4"],
    });
    // A reply is a reply record, not a message record.
    expect(records().has(reply)).toBe(false);
    expect(
      h.pear.records(space(ws.ch.general!), REPLY_COLLECTION).has(reply),
    ).toBe(true);
    ws.slack.remove(ws.ch.general!, reply);
    deliver(h, ws.slack);
    await h.drain();
    expect(records().get(ws.msg.g3!)).toMatchObject({ reply_count: 0 });
    expectMirror(h, ws.slack);
  });

  it("member join and leave re-read a private channel's members", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    const uri = space(ws.ch.secret!);
    ws.slack.join(ws.ch.secret!, "U2");
    expect(deliver(h, ws.slack)).toEqual([
      { lane: "content", body: { t: "conversation", channel: ws.ch.secret } },
      { lane: "access", body: { t: "channel.access", channel: ws.ch.secret } },
    ]);
    await h.drain();
    expect(h.pear.readers(uri)).toEqual([ALICE, BOB]);
    ws.slack.leave(ws.ch.secret!, "U1");
    deliver(h, ws.slack);
    await h.drain();
    expect(h.pear.readers(uri)).toEqual([BOB]);
    expectMirror(h, ws.slack);
  });

  it("joining a public channel changes nothing: every mapped user reads it", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    ws.slack.join(ws.ch.general!, "U4");
    ws.slack.leave(ws.ch.general!, "U1");
    deliver(h, ws.slack);
    await h.drain();
    expect(h.pear.readers(space(ws.ch.general!))).toEqual([ALICE, BOB, DAVE]);
    expectMirror(h, ws.slack);
  });

  it("channel deletion removes the space", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    ws.slack.deleteChannel(ws.ch.general!);
    deliver(h, ws.slack);
    await h.drain();
    expect(h.pear.spaces.has(space(ws.ch.general!))).toBe(false);
    expect(h.state.isKnown(`messages:${ws.ch.general}`, ws.msg.g1!)).toBe(
      false,
    );
    expectMirror(h, ws.slack);
  });

  it("the bot removed from a channel removes the space; added back, it is mirrored again", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    for (const name of ["general", "ops"]) {
      ws.slack.leave(ws.ch[name]!, ws.slack.botUserId);
      const work = deliver(h, ws.slack);
      expect(work[0]).toEqual({
        lane: "content",
        body: { t: "channel", channel: ws.ch[name] },
      });
    }
    await h.drain();
    expect(h.pear.spaces.has(space(ws.ch.general!))).toBe(false);
    expect(h.pear.spaces.has(space(ws.ch.ops!))).toBe(false);
    expectMirror(h, ws.slack);

    // A public channel the bot was never in, joined: mirrored from its history.
    ws.slack.join(ws.ch.outside!, ws.slack.botUserId);
    deliver(h, ws.slack);
    await h.drain();
    expect(
      h.pear.records(space(ws.ch.outside!), MESSAGE_COLLECTION).has(ws.msg.x1!),
    ).toBe(true);
    expectMirror(h, ws.slack);
  });

  it("an archived channel keeps its space, records and readers; Slack is not asked for members", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    ws.slack.archive(ws.ch.ops!);
    // Only the channel record changes.
    expect(deliver(h, ws.slack)).toEqual([
      { lane: "content", body: { t: "conversation", channel: ws.ch.ops } },
    ]);
    ws.slack.calls.length = 0;
    enqueueAll(h, crawlStart());
    await h.drain();
    // secret and empty are live; ops is archived.
    const read = new Set(
      ws.slack.calls
        .filter((c) => c.method === "conversations.members")
        .map((c) => c.params.channel),
    );
    expect(read).toEqual(new Set([ws.ch.secret, ws.ch.empty]));
    expect(h.pear.readers(space(ws.ch.ops!))).toEqual([BOB, DAVE]);
    expect(
      h.pear.records(space(ws.ch.ops!), MESSAGE_COLLECTION).has(ws.msg.o1!),
    ).toBe(true);
    // A mapping change still applies to it, from the staged list.
    enqueueAll(h, identitiesSet({ U2: BOB }));
    await h.drain();
    expect(h.pear.readers(space(ws.ch.ops!))).toEqual([BOB]);
    enqueueAll(h, identitiesSet(identities()));
    await h.drain();

    // Unarchived: members are read again.
    ws.slack.unarchive(ws.ch.ops!);
    ws.slack.join(ws.ch.ops!, "U1");
    deliver(h, ws.slack);
    await h.drain();
    expect(h.pear.readers(space(ws.ch.ops!))).toEqual([ALICE, BOB, DAVE]);
    expectMirror(h, ws.slack);
  });

  it("rename rewrites only the channel record", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    ws.slack.rename(ws.ch.general!, "town-square");
    expect(deliver(h, ws.slack)).toEqual([
      { lane: "content", body: { t: "conversation", channel: ws.ch.general } },
    ]);
    await h.drain();
    expectMirror(h, ws.slack);
  });
});

describe("Slack failures", () => {
  it("a 429 retries the message after Retry-After and writes nothing meanwhile", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    ws.slack.fault({ status: 429, count: 2, retryAfter: 7 });
    h.enqueue("content", {
      t: "message",
      channel: ws.ch.general!,
      ts: ws.msg.g1!,
    });
    await h.drain(2);
    expect(h.failures.map((f) => f.error)).toEqual([
      expect.any(RateLimited),
      expect.any(RateLimited),
    ]);
    expect((h.failures[0]!.error as RateLimited).retryAfterSeconds).toBe(7);
    // The queue runner retries after exactly that.
    expect(retryDelaySeconds(h.failures[0]!.error, 1)).toBe(7);
    expect(h.pear.calls).toEqual([]);
    await h.drain();
    expect(
      h.pear.records(space(ws.ch.general!), MESSAGE_COLLECTION).has(ws.msg.g1!),
    ).toBe(true);
  });

  it("`ratelimited` in a 200 body is a rate limit too", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    ws.slack.fault({ error: "ratelimited", count: 1 });
    h.enqueue("content", {
      t: "message",
      channel: ws.ch.general!,
      ts: ws.msg.g1!,
    });
    await h.drain();
    expect(h.failures.map((f) => f.error)).toEqual([expect.any(RateLimited)]);
    expect((h.failures[0]!.error as RateLimited).retryAfterSeconds).toBe(60);
    expect(
      h.pear.records(space(ws.ch.general!), MESSAGE_COLLECTION).has(ws.msg.g1!),
    ).toBe(true);
  });

  it("a 500 during access sync leaves readers unchanged, and the retry applies", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    const uri = space(ws.ch.ops!);
    ws.slack.leave(ws.ch.ops!, "U2");
    ws.slack.takeEvents();
    ws.slack.fault({ method: "conversations.members", status: 500, count: 1 });
    h.enqueue("access", { t: "channel.access", channel: ws.ch.ops! });
    expect(await h.drain(1)).toEqual({ processed: 1, remaining: 1 });
    expect(String(h.failures.at(-1)?.error)).toMatch(/HTTP 500/);
    expect(h.pear.readers(uri)).toEqual([BOB, DAVE]);
    await h.drain();
    expect(h.pear.readers(uri)).toEqual([DAVE]);
    expect(h.violations).toEqual([]);
  });

  it("an unknown ok:false error is retried with backoff", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    ws.slack.fault({ error: "internal_error", count: 1 });
    h.enqueue("content", {
      t: "message",
      channel: ws.ch.general!,
      ts: ws.msg.g1!,
    });
    await h.drain();
    expect(String(h.failures[0]!.error)).toMatch(/internal_error/);
    expect(
      h.pear.records(space(ws.ch.general!), MESSAGE_COLLECTION).has(ws.msg.g1!),
    ).toBe(true);
  });

  it.each([
    "token_revoked",
    "invalid_auth",
    "account_inactive",
    "not_authed",
    "missing_scope",
  ])(
    "%s is ConnectionUnavailable: nothing changes until an admin reconnects",
    async (error) => {
      const ws = seedWorkspace();
      const h = await harness(ws);
      enqueueAll(h, crawlStart());
      await h.drain();
      ws.slack.leave(ws.ch.ops!, "U2");
      ws.slack.remove(ws.ch.general!, ws.msg.g1!);
      ws.slack.takeEvents();
      ws.slack.authError = error;
      h.pear.calls.length = 0;
      enqueueAll(h, crawlStart());
      h.enqueue("content", {
        t: "message",
        channel: ws.ch.general!,
        ts: ws.msg.g1!,
      });
      await h.drain();
      expect(h.failures.length).toBeGreaterThan(0);
      for (const f of h.failures) {
        expect(f.error).toBeInstanceOf(ConnectionUnavailable);
        expect(f.error).toBeInstanceOf(SlackAuthError);
        expect((f.error as SlackAuthError).error).toBe(error);
      }
      // Nothing written or removed: readers and records as before (rule 2).
      // (The identity space's readers come from pear alone, not Slack.)
      expect(
        h.pear.calls.filter(
          (c) =>
            c.method !== "listRecords" && c.space !== identitiesSpace(GROUP),
        ),
      ).toEqual([]);
      expect(h.pear.readers(space(ws.ch.ops!))).toEqual([BOB, DAVE]);
      expect(
        h.pear
          .records(space(ws.ch.general!), MESSAGE_COLLECTION)
          .has(ws.msg.g1!),
      ).toBe(true);
      // The queue's retries run out: dead letters, for the settings page to show.
      expect(h.deadLetters.length).toBeGreaterThan(0);

      // Reconnected: the next crawl catches up.
      ws.slack.authError = undefined;
      enqueueAll(h, crawlStart());
      h.deadLetters.length = 0;
      await h.drain();
      expectMirror(h, ws.slack);
    },
  );

  it("a wrong token is invalid_auth", async () => {
    const slack = new FakeSlack();
    const res = await slack.handle(
      new Request("https://slack.com/api/conversations.list", {
        headers: { authorization: "Bearer nope" },
      }),
    );
    expect(res.status).toBe(200);
    expect(await res.json()).toEqual({ ok: false, error: "invalid_auth" });
    const anon = await slack.handle(
      new Request("https://slack.com/api/conversations.list"),
    );
    expect(await anon.json()).toEqual({ ok: false, error: "not_authed" });
  });
});

describe("a change of links that reaches many spaces", () => {
  it("restages 1,000 spaces in 10 sends", async () => {
    const h = await harness(seedWorkspace());
    for (let i = 0; i < 1_000; i++) h.state.stageReaders(`C${1_000 + i}`, ["U77"]);
    const [set] = identitiesSet({ U77: ALICE });
    await slackConnector.handleAccess(h.context("access"), set!.body);
    expect(h.queues.access).toHaveLength(1_000);
    expect(h.queues.access[7]!.body).toEqual({ t: "channel.apply", channel: "C1007" });
    // And one for publishing the links.
    expect(h.sends).toBe(11);
  });
});

describe("a deletion pear refuses", () => {
  it("found by a crawl is made by the retry", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    const s = ws.slack;
    // A channel; a message; a thread's parent, and with it the replies.
    s.deleteChannel(ws.ch.secret!);
    s.remove(ws.ch.general!, ws.msg.g2!);
    s.remove(ws.ch.general!, ws.msg.g1!);
    s.takeEvents();
    // Refused once each, as by a session whose role comes back.
    h.pear.refuseOnce("deleteRecords", "deleteSpace");
    enqueueAll(h, crawlStart());
    await h.drain();
    expect(h.failures.map((f) => (f.body as SlackBody).t).sort()).toEqual([
      "crawl.gone",
      "crawl.gone",
    ]);
    for (const f of h.failures) expect(f.error).toMatchObject({ status: 403, error: "NotAuthorized" });
    expectMirror(h, s);
  });

  it("of a thread's replies, found by a crawl, is made by the retry", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    const s = ws.slack;
    const general = ws.ch.general!;
    // One reply is gone from a thread; another thread is gone whole.
    const kept = s.post(general, "U2", "first", { thread_ts: ws.msg.g2! });
    deliver(h, s);
    await h.drain();
    s.remove(general, kept);
    s.remove(general, ws.msg.g1!);
    s.takeEvents();
    // Refused once each, as by a session whose role comes back.
    h.pear.refuseOnce("deleteRecords", "deleteSpace");
    for (const thread of [ws.msg.g1!, ws.msg.g2!])
      h.enqueue("content", { t: "crawl.replies", channel: general, thread });
    await h.drain();
    expect(h.failures).toHaveLength(1);
    expect(h.pear.records(space(general), REPLY_COLLECTION).size).toBe(0);
    h.enqueue("content", { t: "crawl.messages", channel: general });
    await h.drain();
    for (const f of h.failures) expect(f.error).toMatchObject({ status: 403, error: "NotAuthorized" });
    expectMirror(h, s);
  });

  it("a large one keeps its progress: the retry deletes only the rest", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    const general = ws.ch.general!;
    // 1,000 messages known here and gone from Slack, 300 with a thread.
    const gone = Array.from({ length: 1_000 }, (_, i) => `100.${String(i).padStart(6, "0")}`);
    h.state.rememberAll(`messages:${general}`, gone);
    h.state.rememberAll(`replies:${general}`, gone.slice(0, 300));
    let deletions = 0;
    h.pear.refused = ({ method }) => method === "deleteRecords" && ++deletions === 3;
    h.enqueue("content", { t: "crawl.messages", channel: general });
    const { sends } = h;
    await h.drain();
    expect(h.failures).toHaveLength(1);
    // Five of 200, and the refused one again.
    expect(deletions).toBe(6);
    expect(h.sends - sends).toBeLessThan(20);
    expectMirror(h, ws.slack);
    expect(h.state.keys(`messages:${general}`)).not.toContain(gone[0]);
  });

  it("a channel that came back since the crawl began is not deleted", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    const [first, second] = [ws.ch.random!, ws.ch.secret!].sort();
    ws.slack.leave(first!, ws.slack.botUserId);
    ws.slack.leave(second!, ws.slack.botUserId);
    ws.slack.takeEvents();
    // An event brings the second back while the first is being deleted.
    h.pear.refused = ({ method }) => {
      if (method === "deleteSpace") h.state.remember("channels", second!);
      return false;
    };
    h.enqueue("content", { t: "crawl.channels" });
    await h.drain();
    expect(h.pear.spaces.has(space(first!))).toBe(false);
    expect(h.pear.spaces.has(space(second!))).toBe(true);
    expect(h.state.isKnown("channels", second!)).toBe(true);
  });

  it("again and again repeats no other work", async () => {
    const ws = seedWorkspace();
    const h = await harness(ws, { maxAttempts: 11 });
    enqueueAll(h, crawlStart());
    await h.drain();
    const s = ws.slack;
    const general = ws.ch.general!;
    const [stuck, other] = [ws.ch.random!, ws.ch.secret!];
    s.deleteChannel(stuck);
    s.deleteChannel(other);
    s.remove(general, ws.msg.g2!);
    s.takeEvents();
    h.pear.refused = ({ method, space: at }) =>
      (method === "deleteSpace" && at === space(stuck)) ||
      (method === "deleteRecords" && at === space(general));
    h.sent.length = 0;
    enqueueAll(h, crawlStart());
    await h.drain();
    expect(h.failures).toHaveLength(22);
    expect(h.deadLetters.map((m) => (m.body as SlackBody).t)).toEqual(["crawl.gone", "crawl.gone"]);
    expect(h.repeats()).toEqual([]);
    expect(h.sent.map((m) => m.body)).toContainEqual({ t: "crawl.messages", channel: general });
    expect(h.pear.spaces.has(space(other))).toBe(false);
    // Still owed: the next crawl deletes them.
    expect(h.state.isKnown("channels", stuck)).toBe(true);
    h.deadLetters.length = 0;
    h.pear.refused = false;
    enqueueAll(h, crawlStart());
    await h.drain();
    expectMirror(h, s);
  });
});
