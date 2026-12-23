// A connector over a FakeSalesforce and the testkit's FakePear. For tests of placing, connect, list,
// ask and refresh do by hand what rounds and polling do; for tests of rounds, share and settle use
// the connector's own. Every call to pear and every store call that changes something goes past
// `hooks`, which can log it, refuse it, or crash there.

import {
  ConnectionUnavailable,
  type Connector,
  type Did,
  type GroupContext,
  type SharedSources,
  type SourceFetch,
} from "@habitat-network/connector-sdk";
import { Harness, memorySql, type HarnessOptions } from "@habitat-network/connector-testkit";

import { refreshConnections } from "../src/connections.ts";
import {
  createSalesforceConnector,
  type SalesforceBody,
  type SalesforceOptions,
  type TickLimits,
} from "../src/handlers.ts";
import { DEFAULT_OBJECTS, viewOf } from "../src/objects.ts";
import { roundStep } from "../src/rounds.ts";
import { spaceOf, type Run } from "../src/run.ts";
import {
  noAccess,
  SALESFORCE_PROVIDER,
  SalesforceClient,
  type Listed,
  type Part,
} from "../src/source.ts";
import { asyncSalesforceStore, type AsyncSalesforceStore } from "../src/store-rpc.ts";
import { SalesforceStore } from "../src/store.ts";
import { FakeSalesforce } from "../src/testing/fake-salesforce.ts";

export const GROUP = "did:plc:group" as Did;
export const did = (name: string) => `did:plc:${name}` as Did;
const email = (name: string) => `${name}@example.com`;

/** Store calls that only read. */
const READS = new Set<keyof AsyncSalesforceStore>([
  ...(["org", "objects", "connections", "views", "describe", "toCheck", "lots", "inLot"] as const),
  ...(["mustLeave", "spaces", "schemaSpaces", "unusedSchemaSpaces", "toApply"] as const),
  ...(["missingSpaces", "emptySpaces", "owedPlacings", "dyingSpaces", "leftOut", "others"] as const),
  ...(["silent", "current", "ready", "paused", "round", "orgNames", "held", "aside", "resting"] as const),
  ...(["nextPlacing", "lossesToPlace", "listingErrors", "placingErrors"] as const),
  ...(["usersToRead", "people", "nextEdited"] as const),
  ...(["lastPoll", "polledTo", "pollErrors", "bestSlot"] as const),
  ...(["polledAt", "roundTook", "isLoading", "states", "widest", "calls", "pollTime", "wanted"] as const),
  ...(["inTurn", "listIsOld", "list", "needs", "sizes", "counts"] as const),
  ...(["passed", "beginPass", "endPass", "placedObjects"] as const),
]);

export interface Trouble {
  match: RegExp;
  status: number;
  code: string;
  headers?: Record<string, string>;
}

export class Crash extends Error {}

export class Bed {
  readonly sf: FakeSalesforce;
  readonly sql = memorySql();
  readonly h: Harness<SalesforceBody>;
  readonly store: SalesforceStore;
  /** The same store as the connector has it, with the hooks. */
  readonly remote: AsyncSalesforceStore;
  /** What was asked of pear and of the store, in order: "pear.putRecords", "store.placed" … */
  readonly log: string[] = [];
  /** Throws to refuse a call before it does anything. */
  before: (what: string, args: unknown[]) => void = () => {};
  /** Whether to crash once the call is done. */
  crashAfter: (what: string) => boolean = () => false;
  /** Awaited before each call to the store and to pear, so that other work can run in between. */
  pause: () => Promise<void> = async () => {};
  /** Crashed: nothing gets through until revive. */
  dead = false;
  /** The store's clock, and the runs'. */
  clock = Date.UTC(2027, 0, 1);
  /** Members with a connection, by name, oldest first. */
  private live: string[] = [];
  /** Whose connection pear cannot use, though it is shared still. */
  readonly signedOut = new Set<string>();
  /** Whose connection is to another org. */
  readonly elsewhere = new Map<string, FakeSalesforce>();
  /** Who signed in as someone else: the user's name. */
  readonly signedInAs = new Map<string, string>();
  /** By member: what their connection answers to these paths, for as long as it is here. */
  readonly trouble = new Map<string, Trouble>();
  /** Requests answered so, as "<member> <path>". */
  readonly troubled: string[] = [];
  /** What pear says instead of listing the connections. */
  refusal?: Error;
  readonly sources: SharedSources = {
    connections: async () => {
      if (this.refusal) throw this.refusal;
      return this.live.map((name) => ({
        id: `c-${name}`,
        provider: SALESFORCE_PROVIDER,
        member: did(name),
        account: email(this.signedInAs.get(name) ?? name),
        actions: ["proxy"],
        status: "active",
      }));
    },
    fetch: (connection) => this.source(connection.replace(/^c-/, "")),
  };
  readonly connector: Connector<SalesforceBody>;
  readonly options: SalesforceOptions;
  /** What one tick may do, where a test wants something else than the connector. */
  readonly limits: Partial<TickLimits> = {};

