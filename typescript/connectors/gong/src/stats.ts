// The passes over statistics and coaching: a record for each user, or manager, and calendar month,
// as far back as calls are wanted. A month still going on, or just over, is read again every day.
// One read two days after its end is fixed, and never asked for again.
//
// The first run may take days, as each pass has few requests. So each day begins with the current
// month, and then goes on where the older ones, newest first, were left.
//
// Months are the company's, in a time zone that Gong's API does not tell. Its today is taken to be
// that of UTC-12, the last place where a day begins: Gong refuses a range that ends after today.

import { Rules, type People } from "./access.ts";
import type { PassRun, Step } from "./people.ts";
import type { PassName } from "./schedule.ts";
import { GongError, TooLarge, type Coaching, type Range, type Stats } from "./source.ts";
import { NS, placeAll, removeAll, type Placed } from "./spaces.ts";

const HOUR = 3_600_000;
const DAY = 24 * HOUR;

/** Users asked for at once: for a whole company Gong can time out. */
const USERS = 100;
/** Days after which a month's figures are taken to be final. */
const SETTLING_DAYS = 2;

/** On so many days Gong is asked again for a month it refuses some of. */
const REFUSALS = 5;

/** A month being read, as saved between steps. Its range and its questions stay as they began. */
interface Reading<Ask> {
  /** YYYY-MM. */
  month: string;
  /** Days; `to` is exclusive. */
  range: Range;
  /** It ended long enough ago to be fixed once this is done. */
  final: boolean;
  /** What is still to be asked. */
  left: Ask[];
  /** Records given so far, by id, where only the whole month tells which are gone. */
  given: string[];
  /** An answer is missing: what was not given may be there all the same. */
  partial?: boolean;
  /** Something of it is to be read again: it is not to be fixed. */
  again?: boolean;
  /** Gong refused an answer. That may pass, but not after many days. */
  refused?: boolean;
}

/** Where a run stands. */
interface At<Ask> {
  /** The UTC day it last began with the newest month: the day requests are counted by. */
  day: number;
  reading: Reading<Ask>;
  /** An older month left when that day began, to go on with after the newest. */
  later?: Reading<Ask>;
}

interface Answer<Ask> extends Pick<Reading<Ask>, "partial" | "again" | "refused"> {
  items: Placed[];
  /** Records it says are gone. */
  gone?: { collection: string; ids: string[] }[];
  /** To be asked in place of the question, whose answer was too large. */
  instead?: Ask[];
}

interface Monthly<Ask> {
  name: PassName;
  collections: string[];
  /** Everything to ask about one month. */
  asks(people: People): Ask[];
  ask(run: PassRun, ask: Ask, reading: Reading<Ask>): Promise<Answer<Ask>>;
  /** What was not given in a whole month is gone. Otherwise each answer says what is. */
  byMonth: boolean;
}

/** Each active user's statistics, for whoever may see them in every workspace the user is in. */
export const statsPass = (run: PassRun): Promise<Step> => step(STATS, run);
/** Each manager's coaching, for whoever may see it of the manager and of everyone they coached. */
export const coachingPass = (run: PassRun): Promise<Step> => step(COACHING, run);

const KINDS = [
  { kind: "interaction", collection: `${NS}.interactionStats` },
  { kind: "aggregate", collection: `${NS}.aggregateActivity` },
  { kind: "daily", collection: `${NS}.dailyActivity` },
] as const;

const STATS: Monthly<string[]> = {
  name: "stats",
  collections: KINDS.map((k) => k.collection),
  byMonth: false,
  // Nobody reads those of a user who is not active, and what there is of them stays.
  asks({ persons }) {
    const users = persons.filter((p) => p.active).map((p) => p.id).sort();
    const parts: string[][] = [];
    for (let at = 0; at < users.length; at += USERS) parts.push(users.slice(at, at + USERS));
    return parts;
  },
  // All three in one step: a user's records go into their space together.
  async ask({ client }, users, { month, range }) {
    const idOf = (user: string) => `${user}:${month}`;
    const items: Placed[] = [];
    const gone: { collection: string; ids: string[] }[] = [];
    let active = false;
    let again = false;
    for (const { kind, collection } of KINDS) {
      let stats: Stats[] | undefined;
      try {
        stats = await client.stats(kind, range, users);
      } catch (err) {
        if (!(err instanceof TooLarge)) throw err;
        if (users.length > 1) {
          const half = Math.ceil(users.length / 2);
          return { items: [], instead: [users.slice(0, half), users.slice(half)] };
        }
        // Nor will it be smaller next time.
        warnTooLarge(collection, idOf(users[0]!));
        continue;
      }
      if (!stats) {
        // Not that there is nothing, if they were active: one user is not found, which hides all.
        if (kind === "daily" && active) again = true;
        continue;
      }
      const of = new Map(stats.map((item) => [item.userId, item]));
      for (const user of users) {
        const value = of.get(user);
        const spec = { kind: "stats" as const, user };
        if (value) items.push({ collection, id: idOf(user), spec, value, parent: month });
      }
      gone.push({ collection, ids: users.filter((user) => !of.has(user)).map(idOf) });
      if (kind === "aggregate") active = stats.length > 0;
    }
    return { items, gone, again };
  },
};

