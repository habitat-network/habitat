// Random histories of rounds: the World of placing, but with the connector's own ticks, or a few
// steps of one. Listings fail part way, or are told that
// their place is not known any more; connections are refused for a tick, end, and come back; the
// org's calls run out; pear says that no connection may be used; hours pass, so that readers grow
// old. Only the questions about edited records are asked by hand, as polling will.
//
// Some faults last for days: a connection that is told to wait or fails, one to another org too, an
// outage of pear, and ticks that do not come.
//
// Beside what World checks: a member loses a record only if Salesforce no longer shows it to them,
// or their connection or its view ended; nobody reads anything 24 hours after they last listed it
// all, on our clock; and that stands still only for all of the org. After some quiet days everybody
// whose connection works reads exactly what Salesforce shows them, whatever the others' does.

import { expect, it } from "vitest";

import { ConnectionUnavailable, PearError } from "@habitat-network/connector-sdk";

import { bits } from "../src/bits.ts";
import { refreshConnections, roundStep, type Run } from "../src/index.ts";
import "./quiet.ts";
import { did } from "./bed.ts";
import { SalesforceClient } from "../src/source.ts";
import { FakeSalesforce } from "../src/testing/fake-salesforce.ts";
import { lateKey, NAMES, namesOf, OPP, World } from "./world.ts";

// More of them: BLOCKS=60 SEEDS=10 npx vitest run test/rounds-random
const BLOCKS = Number(process.env.BLOCKS ?? 3);
const SEEDS = Number(process.env.SEEDS ?? 4);
const FIRST = Number(process.env.FIRST ?? 0);
/** Found something: a connection that was told to wait and then refused still held our clock. */
const FOUND = [131];
const STEPS = 25;
const HOUR = 3_600_000;

/** Has a connection to another org. */
const OTHER = "eve";

class Rounds extends World {
  /** Our clock, as it should be: the time while there were ticks, without the pauses. */
  private active = 0;
  private counted = 0;
  private readonly pauses = new Set<string>();
  /** Members whose connection was told to wait when it was last asked. */
  private readonly waits = new Set<string>();
  /** Whether one in five calls takes a while, and Salesforce changes in between. */
  private isBusy = true;
  /** By slot: when it last listed all, or first saw the object. */
  private readonly completed = new Map<number, number>();
  /** By slot: what Salesforce showed all through the step. */
  private visible?: Map<number, Set<string>>;
  /** By slot: whose it was when the step began. */
  private members = new Map<number, string>();
  /** Slots whose connection ended during the step, or whose last listing was too old. */
  private readonly interrupted = new Set<number>();

  /** By slot: the fields that Salesforce named when last asked, and before that in this step. */
  private readonly fields = new Map<number, string[][]>();

  constructor(seed: number) {
    super(seed);
    const { bed, r } = this;
    bed.sf.pageSize = 1 + r.below(3);
    if (r.chance(0.3)) {
      const other = new FakeSalesforce();
      other.org.id = "00D000000000009AAA";
      other.addUser({ name: OTHER, email: `${OTHER}@example.com` });
      bed.elsewhere.set(OTHER, other);
    }
    this.share();
    this.counted = bed.clock;
    const { fetch } = bed.sources;
    bed.sources.fetch = (id) => {
      const name = id.slice(2);
      return (path, init) => this.request(name, path, () => fetch(id)(path, init), init?.body);
    };
    const { store } = bed;
    const { progress } = store;
    const { page } = store;
    const { viewLost, viewChanged, described, ended, pause, resume, syncLinks } = progress;
    progress.syncLinks = (live) => {
      this.count();
      return syncLinks.call(progress, live);
    };
    progress.pause = (reason) => {
      this.count();
      this.pauses.add(reason);
      pause.call(progress, reason);
    };
    progress.resume = (reason) => {
      if (this.pauses.has(reason)) this.count();
      this.pauses.delete(reason);
      resume.call(progress, reason);
    };
    progress.described = (slot, object, view, d) => {
      if (view) this.fields.set(slot, [view.fields, ...(this.fields.get(slot) ?? [])]);
      described.call(progress, slot, object, view, d);
    };
    store.page = (slot, object, range, rows) => {
      if (range.to === undefined) this.completed.set(slot, this.active);
      return page.call(store, slot, object, range, rows);
    };
    progress.viewLost = (object, slot) => {
      const from = this.completed.get(slot) ?? -Infinity;
      if (this.active - from >= 24 * HOUR) this.interrupted.add(slot);
      viewLost.call(progress, object, slot);
    };
    progress.ended = (slot) => {
      this.interrupted.add(slot);
      ended.call(progress, slot);
    };
    progress.viewChanged = (object, slot, isNew) => {
      if (isNew) this.completed.set(slot, this.active);
      viewChanged.call(progress, object, slot, isNew);
    };
  }

