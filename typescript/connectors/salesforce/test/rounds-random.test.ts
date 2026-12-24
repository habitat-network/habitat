// Random histories of rounds and polls: the World of placing, but with the connector's own ticks, or a
// few steps of one, in any order. Salesforce has the connector's clock, and stamps of whole seconds;
// it is changed also while it is asked. Answers come a second time, late. Listings fail part way, or
// are told that their place is not known any more; connections are refused for a tick, end, and come
// back; a field is hidden from everyone, shown to all, and hidden from one again while the others
// are still asked; the org's calls run out; pear says that no connection may be used; hours pass, so
// that readers grow old.
//
// Some faults last for days: a connection that is told to wait or fails, one to another org too, an
// outage of pear, and ticks that do not come.
//
// The ticks are the schedule's: whole ones, that may make a few calls only, or have a few seconds, or
// find that the org has used its calls, and so stop anywhere; the cron's, or one that another tick
// queued, which may come late, twice, or never; and sometimes two at once.
//
// Beside what World checks: a member loses a record only if Salesforce no longer shows it to them,
// or their connection or its view ended, or did not answer when it was asked about the record, but
// others did; an edit that a poll saw is soon read by everyone whom Salesforce shows it and whose
// connection works, and by nobody else, without a round; nobody reads anything 24 hours after they
// last listed it all, on our clock; and that stands still only for all of the org. After some quiet
// days everybody whose connection works reads exactly what Salesforce shows them, whatever the
// others' does.

import { expect, it } from "vitest";

import { ConnectionUnavailable, PearError } from "@habitat-network/connector-sdk";

