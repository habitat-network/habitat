import { describe, expect, it, vi } from "vitest";

import {
  ConnectionUnavailable,
  RetryAfter,
  type Did,
  type GroupContext,
} from "@habitat-network/connector-sdk";
import { Harness } from "@habitat-network/connector-testkit";

import {
  createNotionConnector,
  normalizeId,
  PAGE_COLLECTION,
  PAGES_SPACE_TYPE,
  readersKey,
  SETTLE_LEASE_MS,
  SYNC_FRESH_MS,
  syncPoll,
  syncStart,
  type NotionBody,
} from "../src/handlers.ts";
import { pearNotionSources, type NotionConnection, type NotionSources } from "../src/source.ts";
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
  /**
   * The admin who authorized the group loses the role after this many
   * requests: from then on pear answers as `unauthorized` does.
   */
  unauthorizedAfter?: number;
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

/**
 * Pear to a session whose authorizer lost the role: it may use no
 * connection, which a listing that names no provider answers as none.
 */
const unauthorized = pearNotionSources(async (path) =>
  path === "/xrpc/network.habitat.credential.listUsable"
    ? Response.json({ connections: [] })
    : Response.json({ error: "NotAuthorized", message: "scope or role missing" }, { status: 403 }),
);

/** Notion through pear's proxy: each connection with its account's token; an unlisted connection is unavailable. */
function sourcesOf(o: Org, seen?: string[]): NotionSources {
  return {
    connections: async () =>
      o.unauthorizedAfter === 0 ? unauthorized.connections() : structuredClone(o.connections),
    fetch: (connection) => async (path, init = {}) => {
      if (o.unauthorizedAfter === 0) return unauthorized.fetch(connection)(path, init);
      if (o.unauthorizedAfter) o.unauthorizedAfter--;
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
  opts: {
    shuffle?: boolean;
    seed?: number;
    seen?: string[];
    trace?: NotionBody[];
    now?: () => number;
    /** Each call a content message makes to GroupState: the message's kind, and the method. */
    stateCalls?: StateCallSeen[];
  } = {},
) {
  const connector = createNotionConnector({ sources: () => sourcesOf(o, opts.seen), now: opts.now });
  // Records each content message as it runs.
  const traced: typeof connector = {
    ...connector,
    handleContent: async (ctx, body) => {
      opts.trace?.push(body);
      const seen = opts.stateCalls;
      if (!seen) return connector.handleContent(ctx, body);
      const state = new Proxy(ctx.state, {
        get: (target, method) =>
          (...args: unknown[]) => {
            seen.push({ t: body.t, method: String(method), args });
            const f = target[method as keyof typeof target] as (...a: unknown[]) => unknown;
            return f(...args);
          },
      });
      return connector.handleContent({ ...ctx, state }, body);
    },
  };
  const h = new Harness<NotionBody>(traced, {
    group: GROUP,
    shuffle: opts.shuffle,
    seed: opts.seed,
    now: opts.now,
  });
  h.state.setSetting("source", { pageSize: 2 });
  return h;
}

interface StateCallSeen {
  t: NotionBody["t"];
  method: string;
  args: unknown[];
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

const isSettle = (m: { body: unknown }) => (m.body as NotionBody).t === "sync.settle";

/** Runs the queued sync until it has listed, and takes its settle off the queue, not run. */
async function listedSettle(h: Harness<NotionBody>): Promise<NotionBody> {
  for (let i = 0; i < 100 && !h.queues.content.some(isSettle); i++) await h.drain(1);
  const i = h.queues.content.findIndex(isSettle);
  expect(i).toBeGreaterThanOrEqual(0);
  return h.queues.content.splice(i, 1)[0]!.body as NotionBody;
}

/**
 * Starts a sync while a settle outside the queue holds the lease: it lists,
 * and its settle is left queued, refused each time it is delivered.
 */
async function syncBehind(h: Harness<NotionBody>): Promise<void> {
  for (const w of syncStart()) h.enqueue(w.lane, w.body);
  await h.drain(50);
  expect(h.queues.content.map((m) => (m.body as NotionBody).t)).toEqual(["sync.settle"]);
  expect(h.queues.access).toEqual([]);
  expect(h.failures.at(-1)?.error).toBeInstanceOf(RetryAfter);
  expect(h.deadLetters).toEqual([]);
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
  return { h, settle: await listedSettle(h) };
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

  it("a sync leaves no restage owed for its connections", async () => {
    const h = harness(seedOrg());
    await sync(h);
    expect(Object.keys(h.state.identities()).length).toBeGreaterThan(0);
    expect(h.state.owedRestage().ids).toEqual([]);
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

  // A sync's requests here: two searches by alice, one by bob, then the reads.
  it.each([0, 1, 2, 3])(
    "keeps every page and reader when the authorizing admin loses the role after %i requests",
    async (requests) => {
      const o = seedOrg();
      const h = harness(o);
      await sync(h);
      const before = view(h);
      expect(Object.keys(before)).toHaveLength(3);

      o.unauthorizedAfter = requests;
      o.n.edit(o.p.a!, { text: "Welcome back" });
      for (const w of syncStart()) h.enqueue(w.lane, w.body);
      await h.drain();
      expect(view(h)).toEqual(before);

      // Authorized again, the next sync is an ordinary one.
      o.unauthorizedAfter = undefined;
      for (const w of syncStart()) h.enqueue(w.lane, w.body);
      await h.drain();
      expect(view(h)).toEqual(before);
      const page = h.pear.records(await space(h, [ALICE, BOB]), PAGE_COLLECTION).get(normalizeId(o.p.a!));
      expect(page).toMatchObject({ text: "Welcome back" });
    },
  );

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
    const older = await listedSettle(h);
    // Settle N starts and waits on its first page read.
    let release!: () => void;
    o.hold = new Promise<void>((r) => (release = r));
    const connector = createNotionConnector({ sources: () => sourcesOf(o) });
    const slow = connector.handleContent(h.context("content"), older);
    await held(() => !o.hold);

    // Sync N+1 lists meanwhile; its settle waits for settle N.
    trace.length = 0;
    await syncBehind(h);
    const newer = trace.find((b) => b.t === "sync.settle")!;
    expect(newer).not.toEqual(older);

    // Settle N finishes, settle N+1 runs, and is then delivered again.
    release();
    await slow;
    await h.drain();
    const after = view(h);
    expect(Object.keys(after)).toHaveLength(3);
    h.enqueue("content", newer);
    h.enqueue("content", older);
    await h.drain();
    expect(h.deadLetters).toEqual([]);
    expect(view(h)).toEqual(after);
    expect(bookkeeping(h)).toEqual([]);
  });

  it("a settle superseded mid-way writes nothing: a member's unsharing holds", async () => {
    const o = seedOrg();
    const { h, settle } = await bobSharesHandbook(o);
    // Settle N starts, and waits on reading the handbook to move it to both's space.
    let release!: () => void;
    o.hold = new Promise<void>((r) => (release = r));
    const connector = createNotionConnector({ sources: () => sourcesOf(o) });
    const slow = connector.handleContent(h.context("content"), settle);
    await held(() => !o.hold);

    // Bob stops sharing it again, and sync N+1 starts meanwhile.
    o.n.unshare(EMAIL[BOB]!, o.p.a!);
    const before = h.pear.calls.length;
    await syncBehind(h);

    // Settle N goes on: it puts nothing where bob reads it, nor anywhere.
    release();
    await slow;
    expect(h.pear.calls.slice(before)).toEqual([]);
    await h.drain();
    expect(h.deadLetters).toEqual([]);
    expect(view(h)).toEqual(BOB_UNSHARED);
    expect(h.pear.spaces.has(await space(h, [ALICE, BOB]))).toBe(false);
    expect(h.state.getSetting("home:" + normalizeId(o.p.a!))).toMatchObject({
      skey: await readersKey([ALICE]),
    });
    expect(bookkeeping(h)).toEqual([]);
  });

  // Each case holds settle N at one step of moving the handbook into both's
  // space, while bob stops sharing it and sync N+1 starts. The second was
  // review finding 2 of round 3 (N's delete landing after N+1's put), the
  // last its finding 1 (N's home write landing over N+1's).
  it.each(["at the old space's delete", "between the delete and the put", "at the home write"])(
    "a settle overtaken %s finishes its move before the newer one starts",
    async (where) => {
      const o = seedOrg();
      const { h, settle } = await bobSharesHandbook(o);
      let release!: () => void;
      const hold = new Promise<void>((r) => (release = r));
      let waiting = false;
      const wait = async () => {
        waiting = true;
        await hold;
      };
      const base = h.context("content");
      const ctx: GroupContext<"content"> = {
        ...base,
        pear: {
          ...base.pear,
          deleteRecords: async (...a) => {
            if (where.startsWith("at the old")) await wait();
            return base.pear.deleteRecords(...a);
          },
          putRecords: async (...a) => {
            if (where.startsWith("between the delete")) await wait();
            return base.pear.putRecords(...a);
          },
        },
        state: {
          ...base.state,
          setSetting: async (key, value) => {
            const edited = (value as { edited?: string } | undefined)?.edited;
            if (where.startsWith("at the home") && key.startsWith("home:") && edited) await wait();
            return base.state.setSetting(key, value);
          },
        },
      };
      const connector = createNotionConnector({ sources: () => sourcesOf(o) });
      const slow = connector.handleContent(ctx, settle);
      await held(() => waiting);

      // Bob stops sharing it again, and sync N+1 lists; its settle waits.
      o.n.unshare(EMAIL[BOB]!, o.p.a!);
      await syncBehind(h);

      // Settle N ends its move and stops; then N+1's settle undoes it.
      release();
      await slow;
      const id = normalizeId(o.p.a!);
      expect(h.state.getSetting("home:" + id)).toMatchObject({ skey: await readersKey([ALICE, BOB]) });
      expect(h.pear.records(await space(h, [ALICE, BOB]), PAGE_COLLECTION).has(id)).toBe(true);
      expect(h.pear.records(await space(h, [ALICE]), PAGE_COLLECTION).has(id)).toBe(false);
      await h.drain();
      expect(h.deadLetters).toEqual([]);
      expect(view(h)).toEqual(BOB_UNSHARED);
      expect(h.pear.spaces.has(await space(h, [ALICE, BOB]))).toBe(false);
      expect(bookkeeping(h)).toEqual([]);
      // And stays undone.
      await sync(h);
      expect(view(h)).toEqual(BOB_UNSHARED);

      // Bob shares it again: home was left true to pear, so it moves.
      o.n.share(EMAIL[BOB]!, o.p.a!);
      await sync(h);
      expect(view(h)).toEqual({
        [`${ALICE},${BOB}`]: ["Handbook"],
        [ALICE]: ["Alice's plan", "Plan details"],
        [BOB]: ["Bob's notes"],
      });
    },
  );

  it("two settles delivered together: the second writes nothing until the first returns", async () => {
    const o = seedOrg();
    const { h, settle } = await bobSharesHandbook(o);
    // Settle N is held as it puts the handbook into both's space.
    let release!: () => void;
    const hold = new Promise<void>((r) => (release = r));
    let waiting = false;
    const base = h.context("content");
    const ctx: GroupContext<"content"> = {
      ...base,
      pear: {
        ...base.pear,
        putRecords: async (...a) => {
          waiting = true;
          await hold;
          return base.pear.putRecords(...a);
        },
      },
    };
    const connector = createNotionConnector({ sources: () => sourcesOf(o) });
    const first = connector.handleContent(ctx, settle);
    await held(() => waiting);

    // Sync N+1, with bob's share gone again, lists; its settle is delivered
    // while settle N runs.
    o.n.unshare(EMAIL[BOB]!, o.p.a!);
    for (const w of syncStart()) h.enqueue(w.lane, w.body);
    const newer = await listedSettle(h);
    const before = h.pear.calls.length;
    const homes = () =>
      JSON.stringify(
        h.state["sql"].exec("SELECT * FROM connector_settings WHERE key LIKE 'home:%'"),
      );
    const homesBefore = homes();
    const refused = await connector.handleContent(h.context("content"), newer).catch((e: unknown) => e);
    expect(refused).toBeInstanceOf(RetryAfter);
    expect((refused as RetryAfter).retryAfterSeconds).toBeGreaterThan(0);
    expect(h.pear.calls.slice(before)).toEqual([]);
    expect(homes()).toBe(homesBefore);
    expect(h.pending()).toBe(0);

    // Settle N returns: only its own put was made meanwhile.
    release();
    await first;
    const both = await space(h, [ALICE, BOB]);
    expect(h.pear.calls.slice(before)).toEqual([{ lane: "content", method: "putRecords", space: both }]);

    // Delivered again, settle N+1 runs, after all of settle N's writes.
    const mid = h.pear.calls.length;
    await connector.handleContent(h.context("content"), newer);
    expect(h.pear.calls.slice(mid).map((c) => c.method)).toEqual([
      "createRelationSpace",
      "deleteRecords",
      "putRecords",
      "deleteSpace",
    ]);
    await h.drain();
    expect(h.deadLetters).toEqual([]);
    expect(view(h)).toEqual(BOB_UNSHARED);
    expect(bookkeeping(h)).toEqual([]);
  });

  it("a settle that failed gives the lease back: its retry runs", async () => {
    const o = seedOrg();
    const h = harness(o);
    for (const w of syncStart()) h.enqueue(w.lane, w.body);
    const settle = await listedSettle(h);
    const base = h.context("content");
    const ctx: GroupContext<"content"> = {
      ...base,
      pear: {
        ...base.pear,
        putRecords: async () => {
          throw new Error("pear is down");
        },
      },
    };
    const connector = createNotionConnector({ sources: () => sourcesOf(o) });
    await expect(connector.handleContent(ctx, settle)).rejects.toThrow("pear is down");
    h.enqueue("content", settle);
    await h.drain();
    expect(h.failures).toEqual([]);
    expect(Object.keys(view(h))).toHaveLength(3);
    expect(bookkeeping(h)).toEqual([]);
  });

  it("a move that failed part-way is redone by the next settle, though its readers are the old ones", async () => {
    const o = seedOrg();
    const { h, settle } = await bobSharesHandbook(o);
    // Settle N takes the handbook out of alice's space, and fails putting it in both's.
    const base = h.context("content");
    const ctx: GroupContext<"content"> = {
      ...base,
      pear: {
        ...base.pear,
        putRecords: async () => {
          throw new Error("pear is down");
        },
      },
    };
    const connector = createNotionConnector({ sources: () => sourcesOf(o) });
    await expect(connector.handleContent(ctx, settle)).rejects.toThrow("pear is down");
    const id = normalizeId(o.p.a!);
    expect(h.pear.records(await space(h, [ALICE]), PAGE_COLLECTION).has(id)).toBe(false);

    // Bob stops sharing it before the retry: the next sync finds the page
    // unedited and read by alice alone, as home said before the move.
    o.n.unshare(EMAIL[BOB]!, o.p.a!);
    await sync(h);
    expect(view(h)).toEqual(BOB_UNSHARED);
    expect(h.pear.spaces.has(await space(h, [ALICE, BOB]))).toBe(false);
    // The failed settle's retry does nothing.
    h.enqueue("content", settle);
    await h.drain();
    expect(view(h)).toEqual(BOB_UNSHARED);
    expect(bookkeeping(h)).toEqual([]);
  });

  it("a settle whose holder died is followed once its lease expires", async () => {
    const o = seedOrg();
    let t = 1_000_000;
    const h = harness(o, { now: () => t });
    for (const w of syncStart()) h.enqueue(w.lane, w.body);
    const settle = await listedSettle(h);
    // The settle dies on its first write, and never gives its lease back.
    const base = h.context("content");
    const ctx: GroupContext<"content"> = {
      ...base,
      pear: {
        ...base.pear,
        putRecords: async () => {
          throw new Error("killed");
        },
      },
      state: { ...base.state, releaseLease: async () => {} },
    };
    const connector = createNotionConnector({ sources: () => sourcesOf(o) });
    await expect(connector.handleContent(ctx, settle)).rejects.toThrow("killed");

    // Its retry, and the next sync's settle, wait while the lease lasts.
    h.enqueue("content", settle);
    await h.drain(20);
    expect(h.queues.content.map((m) => (m.body as NotionBody).t)).toEqual(["sync.settle"]);
    h.queues.content.length = 0;
    // Not for long: a settle behind it is retried for about five minutes.
    expect(SETTLE_LEASE_MS).toBeLessThanOrEqual(3 * 60 * 1000);
    t += SETTLE_LEASE_MS - 1;
    await syncBehind(h);
    // All there is: the space the dead settle made for its first page.
    expect(view(h)).toEqual({ "": [] });

    // Then the lease is over, and the settle runs.
    t += 1;
    await h.drain();
    expect(h.deadLetters).toEqual([]);
    expect(view(h)).toEqual({
      [`${ALICE},${BOB}`]: ["Handbook"],
      [ALICE]: ["Alice's plan", "Plan details"],
      [BOB]: ["Bob's notes"],
    });
    expect(bookkeeping(h)).toEqual([]);
  });

  describe("state calls", () => {
    /** A first sync of n more pages (each third one bob's too), then a sync that finds nothing changed. */
    async function twoSyncs(n: number) {
      const o = seedOrg();
      for (let i = 0; i < n; i++) {
        const id = o.n.addPage({ title: `Page ${i}` });
        o.n.share(EMAIL[ALICE]!, id);
        if (i % 3 === 0) o.n.share(EMAIL[BOB]!, id);
      }
      const stateCalls: StateCallSeen[] = [];
      const h = harness(o, { stateCalls });
      h.state.setSetting("source", { pageSize: 20 });
      await sync(h);
      const first = stateCalls.splice(0);
      await sync(h);
      const pages = Object.values(view(h)).flat().length;
      expect(pages).toBe(n + 4);
      const of = (calls: StateCallSeen[], t: NotionBody["t"]) => calls.filter((c) => c.t === t);
      const settle = of(first, "sync.settle");
      // What the settle does once it has marked its sync settled: the
      // clearing (two calls), and giving the lease back.
      const settled = settle.findIndex((c) => c.method === "remember" && c.args[0] === "settled");
      expect(settled).toBeGreaterThan(0);
      return {
        pages,
        settle: settle.length,
        clearing: settle.length - settled - 1,
        list: of(first, "sync.list").length,
        unchangedSettle: of(stateCalls, "sync.settle").length,
      };
    }

    it("a settle makes at most three per page it writes, and clears its sync in as many whatever it found", async () => {
      const small = await twoSyncs(40);
      const large = await twoSyncs(160);
      for (const r of [small, large]) {
        expect(r.settle).toBeLessThanOrEqual(3 * r.pages + 20);
        expect(r.clearing).toBeLessThanOrEqual(3);
        // A search page's findings are recorded at once.
        expect(r.list).toBeLessThanOrEqual(2 * r.pages);
      }
      expect(large.clearing).toBe(small.clearing);
      // Pages that did not change cost no call each.
      expect(small.unchangedSettle).toBeLessThanOrEqual(20);
      expect(large.unchangedSettle).toBe(small.unchangedSettle);
    });

    it("a search page costs the same calls whatever it returns", async () => {
      const perMessage = async (pageSize: number) => {
        const o = seedOrg();
        for (let i = 0; i < 60; i++) o.n.share(EMAIL[ALICE]!, o.n.addPage({ title: `Page ${i}` }));
        const stateCalls: StateCallSeen[] = [];
        const trace: NotionBody[] = [];
        const h = harness(o, { stateCalls, trace });
        h.state.setSetting("source", { pageSize });
        await sync(h);
        const messages = trace.filter((b) => b.t === "sync.list").length;
        return stateCalls.filter((c) => c.t === "sync.list").length / messages;
      };
      expect(await perMessage(5)).toBeLessThanOrEqual(8);
      expect(await perMessage(50)).toBeLessThanOrEqual(8);
    });
  });

  it("a sync left running by the code before does nothing more, and its bookkeeping is cleared", async () => {
    const o = seedOrg();
    const h = harness(o);
    await sync(h);
    const before = view(h);
    // As that code left a sync that had listed one of alice's pages: its
    // findings under scopes and settings this code does not read.
    const old = String(h.state.nextGeneration("notion.sync"));
    const id = normalizeId(o.p.b!);
    h.state.remember("syncs", old);
    h.state.remember(`pending:${old}`, "conn-bob");
    h.state.remember(`found:${old}`, id);
    h.state.remember(`found:${old}:${id}`, ALICE);
    h.state.setSetting(`via:${old}:${id}`, "conn-alice");
    h.state.setSetting(`edited:${old}:${id}`, "2026-01-01T00:00:00.000Z");
    h.state.setSetting("sync:current", old);
    const calls = h.pear.calls.length;
    h.enqueue("content", { t: "sync.list", sync: old, connection: "conn-bob" } satisfies NotionBody);
    h.enqueue("content", { t: "sync.settle", sync: old } satisfies NotionBody);
    await h.drain();
    expect(h.deadLetters).toEqual([]);
    expect(h.pear.calls.slice(calls)).toEqual([]);
    expect(view(h)).toEqual(before);
    // The next poll starts afresh, and its settle clears what was left.
    for (const w of syncPoll()) h.enqueue(w.lane, w.body);
    await h.drain();
    expect(h.deadLetters).toEqual([]);
    expect(view(h)).toEqual(before);
    expect(bookkeeping(h)).toEqual([]);
  });

  describe("a poll", () => {
    const settles = (trace: NotionBody[]) =>
      trace.flatMap((b) => (b.t === "sync.settle" ? [b.sync] : []));

    /** A sync whose first search page ran; the rest of its messages wait. */
    async function midListing(o: Org, now?: () => number) {
      const trace: NotionBody[] = [];
      const h = harness(o, { trace, now });
      for (const w of syncStart()) h.enqueue(w.lane, w.body);
      await h.drain(2);
      const running = (h.queues.content[0]!.body as { sync: string }).sync;
      return { h, trace, running };
    }

    it("arriving while a sync lists leaves it to settle, and starts one once it has", async () => {
      const o = seedOrg();
      const { h, trace, running } = await midListing(o);
      for (const w of [...syncPoll(), ...syncPoll()]) h.enqueue(w.lane, w.body);
      await h.drain();
      expect(h.deadLetters).toEqual([]);
      expect(settles(trace)).toEqual([running]);
      expect(Object.keys(view(h))).toHaveLength(3);
      expect(bookkeeping(h)).toEqual([]);

      // Nothing is running now: the next poll syncs.
      o.n.unshare(EMAIL[BOB]!, o.p.a!);
      for (const w of syncPoll()) h.enqueue(w.lane, w.body);
      await h.drain();
      expect(settles(trace)).toHaveLength(2);
      expect(view(h)).toEqual(BOB_UNSHARED);
    });

    it("does not hold back a member's share change, which supersedes the sync that lists", async () => {
      const o = seedOrg();
      const { h, trace, running } = await midListing(o);
      o.n.unshare(EMAIL[BOB]!, o.p.a!);
      // Ahead of the rest of the running sync's messages.
      const rest = h.queues.content.splice(0);
      for (const w of [...syncPoll(), ...syncStart(), ...syncPoll()]) h.enqueue(w.lane, w.body);
      for (const m of rest) h.enqueue(m.lane, m.body);
      await h.drain();
      expect(h.deadLetters).toEqual([]);
      expect(settles(trace)).toEqual([String(Number(running) + 1)]);
      expect(view(h)).toEqual(BOB_UNSHARED);
      expect(bookkeeping(h)).toEqual([]);
    });

    it("supersedes a sync that made no step for SYNC_FRESH_MS", async () => {
      const o = seedOrg();
      let t = 1_000_000;
      const { h, trace } = await midListing(o, () => t);
      // The sync's remaining messages are lost.
      h.queues.content.length = 0;
      t += SYNC_FRESH_MS - 1;
      for (const w of syncPoll()) h.enqueue(w.lane, w.body);
      await h.drain();
      expect(settles(trace)).toEqual([]);
      expect(view(h)).toEqual({});

      t += 1;
      for (const w of syncPoll()) h.enqueue(w.lane, w.body);
      await h.drain();
      expect(h.deadLetters).toEqual([]);
      expect(settles(trace)).toHaveLength(1);
      expect(Object.keys(view(h))).toHaveLength(3);
      expect(bookkeeping(h)).toEqual([]);
    });

    it("leaves a sync that still makes steps, however long ago it started", async () => {
      const o = seedOrg();
      let t = 1_000_000;
      const trace: NotionBody[] = [];
      const h = harness(o, { trace, now: () => t });
      h.state.setSetting("source", { pageSize: 1 });
      for (const w of syncStart()) h.enqueue(w.lane, w.body);
      // Each step comes just within the bound of the one before, and a poll after it.
      let steps = 0;
      for (; steps < 100 && h.pending() > 0; steps++) {
        await h.drain(1);
        const rest = h.queues.content.splice(0);
        t += SYNC_FRESH_MS - 1;
        for (const w of syncPoll()) h.enqueue(w.lane, w.body);
        await h.drain();
        for (const m of rest) h.enqueue(m.lane, m.body);
      }
      expect(steps).toBeGreaterThan(5);
      expect(h.deadLetters).toEqual([]);
      // Sync 1 listed and settled with no other started; the poll after it began the next.
      const ran = trace.filter((b) => !(b.t === "sync" && b.poll));
      const first = ran.findIndex((b) => b.t === "sync.settle");
      expect(ran.slice(0, first + 1).map((b) => ("sync" in b ? b.sync : b.t))).toEqual([
        "sync",
        ...Array(first).fill("1"),
      ]);
      expect(settles(trace).slice(0, 1)).toEqual(["1"]);
      expect(Object.keys(view(h))).toHaveLength(3);
    });
  });

  it("drops what a connection's earlier search pages found when a later one finds it unavailable", async () => {
    const o = seedOrg();
    const trace: NotionBody[] = [];
    const h = harness(o, { trace });
    await sync(h);
    // Bob's search takes two pages; his connection goes after the first.
    h.state.setSetting("source", { pageSize: 1 });
    trace.length = 0;
    for (const w of syncStart()) h.enqueue(w.lane, w.body);
    const bobs = () => trace.filter((b) => b.t === "sync.list" && b.connection === "conn-bob");
    for (let i = 0; i < 100 && bobs().length < 1; i++) await h.drain(1);
    expect(bobs()).toHaveLength(1);
    o.connections = o.connections.map((c) => (c.id === "conn-bob" ? { ...c, account: undefined } : c));
    await h.drain();
    expect(h.deadLetters).toEqual([]);
    expect(bobs().length).toBeGreaterThan(1);
    // Bob reads nothing, as when his connection is unavailable from the start.
    expect(view(h)).toEqual({ [ALICE]: ["Alice's plan", "Handbook", "Plan details"] });
    expect(bookkeeping(h)).toEqual([]);
  });

  it("a superseded settle leaves no crawl behind", async () => {
    const o = seedOrg();
    const { h, settle } = await bobSharesHandbook(o);
    let release!: () => void;
    o.hold = new Promise<void>((r) => (release = r));
    const connector = createNotionConnector({ sources: () => sourcesOf(o) });
    const slow = connector.handleContent(h.context("content"), settle);
    await held(() => !o.hold);
    await syncBehind(h);
    release();
    await slow;
    expect(h.state["sql"].exec("SELECT scope FROM connector_crawls")).toEqual([]);
    await h.drain();
    expect(h.state["sql"].exec("SELECT scope FROM connector_crawls")).toEqual([]);
  });

  it("a settle that fails, and then can't give the lease back, fails with its own error", async () => {
    const o = seedOrg();
    const h = harness(o);
    for (const w of syncStart()) h.enqueue(w.lane, w.body);
    const settle = await listedSettle(h);
    const base = h.context("content");
    const logged = vi.spyOn(console, "error").mockImplementation(() => {});
    try {
      const ctx: GroupContext<"content"> = {
        ...base,
        pear: {
          ...base.pear,
          putRecords: async () => {
            throw new Error("pear is down");
          },
        },
        state: {
          ...base.state,
          releaseLease: async () => {
            throw new Error("state is down");
          },
        },
      };
      const connector = createNotionConnector({ sources: () => sourcesOf(o) });
      await expect(connector.handleContent(ctx, settle)).rejects.toThrow("pear is down");
      expect(logged).toHaveBeenCalledWith("notion connector: the settle lease was not released", {
        group: GROUP,
        error: "state is down",
      });
    } finally {
      logged.mockRestore();
    }
  });

  it("a long settle keeps its lease by extending it at each page: a settle behind it waits", async () => {
    const o = seedOrg();
    let t = 1_000_000;
    const h = harness(o, { now: () => t });
    for (const w of syncStart()) h.enqueue(w.lane, w.body);
    const settle = await listedSettle(h);
    const connector = createNotionConnector({ sources: () => sourcesOf(o), now: () => t });
    const base = h.context("content");
    // Each page takes most of the lease's time to write; while the last is
    // written, long after the lease was first taken, the settle is
    // delivered again.
    const refused: unknown[] = [];
    let puts = 0;
    const ctx: GroupContext<"content"> = {
      ...base,
      pear: {
        ...base.pear,
        putRecords: async (...a) => {
          t += SETTLE_LEASE_MS * 0.6;
          if (++puts === 4) {
            refused.push(await connector.handleContent(base, settle).catch((e: unknown) => e));
          }
          return base.pear.putRecords(...a);
        },
      },
    };
    await connector.handleContent(ctx, settle);
    expect(puts).toBe(4);
    expect(refused).toHaveLength(1);
    expect(refused[0]).toBeInstanceOf(RetryAfter);
    expect(h.violations).toEqual([]);
    await h.drain();
    expect(Object.keys(view(h))).toHaveLength(3);
    // Given back at the end: the next settle runs at once.
    await sync(h);
    expect(h.failures).toEqual([]);
  });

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

describe("a deletion pear refuses", () => {
  it("found by a sync is made by the retry", async () => {
    const o = seedOrg();
    const h = harness(o);
    await sync(h);
    // Alice's plan and its child go; bob's notes go, and with them their space.
    o.n.trash(o.p.b!);
    o.n.trash(o.p.c!);
    // Refused once each, as by a session whose role comes back.
    h.pear.refuseOnce("deleteRecords", "deleteSpace");
    for (const w of syncStart()) h.enqueue(w.lane, w.body);
    await h.drain();
    expect(h.failures.length).toBeGreaterThan(0);
    expect(h.deadLetters).toEqual([]);
    expect(h.violations).toEqual([]);
    for (const f of h.failures) expect(f.error).toMatchObject({ status: 403, error: "NotAuthorized" });
    expect(view(h)).toEqual({ [`${ALICE},${BOB}`]: ["Handbook"] });
  });

  it("again and again holds up no other page, and is still owed", async () => {
    const o = seedOrg();
    const h = harness(o);
    await sync(h);
    const alices = await space(h, [ALICE]);
    const bobs = await space(h, [BOB]);
    // Alice keeps only the plan's child's space in use; bob's notes go.
    o.n.trash(o.p.c!);
    o.n.trash(o.p.b1!);
    h.pear.refused = (c) => c.method === "deleteRecords" && c.space === alices;
    for (const w of syncStart()) h.enqueue(w.lane, w.body);
    await h.drain();
    expect(h.deadLetters.map((m) => (m.body as NotionBody).t)).toEqual(["sync.settle"]);
    expect(h.pear.spaces.has(bobs)).toBe(false);
    expect(h.state.isKnown("pages", normalizeId(o.p.c!))).toBe(false);
    expect(h.state.isKnown("pages", normalizeId(o.p.b1!))).toBe(true);
    h.deadLetters.length = 0;
    h.pear.refused = false;
    await sync(h);
    expect(view(h)).toEqual({ [`${ALICE},${BOB}`]: ["Handbook"], [ALICE]: ["Alice's plan"] });
  });
});
