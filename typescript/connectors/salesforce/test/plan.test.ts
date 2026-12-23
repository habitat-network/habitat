import { describe, expect, it } from "vitest";

import { bits, type Bits } from "../src/bits.ts";
import { planObject, type Lot, type Space } from "../src/plan.ts";

const [A, B, C, D] = [0, 1, 2, 3];
const set = (...slots: number[]) => bits.of(slots);

const space = (id: number, readers: Bits, records: number, more: Partial<Space> = {}): Space => ({
  id,
  key: `k${id}`,
  object: "Account",
  view: "full",
  readers,
  records,
  settled: true,
  ...more,
});
const lot = (spaces: number[], readers: Bits, records: number): Lot => ({
  spaces,
  readers,
  records,
});
const to = (lots: Lot[], spaces: Space[], views: Record<string, Bits>) =>
  planObject(lots, spaces, views).homes.map((h) => h.to);

describe("planObject", () => {
  const all = { full: set(A, B, C, D) };

  it("makes one space for each view that reads a new lot", () => {
    const views = { full: set(A, B), less: set(C) };
    const l = lot([], set(A, B, C), 3);
    expect(planObject([l], [], views)).toEqual({
      narrow: [],
      widen: [],
      homes: [{ lot: l, to: [`new:full:${set(A, B)}`, `new:less:${set(C)}`] }],
    });
  });

  it("changes a space in place when all its records change alike", () => {
    const narrower = planObject([lot([1], set(A), 5)], [space(1, set(A, B), 5)], all);
    expect(narrower.homes[0]!.to).toEqual([1]);
    expect(narrower).toMatchObject({ narrow: [{ space: 1, readers: set(A) }], widen: [] });
    // Someone leaves and someone comes: the loss is stored first.
    const both = planObject([lot([1], set(B, C), 5)], [space(1, set(A, B), 5)], all);
    expect(both.homes[0]!.to).toEqual([1]);
    expect(both.narrow).toEqual([{ space: 1, readers: set(B) }]);
    expect(both.widen).toEqual([{ space: 1, readers: set(B, C) }]);
  });

  it("keeps the largest part in place when a space parts ways", () => {
    const lots = [lot([1], set(A), 2), lot([1], set(A, C), 7), lot([1], set(A, B), 3)];
    const plan = planObject(lots, [space(1, set(A, B), 12)], all);
    expect(plan.homes.map((h) => h.to)).toEqual([
      [`new:full:${set(A)}`],
      [1],
      [`new:full:${set(A, B)}`],
    ]);
    expect(plan.widen).toEqual([{ space: 1, readers: set(A, C) }]);
  });

  it("moves out what leaves before widening for what stays", () => {
    const lots = [lot([1], set(A, B), 9), lot([1], set(A), 1)];
    const plan = planObject(lots, [space(1, set(A), 10)], all);
    expect(plan.narrow).toEqual([]);
    expect(plan.widen).toEqual([{ space: 1, readers: set(A, B) }]);
    expect(plan.homes[1]!.to).toEqual([`new:full:${set(A)}`]);
  });

  it("changes nothing in a space that holds records it was not told of", () => {
    const plan = planObject([lot([1], set(A), 2)], [space(1, set(A, B), 10)], all);
    expect(plan).toMatchObject({ narrow: [], widen: [] });
    expect(plan.homes[0]!.to).toEqual([`new:full:${set(A)}`]);
  });

  it("never offers a home whose readers are not exactly the group", () => {
    const spaces = [space(1, set(A), 5), space(2, set(A, B, C), 5), space(3, set(A, B), 5)];
    expect(to([lot([], set(A, B), 1)], spaces, all)).toEqual([[3]]);
    expect(to([lot([], set(A, B), 1)], spaces.slice(0, 2), all)).toEqual([
      [`new:full:${set(A, B)}`],
    ]);
    // Nor one of another view.
    const other = [space(4, set(A, B), 5, { view: "less" })];
    expect(to([lot([], set(A, B), 1)], other, all)).toEqual([[`new:full:${set(A, B)}`]]);
  });

  it("puts records only in settled or new spaces", () => {
    const unsettled = space(1, set(A, B), 5, { settled: false });
    expect(to([lot([], set(A, B), 1)], [unsettled], all)).toEqual([[`new:full:${set(A, B)}`]]);
    // What is in it already stays.
    expect(to([lot([1], set(A, B), 5)], [unsettled], all)).toEqual([[1]]);
    // One this plan changes is not settled either.
    const changing = [lot([1], set(A, B), 5), lot([], set(A, B), 1), lot([], set(A, B, C), 1)];
    expect(to(changing, [space(1, set(A, B, C), 5)], all)).toEqual([
      [1],
      [`new:full:${set(A, B)}`],
      [`new:full:${set(A, B, C)}`],
    ]);
  });

  it("deletes a lot nobody reads", () => {
    const plan = planObject([lot([1], "", 4)], [space(1, set(A), 4)], all);
    expect(plan).toMatchObject({ narrow: [], widen: [] });
    expect(plan.homes[0]!.to).toEqual([]);
  });

  it("drops slots with no view of the object", () => {
    const views = { full: set(A) };
    const lots = [lot([1], set(A, B), 4), lot([2], set(B), 2)];
    const spaces = [space(1, set(A), 4), space(2, set(B), 2)];
    expect(planObject(lots, spaces, views)).toMatchObject({ narrow: [], widen: [] });
    expect(to(lots, spaces, views)).toEqual([[1], []]);
  });

  it("adds a member who can see everything without moving a record", () => {
    const lots = [lot([1], set(A, C), 5), lot([2], set(A, B, C), 6), lot([3], set(B, C), 7)];
    const spaces = [space(1, set(A), 5), space(2, set(A, B), 6), space(3, set(B), 7)];
    const plan = planObject(lots, spaces, all);
    expect(plan.homes.map((h) => h.to)).toEqual([[1], [2], [3]]);
    expect(plan.narrow).toEqual([]);
    expect(plan.widen.map((w) => w.space)).toEqual([1, 2, 3]);
  });

  it("leaves one copy of a record that is in two spaces of a view", () => {
    const spaces = [space(1, set(A), 2), space(2, set(A), 5)];
    expect(to([lot([1, 2], set(A), 1)], spaces, all)).toEqual([[2]]);
  });
});

