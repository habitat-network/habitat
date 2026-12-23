// SalesforceStore across Durable Object RPC: one method that takes a store method's name and its
// arguments, and the store as the connector sees it from a Worker.

import type { AllowanceHooks, SalesforceAllowance } from "./allowance.ts";
import type { EditsHooks, SalesforceEdits } from "./edits.ts";
import type { ProgressHooks, SalesforceProgress } from "./progress.ts";
import type { SalesforceStore } from "./store.ts";

/** What the parts of the store call of each other. */
type StoreHooks = "edited" | "giveUpOn" | "hasToPlace" | "waiting" | "unasked" | "nextNumber";

/** Of the store and its parts, whose names are all different. */
type StoreMethods = Omit<SalesforceStore, "now" | "progress" | "edits" | "schedule" | StoreHooks> &
  Omit<SalesforceProgress, ProgressHooks> &
  Omit<SalesforceEdits, EditsHooks> &
  Omit<SalesforceAllowance, AllowanceHooks>;

/** SalesforceStore as seen across Durable Object RPC. */
export type AsyncSalesforceStore = {
  [M in keyof StoreMethods]: (
    ...args: Parameters<StoreMethods[M]>
  ) => Promise<ReturnType<StoreMethods[M]>>;
};

/** Those of progress.ts. */
const PROGRESS: Record<Exclude<keyof SalesforceProgress, ProgressHooks>, true> = {
  pause: true,
  resume: true,
  paused: true,
  expire: true,
  syncLinks: true,
  learned: true,
  putAside: true,
  limited: true,
  unlimited: true,
  aside: true,
  states: true,
  widest: true,
  resting: true,
  setOrgName: true,
  orgNames: true,
  beginRound: true,
  round: true,
  endRound: true,
  roundTook: true,
  isLoading: true,
  needs: true,
  sizes: true,
  nextTurns: true,
  described: true,
  savePage: true,
  failListing: true,
  failPage: true,
  restartListing: true,
  describeSoon: true,
  listingErrors: true,
  nextPlacing: true,
  finishObject: true,
  trying: true,
  tried: true,
  placingErrors: true,
  lossesToPlace: true,
  placedLosses: true,
  held: true,
  nextEdited: true,
  usersToRead: true,
  saveUsers: true,
  people: true,
};

/** Those of edits.ts. */
const EDITS: Record<Exclude<keyof SalesforceEdits, EditsHooks>, true> = {
  question: true,
  beginPoll: true,
  lastPoll: true,
  polledAt: true,
  polledTo: true,
  pollErrors: true,
  bestSlot: true,
  nextPolls: true,
  polled: true,
  pollFailed: true,
  nextChecks: true,
  checked: true,
  checkFailed: true,
};

/** Those of allowance.ts. */
const ALLOWANCE: Record<Exclude<keyof SalesforceAllowance, AllowanceHooks>, true> = {
  calls: true,
  callSent: true,
  callRefused: true,
  sawUsage: true,
  setPollsShort: true,
  pollTime: true,
  startPoll: true,
  want: true,
  wanted: true,
  startRound: true,
  numberNext: true,
  takeTick: true,
  inTurn: true,
  setTurn: true,
  applyAgain: true,
  listIsOld: true,
  saveList: true,
  list: true,
  saveCounts: true,
  counts: true,
};

/** Every method a caller may name; a record, so that leaving one out does not compile. */
const METHODS: Record<keyof AsyncSalesforceStore, true> = {
  ...PROGRESS,
  ...EDITS,
  ...ALLOWANCE,
  org: true,
  setOrg: true,
  pickOrg: true,
  objects: true,
  setObjects: true,
  choose: true,
  syncConnections: true,
  learn: true,
  setError: true,
  failed: true,
  refused: true,
  worked: true,
  fetchedNothing: true,
  fetched: true,
  silent: true,
  loseConnection: true,
  connections: true,
  setView: true,
  views: true,
  describe: true,
  page: true,
  answered: true,
  gains: true,
  toCheck: true,
  check: true,
  beginPlacing: true,
  endPlacing: true,
  passed: true,
  beginPass: true,
  endPass: true,
  owedPlacings: true,
  lots: true,
  inLot: true,
  others: true,
  current: true,
  ready: true,
  mustLeave: true,
  left: true,
  willWrite: true,
  placed: true,
  leaveOut: true,
  leftOut: true,
  forget: true,
  spaces: true,
  schemaSpaces: true,
  placedObjects: true,
  unusedSchemaSpaces: true,
  addSpace: true,
  setReaders: true,
  renameView: true,
  beginApply: true,
  applied: true,
  toApply: true,
  missing: true,
  missingSpaces: true,
  found: true,
  setHolds: true,
  emptySpaces: true,
  dropSpaces: true,
  removeSpaces: true,
  dyingSpaces: true,
  dropSpace: true,
  forgetObject: true,
};

/** Runs one method by name; a name that is not a store method is refused. */
export function callStore(store: SalesforceStore, method: string, args: unknown[]): unknown {
  if (!Object.hasOwn(METHODS, method)) {
    throw new TypeError(`SalesforceStore has no method ${method}`);
  }
  let of: object = store;
  if (Object.hasOwn(EDITS, method)) of = store.edits;
  else if (Object.hasOwn(PROGRESS, method)) of = store.progress;
  else if (Object.hasOwn(ALLOWANCE, method)) of = store.schedule;
  const run = (of as unknown as Record<string, (...a: unknown[]) => unknown>)[method]!;
  return run.apply(of, args);
}

/** An AsyncSalesforceStore that sends each call, by name, through `call`. */
export function storeVia(
  call: (method: string, args: unknown[]) => Promise<unknown>,
): AsyncSalesforceStore {
  return Object.fromEntries(
    Object.keys(METHODS).map((m) => [m, (...args: unknown[]) => call(m, args)]),
  ) as unknown as AsyncSalesforceStore;
}

/** Wraps a SalesforceStore as an AsyncSalesforceStore (tests, and in-process use). */
export function asyncSalesforceStore(store: SalesforceStore): AsyncSalesforceStore {
  return storeVia(async (method, args) => callStore(store, method, args));
}
