import { createServer, type Server } from "node:http";
import type { AddressInfo } from "node:net";

import { afterAll, beforeAll, describe, expect, it } from "vitest";

import { RateLimited, type Did } from "@habitat-network/connector-sdk";
import { startFakeSource, type FakeSource } from "@habitat-network/connector-fake-source";
import { Harness } from "@habitat-network/connector-testkit";

import {
  createReferenceConnector,
  crawlStart,
  eventToWork,
  identitiesChanged,
  MESSAGE_COLLECTION,
  referenceConnector,
  SPACE_TYPE,
  type ReferenceBody,
} from "../src/handlers.ts";
import type { FetchFn } from "../src/source.ts";

const SEEDS = [1, 2, 3, 42];
const GROUP: Did = "did:plc:group";
const ALICE: Did = "did:plc:alice";
const BOB: Did = "did:plc:bob";
const DAVE: Did = "did:plc:dave";
const ERIN: Did = "did:plc:erin";
const CAROL: Did = "did:plc:carol";

let fake: FakeSource;
let receiver: Server;
let receiverUrl: string;
/** Webhook events received, per workspace. */
const received = new Map<string, { type: string; channelId?: string; messageId?: string; userId?: string }[]>();

beforeAll(async () => {
  fake = await startFakeSource();
  receiver = createServer(async (req, res) => {
    const chunks: Buffer[] = [];
    for await (const c of req) chunks.push(c as Buffer);
    const ws = (req.url ?? "").split("/").pop() ?? "";
    const list = received.get(ws) ?? [];
    list.push(JSON.parse(Buffer.concat(chunks).toString("utf8")));
    received.set(ws, list);
    res.writeHead(200).end();
  });
  await new Promise<void>((r) => receiver.listen(0, "127.0.0.1", () => r()));
  receiverUrl = `http://127.0.0.1:${(receiver.address() as AddressInfo).port}`;
});

afterAll(async () => {
  await fake.close();
  receiver.closeAllConnections();
  await new Promise<void>((r) => receiver.close(() => r()));
});

