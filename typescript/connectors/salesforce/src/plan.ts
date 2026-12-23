// Which spaces change readers and which records move, so that every record
// has one copy for each field view of the people who read it, in a space of
// exactly those people. Pure: the store says how things are, place.ts carries
// the plan out.
//
// A space's readers change in place when its records all change alike, as when
// a member joins or leaves; only records that part ways with the rest move.

import { bits, type Bits } from "./bits.ts";

/** A space holds one object's records in one field view. Its readers are connections. */
export interface Space {
  id: number;
  key: string;
  object: string;
  view: string;
  readers: Bits;
  /** How many records are, or may be, in it. */
  records: number;
  /** No change to its readers is waiting, or may be half done, in pear: it can take contents. */
  settled: boolean;
}

/** Records of an object that are in the same spaces and should have the same readers. */
export interface Lot {
  spaces: number[];
  /** Only connections that have a view of the object now. */
  readers: Bits;
  records: number;
  /** How many of them wait to be checked: inLot leaves those out, so they do not move yet. */
  waiting?: number;
  /** For inLot, from lots: the readers as stored, with connections that are gone. */
  targets?: Bits[];
  /** For inLot, from lots: only the changed ones are meant. */
  changed?: boolean;
}

export interface Plan {
  /**
   * In place. narrow is stored before any record moves, widen after every move
   * out: a space with a waiting lot that leaves it must not be widened yet.
   */
  narrow: { space: number; readers: Bits }[];
  widen: { space: number; readers: Bits }[];
  /** Where each lot's records belong; "new:<view>:<readers>" is a space to make. [] deletes them. */
  homes: { lot: Lot; to: (number | string)[] }[];
}

/** The fuller space, then the older one. */
const fuller = (a: Space, b: Space) => b.records - a.records || a.id - b.id;

/**
 * views: the live slots of each view of the object. Slots in no view read
 * nothing. The lots may be only some of the object's: a space that holds
 * records in none of them keeps its readers.
 */
export function planObject(lots: Lot[], spaces: Space[], views: Record<string, Bits>): Plan {
  const readersNow = (s: Space) => bits.and(s.readers, views[s.view] ?? "");
  const names = Object.keys(views).sort();
  /** For each lot, its readers of each view. */
  const groups = lots.map(
    (lot) =>
      new Map(names.map((v) => [v, bits.and(lot.readers, views[v]!)] as const).filter(([, g]) => g)),
  );
  const inside = new Map<number, number[]>();
  lots.forEach((lot, i) => {
    for (const id of lot.spaces) {
      const there = inside.get(id);
      if (there) there.push(i);
      else inside.set(id, [i]);
    }
  });

  /** The readers each space ends with: those most of its records want. */
  const finalReaders = new Map<number, Bits>();
  /** Spaces whose readers stay and are settled, by view and readers: records may go in. */
  const open = new Map<string, Space>();
  const byId = new Map<number, Space>();
  for (const s of [...spaces].sort(fuller)) {
    byId.set(s.id, s);
    const now = readersNow(s);
    const parts = new Map<Bits, number>();
    let known = 0;
    for (const i of inside.get(s.id) ?? []) {
      known += lots[i]!.records;
      const group = groups[i]!.get(s.view);
      if (group) parts.set(group, (parts.get(group) ?? 0) + lots[i]!.records);
    }
    let best = now;
    if (known >= s.records) {
      // On a tie, no change; then any, but always the same one.
      let most = parts.get(now) ?? 0;
      for (const [group, n] of [...parts].sort(([a], [b]) => (a < b ? -1 : 1))) {
        if (n > most) [best, most] = [group, n];
      }
    }
    finalReaders.set(s.id, best);
    const name = `${s.view}:${best}`;
    if (s.settled && best === now && !open.has(name)) open.set(name, s);
  }

  const kept = new Set<number>();
  const homes = lots.map((lot, i) => {
    const old: number[] = [];
    const made: string[] = [];
    const own = lot.spaces.flatMap((id) => byId.get(id) ?? []).sort(fuller);
    for (const [view, group] of groups[i]!) {
      const stay = own.find((s) => s.view === view && finalReaders.get(s.id) === group);
      if (stay) kept.add(stay.id);
      const home = stay ?? open.get(`${view}:${group}`);
      if (home) old.push(home.id);
      else made.push(`new:${view}:${group}`);
    }
    return { lot, to: [...old.sort((a, b) => a - b), ...made] };
  });

  const plan: Plan = { narrow: [], widen: [], homes };
  for (const s of spaces) {
    const [now, readers] = [readersNow(s), finalReaders.get(s.id)!];
    // One that nothing stays in is about to be empty.
    if (readers === now || !kept.has(s.id)) continue;
    const both = bits.and(now, readers);
    if (both !== now) plan.narrow.push({ space: s.id, readers: both });
    if (both !== readers) plan.widen.push({ space: s.id, readers });
  }
  return plan;
}
