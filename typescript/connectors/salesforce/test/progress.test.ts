import { describe, expect, it } from "vitest";

import { GroupState, type Did } from "@habitat-network/connector-sdk";
import { memorySql } from "@habitat-network/connector-testkit";

import { bits } from "../src/bits.ts";
import type { Describe, View } from "../src/objects.ts";
import type { Listed } from "../src/source.ts";
import type { Pause } from "../src/progress.ts";
import { callStore } from "../src/store-rpc.ts";
import { SalesforceStore } from "../src/store.ts";

const ORG = "00D000000000001AAA";
const OBJ = "Account";
const did = (name: string) => `did:plc:${name}` as Did;
const viewWith = (...fields: string[]): View => ({ hash: fields.join(), fields, dropped: [] });
const LESS = viewWith("Id", "SystemModstamp");
const FULL = viewWith("Amount", "Id", "SystemModstamp");
const id = (n: number) => `001${String(n).padStart(12, "0")}AAA`;
const rec = (n: number): Listed => ({ id: id(n), stamp: "2026-12-22T10:00:00.000+0000" });
const HOUR = 3_600_000;
// After the stamps of the records.
const START = Date.UTC(2027, 0, 1);

/** These members' connections are known, belong to the org, and are to list `objects`. */
function setup(members: string[], objects = [OBJ]) {
  const clock = { now: START };
  const sql = memorySql();
  const store = new SalesforceStore(sql, new GroupState(sql), () => clock.now);
  const { progress } = store;
  store.setOrg(ORG);
  store.setObjects(objects);
  share(store, ...members);
  progress.beginRound();
  /** Time in which there were ticks, and pear answered them. */
  const pass = (ms: number) => {
    for (let left = ms; left > 0; left -= HOUR) {
      clock.now += Math.min(left, HOUR);
      share(store, ...members);
    }
  };
  return { clock, sql, store, progress, pass };
}

function share(store: SalesforceStore, ...members: string[]) {
  const live = members.map((m) => ({ id: `c-${m}`, member: did(m), account: m }));
  for (const { slot, id: name } of store.progress.syncLinks(live)) {
    store.progress.learned(slot, { org: ORG, user: `u-${name}` });
  }
}

const describeOf = (view: View): Describe =>
  ({ name: OBJ, fields: view.fields.map((name) => ({ name, type: "string" })) }) as never;
type World = Pick<SalesforceStore, "progress">;
const see = ({ progress }: World, slot: number, view: View | null, o = OBJ) =>
  progress.described(slot, o, view, view ? describeOf(view) : undefined);
const hashOf = (store: SalesforceStore, slot: number) =>
  store.views(OBJ).find((v) => bits.has(v.slots, slot))?.hash;

