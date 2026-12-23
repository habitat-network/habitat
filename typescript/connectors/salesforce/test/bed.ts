// A connector over a FakeSalesforce and the testkit's FakePear, for tests of placing. Rounds and
// polling are not used: list, ask and refresh do by hand what they do. Every call to pear and every
// store call that changes something goes past `hooks`, which can log it, refuse it, or crash there.

import type { Connector, Did, GroupContext } from "@habitat-network/connector-sdk";
import { Harness, memorySql, type HarnessOptions } from "@habitat-network/connector-testkit";

import { createSalesforceConnector, type SalesforceBody } from "../src/handlers.ts";
import { viewOf } from "../src/objects.ts";
import { spaceOf, type Run } from "../src/run.ts";
import { noAccess, SalesforceClient, type Listed, type Part } from "../src/source.ts";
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
  ...(["silent", "current", "ready"] as const),
]);

export class Crash extends Error {}

export class Bed {
  readonly sf = new FakeSalesforce();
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
  clock = 1_000_000;
  /** Members with a connection, by name, oldest first. */
  private live: string[] = [];
  readonly connector: Connector<SalesforceBody>;

  constructor(opts: HarnessOptions = {}) {
    this.connector = createSalesforceConnector({
      store: () => this.remote,
      sources: () => ({
        connections: async () => [],
        fetch: (connection) => this.sf.source(email(connection.replace(/^c-/, ""))),
      }),
    });
    const { handleAccess, handleContent } = this.connector;
    this.h = new Harness<SalesforceBody>(
      {
        handleContent: (ctx, body) => handleContent(this.hooked(ctx), body),
        handleAccess: (ctx, body) => handleAccess(this.hooked(ctx), body),
      },
      {
        sql: this.sql,
        group: GROUP,
        // Whoever has a connection, now or before: the store decides who of them reads.
        allowedReaders: () => [...this.sf.users.values()].map((u) => did(u.name)),
        ...opts,
      },
    );
    this.store = new SalesforceStore(this.sql, this.h.state, () => this.clock);
    this.store.setOrg(this.sf.org.id);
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
    this.log.push(what);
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
    return { ...ctx, pear, enqueueAll } as C;
  }

  revive(): void {
    this.dead = false;
    this.before = () => {};
    this.crashAfter = () => false;
  }

  client(slot: number): SalesforceClient {
    const c = this.store.connections().find((x) => x.slot === slot)!;
    return new SalesforceClient(this.sf.source(email(c.id.slice(2))));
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

  // ---- What rounds and polling will do -------------------------------------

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
