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
  /** It holds the object record of its view, and no other. Not for planObject. */
  schema?: true;
  /** With schema: a hash of the record in it, "" when it is not known. */
  holds?: string;
}

/** Records of an object that are in the same spaces and should have the same readers. */
export interface Lot {
  spaces: number[];
  /** Only connections that have a view of the object now. */
  readers: Bits;
  records: number;
  /**
   * How many of them have a copy that is not the current version, as they wait to be checked, or are
   * not written yet, or a write began and is not known to have ended.
   */
  stale?: number;
  /** For inLot, from lots: the readers as stored, with connections that are gone. */
  targets?: Bits[];
  /** For inLot, from lots: only the changed ones are meant. */
  changed?: boolean;
}

/** A change of a space's readers in place. */
export interface Change {
  space: number;
  readers: Bits;
}

/** Where a lot's records belong. */
export interface Home {
  lot: Lot;
  /** "new:<view>:<readers>" is a space to make. [] deletes them. */
  to: (number | string)[];
  /**
   * It is not to be written to them yet: one of these spaces has, or gets in this plan, the right
   * readers, but pear may not have them. Plan again once they are applied.
   */
  held?: true;
  /**
   * Spaces it leaves in which someone still reads it who no longer should, once narrow is stored.
   * The records are deleted there now, held or not.
   */
  lost?: number[];
}

export interface Plan {
  /** Stored before any record moves; the spaces are not settled after it. */
  narrow: Change[];
  /** Stored after every move out. */
  widen: Change[];
  /**
   * What would be widened, but still holds a copy that is not current, which the new readers may
   * never have been allowed to see, or a held lot that must leave. Write those, and plan again.
   */
  held: Change[];
  homes: Home[];
}

/** The fuller space, then the older one. */
const fuller = (a: Space, b: Space) => b.records - a.records || a.id - b.id;

/** Whether nobody is in `some` who is not in `all`. */
const within = (some: Bits, all: Bits) => bits.and(some, all) === some;

/**
 * views: the live slots of each view of the object. Slots in no view read
 * nothing. The lots may be only some of the object's: a space that holds
 * records in none of them keeps its readers.
 */
export function planObject(lots: Lot[], spaces: Space[], views: Record<string, Bits>): Plan {
  const readersNow = (s: Space) => bits.and(s.readers, views[s.view] ?? "");
  const names = Object.keys(views).sort();
  /** For each lot, its readers of each view. */
  const groups = lots.map((lot) => {
    const all = names.map((v) => [v, bits.and(lot.readers, views[v]!)] as const);
    return new Map(all.filter(([, group]) => group !== ""));
  });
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
  const byId = new Map<number, Space>();
  const sorted = [...spaces].sort(fuller);
  for (const s of sorted) {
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
  }

  /** For each lot, the space it stays in for each view. */
  const stays = lots.map((lot, i) => {
    const own = lot.spaces.flatMap((id) => byId.get(id) ?? []).sort(fuller);
    const kept = new Map<string, number>();
    for (const [view, group] of groups[i]!) {
      const s = own.find((o) => o.view === view && finalReaders.get(o.id) === group);
      if (s) kept.set(view, s.id);
    }
    return kept;
  });
  const staysIn = (i: number, s: Space) => stays[i]!.get(s.view) === s.id;

  /** Spaces that lots may go into, and those they wait for, by view and readers. */
  const open = new Map<string, number>();
  const coming = new Map<string, number>();
  const changing: { s: Space; now: Bits; final: Bits; stale: boolean }[] = [];
  for (const s of sorted) {
    const [now, final] = [readersNow(s), finalReaders.get(s.id)!];
    const own = inside.get(s.id) ?? [];
    let sure = true;
    if (now !== final) {
      // One that nothing stays in is about to be empty.
      if (!own.some((i) => staysIn(i, s))) continue;
      const stale = own.some((i) => lots[i]!.stale);
      changing.push({ s, now, final, stale });
      // Were a widening waited for that waits for a lot to leave, two could wait for each other.
      sure = within(final, now) || (!stale && own.every((i) => staysIn(i, s)));
    }
    if (!sure) continue;
    const to = s.settled && now === final ? open : coming;
    const name = `${s.view}:${final}`;
    if (!to.has(name)) to.set(name, s.id);
  }

  const narrowed = new Map(changing.map((c) => [c.s.id, bits.and(c.now, c.final)]));
  /** Spaces that a held lot is still in, though it leaves them. */
  const blocked = new Set<number>();
  const homes = lots.map((lot, i): Home => {
    const old: number[] = [];
    const made: string[] = [];
    let held = false;
    for (const [view, group] of groups[i]!) {
      const name = `${view}:${group}`;
      const ready = stays[i]!.get(view) ?? open.get(name);
      const home = ready ?? coming.get(name);
      if (home === undefined) made.push(`new:${name}`);
      else old.push(home);
      if (ready === undefined && home !== undefined) held = true;
    }
    const leaves = lot.spaces.flatMap((id) => (old.includes(id) ? [] : (byId.get(id) ?? [])));
    if (held) for (const s of leaves) blocked.add(s.id);
    const lost = leaves
      .filter((s) => !within(narrowed.get(s.id) ?? readersNow(s), groups[i]!.get(s.view) ?? ""))
      .map((s) => s.id);
    return {
      lot,
      to: [...old.sort((a, b) => a - b), ...made],
      ...(held ? { held } : {}),
      ...(lost.length ? { lost } : {}),
    };
  });

  const plan: Plan = { narrow: [], widen: [], held: [], homes };
  for (const { s, now, final, stale } of changing.sort((a, b) => a.s.id - b.s.id)) {
    const both = narrowed.get(s.id)!;
    if (both !== now) plan.narrow.push({ space: s.id, readers: both });
    if (both === final) continue;
    (stale || blocked.has(s.id) ? plan.held : plan.widen).push({ space: s.id, readers: final });
  }
  return plan;
}
