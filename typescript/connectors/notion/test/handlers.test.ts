import { describe, expect, it } from "vitest";

import { ConnectionUnavailable, type Did, type GroupContext } from "@habitat-network/connector-sdk";
import { Harness } from "@habitat-network/connector-testkit";

import {
  createNotionConnector,
  normalizeId,
  PAGE_COLLECTION,
  PAGES_SPACE_TYPE,
  readersKey,
  syncStart,
  type NotionBody,
} from "../src/handlers.ts";
import type { NotionConnection, NotionSources } from "../src/source.ts";
import { FakeNotion } from "../src/testing/fake-notion.ts";

const SEEDS = [1, 2, 3, 42];
const GROUP: Did = "did:plc:group";
const ALICE: Did = "did:plc:alice";
const BOB: Did = "did:plc:bob";
const EMAIL: Record<string, string> = { [ALICE]: "alice@example.com", [BOB]: "bob@example.com" };

interface Org {
  n: FakeNotion;
  /** Name → page id. */
  p: Record<string, string>;
  /** The group's usable connections, as listUsable would answer. */
  connections: NotionConnection[];
  /** When set, the next page read waits for it (once). */
  hold?: Promise<void>;
}

/**
 * Users alice and bob, each with a shared member connection; carol has an
 * org connection (no member). Pages: a (picked by both), b (alice) with
 * its child b1, c (bob), and d (only carol's).
 */
function seedOrg(): Org {
  const n = new FakeNotion();
  n.addUser({ name: "Alice", email: EMAIL[ALICE]! });
  n.addUser({ name: "Bob", email: EMAIL[BOB]! });
  n.addUser({ name: "Carol", email: "carol@example.com" });
  const p: Record<string, string> = {};
  p.a = n.addPage({ title: "Handbook", text: "Welcome\nBe kind" });
  p.b = n.addPage({ title: "Alice's plan", text: "Ship it" });
  p.b1 = n.addPage({ title: "Plan details", parentId: p.b, text: "Step 1" });
  p.c = n.addPage({ title: "Bob's notes" });
  p.d = n.addPage({ title: "Carol's diary" });
  n.share(EMAIL[ALICE]!, p.a);
  n.share(EMAIL[BOB]!, p.a);
  n.share(EMAIL[ALICE]!, p.b);
  n.share(EMAIL[BOB]!, p.c);
  n.share("carol@example.com", p.d);
  n.share("carol@example.com", p.c);
  const conn = (id: string, account: string, member?: Did): NotionConnection => ({
    id,
    provider: "notion.com",
    name: "Notion",
    status: "active",
    actions: ["proxy"],
    account,
    ...(member ? { member } : {}),
  });
  return {
    n,
    p,
    connections: [
      conn("conn-alice", EMAIL[ALICE]!, ALICE),
      conn("conn-bob", EMAIL[BOB]!, BOB),
      conn("conn-org", "carol@example.com"),
      { id: "conn-slack", provider: "slack.com", actions: ["proxy"], member: ALICE },
    ],
  };
}

/** Notion through pear's proxy: each connection with its account's token; an unlisted connection is unavailable. */
function sourcesOf(o: Org, seen?: string[]): NotionSources {
  return {
    connections: async () => structuredClone(o.connections),
    fetch: (connection) => async (path, init = {}) => {
      const c = o.connections.find((x) => x.id === connection);
      if (!c?.account) throw new ConnectionUnavailable(`connection ${connection} is not usable`);
      seen?.push(`${connection} ${path}`);
      if (o.hold && path.startsWith("/v1/pages/")) {
        const hold = o.hold;
        o.hold = undefined;
        await hold;
      }
      return o.n.handle(
        new Request(`https://api.notion.com${path}`, {
          method: init.method ?? "GET",
          headers: { ...init.headers, authorization: `Bearer ${o.n.tokenFor(c.account)}` },
          body: init.body,
        }),
      );
    },
  };
}

