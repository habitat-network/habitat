import { describe, expect, it } from "vitest";

import { GroupState, type Did, type Sql } from "@habitat-network/connector-sdk";
import { memorySql } from "@habitat-network/connector-testkit";

import { bits } from "../src/bits.ts";
import {
  DEFAULT_OBJECTS,
  objectRecord,
  recordValue,
  type Describe,
  type View,
} from "../src/objects.ts";
import { planObject, type Lot } from "../src/plan.ts";
import type { Listed } from "../src/source.ts";
import { asyncSalesforceStore, callStore } from "../src/store-rpc.ts";
import { SalesforceStore } from "../src/store.ts";

const ORG = "00D000000000001AAA";
const OBJ = "Account";
const did = (name: string) => `did:plc:${name}` as Did;
const FULL: View = { hash: "full", fields: ["Amount", "Id", "SystemModstamp"], dropped: ["F"] };
const LESS: View = { hash: "less", fields: ["Id", "SystemModstamp"], dropped: ["F", "G"] };

const at = (n: number) => `2026-12-22T10:00:${String(n).padStart(2, "0")}.000+0000`;
const rec = (n: number, stamp = 1): Listed => ({ id: id(n), stamp: at(stamp) });
const id = (n: number) => `001${String(n).padStart(12, "0")}AAA`;
const ids = (...ns: number[]) => ns.map(id);

/** A store whose statements that wrote something are counted. */
function setup(...members: string[]) {
  const inner = memorySql();
  const writes: string[] = [];
  const sql: Sql = {
    exec<T>(query: string, ...params: unknown[]): T[] {
      if (params.length > 100) throw new Error("a Durable Object binds at most 100 parameters");
      const total = () => inner.exec<{ n: number }>("SELECT total_changes() AS n")[0]!.n;
      const before = total();
      const rows = inner.exec<T>(query, ...params);
      if (total() !== before) writes.push(query);
      return rows;
    },
  };
  const state = new GroupState(sql);
  const store = new SalesforceStore(sql, state);
  store.setOrg(ORG);
  store.setObjects([...DEFAULT_OBJECTS]);
  connect(store, ...members);
  for (const slot of members.keys()) store.setView(slot, OBJ, FULL);
  writes.length = 0;
  return { sql, state, store, writes };
}

/** Exactly these members have a connection, c-<name>, to the chosen org. */
function connect(store: SalesforceStore, ...members: string[]) {
  const live = store.syncConnections(members.map((m) => ({ id: `c-${m}`, member: did(m) })));
  for (const c of live) store.learn(c.slot, { org: ORG, user: `u-${c.id}` });
  return live;
}

/** Puts records in a space of these readers, as placing them would. */
function put(store: SalesforceStore, slots: number[], rows: Listed[], view = "full") {
  const space = store.addSpace(OBJ, view);
  store.willWrite(OBJ, rows.map((r) => r.id), [space.id]);
  const stamps = Object.fromEntries(rows.map((r) => [r.id, r.stamp]));
  store.placed(OBJ, rows.map((r) => r.id), space.id, stamps);
  store.setReaders([{ space: space.id, readers: bits.of(slots) }]);
  applyAll(store);
  return space;
}

function applyAll(store: SalesforceStore) {
  for (const key of store.toApply(1000)) {
    store.applied(key, store.beginApply(key)!.version);
  }
}

/** Every slot lists these, and it is told. */
function listAll(store: SalesforceStore, slots: number[], rows: Listed[]) {
  for (const slot of slots) store.page(slot, OBJ, {}, rows);
  store.gains(OBJ);
}

/** Lots without what only inLot reads. */
const plain = (lots: Lot[]) =>
  lots.map(({ spaces, readers, records }) => ({ spaces, readers: bits.slots(readers), records }));
const spaceOf = (store: SalesforceStore, sid: number) => store.spaces().find((s) => s.id === sid)!;
const planNow = (store: SalesforceStore) =>
  planObject(
    store.lots(OBJ),
    store.spaces(OBJ),
    Object.fromEntries(store.views(OBJ).map((v) => [v.hash, v.slots])),
  );

describe("listing", () => {
  it("takes a record missing from its range away from that connection only", () => {
    const { store } = setup("a", "b");
    listAll(store, [0, 1], [rec(1), rec(2), rec(3)]);
    expect(store.page(0, OBJ, {}, [rec(1), rec(3)])).toBe(1);
    expect(plain(store.lots(OBJ))).toEqual([
      { spaces: [], readers: [1], records: 1 },
      { spaces: [], readers: [0, 1], records: 2 },
    ]);
  });

  it("says nothing about records outside a page's range", () => {
    const { store } = setup("a");
    listAll(store, [0], [rec(1), rec(2), rec(3), rec(4)]);
    expect(store.page(0, OBJ, { after: id(1), to: id(3) }, [rec(3)])).toBe(1);
    expect(plain(store.lots(OBJ))).toEqual([{ spaces: [], readers: [0], records: 3 }]);
  });

  it("says nothing about records past the end of a page", () => {
    const { store } = setup("a");
    listAll(store, [0], [rec(1), rec(2)]);
    expect(store.page(0, OBJ, { to: id(1) }, [rec(1)])).toBe(0);
    expect(store.page(0, OBJ, { after: id(1) }, [])).toBe(1);
  });

  it("holds gains until told, and losses not at all", () => {
    const { store } = setup("a", "b");
    listAll(store, [0], [rec(1)]);
    const s = put(store, [0], [rec(1)]);
    store.page(1, OBJ, {}, [rec(1), rec(2)]);
    expect(plain(store.lots(OBJ))).toEqual([{ spaces: [s.id], readers: [0], records: 1 }]);
    store.page(0, OBJ, {}, []);
    expect(plain(store.lots(OBJ, "changed"))).toEqual([
      { spaces: [s.id], readers: [], records: 1 },
    ]);
    store.gains(OBJ);
    expect(plain(store.lots(OBJ, "changed"))).toEqual([
      { spaces: [], readers: [1], records: 1 },
      { spaces: [s.id], readers: [1], records: 1 },
    ]);
  });

  it("takes any one of many slots away, whatever the others are", () => {
    const members = Array.from({ length: 13 }, (_, i) => `m${i}`);
    for (const gone of members.keys()) {
      const { store } = setup(...members);
      const slots = [...members.keys()];
      listAll(store, slots, [rec(1)]);
      store.page(gone, OBJ, {}, []);
      const left = slots.filter((s) => s !== gone);
      expect(plain(store.lots(OBJ))[0]!.readers).toEqual(left);
      // Down to the last, highest slots first, so the text gets shorter.
      for (const s of [...left].reverse()) {
        expect(store.page(s, OBJ, {}, [])).toBe(1);
      }
      expect(store.lots(OBJ)).toEqual([]);
    }
  });

  it("writes nothing for a page that changes nothing", () => {
    const { store, writes } = setup("a", "b");
    const rows = Array.from({ length: 2000 }, (_, i) => rec(i));
    listAll(store, [0, 1], rows);
    writes.length = 0;
    expect(store.page(0, OBJ, { to: id(1999) }, rows)).toBe(0);
    store.answered(1, OBJ, ids(1, 2), [rec(1), rec(2)]);
    store.gains(OBJ);
    store.setView(0, OBJ, FULL);
    store.syncConnections(["a", "b"].map((m) => ({ id: `c-${m}`, member: did(m) })));
    expect(writes).toEqual([]);
  });

  it("does not count a reader who listed an older version of a record", () => {
    const { store } = setup("a", "b");
    store.page(0, OBJ, {}, [rec(1, 1)]);
    store.page(1, OBJ, {}, [rec(1, 2)]);
    store.gains(OBJ);
    expect(store.toCheck(OBJ, 10)).toEqual([rec(1, 2)]);
    expect(store.lots(OBJ)).toEqual([]);
    store.answered(0, OBJ, ids(1), []);
    store.answered(1, OBJ, ids(1), [rec(1, 2)]);
    expect(store.toCheck(OBJ, 10)).toEqual([]);
    expect(plain(store.lots(OBJ))).toEqual([{ spaces: [], readers: [1], records: 1 }]);
  });

  it("gives out no edited record until everyone was asked, and leaves its old copy", () => {
    const { store } = setup("a", "b");
    listAll(store, [0, 1], [rec(1), rec(2)]);
    const s = put(store, [0, 1], [rec(1), rec(2)]);
    store.page(0, OBJ, {}, [rec(1, 5), rec(2)]);
    store.gains(OBJ);
    const [current, waiting] = store.lots(OBJ);
    const lot = { spaces: [s.id], readers: bits.of([0, 1]), records: 1 };
    expect(current).toMatchObject(lot);
    expect(waiting).toMatchObject({ ...lot, old: [s.id], waiting: 1 });
    expect(store.inLot(OBJ, current!, 10).map((r) => r.id)).toEqual(ids(2));
    expect(store.inLot(OBJ, waiting!, 10)).toEqual([]);
    expect(store.lots(OBJ, "changed")).toEqual([]);
    for (const slot of [0, 1]) store.answered(slot, OBJ, ids(1), [rec(1, 5)]);
    const [ready] = store.lots(OBJ, "changed");
    expect(store.inLot(OBJ, ready!, 10)).toEqual([rec(1, 5)]);
  });

  it("ignores a page older than what is known", () => {
    const { store, writes } = setup("a", "b");
    listAll(store, [0], [rec(1, 5)]);
    writes.length = 0;
    expect(store.page(0, OBJ, {}, [rec(1, 4)])).toBe(0);
    store.page(1, OBJ, {}, [rec(1, 4)]);
    store.answered(1, OBJ, ids(1), [rec(1, 4)]);
    expect(writes).toEqual([]);
    expect(plain(store.lots(OBJ))).toEqual([{ spaces: [], readers: [0], records: 1 }]);
  });

  it("ignores pages of a connection that reads nothing of the object", () => {
    const { store, writes } = setup("a", "b");
    store.setView(1, OBJ, null);
    writes.length = 0;
    store.page(1, OBJ, {}, [rec(1)]);
    store.answered(1, OBJ, ids(1), [rec(1)]);
    store.page(7, OBJ, {}, [rec(1)]);
    expect(writes).toEqual([]);
  });

  it("forgets listed records nobody reads any more", () => {
    const { sql, store } = setup("a", "b");
    listAll(store, [0, 1], [rec(1), rec(2)]);
    store.page(0, OBJ, {}, [rec(2)]);
    store.page(1, OBJ, {}, [rec(2)]);
    store.gains(OBJ);
    expect(sql.exec("SELECT id FROM sf_records")).toEqual([{ id: id(2) }]);
  });
});

