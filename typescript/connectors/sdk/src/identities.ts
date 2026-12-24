// A connector's identities: the mapping of source users to member DIDs,
// published as records in an identity space every member reads, and kept up
// by linking source users to members by email. Every connector with staged
// readers had a copy of this; it is the same for each of them but for the
// spaces it names and how a changed mapping reaches the staged spaces.
//
// The bodies' `t` values are what queued messages already carry: keep them.

import type { GroupContext } from "./context.ts";
import type { Did, RecordPut, SpaceUri } from "./pear.ts";
import {
  MEMBERSHIP_COLLECTION,
  isSpaceNotFound,
  memberEmails,
  membersSpace,
  recordKey,
  spaceUri,
} from "./records.ts";
import type { OwedRestage } from "./state.ts";

export type IdentityContentBody = { t: "identities.publish" };
export type IdentityAccessBody =
  /** `at` is when the map was made (ms); messages queued before it was added have none. */
  | { t: "identities.set"; map: Record<string, Did>; at?: number }
  | { t: "identities.access" }
  | { t: "identities.match" };

/** The identity space's key: one per group. */
export const IDENTITIES_SKEY = "self";
/** The guard key of the identity space's readers. */
export const IDENTITIES_ACCESS_KEY = "identities";

/** A source user who may be linked to a member, and the email the source gives them. */
export interface SourceUser {
  id: string;
  email?: string;
}

const normalEmail = (email: string | undefined) => email?.trim().toLowerCase() || undefined;

/**
 * Links each source user whose email matches exactly one member's email
 * (trimmed, case-insensitive) to that member. An email two members share
 * maps nobody, and an email two source users share maps neither.
 */
export function matchByEmail(
  users: SourceUser[],
  members: { did: Did; email?: string }[],
): Record<string, Did> {
  const byEmail = new Map<string, Did | null>();
  for (const m of members) {
    const email = normalEmail(m.email);
    if (!email) continue;
    byEmail.set(email, byEmail.has(email) && byEmail.get(email) !== m.did ? null : m.did);
  }
  const claims = new Map<string, string[]>();
  for (const u of users) {
    const email = normalEmail(u.email);
    if (!email || !byEmail.get(email)) continue;
    claims.set(email, [...(claims.get(email) ?? []), u.id]);
  }
  const out: Record<string, Did> = {};
  for (const [email, ids] of claims) {
    if (ids.length === 1) out[ids[0]!] = byEmail.get(email)!;
  }
  return out;
}

export interface IdentitiesSpec {
  /** The identity space's type, e.g. network.habitat.connector.slack.identities. */
  spaceType: string;
  /** Its records' collection, e.g. network.habitat.connector.slack.identity. */
  collection: string;
  /** The source's users eligible to be linked. Omit for no email matching. */
  users?(ctx: GroupContext<"access">): Promise<SourceUser[]>;
  /**
   * Re-applies readers of the spaces staged for the changed source IDs. Use
   * enqueueAll: one person may be staged in thousands. Runs again for the
   * same IDs when it, or the step after it, was interrupted.
   */
  restage(ctx: GroupContext<"access">, changed: string[]): Promise<void>;
}

export interface Identities {
  /** The group's identity space. */
  space(group: Did): SpaceUri;
  /** Handles an identities content body; false for any other body. */
  handleContent(ctx: GroupContext<"content">, body: { t: string }): Promise<boolean>;
  /** Handles an identities access body; false for any other body. */
  handleAccess(ctx: GroupContext<"access">, body: { t: string }): Promise<boolean>;
}

