// The passes over the catalog and over tasks.
//
// The catalog is a run of lists, once a day: workspaces, their settings, users, call outcomes and
// flows. Each is placed as it is read, and only once all of it was read are the records taken out
// that it no longer has. A list that can't be read leaves what is there, and holds up no other.
//
// Gong lists flows only as some user with Gong Engage sees them, and does not say who has it: they
// are asked one after another, few a day, and what Gong answers is kept.
//
// Tasks take a request for each linked user and workspace, more than a large company has in a day.
// So the pass goes round: whoever waited longest is next, on whatever day.

import { Rules, type People } from "./access.ts";
import { isBadRequest, mayRestart } from "./calls.ts";
import { WentOn, type PassRun, type Step } from "./people.ts";
import type { PassName } from "./schedule.ts";
import {
  BadAnswer,
  CursorExpired,
  GongError,
  GongRefused,
  TooLarge,
  type Flow,
  type Task,
} from "./source.ts";
import { NS, placeAll, removeAll, type Placed } from "./spaces.ts";
import { warnTooLarge } from "./stats.ts";
import type { TaskList } from "./store.ts";

const DAY = 24 * 3_600_000;
const WEEK = 7 * DAY;

/** Users without Gong Engage asked for flows in one run, at most. */
const LISTERS = 10;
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
  /** Users this run asked for flows who may not be. */
  refused: number;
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
  const at = (run.cursor as At | undefined) ?? {
    left: [...Object.keys(LISTS), ...flows],
    refused: 0,
    failed: [],
  };
  const [list] = at.left;
  if (list === undefined) return finish(run, at, flows);
  try {
    if (LISTS[list]) {
      const { items, cursor } = await LISTS[list].read(run.client, at.page);
      return { cursor: await mirror(run, people, at, items, cursor) };
    }
    return { cursor: await listFlows(run, people, at, list.slice(flowsOf("").length)) };
  } catch (err) {
    if (!isGongs(err)) throw err;
    if (at.page && isBadRequest(err) && (await mayRestart(store, nameOf(list), at.pages ?? 0))) {
      return { cursor: startAgain(at) };
    }
    return { cursor: passOver(at, list, err) };
  }
}

/** What the list's restarts are counted under. */
const nameOf = (list: string) => `${"catalog" satisfies PassName} ${list}`;

const startAgain = ({ left, refused, failed, again }: At): At => ({ left, refused, failed, again });
const nextList = (at: At): At => ({ ...startAgain(at), left: at.left.slice(1) });

/**
 * What failed is what Gong answered to this request. Anything else, such as a limit on requests or
 * what pear says, is about the whole run.
 */
const isGongs = (err: unknown): err is Error =>
  [GongError, TooLarge, CursorExpired, BadAnswer].some((kind) => err instanceof kind);

/**
 * Whether a failure is only warned about, as asking again would not help: an answer too large, or
 * one of the ways Gong says that the company has no such thing.
 */
function isWarnedOf(err: Error, what: string): boolean {
  if (err instanceof TooLarge) warnTooLarge(what, err.message);
  else if (err instanceof GongError && [400, 403, 404].includes(err.status)) {
    console.warn("gong connector: not listed", { what, error: err.message });
  } else return false;
  return true;
}

/** The list can't be read. What is there of it stays. */
function passOver(at: At, list: string, err: Error): At {
  const next = nextList(at);
  if (isWarnedOf(err, list)) return next;
  return { ...next, failed: [...at.failed, { list, error: err.message }] };
}

/**
 * Places a page of the list. After the last, takes out what the list no longer has: not if some
 * item has no id, as it may be any of those.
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
  // One held back is written the next day: nothing says it was.
  await placeAll(ctx, store, new Rules(people), placed);
  if (nameless) throw new BadAnswer(`gong connector: ${list}: an item has no id`);
  if (cursor) return { ...at, page: cursor, pages: (at.pages ?? 0) + 1, given };

  await store.clearRestarts(nameOf(list));
  const has = new Set(given);
  const collections = LISTS[list]?.kinds.map((kind) => `${NS}.${kind}`) ?? [FLOW];
  for (const collection of collections) {
    const gone = (await store.childrenOf(collection, [list])).filter((id) => !has.has(id));
    await removeAll(ctx, store, collection, gone);
  }
  return nextList(at);
}

const isId = (id: unknown): id is string => typeof id === "string" && id !== "";

/**
 * A page of a workspace's flows. The listing has those of the user it is asked for as well: only
 * the company's are mirrored, and only while Gong says that they are.
 */
