// The connector's spaces: what each is for (Spec), its key, who should read it, and putting records
// in them. A record is in one space at a time: it leaves the old one before it enters the new, and
// the store names every space it may be in before pear is asked, so a copy a crash leaves behind is
// found and cleared the next time the record is placed or removed. A space is recorded only once
// pear has made it: a crash in between can leave an empty one, with no readers, that the store does
// not know of until something is placed there.

import {
  ConnectionUnavailable,
  isSpaceNotFound,
  PearError,
  PUT_BATCH,
  recordKey,
  RetryAfter,
  spaceUri,
  toRecordValue,
  withoutNulls,
  type Did,
  type GroupContext,
  type RecordPut,
  type SpaceUri,
} from "@habitat-network/connector-sdk";

import type { Rules } from "./access.ts";
import type { AsyncGongStore, Copy, Location } from "./store.ts";

export type Spec =
  /** user null: nobody in particular. */
  | { kind: "coverage"; workspace: string; user: string | null }
  /** people: the owner and the company's attendees, sorted. */
  | { kind: "calls"; workspace: string; private: boolean; people: string[] }
  /** user: whom `readers` names; without one, only "call" has readers. */
  | {
      kind: "scorecards";
      call: CallsSpec;
      readers: "call" | "managers" | "managersAndUser" | "user";
      user?: string;
    }
  | { kind: "stats"; user: string }
  /** people: the manager and everyone in the record, sorted. */
  | { kind: "coachings"; workspace: string; people: string[] }
  | { kind: "tasks"; user: string }
  /** workspace null: the company's. */
  | { kind: "catalog"; workspace: string | null };
export type CallsSpec = Extract<Spec, { kind: "calls" }>;

/** Whether a kind's readers are members set directly; the others' are read relations. */
export const IS_MEMBERSPACE: Record<Spec["kind"], boolean> = {
  coverage: true,
  stats: true,
  tasks: true,
  catalog: true,
  calls: false,
  scorecards: false,
  coachings: false,
};

export const NS = "network.habitat.connector.gong";
export const spaceType = (kind: Spec["kind"]) => `${NS}.${kind}`;

/** The space of a key spaceKey gave. */
export function spaceOf(group: Did, key: string): SpaceUri {
  const slash = key.indexOf("/");
  return spaceUri(group, spaceType(key.slice(0, slash) as Spec["kind"]), key.slice(slash + 1));
}

