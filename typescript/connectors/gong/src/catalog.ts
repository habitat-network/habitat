// The passes over the catalog and over tasks.
//
// The catalog is a run of lists, once a day: workspaces, their settings, users, call outcomes and
// flows. Each is placed as it is read, and only once all of it was read are the records taken out
// that it no longer has. A list that can't be read leaves what is there, and holds up no other.
//
// Gong lists flows only as some user with Gong Engage sees them, and does not say who has it: they
// are asked one after another, few a day, and what Gong answers is kept. Where nobody is found, the
// flows already mirrored are asked for by id, which needs no user.
//
// Tasks take a request for each linked user and workspace, more than a large company has in a day.
// So the pass goes round in two queues: lists that hold tasks, where someone may lose one, and all
// others. Whoever waited longest is next, on whatever day. During the first sync, a pass of its own
// reads each list for the first time, from the first sync's share.
//
// Flows and tasks hold prospects' personal data. Once Gong Engage ended, nothing would correct them
// any more, so they go.

import { PearError } from "@habitat-network/connector-sdk";

import { Rules, type People } from "./access.ts";
import { isBadRequest, mayRestart } from "./calls.ts";
import { WentOn, type PassRun, type Step } from "./people.ts";
import type { PassName } from "./schedule.ts";
import {
  BadAnswer,
  CursorExpired,
  GongError,
  isGongs403,
  TooLarge,
  type Flow,
} from "./source.ts";
import {
  isRateLimit,
  isRefusal,
  NS,
  placeAll,
  removeAll,
  SpacesMissing,
  type Placed,
} from "./spaces.ts";
import { warnTooLarge } from "./stats.ts";
import type { Engage, TaskList } from "./store.ts";

const DAY = 24 * 3_600_000;
const WEEK = 7 * DAY;

/** Users not known to have Gong Engage asked for flows in one run, at most. */
const LISTERS = 10;
/** Users known to have it that one workspace asks in vain in a run. */
const KNOWN = 3;
/** Flows asked for by id in one step, which is one request. */
const CHECKED = 20;
/** A user refused again after so long, and never answered otherwise between, loses their tasks. */
const REFUSED_MS = 30 * DAY;
/** Lists of tasks that may fail in a row before the pass waits. */
const FAILING = 5;
/** Records taken out in one step that belong to no list any more. */
const STRAYS = 500;

const FLOW = `${NS}.flow`;
const TASK = `${NS}.task`;

/** An object of Gong's list. */
interface Item {
  collection: string;
  id: unknown;
  /** Null for the company's own; undefined when Gong names none. */
  workspace: unknown;
  value: unknown;
}

const itemsOf = (kind: string, idField: string, values: unknown[], company = false): Item[] =>
  (values as (Record<string, unknown> | null)[]).map((value) => ({
    collection: `${NS}.${kind}`,
    id: value?.[idField],
    // Gong's null is not that: it names no workspace.
    workspace: company ? null : (value?.workspaceId ?? undefined),
    value,
  }));

/** The lists but for flows, in the order they are read: the records they hold, and how to ask. */
const LISTS: Record<
  string,
  {
    kinds: string[];
    read(client: PassRun["client"], page?: string): Promise<{ items: Item[]; cursor?: string }>;
  }