async function listFlows(run: PassRun, people: People, at: At, workspace: string): Promise<At> {
  const { ctx, store, client } = run;
  const lister = at.lister ?? (await findLister(run, people, at, workspace));
  const email = people.persons.find((person) => person.id === lister)?.email;
  if (!lister || !email) return at.page ? startAgain(at) : nextList(at);
  let listed;
  try {
    listed = await client.flows(email, workspace, at.page);
  } catch (err) {
    const without = err instanceof GongRefused && err.status === 403;
    // Or it may be Gong refusing the address, or the workspace. On a later page, the cursor.
    if (!without && (at.page || !isBadRequest(err))) throw err;
    await store.setEngage(lister, without ? false : null);
    return { ...startAgain(at), refused: at.refused + 1 };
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
  return mirror(run, people, { ...at, lister }, items, listed.cursor, tooLarge);
}

/**
 * Whom to list the workspace's flows as: an active user with a profile there, as someone without
 * one may be shown none, and all would look deleted. Those known to have Gong Engage come first,
 * then those never asked. Undefined when there is no one, or too many were asked in this run.
 */
async function findLister(
  { store, now }: PassRun,
  people: People,
  at: At,
  workspace: string,
): Promise<string | undefined> {
  if (at.refused >= LISTERS) return undefined;
  const told = new Map((await store.engage()).map((row) => [row.user, row]));
  const reachable = new Set(people.persons.filter((p) => p.email).map((p) => p.id));
  const rank = (user: string) => {
    const row = told.get(user);
    return row?.has ? -2 : row ? row.at : -1;
  };
  return new Rules(people)
    .withProfile(workspace)
    .filter((user) => reachable.has(user) && !lacksEngage(told.get(user), now))
    .sort((a, b) => rank(a) - rank(b) || (a < b ? -1 : 1))[0];
}

/** Gong said so less than a week ago. */
const lacksEngage = (row: { has: boolean | null; at: number } | undefined, now: number) =>
  row?.has === false && now < row.at + WEEK;

/** Every list was read or passed over. Those that failed are reported, and read once more. */
async function finish({ ctx, store }: PassRun, at: At, flows: string[]): Promise<Step> {
  // The list of a workspace that is gone is not read, and would keep its flows.
  const strays = await store.strays(FLOW, flows, STRAYS);
  if (strays.length > 0) {
    await removeAll(ctx, store, FLOW, strays);
    return { cursor: at };
  }
  if (at.failed.length === 0) return { done: true };
  const left = at.again ? [] : at.failed.map(({ list }) => list);
  const errors = at.failed.map(({ error }) => error).join("; ");
  throw new WentOn(errors, { ...at, left, failed: [], again: true } satisfies At);
}

/** Where the pass over tasks stands. */
interface Round {
  /** When it began, in ms: a list read since is not read again in it. */
  began: number;
  /** The UTC day tasks nobody is to have were last looked for, counted from 1970. */
  tidied?: number;
  /** Lists asked for in vain, by name. Not marked as read, they are the next round's first. */
  skipped: string[];
}

/** The tasks of one linked user in one workspace. A run is a round of all of them. */
export async function tasksPass(run: PassRun): Promise<Step> {
  const { ctx, store, client, now } = run;
  const people = await store.people();
  if (!people) throw new Error("gong connector: users and profiles come before tasks");
  const rules = new Rules(people);
  const at = (run.cursor as Round | undefined) ?? { began: now, skipped: [] };

  // Nobody else reads a user's tasks: without a member linked, there is no use for them.
  const linked = Object.keys(await ctx.state.identities()).filter((user) => rules.isActive(user));
  const lists = new Map<string, Omit<TaskList, "readAt">>();
  for (const user of linked) {
    for (const workspace of rules.workspacesOf(user)) {
      lists.set(tasksOf({ user, workspace }), { user, workspace });
    }
  }
  const today = Math.floor(now / DAY);
  if (at.tidied !== today) {
    return { cursor: (await tidyTasks(run, lists)) ? { ...at, tidied: today } : at };
  }

  const readAt = new Map((await store.taskLists()).map((row) => [tasksOf(row), row.readAt]));
  const told = new Map((await store.engage()).map((row) => [row.user, row]));
  const since = (name: string) => readAt.get(name) ?? -1;
  const [next] = [...lists]
    .filter(([name, { user }]) => since(name) < at.began && !lacksEngage(told.get(user), now))
    .filter(([name]) => !at.skipped.includes(name))
    .sort(([a], [b]) => since(a) - since(b) || (a < b ? -1 : 1));
  if (!next) return { done: true };
  const [name, { user, workspace }] = next;
  const skip = { ...at, skipped: [...at.skipped, name] } satisfies Round;

  let tasks: Task[] | undefined;
  try {
    tasks = await client.tasks(user, workspace);
  } catch (err) {
    if (!isGongs(err)) throw err;
    if (!isWarnedOf(err, `tasks of ${name}`)) throw new WentOn(err.message, skip);
    await store.readTasks(user, workspace);
    return { cursor: at };
  }
  await store.setEngage(user, tasks !== undefined);
  // Without Gong Engage, they lost the product, and not the right to what they had: it stays.
  if (!tasks) return { cursor: at };

  const whole = tasks.every((task) => isId(task?.id) && isId(task.userId));
  const theirs = tasks.filter((task) => isId(task?.id) && task.userId === user);
  const spec = { kind: "tasks" as const, user };
  const placed = theirs.map((task): Placed => {
    return { collection: TASK, id: task.id, spec, value: task, parent: name };
  });
  const { held } = await placeAll(ctx, store, rules, placed);
  if (!whole) throw new WentOn("gong /v2/tasks: a task has no id, or no user", skip);
  const has = new Set(theirs.map((task) => task.id));
  const gone = (await store.childrenOf(TASK, [name])).filter((id) => !has.has(id));
  await removeAll(ctx, store, TASK, gone);
  if (held.length > 0) return { cursor: skip };
  await store.readTasks(user, workspace);
  return { cursor: at };
}

/** The name of a list of tasks, and the parent of those in it. */
const tasksOf = ({ user, workspace }: Omit<TaskList, "readAt">) => `${user}:${workspace}`;

/**
 * Takes out the tasks of no list: of users no longer linked, active or in the workspace. The first
 * two read nothing since the users pass, or the unlinking, gave their spaces no readers. False:
 * there may be more.
 */
async function tidyTasks(
  { ctx, store }: PassRun,
  lists: ReadonlyMap<string, unknown>,
): Promise<boolean> {
  // First: a user back again before this is done would wait a round, as if theirs had been read.
  const over = (await store.taskLists()).filter((row) => !lists.has(tasksOf(row)));
  await store.forgetTaskLists(over);
  const strays = await store.strays(TASK, [...lists.keys()], STRAYS);
  await removeAll(ctx, store, TASK, strays);
  return strays.length < STRAYS;
}