describe("the clock while the org has used 90% of its calls", () => {
  const STEP = 5 * 60_000;
  /** Someone has listed A to its end; B is listed whenever the org lets us. */
  function reader() {
    const w = setup(["a"], ["A", "B"]);
    for (const o of ["A", "B"]) see(w, 0, FULL, o);
    w.progress.savePage(0, "A", undefined, [rec(1)], true);
    let steps = 0;
    /** Ticks for so many hours. */
    const go = (hours: number, isBusy: boolean, other?: Pause) => {
      if (isBusy) w.progress.pause("busy");
      else w.progress.resume("busy");
      for (const end = steps + (hours * HOUR) / STEP; steps < end; steps++) {
        // Again each time, as some of what is called here ends it.
        if (other) w.progress.pause(other);
        else if (!isBusy) {
          w.progress.beginRound();
          see(w, 0, FULL, "B");
          w.progress.savePage(0, "B", undefined, [rec(1)], true);
        }
        w.clock.now += STEP;
        share(w.store, "a");
        w.progress.expire();
      }
    };
    const isRead = () => w.store.views("A").length > 0;
    /** After how many hours of ticks they read A no more. free: by the number of the step. */
    const lasts = (free: (step: number) => boolean) => {
      while (isRead() && steps < 2000) go(STEP / HOUR, !free(steps));
      return +((steps * STEP) / HOUR).toFixed(2);
    };
    return { ...w, go, isRead, lasts };
  }

  it("stands still for a day, however short the times are in which it has not", () => {
    // A listing lasts 24 hours beside that.
    expect(reader().lasts(() => false)).toBe(48);
    // 10 minutes a day give back 10 each time, and 30 minutes twice a day 30.
    expect(reader().lasts((i) => i % 288 >= 286)).toBe(48.33);
    expect(reader().lasts((i) => i % 144 >= 138)).toBe(50);
  });

  it("gets back what it ran, so that half the time makes twice the hours", () => {
    expect(reader().lasts((i) => i % 24 >= 12)).toBe(48);
    expect(reader().lasts((i) => i % 288 >= 144)).toBe(48);
  });

  it("stands still no more than 48 hours in all, and has a day at most to do so", () => {
    const { go, isRead } = reader();
    go(24, true);
    go(23, false);
    go(23, true);
    expect(isRead()).toBe(true);
    go(1, true);
    expect(isRead()).toBe(false);
    // What it ran before is not saved up.
    const early = reader();
    early.go(20, false);
    early.go(27.9, true);
    expect(early.isRead()).toBe(true);
    early.go(0.1, true);
    expect(early.isRead()).toBe(false);
  });

  it("gets nothing back for what it ran while the org had", () => {
    const { go, isRead, progress } = reader();
    go(34, true);
    progress.resume("busy");
    go(13.9, true);
    expect(isRead()).toBe(true);
    go(0.1, true);
    expect(isRead()).toBe(false);
  });

  it("gets nothing back when another org is chosen", () => {
    const { go, sql, store } = reader();
    go(10, true);
    const used = () => sql.exec("SELECT stood FROM sf_clock")[0];
    store.setOrg("00D000000000009AAA");
    expect(used()).toEqual({ stood: 10 * HOUR });
  });

  it("neither uses nor gets back any of the day in another pause", () => {
    for (const reason of ["limit", "pear", "notAuthorized"] as const) {
      const { go, isRead, progress } = reader();
      go(10, true);
      go(30, true, reason);
      go(30, false, reason);
      progress.resume(reason);
      go(37.9, true);
      expect(isRead(), reason).toBe(true);
      go(0.1, true);
      expect(isRead(), reason).toBe(false);
    }
  });

  it("goes on from there when the real clock goes back, or no tick comes for long", () => {
    for (const ms of [-100 * HOUR, 0]) {
      const { go, isRead, clock } = reader();
      go(10, true);
      clock.now += ms;
      go(37.9, true);
      expect(isRead()).toBe(true);
      go(0.1, true);
      expect(isRead()).toBe(false);
    }
    // Of an outage an hour counts.
    const { go, isRead, clock } = reader();
    go(10, true);
    clock.now += 100 * HOUR;
    go(36.9, true);
    expect(isRead()).toBe(true);
    go(0.2, true);
    expect(isRead()).toBe(false);
  });
});

