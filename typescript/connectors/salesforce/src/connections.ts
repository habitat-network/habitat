// The members' connections: which there are, whose Salesforce user each is, and what to do when one
// fails. Under the tick's lease, before anything else in a tick.

import {
  ConnectionUnavailable,
  type Did,
  type IdentityAccessBody,
  type SharedSources,
  type UsableConnection,
} from "@habitat-network/connector-sdk";

import { REFUSED_MS } from "./progress.ts";
import {
  halts,
  isOver,
  orgWaits,
  pauseFor,
  queueApply,
  reasonOf,
  toldToWait,
  type Run,
} from "./run.ts";
import { SALESFORCE_PROVIDER, SalesforceClient, SessionRefused } from "./source.ts";

/** Those that members shared and that work. */
function memberConnections(all: UsableConnection[]): (UsableConnection & { member: Did })[] {
  return all
    .filter(
      (c): c is UsableConnection & { member: Did } =>
        c.provider === SALESFORCE_PROVIDER &&
        !!c.member &&
        (c.actions ?? []).includes("proxy") &&
        (c.status ?? "active") === "active",
    )
    .sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
}

/** Gives pear the readers it may not have, without waiting for the tick's end. */
export async function applyOwed(run: Run): Promise<void> {
  await queueApply(run.ctx, await run.store.toApply(Number.MAX_SAFE_INTEGER));
}

/**
 * What a call that failed as a whole says of its connection. Pear's ConnectionUnavailable ends it at
 * once; a refused session only when it is refused in a later tick too, and until then nothing more
 * is asked through it. Either way its member keeps what they read until it ends, and nothing after.
 * False for any other failure, which says nothing of the connection.
 */
export async function hasEnded(run: Run, slot: number, err: unknown): Promise<boolean> {
  const { store } = run;
  if (!(err instanceof ConnectionUnavailable)) return false;
  if (err instanceof SessionRefused && (await store.refused(slot)) < REFUSED_MS) {
    await store.putAside(slot);
  } else {
    await store.loseConnection(slot);
    await applyOwed(run);
  }
  await store.setError(slot, reasonOf(err));
  return true;
}

/**
 * One call for each of these, at once. What the others answered is kept, whatever one says. One that
 * is told to wait is not for `take`. Throws when nothing more is to be asked through anyone.
 */
export async function askEach<T extends { slot: number }, A>(
  run: Run,
  turns: T[],
  call: (turn: T) => Promise<A>,
  take: (turn: T, got: A | { err: unknown }) => Promise<void>,
): Promise<void> {
  const calls: { turn: T; answer: Promise<A | { err: unknown }> }[] = [];
  for (const [i, turn] of turns.entries()) {
    if (i > 0 && !run.more()) break;
    calls.push({ turn, answer: call(turn).catch((err: unknown) => ({ err })) });
  }
  let halt: { err: unknown } | undefined;
  let wait: unknown;
  for (const { turn, answer } of calls) {
    const got = await answer;
    const err = failureOf(got);
    if (err && (await toldToWait(run, turn.slot, err.err))) wait = err.err;
    else if (err && halts(err.err)) halt ??= err;
    else await take(turn, got);
  }
  await applyOwed(run);
  if (halt) throw halt.err;
  if (wait && (await orgWaits(run))) throw wait;
}

const failureOf = (got: unknown) =>
  typeof got === "object" && got !== null && "err" in got ? (got as { err: unknown }) : undefined;

/**
 * Which connections there are, and the org and user of each that is new, ended, or signed in as
 * someone else since. No calls to Salesforce when nothing changed. Throws, changing nothing, when
 * the group may use no connection.
 */
export async function refreshConnections(run: Run, sources: SharedSources): Promise<void> {
  const { store } = run;
  let all: UsableConnection[];
  try {
    all = await sources.connections();
  } catch (err) {
    // Without them nobody is listed, and that is no fault of any connection.
    await pauseFor(run, err);
    if (!(await store.paused()).includes("notAuthorized")) await store.pause("pear");
    throw err;
  }
  await store.resume("notAuthorized");
  await store.resume("pear");
  try {
    const live = memberConnections(all);
    const links = live.map(({ id, member, account }) => ({ id, member, account }));
    const due = await store.syncLinks(links);
    await applyOwed(run);
    const client = (id: string) => new SalesforceClient(sources.fetch(id));
    const tried = new Set<string>();
    for (const { slot, id } of due) {
      if (!run.more() || isOver(run)) break;
      try {
        const about = await client(id).me();
        await store.learned(slot, about);
        if (!run.more()) break;
        tried.add(about.org);
        // Its slot can be another now.
        const now = (await store.connections()).find((c) => c.id === id)!.slot;
        await nameOrg(run, now, client(id), about.org);
      } catch (err) {
        if (await toldToWait(run, slot, err)) continue;
        if (halts(err)) throw err;
        if (await hasEnded(run, slot, err)) continue;
        // Asked again as one that ended is: later and later.
        await store.loseConnection(slot);
        await store.setError(slot, reasonOf(err));
      }
    }
    // One of the org's connections is enough to learn a name that could not be read before.
    const named = new Set((await store.orgNames()).map((o) => o.id));
    const aside = await store.aside();
    for (const { slot, id, org } of await store.connections()) {
      if (org === undefined || named.has(org) || tried.has(org) || aside.includes(slot)) continue;
      if (!run.more() || isOver(run)) break;
      tried.add(org);
      await nameOrg(run, slot, client(id), org);
    }
  } catch (err) {
    await pauseFor(run, err);
    throw err;
  }
  await applyOwed(run);
  await linkMembers(run);
}

/** Only the page shows it, so that it cannot be read holds nothing up. */
async function nameOrg(
  run: Run,
  slot: number,
  client: SalesforceClient,
  org: string,
): Promise<void> {
  try {
    await run.store.setOrgName(org, await client.orgName());
    await run.store.unlimited(slot);
  } catch (err) {
    if (await toldToWait(run, slot, err)) return;
    if (halts(err)) throw err;
    console.warn("salesforce connector: could not read the org's name", { code: reasonOf(err) });
  }
}

/**
 * Links the Salesforce user of each connection to its member, unless that user is linked already: an
 * admin's link stays. identities.match publishes it, and links others by their email.
 */
async function linkMembers({ ctx, store }: Run): Promise<void> {
  const org = await store.org();
  const own = (await store.connections()).filter((c) => org !== undefined && c.org === org);
  if (own.length === 0) return;
  const known = await ctx.state.identities();
  const links: Record<string, Did> = {};
  for (const { user, member } of own) if (user && !(user in known)) links[user] ??= member;
  if (Object.keys(links).length > 0) await ctx.state.addIdentities(links);
  // Also those of a tick that died right after storing them.
  if ((await ctx.state.owedRestage()).ids.length > 0) await matchUsers(ctx);
}

export async function matchUsers(ctx: Run["ctx"]): Promise<void> {
  await ctx.enqueue("access", { t: "identities.match" } satisfies IdentityAccessBody);
}