describe("answers", () => {
  it("count at once, for the ids asked and the slot asking", () => {
    const { store } = setup("a", "b");
    listAll(store, [0, 1], [rec(1), rec(2), rec(3)]);
    listAll(store, [0], [rec(1), rec(2), rec(3), rec(4)]);
    store.answered(1, OBJ, ids(1, 2, 4), [rec(2), rec(4)]);
    expect(plain(store.lots(OBJ))).toEqual([
      { spaces: [], readers: [0], records: 1 },
      { spaces: [], readers: [0, 1], records: 3 },
    ]);
  });

  it("ask everyone about a new record first", () => {
    const { store } = setup("a", "b");
    store.answered(0, OBJ, ids(1), [rec(1)]);
    expect(store.toCheck(OBJ, 10)).toEqual([rec(1)]);
    expect(store.lots(OBJ)).toEqual([]);
    store.answered(1, OBJ, ids(1), []);
    expect(store.toCheck(OBJ, 10)).toEqual([]);
    expect(plain(store.lots(OBJ, "changed"))).toEqual([{ spaces: [], readers: [0], records: 1 }]);
  });

  it("ask everyone again when the record changed once more", () => {
    const { store } = setup("a", "b", "c");
    listAll(store, [0, 1, 2], [rec(1)]);
    store.check(OBJ, ids(1));
    store.answered(0, OBJ, ids(1), [rec(1, 2)]);
    store.answered(1, OBJ, ids(1), [rec(1, 3)]);
    store.answered(2, OBJ, ids(1), [rec(1, 3)]);
    // a answered about version 2.
    expect(store.toCheck(OBJ, 10)).toEqual([rec(1, 3)]);
    store.answered(0, OBJ, ids(1), []);
    expect(store.toCheck(OBJ, 10)).toEqual([]);
    expect(plain(store.lots(OBJ))).toEqual([{ spaces: [], readers: [1, 2], records: 1 }]);
  });

  it("find a deleted record read by nobody", () => {
    const { store } = setup("a", "b");
    listAll(store, [0, 1], [rec(1), rec(2)]);
    const s = put(store, [0, 1], [rec(1), rec(2)]);
    store.check(OBJ, ids(1));
    for (const slot of [0, 1]) store.answered(slot, OBJ, ids(1), []);
    expect(plain(store.lots(OBJ, "changed"))).toEqual([
      { spaces: [s.id], readers: [], records: 1 },
    ]);
    expect(planNow(store)).toMatchObject({ narrow: [], widen: [] });
    store.forget(OBJ, ids(1));
    expect(spaceOf(store, s.id).records).toBe(1);
  });

  it("leave nothing to do for a record that had not changed", () => {
    const { store } = setup("a", "b");
    listAll(store, [0, 1], [rec(1)]);
    put(store, [0, 1], [rec(1)]);
    store.check(OBJ, ids(1));
    for (const slot of [0, 1]) store.answered(slot, OBJ, ids(1), [rec(1)]);
    expect(store.lots(OBJ, "changed")).toEqual([]);
  });

  it("wait for nobody when nobody can be asked", () => {
    const { store } = setup("a", "b");
    listAll(store, [0, 1], [rec(1)]);
    store.check(OBJ, ids(1));
    store.answered(0, OBJ, ids(1), [rec(1)]);
    connect(store);
    expect(store.toCheck(OBJ, 10)).toEqual([]);
  });

  it("lists at most the limit to check", () => {
    const { store } = setup("a", "b");
    store.answered(0, OBJ, ids(1, 2, 3), [rec(1), rec(2), rec(3)]);
    expect(store.toCheck(OBJ, 2)).toEqual([rec(1), rec(2)]);
  });
});

describe("an edit that changes who reads", () => {
  /** S{a} holds record 1 at version 1; b can read version 2. */
  function edited() {
    const { store } = setup("a", "b");
    listAll(store, [0], [rec(1)]);
    return { store, s: put(store, [0], [rec(1)]) };
  }
  const v2 = { [id(1)]: at(2) };

  it.each([[[1, 0]], [[0, 1]]])("shows nobody new the old version (asked: %j)", (order) => {
    const { store, s } = edited();
    store.answered(order[0]!, OBJ, ids(1), [rec(1, 2)]);
    expect(plain(store.lots(OBJ))).toEqual([{ spaces: [s.id], readers: [0], records: 1 }]);
    expect(planNow(store)).toMatchObject({ narrow: [], widen: [], held: [] });
    store.answered(order[1]!, OBJ, ids(1), [rec(1, 2)]);
    const held = [{ space: s.id, readers: bits.of([0, 1]) }];
    expect(planNow(store)).toMatchObject({ narrow: [], widen: [], held, homes: [{ to: [s.id] }] });

    // Rewritten in place first. A write under way is not a current copy either.
    const [lot] = store.lots(OBJ, "changed");
    expect(lot).toMatchObject({ old: [s.id] });
    expect(store.inLot(OBJ, lot!, 10)).toEqual([rec(1, 2)]);
    store.willWrite(OBJ, ids(1), [s.id]);
    expect(planNow(store)).toMatchObject({ widen: [], held });
    store.placed(OBJ, ids(1), s.id, v2);
    expect(store.inLot(OBJ, lot!, 10)).toEqual([]);
    // Were there a crash now, the changed lots still show that b is owed it.
    const changed = planObject(store.lots(OBJ, "changed"), store.spaces(OBJ), {
      full: bits.of([0, 1]),
    });
    expect(changed).toMatchObject({ widen: held, held: [] });
    store.setReaders(changed.widen);
    expect(store.lots(OBJ, "changed")).toEqual([]);
  });

  it("takes the old copy from who lost it, before everyone has answered", () => {
    const { store } = setup("a", "b");
    listAll(store, [0, 1], [rec(1), rec(2)]);
    const s = put(store, [0, 1], [rec(1), rec(2)]);
    store.page(0, OBJ, {}, [rec(1, 2), rec(2)]);
    expect(store.mustLeave(OBJ, 10)).toEqual([]);
    store.page(1, OBJ, {}, [rec(2)]);
    expect(store.mustLeave(OBJ, 10)).toEqual([{ ids: ids(1), from: [s.id] }]);
    store.willWrite(OBJ, ids(1), [s.id]);
    expect(store.mustLeave(OBJ, 10)).toEqual([{ ids: ids(1), from: [s.id] }]);
    store.left(OBJ, ids(1), [s.id]);
    expect(store.mustLeave(OBJ, 10)).toEqual([]);
    expect(spaceOf(store, s.id).records).toBe(1);
    // It still waits, and is written for a once checked.
    expect(store.toCheck(OBJ, 10)).toEqual([rec(1, 2)]);
    expect(store.lots(OBJ, "changed")).toEqual([]);
    store.answered(0, OBJ, ids(1), [rec(1, 2)]);
    store.answered(1, OBJ, ids(1), []);
    const [lot] = store.lots(OBJ, "changed");
    expect(plain([lot!])).toEqual([{ spaces: [], readers: [0], records: 1 }]);
    expect(store.inLot(OBJ, lot!, 10)).toEqual([rec(1, 2)]);
  });

  it("leaves a waiting record where a narrowed space already took the reader away", () => {
    const { store } = setup("a", "b");
    listAll(store, [0, 1], [rec(1), rec(2), rec(3)]);
    const s = put(store, [0, 1], [rec(1), rec(2), rec(3)]);
    store.check(OBJ, ids(1, 2, 3));
    store.page(1, OBJ, {}, []);
    expect(store.mustLeave(OBJ, 2)).toEqual([{ ids: ids(1, 2), from: [s.id] }]);
    const { narrow } = planNow(store);
    expect(narrow).toEqual([{ space: s.id, readers: bits.of([0]) }]);
    store.setReaders(narrow);
    expect(store.mustLeave(OBJ, 10)).toEqual([]);
  });
});

