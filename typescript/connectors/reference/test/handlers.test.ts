import { createServer, type Server } from "node:http";
import type { AddressInfo } from "node:net";

import { afterAll, beforeAll, describe, expect, it } from "vitest";

import { RateLimited, type Did, type SourceFetch } from "@habitat-network/connector-sdk";
import { startFakeSource, type FakeSource } from "@habitat-network/connector-fake-source";
import { Harness } from "@habitat-network/connector-testkit";

import {
  crawlStart,
  eventToWork,
  identitiesSet,
  identitiesSpace,
  IDENTITY_COLLECTION,
  MESSAGE_COLLECTION,
  referenceConnector,
  SPACE_TYPE,
  type ReferenceBody,
} from "../src/handlers.ts";

const SEEDS = [1, 2, 3, 42];
const GROUP: Did = "did:plc:group";
const ALICE: Did = "did:plc:alice";
const BOB: Did = "did:plc:bob";
const DAVE: Did = "did:plc:dave";
const ERIN: Did = "did:plc:erin";
const CAROL: Did = "did:plc:carol";
/** The group's members: everyone mapped, plus one who has no source account. */
const MEMBERS: Did[] = [ALICE, BOB, CAROL, DAVE, "did:plc:frank"];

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

/** Source user id → member DID. Carol (U3) is unmapped. */
function identities(): Record<string, Did> {
  return { U1: ALICE, U2: BOB, U4: DAVE };
}

/**
 * The workspace's API as pear's credential proxy gives it to the connector:
 * a path on the source, with the workspace's token added. `before` runs
 * ahead of each request.
 */
function sourceOf(ws: Workspace, before?: (path: string) => Promise<void>): SourceFetch {
  return async (path, init = {}) => {
    await before?.(path);
    return fetch(`${fake.url}${path}`, {
      method: init.method,
      body: init.body,
      headers: { ...init.headers, authorization: `Bearer ${ws.token}` },
    });
  };
}

async function harness(
  ws: Workspace,
  opts: { shuffle?: boolean; seed?: number; maxAttempts?: number; source?: SourceFetch } = {},
) {
  const h = new Harness<ReferenceBody>(referenceConnector, {
    group: GROUP,
    shuffle: opts.shuffle,
    seed: opts.seed,
    maxAttempts: opts.maxAttempts,
    source: opts.source ?? sourceOf(ws),
    allowedReaders: (state) => [...Object.values(state.identities()), ...MEMBERS],
  });
  h.state.setSetting("source", { connection: "conn-1", pageSize: 2 });
  h.state.setIdentities(identities());
  // The group's members space, as atgrp keeps it: one membership per member DID.
  const members = await h.pear.createClosedSpace("org.atgrp.members", "self");
  await h.pear.putRecords(
    members,
    MEMBERS.map((did) => ({ collection: "org.atgrp.membership", rkey: did, value: { role: "member" } })),
  );
  h.pear.calls.length = 0;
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
  const ids = h.state.identities();
  const didOf = (uid: string) => (ws.users.has(uid) && Object.hasOwn(ids, uid) ? ids[uid] : undefined);
  expect(h.pear.spaceKeys(SPACE_TYPE)).toEqual([...ws.channels.keys()].sort());
  for (const ch of ws.channels.values()) {
    const uri = space(ch.id);
    const messages = [...ws.messages.values()].filter((m) => m.channelId === ch.id);
    const records = h.pear.records(uri, MESSAGE_COLLECTION);
    expect([...records.keys()].sort(), `records of ${ch.id}`).toEqual(messages.map((m) => m.id).sort());
    for (const m of messages) {
      // The record is the source's message as its API returns it.
      expect(records.get(m.id)).toEqual({ $type: MESSAGE_COLLECTION, ...m });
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
    // Public channels are staged for every source user; a mapping applies them.
    expect(eventToWork({ type: "user.created", userId: "U9" })).toEqual([]);
    expect(eventToWork({ type: "something.else" })).toEqual([]);
    expect(eventToWork({ type: "message.created" })).toEqual([]);
  });

  it("crawlStart is a content crawl, an access crawl and the identity space's readers", () => {
    expect(crawlStart()).toEqual([
      { lane: "content", body: { t: "crawl.channels" } },
      { lane: "access", body: { t: "crawl.access" } },
      { lane: "access", body: { t: "identities.access" } },
    ]);
  });
});