async function admin<T = any>(method: string, path: string, body?: unknown): Promise<T> {
  const res = await fetch(`${fake.url}/admin${path}`, {
    method,
    headers: { "content-type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (!res.ok) throw new Error(`admin ${method} ${path}: ${res.status} ${await res.text()}`);
  return (await res.json()) as T;
}

interface Workspace {
  id: string;
  token: string;
  /** Channel name → id. */
  ch: Record<string, string>;
  /** Message label → id. */
  msg: Record<string, string>;
}

/**
 * Users: alice, bob, dave mapped; carol unmapped. Channels: general and
 * random public; secret (alice, carol), ops (bob, dave) and empty private.
 */
async function seedWorkspace(): Promise<Workspace> {
  const { workspaceId: id, token } = await admin<{ workspaceId: string; token: string }>("POST", "/workspaces");
  for (const [uid, name] of [["U1", "alice"], ["U2", "bob"], ["U3", "carol"], ["U4", "dave"]]) {
    await admin("POST", `/${id}/users`, { id: uid, email: `${name}@example.com`, name });
  }
  const ch: Record<string, string> = {};
  for (const [name, priv, members] of [
    ["general", false, ["U1", "U2"]],
    ["random", false, []],
    ["secret", true, ["U1", "U3"]],
    ["ops", true, ["U2", "U4"]],
    ["empty", true, []],
  ] as const) {
    ch[name] = (await admin<{ id: string }>("POST", `/${id}/channels`, { name, private: priv, members })).id;
  }
  const msg: Record<string, string> = {};
  const posts: [string, string, string][] = [
    ["g1", "general", "U1"], ["g2", "general", "U2"], ["g3", "general", "U3"],
    ["g4", "general", "U4"], ["g5", "general", "U1"],
    ["s1", "secret", "U1"], ["s2", "secret", "U3"], ["s3", "secret", "U1"],
    ["o1", "ops", "U2"],
  ];
  for (const [label, channel, author] of posts) {
    msg[label] = (
      await admin<{ id: string }>("POST", `/${id}/messages`, { channelId: ch[channel], authorId: author, text: label })
    ).id;
  }
  return { id, token, ch, msg };
}

function identities(): Record<string, Did> {
  return { "alice@example.com": ALICE, "bob@example.com": BOB, "dave@example.com": DAVE };
}

function harness(ws: Workspace, opts: { shuffle?: boolean; seed?: number; fetch?: FetchFn } = {}) {
  const connector = opts.fetch ? createReferenceConnector({ fetch: opts.fetch }) : referenceConnector;
  const h = new Harness<ReferenceBody>(connector, { group: GROUP, shuffle: opts.shuffle, seed: opts.seed });
  h.state.setSetting("source", { baseUrl: fake.url, token: ws.token, webhookSecret: "s3cret", pageSize: 2 });
  h.state.setSetting("identities", identities());
  return h;
}

function enqueueAll(h: Harness<ReferenceBody>, work: { lane: "access" | "content"; body: ReferenceBody }[]) {
  for (const w of work) h.enqueue(w.lane, w.body);
}

const space = (channel: string) => `at:space/${GROUP}/${SPACE_TYPE}/${channel}`;

/** Asserts pear mirrors the source exactly, and the run was clean. */
function expectMirror(h: Harness<ReferenceBody>, wsId: string) {
  expect(h.violations).toEqual([]);
  expect(h.deadLetters).toEqual([]);
  expect(h.pending()).toBe(0);
  const ws = fake.store.workspaces.get(wsId)!;
  const ids = h.state.getSetting<Record<string, Did>>("identities") ?? {};
  const didOf = (uid: string) => {
    const u = ws.users.get(uid);
    return u && Object.hasOwn(ids, u.email) ? ids[u.email] : undefined;
  };
  expect(h.pear.spaceKeys(SPACE_TYPE)).toEqual([...ws.channels.keys()].sort());
  for (const ch of ws.channels.values()) {
    const uri = space(ch.id);
    const messages = [...ws.messages.values()].filter((m) => m.channelId === ch.id);
    const records = h.pear.records(uri, MESSAGE_COLLECTION);
    expect([...records.keys()].sort(), `records of ${ch.id}`).toEqual(messages.map((m) => m.id).sort());
    for (const m of messages) {
      const authorDid = didOf(m.authorId);
      expect(records.get(m.id)).toEqual({
        $type: MESSAGE_COLLECTION,
        text: m.text,
        author: m.authorId,
        ...(authorDid ? { authorDid } : {}),
        createdAt: m.ts,
        ...(m.editedTs ? { editedAt: m.editedTs } : {}),
        sourceId: m.id,
        channelId: ch.id,
      });
    }
    const userIds = ch.private ? (ws.members.get(ch.id) ?? []) : [...ws.users.keys()];
    const readers = [...new Set(userIds.flatMap((u) => didOf(u) ?? []))].sort();
    expect(h.pear.readers(uri), `readers of ${ch.id}`).toEqual(readers);
  }
}

/** Waits for n webhook events of the workspace and returns them, in order. */
async function events(wsId: string, n: number) {
  const deadline = Date.now() + 5000;
  while ((received.get(wsId)?.length ?? 0) < n) {
    if (Date.now() > deadline) throw new Error(`timed out waiting for ${n} events of ${wsId}`);
    await new Promise((r) => setTimeout(r, 5));
  }
  const out = received.get(wsId)!.splice(0, n);
  return out;
}

describe("eventToWork", () => {
  it("classifies each event type", () => {
    expect(eventToWork({ type: "message.created", channelId: "C1", messageId: "M1" })).toEqual([
      { lane: "content", body: { t: "message", channel: "C1", message: "M1" } },
    ]);
    expect(eventToWork({ type: "message.deleted", channelId: "C1", messageId: "M1" })).toHaveLength(1);
    expect(eventToWork({ type: "channel.created", channelId: "C1" })).toEqual([
      { lane: "content", body: { t: "channel", channel: "C1" } },
      { lane: "access", body: { t: "channel.access", channel: "C1" } },
    ]);
    expect(eventToWork({ type: "channel.deleted", channelId: "C1" })).toEqual([
      { lane: "content", body: { t: "channel", channel: "C1" } },
    ]);
    for (const type of ["channel.members_changed", "channel.privacy_changed"]) {
      expect(eventToWork({ type, channelId: "C1" })).toEqual([
        { lane: "access", body: { t: "channel.access", channel: "C1" } },
      ]);
    }
    expect(eventToWork({ type: "user.created", userId: "U9" })).toEqual([
      { lane: "access", body: { t: "crawl.access" } },
    ]);
    expect(eventToWork({ type: "something.else" })).toEqual([]);
    expect(eventToWork({ type: "message.created" })).toEqual([]);
  });

  it("crawlStart is a content crawl and an access crawl", () => {
    expect(crawlStart()).toEqual([
      { lane: "content", body: { t: "crawl.channels" } },
      { lane: "access", body: { t: "crawl.access" } },
    ]);
  });
});

describe("full crawl", () => {
  it("mirrors the source exactly, in order", async () => {
    const ws = await seedWorkspace();
    const h = harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    expectMirror(h, ws.id);
    // Spot checks against the seed, independent of expectMirror's derivation.
    expect(h.pear.readers(space(ws.ch.secret!))).toEqual([ALICE]); // carol is unmapped
    expect(h.pear.readers(space(ws.ch.ops!))).toEqual([BOB, DAVE]);
    expect(h.pear.readers(space(ws.ch.general!))).toEqual([ALICE, BOB, DAVE]);
    expect(h.pear.readers(space(ws.ch.empty!))).toEqual([]);
    expect(h.pear.records(space(ws.ch.general!), MESSAGE_COLLECTION).size).toBe(5);
  });

  it.each(SEEDS)("mirrors the source exactly, shuffled (seed %i)", async (seed) => {
    const ws = await seedWorkspace();
    const h = harness(ws, { shuffle: true, seed });
    enqueueAll(h, crawlStart());
    await h.drain();
    expectMirror(h, ws.id);
  });

  it.each(SEEDS)("a later crawl removes what was deleted without an event (seed %i)", async (seed) => {
    const ws = await seedWorkspace();
    const h = harness(ws, { shuffle: true, seed });
    enqueueAll(h, crawlStart());
    await h.drain();
    // No webhook is registered, so these changes produce no events.
    await admin("DELETE", `/${ws.id}/channels/${ws.ch.random}`);
    await admin("DELETE", `/${ws.id}/messages/${ws.msg.g2}`);
    await admin("PUT", `/${ws.id}/channels/${ws.ch.ops}/members`, { members: ["U4"] });
    await admin("POST", `/${ws.id}/messages`, { channelId: ws.ch.ops, authorId: "U4", text: "new" });
    expect(h.pear.spaceKeys(SPACE_TYPE)).toContain(ws.ch.random);
    enqueueAll(h, crawlStart());
    await h.drain();
    expectMirror(h, ws.id);
    expect(h.pear.readers(space(ws.ch.ops!))).toEqual([DAVE]);
  });

  it("a crawl that finds a channel gone forgets its messages", async () => {
    const ws = await seedWorkspace();
    const h = harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    expect(h.state.isKnown(`messages:${ws.ch.secret}`, ws.msg.s1!)).toBe(true);
    await admin("DELETE", `/${ws.id}/channels/${ws.ch.secret}`);
    enqueueAll(h, crawlStart());
    await h.drain();
    expect(h.state.isKnown(`messages:${ws.ch.secret}`, ws.msg.s1!)).toBe(false);
    expectMirror(h, ws.id);
  });
});

describe("identities", () => {
  it("saving identities syncs readers without waiting for the periodic sync", async () => {
    const ws = await seedWorkspace();
    const h = harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    expect(h.pear.readers(space(ws.ch.secret!))).toEqual([ALICE]);
    h.state.setSetting("identities", { ...identities(), "carol@example.com": CAROL });
    enqueueAll(h, identitiesChanged());
    await h.drain();
    expect(h.pear.readers(space(ws.ch.secret!))).toEqual([ALICE, CAROL].sort());
    expectMirror(h, ws.id);
  });
});

describe("events", () => {
  async function withWebhook(ws: Workspace) {
    await admin("PUT", `/${ws.id}/webhook`, { url: `${receiverUrl}/hook/${ws.id}`, secret: "s3cret" });
  }

  it.each(SEEDS)("a burst of changes, delivered shuffled, ends mirrored (seed %i)", async (seed) => {
    const ws = await seedWorkspace();
    const h = harness(ws, { shuffle: true, seed });
    enqueueAll(h, crawlStart());
    await h.drain();
    await withWebhook(ws);
    h.state.setSetting("identities", { ...identities(), "erin@example.com": ERIN });

    await admin("POST", `/${ws.id}/users`, { id: "U5", email: "erin@example.com", name: "erin" });
    const created = await admin<{ id: string }>("POST", `/${ws.id}/channels`, {
      name: "launch", private: true, members: ["U5", "U1"],
    });
    await admin("POST", `/${ws.id}/messages`, { channelId: created.id, authorId: "U5", text: "hi" });
    await admin("PATCH", `/${ws.id}/messages/${ws.msg.g1}`, { text: "g1 edited" });
    await admin("DELETE", `/${ws.id}/messages/${ws.msg.s2}`);
    await admin("DELETE", `/${ws.id}/channels/${ws.ch.random}`);
    await admin("PUT", `/${ws.id}/channels/${ws.ch.secret}/members`, { members: ["U3"] });
    await admin("PATCH", `/${ws.id}/channels/${ws.ch.general}`, { private: true });
    // A message created and deleted before the connector sees either event.
    const flash = await admin<{ id: string }>("POST", `/${ws.id}/messages`, {
      channelId: ws.ch.ops, authorId: "U2", text: "oops",
    });
    await admin("DELETE", `/${ws.id}/messages/${flash.id}`);

    for (const e of await events(ws.id, 10)) enqueueAll(h, eventToWork(e));
    await h.drain();
    expectMirror(h, ws.id);
    expect(h.pear.readers(space(created.id))).toEqual([ALICE, ERIN]);
    expect(h.pear.readers(space(ws.ch.secret!))).toEqual([]);
    expect(h.pear.records(space(ws.ch.general!), MESSAGE_COLLECTION).get(ws.msg.g1!)).toMatchObject({
      text: "g1 edited",
      editedAt: expect.any(String),
    });
  });

  it("edit and delete events update and remove the record", async () => {
    const ws = await seedWorkspace();
    const h = harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    await withWebhook(ws);
    const uri = space(ws.ch.secret!);

    await admin("PATCH", `/${ws.id}/messages/${ws.msg.s1}`, { text: "changed" });
    enqueueAll(h, (await events(ws.id, 1)).flatMap(eventToWork));
    await h.drain();
    expect(h.pear.records(uri, MESSAGE_COLLECTION).get(ws.msg.s1!)).toMatchObject({
      text: "changed",
      authorDid: ALICE,
      editedAt: expect.any(String),
    });

    await admin("DELETE", `/${ws.id}/messages/${ws.msg.s1}`);
    enqueueAll(h, (await events(ws.id, 1)).flatMap(eventToWork));
    await h.drain();
    expect(h.pear.records(uri, MESSAGE_COLLECTION).has(ws.msg.s1!)).toBe(false);
    expect(h.state.isKnown(`messages:${ws.ch.secret}`, ws.msg.s1!)).toBe(false);
    expectMirror(h, ws.id);
  });

  it("channel deletion removes the space", async () => {
    const ws = await seedWorkspace();
    const h = harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    await withWebhook(ws);
    await admin("DELETE", `/${ws.id}/channels/${ws.ch.general}`);
    enqueueAll(h, (await events(ws.id, 1)).flatMap(eventToWork));
    await h.drain();
    expect(h.pear.spaces.has(space(ws.ch.general!))).toBe(false);
    // Findings 19: the channel's message keys go with it.
    expect(h.state.isKnown(`messages:${ws.ch.general}`, ws.msg.g1!)).toBe(false);
    expectMirror(h, ws.id);
  });

  // Review Focus 5.
  it("privacy change removes non-members", async () => {
    const ws = await seedWorkspace();
    const h = harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    await withWebhook(ws);
    const uri = space(ws.ch.general!);
    // Public: every mapped workspace user reads it, dave included.
    expect(h.pear.readers(uri)).toContain(DAVE);

    // Dave is not a member; while the channel is public that changes nothing.
    await admin("PUT", `/${ws.id}/channels/${ws.ch.general}/members`, { members: ["U1", "U2"] });
    enqueueAll(h, (await events(ws.id, 1)).flatMap(eventToWork));
    await h.drain();
    expect(h.pear.readers(uri)).toEqual([ALICE, BOB, DAVE]);

    await admin("PATCH", `/${ws.id}/channels/${ws.ch.general}`, { private: true });
    const work = (await events(ws.id, 1)).flatMap(eventToWork);
    expect(work).toEqual([{ lane: "access", body: { t: "channel.access", channel: ws.ch.general } }]);
    enqueueAll(h, work);
    expect(await h.drain()).toEqual({ processed: 1, remaining: 0 });
    expect(h.pear.readers(uri)).toEqual([ALICE, BOB]);
    expectMirror(h, ws.id);
  });
});

describe("source failures", () => {
  it("a 500 during access sync leaves readers unchanged", async () => {
    const ws = await seedWorkspace();
    // Fails the second page of the user directory once, mid-sync.
    let armed = false;
    const fetchFn: FetchFn = async (input, init) => {
      const url = new URL(input);
      if (armed && url.pathname === "/api/users" && url.searchParams.get("cursor") === "2") {
        armed = false;
        await admin("POST", `/${ws.id}/faults`, { status: 500, count: 1 });
      }
      return fetch(input, init);
    };
    const h = harness(ws, { fetch: fetchFn });
    enqueueAll(h, crawlStart());
    await h.drain();
    const uri = space(ws.ch.general!);
    expect(h.pear.readers(uri)).toEqual([ALICE, BOB, DAVE]);

    // Bob leaves the workspace's mapping; the access sync for general fails midway.
    h.state.setSetting("identities", { "alice@example.com": ALICE, "dave@example.com": DAVE });
    armed = true;
    h.enqueue("access", { t: "channel.access", channel: ws.ch.general! });
    expect(await h.drain(1)).toEqual({ processed: 1, remaining: 1 });
    expect(h.failures.at(-1)?.error).toBeInstanceOf(Error);
    expect(String(h.failures.at(-1)?.error)).toMatch(/HTTP 500/);
    expect(h.pear.readers(uri)).toEqual([ALICE, BOB, DAVE]);

    // The retry succeeds.
    await h.drain();
    expect(h.pear.readers(uri)).toEqual([ALICE, DAVE]);
    expect(h.violations).toEqual([]);
  });

  it("a 429 retries the message and writes nothing meanwhile", async () => {
    const ws = await seedWorkspace();
    const h = harness(ws);
    await admin("POST", `/${ws.id}/faults`, { status: 429, count: 2, retryAfter: 7 });
    h.enqueue("content", { t: "message", channel: ws.ch.general!, message: ws.msg.g1! });
    await h.drain(2);
    expect(h.failures.map((f) => f.error)).toEqual([expect.any(RateLimited), expect.any(RateLimited)]);
    expect((h.failures[0]!.error as RateLimited).retryAfterSeconds).toBe(7);
    expect(h.pear.calls).toEqual([]);
    await h.drain();
    expect(h.pear.records(space(ws.ch.general!), MESSAGE_COLLECTION).has(ws.msg.g1!)).toBe(true);
  });
});