/** The first 128 bits of the text's SHA-256, in hex. */
async function sha256(text: string): Promise<string> {
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(text));
  return [...new Uint8Array(digest, 0, 16)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

const distinct = (ids: string[]) => [...new Set(ids)].sort();

/**
 * An id inside a readable key. Like recordKey, but ":" is escaped too, as it separates the parts,
 * and "." with it, as a key may not be "." or "..". "~~" stands for no characters at all.
 */
const keyPart = (id: string) =>
  id.replace(/[^A-Za-z0-9_-]/g, (c) => `~${c.charCodeAt(0).toString(16)}~`) || "~~";

/** The most characters of a record key. */
const MAX_RKEY = 512;

/** A record key for any id, a name included. Where recordKey gives none, a hash: "~", then hex. */
async function rkeyOf(id: string): Promise<string> {
  const key = recordKey(id);
  return /^\.{0,2}$/.test(key) || key.length > MAX_RKEY ? `~${await sha256(id)}` : key;
}

function spaceSkey(spec: Spec): string | Promise<string> {
  switch (spec.kind) {
    case "coverage": {
      const workspace = keyPart(spec.workspace);
      return spec.user === null ? workspace : `${workspace}:${keyPart(spec.user)}`;
    }
    case "stats":
    case "tasks":
      return keyPart(spec.user);
    case "catalog":
      return spec.workspace === null ? "company" : `workspace:${keyPart(spec.workspace)}`;
    case "calls":
      return sha256(JSON.stringify([spec.workspace, spec.private, distinct(spec.people)]));
    case "scorecards": {
      const { workspace, private: isPrivate, people } = spec.call;
      return sha256(
        JSON.stringify([workspace, isPrivate, distinct(people), spec.readers, spec.user ?? null]),
      );
    }
    case "coachings":
      return sha256(JSON.stringify([spec.workspace, distinct(spec.people)]));
  }
}

/** "<kind>/<skey>"; the skey of calls, scorecards and coachings is a hash of the spec. */
export async function spaceKey(spec: Spec): Promise<string> {
  return `${spec.kind}/${await spaceSkey(spec)}`;
}

/** The coverage spaces a non-private call, or a scorecard all its readers see, reads through. */
export function coverageOf(spec: Spec): Spec[] {
  if (spec.kind === "scorecards") return spec.readers === "call" ? coverageOf(spec.call) : [];
  if (spec.kind !== "calls" || spec.private) return [];
  const { workspace } = spec;
  const people = spec.people.length > 0 ? distinct(spec.people) : [null];
  return people.map((user) => ({ kind: "coverage", workspace, user }));
}

function readsCall(rules: Rules, user: string, call: CallsSpec): boolean {
  if (call.private) return call.people.includes(user) && rules.readsOwn(user, call.workspace);
  const subjects = call.people.length > 0 ? call.people : [null];
  return subjects.some((subject) => rules.covers(user, subject, call.workspace, "calls"));
}

function scorecardReaders(rules: Rules, spec: Extract<Spec, { kind: "scorecards" }>): string[] {
  if (spec.readers === "call") {
    return spec.call.private ? spec.call.people.filter((p) => readsCall(rules, p, spec.call)) : [];
  }
  const { user } = spec;
  if (user === undefined) return [];
  const named = [
    ...(spec.readers === "user" ? [] : rules.managersAbove(user)),
    ...(spec.readers === "managers" ? [] : [user]),
  ];
  return named.filter((reader) => readsCall(rules, reader, spec.call));
}

/** The users desiredReaders names, besides those it reads through. */
function desiredUsers(rules: Rules, spec: Spec): string[] {
  switch (spec.kind) {
    case "coverage":
      return rules.viewers(spec.user, spec.workspace, "calls");
    case "calls":
      return spec.private ? spec.people.filter((p) => readsCall(rules, p, spec)) : [];
    case "scorecards":
      return scorecardReaders(rules, spec);
    case "stats": {
      // In no workspace, nothing is known about the user: nobody, not everybody.
      const [first, ...others] = rules.workspacesOf(spec.user);
      if (first === undefined) return [];
      return rules
        .viewers(spec.user, first, "insights")
        .filter((viewer) => others.every((w) => rules.covers(viewer, spec.user, w, "insights")));
    }
    case "coachings": {
      // About nobody we know of: nobody, as for statistics.
      const [first, ...others] = spec.people;
      if (first === undefined) return [];
      return rules
        .viewers(first, spec.workspace, "coaching")
        .filter((v) => others.every((p) => rules.covers(v, p, spec.workspace, "coaching")));
    }
    case "tasks":
      return rules.isActive(spec.user) ? [spec.user] : [];
    case "catalog":
      return rules.withProfile(spec.workspace);
  }
}

/** Gong user ids, and coverage space keys to read through. */
export async function desiredReaders(
  rules: Rules,
  spec: Spec,
): Promise<{ users: string[]; through: string[] }> {
  return {
    users: distinct(desiredUsers(rules, spec)),
    through: await Promise.all(coverageOf(spec).map(spaceKey)),
  };
}

/** One RPC takes 32 MiB; a character is at most 3 bytes, so this leaves plenty of room. */
const MAX_CHARS = 4_000_000;
/**
 * Pear refuses a record over 1 MiB of CBOR (internal/spaces/util.go). Its size as JSON, in UTF-8,
 * is close to that and seldom less.
 */
const MAX_RECORD_BYTES = 1_000_000;
/** Rows, or ids, in one store call. */
const STORE_BATCH = 500;

/**
 * Splits what one RPC carries: at most `count` items and MAX_CHARS characters of JSON, unless one
 * item alone is longer.
 */
export function batches<T>(
  items: readonly T[],
  count = STORE_BATCH,
  chars: (item: T) => number = (item) => JSON.stringify(item).length,
): T[][] {
  const out: T[][] = [];
  let size = 0;
  for (const item of items) {
    const length = chars(item);
    const last = out.at(-1);
    if (last && last.length < count && size + length <= MAX_CHARS) {
      last.push(item);
      size += length;
    } else {
      out.push([item]);
      size = length;
    }
  }
  return out;
}

export const isRateLimit = (err: unknown) =>
  err instanceof RetryAfter || (err instanceof PearError && err.status === 429);

/** Pear does not let the group use the connection, or itself. */
export const isRefusal = (err: unknown) =>
  err instanceof ConnectionUnavailable ||
  (err instanceof PearError && (err.status === 401 || err.error === "NotAuthorized"));

/** Something in what was sent is not as pear wants it. Not any 400: a missing space is one too. */
const isInvalid = (err: unknown) => err instanceof PearError && err.error === "InvalidRequest";

/**
 * Runs each, though others fail, then throws the first failure: one space pear refuses must not
 * keep the rest open. A rate limit is thrown at once, as pear should be asked for nothing more.
 */
export async function runAll<T>(items: readonly T[], run: (item: T) => Promise<void>) {
  const errors: unknown[] = [];
  for (const item of items) {
    try {
      await run(item);
    } catch (err) {
      if (isRateLimit(err)) throw err;
      errors.push(err);
    }
  }
  if (errors.length > 0) throw errors[0];
}

function groupBy<T>(items: readonly T[], of: (item: T) => string): Map<string, T[]> {
  const out = new Map<string, T[]>();
  for (const item of items) {
    const group = out.get(of(item));
    if (group) group.push(item);
    else out.set(of(item), [item]);
  }
  return out;
}

/** A record of one of Gong's objects, and the space it belongs in. */
export interface Placed {
  collection: string;
  /** Gong's id. */
  id: string;
  /** Default: the id, escaped or hashed where a record key can't hold it. */
  rkey?: string;
  spec: Spec;
  value: unknown;
  /** The id of what it belongs to (a scorecard's call), to find it by. */
  parent?: string;
}

type Stored = Location & { collection: string };

interface Write {
  row: Copy & { rkey: string; parent?: string };
  hash: string;
  put: RecordPut;
  /** The value's size as JSON, in UTF-8. */
  bytes: number;
}

async function locate(
  store: AsyncGongStore,
  items: readonly { collection: string; id: string }[],
): Promise<Stored[]> {
  const out: Stored[] = [];
  for (const [collection, of] of groupBy(items, (i) => i.collection)) {
    for (const part of batches([...new Set(of.map((i) => i.id))])) {
      for (const at of await store.locations(collection, part)) out.push({ collection, ...at });
    }
  }
  return out;
}

async function deleteCopies(
  ctx: GroupContext<"content">,
  store: AsyncGongStore,
  copies: Stored[],
): Promise<void> {
  const rows = copies.map(({ collection, id, key }): Copy => ({ collection, id, key }));
  for (const part of batches(rows)) await store.willDelete(part);
  for (const [key, inSpace] of groupBy(copies, (c) => c.key)) {
    await ctx.pear.deleteRecords(
      spaceOf(ctx.group, key),
      inSpace.map(({ collection, rkey }) => ({ collection, rkey })),
    );
  }
  for (const part of batches(rows)) await store.deleted(part);
}

/** Deletes the spaces with nothing left in them, those an earlier crash left included. */
async function deleteEmptySpaces(
  ctx: GroupContext<"content">,
  store: AsyncGongStore,
): Promise<void> {
  for (;;) {
    const keys = await store.emptySpaces(STORE_BATCH);
    if (keys.length === 0) return;
    for (const key of keys) await ctx.pear.deleteSpace(spaceOf(ctx.group, key));
    await store.dropSpaces(keys);
  }
}

/** Pear says it has none of these spaces, by key. The rest of the records were written. */
export class SpacesMissing extends PearError {
  readonly keys: string[];
  constructor(keys: string[]) {
    super(400, "SpaceNotFound", `${keys.length} of the spaces to write to`);
    this.name = "SpacesMissing";
    this.keys = keys;
  }
}

/** Of these spaces, by key, those to put nothing new in: see staleSpaces. */
export async function heldSpaces(
  store: AsyncGongStore,
  specs: ReadonlyMap<string, Spec>,
): Promise<Set<string>> {
  const through = new Map<string, string[]>();
  for (const [key, spec] of specs) {
    through.set(key, [key, ...(await Promise.all(coverageOf(spec).map(spaceKey)))]);
  }
  const stale = new Set<string>();
  for (const part of batches([...new Set([...through.values()].flat())])) {
    for (const key of await store.staleSpaces(part)) stale.add(key);
  }
  return new Set([...through].filter(([, of]) => of.some((k) => stale.has(k))).map(([key]) => key));
}

/**
 * Makes the spaces not known to exist, those they read through included, with no readers, and
 * records who should read them. For one marked missing that turns out to be there, that is all.
 * placeAll leaves those out: they are asked for at the start of a tick.
 */
export async function createMissing(
  ctx: GroupContext<"content">,
  store: AsyncGongStore,
  rules: Rules,
  specs: Spec[],
): Promise<void> {
  // Coverage first: a space may only be recorded, and so applied, once those it reads through are.
  const wanted = new Map<string, Spec>();
  for (const spec of [...specs.flatMap(coverageOf), ...specs]) {
    wanted.set(await spaceKey(spec), spec);
  }
  const known = new Set<string>();
  for (const part of batches([...wanted.keys()])) {
    for (const key of await store.knownSpaces(part)) known.add(key);
  }
  const rows: Parameters<AsyncGongStore["addSpaces"]>[0] = [];
  for (const [key, spec] of wanted) {
    if (known.has(key)) continue;
    const skey = key.slice(key.indexOf("/") + 1);
    if (IS_MEMBERSPACE[spec.kind]) await ctx.pear.createClosedSpace(spaceType(spec.kind), skey);
    else await ctx.pear.createRelationSpace(spaceType(spec.kind), skey);
    rows.push({ key, spec, ...(await desiredReaders(rules, spec)) });
  }
  for (const part of batches(rows)) await store.addSpaces(part);
}

/**
 * Puts each record in the space its spec names, and only there. Everything that moves leaves its
 * old space before anything is written, so a call made private closes first. A record given twice
 * is placed as given last.
 *
 * One too large for pear is not written, and returned as `refused`: it still leaves a space it no
 * longer belongs in, but an earlier copy in the right space stays, unless it is not known what that
 * holds: it could never be written again, and would be read for ever. So is one that pear refuses,
 * also by itself, and that loses any copy. Else no pass would get past it, to the calls after it
 * that were made private. But if pear refused all of several, the fault is hardly in each of them:
 * then it fails, and nothing is deleted. Those it refused before, while it took others, don't
 * count: once the others are written, they are all that is sent.
 *
 * Nothing is written into a space that someone may still read who should not. What was to go there
 * is returned as `held`: it is neither written nor to be marked as read, so that a later run does
 * both. It has left any other space all the same.
 *
 * Should pear lack a space, the others are written first, then SpacesMissing is thrown.
 * Runs under the tick's lease: two at once could undo each other.
 */
export async function placeAll(
  ctx: GroupContext<"content">,
  store: AsyncGongStore,
  rules: Rules,
  items: Placed[],
): Promise<{
  refused: { collection: string; id: string }[];
  held: { collection: string; id: string }[];
}> {
  const named = ({ collection, id }: { collection: string; id: string }) => ({ collection, id });
  const nameOf = (r: { collection: string; id: string }) => JSON.stringify([r.collection, r.id]);
  const targets = new Map<string, Placed & { key: string; rkey: string }>();
  for (const item of items) {
    const rkey = item.rkey ?? (await rkeyOf(item.id));
    targets.set(nameOf(item), { ...item, rkey, key: await spaceKey(item.spec) });
  }
  const wanted = [...targets.values()];

  const inPlace = new Map<string, Stored>();
  const elsewhere: Stored[] = [];
  for (const at of await locate(store, wanted)) {
    const target = targets.get(nameOf(at))!;
    if (at.key === target.key && at.rkey === target.rkey) inPlace.set(nameOf(at), at);
    else elsewhere.push(at);
  }
  await deleteCopies(ctx, store, elsewhere);

  const planned: Write[] = [];
  const refused: { collection: string; id: string }[] = [];
  const unsettled: Stored[] = [];
  /** By key, the spaces that hold one of the items, or will. */
  const specs = new Map<string, Spec>();
  for (const { collection, id, rkey, key, spec, parent, value } of wanted) {
    const own = withoutNulls(toRecordValue(value)) as Record<string, unknown>;
    const record = { ...own, $type: collection };
    const json = JSON.stringify(record);
    const bytes = new TextEncoder().encode(json).length;
    const there = inPlace.get(nameOf({ collection, id }));
    if (bytes > MAX_RECORD_BYTES) {
      console.warn("gong connector: record too large for pear", { collection, id, bytes });
      refused.push({ collection, id });
      if (there?.hash === null) unsettled.push(there);
      else if (there) specs.set(key, spec);
      continue;
    }
    specs.set(key, spec);
    const hash = await sha256(json);
    // With another parent, it is written again: the store must find it by the new one.
    if (there?.hash === hash && there.parent === (parent ?? null)) continue;
    planned.push({
      row: { collection, id, rkey, key, parent },
      hash,
      put: { collection, rkey, value: record },
      bytes,
    });
  }
  await deleteCopies(ctx, store, unsettled);
  const heldKeys = await heldSpaces(store, specs);
  const open = [...specs].filter(([key]) => !heldKeys.has(key)).map(([, spec]) => spec);
  await createMissing(ctx, store, rules, open);

  const held = planned.filter((w) => heldKeys.has(w.row.key)).map((w) => w.row);
  const writes: Write[] = [];
  const missing: string[] = [];
  const bad: Stored[] = [];
  let refusal: unknown;
  const toWrite = planned.filter((w) => !heldKeys.has(w.row.key));
  spaces: for (const [key, inSpace] of groupBy(toWrite, (w) => w.row.key)) {
    const parts = batches(inSpace, PUT_BATCH, (w) => w.bytes);
    for (let part = parts.shift(); part; part = parts.shift()) {
      // Asked again for each: a member may have been unlinked since.
      if (!(await store.willWrite(part.map((w) => w.row)))) {
        held.push(...part.map((w) => w.row));
        continue;
      }
      try {
        await ctx.pear.putRecords(
          spaceOf(ctx.group, key),
          part.map((w) => w.put),
        );
      } catch (err) {
        if (isInvalid(err)) {
          // Pear wrote none of them, and does not say which it is about.
          if (part.length > 1) parts.unshift(...part.map((w) => [w]));
          else {
            const { row } = part[0]!;
            bad.push({ ...row, parent: row.parent ?? null, hash: null });
          }
          refusal = err;
          continue;
        }
        // Deleted by someone else, or refused: the next tick asks for it again.
        if (!isSpaceNotFound(err)) throw err;
        await store.markMissing(key);
        missing.push(key);
        continue spaces;
      }
      writes.push(...part);
    }
  }
  if (bad.length > 1 && writes.length === 0 && missing.length === 0) {
    if ((await store.countNotRefused(bad.map(named))) > 1) throw refusal;
  }
  for (const { collection, key, rkey } of bad) {
    console.warn("gong connector: pear refused a record", { collection, key, rkey });
  }
  refused.push(...bad.map(named));
  // Before the others are known to be written, which would leave these alone after a crash.
  if (bad.length > 0) await store.refuse(bad.map(named));
  const wrote = writes
    // An earlier batch of a space that then went missing went with it.
    .filter((w) => !missing.includes(w.row.key))
    .map(({ row: { collection, id, key }, hash }) => ({ collection, id, key, hash }));
  for (const part of batches(wrote)) await store.wrote(part);
  // After a crash before this, the store has them as not known to be written: they are sent again.
  await deleteCopies(ctx, store, bad);

  await deleteEmptySpaces(ctx, store);
  if (missing.length > 0) throw new SpacesMissing(missing);
  return { refused, held: held.map(named) };
}

/** Deletes records from every space they may be in, and the spaces that leaves empty. */
export async function removeAll(
  ctx: GroupContext<"content">,
  store: AsyncGongStore,
  collection: string,
  ids: string[],
): Promise<void> {
  const copies = await locate(
    store,
    ids.map((id) => ({ collection, id })),
  );
  await deleteCopies(ctx, store, copies);
  await deleteEmptySpaces(ctx, store);
}