  /** With `inTime`, Salesforce has the clock of the connector, and stamps of whole seconds. */
  constructor({ inTime = false, ...opts }: HarnessOptions & { inTime?: boolean } = {}) {
    this.sf = new FakeSalesforce(inTime ? { now: () => this.clock, sameSecond: true } : {});
    this.options = {
      store: () => this.remote,
      sources: () => this.sources,
      now: () => this.clock,
      limits: this.limits,
    };
    this.connector = createSalesforceConnector(this.options);
    const { handleAccess, handleContent } = this.connector;
    this.h = new Harness<SalesforceBody>(
      {
        handleContent: (ctx, body) => handleContent(this.hooked(ctx), body),
        handleAccess: (ctx, body) => handleAccess(this.hooked(ctx), body),
      },
      {
        sql: this.sql,
        group: GROUP,
        // Leases run out by the connector's clock.
        now: () => this.clock,
        // Whoever has a connection, now or before: the store decides who of them reads.
        allowedReaders: () => [...this.sf.users.values()].map((u) => did(u.name)),
        ...opts,
      },
    );
    this.store = new SalesforceStore(this.sql, this.h.state, () => this.clock);
    this.store.setOrg(this.sf.org.id);
    this.store.setObjects([...DEFAULT_OBJECTS]);
    const plain = asyncSalesforceStore(this.store);
    this.remote = Object.fromEntries(
      Object.entries(plain).map(([name, call]) => {
        const run = call as (...args: unknown[]) => Promise<unknown>;
        if (READS.has(name as keyof AsyncSalesforceStore)) {
          const read = async (...args: unknown[]) => {
            await this.pause();
            this.alive();
            return run(...args);
          };
          return [name, read];
        }
        return [name, (...args: unknown[]) => this.hook(`store.${name}`, args, () => run(...args))];
      }),
    ) as unknown as AsyncSalesforceStore;
  }

  private alive(): void {
    if (this.dead) throw new Crash("crashed");
  }

  private async hook<T>(what: string, args: unknown[], run: () => Promise<T>): Promise<T> {
    await this.pause();
    this.alive();
    this.before(what, args);
    // The space of identities is not what tests of records count.
    this.log.push(/\.identities\b/.test(String(args[0])) ? `${what} identities` : what);
    const out = await run();
    if (this.crashAfter(what)) {
      this.dead = true;
      throw new Crash(`after ${what}`);
    }
    return out;
  }