describe("whose turn it is", () => {
  it("describes everything first, then lists, at most five objects a call", () => {
    const objects = ["A", "B", "C", "D", "E", "F"];
    const w = setup(["a"], objects);
    expect(w.progress.nextTurns(4)).toEqual([{ slot: 0, ask: ["A", "B", "C", "D", "E"] }]);
    for (const o of objects.slice(0, 5)) see(w, 0, FULL, o);
    expect(w.progress.nextTurns(4)).toEqual([{ slot: 0, ask: ["F"] }]);
    see(w, 0, FULL, "F");
    expect(w.progress.nextTurns(4)).toEqual([
      { slot: 0, list: ["A", "B", "C", "D", "E"].map((object) => ({ object })) },
    ]);
  });

  it("lists first what is about to grow too old, and by whom", () => {
    const w = setup(["a", "b"], ["A", "B", "C"]);
    const round = () => {
      w.progress.beginRound();
      for (const slot of [0, 1]) for (const o of ["A", "B", "C"]) see(w, slot, FULL, o);
    };
    const list = (slot: number, ...objects: string[]) => {
      for (const o of objects) w.progress.savePage(slot, o, undefined, [rec(1)], true);
    };
    round();
    list(1, "B");
    w.pass(HOUR);
    list(1, "C");
    w.pass(9 * HOUR);
    list(0, "A", "B", "C");
    list(1, "A");
    w.pass(9 * HOUR);
    round();
    const late = { slot: 1, list: ["B", "C", "A"].map((object) => ({ object })) };
    // Whoever's turn it is.
    for (const _ of [1, 2]) expect(w.progress.nextTurns(1)).toEqual([late]);
  });

  it("lists first what is begun, but before that what takes as long as all the rest", () => {
    const objects = ["A", "B", "C", "D", "E", "F", "G"];
    const listed = (counts: Record<string, number>) => {
      const w = setup(["a"], objects);
      w.store.schedule.saveCounts({ ...Object.fromEntries(objects.map((o) => [o, 10])), ...counts });
      for (const o of objects) see(w, 0, FULL, o);
      w.progress.savePage(0, "F", undefined, [rec(1)], false);
      return w.progress.nextTurns(1).flatMap((t) => ("list" in t ? t.list : [])).map((l) => l.object);
    };
    expect(listed({})).toEqual(["F", "A", "B", "C", "D"]);
    expect(listed({ G: 20 })).toEqual(["G", "F", "A", "B", "C"]);
  });

  it("goes round the connections, some at a time", () => {
    const { progress } = setup(["a", "b", "c"]);
    const slots = () => progress.nextTurns(2).map((t) => t.slot);
    expect([slots(), slots(), slots()]).toEqual([[0, 1], [2, 0], [1, 2]]);
  });

  it("goes on from the last page", () => {
    const w = setup(["a"]);
    see(w, 0, FULL);
    w.progress.savePage(0, OBJ, undefined, [rec(1), rec(2)], false);
    expect(w.progress.nextTurns(1)).toEqual([{ slot: 0, list: [{ object: OBJ, after: id(2) }] }]);
    w.progress.savePage(0, OBJ, id(2), [rec(3)], true);
    expect(w.progress.nextTurns(1)).toEqual([]);
  });

  it("starts a listing anew that nobody went on with for six hours", () => {
    const w = setup(["a"]);
    see(w, 0, FULL);
    w.progress.savePage(0, OBJ, undefined, [rec(1)], false);
    w.clock.now += 6 * HOUR;
    expect(w.progress.nextTurns(1)).toEqual([{ slot: 0, list: [{ object: OBJ }] }]);
  });

  it("takes no page that belongs to a listing begun anew since", () => {
    const w = setup(["a"]);
    see(w, 0, FULL);
    w.progress.savePage(0, OBJ, undefined, [rec(1)], false);
    w.progress.beginRound();
    // It is to be described first.
    w.progress.savePage(0, OBJ, id(1), [], true);
    see(w, 0, FULL);
    w.progress.restartListing(0, OBJ, "INVALID_QUERY_LOCATOR");
    w.progress.savePage(0, OBJ, id(1), [], true);
    expect(w.progress.nextTurns(1)).toEqual([{ slot: 0, list: [{ object: OBJ }] }]);
  });

  it("goes on with a listing that is under way when a round begins", () => {
    const w = setup(["a"]);
    see(w, 0, FULL);
    w.progress.savePage(0, OBJ, undefined, [rec(1)], false);
    w.progress.beginRound();
    see(w, 0, FULL);
    expect(w.progress.nextTurns(1)).toEqual([{ slot: 0, list: [{ object: OBJ, after: id(1) }] }]);
  });

  it("fails a listing whose place was too old twice in a round", () => {
    const w = setup(["a"]);
    see(w, 0, FULL);
    for (const _ of [1, 2]) {
      w.progress.savePage(0, OBJ, undefined, [rec(1)], false);
      w.clock.now += 6 * HOUR;
      w.progress.nextTurns(1);
    }
    expect(w.progress.listingErrors()).toHaveLength(1);
    expect(w.progress.nextTurns(1)).toEqual([]);
    expect(w.progress.endRound()).toBe(true);
  });

  it("asks once more for a page that did not come, and for each later one", () => {
    const w = setup(["a"]);
    see(w, 0, FULL);
    w.progress.savePage(0, OBJ, undefined, [rec(1)], false);
    w.progress.failPage(0, OBJ, "x");
    expect(w.progress.nextTurns(1)).toEqual([{ slot: 0, list: [{ object: OBJ, after: id(1) }] }]);
    w.progress.savePage(0, OBJ, id(1), [rec(2)], false);
    w.progress.failPage(0, OBJ, "x");
    expect(w.progress.nextTurns(1)).toEqual([{ slot: 0, list: [{ object: OBJ, after: id(2) }] }]);
    expect(w.progress.listingErrors()).toEqual([]);
    w.progress.failPage(0, OBJ, "x");
    expect(w.progress.nextTurns(1)).toEqual([]);
    expect(w.progress.listingErrors()).toEqual([{ slot: 0, object: OBJ, error: "x" }]);
  });

  it("begins a listing again once when Salesforce knows its place no more, then fails it", () => {
    const w = setup(["a"]);
    see(w, 0, FULL);
    w.progress.savePage(0, OBJ, undefined, [rec(1)], false);
    w.progress.restartListing(0, OBJ, "INVALID_QUERY_LOCATOR");
    expect(w.progress.nextTurns(1)).toEqual([{ slot: 0, list: [{ object: OBJ }] }]);
    w.progress.restartListing(0, OBJ, "INVALID_QUERY_LOCATOR");
    expect(w.progress.nextTurns(1)).toEqual([]);
    expect(w.progress.nextPlacing()).toBeUndefined();
  });

  it("puts a listing after a changed view first, and places nothing of the object before", () => {
    const w = setup(["a", "b"], ["A", OBJ]);
    for (const slot of [0, 1]) for (const o of ["A", OBJ]) see(w, slot, LESS, o);
    for (const slot of [0, 1]) w.progress.savePage(slot, OBJ, undefined, [rec(1)], true);
    expect(w.progress.nextPlacing()).toEqual({ object: OBJ, gains: true });
    w.progress.finishObject(OBJ);
    see(w, 1, FULL);
    expect(w.progress.nextTurns(1)).toEqual([
      { slot: 1, list: [{ object: OBJ }, { object: "A" }] },
    ]);
    expect(w.progress.nextPlacing()).toBeUndefined();
    w.progress.savePage(1, OBJ, undefined, [rec(1)], true);
    expect(w.progress.nextPlacing()).toMatchObject({ object: OBJ });
  });

  it("asks again soon when a fetch says a field is not there, but not on and on", () => {
    const w = setup(["a"]);
    see(w, 0, FULL);
    w.progress.savePage(0, OBJ, undefined, [], true);
    w.progress.describeSoon(0, OBJ);
    expect(w.progress.nextTurns(1)).toEqual([{ slot: 0, ask: [OBJ] }]);
    see(w, 0, FULL);
    // Nothing was new, and the listing that was done still is.
    w.progress.describeSoon(0, OBJ);
    expect(w.progress.nextTurns(1)).toEqual([]);
    w.clock.now += 15 * 60_000 - 1;
    expect(w.progress.nextTurns(1)).toEqual([]);
    w.clock.now += 1;
    expect(w.progress.nextTurns(1)).toEqual([{ slot: 0, ask: [OBJ] }]);
  });

  it("is of nobody before an org is chosen, nor of a connection to another", () => {
    const w = setup(["a"]);
    w.store.setOrg(null);
    w.progress.beginRound();
    expect(w.progress.nextTurns(1)).toEqual([]);
    w.store.setOrg("00D000000000002AAA");
    w.progress.beginRound();
    expect(w.progress.nextTurns(1)).toEqual([]);
    w.store.setOrg(ORG);
    w.store.setObjects([OBJ]);
    expect(w.progress.nextTurns(1)).toEqual([{ slot: 0, ask: [OBJ] }]);
  });
});