const COACHING: Monthly<{ workspace: string; senior: string }> = {
  name: "coaching",
  collections: [`${NS}.coaching`],
  // A manager may have moved from one senior manager to another.
  byMonth: true,
  /** Gong gives the coaching by those who report to the one asked about: by managers of managers. */
  asks({ persons, workspaces }) {
    const known = new Set(persons.map((p) => p.id));
    const reports = persons.filter((p) => p.managerId && p.managerId !== p.id);
    const managers = new Set(reports.map((p) => p.managerId!));
    const above = reports.filter((p) => managers.has(p.id)).map((p) => p.managerId!);
    const seniors = [...new Set(above)].filter((id) => known.has(id)).sort();
    return [...workspaces]
      .sort()
      .flatMap((workspace) => seniors.map((senior) => ({ workspace, senior })));
  },
  async ask({ client }, { workspace, senior }, { month, range }) {
    const collection = `${NS}.coaching`;
    const times = { from: `${range.from}T00:00:00Z`, to: `${range.to}T00:00:00Z` };
    let read: Coaching[];
    try {
      read = await client.coaching(workspace, senior, times);
    } catch (err) {
      // One that Gong has no answer for must not keep the others' from being read.
      if (err instanceof TooLarge) {
        warnTooLarge(collection, `${senior}:${workspace}:${month}`);
        return { items: [], partial: true };
      }
      if (err instanceof GongError && err.status === 400) {
        console.warn("gong connector: coaching refused", { senior, workspace, month });
        return { items: [], partial: true, refused: true };
      }
      throw err;
    }
    const items = read.flatMap((value): Placed[] => {
      const manager = value.manager?.id;
      const reports = value.directReportsMetrics ?? [];
      if (!manager || reports.length === 0) return [];
      // Someone it does not name is covered, like nobody we know of, only by who sees everyone.
      const people = [manager, ...reports.map((r) => r?.report?.id ?? "")];
      const spec = { kind: "coachings" as const, workspace, people: [...new Set(people)].sort() };
      return [{ collection, id: `${manager}:${workspace}:${month}`, spec, value, parent: month }];
    });
    return { items };
  },
};

export const warnTooLarge = (collection: string, id: string) =>
  console.warn("gong connector: answer too large for pear's proxy", { collection, id });

/** One question about one month. Safe to repeat. */
async function step<Ask>(pass: Monthly<Ask>, run: PassRun): Promise<Step> {
  const { ctx, store, now } = run;
  const people = await store.people();
  if (!people) throw new Error(`gong connector: users and profiles come before ${pass.name}`);
  let at = run.cursor as At<Ask> | undefined;
  // One not final is the newest itself: with very many users, it takes longer than a day.
  if (!at || (at.reading.final && at.day < dayOf(now))) {
    at = await nextOf(pass, run, people, undefined, at?.reading);
  }
  if (!at) return { done: true };

  const [ask, ...rest] = at.reading.left as [Ask, ...Ask[]];
  const answer = await pass.ask(run, ask, at.reading);
  const { items, gone = [], instead = [], partial, again, refused } = answer;
  for (const { collection, ids } of gone) await removeAll(ctx, store, collection, ids);
  const { reading } = at;
  const read: Reading<Ask> = {
    ...reading,
    left: [...instead, ...rest],
    given: pass.byMonth ? [...reading.given, ...items.map((item) => item.id)] : [],
    partial: reading.partial || partial,
    refused: reading.refused || refused,
  };
  // Where one answer has the whole month, before it is placed: a record that pear always refuses
  // would keep the others readable. After several, the month must be known to be read once more.
  const took = pass.asks(people).length === 1 && (await removeUngiven(pass, run, read));
  const { held } = await placeAll(ctx, store, new Rules(people), items);
  const after: Reading<Ask> = {
    ...read,
    again: reading.again || again || took || held.length > 0,
  };
  if (after.left.length > 0) return { cursor: { ...at, reading: after } satisfies At<Ask> };

  await finish(pass, run, after);
  const next = await nextOf(pass, run, people, after, at.later);
  return next ? { cursor: next } : { done: true };
}