  hooked<C extends GroupContext>(ctx: C): C {
    const pear = Object.fromEntries(
      Object.entries(ctx.pear).map(([name, call]) => {
        const run = call as (...args: unknown[]) => Promise<unknown>;
        return [name, (...args: unknown[]) => this.hook(`pear.${name}`, args, () => run(...args))];
      }),
    );
    const enqueueAll: C["enqueueAll"] = async (lane, bodies) => {
      this.alive();
      await ctx.enqueueAll(lane, bodies);
    };
    const enqueue: C["enqueue"] = async (lane, body) => {
      this.alive();
      await ctx.enqueue(lane, body);
    };
    // A tick that died gives no lease back.
    const state = Object.fromEntries(
      Object.entries(ctx.state).map(([name, call]) => {
        const run = call as (...args: unknown[]) => Promise<unknown>;
        const alive = async (...args: unknown[]) => {
          this.alive();
          return run(...args);
        };
        return [name, alive];
      }),
    );
    return { ...ctx, pear, enqueue, enqueueAll, state } as C;
  }

  revive(): void {
    this.dead = false;
    this.before = () => {};
    this.crashAfter = () => false;
  }

  /** Requests through the member's connection. */
  private source(name: string): SourceFetch {
    const as = email(this.signedInAs.get(name) ?? name);
    const own = (this.elsewhere.get(name) ?? this.sf).source(as);
    return async (path, init) => {
      if (this.refusal) throw this.refusal;
      if (this.signedOut.has(name)) throw new ConnectionUnavailable("not active");
      const t = this.trouble.get(name);
      if (t?.match.test(path)) {
        this.troubled.push(`${name} ${path}`);
        const body = JSON.stringify([{ errorCode: t.code, message: "by the test" }]);
        return new Response(body, { status: t.status, headers: t.headers });
      }
      return own(path, init);
    };
  }

  client(slot: number): SalesforceClient {
    const c = this.store.connections().find((x) => x.slot === slot)!;
    return new SalesforceClient(this.source(c.id.slice(2)));
  }

  run(more: Partial<Run> = {}): Run {
    return {
      ctx: this.hooked(this.h.context("content")),
      store: this.remote,
      now: () => this.clock,
      until: Infinity,
      client: (slot) => this.client(slot),
      more: () => true,
      ...more,
    };
  }

  /** Users of the org, by name; members only once connected. */
  users(...names: string[]): void {
    for (const name of names) this.sf.addUser({ name, email: email(name) });
  }

  user = (name: string): string => this.sf.userByEmail(email(name))!.id;

  connect(...names: string[]): void {
    this.live = names;
    const rows = this.store.syncConnections(names.map((n) => ({ id: `c-${n}`, member: did(n) })));
    for (const c of rows) {
      this.store.learn(c.slot, { org: this.sf.org.id, user: this.user(c.id.slice(2)) });
    }
  }

  slotOf = (name: string): number =>
    this.store.connections().find((c) => c.id === `c-${name}`)!.slot;

  slots = (): number[] => this.store.connections().map((c) => c.slot);

  /** A record these users see; its id. */
  record(object: string, fields: Record<string, unknown>, ...users: string[]): string {
    const id = this.sf.addRecord(object, fields);
    for (const u of users) this.sf.share(id, this.user(u));
    return id;
  }

  share = (id: string, name: string, on = true): void => this.sf.share(id, this.user(name), on);

  // ---- Rounds ---------------------------------------------------------------

  /** Exactly these members share a connection, oldest first. The connector is not told. */
  shared(...names: string[]): void {
    this.live = names;
  }

  /** Steps until nothing is left that can be done now. */
  async steps(run = this.run()): Promise<void> {
    for (let i = 0; !(await roundStep(run, 2)); i++) if (i > 500) throw new Error("never ends");
  }

  /** What ticks do until nothing is owed, without beginning a round. */
  async settle(run?: Run): Promise<void> {
    for (let i = 0; i < 12; i++) {
      await refreshConnections(this.run(), this.sources);
      await this.steps(run);
      await this.drain();
      const { progress } = this.store;
      if (this.store.owedPlacings().length === 0 && progress.lossesToPlace().length === 0) return;
      this.clock += 60_000;
    }
    throw new Error("does not settle");
  }

  async round(run?: Run): Promise<void> {
    await refreshConnections(this.run(), this.sources);
    this.store.progress.beginRound();
    await this.settle(run);
  }