describe("a connection that ended", () => {
  it("is asked again at once who it is, then describes and lists all again", () => {
    const w = setup(["a"]);
    see(w, 0, FULL);
    w.progress.savePage(0, OBJ, undefined, [rec(1)], true);
    w.store.loseConnection(0);
    expect(w.progress.nextTurns(1)).toEqual([]);
    const live = [{ id: "c-a", member: did("a"), account: "a" }];
    expect(w.progress.syncLinks(live)).toMatchObject([{ slot: 0 }]);
    w.progress.learned(0, { org: ORG, user: "u-c-a" });
    expect(w.progress.nextTurns(1)).toEqual([{ slot: 0, ask: [OBJ] }]);
  });

  it("is asked later and later, an hour apart at most, while it stays so", () => {
    const w = setup(["a"]);
    const live = [{ id: "c-a", member: did("a"), account: "a" }];
    const waits: number[] = [];
    w.store.loseConnection(0);
    for (let i = 0; i < 6; i++) {
      const from = w.clock.now;
      while (w.progress.syncLinks(live).length === 0) w.clock.now += 60_000;
      waits.push((w.clock.now - from) / 60_000);
      w.store.loseConnection(0);
    }
    expect(waits).toEqual([0, 15, 30, 60, 60, 60]);
  });

  it("is not asked at once again when only its userinfo works", () => {
    const w = setup(["a"]);
    const live = [{ id: "c-a", member: did("a"), account: "a" }];
    w.store.loseConnection(0);
    share(w.store, "a");
    w.store.loseConnection(0);
    expect(w.progress.syncLinks(live)).toEqual([]);
    w.clock.now += 15 * 60_000;
    share(w.store, "a");
    // It works: a later end is a first one.
    see(w, 0, FULL);
    w.store.loseConnection(0);
    expect(w.progress.syncLinks(live)).toHaveLength(1);
  });

  it("lists all anew, also objects that it had no view of", () => {
    const w = setup(["a"], [OBJ, "B"]);
    see(w, 0, FULL);
    see(w, 0, null, "B");
    w.store.loseConnection(0);
    share(w.store, "a");
    expect(w.progress.nextTurns(1)).toEqual([{ slot: 0, ask: [OBJ, "B"] }]);
  });

  it("holds nobody's gains back meanwhile", () => {
    const w = setup(["a", "b"]);
    see(w, 0, FULL);
    w.progress.savePage(0, OBJ, undefined, [rec(1)], true);
    expect(w.progress.nextPlacing()).toBeUndefined();
    w.progress.putAside(1);
    expect(w.progress.nextPlacing()).toEqual({ object: OBJ, gains: true });
  });

  it("reads nothing from when its account is another, until it is known whose", () => {
    const w = setup(["a"]);
    see(w, 0, FULL);
    const live = [{ id: "c-a", member: did("a"), account: "other" }];
    expect(w.progress.syncLinks(live)).toMatchObject([{ slot: 0 }]);
    expect(w.store.views(OBJ)).toEqual([]);
    const slot = w.progress.learned(0, { org: ORG, user: "someone else" });
    expect(slot).toBe(1);
    expect(w.progress.nextTurns(1)).toEqual([{ slot: 1, ask: [OBJ] }]);
    expect(w.progress.syncLinks(live)).toEqual([]);
  });
});

