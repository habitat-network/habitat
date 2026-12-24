// The pass over users and permission profiles. It reads everything before it stores anything, so a
// pass that fails keeps the last readers, and then works out again who should read each space.

import type { GroupContext, IdentityAccessBody } from "@habitat-network/connector-sdk";

import { Rules, type Access, type People, type Person, type Profile } from "./access.ts";
import { isUnauthorized, type GongClient, type GongProfile, type GongUser } from "./source.ts";
import {
  batches,
  coverageOf,
  desiredReaders,
  IS_MEMBERSPACE,
  type Spec,
} from "./spaces.ts";
import type { AsyncGongStore, ReadersRow } from "./store.ts";

export interface PassRun {
  ctx: GroupContext<"content">;
  store: AsyncGongStore;
  client: GongClient;
  now: number;
  /** Throws if another tick took over. For long work that asks neither Gong nor pear anything. */
  hold(): Promise<void>;
  /** Where the pass's last step stopped; none for its first. */
  cursor?: unknown;
  /** The requests it has left today, less what others of its pool are still to make. */
  left: number;
}
/**
 * next: the cursor the next run begins with. error: what the run could not read, though it is over;
 * it is reported until a run ends without one. noRequestsLeft: it stopped by itself, though there
 * is more to read, as it has too few requests left today.
 */
export type Step =
  | { done: true; next?: unknown; error?: string; noRequestsLeft?: true }
  | { cursor: unknown };

/** Part of a pass failed and was passed over. It is reported, and the pass goes on from `cursor`. */
export class WentOn extends Error {
  readonly cursor: unknown;
  constructor(message: string, cursor: unknown) {
    super(message);
    this.name = "WentOn";
    this.cursor = cursor;
  }
}

/** The id of the profile, not one of Gong's, of users a pass missed. */
const MISSED = "missed";
/** Spaces read from the store at once. */
const SPACES_PAGE = 500;

/** Reads the users and profiles, and sets every space's readers by them, all in one step. */
export async function peoplePass({ ctx, store, client, hold }: PassRun): Promise<Step> {
  const read = await readPeople(client);
  const missed = missedProfiles((await store.people())?.profiles ?? [], read.profiles);
  await store.setPeople({ ...read, profiles: [...read.profiles, ...missed] });
  await recompute(store, hold);
  await ctx.enqueue("access", { t: "identities.match" } satisfies IdentityAccessBody);
  return { done: true };
}

async function readPeople(client: GongClient): Promise<People> {
  const persons: Person[] = [];
  let cursor: string | undefined;
  do {
    const page = await client.users(cursor);
    persons.push(...page.items.map(personOf));
    cursor = page.cursor;
  } while (cursor);

  const workspaces = (await client.workspaces()).map((w) => w.id);
  const profiles: Profile[] = [];
  let again = true;
  for (const workspace of workspaces) {
    try {
      profiles.push(...(await readProfiles(client, workspace)));
    } catch (err) {
      // Gong's answer for a profile deleted since it was listed, but also for a broken connection:
      // so the workspace is read again, and once a pass only.
      if (!again || !isUnauthorized(err)) throw err;
      again = false;
      profiles.push(...(await readProfiles(client, workspace)));
    }
  }
  return { persons, profiles, workspaces };
}

async function readProfiles(client: GongClient, workspace: string): Promise<Profile[]> {
  const out: Profile[] = [];
  for (const profile of await client.profiles(workspace)) {
    out.push(profileOf(profile, await client.profileUsers(profile.id)));
  }
  return out;
}

function personOf(user: GongUser): Person {
  const { id, emailAddress, firstName, lastName, active, managerId } = user;
  const name = [firstName, lastName].map((part) => part?.trim()).filter(Boolean).join(" ");
  return {
    id,
    active: active === true,
    ...(emailAddress && { email: emailAddress }),
    ...(name && { name }),
    ...(managerId && { managerId }),
  };
}

const noAccess = (): Access => ({ level: "none", teamLeadIds: [] });

/**
 * Access counts only if the profile opens the page that shows it in Gong. Statistics are on two
 * pages, but share a space here, so both must be open. callsAndSearch closes nothing: a call still
 * opens by its link.
 */
function profileOf(profile: GongProfile, userIds: string[]): Profile {
  const { id, workspace, access, coaching, teamStats, activity } = profile;
  return {
    id,
    workspace,
    userIds,
    access: {
      calls: access.calls,
      coaching: coaching === true ? access.coaching : noAccess(),
      insights: teamStats === true && activity === true ? access.insights : noAccess(),
    },
  };
}

/**
 * Profiles without access for the users who had one in a workspace last time and have none now.
 * They may have been moved while profiles were read. Without one, the workspace would no longer
 * count for their statistics, and whoever covers them only elsewhere would read those. For one
 * pass: a user missed twice has left the workspace.
 */
function missedProfiles(last: Profile[], now: Profile[]): Profile[] {
  const nameOf = (workspace: string, user: string) => JSON.stringify([workspace, user]);
  const found = new Set(now.flatMap((p) => p.userIds.map((user) => nameOf(p.workspace, user))));
  const missed = new Map<string, Set<string>>();
  for (const { id, workspace, userIds } of last) {
    if (id === MISSED) continue;
    for (const user of userIds) {
      if (found.has(nameOf(workspace, user))) continue;
      missed.set(workspace, (missed.get(workspace) ?? new Set()).add(user));
    }
  }
  return [...missed].map(([workspace, users]) => ({
    id: MISSED,
    workspace,
    userIds: [...users].sort(),
    access: { calls: noAccess(), coaching: noAccess(), insights: noAccess() },
  }));
}

/** Sets who should read each space by the stored people. Done again from the start if cut off. */
export async function recompute(
  store: AsyncGongStore,
  hold: PassRun["hold"],
): Promise<void> {
  const people = await store.people();
  if (!people) return;
  const rules = new Rules(people);
  for (const kind of Object.keys(IS_MEMBERSPACE) as Spec["kind"][]) {
    let after: string | undefined = "";
    while (after !== undefined) {
      await hold();
      const page = await store.spaces(kind, after, SPACES_PAGE);
      const rows: ReadersRow[] = [];
      for (const { key, spec } of page) {
        // Read only through coverage spaces: who reads those changes, not which they are.
        if (coverageOf(spec).length > 0) continue;
        rows.push({ key, ...(await desiredReaders(rules, spec)) });
      }
      for (const part of batches(rows)) await store.setReaders(part);
      after = page.length < SPACES_PAGE ? undefined : page.at(-1)!.key;
    }
  }
  await store.recomputed();
}