> = {
  workspaces: {
    kinds: ["workspace"],
    async read(client) {
      const items = itemsOf("workspace", "id", await client.workspaces());
      return { items: items.map((item) => ({ ...item, workspace: item.id })) };
    },
  },
  trackers: {
    kinds: ["keywordTracker", "aiTracker"],
    async read(client) {
      const all = await client.settings("trackers");
      const of = (kind: string, list: string) => {
        const some = all.filter((tracker) => tracker.trackerList === list);
        // Which list it came in is not Gong's to say in the tracker.
        return itemsOf(kind, "trackerId", some.map(({ trackerList: _, ...tracker }) => tracker));
      };
      const [keyword, ai] = [of("keywordTracker", "keywordTrackers"), of("aiTracker", "aiTrackers")];
      return { items: [...keyword, ...ai] };
    },
  },
  scorecards: {
    kinds: ["scorecard"],
    read: async (client) => ({
      items: itemsOf("scorecard", "scorecardId", await client.settings("scorecards")),
    }),
  },
  briefs: {
    kinds: ["briefType"],
    read: async (client) => ({
      items: itemsOf("briefType", "briefId", await client.settings("briefs")),
    }),
  },
  outcomes: {
    kinds: ["callOutcome"],
    // Gong gives them no id. Their names are unique.
    read: async (client) => ({
      items: itemsOf("callOutcome", "callOutcome", await client.settings("outcomes"), true),
    }),
  },
  users: {
    kinds: ["user"],
    async read(client, page) {
      const { items, cursor } = await client.users(page);
      return { items: itemsOf("user", "id", items, true), cursor };
    },
  },
};

/** The name of the list of a workspace's flows. */
const flowsOf = (workspace: string) => `flows:${workspace}`;

/** Where the catalog pass stands. */
interface At {
  /** The lists still to read, by name. The first is being read. */
  left: string[];
  /** Of the first: Gong's cursor for its next page, how many were read, and the ids they had. */
  page?: string;
  pages?: number;
  given?: string[];
  /** Whom its flows are listed as: a cursor belongs to what gave it. */
  lister?: string;
  /** Whom its flows were asked for in vain, and how many of them were known to have Gong Engage. */
  tried?: string[];
  known?: number;
  /** Listing them failed: its flows are only asked for by id. */
  byId?: boolean;
  /** The last of its flows that was asked for by id. */
  checked?: string;
  /** Users this run asked for flows in vain, less those known, and how many one workspace may. */
  refused: number;
  quota: number;
  /** The last workspace such users were asked in: the next run begins after it. */
  after?: string;
  /** Gong gave one of the lists but for flows: it does not refuse just anything. */
  answered?: boolean;
  /** Some user was found to list flows as. */
  found?: boolean;
  /** The UTC day Gong said that the company has no Gong Engage, counted from 1970. */
  denied?: number;
  /** Lists that failed, and how. */
  failed: { list: string; error: string }[];
  /** Those that failed are being read once more. */
  again?: boolean;
}

/** A page of one list. */
export async function catalogPass(run: PassRun): Promise<Step> {
  const { store } = run;
  const people = await store.people();
  if (!people) throw new Error("gong connector: users and profiles come before the catalog");
  const flows = [...people.workspaces].sort().map(flowsOf);
  const from = run.cursor as At | Next | undefined;
  const at = from && "left" in from ? from : await begin(run, people, from?.after);
  const [list] = at.left;
  if (list === undefined) return finish(run, at, flows);
  try {
    if (LISTS[list]) {
      const { items, cursor } = await LISTS[list].read(run.client, at.page);
      return { cursor: await mirror(run, people, { ...at, answered: true }, items, cursor) };
    }
    return { cursor: await listFlows(run, people, at, list.slice(flowsOf("").length)) };
  } catch (err) {
    if (!isGongs(err)) throw err;
    if (at.page && isBadRequest(err) && (await mayRestart(store, nameOf(list), at.pages ?? 0))) {
      return { cursor: startAgain(at) };
    }
    const next = passOver(at, list, err);
    if (LISTS[list] || at.byId) return { cursor: next };
    // One that is the company's no longer must not stay readable for as long as this fails.
    return { cursor: { ...next, left: at.left, byId: true } satisfies At };
  }
}

/** What a run of the catalog leaves to the next. */
type Next = Pick<At, "after">;

/**
 * A new run. Workspaces where someone is known to have Gong Engage come first, as others may use up
 * the run's requests; those take turns, each with a part of the users that may be asked.
 */