describe("the end of an object", () => {
  it("comes when every connection is done with it or failed", () => {
    const w = setup(["a", "b"]);
    see(w, 0, FULL);
    see(w, 1, FULL);
    w.progress.savePage(0, OBJ, undefined, [rec(1)], true);
    expect(w.progress.nextPlacing()).toBeUndefined();
    w.progress.failListing(1, OBJ, "HTTP 500");
    expect(w.progress.nextPlacing()).toEqual({ object: OBJ, gains: true });
    w.progress.finishObject(OBJ);
    expect(w.store.owedPlacings()).toEqual([OBJ]);
    expect(w.store.lots(OBJ)).toMatchObject([{ readers: "1", records: 1 }]);
  });

  it("waits twelve hours at most for one that never finishes", () => {
    const w = setup(["a", "b"]);
    see(w, 0, FULL);
    see(w, 1, FULL);
    w.progress.savePage(0, OBJ, undefined, [rec(1)], true);
    let last: string | undefined;
    for (let n = 1; n <= 12; n++) {
      expect(w.progress.nextPlacing()).toBeUndefined();
      w.pass(HOUR);
      w.progress.savePage(1, OBJ, last, [rec(n)], false);
      last = id(n);
    }
    expect(w.progress.nextPlacing()).toEqual({ object: OBJ, gains: true });
    w.progress.finishObject(OBJ);
    // It goes on all the same.
    expect(w.progress.nextTurns(2)).toEqual([{ slot: 1, list: [{ object: OBJ, after: last }] }]);
  });

  it("is placed in turn with others, also when it fails each time", () => {
    const w = setup(["a"], ["A", "B"]);
    for (const o of ["A", "B"]) {
      see(w, 0, FULL, o);
      w.progress.savePage(0, o, undefined, [], true);
      w.progress.finishObject(o);
    }
    const order: string[] = [];
    for (let i = 0; i < 6; i++) {
      const next = w.progress.nextPlacing();
      if (!next) {
        w.clock.now += 60_000;
        continue;
      }
      order.push(next.object);
      w.progress.trying(next.object);
      w.progress.tried(next.object, "refused");
    }
    expect(order).toEqual(["A", "B", "A", "B"]);
  });

  it("ends the round once each was tried, though a placement is owed still", () => {
    const w = setup(["a"]);
    see(w, 0, FULL);
    expect(w.progress.endRound()).toBe(false);
    w.progress.savePage(0, OBJ, undefined, [rec(1)], true);
    expect(w.progress.endRound()).toBe(false);
    w.progress.finishObject(OBJ);
    w.clock.now += 5;
    expect(w.progress.endRound()).toBe(true);
    expect(w.progress.round()).toEqual({
      startedAt: START,
      finishedAt: START + 5,
      loads: true,
    });
    expect(w.progress.endRound()).toBe(false);
  });
});

