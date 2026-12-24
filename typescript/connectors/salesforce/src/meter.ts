// What the calls to Salesforce are measured by: the day's allowance, what the whole org has used,
// and, in a tick, how many calls it made. Asked before each call, and at once, so it has the counts
// of the store in memory; each call is counted in both before it is sent. Calls of others, such as
// chooseObjects beside a tick, are heard of with the next call.

import type { SharedSources } from "@habitat-network/connector-sdk";

import { isBusy, PACE_MS, type CallKind, type Calls, type Counts } from "./allowance.ts";
import { notSent, usageOf } from "./source.ts";
import type { AsyncSalesforceStore } from "./store-rpc.ts";

/** Of the allowance, what is left to polls and their checks while a round needs the rest. */
export const POLLS = 1 / 4;
/**
 * Of what is left to a round, the part for fetching records while there is something to list too; the
 * listings have the rest. What people read lasts 24 hours from when they listed it. So a load must
 * not take the calls from the listings, however much there is to fetch: rounds of 12 hours, the
 * longest that chooseObjects lets through, take 18 beside it. But it is to come to its end, too.
 */
const FETCHES = 1 / 3;
/** Calls a day for an admin's choice of objects that are beyond the allowance. */
const FOR_CHOICES = 50;
/**
 * That the org is busy is only learned from answers. So one call is made after so long, to see
 * whether it is over.
 */
const ASK_AGAIN_MS = 15 * 60_000;

/** Whether the org has used so much of its calls that we stop. */
export const orgIsBusy = ({ usage }: Calls): boolean => usage !== undefined && isBusy(usage);

const DAY_MS = 24 * 60 * 60_000;
/**
 * Whether another call would be more than this part of the allowance, of the day, or of the last
 * hours. One call every few hours is always for these, however small the org's limit is.
 */
const isOverPart = ({ day, recent, allowed }: Calls, part: number, of: (c: Counts) => number) =>
  of(day) + 1 > part * allowed ||
  (of(recent) > 0 && of(recent) + 1 > (part * allowed * PACE_MS) / DAY_MS);

/** Whether rounds have used their part, which is what polls leave them. */
export const roundsUsedUp = (calls: Calls): boolean =>
  isOverPart(calls, 1 - POLLS, (c) => c.round + c.fetch + c.other);
const listsUsedUp = (calls: Calls): boolean =>
  isOverPart(calls, (1 - POLLS) * (1 - FETCHES), (c) => c.round);
const fetchesUsedUp = (calls: Calls): boolean =>
  isOverPart(calls, (1 - POLLS) * FETCHES, (c) => c.fetch);
const pollsUsedUp = (calls: Calls): boolean => isOverPart(calls, POLLS, (c) => c.poll);
const sum = (c: Counts) =>
  c.poll + c.round + c.fetch + c.other + Math.max(c.choice - FOR_CHOICES, 0);
export const allUsedUp = (calls: Calls): boolean => isOverPart(calls, 1, sum);
/** Not spread: of these there are few, and someone waits for them. */
const dayUsedUp = ({ day, allowed }: Calls): boolean => sum(day) + 1 > allowed;

/** What one tick may do before it stops. */
export interface Most {
  calls: number;
  /** Characters of the records it fetched. */
  read: number;
}

export class Meter {
  private readonly store: AsyncSalesforceStore;
  private readonly now: () => number;
  /** What may be done by this one. */
  private readonly most?: Most;
  private known: Calls;
  private made = 0;
  private read = 0;
  /** Calls for polls and checks, and what was read with them. */
  readonly polls = { calls: 0, read: 0 };
  /** The one call was made that shows how the org is. */
  private hasAsked = false;
  /** A round is under way or due. */
  needsRound = false;
  /** There is something to list, or will be soon. */
  needsLists = false;
  /** There are records to fetch. */
  needsFetches = false;
  /** Someone's listing is about to grow too old: nothing is fetched. */
  isLate = false;
  /** Nothing more is to be asked, as the org waits, say. */
  isStopped = false;
  /** A poll or check was refused a call, as those had their part of the allowance. */
  isShort = false;
  /** A call was refused only because this one did what it may: the next tick could make it. */
  isCut = false;

  constructor(store: AsyncSalesforceStore, now: () => number, known: Calls, most?: Most) {
    this.store = store;
    this.now = now;
    this.known = known;
    this.most = most;
  }

  get allowed(): number {
    return this.known.allowed;
  }

  /** Whether the allowance and the org's use leave room for such a call. */
  private hasRoom(kind: CallKind): boolean {
    const { known } = this;
    if (orgIsBusy(known)) {
      if (kind === "choice") return false;
      const isOld = this.now() - known.usage!.at >= ASK_AGAIN_MS;
      if (!isOld || this.hasAsked) return false;
    }
    if (kind === "choice") return known.day.choice < FOR_CHOICES || !dayUsedUp(known);
    if (kind === "other") return !dayUsedUp(known);
    if (allUsedUp(known)) return false;
    if (kind === "round") {
      return !roundsUsedUp(known) && (!this.needsFetches || this.isLate || !listsUsedUp(known));
    }
    if (kind === "fetch") {
      return !this.isLate && !roundsUsedUp(known) && (!this.needsLists || !fetchesUsedUp(known));
    }
    return !this.needsRound || !pollsUsedUp(known);
  }

  more(kind: CallKind): boolean {
    if (this.isStopped) return false;
    if (!this.hasRoom(kind)) {
      if (kind === "poll") this.isShort = true;
      return false;
    }
    if (!this.most || (this.made < this.most.calls && this.read < this.most.read)) return true;
    this.isCut = true;
    return false;
  }

  /** Records were fetched, of so many characters. */
  hasRead(kind: CallKind, characters: number): void {
    this.read += characters;
    if (kind === "poll") this.polls.read += characters;
  }

  /** The larger counts are right: some calls of ours may not be in the store's yet. */
  private heard(calls: Calls): void {
    const most = (a: Counts, b: Counts): Counts => ({
      poll: Math.max(a.poll, b.poll),
      round: Math.max(a.round, b.round),
      fetch: Math.max(a.fetch, b.fetch),
      choice: Math.max(a.choice, b.choice),
      other: Math.max(a.other, b.other),
    });
    const { day, recent } = this.known;
    this.known = { ...calls, day: most(calls.day, day), recent: most(calls.recent, recent) };
  }

  private count(kind: CallKind, by: 1 | -1): void {
    this.made += by;
    this.known.day[kind] += by;
    this.known.recent[kind] += by;
    if (kind === "poll") this.polls.calls += by;
  }

  /** The sources, with every request counted that reaches Salesforce. */
  counted(sources: SharedSources, kind: CallKind): SharedSources {
    return {
      connections: () => sources.connections(),
      fetch: (id) => {
        const send = sources.fetch(id);
        return async (path, init) => {
          // Before anything is awaited: the next of several at once asks more() right after this.
          this.count(kind, 1);
          if (orgIsBusy(this.known)) this.hasAsked = true;
          this.heard(await this.store.callSent(kind, id));
          let res: Response;
          try {
            res = await send(path, init);
          } catch (err) {
            if (notSent(err)) {
              this.count(kind, -1);
              await this.store.callRefused(kind, id);
            }
            throw err;
          }
          const usage = usageOf(res.headers);
          const calls = usage && (await this.store.sawUsage(id, usage));
          if (calls) this.heard(calls);
          return res;
        };
      },
    };
  }
}