async function begin({ store }: PassRun, people: People, after = ""): Promise<At> {
  const has = new Set((await store.engage()).filter((row) => row.has).map((row) => row.user));
  const rules = new Rules(people);
  const isKnown = (workspace: string) => rules.withProfile(workspace).some((u) => has.has(u));
  const all = [...people.workspaces].sort();
  const unknown = all.filter((workspace) => !isKnown(workspace));
  const inTurn = [...unknown.filter((w) => w > after), ...unknown.filter((w) => w <= after)];
  const order = [...all.filter(isKnown), ...inTurn].map(flowsOf);
  const quota = Math.ceil(LISTERS / Math.max(1, unknown.length));
  return { left: [...Object.keys(LISTS), ...order], refused: 0, quota, after, failed: [] };
}

/** What the list's restarts are counted under. */
const nameOf = (list: string) => `${"catalog" satisfies PassName} ${list}`;

/** The first list from its first page, with someone else to list it as. */
const startAgain = ({ page: _, pages: _n, given: _g, lister: _l, ...at }: At): At => at;
const nextList = (at: At): At => {
  const { tried: _, known: _k, byId: _b, checked: _c, ...rest } = startAgain(at);
  return { ...rest, left: at.left.slice(1) };
};

/**
 * What failed is what Gong answered to this request. Anything else, such as a limit on requests or
 * what pear says, is about the whole run.
 */
const isGongs = (err: unknown): err is Error =>
  [GongError, TooLarge, CursorExpired, BadAnswer].some((kind) => err instanceof kind);

/**
 * Whether a failure is only warned about, as asking again would not help: an answer too large, or
 * one of the ways Gong says that the company has no such thing. Not if it isn't Gong that says so.
 */
function isWarnedOf(err: Error, what: string): boolean {
  if (err instanceof TooLarge) warnTooLarge(what, err.message);
  else if (err instanceof GongError && isGivenUp(err)) {
    console.warn("gong connector: not listed", { what, error: err.message });
  } else return false;
  return true;
}

const isGivenUp = ({ status, errors }: GongError) =>
  errors !== undefined && [400, 403, 404].includes(status);

/** The list can't be read. What is there of it stays. */
function passOver(at: At, list: string, err: Error): At {
  const next = nextList(at);
  // Also when the flows can't be asked for by id either.
  if (isWarnedOf(err, list) || at.failed.some((failed) => failed.list === list)) return next;
  return { ...next, failed: [...at.failed, { list, error: err.message }] };
}

/**
 * Places a page of the list. Before the last, takes out what the list no longer has: after it, a
 * record that pear always refuses would keep that readable. Not if some item has no id, as it may
 * be any of those.
 */
async function mirror(
  { ctx, store }: PassRun,
  people: People,
  at: At,
  items: Item[],
  cursor: string | undefined,
  /** Ids to be left as they are. */
  kept: string[] = [],
): Promise<At> {
  const list = at.left[0]!;
  const known = new Set(people.workspaces);
  const placed: Placed[] = [];
  const away = new Map<string, string[]>();
  const given = [...(at.given ?? []), ...kept];
  let nameless = false;
  for (const { collection, id, workspace, value } of items) {
    if (!isId(id)) {
      nameless = true;
      continue;
    }
    // Of an unknown workspace, nobody knows who may read it.
    if (isId(workspace) && !known.has(workspace)) {
      away.set(collection, [...(away.get(collection) ?? []), id]);
      continue;
    }
    given.push(id);
    // It names no workspace, though it is still there: any copy stays where it is.
    if (workspace !== null && !isId(workspace)) continue;
    placed.push({ collection, id, spec: { kind: "catalog", workspace }, value, parent: list });
  }
  for (const [collection, ids] of away) await removeAll(ctx, store, collection, ids);
  if (!cursor && !nameless) {
    const has = new Set(given);
    const collections = LISTS[list]?.kinds.map((kind) => `${NS}.${kind}`) ?? [FLOW];
    for (const collection of collections) {
      const gone = (await store.childrenOf(collection, [list])).filter((id) => !has.has(id));
      await removeAll(ctx, store, collection, gone);
    }
  }
  // One held back is written the next day: nothing says it was.
  await placeAll(ctx, store, new Rules(people), placed);
  if (nameless) throw new BadAnswer(`gong connector: ${list}: an item has no id`);
  if (cursor) return { ...at, page: cursor, pages: (at.pages ?? 0) + 1, given };

  await store.clearRestarts(nameOf(list));
  return nextList(at);
}