describe("what was lost", () => {
  it("is noted with the page, until it is placed", () => {
    const w = setup(["a"]);
    see(w, 0, FULL);
    w.progress.savePage(0, OBJ, undefined, [rec(1), rec(2)], true);
    w.progress.finishObject(OBJ);
    expect(w.progress.lossesToPlace()).toEqual([]);
    w.progress.beginRound();
    see(w, 0, FULL);
    w.progress.savePage(0, OBJ, undefined, [rec(2)], false);
    expect(w.progress.lossesToPlace()).toEqual([{ object: OBJ, held: false }]);
    w.progress.placedLosses(OBJ, false);
    expect(w.progress.lossesToPlace()).toEqual([]);
    w.clock.now += 60_000;
    expect(w.progress.lossesToPlace()).toHaveLength(1);
    w.progress.placedLosses(OBJ, true);
    w.clock.now += 60_000;
    expect(w.progress.lossesToPlace()).toEqual([]);
  });
});

describe("the last known readers", () => {
  /** Anna read the object, listed to its end at START. */
  function listed() {
    const w = setup(["a"]);
    see(w, 0, FULL);
    w.progress.savePage(0, OBJ, undefined, [rec(1)], true);
    const reads = () => w.store.views(OBJ).length > 0;
    const at = (hours: number, ms = 0) => {
      w.pass(START + hours * HOUR + ms - w.clock.now);
      w.progress.expire();
      return reads();
    };
    return { ...w, at };
  }

  it("last 24 hours, to the millisecond, and then until a listing is complete", () => {
    const w = listed();
    expect([w.at(24, -1), w.at(24)]).toEqual([true, false]);
    expect(w.progress.nextTurns(1)).toEqual([{ slot: 0, ask: [OBJ] }]);
    see(w, 0, FULL);
    w.store.gains(OBJ);
    expect(w.store.lots(OBJ)).toEqual([]);
  });

  it("last as long after a later listing, but not for one that is not complete", () => {
    const w = listed();
    w.at(10);
    w.progress.beginRound();
    see(w, 0, FULL);
    w.progress.savePage(0, OBJ, undefined, [rec(1)], false);
    w.at(12);
    w.progress.savePage(0, OBJ, id(1), [], true);
    expect(w.at(35, HOUR - 1)).toBe(true);
    w.progress.beginRound();
    see(w, 0, FULL);
    w.progress.savePage(0, OBJ, undefined, [rec(1)], false);
    expect(w.at(36)).toBe(false);
  });

  it("do not count a pause, whether it begins or ends before the 24 hours do", () => {
    const w = listed();
    w.at(2);
    w.progress.pause("pear");
    // From before the 24 hours are over to long after.
    expect(w.at(50)).toBe(true);
    w.progress.resume("pear");
    expect([w.at(50 + 22, -1), w.at(50 + 22)]).toEqual([true, false]);
  });

  it("do not count a pause that began before the listing ended twice", () => {
    const w = listed();
    w.at(5);
    w.progress.pause("pear");
    w.at(6);
    w.progress.beginRound();
    see(w, 0, FULL);
    w.progress.savePage(0, OBJ, undefined, [rec(1)], true);
    w.at(8);
    w.progress.resume("pear");
    // 24 hours, and the two that the clock stood after the listing.
    expect([w.at(32, -1), w.at(32)]).toEqual([true, false]);
  });

  it("count again only when no reason to pause is left, and none counts twice", () => {
    const w = listed();
    w.progress.pause("pear");
    w.at(3);
    w.progress.pause("notAuthorized");
    w.progress.pause("pear");
    w.at(5);
    w.progress.resume("pear");
    w.at(10);
    w.progress.resume("pear");
    expect(w.progress.paused()).toEqual(["notAuthorized"]);
    w.progress.resume("notAuthorized");
    expect([w.at(34, -1), w.at(34)]).toEqual([true, false]);
  });

  it("run from when an object was first seen, for who never listed it", () => {
    const w = setup(["a"]);
    w.clock.now += 5 * HOUR;
    see(w, 0, FULL);
    w.pass(24 * HOUR - 1);
    w.progress.expire();
    expect(w.store.views(OBJ)).toHaveLength(1);
    w.pass(1);
    w.progress.expire();
    expect(w.store.views(OBJ)).toEqual([]);
  });
});