/** Takes out what no answer about the month gave, once all are there. True: there was some. */
async function removeUngiven<Ask>(
  pass: Monthly<Ask>,
  { ctx, store }: PassRun,
  { month, left, given, partial }: Reading<Ask>,
): Promise<boolean> {
  if (!pass.byMonth || partial || left.length > 0) return false;
  let took = false;
  const has = new Set(given);
  for (const collection of pass.collections) {
    const gone = (await store.childrenOf(collection, [month])).filter((id) => !has.has(id));
    await removeAll(ctx, store, collection, gone);
    took ||= gone.length > 0;
  }
  return took;
}

/** Every question about the month was asked. */
async function finish<Ask>(
  pass: Monthly<Ask>,
  run: PassRun,
  reading: Reading<Ask>,
): Promise<void> {
  const { ctx, store, now } = run;
  const { month, final, again, refused } = reading;
  const took = await removeUngiven(pass, run, reading);
  // Someone who moved while the month was read may have been missed: it is read once more.
  if (!final || again || took) return;
  // As with a senior manager Gong does not know any more: it would be asked for every day for ever.
  if (refused && (await store.refusedMonth(pass.name, month, dayOf(now))) < REFUSALS) return;
  for (const collection of pass.collections) {
    // Of a user not asked about, say. What is there is not known, nor will it be written again: the
    // month would be read for ever.
    const ids = await store.childrenOf(collection, [month]);
    const unsettled = (await store.locations(collection, ids)).filter((l) => l.hash === null);
    await removeAll(ctx, store, collection, unsettled.map((l) => l.id));
  }
  await store.fixMonth(pass.name, month);
}

/**
 * What to read after a month, or to begin with: the months not over for long, newest first; then
 * `later`, or else the newest of the older ones that is not fixed; then those before it.
 */
async function nextOf<Ask>(
  pass: Monthly<Ask>,
  { store, now }: PassRun,
  people: People,
  after?: Reading<Ask>,
  later?: Reading<Ask>,
): Promise<At<Ask> | undefined> {
  const left = pass.asks(people);
  // Then nothing is learnt of any month, so none is to be fixed.
  if (left.length === 0) return undefined;
  const day = dayOf(now);
  const today = new Date(now - 12 * HOUR).toISOString().slice(0, 10);
  const begin = ({ month, range, final }: Month): At<Ask> => ({
    day,
    reading: { month, range, final, left, given: [] },
    later,
  });
  const months = monthsOf(await store.since(), today);
  const older = after ? months.filter((m) => m.month < after.month) : months;
  if (!after?.final) {
    const recent = older.find((m) => !m.final);
    if (recent) return begin(recent);
    if (later) return { day, reading: later };
  }
  const fixed = new Set(await store.fixedMonths(pass.name, pass.collections));
  const next = (after?.final ? older : months).find((m) => m.final && !fixed.has(m.month));
  return next && begin(next);
}

type Month = Pick<Reading<unknown>, "month" | "range" | "final">;

/** The months from the chosen date to today, exclusive, newest first. */
function monthsOf(since: string, today: string): Month[] {
  const first = since.slice(0, 7);
  const out: Month[] = [];
  // On the first of a month, nothing of it is over.
  let month = addDays(today, -1).slice(0, 7);
  while (month >= first) {
    const from = `${month}-01`;
    // 31 days on is always in the next month.
    const end = `${addDays(from, 31).slice(0, 7)}-01`;
    const final = today >= addDays(end, SETTLING_DAYS);
    out.push({ month, range: { from, to: end < today ? end : today }, final });
    month = addDays(from, -1).slice(0, 7);
  }
  return out;
}

export const addDays = (day: string, days: number) =>
  new Date(Date.parse(day) + days * DAY).toISOString().slice(0, 10);

/** The UTC day, counted from 1970. */
const dayOf = (now: number) => Math.floor(now / DAY);