const isId = (id: unknown): id is string => typeof id === "string" && id !== "";

/**
 * A page of a workspace's flows. The listing has those of the user it is asked for as well: only
 * the company's are mirrored, and only while Gong says that they are.
 */
async function listFlows(run: PassRun, people: People, at: At, workspace: string): Promise<At> {
  const { ctx, store, client } = run;
  if (at.byId) return checkFlows(run, at);
  const lister = at.lister ?? (await findLister(run, people, at, workspace));
  const email = people.persons.find((person) => person.id === lister)?.email;
  if (!lister || !email) return at.page ? startAgain(at) : checkFlows(run, at);
  let listed;
  try {
    listed = await client.flows(email, workspace, at.page);
  } catch (err) {
    const without = isGongs403(err);
    // Or it may be Gong refusing the address, or the workspace. On a later page, the cursor.
    if (!without && (at.page || !isBadRequest(err))) throw err;
    const isKnown = (await store.engage()).some(({ user, has }) => user === lister && has);
    await store.setEngage(lister, without ? false : null);
    const next = { ...startAgain(at), tried: [...(at.tried ?? []), lister] };
    if (isKnown) return { ...next, known: (at.known ?? 0) + 1 };
    return { ...next, refused: at.refused + 1, after: workspace };
  }
  if (!at.page) await store.setEngage(lister, true);

  const isOpen = (flow: Flow | null) => flow?.visibility === "Company";
  const closed = (flows: Flow[]) => flows.filter((flow) => flow && !isOpen(flow)).map((f) => f.id);
  // Before their steps are asked for, which may fail.
  await removeAll(ctx, store, FLOW, closed(listed.items).filter(isId));
  const open = new Map(listed.items.filter(isOpen).map((flow) => [flow.id, flow]));
  const { flows, tooLarge } = await client.flowSteps([...open.keys()].filter(isId));
  for (const id of tooLarge) warnTooLarge(FLOW, id);
  // Each answer has fields that the other lacks. The steps' came later.
  const whole = flows.map((flow) => ({ ...open.get(flow.id), ...flow }));
  await removeAll(ctx, store, FLOW, closed(whole).filter(isId));
  const nameless = listed.items.filter((flow) => !isId(flow?.id));
  const items = itemsOf("flow", "id", [...whole.filter(isOpen), ...nameless], true);
  return mirror(run, people, { ...at, lister, found: true }, items, listed.cursor, tooLarge);
}

/**
 * Asks for some of the workspace's mirrored flows by id, as there is nobody to list them as, or
 * that failed: one that is the company's no longer must not stay readable. New ones and changes
 * have to wait.
 */
async function checkFlows({ ctx, store, client, now }: PassRun, at: At): Promise<At> {
  if (at.denied !== undefined) return nextList(at);
  const all = await store.childrenOf(FLOW, [at.left[0]!]);
  const left = all.filter((id) => id > (at.checked ?? "")).sort();
  if (left.length === 0) return nextList(at);
  const today = Math.floor(now / DAY);
  // Once a day is enough to be told so.
  if ((await store.companyRefusedOn()) === today) return { ...nextList(at), denied: today };
  const some = left.slice(0, CHECKED);
  let answer;
  try {
    answer = await client.flowSteps(some);
  } catch (err) {
    // To Gong's reference, this 403 is about the company and not some user.
    if (!isGongs403(err)) throw err;
    return { ...nextList(at), denied: today };
  }
  await store.companyHasEngage();
  for (const id of answer.tooLarge) warnTooLarge(FLOW, id);
  const open = answer.flows.filter((flow) => flow.visibility === "Company").map((flow) => flow.id);
  const kept = new Set([...open, ...answer.tooLarge]);
  await removeAll(ctx, store, FLOW, some.filter((id) => !kept.has(id)));
  return left.length > CHECKED ? { ...at, checked: some.at(-1) } : nextList(at);
}

