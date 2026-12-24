// Helpers every connector copied: where a group's spaces live, how a source
// object becomes a record, and who a member is. Moved here unchanged.

import type { GroupContext } from "./context.ts";
import { PearError } from "./pear.ts";
import type { Did, SpaceUri } from "./pear.ts";

/** The space of a group's members, and the collection their membership records live in. */
export const MEMBERS_SPACE_TYPE = "org.atgrp.members";
export const MEMBERSHIP_COLLECTION = "org.atgrp.membership";

/** The space of metadata pear keeps about a group's members, and their verified emails in it. */
export const METADATA_SPACE_TYPE = "network.habitat.metadata";
export const MEMBER_EMAIL_COLLECTION = "network.habitat.member.email";

/** The URI of a space; for writing to or reading one without creating it. */
export function spaceUri(group: Did, type: string, skey: string): SpaceUri {
  return `at:space/${group}/${type}/${skey}`;
}

export const membersSpace = (group: Did) => spaceUri(group, MEMBERS_SPACE_TYPE, "self");
export const metadataSpace = (group: Did) => spaceUri(group, METADATA_SPACE_TYPE, "self");

/** Whether pear has no such space (yet, or any more). */
export const isSpaceNotFound = (err: unknown) =>
  err instanceof PearError && err.error === "SpaceNotFound";

const withoutNul = (s: string) => s.replaceAll("\u0000", "");

/**
 * A value pear accepts: the atproto data model has no floats, so a number
 * that is not an integer is kept as its decimal string. NUL characters go:
 * pear stores records as Postgres JSONB, which refuses them, so the same
 * write would fail each time it is tried.
 */
export function toRecordValue(v: unknown): unknown {
  if (typeof v === "number") return Number.isSafeInteger(v) ? v : String(v);
  if (typeof v === "string") return withoutNul(v);
  if (Array.isArray(v)) return v.map(toRecordValue);
  if (v && typeof v === "object") {
    const out: Record<string, unknown> = {};
    for (const [k, x] of Object.entries(v)) {
      if (x !== undefined) out[withoutNul(k)] = toRecordValue(x);
    }
    return out;
  }
  return v;
}

/** A value without its null members: the lexicons leave an empty field out. Nulls in arrays go too. */
export function withoutNulls(v: unknown): unknown {
  if (Array.isArray(v)) return v.filter((x) => x !== null).map(withoutNulls);
  if (v && typeof v === "object") {
    const out: Record<string, unknown> = {};
    for (const [k, x] of Object.entries(v)) if (x !== null) out[k] = withoutNulls(x);
    return out;
  }
  return v;
}

/**
 * The record key of a source object's identity record. A source ID that is
 * not a valid record key (an email, say) cannot hold characters such as "@",
 * so each character outside the record key alphabet, and "~" itself, becomes
 * "~" and its hex code. An ID already in the alphabet is unchanged.
 */
export function recordKey(sourceId: string): string {
  return sourceId.replace(/[^A-Za-z0-9._:-]/g, (c) => `~${c.codePointAt(0)!.toString(16)}~`);
}

/** A member email record's email, if it has one. */
function emailOf(value: unknown): string | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const email = (value as { email?: unknown }).email;
  return typeof email === "string" ? email : undefined;
}

/** Members' verified emails; none while pear has not made the metadata space. */
export async function memberEmails(ctx: GroupContext): Promise<{ did: Did; email?: string }[]> {
  try {
    const records = await ctx.pear.listRecords(metadataSpace(ctx.group), MEMBER_EMAIL_COLLECTION);
    return records.map((r) => ({ did: r.rkey as Did, email: emailOf(r.value) }));
  } catch (err) {
    if (isSpaceNotFound(err)) return [];
    throw err;
  }
}