import { bits } from "../src/bits.ts";
import { refreshConnections } from "../src/connections.ts";
import type { SalesforceBody } from "../src/handlers.ts";
import { checkStep, pollStep } from "../src/poll.ts";
import { roundStep } from "../src/rounds.ts";
import type { Run } from "../src/run.ts";
import "./quiet.ts";
import { did } from "./bed.ts";
import { SalesforceClient, type Listed } from "../src/source.ts";
import { FakeSalesforce } from "../src/testing/fake-salesforce.ts";
import { HIDEABLE, lateKey, NAMES, namesOf, OPP, random, versionOf, World } from "./world.ts";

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
  /** By member, record and version: the fields that Salesforce named when it was asked for both. */
  private readonly checked = new Map<string, string[]>();
  /** "<slot> <record>", for those who did not answer in this step when asked about the record. */
  private readonly givenUp = new Set<string>();
  /** Answers that come again, late. */
  private readonly again: (() => void)[] = [];
  /** How many of those changed anything. */
  private twice = 0;
  /** By slot: when it last failed, or answered a check, by the count of questions. */
  private readonly failedAt = new Map<number, number>();
  private readonly answeredAt = new Map<number, number>();
  /** How often a record was taken from someone though nobody had answered after they failed. */
  private unproven = 0;
  /** The field that is hidden from everyone, or was and is shown to all since this step began. */
  private swing?: { field: string; shown: boolean };
  /** What polls found, as "<record> <stamp>". */
  private readonly polled = new Set<string>();
  /** For what the ticks may do: apart from r, so that a seed that found something stays the same. */
  private readonly s: ReturnType<typeof random>;
  /** Ticks that stopped as they had made their calls. */
  static cut = 0;
  /** Edits that a poll saw, and of which it was checked who reads them. */
  static followed = 0;

  /** With `small`, most ticks have less than they want. */
  constructor(seed: number, private readonly small = true) {
    super(seed, true);
    this.s = random(seed + 1_000_000);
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
    const { progress, edits } = store;
    const { page } = store;
    this.noteChecks();
    const { savePage } = progress;
    progress.savePage = (...args) => {
      this.comesAgain(() => savePage.apply(progress, args));
      return savePage.apply(progress, args);
    };
    const { polled } = edits;
    edits.polled = (...args) => {
      for (const x of args[3]) this.polled.add(`${x.id} ${x.stamp}`);
      polled.apply(edits, args);
    };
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
    progress.described = (slot, object, view, d, asked) => {
      if (view) this.sawFields(slot, view.fields);
      if (asked) this.comesAgain(() => described.call(progress, slot, object, view, d, asked));
      described.call(progress, slot, object, view, d, asked);
    };
    store.page = (slot, object, range, rows, at) => {
      if (range.to === undefined) this.completed.set(slot, this.active);
      return page.call(store, slot, object, range, rows, at);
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

  private sawFields(slot: number, fields: string[]): void {
    this.fields.set(slot, [fields, ...(this.fields.get(slot) ?? [])]);
  }

  private comesAgain(answer: () => void): void {
    if (this.r.chance(0.1)) this.again.push(answer);
  }

  /** One of those comes, and changes nothing of who reads or sees what, or is still to be asked. */
  private comeLate(): void {
    const { bed, again, r } = this;
    if (again.length === 0) return;
    const tables = ["sf_records", "sf_slot_views", "sf_listings"];
    const now = () => JSON.stringify(tables.map((t) => bed.sql.exec(`SELECT * FROM ${t}`)));
    const before = now();
    again.splice(r.below(again.length), 1)[0]!();
    // Not thrown here, where it would pass for a failure of Salesforce.
    if (now() !== before) this.twice++;
  }

  /** In the second of its last edit a record is edited once more, and somebody may lose it. */
  private editTwice(): void {
    const { bed, r } = this;
    const recent = this.records().filter((x) => {
      const age = bed.clock - Date.parse(String(x.fields.SystemModstamp).replace("+0000", "Z"));
      return age < 1000;
    });
    if (recent.length === 0) return;
    const x = r.pick(recent);
    if (r.chance(0.7)) bed.share(x.id, r.pick(NAMES), false);
    const n = ++this.edits;
    bed.sf.edit(x.id, versionOf(n));
    this.remember();
  }

  private hideField(field: string, name: string, on: boolean): void {
    this.bed.sf.hideField(OPP, field, this.bed.user(name), on);
    if (on) this.hidden.add(`${name} ${field}`);
    else this.hidden.delete(`${name} ${field}`);
  }

  /** Between two steps: a field is hidden from everyone, or shown to all. */
  private swingOver(): void {
    const { r, swing } = this;
    if (swing?.shown) this.swing = undefined;
    else if (swing ? r.chance(0.4) : r.chance(0.2)) {
      this.swing = { field: swing?.field ?? r.pick(HIDEABLE), shown: !!swing };
      for (const name of NAMES) this.hideField(this.swing.field, name, !swing);
      this.remember();
    }
  }

  /** Some were told that they see it now, and one of them does not any more. Then come edits. */
  private swingBack(): void {
    const { bed, r, swing } = this;
    const rows = bed.sql.exec<{ slot: number }>(
      "SELECT slot FROM sf_listings WHERE gained IS NOT NULL ORDER BY slot",
    );
    const told = rows.map((row) => this.nameOf(row.slot));
    this.hideField(swing!.field, r.pick(told.length > 0 ? told : NAMES), true);
    this.swing = undefined;
    this.remember();
    for (const x of this.records()) {
      if (r.chance(0.5)) bed.sf.edit(x.id, versionOf(++this.edits));
    }
    this.remember();
    bed.clock += 15_000;
    bed.store.edits.beginPoll();
  }

  /** Notes what the checks of edited records say. */
  private noteChecks(): void {
    const { bed } = this;
    const { store } = bed;
    const { edits } = store;
    const { checked } = edits;
    const { giveUpOn } = store;
    const { progress } = store;
    const number = () =>
      bed.sql.exec<{ value: number }>("SELECT value FROM sf_counters WHERE name = 'question'")[0]
        ?.value ?? 0;
    const { limited, putAside } = progress;
    const { checkFailed } = edits;
    progress.limited = (slot, seconds) => {
      this.failedAt.set(slot, number());
      limited.call(progress, slot, seconds);
    };
    progress.putAside = (slot) => {
      this.failedAt.set(slot, number());
      putAside.call(progress, slot);
    };
    edits.checkFailed = (slot, object) => {
      this.failedAt.set(slot, number());
      checkFailed.call(edits, slot, object);
    };
    store.giveUpOn = (object, slots, ids) => {
      for (const slot of slots) {
        for (const id of ids) {
          // Only who had not answered is given up on.
          const [x] = bed.sql.exec<{ asked: string; waits: number }>(
            "SELECT asked, flags >= 2 AS waits FROM sf_records WHERE object = ? AND id = ?",
            object,
            id,
          );
          if (!x?.waits || bits.has(x.asked, slot)) continue;
          const proof = [...this.answeredAt].some(
            ([other, no]) => !slots.includes(other) && no > (this.failedAt.get(slot) ?? 0),
          );
          if (!proof) this.unproven++;
          this.givenUp.add(`${slot} ${id}`);
          this.listings.get(slot)?.ids.delete(id);
        }
      }
      return giveUpOn.call(store, object, slots, ids);
    };
    edits.checked = (slot, object, asked, ids, rows, view, d) => {
      const answer = () => checked.call(edits, slot, object, asked, ids, rows, view, d);
      this.comesAgain(answer);
      if (!edits.isLate(object, slot, asked)) this.answeredAt.set(slot, asked.no);
      if (view && !edits.isLate(object, slot, asked)) {
        this.sawFields(slot, view.fields);
        for (const x of rows) this.checked.set(this.checkKey(slot, x), view.fields);
      }
      answer();
    };
  }

  /** Once its second is over, a stamp stands for the last version that had it. */
  private checkKey(slot: number, { id, stamp }: Listed): string {
    const of = [...this.versions].filter(([key, v]) => {
      return key.startsWith(id) && v.SystemModstamp === stamp;
    });
    return `${did(this.nameOf(slot))} ${of.at(-1)?.[0]}`;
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
   * them, and for the fields that it named to them when last asked. Not when that was with the
   * question whether they can read this version.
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
        const version = `${reader} ${rkey} ${value.Name}`;
        if (!this.shown.has(version)) continue;
        const all = this.fields.get(slots.get(reader) ?? -1) ?? [];
        // What was named before the question about this version is no excuse for it.
        const from = all.indexOf(this.checked.get(version)!);
        const known = from < 0 ? all : all.slice(0, from);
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
    if (this.isBusy && r.chance(0.3)) this.editTwice();
    if (r.chance(0.2)) this.comeLate();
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

  private async ownTick(body: SalesforceBody = { t: "tick" }): Promise<void> {
    const ctx = this.bed.hooked(this.bed.h.context("content"));
    await this.bed.connector.handleContent(ctx, body);
  }

  /** What the next ticks may do; without `small` as much as the connector lets them. */
  private setLimits(small: boolean): void {
    const { s } = this;
    const { limits, sf } = this.bed;
    const isSome = small && s.chance(0.8);
    limits.calls = isSome ? 1 + s.below(12) : undefined;
    limits.ms = isSome ? s.pick([undefined, 1000, 60_000]) : undefined;
    limits.batch = isSome ? 1 + s.below(3) : undefined;
    sf.usage.limit = isSome ? s.pick([100_000, 5000, 1000]) : 100_000;
    sf.usage.used = isSome ? s.below(sf.usage.limit) : 0;
  }

  /** The cron's tick, or one of those that ticks queued, or two at once. */
  private async someTicks(at: string): Promise<void> {
    const { bed, s } = this;
    this.setLimits(this.small);
    const queue = bed.h.queues.content;
    const next = (): SalesforceBody => {
      if (queue.length === 0 || s.chance(0.4)) {
        return s.chance(0.2) ? { t: "tick", due: true } : { t: "tick" };
      }
      const i = s.below(queue.length);
      const { body } = queue[i]!;
      // Queues deliver at least once.
      if (s.chance(0.8)) queue.splice(i, 1);
      return body as SalesforceBody;
    };
    const from = bed.sf.requests.length;
    const isTwo = this.small && s.chance(0.15);
    const ticks = Array.from({ length: isTwo ? 2 : 1 }, () => this.ownTick(next()));
    const ends = await Promise.allSettled(ticks);
    const made = bed.sf.requests.length - from;
    const most = (bed.limits.calls ?? 150) * ticks.length;
    if (made > most) this.wrong ??= `${at}: ${made} calls in ticks that may make ${most}`;
    if (made === most) Rounds.cut++;
    for (const end of ends) if (end.status === "rejected") throw end.reason;
  }
  private wrong?: string;

  private async tick(run: Run, steps: number): Promise<void> {
    const { bed, r } = this;
    const { progress } = bed.store;
    await refreshConnections(run, bed.sources);
    const round = progress.round();
    const isShown = !!this.swing?.shown;
    if (!round || (round.finishedAt !== undefined && (isShown || r.chance(0.6)))) {
      progress.beginRound();
    }
    if (isShown) {
      // One is asked at a time, and not all of them, before that is over.
      for (let n = 1 + r.below(3); n > 0; n--) await roundStep(run, 1);
      this.swingBack();
      while (r.chance(0.9) && !((await pollStep(run)) && (await checkStep(run))));
      for (let n = r.below(16); n > 0; n--) await roundStep(run, 2);
    }
    if (r.chance(0.6)) bed.store.edits.beginPoll();
    const kinds = [pollStep, checkStep, (own: Run) => roundStep(own, 1 + r.below(3))];
    // One of them may have nothing to do when the next has.
    for (let idle = 0; idle < 5 && steps > 0; steps--) {
      idle = (await r.pick(kinds)(run)) ? idle + 1 : 0;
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
    this.swingOver();
    for (const name of bed.signedOut) if (r.chance(0.4)) bed.signedOut.delete(name);
    if (r.chance(0.3)) bed.refusal = undefined;
    if (r.chance(0.4)) this.upset();
    this.ail();
    // Now and then no tick comes for a day or more.
    bed.clock += r.chance(0.1) ? r.below(40) * HOUR : r.below(90) * 60_000;

    this.interrupted.clear();
    this.givenUp.clear();
    for (const [slot, all] of this.fields) this.fields.set(slot, all.slice(0, 1));
    const before = this.targets();
    const viewers = this.viewers();
    this.members = new Map(
      bed.store.connections().map((c) => [c.slot, c.member.replace("did:plc:", "")]),
    );
    this.visible = new Map(viewers.map((slot) => [slot, this.seenBy(slot)]));
    const isOwn = !this.swing?.shown && r.chance(0.7);
    const work = isOwn
      ? () => this.someTicks(at)
      : () => this.tick(this.limitedRun(), 1 + r.below(16));
    let crashed = false;
    const ok = await this.risk(() => work().finally(() => (crashed = bed.dead)), at);
    if (this.wrong) throw new Error(this.wrong);
    // An answer that came right before a crash was heard by us, but not by the store.
    if (isOwn && !crashed) this.checkPause(at);
    if (ok) await this.rest(at);
    this.checkNothingTaken(before, viewers, at);
    if (ok) this.checkAge(at);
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
        if (this.givenUp.has(`${slot} ${id}`)) continue;
        if (!bits.has(before.get(id) ?? "", slot) || bits.has(now.get(id) ?? "", slot)) continue;
        throw new Error(`${at}: slot ${slot} lost ${id}, which Salesforce shows them`);
      }
    }
  }

  /** Our clock stands still for a limit only when everyone who can be asked was told to wait. */
  private checkPause(at: string): void {
    if (!this.bed.store.progress.paused().includes("limit")) return;
    const known = new Set(
      this.bed.sql
        .exec<{ slot: number }>("SELECT slot FROM sf_links WHERE known = 1")
        .map((l) => l.slot),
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
    this.setLimits(false);
    bed.h.queues.content.length = 0;
    this.arm();
    (bed.sf as unknown as { faults: unknown[] }).faults.length = 0;
    bed.signedOut.clear();
    bed.trouble.clear();
    bed.refusal = undefined;
    await this.rest(at);
    this.findLost();
    const isPlain = this.everBad.size === 0 && bed.store.leftOut(OPP).length === 0;
    await this.followEdits(at);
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
    let from = 0;
    // As many hours as a copy that failed may wait.
    for (let hour = 1; hour <= 30; hour++) {
      bed.clock += HOUR;
      if (hour === 26) from = bed.log.length;
      // Only to take less time.
      if (hour === 5) bed.sf.pageSize = 2000;
      await this.beside(() => this.ownTick(), `${at}, hour ${hour}`);
      await this.rest(at);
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
    expect(this.twice, `${at}: answers that counted twice`).toBe(0);
    expect(this.unproven, `${at}: given up on without need`).toBe(0);
  }

  /**
   * Once all is in order there are no more rounds, but edits, which often change who sees a record or
   * which fields. The ticks of the next hour bring what a poll sees of them to everyone whose
   * connection works. One may fail meanwhile.
   */
  private async followEdits(at: string): Promise<void> {
    const { bed, r } = this;
    const { progress } = bed.store;
    const tick = async (minutes: number, what: string) => {
      bed.clock += minutes * 60_000;
      await this.beside(() => this.ownTick(), `${at}, ${what}`);
      await this.rest(at);
      this.check(`${at}, ${what}`);
    };
    // Whatever failed by itself is tried again after a day at most.
    for (const hours of [25, 1, 1, 1]) await tick(hours * 60, "before the edits");
    const waits = new Set(bed.store.leftOut(OPP).map((x) => x.id));
    const { beginRound } = progress;
    progress.beginRound = () => {};
    const failing = r.chance(0.4) && this.connected.length > 1 ? r.pick(this.connected) : undefined;
    if (failing) this.hinder(failing);
    this.polled.clear();
    const before = new Map(this.records().map((x) => [x.id, x.fields.Name]));
    for (let n = 0; n < 6; n++) this.change();
    for (let n = 0; n < 3; n++) await tick(16, `after the edits ${n}`);
    // The object was hidden from the others when they were asked: they are described with a round.
    const working = this.viewers()
      .map((slot) => this.nameOf(slot))
      .filter((name) => name !== failing);
    for (const x of this.records()) {
      if (before.get(x.id) === x.fields.Name || waits.has(x.id)) continue;
      if (!this.polled.has(`${x.id} ${x.fields.SystemModstamp}`)) continue;
      Rounds.followed++;
      for (const name of working) {
        const reads = bed.reads(name, x.id).map((value) => value.Name);
        const wanted = this.sees(name).includes(x) ? [x.fields.Name] : [];
        expect(reads, `${at}: ${name} and the edit of ${x.id}`).toEqual(wanted);
      }
    }
    progress.beginRound = beginRound;
    bed.trouble.clear();
  }

  /** Those whose connection works read what Salesforce shows them. */
  private checkWorking(at: string): void {
    const copies = this.bed.copies();
    for (const name of this.connected) {
      const wanted = this.sees(name).map((x) => `${x.id} ${x.fields.Name}`);
      const reads = copies
        .filter((c) => c.readers.includes(did(name)) && c.rkey !== OPP && c.key !== "self")
        .map((c) => `${c.rkey} ${c.value.Name}`);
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
      const world = new Rounds(seed, !FOUND.includes(seed));
      for (let n = 0; n < STEPS; n++) await world.step(`seed ${seed}, step ${n}`);
      await world.quiet(`seed ${seed}`);
      world.checkAll(`seed ${seed}`);
    }
    expect(Rounds.followed).toBeGreaterThan(0);
    expect(Rounds.cut).toBeGreaterThan(0);
  },
);
