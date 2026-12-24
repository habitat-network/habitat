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

/** Records of an object whose copies are alike and that should have the same readers. */
export interface Lot {
  spaces: number[];
  /**
   * Those of the spaces whose copies may not be of the current version, or not be there: they are to
   * be written again, and till then nobody is added to their readers.
   */
  old?: number[];
  /** Views that get no new copy for now, as that failed or it is too large. An old one may stay. */
  without?: string[];
  /** Only connections that have a view of the object now. */
  readers: Bits;
  records: number;
  /** How many of them wait to be checked: whether their copies are current is not known. */
  waiting?: number;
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
   * Those of the homes that it is not to be written to yet: the space has, or gets in this plan, the
   * right readers, but pear may not have them. Plan again once they are applied.
   */
  held?: number[];
  /**
   * Spaces it leaves in which someone still reads it who no longer should, once narrow is stored, or
   * that get more readers, who may not read the old copy there. The records are deleted there now,
   * whether or not there is another copy.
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
 * The readers that most records want. On a tie, no change; then those that take the space from the
 * fewest, who would wait for their records elsewhere; then any, but always the same ones.
 */
function largest(parts: Map<Bits, number>, now: Bits): Bits {
  const kept = (group: Bits) => bits.slots(bits.and(group, now)).length;
  let [best, most] = [now, parts.get(now) ?? 0];
  for (const [group, n] of [...parts].sort(([a], [b]) => (a < b ? -1 : 1))) {
    if (n > most || (n === most && kept(group) > kept(best))) [best, most] = [group, n];
  }
  return best;
}

/**
 * views: the live slots of each view of the object. Slots in no view read
 * nothing. The lots may be only some of the object's: a space that holds
 * records in none of them keeps its readers. silent: slots through which nothing
 * can be fetched, for so long that nobody is to wait for it any more.
 */
export function planObject(
  lots: Lot[],
  spaces: Space[],
  views: Record<string, Bits>,
  silent: Bits = "",
): Plan {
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
    /** Those of them that nobody can fetch, to put them in another space. */
    const stuck = new Map<Bits, number>();
    let known = 0;
    for (const i of inside.get(s.id) ?? []) {
      known += lots[i]!.records;
      const wants = groups[i]!.get(s.view) ?? "";
      // An old copy that is not to be written again is no reason to let anybody in.
      const group = lots[i]!.without?.includes(s.view) ? bits.and(now, wants) : wants;
      if (!group) continue;
      parts.set(group, (parts.get(group) ?? 0) + lots[i]!.records);
      // What is left out is deleted when others come.
      const isOut = !!lots[i]!.without?.includes(s.view);
      if (!isOut && within(group, silent)) stuck.set(group, parts.get(group)!);
    }
    let final = known >= s.records ? largest(parts, now) : now;
    // Were others let in, these would have to leave first, but for what somebody who stays lost, as
    // that is deleted. So nobody is let in, and the rest leaves: that can be fetched.
    const both = bits.and(now, final);
    const held = [...stuck.keys()].filter((group) => group !== final && within(both, group));
    if (held.length > 0 && !within(final, now)) {
      final = (held.some((group) => within(now, group)) ? now : both) || largest(stuck, "");
    }
    finalReaders.set(s.id, final);
  }

  /** For each lot, the spaces it stays in for each view: one, but for a view it is left out in. */
  const leftOut = (i: number, view: string) => !!lots[i]!.without?.includes(view);
  const own = lots.map((lot) => lot.spaces.flatMap((id) => byId.get(id) ?? []).sort(fuller));
  const stays = lots.map((_, i) => {
    const kept = new Map<string, number[]>();
    for (const [view, group] of groups[i]!) {
      if (leftOut(i, view)) continue;
      const s = own[i]!.find((o) => o.view === view && finalReaders.get(o.id) === group);
      if (s) kept.set(view, [s.id]);
    }
    return kept;
  });
  const staysIn = (i: number, s: Space) => !!stays[i]!.get(s.view)?.includes(s.id);
  /** Whether the space holds what new readers may not see. What leaves it is gone before they come. */
  const isStale = (s: Space) =>
    (inside.get(s.id) ?? []).some(
      (i) => lots[i]!.waiting || (lots[i]!.old?.includes(s.id) && staysIn(i, s)),
    );
  // Where nothing stays but copies that are not to be written again, who else would be let in?
  for (const s of sorted) {
    const [now, final] = [readersNow(s), finalReaders.get(s.id)!];
    const there = inside.get(s.id) ?? [];
    if (within(final, now) || there.some((i) => staysIn(i, s))) continue;
    const parts = new Map<Bits, number>();
    for (const i of there.filter((n) => leftOut(n, s.view))) {
      const group = bits.and(now, groups[i]!.get(s.view) ?? "");
      if (group) parts.set(group, (parts.get(group) ?? 0) + lots[i]!.records);
    }
    finalReaders.set(s.id, largest(parts, now));
  }
  // Nothing new comes for a view left out, so the old copy stays with those who may read it. Where
  // others are let in, it goes: they would wait for it, all of them, for as long as it fails.
  lots.forEach((lot, i) => {
    for (const view of lot.without ?? []) {
      const group = groups[i]!.get(view);
      if (group === undefined) continue;
      const kept = own[i]!.filter((s) => {
        if (s.view !== view) return false;
        const [now, final] = [readersNow(s), finalReaders.get(s.id)!];
        const grows = !within(final, now) && !isStale(s);
        const after = grows ? final : bits.and(now, final);
        return within(after, group) && !(grows && lot.old?.includes(s.id));
      });
      if (kept.length) stays[i]!.set(view, kept.map((s) => s.id));
    }
  });

  /** Spaces that lots may go into, and those they wait for, by view and readers. */
  const open = new Map<string, number>();
  const coming = new Map<string, number>();
  const changing: { s: Space; now: Bits; final: Bits; stale: boolean }[] = [];
  for (const s of sorted) {
    const [now, final] = [readersNow(s), finalReaders.get(s.id)!];
    const there = inside.get(s.id) ?? [];
    let sure = true;
    if (now !== final) {
      // One that nothing stays in is about to be empty.
      if (!there.some((i) => staysIn(i, s))) continue;
      const stale = isStale(s);
      changing.push({ s, now, final, stale });
      // Were a widening waited for that waits for a lot to leave, two could wait for each other.
      sure = within(final, now) || (!stale && there.every((i) => staysIn(i, s)));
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
    const held: number[] = [];
    const heldViews = new Set<string>();
    for (const [view, group] of groups[i]!) {
      const kept = stays[i]!.get(view);
      if (kept) old.push(...kept);
      if (kept || leftOut(i, view)) continue;
      const name = `${view}:${group}`;
      const ready = open.get(name);
      const home = ready ?? coming.get(name);
      if (home === undefined) made.push(`new:${name}`);
      else old.push(home);
      if (ready === undefined && home !== undefined) {
        held.push(home);
        heldViews.add(view);
      }
    }
    const leaves = own[i]!.filter((s) => !old.includes(s.id)).sort((a, b) => a.id - b.id);
    for (const s of leaves) if (heldViews.has(s.view)) blocked.add(s.id);
    const lost = leaves
      .filter(
        (s) =>
          leftOut(i, s.view) ||
          !within(narrowed.get(s.id) ?? readersNow(s), groups[i]!.get(s.view) ?? ""),
      )
      .map((s) => s.id);
    return {
      lot,
      to: [...old.sort((a, b) => a - b), ...made],
      ...(held.length ? { held } : {}),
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