describe("placing", () => {
  it("keeps every space a record may be in until it is placed", () => {
    const { store } = setup("a", "b");
    listAll(store, [0], [rec(1)]);
    const s = put(store, [0], [rec(1)]);
    const next = store.addSpace(OBJ, "full");
    store.willWrite(OBJ, ids(1), [next.id]);
    const [lot] = store.lots(OBJ, "changed");
    expect(plain([lot!])).toEqual([{ spaces: [s.id, next.id], readers: [0], records: 1 }]);
    // Whether the new one has it is not known.
    expect(store.inLot(OBJ, lot!, 10)).toEqual([rec(1)]);
    expect(store.spaces().map((x) => x.records)).toEqual([1, 1]);
    store.placed(OBJ, ids(1), next.id, { [id(1)]: at(1) }, [s.id]);
    // It is in the first one until that is known to be done: then what is there is no copy to keep.
    expect(store.lots(OBJ, "changed")).toMatchObject([{ spaces: [s.id, next.id], old: [s.id] }]);
    store.left(OBJ, ids(1), [s.id]);
    // It stays changed until its space has its readers.
    expect(store.lots(OBJ, "changed")).toHaveLength(1);
    store.setReaders([{ space: next.id, readers: bits.of([0]) }]);
    expect(store.lots(OBJ, "changed")).toEqual([]);
    expect(plain(store.lots(OBJ))).toEqual([{ spaces: [next.id], readers: [0], records: 1 }]);
    expect(store.spaces().map((x) => x.records)).toEqual([0, 1]);
  });

  it("does not take a copy for current once a deletion may have begun", () => {
    const { store } = setup("a");
    listAll(store, [0], [rec(1)]);
    const s = put(store, [0], [rec(1)]);
    expect(store.lots(OBJ)[0]!.old).toBeUndefined();
    store.willWrite(OBJ, ids(1), [s.id]);
    expect(store.lots(OBJ, "changed")).toMatchObject([{ spaces: [s.id], old: [s.id] }]);
  });

  it("knows of each copy by itself whether it is current", () => {
    const { store } = setup("a", "b");
    store.setView(1, OBJ, LESS);
    listAll(store, [0, 1], [rec(1)]);
    const [full, less] = [put(store, [0], [rec(1)]), put(store, [1], [rec(1)], "less")];
    expect(store.lots(OBJ, "changed")).toEqual([]);
    for (const slot of [0, 1]) store.answered(slot, OBJ, ids(1), [rec(1, 2)]);
    expect(store.lots(OBJ, "changed")).toMatchObject([{ old: [full.id, less.id] }]);
    store.placed(OBJ, ids(1), full.id, { [id(1)]: at(2) });
    expect(store.lots(OBJ, "changed")).toMatchObject([{ old: [less.id] }]);
    // One pear made again is to be written again, and no other.
    store.placed(OBJ, ids(1), less.id, { [id(1)]: at(2) });
    expect(store.lots(OBJ, "changed")).toEqual([]);
    store.missing(full.key);
    store.found(full.key);
    expect(store.lots(OBJ, "changed")).toMatchObject([{ old: [full.id] }]);
  });

  it("keeps a record changed when its readers or contents are not those placed", () => {
    const { store } = setup("a", "b");
    listAll(store, [0, 1], [rec(1), rec(2)]);
    const s = store.addSpace(OBJ, "full");
    store.willWrite(OBJ, ids(1, 2), [s.id]);
    store.page(1, OBJ, {}, [rec(2)]);
    const stamps = { [id(1)]: at(1), [id(2)]: at(0) };
    store.placed(OBJ, ids(1, 2), s.id, stamps);
    store.setReaders([{ space: s.id, readers: bits.of([0, 1]) }]);
    expect(store.lots(OBJ, "changed").reduce((n, l) => n + l.records, 0)).toBe(2);
  });

  it("gives the changed records of a lot, or all of them", () => {
    const { store } = setup("a");
    listAll(store, [0], [rec(1), rec(2), rec(3)]);
    put(store, [0], [rec(1), rec(2), rec(3)]);
    store.answered(0, OBJ, ids(2), [rec(2, 2)]);
    const [changed] = store.lots(OBJ, "changed");
    expect(changed!.records).toBe(1);
    expect(store.inLot(OBJ, changed!, 10)).toEqual([rec(2, 2)]);
    const [current, old] = store.lots(OBJ);
    expect(store.inLot(OBJ, old!, 10)).toEqual([rec(2, 2)]);
    expect(store.inLot(OBJ, current!, 10)).toHaveLength(2);
    expect(store.inLot(OBJ, current!, 1)).toHaveLength(1);
  });

  it("needs no call for each record when a whole space gains a reader", () => {
    const { store } = setup("a", "b");
    listAll(store, [0], [rec(1), rec(2)]);
    put(store, [0], [rec(1), rec(2)]);
    listAll(store, [1], [rec(1), rec(2)]);
    expect(store.lots(OBJ, "changed")[0]!.records).toBe(2);
    const plan = planNow(store);
    expect(plan.homes).toMatchObject([{ to: plan.homes[0]!.lot.spaces }]);
    expect(plan.homes[0]!.lot.old).toBeUndefined();
    store.setReaders(plan.widen);
    expect(store.lots(OBJ, "changed")).toEqual([]);
  });

  it("does not take up a record that is too large to copy again and again", () => {
    const { store } = setup("a");
    listAll(store, [0], [rec(1)]);
    store.leaveOut(OBJ, ids(1), "full", { [id(1)]: at(1) });
    expect(store.lots(OBJ, "changed")).toEqual([]);
  });

  it("has nothing to do for one too large, in no space, whoever comes to read it or stops", () => {
    const { store } = setup("a", "b", "c");
    listAll(store, [0, 1], [rec(1)]);
    store.leaveOut(OBJ, ids(1), "full", { [id(1)]: at(1) });
    const changed = () => store.lots(OBJ, "changed");
    store.page(0, OBJ, {}, []);
    expect(changed()).toEqual([]);
    listAll(store, [0, 1], [rec(1)]);
    expect(changed()).toEqual([]);
    store.answered(2, OBJ, ids(1), [rec(1)]);
    expect(changed()).toEqual([]);
    store.check(OBJ, ids(1));
    for (const slot of [0, 1, 2]) store.answered(slot, OBJ, ids(1), slot ? [rec(1)] : []);
    expect(changed()).toEqual([]);
    // Someone lost it while it was being placed.
    store.leaveOut(OBJ, ids(1), "full", { [id(1)]: at(1) });
    expect(changed()).toEqual([]);
    store.answered(1, OBJ, ids(1), [rec(1, 2)]);
    for (const slot of [0, 2]) store.answered(slot, OBJ, ids(1), []);
    expect(changed()).toHaveLength(1);
  });

  it("refuses to write to a space it does not know, and changes nothing", () => {
    const { store, writes } = setup("a");
    listAll(store, [0], [rec(1)]);
    writes.length = 0;
    expect(() => store.willWrite(OBJ, ids(1), [99])).toThrow(/99/);
    expect(writes).toEqual([]);
  });

  it("keeps what is listed of a record it is told to forget, for its new readers", () => {
    const { store } = setup("a", "b");
    listAll(store, [0], [rec(1)]);
    const s = put(store, [0], [rec(1)]);
    store.page(1, OBJ, {}, [rec(1)]);
    store.page(0, OBJ, {}, []);
    store.forget(OBJ, ids(1));
    expect(spaceOf(store, s.id).records).toBe(0);
    store.gains(OBJ);
    expect(plain(store.lots(OBJ, "changed"))).toEqual([{ spaces: [], readers: [1], records: 1 }]);
  });

  it("drops only empty spaces", () => {
    const { store } = setup("a");
    listAll(store, [0], [rec(1)]);
    const full = put(store, [0], [rec(1)]);
    const empty = store.addSpace(OBJ, "full");
    expect(empty).toMatchObject({ object: OBJ, view: "full", readers: "", records: 0 });
    expect(store.emptySpaces(10)).toEqual([empty]);
    store.dropSpaces([full.id, empty.id]);
    expect(store.spaces().map((s) => s.id)).toEqual([full.id]);
    expect(store.addSpace(OBJ, "full").id).toBeGreaterThan(empty.id);
  });
});

