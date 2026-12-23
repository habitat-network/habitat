// What the calls to Salesforce are measured by: the day's allowance, what the whole org has used,
// and, in a tick, how many calls it made. Asked before each call, and at once, so it has the counts
// of the store in memory; each call is counted in both before it is sent. Calls of others, such as
// chooseObjects beside a tick, are heard of with the next call.

import type { SharedSources } from "@habitat-network/connector-sdk";

import { PACE_MS, type CallKind, type Calls, type Counts } from "./allowance.ts";
import { notSent, usageOf } from "./source.ts";
import type { AsyncSalesforceStore } from "./store-rpc.ts";

/** Of the allowance, what is left to polls and their checks while a round needs the rest. */
export const POLLS = 1 / 4;
/** Nothing is asked while the whole org has used so much of its calls. */
const ORG_USED = 0.9;
/**
 * That is only learned from answers. So one call is made after so long, to see whether it is over.
 */
const ASK_AGAIN_MS = 15 * 60_000;

/** Whether the org has used so much of its calls that we stop. */
export const orgIsBusy = ({ usage }: Calls): boolean =>
  usage !== undefined && usage.used >= ORG_USED * usage.limit;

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
  isOverPart(calls, 1 - POLLS, (c) => c.round + c.other);
const pollsUsedUp = (calls: Calls): boolean => isOverPart(calls, POLLS, (c) => c.poll);
export const allUsedUp = (calls: Calls): boolean =>
  isOverPart(calls, 1, (c) => c.poll + c.round + c.other);
/** Not spread: of these there are few, and someone waits for them. */
const dayUsedUp = ({ day, allowed }: Calls): boolean =>
  day.poll + day.round + day.other + 1 > allowed;

export class Meter {
  private readonly store: AsyncSalesforceStore;
  private readonly now: () => number;
  /** Calls that may be made by this one. */
  private readonly most: number;
  private known: Calls;
  private made = 0;
  /** Of those, for polls and checks. */
  polls = 0;
  /** The one call was made that shows how the org is. */
  private hasAsked = false;
  /** A round is under way or due. */
  needsRound = false;
  /** Nothing more is to be asked, as the org waits, say. */
  isStopped = false;
  /** A poll or check was refused a call, as those had their part of the allowance. */
  isShort = false;
  /** A call was refused only because this one made its calls: the next tick could make it. */
  isCut = false;

  constructor(store: AsyncSalesforceStore, now: () => number, known: Calls, most = Infinity) {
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
      const isOld = this.now() - known.usage!.at >= ASK_AGAIN_MS;
      if (!isOld || this.hasAsked) return false;
    }
    if (kind === "other") return !dayUsedUp(known);
    if (allUsedUp(known)) return false;
    if (kind === "round") return !roundsUsedUp(known);
    return !this.needsRound || !pollsUsedUp(known);
  }

  more(kind: CallKind): boolean {
    if (this.isStopped) return false;
    if (!this.hasRoom(kind)) {
      if (kind === "poll") this.isShort = true;
      return false;
    }
    if (this.made < this.most) return true;
    this.isCut = true;
    return false;
  }

  /** The larger counts are right: some calls of ours may not be in the store's yet. */
  private heard(calls: Calls): void {
    const most = (a: Counts, b: Counts): Counts => ({
      poll: Math.max(a.poll, b.poll),
      round: Math.max(a.round, b.round),
      other: Math.max(a.other, b.other),
    });
    const { day, recent } = this.known;
    this.known = { ...calls, day: most(calls.day, day), recent: most(calls.recent, recent) };
  }

  private count(kind: CallKind, by: 1 | -1): void {
    this.made += by;
    this.known.day[kind] += by;
    this.known.recent[kind] += by;
    if (kind === "poll") this.polls += by;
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
          this.heard(await this.store.callSent(kind));
          let res: Response;
          try {
            res = await send(path, init);
          } catch (err) {
            if (notSent(err)) {
              this.count(kind, -1);
              await this.store.callRefused(kind);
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