/**
 * Whom to list the workspace's flows as: an active user with a profile there, as someone without
 * one may be shown none, and all would look deleted. Those known to have Gong Engage come first,
 * then those never asked. Undefined when there is no one, or too many were asked in this run: those
 * known are asked whatever the others used up.
 */
async function findLister(
  { store, now }: PassRun,
  people: People,
  at: At,
  workspace: string,
): Promise<string | undefined> {
  const { tried = [], known = 0 } = at;
  const spent = at.refused >= LISTERS || tried.length - known >= at.quota;
  const told = new Map((await store.engage()).map((row) => [row.user, row]));
  const reachable = new Set(people.persons.filter((p) => p.email).map((p) => p.id));
  // Of those known, last the ones whose address Gong refused since: else the same few are asked
  // every day, and nobody after them.
  const rank = (user: string): [group: number, at: number] => {
    const { has, at = 0, toldAt } = told.get(user) ?? {};
    if (has) return at === toldAt ? [0, 0] : [1, at];
    return has === undefined ? [2, 0] : [3, at];
  };
  const byRank = (a: string, b: string) => {
    const [[groupA, atA], [groupB, atB]] = [rank(a), rank(b)];
    return groupA - groupB || atA - atB || (a < b ? -1 : 1);
  };
  return new Rules(people)
    .withProfile(workspace)
    .filter((user) => reachable.has(user) && !tried.includes(user))
    .filter((user) => !lacksEngage(told.get(user), now))
    .filter((user) => (told.get(user)?.has ? known < KNOWN : !spent))
    .sort(byRank)[0];
}

/** Gong said so less than a week ago. */
const lacksEngage = (row: Engage | undefined, now: number) =>
  row?.has === false && now < row.at + WEEK;

/** Every list was read or passed over. Those that failed are reported, and read once more. */
async function finish({ ctx, store }: PassRun, at: At, flows: string[]): Promise<Step> {
  // The list of a workspace that is gone is not read, and would keep its flows.
  const strays = await store.strays(FLOW, flows, STRAYS);
  if (strays.length > 0) {
    await removeAll(ctx, store, FLOW, strays);
    return { cursor: at };
  }
  // Said on one day only, or by a Gong that refuses everything, or can't list flows, it may pass.
  // Asked again at each step, as someone's tasks may have been answered meanwhile.
  const isPassing = !at.answered || at.failed.some(({ list }) => !LISTS[list]);
  if (
    at.denied !== undefined && !at.found && !isPassing && (await store.companyRefused(at.denied))
  ) {
    for (const collection of [FLOW, TASK]) {
      const some = await store.strays(collection, [], STRAYS);
      if (some.length === 0) continue;
      await removeAll(ctx, store, collection, some);
      return { cursor: at };
    }
  }
  const next: Next = { after: at.after };
  if (at.failed.length === 0) return { done: true, next };
  const error = at.failed.map((failed) => failed.error).join("; ");
  if (at.again) return { done: true, next, error };
  const left = at.failed.map(({ list }) => list);
  throw new WentOn(error, { ...at, left, failed: [], again: true } satisfies At);
}

/** Where the pass over tasks stands, also from one run to the next. */
interface Round {
  /** The UTC day tasks nobody is to have were last looked for, counted from 1970. */
  tidied?: number;
  /** Which request of three is next: two are for lists that hold tasks, the third for others. */
  turn: number;
  /** How many lists failed one after another. */
  failing: number;
}

/** The same for the first sync, which has one queue. */
type First = Pick<Round, "failing">;