describe("a change that is not stored yet", () => {
  /** Record 1 is in S{a}, b gains it, and there is a crash before S is widened. */
  function gained() {
    const { store } = setup("a", "b");
    listAll(store, [0], [rec(1)]);
    put(store, [0], [rec(1)]);
    store.page(1, OBJ, {}, [rec(1)]);
    store.gains(OBJ);
    expect(store.lots(OBJ, "changed")).toHaveLength(1);
    return store;
  }

  it("is owed no more once the member who gained leaves", () => {
    const store = gained();
    connect(store, "a");
    expect(store.lots(OBJ, "changed")).toEqual([]);
  });

  it("is owed no more once that member sees nothing of the object", () => {
    const store = gained();
    store.setView(1, OBJ, null);
    expect(store.lots(OBJ, "changed")).toEqual([]);
  });

  it("is no loss any more either once a change of view took the reader out", () => {
    const { store } = setup("a", "b");
    listAll(store, [0, 1], [rec(1)]);
    put(store, [0, 1], [rec(1)]);
    store.page(1, OBJ, {}, []);
    expect(store.lots(OBJ, "changed")).toHaveLength(1);
    store.setView(1, OBJ, LESS);
    expect(store.lots(OBJ, "changed")).toEqual([]);
  });
});

describe("connections", () => {
  it("lists a space to apply when a member's connection goes, and leaves records alone", () => {
    const { store, writes } = setup("a", "b");
    listAll(store, [0, 1], [rec(1), rec(2)]);
    const s = put(store, [0, 1], [rec(1), rec(2)]);
    expect(store.beginApply(s.key)!.users).toEqual([did("a"), did("b")]);
    writes.length = 0;
    connect(store, "a");
    expect(store.toApply(10)).toEqual([s.key]);
    expect(store.beginApply(s.key)!.users).toEqual([did("a")]);
    expect(writes.filter((w) => w.includes("sf_records"))).toEqual([]);
    expect(planNow(store)).toMatchObject({ narrow: [], widen: [], homes: [{ to: [s.id] }] });
  });

  it("deletes a record only a gone connection read, which its space shows", () => {
    const { store } = setup("a", "b");
    listAll(store, [1], [rec(1)]);
    const s = put(store, [1], [rec(1)]);
    connect(store, "a");
    expect(store.lots(OBJ, "changed")).toEqual([]);
    expect(store.spaces(OBJ)).toMatchObject([{ id: s.id, readers: "", records: 1 }]);
    expect(plain(store.lots(OBJ))).toEqual([{ spaces: [s.id], readers: [], records: 1 }]);
    expect(planNow(store).homes.map((h) => h.to)).toEqual([[]]);
    expect(store.inLot(OBJ, store.lots(OBJ)[0]!, 10)).toHaveLength(1);
  });

  it("puts records with the same live readers in one lot", () => {
    const { store } = setup("a", "b");
    listAll(store, [0], [rec(1)]);
    listAll(store, [1], [rec(2)]);
    listAll(store, [0], [rec(1), rec(2)]);
    connect(store, "a");
    const lots = store.lots(OBJ);
    expect(plain(lots)).toEqual([{ spaces: [], readers: [0], records: 2 }]);
    expect(store.inLot(OBJ, lots[0]!, 10).map((r) => r.id).sort()).toEqual(ids(1, 2));
  });

  it("gives a returning connection a new slot", () => {
    const { store } = setup("a", "b");
    connect(store, "a");
    expect(connect(store, "a", "b")).toEqual([
      { slot: 0, id: "c-a", member: did("a") },
      { slot: 2, id: "c-b", member: did("b") },
    ]);
    connect(store);
    expect(connect(store, "a")[0]!.slot).toBe(3);
  });

  it("uses one connection a member, the oldest", () => {
    const { store } = setup();
    const sync = (...conns: string[]) =>
      store.syncConnections(conns.map((c) => ({ id: c, member: did("a") })));
    const counting = () => store.connections().filter((c) => c.counts).map((c) => c.id);
    sync("one", "two", "three");
    // Not known to belong to the org yet.
    expect(counting()).toEqual([]);
    store.learn(0, { org: "00D000000000002AAA", user: "u" });
    store.learn(2, { org: ORG, user: "u" });
    expect(counting()).toEqual(["three"]);
    store.learn(1, { org: ORG, user: "u", email: "a@example.com", name: "A" });
    expect(counting()).toEqual(["two"]);
    expect(store.connections()[1]).toEqual({
      slot: 1,
      id: "two",
      member: did("a"),
      org: ORG,
      user: "u",
      email: "a@example.com",
      name: "A",
      counts: true,
    });
    sync("three");
    expect(counting()).toEqual(["three"]);
  });

  it("does not count what a connection listed before another took its place", () => {
    const { store } = setup();
    const both = ["one", "two"].map((c) => ({ id: c, member: did("a") }));
    store.syncConnections(both);
    store.learn(1, { org: ORG, user: "u" });
    store.setView(1, OBJ, FULL);
    listAll(store, [1], [rec(1)]);
    store.learn(0, { org: ORG, user: "u" });
    expect(store.lots(OBJ)).toEqual([]);
    store.setView(1, OBJ, FULL);
    expect(store.views(OBJ)).toEqual([]);
    store.syncConnections(both.slice(1));
    store.setView(1, OBJ, FULL);
    expect(store.lots(OBJ)).toEqual([]);
  });

  it("gives a connection that signed in as someone else a new slot", () => {
    const { store } = setup("a");
    listAll(store, [0], [rec(1)]);
    const s = put(store, [0], [rec(1)]);
    store.learn(0, { org: ORG, user: "someone-else" });
    expect(store.connections()).toMatchObject([{ slot: 1, id: "c-a", counts: true }]);
    expect(store.beginApply(s.key)!.users).toEqual([]);
  });

  it("keeps an error until it is cleared", () => {
    const { store } = setup("a");
    store.setError(0, "API off");
    expect(store.connections()[0]!.error).toBe("API off");
    store.setError(0, null);
    expect(store.connections()[0]!.error).toBeUndefined();
  });
});