function harness(
  o: Org,
  opts: { shuffle?: boolean; seed?: number; seen?: string[]; trace?: NotionBody[] } = {},
) {
  const connector = createNotionConnector({ sources: () => sourcesOf(o, opts.seen) });
  // Records each content message as it runs.
  const traced: typeof connector = {
    ...connector,
    handleContent: async (ctx, body) => {
      opts.trace?.push(body);
      return connector.handleContent(ctx, body);
    },
  };
  const h = new Harness<NotionBody>(traced, { group: GROUP, shuffle: opts.shuffle, seed: opts.seed });
  h.state.setSetting("source", { pageSize: 2 });
  return h;
}

async function sync(h: Harness<NotionBody>): Promise<void> {
  for (const w of syncStart()) h.enqueue(w.lane, w.body);
  await h.drain();
  expect(h.deadLetters).toEqual([]);
  expect(h.violations).toEqual([]);
}

/** The group's pages spaces: readers → titles of the pages in it. */
function view(h: Harness<NotionBody>): Record<string, string[]> {
  const out: Record<string, string[]> = {};
  for (const skey of h.pear.spaceKeys(PAGES_SPACE_TYPE)) {
    const space = h.pear.spaceUri(PAGES_SPACE_TYPE, skey);
    const readers = h.pear.effectiveReaders(space).join(",");
    const titles = [...h.pear.records(space, PAGE_COLLECTION).values()].map((v) => v.title as string).sort();
    out[readers] = titles;
  }
  return out;
}

/** What syncs left in GroupState besides the pages and spaces they mirror. */
function bookkeeping(h: Harness<NotionBody>): string[] {
  const sql = h.state["sql"];
  const known = sql.exec<{ scope: string; key: string }>(
    "SELECT scope, key FROM connector_known WHERE scope NOT IN ('pages', 'spaces')",
  );
  const settings = sql.exec<{ key: string }>(
    "SELECT key FROM connector_settings WHERE key LIKE 'via:%' OR key LIKE 'edited:%'",
  );
  return [...known.map((r) => `${r.scope} ${r.key}`), ...settings.map((r) => r.key)];
}

/** Waits, a bounded number of turns, until a held step is reached. */
async function held(reached: () => boolean): Promise<void> {
  for (let i = 0; i < 1000 && !reached(); i++) await new Promise((r) => setTimeout(r, 0));
  expect(reached()).toBe(true);
}

/**
 * Bob shares the handbook, which alice alone shared before, and sync N lists
 * it for both; returns sync N's settle, not yet run. Alice's connection
 * lists first (one search page each), so it reads the handbook.
 */
async function bobSharesHandbook(o: Org): Promise<{ h: Harness<NotionBody>; settle: NotionBody }> {
  o.n.unshare(EMAIL[BOB]!, o.p.a!);
  const h = harness(o);
  h.state.setSetting("source", { pageSize: 100 });
  await sync(h);
  expect(view(h)[ALICE]).toContain("Handbook");
  o.n.share(EMAIL[BOB]!, o.p.a!);
  for (const w of syncStart()) h.enqueue(w.lane, w.body);
  while (!h.queues.content.some((m) => (m.body as NotionBody).t === "sync.settle")) {
    await h.drain(1);
  }
  const i = h.queues.content.findIndex((m) => (m.body as NotionBody).t === "sync.settle");
  return { h, settle: h.queues.content.splice(i, 1)[0]!.body as NotionBody };
}

/** The end state once bob stops sharing the handbook again. */
const BOB_UNSHARED = {
  [ALICE]: ["Alice's plan", "Handbook", "Plan details"],
  [BOB]: ["Bob's notes"],
};

const space = async (h: Harness<NotionBody>, readers: Did[]) =>
  h.pear.spaceUri(PAGES_SPACE_TYPE, await readersKey(readers));