/** mulberry32: the same numbers for the same seed. */
function random(seed: number) {
  const next = () => {
    seed = (seed + 0x6d2b79f5) | 0;
    let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
  const below = (n: number) => Math.floor(next() * n);
  const subset = (n: number, p: number) =>
    bits.of(Array.from({ length: n }, (_, i) => i).filter(() => next() < p));
  return { below, subset, chance: (p: number) => next() < p };
}

const VIEWS = ["full", "less", "least"];

function randomCase(seed: number) {
  const r = random(seed);
  const slots = 1 + r.below(6);
  // The last choice is a slot with no view.
  const views: Record<string, Bits> = Object.fromEntries(VIEWS.map((v) => [v, ""]));
  for (let slot = 0; slot < slots; slot++) {
    const view = VIEWS[r.below(VIEWS.length + 1)];
    if (view) views[view] = bits.add(views[view]!, slot);
  }
  const spaces = Array.from({ length: r.below(8) }, (_, i) =>
    space(i + 1, r.subset(slots, 0.5), 0, {
      view: [...VIEWS, "gone"][r.below(4)]!,
      settled: r.chance(0.7),
    }),
  );
  const lots = new Map<string, Lot>();
  for (let i = r.below(12); i > 0; i--) {
    const inside = spaces.filter(() => r.chance(0.25)).map((s) => s.id);
    const readers = r.subset(slots, 0.5);
    lots.set(`${inside}/${readers}`, lot(inside, readers, 1 + r.below(9)));
  }
  for (const l of lots.values()) for (const id of l.spaces) spaces[id - 1]!.records += l.records;
  // Records the plan is not told of, as when only the changed ones are planned.
  const untold = new Set(spaces.filter(() => r.chance(0.2)).map((s) => s.id));
  for (const id of untold) spaces[id - 1]!.records += 1 + r.below(9);
  return { views, spaces, lots: [...lots.values()], untold };
}

describe("planObject, on random cases", () => {
  it.each(Array.from({ length: 20 }, (_, i) => i))("holds its promises (block %i)", (block) => {
    for (let seed = block * 200; seed < (block + 1) * 200; seed++) {
      const { views, spaces, lots, untold } = randomCase(seed);
      const plan = planObject(lots, spaces, views);
      const at = `seed ${seed}`;
      const byId = new Map(spaces.map((s) => [s.id, s]));
      const now = (s: Space) => bits.and(s.readers, views[s.view] ?? "");
      const after = new Map(spaces.map((s) => [s.id, now(s)]));
      for (const { space: id, readers } of plan.narrow) {
        expect(bits.and(readers, after.get(id)!), at).toBe(readers);
        expect(readers, at).not.toBe(after.get(id));
        after.set(id, readers);
      }
      for (const { space: id, readers } of plan.widen) {
        expect(bits.and(readers, after.get(id)!), at).toBe(after.get(id));
        expect(readers, at).not.toBe(after.get(id));
        after.set(id, readers);
      }
      const changed = new Set([...plan.narrow, ...plan.widen].map((c) => c.space));

      expect(plan.homes.map((h) => h.lot), at).toEqual(lots);
      for (const { lot: l, to } of plan.homes) {
        const copies = to.map((h) => {
          if (typeof h === "number") return `${byId.get(h)!.view}:${after.get(h)}`;
          return h.replace(/^new:/, "");
        });
        const wanted = VIEWS.map((v) => [v, bits.and(l.readers, views[v]!)] as const)
          .filter(([, group]) => group !== "")
          .map(([v, group]) => `${v}:${group}`);
        expect(copies.sort(), at).toEqual(wanted.sort());
        for (const h of to) {
          if (typeof h !== "number" || l.spaces.includes(h)) continue;
          expect(byId.get(h)!.settled && !changed.has(h), `${at}: into ${h}`).toBe(true);
        }
      }

      for (const id of changed) {
        expect(untold.has(id), at).toBe(false);
        const { view } = byId.get(id)!;
        const staying = plan.homes.filter((h) => h.to.includes(id));
        expect(staying.length, at).toBeGreaterThan(0);
        for (const { lot: l } of staying) {
          expect(bits.and(l.readers, views[view]!), at).toBe(after.get(id));
        }
      }

      for (const s of spaces) {
        const inside = plan.homes.filter((h) => h.lot.spaces.includes(s.id));
        const groups = new Set(inside.map((h) => bits.and(h.lot.readers, views[s.view] ?? "")));
        const once = inside.every(
          (h) => h.lot.spaces.filter((id) => byId.get(id)!.view === s.view).length === 1,
        );
        if (untold.has(s.id) || !once || groups.size !== 1 || groups.has("")) continue;
        expect(inside.every((h) => h.to.includes(s.id)), `${at}: ${s.id} keeps`).toBe(true);
      }
    }
  });

  it("has nothing left to do once carried out", () => {
    for (let seed = 0; seed < 1000; seed++) {
      const { views, spaces, lots } = randomCase(seed);
      const plan = planObject(lots, spaces, views);
      const next = new Map(spaces.map((s) => [s.id, { ...s, settled: true }]));
      for (const { space: id, readers } of [...plan.narrow, ...plan.widen]) {
        next.get(id)!.readers = readers;
      }
      const made = new Map<string, number>();
      const moved = plan.homes.map(({ lot: l, to }) => {
        for (const id of l.spaces) next.get(id)!.records -= l.records;
        const ids = to.map((h) => {
          if (typeof h === "number") return h;
          const [, view, readers] = h.split(":");
          if (!made.has(h)) {
            const id = 100 + made.size;
            made.set(h, id);
            next.set(id, space(id, readers!, 0, { view: view! }));
          }
          return made.get(h)!;
        });
        for (const id of ids) next.get(id)!.records += l.records;
        return { ...l, spaces: ids.sort((a, b) => a - b) };
      });
      const again = planObject(moved, [...next.values()], views);
      expect(again.narrow.length + again.widen.length, `seed ${seed}`).toBe(0);
      for (const h of again.homes) expect(h.to, `seed ${seed}`).toEqual(h.lot.spaces);
    }
  });
});