describe("views", () => {
  it("take a member out of the spaces of the view they leave, and move no one else", () => {
    const { store } = setup("a", "b");
    listAll(store, [0, 1], [rec(1)]);
    const s = put(store, [0, 1], [rec(1)]);
    store.setView(1, OBJ, LESS);
    expect(store.beginApply(s.key)!.users).toEqual([did("a")]);
    expect(planNow(store).homes.map((h) => h.to)).toEqual([[s.id, `new:less:${bits.of([1])}`]]);
    // Back again: what was put in the space meanwhile was not for them.
    store.setView(1, OBJ, FULL);
    expect(store.beginApply(s.key)!.users).toEqual([did("a")]);
  });

  it("are listed again before they read anything, after there was none", () => {
    const { store } = setup("a", "b");
    listAll(store, [0, 1], [rec(1), rec(2)]);
    const s = put(store, [0, 1], [rec(1), rec(2)]);
    store.setView(1, OBJ, null);
    expect(plain(store.lots(OBJ))).toEqual([{ spaces: [s.id], readers: [0], records: 2 }]);
    store.setView(1, OBJ, FULL);
    expect(plain(store.lots(OBJ))).toEqual([{ spaces: [s.id], readers: [0], records: 2 }]);
    store.page(1, OBJ, {}, [rec(2)]);
    store.gains(OBJ);
    expect(plain(store.lots(OBJ))).toEqual([
      { spaces: [s.id], readers: [0], records: 1 },
      { spaces: [s.id], readers: [0, 1], records: 1 },
    ]);
  });

  it("come with their slots, describe, and the dropped fields all of them drop", () => {
    const { store, writes } = setup("a", "b");
    const d = {
      name: OBJ,
      label: "Konto 😀é".repeat(300_000),
      custom: false,
      queryable: true,
      fields: [],
    } as Describe;
    store.setView(0, OBJ, FULL, d);
    store.setView(1, OBJ, { ...FULL, dropped: ["F", "H"] }, { ...d, label: "Account" });
    expect(store.views(OBJ)).toEqual([{ ...FULL, slots: bits.of([0, 1]) }]);
    expect(store.describe(OBJ, "full")).toEqual(d);
    expect(store.describe(OBJ, "none")).toBeUndefined();
    writes.length = 0;
    store.setView(0, OBJ, FULL, d);
    expect(writes).toEqual([]);
    store.setView(0, OBJ, LESS);
    store.setView(1, OBJ, FULL, { ...d, label: "Account" });
    expect(store.views(OBJ).map((v) => v.hash)).toEqual(["full", "less"]);
    expect(store.describe(OBJ, "full")!.label).toBe("Account");
    expect(store.describe(OBJ, "less")).toBeUndefined();
  });

  it("keep of a describe what makes the same object record and values", () => {
    const { store } = setup("a");
    const d: Describe = {
      name: OBJ,
      label: "Account",
      labelPlural: "Accounts",
      keyPrefix: "001",
      custom: false,
      queryable: true,
      urls: { describe: "/x" },
      childRelationships: [{ childSObject: "Secret__c" }],
      recordTypeInfos: [{ name: "Main", recordTypeId: "012", active: true, urls: {} }],
      fields: [
        { name: "Amount", type: "currency", label: "Amount", scale: 2, soapType: "xsd:double" },
        { name: "F", type: "string", calculated: true, calculatedFormula: "Secret__c" },
        {
          name: "Id",
          type: "picklist",
          picklistValues: [{ value: "a", label: "A", active: true, validFor: "x" }],
        },
      ],
    };
    store.setView(0, OBJ, FULL, d);
    const kept = store.describe(OBJ, "full")!;
    expect(JSON.stringify(kept)).not.toMatch(/Secret__c|soapType|validFor|urls/);
    expect(objectRecord(kept, FULL)).toEqual(objectRecord(d, FULL));
    expect(recordValue(kept, { Amount: 5 })).toEqual(recordValue(d, { Amount: 5 }));
  });

  it("keep their spaces when renamed, whose records are then written again", () => {
    const { store } = setup("a", "b");
    listAll(store, [0, 1], [rec(1), rec(2)]);
    const s = put(store, [0, 1], [rec(1)]);
    const more: View = { ...FULL, hash: "more", fields: [...FULL.fields, "Z"] };
    store.renameView(OBJ, "full", "more");
    for (const slot of [0, 1]) store.setView(slot, OBJ, more);
    expect(spaceOf(store, s.id)).toMatchObject({ view: "more", settled: true });
    expect(store.beginApply(s.key)!.users).toHaveLength(2);
    expect(store.views(OBJ)).toEqual([{ ...more, slots: bits.of([0, 1]) }]);
    const lot = store.lots(OBJ, "changed").find((l) => l.spaces.length)!;
    expect(store.inLot(OBJ, lot, 10)).toEqual([rec(1)]);
  });
});

describe("renaming a view", () => {
  it("joins a view that is there already", () => {
    const { store } = setup("a", "b");
    const d = { name: OBJ, label: "x", custom: false, queryable: true, fields: [] } as Describe;
    store.setView(0, OBJ, FULL, d);
    store.setView(1, OBJ, LESS, d);
    listAll(store, [0, 1], [rec(1)]);
    const s = put(store, [1], [rec(1)], "less");
    store.renameView(OBJ, "less", "full");
    expect(store.views(OBJ)).toMatchObject([{ ...FULL, slots: bits.of([0, 1]) }]);
    expect(store.beginApply(s.key)!.users).toEqual([did("b")]);
    expect(spaceOf(store, s.id).view).toBe("full");
  });
});

describe("spaces and pear", () => {
  function withSpace() {
    const s = setup("a", "b");
    listAll(s.store, [0, 1], [rec(1)]);
    return { ...s, space: put(s.store, [0, 1], [rec(1)]) };
  }

  it("lists new readers until applied names their version", () => {
    const { store, space } = withSpace();
    expect(store.toApply(10)).toEqual([]);
    store.setReaders([{ space: space.id, readers: bits.of([0]) }]);
    const first = store.beginApply(space.key)!;
    expect(first.users).toEqual([did("a")]);
    store.setReaders([{ space: space.id, readers: bits.of([1]) }]);
    store.applied(space.key, first.version);
    expect(store.toApply(10)).toEqual([space.key]);
    expect(spaceOf(store, space.id).settled).toBe(false);
    store.applied(space.key, store.beginApply(space.key)!.version);
    // An older one that reports late changes nothing.
    store.applied(space.key, first.version);
    expect(store.toApply(10)).toEqual([]);
    expect(spaceOf(store, space.id).settled).toBe(true);
    // The same readers again are no change.
    store.setReaders([{ space: space.id, readers: bits.of([1]) }]);
    expect(store.toApply(10)).toEqual([]);
  });

  it("never stores a reader who has no view of the space", () => {
    const { store, space } = withSpace();
    store.setView(1, OBJ, LESS);
    store.setReaders([{ space: space.id, readers: bits.of([0, 1, 5]) }]);
    expect(spaceOf(store, space.id).readers).toBe(bits.of([0]));
  });

  it("knows nothing of a space that is not there", () => {
    const { store } = setup("a");
    expect(store.beginApply("none")).toBeUndefined();
    expect(store.beginApply("none")).toBeUndefined();
    store.applied("none", 1);
    store.missing("none");
    store.found("none");
    expect(store.spaces()).toEqual([]);
  });

  it("is settled until readers are about to be given, then once the latest are", () => {
    const { store } = setup("a", "b");
    const { id: sid, key } = store.addSpace(OBJ, "full");
    const settled = () => spaceOf(store, sid).settled;
    expect(settled()).toBe(true);
    store.setReaders([{ space: sid, readers: bits.of([0, 1]) }]);
    expect(store.toApply(10)).toEqual([key]);
    expect(settled()).toBe(true);
    // Pear may have them from here on, whether or not applied is ever called.
    const { version } = store.beginApply(key)!;
    expect(settled()).toBe(false);
    store.setReaders([{ space: sid, readers: bits.of([0]) }]);
    expect(settled()).toBe(false);
    store.applied(key, version);
    expect(settled()).toBe(false);
    store.applied(key, store.beginApply(key)!.version);
    expect(settled()).toBe(true);
  });

  it("gives readers out with a generation of their own, a newer one for newer readers", () => {
    const { store, state } = setup("a", "b");
    const { id: sid, key } = store.addSpace(OBJ, "full");
    store.setReaders([{ space: sid, readers: bits.of([0, 1]) }]);
    const first = store.beginApply(key)!;
    expect(first.users).toEqual([did("a"), did("b")]);
    store.setReaders([{ space: sid, readers: bits.of([0]) }]);
    const second = store.beginApply(key)!;
    expect(second.users).toEqual([did("a")]);
    expect(second.gen).toBeGreaterThan(first.gen);
    expect(second.version).toBeGreaterThan(first.version);
    // The guard's own: the older one can land no more once the newer did.
    expect(state.claimGeneration(key, second.gen)).toBe(true);
    expect(state.claimGeneration(key, first.gen)).toBe(false);
    // The older one under way, or done, does not settle the space.
    store.applied(key, first.version);
    expect(spaceOf(store, sid).settled).toBe(false);
    expect(store.toApply(10)).toEqual([key]);
  });

  it("only marks a space pear says it does not have", () => {
    const { store, space, writes } = withSpace();
    store.missing(space.key);
    expect(store.missingSpaces(10).map((s) => s.id)).toEqual([space.id]);
    expect(store.toApply(10)).toEqual([space.key]);
    expect(spaceOf(store, space.id)).toMatchObject({ settled: false, records: 1 });
    expect(store.lots(OBJ, "changed")).toEqual([]);
    writes.length = 0;
    store.missing(space.key);
    expect(writes).toEqual([]);
    // Even once its latest readers are said to be applied.
    store.applied(space.key, store.beginApply(space.key)!.version);
    expect(spaceOf(store, space.id).settled).toBe(false);
  });

  it("takes a space that was missing for made again and for there all along", () => {
    const { store, space } = withSpace();
    const other = put(store, [0, 1], [rec(2)]);
    store.missing(space.key);
    store.found(space.key);
    expect(store.missingSpaces(10)).toEqual([]);
    // Pear may have readers we do not know of, or none.
    expect(store.toApply(10)).toEqual([space.key]);
    expect(spaceOf(store, space.id).settled).toBe(false);
    // It may be empty.
    const lots = store.lots(OBJ, "changed").filter((l) => !l.spaces.includes(other.id));
    expect(plain(lots)).toEqual([{ spaces: [space.id], readers: [0, 1], records: 1 }]);
    expect(store.inLot(OBJ, lots[0]!, 10)).toEqual([rec(1)]);
    applyAll(store);
    expect(spaceOf(store, space.id).settled).toBe(true);
  });

  it("counts a space that never had readers as given some, once it was missing", () => {
    const { store } = setup("a");
    const { id: sid, key } = store.addSpace(OBJ, "full");
    store.missing(key);
    store.found(key);
    expect(spaceOf(store, sid).settled).toBe(false);
    expect(store.toApply(10)).toEqual([key]);
  });
});