describe("notion connector", () => {
  it("groups pages by the members whose connections reach them, one space per reader set", async () => {
    const o = seedOrg();
    const h = harness(o);
    await sync(h);
    expect(view(h)).toEqual({
      [`${ALICE},${BOB}`]: ["Handbook"],
      [ALICE]: ["Alice's plan", "Plan details"],
      [BOB]: ["Bob's notes"],
    });
    // The org connection stands for nobody: carol's diary is not mirrored.
    expect(h.pear.spaceKeys(PAGES_SPACE_TYPE)).toHaveLength(3);
    // The readers are user relations, one per member.
    const both = h.pear.spaces.get(await space(h, [BOB, ALICE]))!;
    expect([...both.relations.users].sort()).toEqual([ALICE, BOB]);
    expect(both.relations.spaces.size).toBe(0);
    // Connections stand for their members.
    expect(h.state.identities()).toEqual({ "conn-alice": ALICE, "conn-bob": BOB });
  });

  it("writes each page's record: id, title, url, parent, lastEditedTime and first-level text", async () => {
    const o = seedOrg();
    o.n.setBlocks(o.p.a!, [
      { type: "heading_1", text: "Welcome" },
      { type: "image", text: "" },
      { type: "bulleted_list_item", text: "Be kind" },
    ]);
    const h = harness(o);
    await sync(h);
    const id = normalizeId(o.p.a!);
    const rec = h.pear.records(await space(h, [ALICE, BOB]), PAGE_COLLECTION).get(id);
    const page = o.n.pages.get(o.p.a!)!;
    expect(rec).toEqual({
      $type: PAGE_COLLECTION,
      id,
      title: "Handbook",
      url: `https://www.notion.so/Handbook-${id.replace(/-/g, "")}`,
      parent: { type: "workspace" },
      lastEditedTime: page.edited,
      text: "Welcome\nBe kind",
    });
    const child = h.pear.records(await space(h, [ALICE]), PAGE_COLLECTION).get(normalizeId(o.p.b1!));
    expect(child).toMatchObject({ parent: { type: "page_id", id: normalizeId(o.p.b!) }, text: "Step 1" });
  });

  it("moves a page whose readers change, deletes gone pages, and deletes empty spaces", async () => {
    const o = seedOrg();
    const h = harness(o);
    await sync(h);
    const bothSpace = await space(h, [ALICE, BOB]);

    // Bob takes the handbook out of Habitat's reach: only alice reads it now.
    o.n.unshare(EMAIL[BOB]!, o.p.a!);
    await sync(h);
    expect(view(h)).toEqual({
      [ALICE]: ["Alice's plan", "Handbook", "Plan details"],
      [BOB]: ["Bob's notes"],
    });
    expect(h.pear.spaces.has(bothSpace)).toBe(false);

    // Alice deletes her plan (and so its child); bob edits his notes.
    o.n.trash(o.p.b!);
    o.n.edit(o.p.c!, { title: "Bob's notes v2", text: "new" });
    await sync(h);
    expect(view(h)).toEqual({ [ALICE]: ["Handbook"], [BOB]: ["Bob's notes v2"] });
    const c = h.pear.records(await space(h, [BOB]), PAGE_COLLECTION).get(normalizeId(o.p.c!));
    expect(c?.text).toBe("new");

    // Bob stops sharing his connection with the org's connectors.
    o.connections = o.connections.filter((x) => x.id !== "conn-bob");
    await sync(h);
    expect(view(h)).toEqual({ [ALICE]: ["Handbook"] });

    // Bob's connection still listed but unusable (say, revoked in Notion): same.
    o.n.share(EMAIL[BOB]!, o.p.a!);
    o.connections.push({ id: "conn-bob", provider: "notion.com", actions: ["proxy"], member: BOB });
    await sync(h);
    expect(view(h)).toEqual({ [ALICE]: ["Handbook"] });
  });

  it("reads an unchanged page once, until it changes or moves", async () => {
    const o = seedOrg();
    const seen: string[] = [];
    const h = harness(o, { seen });
    await sync(h);
    expect(seen.filter((s) => s.includes("/v1/pages/"))).toHaveLength(4);
    seen.length = 0;
    await sync(h);
    expect(seen.filter((s) => !s.endsWith("/v1/search"))).toEqual([]);
    o.n.edit(o.p.b1!, { text: "Step 2" });
    await sync(h);
    expect(seen.filter((s) => s.includes("/v1/pages/"))).toEqual([`conn-alice /v1/pages/${normalizeId(o.p.b1!)}`]);
  });

  it("retries a rate-limited search and gets the same result", async () => {
    const o = seedOrg();
    o.n.fail({ count: 2, path: "/v1/search", status: 429 });
    const h = harness(o);
    await sync(h);
    expect(view(h)).toEqual({
      [`${ALICE},${BOB}`]: ["Handbook"],
      [ALICE]: ["Alice's plan", "Plan details"],
      [BOB]: ["Bob's notes"],
    });
  });

  it.each(SEEDS)("ends in the same state with shuffled delivery (seed %i)", async (seed) => {
    const o = seedOrg();
    const h = harness(o, { shuffle: true, seed });
    for (const w of [...syncStart(), ...syncStart()]) h.enqueue(w.lane, w.body);
    await h.drain();
    o.n.unshare(EMAIL[BOB]!, o.p.a!);
    for (const w of [...syncStart(), ...syncStart()]) h.enqueue(w.lane, w.body);
    await h.drain();
    // A last sync settles what the overlapping ones left.
    await sync(h);
    expect(view(h)).toEqual({
      [ALICE]: ["Alice's plan", "Handbook", "Plan details"],
      [BOB]: ["Bob's notes"],
    });
    expect(bookkeeping(h)).toEqual([]);
  });

  it("syncs in bounded steps: one search page per message, then one settle", async () => {
    const o = seedOrg();
    // Bob gets a third page, so each member's search takes three pages of one.
    o.p.e = o.n.addPage({ title: "Bob's todo" });
    o.n.share(EMAIL[BOB]!, o.p.e);
    const trace: NotionBody[] = [];
    const h = harness(o, { trace });
    h.state.setSetting("source", { pageSize: 1 });
    await sync(h);
    const steps = trace.map((b) => b.t);
    expect(steps).toEqual(["sync", ...Array(6).fill("sync.list"), "sync.settle"]);
    const lists = trace.filter((b) => b.t === "sync.list");
    expect(lists.filter((b) => b.connection === "conn-alice")).toHaveLength(3);
    expect(lists.filter((b) => b.connection === "conn-bob")).toHaveLength(3);
    expect(view(h)).toEqual({
      [`${ALICE},${BOB}`]: ["Handbook"],
      [ALICE]: ["Alice's plan", "Plan details"],
      [BOB]: ["Bob's notes", "Bob's todo"],
    });
    const both = h.pear.spaces.get(await space(h, [ALICE, BOB]))!;
    expect([...both.relations.users].sort()).toEqual([ALICE, BOB]);
    expect(h.state.identities()).toEqual({ "conn-alice": ALICE, "conn-bob": BOB });
  });

  it("keeps a message queued before the change meaning start a sync", () => {
    expect(syncStart()).toEqual([{ lane: "content", body: { t: "sync" } }]);
  });

  it("skips a connection that is unavailable when listed, and still settles", async () => {
    const o = seedOrg();
    const trace: NotionBody[] = [];
    const h = harness(o, { trace });
    for (const w of syncStart()) h.enqueue(w.lane, w.body);
    // Bob's connection goes after the sync starts, before his search runs.
    await h.drain(1);
    o.connections = o.connections.map((c) => (c.id === "conn-bob" ? { ...c, account: undefined } : c));
    await h.drain();
    expect(h.deadLetters).toEqual([]);
    const bob = trace.filter((b) => b.t === "sync.list" && b.connection === "conn-bob");
    expect(bob).toHaveLength(1);
    expect(trace.filter((b) => b.t === "sync.settle")).toHaveLength(1);
    expect(view(h)).toEqual({ [ALICE]: ["Alice's plan", "Handbook", "Plan details"] });
  });

  it("a newer sync supersedes one still listing: the older one's messages do nothing", async () => {
    const o = seedOrg();
    const seen: string[] = [];
    const trace: NotionBody[] = [];
    const h = harness(o, { seen, trace });
    for (const w of syncStart()) h.enqueue(w.lane, w.body);
    // The sync and alice's first search page run; the rest wait.
    await h.drain(2);
    const stale = h.queues.content.splice(0);
    expect(stale.map((m) => (m.body as NotionBody).t)).toEqual(["sync.list", "sync.list"]);
    const older = (stale[0]!.body as { sync: string }).sync;

    o.n.unshare(EMAIL[BOB]!, o.p.a!);
    await sync(h);
    const after = view(h);
    expect(after).toEqual({
      [ALICE]: ["Alice's plan", "Handbook", "Plan details"],
      [BOB]: ["Bob's notes"],
    });

    // The older sync's waiting messages, and a settle for it, arrive late.
    seen.length = 0;
    for (const m of stale) h.enqueue(m.lane, m.body);
    h.enqueue("content", { t: "sync.settle", sync: older } satisfies NotionBody);
    await h.drain();
    expect(h.deadLetters).toEqual([]);
    expect(seen).toEqual([]);
    expect(view(h)).toEqual(after);
    expect(bookkeeping(h)).toEqual([]);
  });

  it("a settle delivered again after it succeeded changes nothing", async () => {
    const o = seedOrg();
    const trace: NotionBody[] = [];
    const h = harness(o, { trace });
    await sync(h);
    const before = view(h);
    const settle = trace.find((b) => b.t === "sync.settle")!;
    h.enqueue("content", settle);
    await h.drain();
    expect(h.deadLetters).toEqual([]);
    expect(view(h)).toEqual(before);
  });

  it("an older settle finishing late never lets the newer one settle again", async () => {
    const o = seedOrg();
    const trace: NotionBody[] = [];
    const h = harness(o, { trace });
    for (const w of syncStart()) h.enqueue(w.lane, w.body);
    // Sync N lists; its settle is held back.
    while (!h.queues.content.some((m) => (m.body as NotionBody).t === "sync.settle")) {
      await h.drain(1);
    }
    const i = h.queues.content.findIndex((m) => (m.body as NotionBody).t === "sync.settle");
    const older = h.queues.content.splice(i, 1)[0]!.body as NotionBody;
    // Settle N starts and waits on its first page read.
    let release!: () => void;
    o.hold = new Promise<void>((r) => (release = r));
    const connector = createNotionConnector({ sources: () => sourcesOf(o) });
    const slow = connector.handleContent(h.context("content"), older).catch(() => {});
    await held(() => !o.hold);

    // Sync N+1 runs to the end meanwhile.
    trace.length = 0;
    await sync(h);
    const after = view(h);
    expect(Object.keys(after)).toHaveLength(3);
    const newer = trace.find((b) => b.t === "sync.settle")!;

    // Settle N finishes, then settle N+1 is delivered again.
    release();
    await slow;
    h.enqueue("content", newer);
    await h.drain();
    expect(h.deadLetters).toEqual([]);
    expect(view(h)).toEqual(after);
    expect(bookkeeping(h)).toEqual([]);
  });

  it("a settle superseded mid-way writes nothing: a member's unsharing holds", async () => {
    const o = seedOrg();
    o.n.unshare(EMAIL[BOB]!, o.p.a!);
    const h = harness(o);
    // One search page each, alice's first: the handbook is read with alice's connection.
    h.state.setSetting("source", { pageSize: 100 });
    await sync(h);
    expect(view(h)[ALICE]).toContain("Handbook");

    // Bob shares the handbook; sync N lists it for both, and its settle is held back.
    o.n.share(EMAIL[BOB]!, o.p.a!);
    for (const w of syncStart()) h.enqueue(w.lane, w.body);
    while (!h.queues.content.some((m) => (m.body as NotionBody).t === "sync.settle")) {
      await h.drain(1);
    }
    const i = h.queues.content.findIndex((m) => (m.body as NotionBody).t === "sync.settle");
    const older = h.queues.content.splice(i, 1)[0]!.body as NotionBody;
    // Settle N starts, and waits on reading the handbook to move it to both's space.
    let release!: () => void;
    o.hold = new Promise<void>((r) => (release = r));
    const connector = createNotionConnector({ sources: () => sourcesOf(o) });
    const slow = connector.handleContent(h.context("content"), older);
    await held(() => !o.hold);

    // Bob stops sharing it again, and sync N+1 runs to the end meanwhile.
    o.n.unshare(EMAIL[BOB]!, o.p.a!);
    await sync(h);
    const after = {
      [ALICE]: ["Alice's plan", "Handbook", "Plan details"],
      [BOB]: ["Bob's notes"],
    };
    expect(view(h)).toEqual(after);

    // Settle N finishes: it puts nothing back where bob reads it.
    release();
    await slow;
    await h.drain();
    expect(h.deadLetters).toEqual([]);
    expect(view(h)).toEqual(after);
    expect(h.pear.spaces.has(await space(h, [ALICE, BOB]))).toBe(false);
    expect(h.state.getSetting("home:" + normalizeId(o.p.a!))).toMatchObject({
      skey: await readersKey([ALICE]),
    });
  });

  it.each(["between the delete and the put", "between the put and the home write"])(
    "a settle overtaken %s leaves nothing stale",
    async (where) => {
      const o = seedOrg();
      const { h, settle } = await bobSharesHandbook(o);
      // Settle N moves the handbook into both's space; it is held mid-move.
      let release!: () => void;
      const hold = new Promise<void>((r) => (release = r));
      let waiting = false;
      const base = h.context("content");
      const ctx: GroupContext<"content"> = {
        ...base,
        pear: {
          ...base.pear,
          putRecords: async (...a) => {
            if (where.startsWith("between the delete")) {
              waiting = true;
              await hold;
            }
            return base.pear.putRecords(...a);
          },
        },
        state: {
          ...base.state,
          setSetting: async (key, value) => {
            if (where.startsWith("between the put") && key.startsWith("home:")) {
              if ((value as { edited?: string } | undefined)?.edited) {
                waiting = true;
                await hold;
              }
            }
            return base.state.setSetting(key, value);
          },
        },
      };
      const connector = createNotionConnector({ sources: () => sourcesOf(o) });
      const slow = connector.handleContent(ctx, settle);
      await held(() => waiting);

      // Bob stops sharing it again, and sync N+1 runs to the end meanwhile.
      o.n.unshare(EMAIL[BOB]!, o.p.a!);
      await sync(h);
      expect(view(h)).toEqual(BOB_UNSHARED);

      // Settle N finishes its move; what it wrote is undone at once.
      release();
      await slow;
      await h.drain();
      expect(h.deadLetters).toEqual([]);
      expect(view(h)).toEqual(BOB_UNSHARED);
      expect(h.pear.spaces.has(await space(h, [ALICE, BOB]))).toBe(false);
      expect(bookkeeping(h)).toEqual([]);
      // And stays undone.
      await sync(h);
      expect(view(h)).toEqual(BOB_UNSHARED);
    },
  );

  it("leaves no sync bookkeeping behind once settled", async () => {
    const o = seedOrg();
    const h = harness(o);
    await sync(h);
    expect(bookkeeping(h)).toEqual([]);
  });

  it("keys a reader set's space the same whatever the order", async () => {
    expect(await readersKey([BOB, ALICE])).toBe(await readersKey([ALICE, BOB, ALICE]));
    expect(await readersKey([ALICE])).toMatch(/^[0-9a-f]{32}$/);
    expect(await readersKey([ALICE])).not.toBe(await readersKey([BOB]));
    expect(normalizeId("59833787 2cf94fdf8782e53db20768a5".replace(" ", ""))).toBe("59833787-2cf9-4fdf-8782-e53db20768a5");
  });
});
