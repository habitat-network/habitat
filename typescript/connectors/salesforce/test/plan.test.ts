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
const lot = (spaces: number[], readers: Bits, records: number, stale = false): Lot => ({
  spaces,
  readers,
  records,
  ...(stale ? { old: spaces } : {}),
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
      held: [],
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

  it("takes a space from as few as it can when its parts are as large", () => {
    const lots = [lot([1], set(A), 1), lot([1], set(B, C), 1)];
    expect(planObject(lots, [space(1, set(B), 2)], all).homes.map((h) => h.to)).toEqual([
      [`new:full:${set(A)}`],
      [1],
    ]);
  });

  it("lets nobody wait for what only silent connections could move", () => {
    const own = lot([1], set(A), 1);
    const plan = (first: Lot, now: Bits, silent: Bits) => {
      const p = planObject([first, lot([1], set(A, B), 9)], [space(1, now, 10)], all, silent);
      return [p.homes.map((h) => h.to), p.widen];
    };
    const wide = [{ space: 1, readers: set(A, B) }];
    const [alone, both] = [`new:full:${set(A)}`, `new:full:${set(A, B)}`];
    expect(plan(own, set(A), "")).toEqual([[[alone], [1]], wide]);
    expect(plan(own, set(A), set(A))).toEqual([[[1], [both]], []]);
    // C is taken out for all of them, and B still not let in.
    expect(plan(own, set(A, C), set(A))).toEqual([[[1], [both]], []]);
    // Someone else can fetch it, or it is not to be fetched.
    expect(plan(lot([1], set(A, C), 1), set(A), set(A))[1]).toEqual(wide);
    expect(plan({ ...own, without: ["full"] }, set(A), set(A))[1]).toEqual(wide);
    // A space that nobody was let into yet is for those who could not get it otherwise.
    expect(plan(own, "", set(A))).toEqual([[[1], [both]], [{ space: 1, readers: set(A) }]]);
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
    const lots = [lot([], set(A, B), 1), lot([], set(A), 1)];
    // It waits for the space with its readers, rather than have another made beside it.
    expect(planObject(lots, [unsettled], all).homes).toEqual([
      { lot: lots[0], to: [1], held: [1] },
      { lot: lots[1], to: [`new:full:${set(A)}`] },
    ]);
    // A settled one is better, though it holds less.
    expect(planObject(lots, [unsettled, space(2, set(A, B), 1)], all).homes[0]).toEqual({
      lot: lots[0],
      to: [2],
    });
    // What is in it already stays.
    const inside = lot([1], set(A, B), 5);
    expect(planObject([inside], [unsettled], all).homes).toEqual([{ lot: inside, to: [1] }]);
  });

  it("waits for a space that this plan gives the readers wanted", () => {
    // A member joins who sees everything, and there is a new record.
    const lots = [lot([1], set(A, B), 5), lot([], set(A, B), 1), lot([], set(A), 1)];
    const plan = planObject(lots, [space(1, set(A), 5)], all);
    expect(plan.widen).toEqual([{ space: 1, readers: set(A, B) }]);
    expect(plan.homes[1]).toEqual({ lot: lots[1], to: [1], held: [1] });
    expect(plan.homes[2]).toEqual({ lot: lots[2], to: [`new:full:${set(A)}`] });
    // Not for one whose change is itself held: they could wait for each other.
    const later = planObject([lot([1], set(A, B), 5, true), lots[1]!], [space(1, set(A), 5)], all);
    expect(later.homes[1]).toEqual({ lot: lots[1], to: [`new:full:${set(A, B)}`] });
  });

  it("widens no space that holds a copy that is not current", () => {
    const stays = [lot([1], set(A, B), 5, true)];
    expect(planObject(stays, [space(1, set(A), 5)], all)).toMatchObject({
      narrow: [],
      widen: [],
      held: [{ space: 1, readers: set(A, B) }],
      homes: [{ to: [1] }],
    });
    const leaves = [lot([1], set(A, B), 5), { ...lot([1], "", 1), waiting: 1 }];
    expect(planObject(leaves, [space(1, set(A), 6)], all)).toMatchObject({
      widen: [],
      held: [{ space: 1, readers: set(A, B) }],
    });
  });

  it("holds up no loss", () => {
    // In place, though what is gained must wait.
    const both = planObject([lot([1], set(B, C), 5, true)], [space(1, set(A, B), 5)], all);
    expect(both.narrow).toEqual([{ space: 1, readers: set(B) }]);
    expect(both.held).toEqual([{ space: 1, readers: set(B, C) }]);
    // By moving, though the space it goes to is not settled: it is to be deleted meanwhile.
    const lots = [lot([1], set(A, B, C), 9), lot([1], set(A), 1)];
    const spaces = [space(1, set(A, B), 10), space(2, set(A), 3, { settled: false })];
    const plan = planObject(lots, spaces, all);
    expect(plan.homes[1]).toEqual({ lot: lots[1], to: [2], held: [2], lost: [1] });
    // While it is there, nobody new may come.
    expect(plan.widen).toEqual([]);
    expect(plan.held).toEqual([{ space: 1, readers: set(A, B, C) }]);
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
    const records = 1 + r.below(9);
    const l = lot(inside, readers, records);
    if (r.chance(0.2)) l.old = inside.filter(() => r.chance(0.5));
    if (inside.length && r.chance(0.1)) l.waiting = 1 + r.below(records);
    if (r.chance(0.3)) l.without = VIEWS.filter(() => r.chance(0.4));
    lots.set(`${inside}/${readers}`, l);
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
      const silent = seed % 2 ? random(seed + 1e6).subset(6, 0.4) : "";
      const plan = planObject(lots, spaces, views, silent);
      const at = `seed ${seed}`;
      const byId = new Map(spaces.map((s) => [s.id, s]));
      const now = (s: Space) => bits.and(s.readers, views[s.view] ?? "");
      const after = new Map(spaces.map((s) => [s.id, now(s)]));
      for (const { space: id, readers } of plan.narrow) {
        expect(bits.and(readers, after.get(id)!), at).toBe(readers);
        expect(readers, at).not.toBe(after.get(id));
        after.set(id, readers);
      }
      const narrowed = new Map(after);
      for (const { space: id, readers } of [...plan.widen, ...plan.held]) {
        expect(bits.and(readers, after.get(id)!), at).toBe(after.get(id));
        expect(readers, at).not.toBe(after.get(id));
        after.set(id, readers);
      }
      const changed = new Set([...plan.narrow, ...plan.widen, ...plan.held].map((c) => c.space));

      // Nobody, but the silent ones, waits for a copy to leave that only those could fetch.
      for (const { space: id, readers } of [...plan.widen, ...plan.held]) {
        if (bits.and(readers, silent) === readers) continue;
        for (const { lot: l, to, lost } of plan.homes) {
          if (!l.spaces.includes(id) || to.includes(id) || lost?.includes(id)) continue;
          const { view } = byId.get(id)!;
          // It has a copy in its home already.
          if (l.spaces.some((h) => to.includes(h) && byId.get(h)!.view === view)) continue;
          const group = bits.and(l.readers, views[view]!);
          const stuck = group !== "" && bits.and(group, silent) === group;
          expect(stuck, `${at}: ${id} waits for ${group}`).toBe(false);
        }
      }

      expect(plan.homes.map((h) => h.lot), at).toEqual(lots);
      for (const { lot: l, to, held, lost } of plan.homes) {
        // Of a view it is left out in, it only keeps what is there, for those who may read it.
        const isOut = (h: number | string) =>
          typeof h === "number" && !!l.without?.includes(byId.get(h)!.view);
        for (const h of to.filter(isOut) as number[]) {
          const group = bits.and(l.readers, views[byId.get(h)!.view]!);
          expect(l.spaces, at).toContain(h);
          const widens = plan.widen.some((w) => w.space === h);
          const readers = widens ? after.get(h)! : narrowed.get(h)!;
          expect(bits.and(readers, group), `${at}: old copy in ${h}`).toBe(readers);
          if (widens) expect(l.old ?? [], at).not.toContain(h);
        }
        const copies = to.filter((h) => !isOut(h)).map((h) => {
          if (typeof h === "number") return `${byId.get(h)!.view}:${after.get(h)}`;
          return h.replace(/^new:/, "");
        });
        const wanted = VIEWS.map((v) => [v, bits.and(l.readers, views[v]!)] as const)
          .filter(([v, group]) => group !== "" && !l.without?.includes(v))
          .map(([v, group]) => `${v}:${group}`);
        expect(copies.sort(), at).toEqual(wanted.sort());
        for (const h of to) {
          if (typeof h !== "number" || l.spaces.includes(h)) continue;
          const open = byId.get(h)!.settled && !changed.has(h);
          expect(open || held?.includes(h), `${at}: into ${h}`).toBe(true);
          expect(plan.held.some((x) => x.space === h), `${at}: waits for ${h}`).toBe(false);
        }
        // Whoever lost it loses it now, wherever it goes and whatever is held. A copy that is not to
        // be written again goes for that too, or where others are let in, and else stays.
        const losing = l.spaces.filter((id) => {
          if (l.without?.includes(byId.get(id)!.view)) return !to.includes(id);
          const group = bits.and(l.readers, views[byId.get(id)!.view] ?? "");
          return bits.and(narrowed.get(id)!, group) !== narrowed.get(id);
        });
        expect(lost ?? [], at).toEqual(losing);
        for (const id of losing) {
          const group = bits.and(l.readers, views[byId.get(id)!.view] ?? "");
          const wrong = bits.and(narrowed.get(id)!, group) !== narrowed.get(id);
          const { without = [], old = [] } = l;
          const isLeftOut = without.includes(byId.get(id)!.view);
          const grows = after.get(id) !== narrowed.get(id);
          expect(wrong || (isLeftOut && grows) || group === "", `${at}: ${id} ${old}`).toBe(true);
        }
      }

      for (const id of changed) {
        expect(untold.has(id), at).toBe(false);
        const { view } = byId.get(id)!;
        const staying = plan.homes.filter((h) => h.to.includes(id));
        expect(staying.length, at).toBeGreaterThan(0);
        for (const { lot: l } of staying) {
          if (l.without?.includes(view)) continue;
          expect(bits.and(l.readers, views[view]!), at).toBe(after.get(id));
        }
      }

      for (const { space: id } of plan.widen) {
        const inside = plan.homes.filter((h) => h.lot.spaces.includes(id));
        const isOld = inside.some(
          (h) => h.lot.waiting || (h.lot.old?.includes(id) && h.to.includes(id)),
        );
        expect(isOld, `${at}: ${id} is not current`).toBe(false);
        const { view } = byId.get(id)!;
        const waits = inside.some(
          (h) => !h.to.includes(id) && h.held?.some((x) => byId.get(x)!.view === view),
        );
        expect(waits, `${at}: ${id}`).toBe(false);
      }

      for (const s of spaces) {
        const inside = plan.homes.filter((h) => h.lot.spaces.includes(s.id));
        const groups = new Set(inside.map((h) => bits.and(h.lot.readers, views[s.view] ?? "")));
        const once = inside.every(
          (h) => h.lot.spaces.filter((id) => byId.get(id)!.view === s.view).length === 1,
        );
        const out = inside.some((h) => h.lot.without?.includes(s.view));
        if (untold.has(s.id) || !once || out || groups.size !== 1 || groups.has("")) continue;
        expect(inside.every((h) => h.to.includes(s.id)), `${at}: ${s.id} keeps`).toBe(true);
      }
    }
  });

  it("ends, with nothing held, once carried out a few times", () => {
    for (let seed = 0; seed < 1000; seed++) {
      const { views, spaces, lots: first } = randomCase(seed);
      const now = new Map(spaces.map((s) => [s.id, { ...s }]));
      let lots = first;
      let made = 100;
      const give = (rows: { space: number; readers: Bits }[]) => {
        for (const { space: id, readers } of rows) now.get(id)!.readers = readers;
      };
      const silent = seed % 2 ? random(seed + 1e6).subset(6, 0.4) : "";
      let plan = planObject(lots, [...now.values()], views, silent);
      for (let turn = 0; turn < 4; turn++) {
        give(plan.narrow);
        const names = new Map<string, number>();
        lots = plan.homes.map(({ lot: l, to, held, lost = [] }) => {
          const ids = to.map((h) => {
            if (typeof h === "number") return h;
            const [, view, readers] = h.split(":");
            if (!names.has(h)) {
              names.set(h, made);
              now.set(made, space(made++, readers!, 0, { view: view! }));
            }
            return names.get(h)!;
          });
          // What waits for a home stays in the spaces of that view, but for those it is lost in.
          const waits = new Set((held ?? []).map((id) => now.get(id)!.view));
          const next = [
            ...ids.filter((id) => !held?.includes(id)),
            ...l.spaces.filter((id) => waits.has(now.get(id)!.view) && !lost.includes(id)),
          ];
          for (const id of l.spaces) now.get(id)!.records -= l.records;
          for (const id of next) now.get(id)!.records += l.records;
          const { without } = l;
          const moved = lot([...new Set(next)].sort((a, b) => a - b), l.readers, l.records);
          const old = (l.old ?? []).filter((id) => without?.includes(now.get(id)!.view));
          return { ...moved, ...(without ? { without, old } : {}) };
        });
        give(plan.widen);
        for (const s of now.values()) s.settled = true;
        plan = planObject(lots, [...now.values()], views, silent);
      }
      expect(plan, `seed ${seed}`).toMatchObject({ narrow: [], widen: [], held: [] });
      for (const h of plan.homes) expect(h, `seed ${seed}`).toEqual({ lot: h.lot, to: h.lot.spaces });
    }
  });
});