describe("a full placement", () => {
  it("is owed for its object from when it begins until it ends", () => {
    const { store } = setup("a");
    expect(store.beginPlacing(OBJ, false)).toBe(false);
    expect(store.owedPlacings()).toEqual([]);
    expect(store.beginPlacing(OBJ, true)).toBe(true);
    expect(store.owedPlacings()).toEqual([OBJ]);
    expect(store.beginPlacing(OBJ, false)).toBe(true);
    expect(store.beginPlacing("Case", false)).toBe(false);
    store.endPlacing(OBJ);
    expect(store.beginPlacing(OBJ, false)).toBe(false);
  });

  it("is owed when a view changes or goes, as that flags no record", () => {
    const { store } = setup("a", "b");
    store.setView(0, OBJ, FULL);
    expect(store.owedPlacings()).toEqual([]);
    store.setView(0, OBJ, LESS);
    expect(store.owedPlacings()).toEqual([OBJ]);
    store.endPlacing(OBJ);
    connect(store, "a");
    expect(store.owedPlacings()).toEqual([OBJ]);
  });
});

describe("removing an object", () => {
  it("forgets its records and spaces, and no other's", () => {
    const { store } = setup("a");
    listAll(store, [0], [rec(1)]);
    put(store, [0], [rec(1)]);
    store.addSpace(OBJ, "full", "schema");
    const other = store.addSpace("Case", "full");
    store.beginPlacing(OBJ, true);
    store.forgetObject(OBJ);
    expect(store.spaces()).toEqual([other]);
    expect(store.schemaSpaces()).toEqual([]);
    expect(store.lots(OBJ)).toEqual([]);
    expect(store.owedPlacings()).toEqual([]);
  });
});

describe("spaces of object records", () => {
  it("are kept apart from the records', and otherwise like any space", () => {
    const { store } = setup("a", "b");
    const s = store.addSpace(OBJ, "full", "schema");
    expect(s).toMatchObject({ view: "full", schema: true, settled: true });
    expect(store.schemaSpaces(OBJ)).toEqual([s]);
    expect(store.schemaSpaces("Case")).toEqual([]);
    expect(store.spaces()).toEqual([]);
    expect(store.emptySpaces(10)).toEqual([]);
    store.setReaders([{ space: s.id, readers: bits.of([0, 1]) }]);
    expect(store.toApply(10)).toEqual([s.key]);
    applyAll(store);
    connect(store, "a");
    expect(store.beginApply(s.key)!.users).toEqual([did("a")]);
    expect(store.toApply(10)).toEqual([s.key]);
    store.missing(s.key);
    expect(store.missingSpaces(10)).toMatchObject([{ id: s.id, schema: true }]);
    store.found(s.key);
    expect(store.missingSpaces(10)).toEqual([]);
  });

  it("know what their record was, until they were missing", () => {
    const { store } = setup("a");
    const s = store.addSpace(OBJ, "full", "schema");
    const holds = () => store.schemaSpaces(OBJ)[0]!.holds;
    expect(holds()).toBe("");
    store.setHolds(s.id, "a hash");
    expect(holds()).toBe("a hash");
    store.missing(s.key);
    store.found(s.key);
    expect(holds()).toBe("");
  });

  it("are to be deleted once no connection has their view", () => {
    const { store } = setup("a", "b");
    const s = store.addSpace(OBJ, "full", "schema");
    store.setView(0, OBJ, LESS);
    expect(store.unusedSchemaSpaces(10)).toEqual([]);
    store.setView(1, OBJ, LESS);
    expect(store.unusedSchemaSpaces(10).map((x) => x.id)).toEqual([s.id]);
    store.dropSpaces([s.id]);
    expect(store.schemaSpaces()).toEqual([]);
    const next = store.addSpace(OBJ, "less", "schema");
    store.setOrg(null);
    expect(store.unusedSchemaSpaces(10).map((x) => x.id)).toEqual([next.id]);
  });

  it("follow a renamed view, unless it has one", () => {
    const { store } = setup("a", "b");
    const s = store.addSpace(OBJ, "full", "schema");
    store.renameView(OBJ, "full", "more");
    expect(store.schemaSpaces(OBJ)).toMatchObject([{ id: s.id, view: "more" }]);
    store.setView(1, OBJ, LESS);
    const other = store.addSpace(OBJ, "less", "schema");
    store.setReaders([{ space: other.id, readers: bits.of([1]) }]);
    store.renameView(OBJ, "less", "more");
    expect(store.unusedSchemaSpaces(10)).toMatchObject([{ id: other.id, readers: "" }]);
  });
});