describe("full crawl", () => {
  it("mirrors the source exactly, in order", async () => {
    const ws = await seedWorkspace();
    const h = await harness(ws);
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
    const h = await harness(ws, { shuffle: true, seed });
    enqueueAll(h, crawlStart());
    await h.drain();
    expectMirror(h, ws.id);
  });

  it.each(SEEDS)("a later crawl removes what was deleted without an event (seed %i)", async (seed) => {
    const ws = await seedWorkspace();
    const h = await harness(ws, { shuffle: true, seed });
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
    const h = await harness(ws);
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
  it("a new mapping gives readers from the staged list, without asking the source", async () => {
    const ws = await seedWorkspace();
    const requests: string[] = [];
    const h = await harness(ws, { source: sourceOf(ws, async (path) => void requests.push(path)) });
    enqueueAll(h, crawlStart());
    await h.drain();
    expect(h.pear.readers(space(ws.ch.secret!))).toEqual([ALICE]);
    requests.length = 0;

    enqueueAll(h, identitiesSet({ ...identities(), U3: CAROL }));
    await h.drain();
    expect(requests).toEqual([]);
    expect(h.pear.readers(space(ws.ch.secret!))).toEqual([ALICE, CAROL]);
    // Carol reads every public channel too.
    expect(h.pear.readers(space(ws.ch.general!))).toEqual([ALICE, BOB, CAROL, DAVE]);
    // Ops never had carol: untouched.
    expect(h.pear.readers(space(ws.ch.ops!))).toEqual([BOB, DAVE]);
    expectMirror(h, ws.id);
  });

  it("removing a mapping takes the member out of every staged space", async () => {
    const ws = await seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    enqueueAll(h, identitiesSet({ U1: ALICE, U4: DAVE }));
    await h.drain();
    expect(h.pear.readers(space(ws.ch.general!))).toEqual([ALICE, DAVE]);
    expect(h.pear.readers(space(ws.ch.ops!))).toEqual([DAVE]);
    expectMirror(h, ws.id);
  });

  it("the identity space holds the mapping and every member reads it", async () => {
    const ws = await seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    enqueueAll(h, identitiesSet({ ...identities(), U3: CAROL }));
    await h.drain();
    const uri = identitiesSpace(GROUP);
    expect(Object.fromEntries(h.pear.records(uri, IDENTITY_COLLECTION))).toEqual({
      U1: { $type: IDENTITY_COLLECTION, sourceId: "U1", did: ALICE },
      U2: { $type: IDENTITY_COLLECTION, sourceId: "U2", did: BOB },
      U3: { $type: IDENTITY_COLLECTION, sourceId: "U3", did: CAROL },
      U4: { $type: IDENTITY_COLLECTION, sourceId: "U4", did: DAVE },
    });
    expect(h.pear.readers(uri)).toEqual([...MEMBERS].sort());

    // An unmapped user's record goes.
    enqueueAll(h, identitiesSet({ U1: ALICE }));
    await h.drain();
    expect([...h.pear.records(uri, IDENTITY_COLLECTION).keys()]).toEqual(["U1"]);
    expect(h.violations).toEqual([]);
    expect(h.deadLetters).toEqual([]);
  });
});

describe("events", () => {
  async function withWebhook(ws: Workspace) {
    await admin("PUT", `/${ws.id}/webhook`, { url: `${receiverUrl}/hook/${ws.id}`, secret: "s3cret" });
  }

  it.each(SEEDS)("a burst of changes, delivered shuffled, ends mirrored (seed %i)", async (seed) => {
    const ws = await seedWorkspace();
    const h = await harness(ws, { shuffle: true, seed });
    enqueueAll(h, crawlStart());
    await h.drain();
    await withWebhook(ws);
    enqueueAll(h, identitiesSet({ ...identities(), U5: ERIN }));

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
      editedTs: expect.any(String),
    });
  });

  it("edit and delete events update and remove the record", async () => {
    const ws = await seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    await withWebhook(ws);
    const uri = space(ws.ch.secret!);

    await admin("PATCH", `/${ws.id}/messages/${ws.msg.s1}`, { text: "changed" });
    enqueueAll(h, (await events(ws.id, 1)).flatMap(eventToWork));
    await h.drain();
    expect(h.pear.records(uri, MESSAGE_COLLECTION).get(ws.msg.s1!)).toMatchObject({
      text: "changed",
      authorId: "U1",
      editedTs: expect.any(String),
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
    const h = await harness(ws);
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
    const h = await harness(ws);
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
    // Fails the channel's member list once, after the channel was read.
    let armed = false;
    const h = await harness(ws, {
      source: sourceOf(ws, async (path) => {
        if (armed && path.includes("/members")) {
          armed = false;
          await admin("POST", `/${ws.id}/faults`, { status: 500, count: 1 });
        }
      }),
    });
    enqueueAll(h, crawlStart());
    await h.drain();
    const uri = space(ws.ch.ops!);
    expect(h.pear.readers(uri)).toEqual([BOB, DAVE]);

    // Bob leaves ops; the access sync for it fails midway.
    await admin("PUT", `/${ws.id}/channels/${ws.ch.ops}/members`, { members: ["U4"] });
    armed = true;
    h.enqueue("access", { t: "channel.access", channel: ws.ch.ops! });
    expect(await h.drain(1)).toEqual({ processed: 1, remaining: 1 });
    expect(h.failures.at(-1)?.error).toBeInstanceOf(Error);
    expect(String(h.failures.at(-1)?.error)).toMatch(/HTTP 500/);
    expect(h.pear.readers(uri)).toEqual([BOB, DAVE]);

    // The retry succeeds.
    await h.drain();
    expect(h.pear.readers(uri)).toEqual([DAVE]);
    expect(h.violations).toEqual([]);
  });

  it("a 429 retries the message and writes nothing meanwhile", async () => {
    const ws = await seedWorkspace();
    const h = await harness(ws);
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

describe("a change of links that reaches many spaces", () => {
  it("restages 1,000 spaces in 10 sends", async () => {
    const ws = await seedWorkspace();
    const h = await harness(ws);
    for (let i = 0; i < 1_000; i++) h.state.stageReaders(`C${1_000 + i}`, ["U77"]);
    const [set] = identitiesSet({ U77: ALICE });
    await referenceConnector.handleAccess(h.context("access"), set!.body);
    expect(h.queues.access).toHaveLength(1_000);
    expect(h.queues.access[7]!.body).toEqual({ t: "channel.apply", channel: "C1007" });
    // And one for publishing the links.
    expect(h.sends).toBe(11);
  });
});

describe("a deletion pear refuses", () => {
  it("found by a crawl is made by the retry", async () => {
    const ws = await seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    await admin("DELETE", `/${ws.id}/channels/${ws.ch.random}`);
    await admin("DELETE", `/${ws.id}/messages/${ws.msg.g2}`);
    // Refused once each, as by a session whose role comes back.
    h.pear.refuseOnce("deleteRecords", "deleteSpace");
    enqueueAll(h, crawlStart());
    await h.drain();
    expect(h.failures.map((f) => (f.body as ReferenceBody).t).sort()).toEqual([
      "crawl.gone",
      "crawl.gone",
    ]);
    for (const f of h.failures) expect(f.error).toMatchObject({ status: 403, error: "NotAuthorized" });
    expectMirror(h, ws.id);
  });

  it("a large one keeps its progress: the retry deletes only the rest", async () => {
    const ws = await seedWorkspace();
    const h = await harness(ws);
    enqueueAll(h, crawlStart());
    await h.drain();
    const gone = Array.from({ length: 1_000 }, (_, i) => `gone${1_000 + i}`);
    h.state.rememberAll(`messages:${ws.ch.general}`, gone);
    let deletions = 0;
    h.pear.refused = ({ method }) => method === "deleteRecords" && ++deletions === 3;
    h.enqueue("content", { t: "crawl.messages", channel: ws.ch.general! });
    await h.drain();
    expect(h.failures).toHaveLength(1);
    expect(deletions).toBe(6);
    expectMirror(h, ws.id);
  });

  it("again and again repeats no other work", async () => {
    const ws = await seedWorkspace();
    const h = await harness(ws, { maxAttempts: 11 });
    enqueueAll(h, crawlStart());
    await h.drain();
    const [stuck, other] = ["gone1", "gone2"];
    for (const channel of [stuck!, other!]) {
      await h.pear.forLane("content").createClosedSpace(SPACE_TYPE, channel);
      h.state.remember("channels", channel);
    }
    h.pear.refused = ({ method, space: at }) => method === "deleteSpace" && at === space(stuck!);
    h.sent.length = 0;
    enqueueAll(h, crawlStart());
    await h.drain();
    expect(h.failures).toHaveLength(11);
    expect(h.deadLetters.map((m) => (m.body as ReferenceBody).t)).toEqual(["crawl.gone"]);
    expect(h.repeats()).toEqual([]);
    expect(h.sent.map((m) => m.body)).toContainEqual({ t: "crawl.messages", channel: ws.ch.general });
    expect(h.pear.spaces.has(space(other!))).toBe(false);
    // Still owed: the next crawl deletes it.
    h.deadLetters.length = 0;
    h.pear.refused = false;
    enqueueAll(h, crawlStart());
    await h.drain();
    expectMirror(h, ws.id);
  });
});