  protected override remember(): void {
    super.remember();
    for (const [slot, ids] of this.visible ?? []) {
      const now = this.seenBy(slot);
      for (const id of ids) if (!now.has(id)) ids.delete(id);
    }
  }

  /**
   * A field that was hidden from a member after their last describe is still copied for them, also
   * in records they first list or that change after that: what a describe says holds until the next,
   * as what a listing says does. Excused only for a version of a record that Salesforce did show
   * them, and for the fields that it named to them when last asked.
   */
  protected override noteLate(): void {
    const slots = new Map(this.bed.store.connections().map((c) => [c.member, c.slot]));
    // Also for one whose connection ended since, until pear has taken it from them.
    const still = new Set<string>();
    for (const { readers, rkey, value } of this.bed.copies()) {
      if (rkey === OPP || !value.SystemModstamp) continue;
      const names = namesOf(value);
      for (const reader of readers) {
        if (this.late.has(lateKey(reader, rkey, value))) still.add(lateKey(reader, rkey, value));
        if (this.wasShown(reader, rkey, value)) continue;
        if (!this.shown.has(`${reader} ${rkey} ${value.SystemModstamp}`)) continue;
        const known = this.fields.get(slots.get(reader) ?? -1) ?? [];
        if (!known.some((fields) => names.every((name) => fields.includes(name)))) continue;
        still.add(lateKey(reader, rkey, value));
      }
    }
    super.noteLate();
    for (const key of still) this.late.add(key);
  }

  private seenBy(slot: number): Set<string> {
    const name = this.members.get(slot);
    return new Set(name ? this.sees(name).map((x) => x.id) : []);
  }

  protected override isExpected(err: unknown): boolean {
    return super.isExpected(err) || err instanceof ConnectionUnavailable;
  }

  /** Of the time since the last one, an hour at most: longer, nobody ticked, or pear was away. */
  private count(): void {
    if (this.pauses.size === 0) this.active += Math.min(this.bed.clock - this.counted, HOUR);
    this.counted = this.bed.clock;
  }

  private share(): void {
    const others = this.bed.elsewhere.has(OTHER) ? [OTHER] : [];
    this.bed.shared(...this.connected, ...others);
  }

  /** A request of the connector's own ticks, as things are for this member. */
  private async request(
    name: string,
    path: string,
    send: () => Promise<Response>,
    body: unknown,
  ): Promise<Response> {
    const { bed, bad, r } = this;
    if (this.isBusy && r.chance(0.2)) bed.clock += r.below(40_000);
    if (this.isBusy && r.chance(0.05)) this.change();
    const asked = typeof body === "string" ? JSON.parse(body) : undefined;
    const parts = (asked?.compositeRequest ?? []) as { url: string; body?: { ids?: string[] } }[];
    const isDescribe = parts.some((p) => p.url.endsWith("/describe"));
    if (parts.length > 0 && name === this.unusable) throw new ConnectionUnavailable("by the test");
    if (parts.length > 0 && name === this.sick?.name && (this.sick.silent || !isDescribe)) {
      this.waits.delete(name);
      return new Response("[]", { status: 500 });
    }
    const res = await send();
    const text = await res.text();
    if (res.status === 429 || res.status === 503 || text.includes("REQUEST_LIMIT_EXCEEDED")) {
      this.waits.add(name);
    } else {
      this.waits.delete(name);
    }
    const { status, headers } = res;
    if (bad?.how !== "fetch" || !parts.some((p) => p.body?.ids?.includes(bad.id))) {
      return new Response(text, { status, headers });
    }
    const answer = JSON.parse(text) as { compositeResponse?: Record<string, unknown>[] };
    answer.compositeResponse?.forEach((part, i) => {
      if (!parts[i]!.body?.ids?.includes(bad.id)) return;
      Object.assign(part, { httpStatusCode: 500, body: [] });
    });
    return new Response(JSON.stringify(answer), { status, headers });
  }