/** The tasks of one linked user in one workspace. A run ends when none is due. */
export async function tasksPass(run: PassRun): Promise<Step> {
  const { store, now } = run;
  const { rules, lists } = await listsOf(run);
  const at = (run.cursor as Round | undefined) ?? { turn: 0, failing: 0 };
  const told = new Map((await store.engage()).map((row) => [row.user, row]));
  const today = Math.floor(now / DAY);
  if (at.tidied !== today) {
    return { cursor: (await tidyTasks(run, lists, told)) ? { ...at, tidied: today } : at };
  }

  const asked = new Map((await store.taskLists()).map((row) => [tasksOf(row), row]));
  const failed = [...asked]
    .filter(([name, { user }]) => lists.has(name) && !lacksEngage(told.get(user), now))
    .flatMap(([, { error }]) => error ?? []);
  const error = failed.length > 0 ? [...new Set(failed)].join("; ") : undefined;
  // The first sync has a pass for those never asked for.
  const mine = (await store.firstSyncOpen())
    ? new Map([...lists].filter(([name]) => asked.has(name)))
    : lists;
  const next = await nextTasks(run, mine, asked, told, at.turn);
  const done = { done: true, next: { ...at, failing: 0 } satisfies Round, error } as const;
  if (!next) return done;
  if (run.left <= 0) return { ...done, noRequestsLeft: true };
  const message = await readList(run, rules, next, asked.get(next[0])?.error);
  return goOn({ ...at, turn: (at.turn + 1) % 3 }, message, failed);
}

/**
 * Every list for the first time, until the first sync is over: a user linked after that waits their
 * turn in tasksPass. Not those of users known to lack Gong Engage, who may be most of them.
 */
export async function firstTasksPass(run: PassRun): Promise<Step> {
  const { store } = run;
  // Its errors are left to tasksPass, as nothing would ever take them back here.
  if (!(await store.firstSyncOpen())) return { done: true };
  const { rules, lists } = await listsOf(run);
  const without = new Set((await store.engage()).filter((r) => r.has === false).map((r) => r.user));
  const asked = new Set((await store.taskLists()).map(tasksOf));
  const [next] = [...lists]
    .filter(([name, { user }]) => !asked.has(name) && !without.has(user))
    .sort(([a], [b]) => (a < b ? -1 : 1));
  if (!next) return { done: true };
  const at = (run.cursor as First | undefined) ?? { failing: 0 };
  return goOn(at, await readList(run, rules, next));
}

/** After a list was read, or failed with this message. The others go on, unless it is not that. */
function goOn(at: Partial<Round> & First, message?: string, failed: string[] = []): Step {
  if (message === undefined) return { cursor: { ...at, failing: 0 } };
  if (at.failing + 1 < FAILING) return { cursor: { ...at, failing: at.failing + 1 } };
  const errors = [...new Set([message, ...failed])].join("; ");
  throw new WentOn(errors, { ...at, failing: 0 });
}

/** The lists of tasks there are to read, by name. */
async function listsOf({ ctx, store }: PassRun) {
  const people = await store.people();
  if (!people) throw new Error("gong connector: users and profiles come before tasks");
  const rules = new Rules(people);
  // Nobody else reads a user's tasks: without a member linked, there is no use for them.
  const linked = Object.keys(await ctx.state.identities()).filter((user) => rules.isActive(user));
  const lists = new Map<string, List>();
  for (const user of linked) {
    for (const workspace of rules.workspacesOf(user)) {
      lists.set(tasksOf({ user, workspace }), { user, workspace });
    }
  }
  return { rules, lists };
}

/**
 * Asks for one list, and keeps when, also when Gong or pear refuses it: asked again at once, it
 * would hold up all those after it. before: how it failed the last time, if it did. Gives how it
 * failed now.
 */
async function readList(
  run: PassRun,
  rules: Rules,
  list: [string, List],
  before?: string | null,
): Promise<string | undefined> {
  const [name, { user, workspace }] = list;
  let error: string | undefined;
  let held = false;
  try {
    held = await placeList(run, rules, list);
  } catch (err) {
    if (!isGongs(err) && !isAboutRecords(err)) throw err;
    if (!isGongs(err) || !isWarnedOf(err, `tasks of ${name}`)) error = err.message;
    // Something may be left that is to go: it must not wait for a whole round. But only once, or
    // as many such lists as a day has requests would keep all others from being read.
    held = isAboutRecords(err) && !before;
  }
  await run.store.askedTasks(user, workspace, { held, error });
  return error;
}

