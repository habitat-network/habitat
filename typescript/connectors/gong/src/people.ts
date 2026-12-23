// The pass over users and permission profiles. It reads everything before it stores anything, so a
// pass that fails keeps the last readers, and then works out again who should read each space.

import type { GroupContext, IdentityAccessBody } from "@habitat-network/connector-sdk";

import { Rules, type Access, type People, type Person, type Profile } from "./access.ts";
import { GongRefused, type GongClient, type GongProfile, type GongUser } from "./source.ts";
import {
  batches,
  coverageOf,
  createMissing,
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
  /** Where the pass's last step stopped; none for its first. */
  cursor?: unknown;
}
export type Step = { done: true } | { cursor: unknown };

/** The id of the profile, not one of Gong's, of users a pass missed. */
const MISSED = "missed";
/** Spaces read from the store at once. */
const SPACES_PAGE = 500;

/** Reads the users and profiles, and sets every space's readers by them, all in one step. */
export async function peoplePass({ ctx, store, client }: PassRun): Promise<Step> {
  // Left by a crash. First, as reading Gong may fail, and these readers are due already.
  if (await store.recomputeOwed()) await recompute(ctx, store);
  const read = await readPeople(client);
  const missed = missedProfiles((await store.people())?.profiles ?? [], read.profiles);
  await store.setPeople({ ...read, profiles: [...read.profiles, ...missed] });
  await recompute(ctx, store);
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
      if (!again || !(err instanceof GongRefused) || err.status !== 401) throw err;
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

function personOf({ id, emailAddress, active, managerId }: GongUser): Person {
  return {
    id,
    active: active === true,
    ...(emailAddress && { email: emailAddress }),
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
async function recompute(ctx: GroupContext<"content">, store: AsyncGongStore): Promise<void> {
  const people = await store.people();
  if (!people) return;
  const rules = new Rules(people);
  for (const kind of Object.keys(IS_MEMBERSPACE) as Spec["kind"][]) {
    let after: string | undefined = "";
    while (after !== undefined) {
      const page = await store.spaces(kind, after, SPACES_PAGE);
      const rows: ReadersRow[] = [];
      const through: Spec[] = [];
      for (const { key, spec } of page) {
        // Read only through coverage spaces: who reads those changes, not which they are.
        const coverage = coverageOf(spec);
        if (coverage.length > 0) through.push(...coverage);
        else rows.push({ key, ...(await desiredReaders(rules, spec)) });
      }
      for (const part of batches(rows)) await store.setReaders(part);
      // One that pear lost comes back here, as its calls may not be placed again.
      await createMissing(ctx, store, rules, through);
      after = page.length < SPACES_PAGE ? undefined : page.at(-1)!.key;
    }
  }
  await store.recomputed();
}