  /** As if a round had just ended and all is known of the connections: a tick asks nothing. */
  calm(): void {
    this.sql.exec("DELETE FROM sf_links");
    for (const name of this.live) {
      this.sql.exec(
        "INSERT INTO sf_links (slot, account, known) VALUES (?, ?, 1)",
        this.slotOf(name),
        email(name),
      );
    }
    const { state } = this.h;
    state.clearRestage(
      state.addIdentities(Object.fromEntries(this.live.map((n) => [this.user(n), did(n)]))),
    );
    this.store.progress.setOrgName(this.sf.org.id, this.sf.org);
    const account = { name: "Account", label: "Account", custom: false, queryable: true };
    this.store.schedule.saveList([account]);
    this.store.progress.beginRound();
    this.sql.exec("UPDATE sf_listings SET ask = 0, state = 'done'");
    this.sql.exec("UPDATE sf_placings SET fresh = NULL");
    this.store.progress.endRound();
    this.store.edits.beginPoll();
    this.sql.exec("UPDATE sf_polls SET open = 0");
  }

  /** One tick, and all messages after it, some time later. What it threw, if anything. */
  async tick(later = 0): Promise<Error | undefined> {
    this.clock += later;
    const ctx = this.hooked(this.h.context("content"));
    const err = await this.connector.handleContent(ctx, { t: "tick" }).then(
      () => undefined,
      (e: unknown) => e as Error,
    );
    await this.drain();
    return err;
  }

  // ---- What rounds and polling do, by hand ---------------------------------

  /** What the connection sees of the object now; false when nothing. */
  async refresh(slot: number, object: string): Promise<boolean> {
    const d = (await this.client(slot).describe([object]))[object]!;
    if (d instanceof Error && !noAccess(d)) throw d;
    const view = d instanceof Error ? undefined : await viewOf(d);
    this.store.setView(slot, object, view ?? null, d instanceof Error ? undefined : d);
    return view !== undefined;
  }

  private async rows(slot: number, part: Part): Promise<Listed[]> {
    const [answer] = await this.client(slot).run([part]);
    if (!answer || !("rows" in answer)) throw (answer as { error: Error }).error;
    return answer.rows;
  }

  /** The connection lists the object to its end. */
  async list(slot: number, object: string): Promise<void> {
    if (!(await this.refresh(slot, object))) return;
    this.store.page(slot, object, {}, await this.rows(slot, { kind: "list", object }));
  }

  async listAll(object: string): Promise<void> {
    for (const slot of this.slots()) await this.list(slot, object);
    this.store.gains(object);
  }

  /** Asks every connection about the records that wait to be checked. */
  async ask(object: string): Promise<void> {
    const ids = this.store.toCheck(object, 400).map((r) => r.id);
    if (ids.length === 0) return;
    for (const slot of this.slots()) {
      if (!(await this.refresh(slot, object))) continue;
      const rows = await this.rows(slot, { kind: "among", object, ids });
      this.store.answered(slot, object, ids, rows);
    }
  }

  /** Every message runs, after those a lost one would have sent. */
  async drain(): Promise<void> {
    const keys = this.store.toApply(1000);
    if (keys.length) this.h.enqueue("access", { t: "apply", keys });
    await this.h.drain();
  }

  // ---- What the members read -----------------------------------------------

  /** Every copy of a record or object record in pear. */
  copies(): { key: string; readers: Did[]; rkey: string; value: Record<string, unknown> }[] {
    return [...this.h.pear.spaces].flatMap(([uri, s]) =>
      [...s.records.values()].map(({ rkey, value }) => ({
        key: s.skey,
        readers: this.h.pear.effectiveReaders(uri),
        rkey,
        value,
      })),
    );
  }

  /** The values the member reads under this key. */
  reads = (name: string, rkey: string): Record<string, unknown>[] =>
    this.copies()
      .filter((c) => c.rkey === rkey && c.readers.includes(did(name)))
      .map((c) => c.value);

  uri = (key: string): string => spaceOf(GROUP, key);
}