describe("settings", () => {
  it("starts with no org and no objects", () => {
    const sql = memorySql();
    const store = new SalesforceStore(sql, new GroupState(sql));
    expect(store.org()).toBeUndefined();
    expect(store.objects()).toEqual([]);
    store.setObjects(["Case", "Case", "Lead"]);
    expect(store.objects()).toEqual(["Case", "Lead"]);
    store.setObjects([]);
    expect(store.objects()).toEqual([]);
  });

  it("forgets the choice of objects with the org it was made for", () => {
    const { store } = setup("a");
    store.setObjects(["Case", "Old__c"]);
    store.setOrg(store.org()!);
    expect(store.objects()).toEqual(["Case", "Old__c"]);
    store.setOrg("00D000000000002AAA");
    expect(store.objects()).toEqual([]);
  });

  it("replaces only the org that was seen", () => {
    const sql = memorySql();
    const store = new SalesforceStore(sql, new GroupState(sql));
    const [one, two] = ["00D000000000001AAA", "00D000000000002AAA"];
    expect(store.pickOrg(one, null)).toBe(true);
    // Whoever picks this one saw none.
    expect(store.pickOrg(two, null)).toBe(false);
    expect(store.org()).toBe(one);
    expect(store.pickOrg(two, one)).toBe(true);
    expect(store.pickOrg(one, one)).toBe(false);
    expect(store.org()).toBe(two);
  });

  it("saves a choice only in place of the one that was seen, and in its org", () => {
    const { store } = setup("a");
    const org = store.org()!;
    store.setObjects(["Case", "Lead"]);
    const other = "00D000000000002AAA";
    expect(store.choose(["Task"], { org, objects: ["Case"] }, { Task: 1 })).toBe(false);
    expect(store.choose(["Task"], { org, objects: ["Case", "Lead", "Asset"] })).toBe(false);
    expect(store.choose(["Task"], { org: other, objects: ["Case", "Lead"] })).toBe(false);
    expect(store.choose(["Task"], { objects: ["Case", "Lead"] })).toBe(false);
    expect(store.objects()).toEqual(["Case", "Lead"]);
    expect(store.schedule.counts()).toEqual({});
    // The page has them in another order.
    expect(store.choose(["Task"], { org, objects: ["Lead", "Case"] }, { Task: 1 })).toBe(true);
    expect(store.objects()).toEqual(["Task"]);
    expect(store.schedule.counts()).toEqual({ Task: 1 });
  });

  it("marks everything to be removed when the org changes", () => {
    const { store } = setup("a");
    listAll(store, [0], [rec(1, 9), rec(2)]);
    const s = put(store, [0], [rec(1, 9)]);
    store.setOrg(ORG);
    expect(store.toApply(10)).toEqual([]);
    const other = "00D000000000002AAA";
    store.setOrg(other);
    expect(store.org()).toBe(other);
    expect(store.toApply(10)).toEqual([s.key]);
    expect(store.beginApply(s.key)!.users).toEqual([]);
    expect(store.views(OBJ)).toEqual([]);
    expect(plain(store.lots(OBJ, "changed"))).toEqual([
      { spaces: [s.id], readers: [], records: 1 },
    ]);
    // A sandbox has the same ids. Its older record is not taken for the old org's.
    store.setObjects([OBJ]);
    store.syncConnections([{ id: "c-b", member: did("b") }]);
    store.learn(1, { org: other, user: "u" });
    store.setView(1, OBJ, FULL);
    listAll(store, [1], [rec(1, 3)]);
    const plan = planNow(store);
    expect(plan).toMatchObject({ narrow: [], widen: [] });
    expect(plan.homes.map((h) => h.to)).toEqual([[`new:full:${bits.of([1])}`]]);
    expect(store.inLot(OBJ, plan.homes[0]!.lot, 10)).toEqual([rec(1, 3)]);
    store.setOrg(null);
    expect(store.org()).toBeUndefined();
  });

  it("gives an object no longer chosen no readers, nor any back when chosen again", () => {
    const { store, sql } = setup("a");
    listAll(store, [0], [rec(1), rec(2)]);
    const s = put(store, [0], [rec(1)]);
    store.setObjects(["Case"]);
    expect(store.beginApply(s.key)!.users).toEqual([]);
    expect(sql.exec("SELECT id FROM sf_records")).toEqual([{ id: id(1) }]);
    // A round still running does not bring it back.
    store.setView(0, OBJ, FULL);
    expect(store.views(OBJ)).toEqual([]);
    store.setObjects([OBJ]);
    store.setView(0, OBJ, FULL);
    expect(plain(store.lots(OBJ))).toEqual([{ spaces: [s.id], readers: [], records: 1 }]);
  });
});

describe("a record left out for now", () => {
  const MINUTE = 60_000;
  const DAY = 24 * 60 * MINUTE;
  function failing() {
    let clock = 0;
    const sql = memorySql();
    const store = new SalesforceStore(sql, new GroupState(sql), () => clock);
    store.setOrg(ORG);
    store.setObjects([OBJ]);
    connect(store, "a");
    store.setView(0, OBJ, FULL);
    listAll(store, [0], [rec(1), rec(2)]);
    const hold = (stamp = 1) =>
      store.leaveOut(OBJ, ids(1), "full", { [id(1)]: at(stamp) }, "retry");
    const due = () => {
      store.beginPlacing(OBJ, false);
      return store
        .lots(OBJ, "changed")
        .some((lot) => !lot.without && store.inLot(OBJ, lot, 10).some((r) => r.id === id(1)));
    };
    return { sql, store, hold, due, tick: (ms: number) => (clock += ms) };
  }

  it("is changed again after 15 minutes, then after twice as long, up to a day", () => {
    const { hold, due, tick } = failing();
    const waits = [15, 30, 60, 120, 240, 480, 960].map((m) => m * MINUTE);
    for (const wait of [...waits, DAY, DAY]) {
      hold();
      expect(due()).toBe(false);
      tick(wait - 1);
      expect(due()).toBe(false);
      tick(1);
      expect(due()).toBe(true);
    }
  });

  it("is changed again in each view whose time has come, and only there", () => {
    const { sql, store, tick } = failing();
    const { id: space } = store.addSpace(OBJ, "full");
    store.willWrite(OBJ, ids(1), [space]);
    const stamps = { [id(1)]: at(1), [id(2)]: at(1) };
    const out = (view: string) => store.leaveOut(OBJ, ids(1, 2), view, stamps, "retry");
    for (const view of ["a", "ab", "b"]) out(view);
    tick(MINUTE);
    out("ab");
    const copies = () => sql.exec<{ copies: string }>("SELECT copies FROM sf_records ORDER BY id");
    expect(copies().map((r) => r.copies)).toEqual([`${space}*,!a,!ab,!b`, "!a,!ab,!b"]);
    tick(14 * MINUTE);
    store.beginPlacing(OBJ, false);
    expect(copies().map((r) => r.copies)).toEqual([`${space}*,!ab`, "!ab"]);
    tick(DAY);
    store.beginPlacing(OBJ, false);
    expect(copies().map((r) => r.copies)).toEqual([`${space}*`, ""]);
    expect(store.lots(OBJ, "changed").map((l) => l.records)).toEqual([1, 1]);
    expect(store.spaces()).toMatchObject([{ records: 1 }]);
  });

  it("is forgotten as such once it is placed, or is gone", () => {
    const { store, hold } = failing();
    hold();
    expect(store.leftOut(OBJ)).toMatchObject([{ id: id(1), tries: 1 }]);
    const { id: space } = store.addSpace(OBJ, "full");
    store.willWrite(OBJ, ids(1), [space]);
    store.placed(OBJ, ids(1), space, { [id(1)]: at(1) });
    expect(store.leftOut(OBJ)).toEqual([]);
    hold();
    store.forgetObject(OBJ);
    expect(store.leftOut(OBJ)).toEqual([]);
  });

  it("is tried at once when it is edited", () => {
    const { store, hold, due } = failing();
    hold();
    store.answered(0, OBJ, ids(1), [rec(1, 2)]);
    expect(due()).toBe(true);
  });
});