export function createIdentities(spec: IdentitiesSpec): Identities {
  const space = (group: Did) => spaceUri(group, spec.spaceType, IDENTITIES_SKEY);

  const identityRecord = (sourceId: string, did: Did): RecordPut => ({
    collection: spec.collection,
    rkey: recordKey(sourceId),
    value: { $type: spec.collection, sourceId, did },
  });

  /** Writes the mapping as records, one per mapped source user, and drops the rest. */
  async function publish(ctx: GroupContext<"content">): Promise<void> {
    const mapping = await ctx.state.identities();
    const uri = await ctx.pear.createClosedSpace(spec.spaceType, IDENTITIES_SKEY);
    const existing = await ctx.pear.listRecords(uri, spec.collection);
    const puts = Object.entries(mapping).map(([sourceId, did]) => identityRecord(sourceId, did));
    if (puts.length) await ctx.pear.putRecords(uri, puts);
    const keep = new Set(puts.map((r) => r.rkey));
    const stale = existing.filter((r) => !keep.has(r.rkey));
    if (stale.length) {
      await ctx.pear.deleteRecords(
        uri,
        stale.map((r) => ({ collection: spec.collection, rkey: r.rkey })),
      );
    }
    // Readers wait for the space to exist, as every staged space's do.
    await ctx.enqueue("access", { t: "identities.access" });
  }

  /** Replaces the mapping; spaces staged for a changed source ID get their readers again. */
  async function set(
    ctx: GroupContext<"access">,
    map: Record<string, Did>,
    at?: number,
  ): Promise<void> {
    await apply(ctx, await ctx.state.setIdentities(map, at));
  }

  /** Brings a stored mapping to the staged spaces and the identity space. */
  async function apply(ctx: GroupContext<"access">, owed: OwedRestage): Promise<void> {
    await spec.restage(ctx, owed.ids);
    await ctx.enqueue("content", { t: "identities.publish" });
    // Last: until both are done, a retry or the next match must do them again.
    if (owed.ids.length) await ctx.state.clearRestage(owed);
  }

  /**
   * Links source users to members by email. A link already made is never
   * replaced. Nothing records that a link was removed on purpose: a source
   * user an admin unlinked is linked again if their email matches a member.
   *
   * New links go before the restage an interrupted run still owes, so one
   * that keeps failing holds up nobody else's. It is tried even when the
   * match fails: a removed link still lets its member read until then.
   */
  async function match(
    ctx: GroupContext<"access">,
    users: (ctx: GroupContext<"access">) => Promise<SourceUser[]>,
  ): Promise<void> {
    try {
      await linkByEmail(ctx, users);
    } finally {
      const owed = await ctx.state.owedRestage();
      if (owed.ids.length) await apply(ctx, owed);
    }
  }

  /** Stores the links match suggests, and restages those alone. */
  async function linkByEmail(
    ctx: GroupContext<"access">,
    users: (ctx: GroupContext<"access">) => Promise<SourceUser[]>,
  ): Promise<void> {
    const members = (await memberEmails(ctx)).filter((m) => normalEmail(m.email));
    if (!members.length) return;
    const suggested = matchByEmail(await users(ctx), members);
    const before = new Set((await ctx.state.owedRestage()).ids);
    const { ids, seq } = await ctx.state.addIdentities(suggested);
    const added = ids.filter((id) => !before.has(id));
    if (added.length) await apply(ctx, { ids: added, seq });
  }

  /** Every member of the group reads the identity space. */
  async function access(ctx: GroupContext<"access">): Promise<void> {
    const gen = await ctx.state.nextGeneration(IDENTITIES_ACCESS_KEY);
    const memberships = await ctx.pear.listRecords(membersSpace(ctx.group), MEMBERSHIP_COLLECTION);
    const readers = memberships.map((r) => r.rkey as Did).sort();
    try {
      await ctx.pear.setMembers(space(ctx.group), readers, { key: IDENTITIES_ACCESS_KEY, gen });
    } catch (err) {
      // Not made yet: the content work that makes it enqueues this again.
      if (!isSpaceNotFound(err)) throw err;
    }
  }

  return {
    space,
    async handleContent(ctx, body) {
      if (body.t !== "identities.publish") return false;
      await publish(ctx);
      return true;
    },
    async handleAccess(ctx, body) {
      const b = body as IdentityAccessBody;
      switch (b.t) {
        case "identities.set":
          await set(ctx, b.map, b.at);
          return true;
        case "identities.access":
          await access(ctx);
          return true;
        case "identities.match":
          if (!spec.users) return false;
          await match(ctx, spec.users.bind(spec));
          return true;
        default:
          return false;
      }
    },
  };
}