  /** Something that lasts for days begins. */
  private hinder(name: string): void {
    const { r, bed } = this;
    const [status, code] = r.pick<[number, string]>([
      [403, "REQUEST_LIMIT_EXCEEDED"],
      [429, "TOO_MANY"],
      [503, "SERVER_UNAVAILABLE"],
      [500, "UNKNOWN_EXCEPTION"],
    ]);
    const after = r.pick([undefined, "0", "100", "99999999999"]);
    bed.trouble.set(name, {
      status,
      code,
      match: r.pick([/./, /composite/]),
      ...(after ? { headers: { "retry-after": after } } : {}),
    });
  }

  /** What Salesforce or pear answers in the place of something, once or for some steps. */
  private upset(): void {
    const { r, bed } = this;
    const name = r.pick(NAMES);
    const fail = (match: string | RegExp, status: number, errorCode: string) =>
      bed.sf.failNext(bed.user(name), match, status, [{ errorCode, message: "by the test" }]);
    const page = r.pick([/ORDER BY Id/, /Id > .* ORDER BY Id/]);
    const kind = r.below(9);
    if (kind < 2) fail(page, 500, "UNKNOWN_EXCEPTION");
    else if (kind < 3) fail(page, 400, "INVALID_QUERY_LOCATOR");
    else if (kind < 4) fail(page, 400, "INVALID_TYPE");
    else if (kind < 5) fail("/describe", r.pick([500, 503]), "SERVER_UNAVAILABLE");
    else if (kind < 6) fail("POST", 401, "INVALID_SESSION_ID");
    else if (kind < 7) fail("POST", 403, "REQUEST_LIMIT_EXCEEDED");
    else if (kind < 8) bed.signedOut.add(name);
    else if (r.chance(0.5)) bed.refusal = new PearError(403, "NotAuthorized");
    else bed.refusal = new PearError(500, "InternalServerError");
  }

  private targets(): Map<string, string> {
    const rows = this.bed.sql.exec<{ id: string; target: string }>(
      "SELECT id, target FROM sf_records WHERE object = ?",
      OPP,
    );
    return new Map(rows.map((row) => [row.id, row.target]));
  }

  private viewers(): number[] {
    return this.bed.store.views(OPP).flatMap((v) => bits.slots(v.slots));
  }

  /** A run whose calls do not last for ever. */
  private limitedRun(): Run {
    const { r, bed } = this;
    let calls = r.chance(0.2) ? r.below(5) : Infinity;
    return bed.run({
      client: (slot) => {
        calls--;
        const { id } = bed.store.connections().find((c) => c.slot === slot)!;
        return new SalesforceClient(bed.sources.fetch(id));
      },
      more: () => calls > 0,
      batch: 1 + r.below(3),
    });
  }

  private async ownTick(): Promise<void> {
    const ctx = this.bed.hooked(this.bed.h.context("content"));
    await this.bed.connector.handleContent(ctx, { t: "tick" });
  }

  private async tick(run: Run, steps: number): Promise<void> {
    const { bed, r } = this;
    const { progress } = bed.store;
    await refreshConnections(run, bed.sources);
    const round = progress.round();
    if (!round || (round.finishedAt !== undefined && r.chance(0.6))) progress.beginRound();
    for (let over = false; !over && steps > 0; steps--) {
      over = await roundStep(run, 1 + r.below(3));
    }
  }