describe("a space that is to get readers", () => {
  /** In the space, which A reads, are records 1 and 2; both are for A and B, but C sees only 1. */
  function there() {
    const all = setup("a", "b", "c");
    const { store } = all;
    listAll(store, [0, 1], [rec(1), rec(2)]);
    listAll(store, [2], [rec(1)]);
    const { id: space } = put(store, [0], [rec(1), rec(2)]);
    const ready = (slots: number[], made?: number[]) =>
      store.ready(OBJ, [{ space, readers: bits.of(slots) }], made).length === 1;
    return { ...all, space, ready };
  }

  it("is ready for those who may read every record in it", () => {
    const { store, space, ready } = there();
    expect([ready([0, 1]), ready([0, 2]), ready([0, 1, 2])]).toEqual([true, false, false]);
    store.willWrite(OBJ, ids(2), [space]);
    store.left(OBJ, ids(2), [space]);
    expect(ready([0, 1, 2])).toBe(true);
  });

  it("is not ready while a record waits, or is of another version, but for a new space", () => {
    const { store, space, ready } = there();
    store.willWrite(OBJ, ids(1), [space]);
    expect([ready([0, 1]), ready([0, 1], [space]), ready([0])]).toEqual([false, true, true]);
    store.placed(OBJ, ids(1), space, { [id(1)]: at(1) });
    expect(ready([0, 1])).toBe(true);
    store.check(OBJ, ids(1));
    expect([ready([0, 1]), ready([0, 1], [space])]).toEqual([false, false]);
  });

  it("names records that are current in it, with their readers", () => {
    const { store, space } = there();
    expect(store.current(OBJ, space, ids(1), 3)).toEqual({ rows: [rec(2)], readers: bits.of([0, 1]) });
    store.willWrite(OBJ, ids(2), [space]);
    expect(store.current(OBJ, space, ids(1), 3)).toBeUndefined();
    expect(store.current(OBJ, space, [], 3)).toEqual({
      rows: [rec(1)],
      readers: bits.of([0, 1, 2]),
    });
    // One that is left out in some view may fail here too.
    store.leaveOut(OBJ, ids(1), "less", { [id(1)]: at(1) });
    expect(store.current(OBJ, space, [], 3)).toBeUndefined();
  });

  it("does not name one that waits to be checked", () => {
    const { store, space } = there();
    store.check(OBJ, ids(1));
    expect(store.current(OBJ, space, ids(2), 3)).toBeUndefined();
  });
});

describe("a connection that fetches nothing", () => {
  it("is known with the time since, by object, until it does or has no view", () => {
    let clock = 0;
    const sql = memorySql();
    const store = new SalesforceStore(sql, new GroupState(sql), () => clock);
    store.setOrg(ORG);
    store.setObjects([OBJ]);
    connect(store, "a", "b");
    for (const slot of [0, 1]) store.setView(slot, OBJ, FULL);
    store.fetchedNothing(0, OBJ);
    clock = 5;
    store.fetchedNothing(0, OBJ);
    store.fetchedNothing(1, OBJ);
    store.setView(0, OBJ, LESS);
    clock = 7;
    expect(store.silent(OBJ)).toEqual([
      { slot: 0, ms: 7, last: 2 },
      { slot: 1, ms: 2, last: 2 },
    ]);
    expect(store.silent("Contact")).toEqual([]);
    store.fetched(1, OBJ);
    store.setView(0, OBJ, null);
    store.setView(0, OBJ, FULL);
    expect(store.silent(OBJ)).toEqual([]);
  });

  it("is not refused any more when it lists, describes, or answers about records", () => {
    const { store } = setup("a");
    const d = { name: OBJ, fields: [] } as unknown as Describe;
    const isRefused = () => store.connections()[0]!.refused !== undefined;
    const after = [
      () => store.page(0, OBJ, {}, [rec(1)]),
      () => store.answered(0, OBJ, ids(1), [rec(1)]),
      () => store.setView(0, OBJ, FULL, d),
    ].map((work) => {
      store.refused(0);
      expect(isRefused()).toBe(true);
      work();
      return isRefused();
    });
    expect(after).toEqual([false, false, false]);
    store.refused(0);
    // This may stand for a connection that could not be asked.
    store.answered(0, OBJ, ids(1), []);
    expect(isRefused()).toBe(true);
  });
});

describe("a space deleted whole", () => {
  it("is no home from the moment it is chosen, and its records leave it by the batch", () => {
    const { store } = setup("a", "b");
    store.setView(1, OBJ, LESS);
    const rows = [1, 2, 3, 4, 5].map((n) => rec(n));
    listAll(store, [0, 1], rows);
    const kept = put(store, [0], rows);
    const dying = store.addSpace(OBJ, "less");
    store.willWrite(OBJ, ids(1, 2, 3, 4, 5), [dying.id]);
    const stamps = Object.fromEntries(rows.map((r) => [r.id, r.stamp]));
    store.placed(OBJ, ids(1, 2, 3, 4, 5), dying.id, stamps);
    store.setReaders([{ space: dying.id, readers: bits.of([1]) }]);
    expect(store.lots(OBJ, "changed")).toEqual([]);

    store.removeSpaces([dying.id]);
    expect(store.spaces().map((s) => s.id)).toEqual([kept.id]);
    expect(store.dyingSpaces(OBJ).map((s) => s.id)).toEqual([dying.id]);
    // Were pear to refuse the deletion, nobody would be left in it all the same.
    expect(store.beginApply(dying.key)!.users).toEqual([]);
    // Ours to delete: pear not having it is no reason to make it again.
    store.missing(dying.key);
    expect(store.missingSpaces(10)).toEqual([]);

    expect(store.dropSpace(dying.id, 3)).toBe(false);
    expect(store.dropSpace(dying.id, 3)).toBe(true);
    expect(store.dropSpace(dying.id, 3)).toBe(true);
    expect(store.dyingSpaces()).toEqual([]);
    // Their other copies are still current; who read these copies is owed new ones.
    expect(store.lots(OBJ, "changed")).toMatchObject([
      { spaces: [kept.id], readers: bits.of([0, 1]), records: 5 },
    ]);
    expect(store.lots(OBJ, "changed")[0]!.old).toBeUndefined();
  });

  it("takes along the records that nobody reads", () => {
    const { store, sql } = setup("a");
    listAll(store, [0], [rec(1), rec(2)]);
    const space = put(store, [0], [rec(1), rec(2)]);
    store.page(0, OBJ, {}, []);
    store.removeSpaces([space.id]);
    expect(store.dropSpace(space.id, 10)).toBe(true);
    expect(sql.exec("SELECT id FROM sf_records")).toEqual([]);
  });
});

describe("a connection that cannot be used", () => {
  it("leaves its views of every object, and must list again to read any", () => {
    const { store } = setup("a", "b");
    store.setView(0, "Contact", FULL);
    listAll(store, [0, 1], [rec(1)]);
    const space = put(store, [0, 1], [rec(1)]);
    store.loseConnection(0);
    expect(spaceOf(store, space.id).readers).toBe(bits.of([1]));
    expect(store.views("Contact")).toEqual([]);
    expect(store.connections()).toHaveLength(2);
    expect(store.owedPlacings()).toEqual([OBJ, "Contact"]);
    store.setView(0, OBJ, FULL);
    store.gains(OBJ);
    expect(plain(store.lots(OBJ))).toMatchObject([{ readers: [1] }]);
  });

  it("is told apart by when a fetch through it failed last", () => {
    const { store } = setup("a", "b");
    const first = store.failed(1);
    const second = store.failed(0);
    expect(second).toBeGreaterThan(first);
    expect(store.connections().map((c) => c.failed)).toEqual([second, first]);
  });
});

describe("in a Durable Object", () => {
  it("seeks what is changed, and never sorts an object's rows", () => {
    const { sql, store } = setup("a");
    const plans: string[] = [];
    const inner = sql.exec.bind(sql);
    sql.exec = <T>(query: string, ...params: unknown[]): T[] => {
      if (/^\s*SELECT/.test(query) && query.includes("sf_records")) {
        plans.push(
          ...inner<{ detail: string }>(`EXPLAIN QUERY PLAN ${query}`, ...params).map(
            (r) => r.detail,
          ),
        );
      }
      return inner<T>(query, ...params);
    };
    listAll(store, [0], [rec(1)]);
    store.answered(0, OBJ, ids(1), [rec(1, 2)]);
    store.toCheck(OBJ, 10);
    const lots = [...store.lots(OBJ), ...store.lots(OBJ, "changed")];
    for (const lot of lots) store.inLot(OBJ, lot, 10);
    expect(plans.length).toBeGreaterThan(5);
    expect(plans.filter((p) => /SCAN sf_records|TEMP B-TREE/.test(p))).toEqual([]);
  });

  it("runs only listed methods by name", async () => {
    const { store } = setup("a");
    expect(callStore(store, "org", [])).toBe(ORG);
    const own = ["nextNumber", "page", "gains", "toCheck", "learn", "renameView", "owedPlacings"];
    for (const name of ["constructor", "toString", "nope", "syncConnections", ...own]) {
      expect(() => callStore(store, name, [])).toThrow(TypeError);
    }
    const remote = asyncSalesforceStore(store);
    expect(await remote.spaces()).toEqual([]);
    await expect(remote.willWrite(OBJ, ids(1), [5])).rejects.toThrow(/5/);
  });
});