describe("a field gained", () => {
  it("renames the view once all of it gained the same, and moves nobody before", () => {
    const w = setup(["a", "b"]);
    see(w, 0, LESS);
    see(w, 1, LESS);
    const space = w.store.addSpace(OBJ, LESS.hash);
    w.progress.beginRound();
    see(w, 0, FULL);
    expect([hashOf(w.store, 0), hashOf(w.store, 1)]).toEqual([LESS.hash, LESS.hash]);
    see(w, 1, FULL);
    expect(w.store.views(OBJ)).toMatchObject([{ hash: FULL.hash, slots: "3", fields: FULL.fields }]);
    expect(w.store.describe(OBJ, FULL.hash)!.fields).toHaveLength(3);
    expect(w.store.spaces(OBJ)).toMatchObject([{ id: space.id, view: FULL.hash }]);
  });

  it("does not count an older describe of one who is to be asked again", () => {
    const w = setup(["a", "b", "c"]);
    for (const slot of [0, 1, 2]) see(w, slot, LESS);
    w.progress.beginRound();
    see(w, 0, FULL);
    see(w, 1, FULL);
    // Something said that a sees something else by now.
    w.progress.describeSoon(0, OBJ);
    see(w, 2, FULL);
    expect(hashOf(w.store, 0)).toBe(LESS.hash);
    see(w, 0, LESS);
    for (let i = 0; i < 3; i++) {
      for (const t of w.progress.nextTurns(3)) if ("ask" in t) see(w, t.slot, t.slot ? FULL : LESS);
    }
    expect([0, 1, 2].map((slot) => hashOf(w.store, slot))).toEqual([
      LESS.hash,
      FULL.hash,
      FULL.hash,
    ]);
  });

  it("splits the view when one does not gain it, or cannot be asked", () => {
    for (const other of ["same", "fails", "ends", "aside"]) {
      const w = setup(["a", "b"]);
      see(w, 0, LESS);
      see(w, 1, LESS);
      w.progress.beginRound();
      see(w, 0, FULL);
      if (other === "same") see(w, 1, LESS);
      if (other === "fails") w.progress.failListing(1, OBJ, "HTTP 500");
      if (other === "ends") w.store.loseConnection(1);
      if (other === "aside") w.progress.putAside(1);
      // Anna is asked once more where her describe is not at hand.
      for (const t of w.progress.nextTurns(1)) if ("ask" in t) see(w, t.slot, FULL);
      expect(hashOf(w.store, 0), other).toBe(FULL.hash);
      expect(hashOf(w.store, 1), other).toBe(other === "ends" ? undefined : LESS.hash);
    }
  });

  it("does not hold back a field that is lost", () => {
    const w = setup(["a", "b"]);
    see(w, 0, FULL);
    see(w, 1, FULL);
    w.progress.beginRound();
    see(w, 0, LESS);
    expect(hashOf(w.store, 0)).toBe(LESS.hash);
  });
});