/** Pear refuses what it was sent, and not the group, the connection or so many requests. */
const isAboutRecords = (err: unknown): err is PearError =>
  err instanceof PearError &&
  !isRateLimit(err) && !isRefusal(err) && !(err instanceof SpacesMissing);

/** Mirrors a list of tasks as it is now. True: some are held back. */
async function placeList(
  { ctx, store, client }: PassRun,
  rules: Rules,
  [name, { user, workspace }]: [string, List],
): Promise<boolean> {
  const tasks = await client.tasks(user, workspace);
  await store.setEngage(user, tasks !== undefined);
  // What they had stays for now: it may be a license moved about.
  if (!tasks) return false;

  const whole = tasks.every((task) => isId(task?.id) && isId(task.userId));
  const theirs = tasks.filter((task) => isId(task?.id) && task.userId === user);
  const spec = { kind: "tasks" as const, user };
  const placed = theirs.map((task): Placed => {
    return { collection: TASK, id: task.id, spec, value: task, parent: name };
  });
  if (whole) {
    // First: were one of the others always refused by pear, a task given to someone else would stay.
    const has = new Set(theirs.map((task) => task.id));
    const gone = (await store.childrenOf(TASK, [name])).filter((id) => !has.has(id));
    await removeAll(ctx, store, TASK, gone);
  }
  const { held } = await placeAll(ctx, store, rules, placed);
  if (!whole) throw new BadAnswer("gong /v2/tasks: a task has no id, or no user");
  return held.length > 0;
}

type List = Pick<TaskList, "user" | "workspace">;

/**
 * The list to ask for next, of those due: a day after the last time, or a week if Gong refused the
 * user. Of each queue it is the one whose last answer is the oldest, a refusal being one too: else
 * users without Gong Engage would come before those with tasks, week after week. Those refused who
 * have tasks stay among the lists with tasks: what they have goes only by what Gong says again.
 * When a queue has none due, the other takes its turn.
 */
async function nextTasks(
  { store, now }: PassRun,
  lists: ReadonlyMap<string, List>,
  asked: ReadonlyMap<string, TaskList>,
  told: ReadonlyMap<string, Engage>,
  turn: number,
): Promise<[string, List] | undefined> {
  const holding = new Set(await store.parentsOf(TASK));
  const since = ([name, { user }]: [string, List]) => {
    const { has, at = 0 } = told.get(user) ?? {};
    return Math.max(asked.get(name)?.readAt ?? 0, has === false ? at : 0);
  };
  const due = [...lists]
    .filter(([name, { user }]) => {
      const last = asked.get(name)?.askedAt;
      return (last === undefined || now >= last + DAY) && !lacksEngage(told.get(user), now);
    })
    .sort((a, b) => since(a) - since(b) || (a[0] < b[0] ? -1 : 1));
  return due.find(([name]) => holding.has(name) === turn < 2) ?? due[0];
}

/** The name of a list of tasks, and the parent of those in it. */
const tasksOf = ({ user, workspace }: List) => `${user}:${workspace}`;

/**
 * Takes out the tasks of no list: of users no longer linked, active or in the workspace. The first
 * two read nothing since the users pass, or the unlinking, gave their spaces no readers. Also those
 * of users Gong refused, and refused again 30 days later or more, and nothing else between: once
 * may have been a mistake. False: there may be more.
 */
async function tidyTasks(
  { ctx, store }: PassRun,
  lists: ReadonlyMap<string, List>,
  told: ReadonlyMap<string, Engage>,
): Promise<boolean> {
  // First: a user back again before this is done would wait a round, as if theirs had been read.
  const over = (await store.taskLists()).filter((row) => !lists.has(tasksOf(row)));
  await store.forgetTaskLists(over);
  const current = [...lists].filter(([, { user }]) => {
    const { refusedSince, toldAt } = told.get(user) ?? {};
    // Without another answer since the first refusal, the last that told anything was one too.
    return !refusedSince || !toldAt || toldAt < refusedSince + REFUSED_MS;
  });
  const strays = await store.strays(TASK, current.map(([name]) => name), STRAYS);
  await removeAll(ctx, store, TASK, strays);
  return strays.length < STRAYS;
}
