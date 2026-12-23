// Random histories of rounds: the World of placing, but what the connector reads it reads by
// refreshConnections and roundStep, some steps a tick. Listings fail part way, or are told that
// their place is not known any more; connections are refused for a tick, end, and come back; the
// org's calls run out; pear says that no connection may be used; hours pass, so that readers grow
// old. Only the questions about edited records are asked by hand, as polling will.
//
// Beside what World checks: a member loses a record only if Salesforce no longer shows it to them,
// or their connection or its view ended; and nobody reads anything 24 hours after they last listed
// it all, pauses aside. After some quiet rounds everybody reads exactly what Salesforce shows them,
// and a further round moves nothing.

import { expect, it } from "vitest";

import { ConnectionUnavailable, PearError } from "@habitat-network/connector-sdk";

import { bits } from "../src/bits.ts";
import { refreshConnections, roundStep, type Run } from "../src/index.ts";
import "./quiet.ts";
import { lateKey, NAMES, namesOf, OPP, World } from "./world.ts";

// More of them: BLOCKS=60 SEEDS=10 npx vitest run test/rounds-random
const BLOCKS = Number(process.env.BLOCKS ?? 3);
const SEEDS = Number(process.env.SEEDS ?? 4);
const FIRST = Number(process.env.FIRST ?? 0);
/**
 * Seeds that found something: object records that failed alone were not tried again; the other two,
 * what noteLate excuses here, the first after the connection ended.
 */
const FOUND = [23, 24, 266];
const STEPS = 25;
const HOUR = 3_600_000;

class Rounds extends World {
  /** The time without pauses. */
  private active = 0;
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
    const { store } = bed;
    const { progress } = store;
    const { page } = store;
    const { viewLost, viewChanged, described, ended } = progress;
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

  private pass(ms: number): void {
    this.bed.clock += ms;
    if (this.bed.store.progress.paused().length === 0) this.active += ms;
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
    else bed.refusal = new PearError(403, "NotAuthorized");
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

  /** A run in which Salesforce does not stand still, nor do calls last for ever. */
  private limitedRun(): Run {
    const { r, bed } = this;
    let calls = r.chance(0.2) ? r.below(5) : Infinity;
    return bed.run({
      client: (slot) => {
        calls--;
        if (r.chance(0.05)) this.change();
        return this.client(slot);
      },
      more: () => calls > 0,
      batch: 1 + r.below(3),
    });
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

  /** The connections that can be asked are asked about edited records. */
  private async poll(): Promise<void> {
    const { bed } = this;
    const ids = bed.store.toCheck(OPP, 400).map((x) => x.id);
    if (ids.length === 0) return;
    for (const slot of this.viewers()) {
      const { pageSize } = bed.sf;
      // Only listings are to come in small pages.
      bed.sf.pageSize = 2000;
      const run = bed.client(slot).run([{ kind: "among", object: OPP, ids }]);
      const [answer] = await run.finally(() => void (bed.sf.pageSize = pageSize));
      if (answer && "rows" in answer) bed.store.answered(slot, OPP, ids, answer.rows);
      else throw (answer as { error: Error }).error;
    }
  }

  override async step(at: string): Promise<void> {
    const { r, bed } = this;
    if (r.chance(0.1)) {
      const name = r.pick(NAMES);
      const there = this.connected.includes(name);
      this.connected = there
        ? this.connected.filter((n) => n !== name)
        : [...this.connected, name];
      bed.shared(...this.connected);
    }
    for (let n = r.below(3); n > 0; n--) this.change();
    for (const name of bed.signedOut) if (r.chance(0.4)) bed.signedOut.delete(name);
    if (r.chance(0.5)) bed.refusal = undefined;
    if (r.chance(0.4)) this.upset();
    this.ail();
    this.pass(r.chance(0.1) ? r.below(12) * HOUR : r.below(90) * 60_000);

    this.interrupted.clear();
    for (const [slot, all] of this.fields) this.fields.set(slot, all.slice(0, 1));
    const before = this.targets();
    const viewers = this.viewers();
    this.members = new Map(
      bed.store.connections().map((c) => [c.slot, c.member.replace("did:plc:", "")]),
    );
    this.visible = new Map(viewers.map((slot) => [slot, this.seenBy(slot)]));
    const ok = await this.risk(() => this.tick(this.limitedRun(), 1 + r.below(8)), at);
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

  /** Nothing changes or fails any more, and rounds go on. */
  override async quiet(at: string): Promise<void> {
    const { bed } = this;
    this.sick = this.refusing = this.bad = undefined;
    this.arm();
    (bed.sf as unknown as { faults: unknown[] }).faults.length = 0;
    bed.signedOut.clear();
    // One is still shared, but cannot be used: they are to read nothing.
    const out = this.r.chance(0.3) ? this.r.pick(NAMES) : undefined;
    if (out) bed.signedOut.add(out);
    this.connected = this.connected.filter((name) => name !== out);
    bed.refusal = undefined;
    await this.rest(at);
    this.findLost();
    let moved: string[] = [];
    // As many hours as a copy that failed may wait.
    for (let i = 0; i < 6; i++) {
      this.pass(5 * HOUR);
      const from = bed.log.length;
      await this.beside(() => this.wholeRound(at), at);
      await this.rest(at);
      this.check(`${at}, quiet ${i}`);
      this.checkAge(`${at}, quiet ${i}`);
      moved = bed.log.slice(from).filter((what) => /^pear\.(create|put|delete)\w*$/.test(what));
    }
    const { progress } = bed.store;
    expect(moved, `${at}: a quiet round moves nothing`).toEqual([]);
    expect(progress.round()!.finishedAt, `${at}: the round ends`).toBeDefined();
    expect([progress.listingErrors(), progress.placingErrors()], at).toEqual([[], []]);
    expect(progress.paused(), at).toEqual([]);
    expect(bed.store.owedPlacings(), at).toEqual([]);
    expect(bed.store.lots(OPP, "changed"), at).toEqual([]);
  }

  private async wholeRound(at: string): Promise<void> {
    const { bed } = this;
    await refreshConnections(bed.run(), bed.sources);
    bed.store.progress.beginRound();
    for (let i = 0; i < 4; i++) {
      for (let n = 0; !(await roundStep(bed.run(), 2)); n++) {
        if (n > 200) throw new Error(`${at}: a round without end`);
      }
      await this.poll();
      // Edited records are placed by the poll.
      if (bed.store.lots(OPP, "changed").length > 0) bed.store.beginPlacing(OPP, true);
      this.pass(60_000);
      // Readers are applied meanwhile.
      const keys = bed.store.toApply(1000);
      if (keys.length) bed.h.enqueue("access", { t: "apply", keys });
      for (let n = 0; n < 200 && bed.store.toApply(1).length > 0; n++) {
        await bed.remote.org();
      }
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