  /** The connections are asked about edited records; for one that fails for good, `out` answers. */
  private async poll(out: string[] = []): Promise<void> {
    const { bed } = this;
    const ids = bed.store.toCheck(OPP, 400).map((x) => x.id);
    if (ids.length === 0) return;
    for (const slot of this.viewers()) {
      if (out.includes(this.nameOf(slot))) {
        bed.store.answered(slot, OPP, ids, []);
        continue;
      }
      const { pageSize } = bed.sf;
      // Only listings are to come in small pages.
      bed.sf.pageSize = 2000;
      const run = bed.client(slot).run([{ kind: "among", object: OPP, ids }]);
      // Who fails is asked next time.
      const [answer] = await run.catch(() => []);
      bed.sf.pageSize = pageSize;
      if (answer && "rows" in answer) bed.store.answered(slot, OPP, ids, answer.rows);
    }
  }

  private nameOf(slot: number): string {
    const c = this.bed.store.connections().find((x) => x.slot === slot);
    return c?.member.replace("did:plc:", "") ?? "";
  }

  override async step(at: string): Promise<void> {
    const { r, bed } = this;
    if (r.chance(0.1)) {
      const name = r.pick(NAMES);
      const there = this.connected.includes(name);
      this.connected = there
        ? this.connected.filter((n) => n !== name)
        : [...this.connected, name];
      this.share();
    }
    if (r.chance(0.12)) this.hinder(r.pick([...NAMES, OTHER]));
    // All at once: the org's limit.
    if (r.chance(0.03)) {
      this.hinder("anna");
      for (const name of NAMES) bed.trouble.set(name, bed.trouble.get("anna")!);
    }
    for (const name of bed.trouble.keys()) if (r.chance(0.12)) bed.trouble.delete(name);
    for (let n = r.below(3); n > 0; n--) this.change();
    for (const name of bed.signedOut) if (r.chance(0.4)) bed.signedOut.delete(name);
    if (r.chance(0.3)) bed.refusal = undefined;
    if (r.chance(0.4)) this.upset();
    this.ail();
    // Now and then no tick comes for a day or more.
    bed.clock += r.chance(0.1) ? r.below(40) * HOUR : r.below(90) * 60_000;

    this.interrupted.clear();
    for (const [slot, all] of this.fields) this.fields.set(slot, all.slice(0, 1));
    const before = this.targets();
    const viewers = this.viewers();
    this.members = new Map(
      bed.store.connections().map((c) => [c.slot, c.member.replace("did:plc:", "")]),
    );
    this.visible = new Map(viewers.map((slot) => [slot, this.seenBy(slot)]));
    const isOwn = r.chance(0.7);
    const work = isOwn
      ? () => this.ownTick()
      : () => this.tick(this.limitedRun(), 1 + r.below(8));
    const ok = await this.risk(work, at);
    if (isOwn) this.checkPause(at);
    if (ok) await this.rest(at);
    this.checkNothingTaken(before, viewers, at);
    if (ok) this.checkAge(at);
    if (r.chance(0.5)) await this.risk(() => this.poll(), at);
    this.visible = undefined;
    this.gone.clear();
    this.check(at);
  }

  /** Whoever should read a record still should, if Salesforce showed it to them all the while. */
  private checkNothingTaken(before: Map<string, string>, viewers: number[], at: string): void {
    const now = this.targets();
    for (const slot of viewers) {
      if (this.interrupted.has(slot) || !this.connected.includes(this.members.get(slot)!)) continue;
      for (const id of this.visible!.get(slot)!) {
        if (!bits.has(before.get(id) ?? "", slot) || bits.has(now.get(id) ?? "", slot)) continue;
        throw new Error(`${at}: slot ${slot} lost ${id}, which Salesforce shows them`);
      }
    }
  }

  /** Our clock stands still for a limit only when everyone who can be asked was told to wait. */
  private checkPause(at: string): void {
    if (!this.bed.store.progress.paused().includes("limit")) return;
    const known = new Set(
      this.bed.sql.exec<{ slot: number }>("SELECT slot FROM sf_links WHERE known = 1").map((l) => l.slot),
    );
    for (const { slot, counts } of this.bed.store.connections()) {
      if (!counts || !known.has(slot) || this.waits.has(this.nameOf(slot))) continue;
      throw new Error(`${at}: a pause, though ${this.nameOf(slot)} was not told to wait`);
    }
  }