describe("a member with two connections", () => {
  const live = (account: string) => [
    { id: "c-old", member: did("a"), account },
    { id: "c-young", member: did("a"), account: "young" },
  ];
  const counting = (store: SalesforceStore) =>
    store.connections().flatMap((c) => (c.counts ? [c.id] : []));

  it("does not go back to one that signed in as someone else before it is known", () => {
    for (const ended of [false, true]) {
      const { store, progress } = setup([]);
      for (const { slot, id: user } of progress.syncLinks(live("old"))) {
        progress.learned(slot, { org: ORG, user });
      }
      expect(counting(store)).toEqual(["c-old"]);
      if (ended) store.loseConnection(0);
      // It is to be asked whose it is, at once, but Salesforce does not say.
      expect(progress.syncLinks(live("other"))).toEqual([{ slot: 0, id: "c-old" }]);
      progress.limited(0, 60);
      expect(counting(store), `ended before: ${ended}`).toEqual(["c-young"]);
      expect(progress.syncLinks(live("other"))).toEqual([]);
      expect(counting(store)).toEqual(["c-young"]);
    }
  });
});

describe("a load", () => {
  it("is still to come when the round ends as nobody could be asked", () => {
    const { progress } = setup(["a"]);
    progress.limited(0, 600);
    expect(progress.endRound()).toBe(true);
    expect(progress.isLoading()).toBe(true);
    progress.beginRound();
    expect(progress.round()).toMatchObject({ loads: true });
  });

  it("is over for an object that nobody could list", () => {
    const { progress } = setup(["a"]);
    progress.failListing(0, OBJ, "QUERY_TIMEOUT");
    expect(progress.endRound()).toBe(true);
    expect(progress.isLoading()).toBe(false);
  });
});

describe("over RPC", () => {
  it("is called like the store, but for what only the store calls", () => {
    const { store } = setup(["a"]);
    expect(callStore(store, "round", [])).toEqual({ startedAt: START, loads: true });
    const parts = ["beginRound", "lastPoll", "polledTo", "bestSlot", "saveCounts"];
    for (const name of ["viewLost", "progress", "ended", "restart", ...parts]) {
      expect(() => callStore(store, name, [])).toThrow(TypeError);
    }
  });
});