  /** Nobody reads by a listing that is 24 hours old. */
  private checkAge(at: string): void {
    const slots = new Map(this.bed.store.connections().map((c) => [c.member, c.slot]));
    for (const { readers, key, rkey } of this.bed.copies()) {
      if (key === "self") continue;
      for (const reader of readers) {
        const from = this.completed.get(slots.get(reader) ?? -1);
        if (from !== undefined && this.active - from < 24 * HOUR) continue;
        throw new Error(`${at}: ${reader} reads ${rkey} by a listing of ${from}`);
      }
    }
  }

  /** Nothing changes any more, and ticks go on. Only what is wrong with some may stay so. */
  override async quiet(at: string): Promise<void> {
    const { bed, r } = this;
    this.sick = this.refusing = this.bad = undefined;
    this.isBusy = false;
    this.arm();
    (bed.sf as unknown as { faults: unknown[] }).faults.length = 0;
    bed.signedOut.clear();
    bed.trouble.clear();
    bed.refusal = undefined;
    // These are still shared, but do not work: they are to read nothing in the end.
    const out = r.chance(0.6) ? NAMES.filter(() => r.chance(0.3)) : [];
    if (this.connected.some((name) => !out.includes(name))) {
      for (const name of out) {
        if (r.chance(0.3)) bed.signedOut.add(name);
        else this.hinder(name);
      }
      this.connected = this.connected.filter((name) => !out.includes(name));
    } else {
      out.length = 0;
    }
    if (r.chance(0.5)) this.hinder(OTHER);
    await this.rest(at);
    this.findLost();
    const isPlain = this.everBad.size === 0 && bed.store.leftOut(OPP).length === 0;
    let from = 0;
    // As many hours as a copy that failed may wait.
    for (let hour = 1; hour <= 30; hour++) {
      bed.clock += HOUR;
      if (hour === 26) from = bed.log.length;
      // Only to take less time.
      if (hour === 5) bed.sf.pageSize = 2000;
      await this.beside(() => this.ownTick(), `${at}, hour ${hour}`);
      await this.rest(at);
      await this.poll(out);
      this.check(`${at}, hour ${hour}`);
      this.checkAge(`${at}, hour ${hour}`);
      if (hour === 4 && isPlain) this.checkWorking(`${at}, soon`);
    }
    const moved = bed.log.slice(from).filter((what) => /^pear\.(create|put|delete)\w*$/.test(what));
    const { progress } = bed.store;
    expect(moved, `${at}: a quiet round moves nothing`).toEqual([]);
    expect(progress.round()!.finishedAt, `${at}: the round ends`).toBeDefined();
    const errors = progress.listingErrors().filter((e) => !out.includes(this.nameOf(e.slot)));
    expect([errors, progress.placingErrors()], at).toEqual([[], []]);
    expect(progress.paused(), at).toEqual([]);
    expect(bed.store.owedPlacings(), at).toEqual([]);
    expect(bed.store.lots(OPP, "changed"), at).toEqual([]);
  }

  /** Those whose connection works read what Salesforce shows them. */
  private checkWorking(at: string): void {
    const copies = this.bed.copies();
    for (const name of this.connected) {
      const wanted = this.sees(name).map((x) => `${x.id} ${x.fields.SystemModstamp}`);
      const reads = copies
        .filter((c) => c.readers.includes(did(name)) && c.rkey !== OPP && c.key !== "self")
        .map((c) => `${c.rkey} ${c.value.SystemModstamp}`);
      expect(reads.sort(), `${at}: ${name}`).toEqual(wanted.sort());
    }
  }
}

it.each(Array.from({ length: BLOCKS }, (_, i) => i))(
  "shows nobody what Salesforce never did, and after quiet rounds all it does (block %i)",
  { timeout: 20_000 },
  async (block) => {
    const seeds = Array.from({ length: SEEDS }, (_, i) => FIRST + block * SEEDS + i);
    for (const seed of block === 0 ? [...FOUND, ...seeds] : seeds) {
      const world = new Rounds(seed);
      for (let n = 0; n < STEPS; n++) await world.step(`seed ${seed}, step ${n}`);
      await world.quiet(`seed ${seed}`);
      world.checkAll(`seed ${seed}`);
    }
  },
);
