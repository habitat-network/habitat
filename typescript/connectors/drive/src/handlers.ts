// The Google Drive connector's handlers: mirror what a Workspace admin sees
// in Drive, with records shaped like Drive's REST resources, and who may
// read each item. Modelled on the GitHub connector
// (typescript/connectors/github).
//
// Content work writes records and never sets readers, and is the only work
// that creates spaces (always empty); access work sets readers on spaces
// that exist and never writes records. Every handler re-reads Google and
// writes what it finds, so work handled twice, or out of order, gives the
// same result.
//
// Spaces (relationspaces unless said otherwise):
// - drive (a shared drive, keyed by its id): drive/self.
// - folder (keyed by the folder's id): folder/self, and the file records
//   of the files that live in it.
// - file (keyed by the file's id): its own file record, for a file shared
//   differently from its folder, or with no folder the connector mirrors.
// - group (memberspace, keyed by the Google group's id): group/self. Its
//   readers are the group's members, nested groups' included.
//
// A file lives in its folder's (or shared drive's) space when its
// permission ids are exactly the folder's: then the folder's readers are
// its readers. Otherwise it gets its own space.
//
// A space's readers mirror the item's permissions. A space whose parent's
// permissions are all among the item's is read by whoever reads the
// parent's space (a space relation: Drive's inheritance); the rest of its
// permissions add readers: a user as a user relation, a group as a space
// relation to the group's space, and a share with the org's domain or with
// anyone as a space relation to the org's metadata space, which every
// member reads. A share with another domain adds nobody: its people are not
// members. Users are staged by lowercased email (GroupState.stageReaders,
// keys item:<id> and group:<email>) and turned into member DIDs through the
// group's identity mapping. See
// docs/superpowers/specs/2026-12-15-external-connectors-design.md.
//
// Drive has no webhook a Worker can take without renewing a watch channel
// every week: the connector polls the changes feed instead (pollChanges),
// and a periodic full crawl repairs whatever the feed missed.

import type {
  Connector,
  Did,
  GroupContext,
  Lane,
  RecordPut,
  SpaceUri,
} from "@habitat-network/connector-sdk";
import { PearError } from "@habitat-network/connector-sdk";

import {
  FOLDER_MIME,
  GONE,
  DriveClient,
  type DriveFile,
  type DrivePermission,
  type DriveSettings,
  type FileKind,
  type GoogleGroup,
  type SharedDrive,
} from "./source.ts";

const NS = "network.habitat.connector.drive";
export const DRIVE_SPACE_TYPE = `${NS}.drive`;
export const FOLDER_SPACE_TYPE = `${NS}.folder`;
export const FILE_SPACE_TYPE = `${NS}.file`;
export const GROUP_SPACE_TYPE = `${NS}.group`;
export const DRIVE_COLLECTION = `${NS}.drive`;
export const FOLDER_COLLECTION = `${NS}.folder`;
export const FILE_COLLECTION = `${NS}.file`;
export const GROUP_COLLECTION = `${NS}.group`;
/** The drive, folder and group records' key: one per space. */
export const SELF_RKEY = "self";
export const IDENTITIES_SPACE_TYPE = `${NS}.identities`;
export const IDENTITY_COLLECTION = `${NS}.identity`;
/** The identity space's key: one per group. */
export const IDENTITIES_SKEY = "self";

/** The org's metadata space: every member reads it, and pear records each member's verified email there. */
export const METADATA_SPACE_TYPE = "network.habitat.metadata";
export const MEMBER_EMAIL_COLLECTION = "network.habitat.member.email";

const MEMBERS_SPACE_TYPE = "org.atgrp.members";
const MEMBERSHIP_COLLECTION = "org.atgrp.membership";

/** What kind of item has a space: a shared drive, a folder or a file. */
export type ItemKind = "drive" | "folder" | "file";

export type ContentBody =
  | { t: "crawl.drives"; crawl?: string; cursor?: string }
  | { t: "crawl.files"; kind: FileKind; crawl?: string; cursor?: string }
  | { t: "item"; id: string }
  | { t: "drive"; id: string }
  | { t: "changes"; cursor?: string }
  | { t: "group"; email: string }
  | { t: "identities.publish" };

export type AccessBody =
  | { t: "crawl.access"; kind?: ItemKind; cursor?: string }
  | { t: "crawl.groupAccess" }
  | { t: "item.access"; id: string; kind: ItemKind }
  | { t: "item.apply"; id: string }
  | { t: "group.access"; email: string }
  | { t: "group.apply"; email: string }
  | { t: "identities.set"; map: Record<string, Did> }
  | { t: "identities.access" }
  | { t: "identities.match" };

export type DriveBody = ContentBody | AccessBody;

export type Work = { lane: Lane; body: DriveBody };

/** The admin the connection is for. */
interface Account {
  email: string;
  domain: string;
}

/** How an item's space relates, set by access work and read when applying. */
interface Relations {
  kind: ItemKind;
  /** The parent's space, when the item inherits all of the parent's sharing. */
  parent?: SpaceUri;
  /** Groups the item is shared with beyond its parent, by email. */
  groups: string[];
  /** Shared with the org's domain or with anyone, beyond its parent. */
  everyone: boolean;
}

const DRIVES_SCOPE = "drives";
const FOLDERS_SCOPE = "folders";
const FILES_SCOPE = "files";
const filesScope = (kind: FileKind) =>
  kind === "folder" ? FOLDERS_SCOPE : FILES_SCOPE;
/** Stage and guard keys. */
const itemKey = (id: string) => `item:${id}`;
const groupKey = (email: string) => `group:${email}`;
const ACCOUNT_SETTING = "account";
const CHANGES_SETTING = "changes";
/** Known groups: email → the group's id, its space's key. */
const GROUPS_SETTING = "groups";
/** A folder's or shared drive's permission ids, sorted: where its files live. */
const permsSetting = (id: string) => `perms:${id}`;
/** The space a file's record is in. */
const homeSetting = (id: string) => `home:${id}`;
const relationsSetting = (id: string) => `relations:${id}`;
/** Items waiting for a group's space before their relations can name it. */
const waitingSetting = (email: string) => `waiting:${email}`;
const IDENTITIES_ACCESS_KEY = "identities";

/** The URI pear gives a space; for writing or deleting without creating it. */
function spaceUri(group: Did, type: string, skey: string): SpaceUri {
  return `at:space/${group}/${type}/${skey}`;
}
const SPACE_TYPES: Record<ItemKind, string> = {
  drive: DRIVE_SPACE_TYPE,
  folder: FOLDER_SPACE_TYPE,
  file: FILE_SPACE_TYPE,
};
const itemSpace = (group: Did, kind: ItemKind, id: string) =>
  spaceUri(group, SPACE_TYPES[kind], id);
const groupSpace = (group: Did, id: string) =>
  spaceUri(group, GROUP_SPACE_TYPE, id);
export const identitiesSpace = (group: Did) =>
  spaceUri(group, IDENTITIES_SPACE_TYPE, IDENTITIES_SKEY);
const membersSpace = (group: Did) =>
  spaceUri(group, MEMBERS_SPACE_TYPE, "self");
const metadataSpace = (group: Did) =>
  spaceUri(group, METADATA_SPACE_TYPE, "self");

/** The periodic sync: the changes feed's start, a full content crawl, access crawls, and the identity space's readers. */
export function crawlStart(): Work[] {
  return [
    { lane: "content", body: { t: "changes" } },
    { lane: "content", body: { t: "crawl.drives" } },
    { lane: "access", body: { t: "identities.match" } },
    { lane: "access", body: { t: "crawl.access" } },
    { lane: "access", body: { t: "crawl.groupAccess" } },
    { lane: "access", body: { t: "identities.access" } },
  ];
}

/** Reads the changes feed since the last poll, and follows what changed. */
export function pollChanges(): Work[] {
  return [{ lane: "content", body: { t: "changes" } }];
}

/** Links Drive users to members by email; see suggestIdentities. */
export function identitiesMatch(): Work[] {
  return [{ lane: "access", body: { t: "identities.match" } }];
}

/**
 * Replaces the mapping of Drive users (lowercased emails) to member DIDs.
 * Spaces staged for a changed email get readers from the staged list,
 * without a Google read.
 */
export function identitiesSet(map: Record<string, Did>): Work[] {
  return [{ lane: "access", body: { t: "identities.set", map } }];
}

/**
 * Suggested mappings: each member's verified email → that member, keyed by
 * the lowercased email, which is how Drive names a user in its sharing. An
 * email two members share maps neither.
 */
export function suggestIdentities(
  members: { did: Did; email?: string }[],
): Record<string, Did> {
  const byEmail = new Map<string, Did | null>();
  for (const m of members) {
    const email = m.email?.trim().toLowerCase();
    if (!email) continue;
    byEmail.set(
      email,
      byEmail.has(email) && byEmail.get(email) !== m.did ? null : m.did,
    );
  }
  const out: Record<string, Did> = {};
  for (const [email, did] of byEmail) if (did) out[email] = did;
  return out;
}

// --- Records ------------------------------------------------------------

/**
 * A value pear accepts: the atproto data model has no floats, so a number
 * that is not an integer is kept as its decimal string.
 */
function toRecordValue(v: unknown): unknown {
  if (typeof v === "number") return Number.isSafeInteger(v) ? v : String(v);
  if (Array.isArray(v)) return v.map(toRecordValue);
  if (v && typeof v === "object") {
    const out: Record<string, unknown> = {};
    for (const [k, x] of Object.entries(v))
      if (x !== undefined) out[k] = toRecordValue(x);
    return out;
  }
  return v;
}

function record(collection: string, rkey: string, value: unknown): RecordPut {
  return {
    collection,
    rkey,
    value: {
      $type: collection,
      ...(toRecordValue(value) as Record<string, unknown>),
    },
  };
}

/**
 * The record key of a Drive user's identity record. Drive users are keyed by
 * email, and a record key cannot hold "@", so each character outside the
 * record key alphabet, and "~" itself, becomes "~" and its hex code.
 */
export function identityRkey(sourceId: string): string {
  return sourceId.replace(
    /[^A-Za-z0-9._:-]/g,
    (c) => `~${c.codePointAt(0)!.toString(16)}~`,
  );
}

function identityRecord(sourceId: string, did: Did): RecordPut {
  return {
    collection: IDENTITY_COLLECTION,
    rkey: identityRkey(sourceId),
    value: { $type: IDENTITY_COLLECTION, sourceId, did },
  };
}

/** A member email record's email, if it has one. */
function emailOf(value: unknown): string | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const email = (value as { email?: unknown }).email;
  return typeof email === "string" ? email : undefined;
}

const sortedIds = (ids: readonly string[] | undefined) =>
  ids ? [...new Set(ids)].sort() : undefined;

function sameIds(
  a: readonly string[] | undefined,
  b: readonly string[] | undefined,
): boolean {
  if (!a || !b || a.length !== b.length) return false;
  return a.every((x, i) => x === b[i]);
}

async function sourceFor(ctx: GroupContext): Promise<DriveClient> {
  const settings = await ctx.state.getSetting<DriveSettings>("source");
  return new DriveClient(ctx.source, settings?.pageSize);
}

const isSpaceNotFound = (err: unknown) =>
  err instanceof PearError && err.error === "SpaceNotFound";

export function createDriveConnector(): Connector<DriveBody> {
  /** The admin and their domain, read from Google the first time. */
  async function account(
    ctx: GroupContext,
    source: DriveClient,
  ): Promise<Account | undefined> {
    const known = await ctx.state.getSetting<Account>(ACCOUNT_SETTING);
    if (known) return known;
    const email = (await source.about()).emailAddress?.toLowerCase();
    const domain = email?.split("@")[1];
    if (!email || !domain) return undefined;
    const found = { email, domain };
    await ctx.state.setSetting(ACCOUNT_SETTING, found);
    return found;
  }

  async function knownGroups(
    ctx: GroupContext,
  ): Promise<Record<string, string>> {
    return (
      (await ctx.state.getSetting<Record<string, string>>(GROUPS_SETTING)) ?? {}
    );
  }

  /** The space of a mirrored folder or shared drive with this id, if any. */
  async function containerSpace(
    ctx: GroupContext,
    id: string | undefined,
  ): Promise<SpaceUri | undefined> {
    if (!id) return undefined;
    if (await ctx.state.isKnown(FOLDERS_SCOPE, id))
      return itemSpace(ctx.group, "folder", id);
    if (await ctx.state.isKnown(DRIVES_SCOPE, id))
      return itemSpace(ctx.group, "drive", id);
    return undefined;
  }

  // ---- content -------------------------------------------------------------

  async function mirrorDrive(
    ctx: GroupContext<"content">,
    source: DriveClient,
    drive: SharedDrive,
  ): Promise<void> {
    const perms = await source.allPermissions(drive.id);
    if (perms === GONE) return;
    const fresh = !(await ctx.state.isKnown(DRIVES_SCOPE, drive.id));
    const space = await ctx.pear.createRelationSpace(
      DRIVE_SPACE_TYPE,
      drive.id,
    );
    await ctx.pear.putRecords(space, [
      record(DRIVE_COLLECTION, SELF_RKEY, drive),
    ]);
    await ctx.state.setSetting(
      permsSetting(drive.id),
      sortedIds(perms.map((p) => p.id)),
    );
    await ctx.state.remember(DRIVES_SCOPE, drive.id);
    if (fresh)
      await ctx.enqueue("access", {
        t: "item.access",
        id: drive.id,
        kind: "drive",
      });
  }

  async function removeDrive(
    ctx: GroupContext<"content">,
    id: string,
  ): Promise<void> {
    await ctx.pear.deleteSpace(itemSpace(ctx.group, "drive", id));
    await forgetItem(ctx, DRIVES_SCOPE, id);
  }

  async function forgetItem(
    ctx: GroupContext<"content">,
    scope: string,
    id: string,
  ): Promise<void> {
    await ctx.state.forget(scope, id);
    await ctx.state.setSetting(permsSetting(id), undefined);
    await ctx.state.setSetting(relationsSetting(id), undefined);
    await ctx.state.dropStaged(itemKey(id));
  }

  async function mirrorFolder(
    ctx: GroupContext<"content">,
    folder: DriveFile,
  ): Promise<void> {
    const fresh = !(await ctx.state.isKnown(FOLDERS_SCOPE, folder.id));
    const space = await ctx.pear.createRelationSpace(
      FOLDER_SPACE_TYPE,
      folder.id,
    );
    await ctx.pear.putRecords(space, [
      record(FOLDER_COLLECTION, SELF_RKEY, folder),
    ]);
    await ctx.state.setSetting(
      permsSetting(folder.id),
      sortedIds(folder.permissionIds),
    );
    await ctx.state.remember(FOLDERS_SCOPE, folder.id);
    if (fresh)
      await ctx.enqueue("access", {
        t: "item.access",
        id: folder.id,
        kind: "folder",
      });
  }

  async function removeFolder(
    ctx: GroupContext<"content">,
    id: string,
  ): Promise<void> {
    await ctx.pear.deleteSpace(itemSpace(ctx.group, "folder", id));
    await forgetItem(ctx, FOLDERS_SCOPE, id);
  }

  /**
   * Writes the file's record where it belongs: its folder's space when it
   * is shared exactly as the folder is, else a space of its own. A record
   * left where the file used to live is deleted.
   */
  async function placeFile(
    ctx: GroupContext<"content">,
    file: DriveFile,
  ): Promise<void> {
    const parent = file.parents?.[0];
    const parentSpace = await containerSpace(ctx, parent);
    const parentPerms = parent
      ? await ctx.state.getSetting<string[]>(permsSetting(parent))
      : undefined;
    const own = itemSpace(ctx.group, "file", file.id);
    const inParent =
      parentSpace !== undefined &&
      sameIds(sortedIds(file.permissionIds), parentPerms);
    const home = inParent
      ? parentSpace
      : await ctx.pear.createRelationSpace(FILE_SPACE_TYPE, file.id);
    await ctx.pear.putRecords(home, [record(FILE_COLLECTION, file.id, file)]);
    const old = await ctx.state.getSetting<SpaceUri>(homeSetting(file.id));
    if (old && old !== home) await leaveHome(ctx, file.id, old);
    await ctx.state.setSetting(homeSetting(file.id), home);
    await ctx.state.remember(FILES_SCOPE, file.id);
    if (home === own && old !== own) {
      await ctx.enqueue("access", {
        t: "item.access",
        id: file.id,
        kind: "file",
      });
    }
  }

  /** Deletes the file's record from a space it no longer lives in; its own space goes with it. */
  async function leaveHome(
    ctx: GroupContext<"content">,
    id: string,
    space: SpaceUri,
  ): Promise<void> {
    if (space === itemSpace(ctx.group, "file", id)) {
      await ctx.pear.deleteSpace(space);
      await ctx.state.setSetting(relationsSetting(id), undefined);
      await ctx.state.dropStaged(itemKey(id));
      return;
    }
    try {
      await ctx.pear.deleteRecords(space, [
        { collection: FILE_COLLECTION, rkey: id },
      ]);
    } catch (err) {
      // The folder's space went with the folder.
      if (!isSpaceNotFound(err)) throw err;
    }
  }

  async function removeFile(
    ctx: GroupContext<"content">,
    id: string,
  ): Promise<void> {
    const home = await ctx.state.getSetting<SpaceUri>(homeSetting(id));
    if (home) await leaveHome(ctx, id, home);
    await ctx.state.setSetting(homeSetting(id), undefined);
    await ctx.state.forget(FILES_SCOPE, id);
  }

  async function removeItem(
    ctx: GroupContext<"content">,
    id: string,
  ): Promise<void> {
    if (await ctx.state.isKnown(FOLDERS_SCOPE, id)) await removeFolder(ctx, id);
    if (await ctx.state.isKnown(FILES_SCOPE, id)) await removeFile(ctx, id);
  }

  async function mirrorItem(
    ctx: GroupContext<"content">,
    file: DriveFile,
  ): Promise<void> {
    if (file.mimeType === FOLDER_MIME) await mirrorFolder(ctx, file);
    else await placeFile(ctx, file);
  }

  async function crawlDrives(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "crawl.drives" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    if (!body.cursor) await account(ctx, source);
    const crawl = body.crawl ?? (await ctx.state.beginCrawl(DRIVES_SCOPE));
    const page = await source.listDrives(body.cursor);
    for (const drive of page.items) await mirrorDrive(ctx, source, drive);
    if (page.items.length)
      await ctx.state.markSeen(
        crawl,
        page.items.map((d) => d.id),
      );
    if (page.nextCursor) {
      await ctx.enqueue("content", {
        t: "crawl.drives",
        crawl,
        cursor: page.nextCursor,
      });
      return;
    }
    for (const gone of await ctx.state.finishCrawl(crawl))
      await removeDrive(ctx, gone);
    // Folders before files: a file's place depends on its folder's sharing.
    await ctx.enqueue("content", { t: "crawl.files", kind: "folder" });
  }

  async function crawlFiles(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "crawl.files" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    const scope = filesScope(body.kind);
    const crawl = body.crawl ?? (await ctx.state.beginCrawl(scope));
    const page = await source.listFiles(body.kind, body.cursor);
    for (const file of page.items) await mirrorItem(ctx, file);
    if (page.items.length)
      await ctx.state.markSeen(
        crawl,
        page.items.map((f) => f.id),
      );
    if (page.nextCursor) {
      await ctx.enqueue("content", { ...body, crawl, cursor: page.nextCursor });
      return;
    }
    for (const gone of await ctx.state.finishCrawl(crawl)) {
      if (body.kind === "folder") await removeFolder(ctx, gone);
      else await removeFile(ctx, gone);
    }
    if (body.kind === "folder")
      await ctx.enqueue("content", { t: "crawl.files", kind: "file" });
  }

  async function itemContent(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "item" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    const file = await source.getFile(body.id);
    if (file === GONE) {
      await removeItem(ctx, body.id);
      return;
    }
    await mirrorItem(ctx, file);
  }

  async function driveContent(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "drive" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    const drive = await source.getDrive(body.id);
    if (drive === GONE) {
      await removeDrive(ctx, body.id);
      return;
    }
    await mirrorDrive(ctx, source, drive);
  }

  /**
   * Follows the changes feed from where the last poll stopped. The first
   * poll only notes where the feed starts: the full crawl covers what came
   * before.
   */
  async function changes(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "changes" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    const token =
      body.cursor ?? (await ctx.state.getSetting<string>(CHANGES_SETTING));
    if (!token) {
      await ctx.state.setSetting(
        CHANGES_SETTING,
        await source.startPageToken(),
      );
      return;
    }
    const page = await source.listChanges(token);
    for (const c of page.items) {
      if (c.changeType === "drive" && c.driveId) {
        await ctx.enqueue("content", { t: "drive", id: c.driveId });
        await ctx.enqueue("access", {
          t: "item.access",
          id: c.driveId,
          kind: "drive",
        });
      } else if (c.fileId) {
        await ctx.enqueue("content", { t: "item", id: c.fileId });
        const kind = c.file?.mimeType === FOLDER_MIME ? "folder" : "file";
        await ctx.enqueue("access", { t: "item.access", id: c.fileId, kind });
      }
    }
    if (page.nextCursor) {
      await ctx.enqueue("content", { t: "changes", cursor: page.nextCursor });
      return;
    }
    if (page.newStartPageToken)
      await ctx.state.setSetting(CHANGES_SETTING, page.newStartPageToken);
  }

  async function groupContent(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "group" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    const known = await knownGroups(ctx);
    const found = await source.getGroup(body.email);
    if (found === GONE) {
      const id = known[body.email];
      if (id === undefined) return;
      await ctx.pear.deleteSpace(groupSpace(ctx.group, id));
      const { [body.email]: _, ...rest } = known;
      await ctx.state.setSetting(GROUPS_SETTING, rest);
      await ctx.state.dropStaged(groupKey(body.email));
      return;
    }
    await mirrorGroup(ctx, body.email, found, known);
  }

  async function mirrorGroup(
    ctx: GroupContext<"content">,
    email: string,
    group: GoogleGroup,
    known: Record<string, string>,
  ): Promise<void> {
    const space = await ctx.pear.createClosedSpace(GROUP_SPACE_TYPE, group.id);
    await ctx.pear.putRecords(space, [
      record(GROUP_COLLECTION, SELF_RKEY, group),
    ]);
    if (known[email] === group.id) return;
    await ctx.state.setSetting(GROUPS_SETTING, { ...known, [email]: group.id });
    await ctx.enqueue("access", { t: "group.access", email });
    // The items shared with the group can name its space now.
    for (const id of (await ctx.state.getSetting<string[]>(
      waitingSetting(email),
    )) ?? []) {
      await ctx.enqueue("access", { t: "item.apply", id });
    }
    await ctx.state.setSetting(waitingSetting(email), undefined);
  }

  /** Writes the identity mapping as records: one per mapped Drive user. */
  async function publishIdentities(
    ctx: GroupContext<"content">,
  ): Promise<void> {
    const mapping = await ctx.state.identities();
    const space = await ctx.pear.createClosedSpace(
      IDENTITIES_SPACE_TYPE,
      IDENTITIES_SKEY,
    );
    const existing = await ctx.pear.listRecords(space, IDENTITY_COLLECTION);
    const puts = Object.entries(mapping).map(([sourceId, did]) =>
      identityRecord(sourceId, did),
    );
    if (puts.length) await ctx.pear.putRecords(space, puts);
    const keep = new Set(Object.keys(mapping).map(identityRkey));
    const stale = existing.filter((r) => !keep.has(r.rkey));
    if (stale.length) {
      await ctx.pear.deleteRecords(
        space,
        stale.map((r) => ({ collection: IDENTITY_COLLECTION, rkey: r.rkey })),
      );
    }
    await ctx.enqueue("access", { t: "identities.access" });
  }

  // ---- access --------------------------------------------------------------

  /** The space an item's readers go on, if content work made it. */
  async function spaceOf(
    ctx: GroupContext,
    id: string,
    kind: ItemKind,
  ): Promise<SpaceUri | undefined> {
    const space = itemSpace(ctx.group, kind, id);
    if (kind === "drive")
      return (await ctx.state.isKnown(DRIVES_SCOPE, id)) ? space : undefined;
    if (kind === "folder")
      return (await ctx.state.isKnown(FOLDERS_SCOPE, id)) ? space : undefined;
    return (await ctx.state.getSetting<SpaceUri>(homeSetting(id))) === space
      ? space
      : undefined;
  }

  async function itemAccess(
    ctx: GroupContext<"access">,
    body: Extract<AccessBody, { t: "item.access" }>,
  ): Promise<void> {
    const key = itemKey(body.id);
    // Taken before reading Google, so an older read never lands last.
    const gen = await ctx.state.nextGeneration(key);
    const source = await sourceFor(ctx);
    let parent: string | undefined;
    if (body.kind !== "drive") {
      const file = await source.getFile(body.id);
      // Gone: the content lane removes the space.
      if (file === GONE) return;
      parent = file.parents?.[0];
    }
    const perms = await source.allPermissions(body.id);
    if (perms === GONE) return;
    const parentSpace = await containerSpace(ctx, parent);
    const parentPerms = parent
      ? await ctx.state.getSetting<string[]>(permsSetting(parent))
      : undefined;
    const ids = new Set(perms.map((p) => p.id));
    const inherits =
      parentSpace !== undefined &&
      !!parentPerms &&
      parentPerms.every((p) => ids.has(p));
    const rest = inherits
      ? perms.filter((p) => !parentPerms!.includes(p.id))
      : perms;
    const acct = await account(ctx, source);
    const relations: Relations = {
      kind: body.kind,
      ...(inherits ? { parent: parentSpace } : {}),
      groups: [
        ...new Set(
          rest.flatMap((p) =>
            p.type === "group" && p.emailAddress
              ? [p.emailAddress.toLowerCase()]
              : [],
          ),
        ),
      ].sort(),
      everyone: rest.some((p) => reachesEveryone(p, acct)),
    };
    await ctx.state.setSetting(relationsSetting(body.id), relations);
    await ctx.state.stageReaders(key, usersOf(rest));
    await applyItem(ctx, body.id, gen);
  }

  /** Gives an item's space its read relations, as staged. */
  async function applyItem(
    ctx: GroupContext<"access">,
    id: string,
    gen: number,
  ): Promise<void> {
    const key = itemKey(id);
    const relations = await ctx.state.getSetting<Relations>(
      relationsSetting(id),
    );
    const users = await ctx.state.stagedReaders(key);
    if (!relations || users === undefined) return;
    const space = await spaceOf(ctx, id, relations.kind);
    // Only content work creates spaces: the work that creates this one
    // enqueues its access again.
    if (!space) return;
    const groups = await knownGroups(ctx);
    const spaces: SpaceUri[] = relations.parent ? [relations.parent] : [];
    for (const email of relations.groups) {
      const groupId = groups[email];
      if (groupId !== undefined) {
        spaces.push(groupSpace(ctx.group, groupId));
        continue;
      }
      // Its space comes first: content work makes it, then applies this again.
      const waiting =
        (await ctx.state.getSetting<string[]>(waitingSetting(email))) ?? [];
      if (!waiting.includes(id))
        await ctx.state.setSetting(waitingSetting(email), [...waiting, id]);
      await ctx.enqueue("content", { t: "group", email });
    }
    if (relations.everyone) spaces.push(metadataSpace(ctx.group));
    try {
      await ctx.pear.setReadRelations(space, { users, spaces }, { key, gen });
    } catch (err) {
      // The space is gone: its content work deleted it while this ran.
      if (!isSpaceNotFound(err)) throw err;
    }
  }

  async function groupAccess(
    ctx: GroupContext<"access">,
    body: Extract<AccessBody, { t: "group.access" }>,
  ): Promise<void> {
    const key = groupKey(body.email);
    const gen = await ctx.state.nextGeneration(key);
    const source = await sourceFor(ctx);
    const members = await source.allGroupMembers(body.email);
    if (members === GONE) {
      // The content lane removes its space.
      await ctx.enqueue("content", { t: "group", email: body.email });
      return;
    }
    const users = members.flatMap((m) =>
      m.type === "USER" && m.email ? [m.email.toLowerCase()] : [],
    );
    await ctx.state.stageReaders(key, [...new Set(users)].sort());
    await applyGroup(ctx, body.email, gen);
  }

  async function applyGroup(
    ctx: GroupContext<"access">,
    email: string,
    gen: number,
  ): Promise<void> {
    const key = groupKey(email);
    const id = (await knownGroups(ctx))[email];
    if (id === undefined) return;
    const readers = await ctx.state.stagedReaders(key);
    if (readers === undefined) {
      await ctx.enqueue("access", { t: "group.access", email });
      return;
    }
    try {
      await ctx.pear.setMembers(groupSpace(ctx.group, id), readers, {
        key,
        gen,
      });
    } catch (err) {
      if (!isSpaceNotFound(err)) throw err;
    }
  }

  /** Every shared drive, folder and file again, a page at a time. */
  async function crawlAccess(
    ctx: GroupContext<"access">,
    body: Extract<AccessBody, { t: "crawl.access" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    const kind = body.kind ?? "drive";
    const page =
      kind === "drive"
        ? await source.listDrives(body.cursor)
        : await source.listFiles(kind, body.cursor);
    for (const item of page.items)
      await ctx.enqueue("access", { t: "item.access", id: item.id, kind });
    if (page.nextCursor) {
      await ctx.enqueue("access", {
        t: "crawl.access",
        kind,
        cursor: page.nextCursor,
      });
      return;
    }
    if (kind !== "file") {
      await ctx.enqueue("access", {
        t: "crawl.access",
        kind: kind === "drive" ? "folder" : "file",
      });
    }
  }

  async function crawlGroupAccess(ctx: GroupContext<"access">): Promise<void> {
    for (const email of Object.keys(await knownGroups(ctx))) {
      await ctx.enqueue("access", { t: "group.access", email });
    }
  }

  async function identitiesSetHandler(
    ctx: GroupContext<"access">,
    body: Extract<AccessBody, { t: "identities.set" }>,
  ): Promise<void> {
    const changed = await ctx.state.setIdentities(body.map);
    for (const key of await ctx.state.stagedSpaces(changed)) {
      const [kind, ...rest] = key.split(":");
      const id = rest.join(":");
      if (kind === "item") await ctx.enqueue("access", { t: "item.apply", id });
      if (kind === "group")
        await ctx.enqueue("access", { t: "group.apply", email: id });
    }
    await ctx.enqueue("content", { t: "identities.publish" });
  }

  /** Members' verified emails; none while pear has not made the metadata space. */
  async function memberEmails(
    ctx: GroupContext,
  ): Promise<{ did: Did; email?: string }[]> {
    try {
      const records = await ctx.pear.listRecords(
        metadataSpace(ctx.group),
        MEMBER_EMAIL_COLLECTION,
      );
      return records.map((r) => ({
        did: r.rkey as Did,
        email: emailOf(r.value),
      }));
    } catch (err) {
      if (isSpaceNotFound(err)) return [];
      throw err;
    }
  }

  async function identitiesMatchHandler(
    ctx: GroupContext<"access">,
  ): Promise<void> {
    const suggested = suggestIdentities(await memberEmails(ctx));
    const current = await ctx.state.identities();
    const added = Object.keys(suggested).filter(
      (id) => !Object.hasOwn(current, id),
    );
    if (!added.length) return;
    await identitiesSetHandler(ctx, {
      t: "identities.set",
      map: { ...suggested, ...current },
    });
  }

  /** Every member of the group reads the identity space. */
  async function identitiesAccess(ctx: GroupContext<"access">): Promise<void> {
    const gen = await ctx.state.nextGeneration(IDENTITIES_ACCESS_KEY);
    const memberships = await ctx.pear.listRecords(
      membersSpace(ctx.group),
      MEMBERSHIP_COLLECTION,
    );
    const readers = memberships.map((r) => r.rkey as Did).sort();
    try {
      await ctx.pear.setMembers(identitiesSpace(ctx.group), readers, {
        key: IDENTITIES_ACCESS_KEY,
        gen,
      });
    } catch (err) {
      if (!isSpaceNotFound(err)) throw err;
    }
  }

  return {
    async handleContent(ctx, body) {
      switch (body.t) {
        case "crawl.drives":
          return crawlDrives(ctx, body);
        case "crawl.files":
          return crawlFiles(ctx, body);
        case "item":
          return itemContent(ctx, body);
        case "drive":
          return driveContent(ctx, body);
        case "changes":
          return changes(ctx, body);
        case "group":
          return groupContent(ctx, body);
        case "identities.publish":
          return publishIdentities(ctx);
        default:
          throw new Error(
            `drive connector: no content handler for ${JSON.stringify(body)}`,
          );
      }
    },
    async handleAccess(ctx, body) {
      switch (body.t) {
        case "crawl.access":
          return crawlAccess(ctx, body);
        case "crawl.groupAccess":
          return crawlGroupAccess(ctx);
        case "item.access":
          return itemAccess(ctx, body);
        case "item.apply":
          return applyItem(
            ctx,
            body.id,
            await ctx.state.nextGeneration(itemKey(body.id)),
          );
        case "group.access":
          return groupAccess(ctx, body);
        case "group.apply":
          return applyGroup(
            ctx,
            body.email,
            await ctx.state.nextGeneration(groupKey(body.email)),
          );
        case "identities.set":
          return identitiesSetHandler(ctx, body);
        case "identities.access":
          return identitiesAccess(ctx);
        case "identities.match":
          return identitiesMatchHandler(ctx);
        default:
          throw new Error(
            `drive connector: no access handler for ${JSON.stringify(body)}`,
          );
      }
    },
  };
}

/** Whether a permission lets every member read: the org's domain, or anyone. */
function reachesEveryone(
  p: DrivePermission,
  acct: Account | undefined,
): boolean {
  if (p.type === "anyone") return true;
  return (
    p.type === "domain" && !!acct && p.domain?.toLowerCase() === acct.domain
  );
}

/** The users a set of permissions names, by lowercased email. */
function usersOf(perms: DrivePermission[]): string[] {
  return [
    ...new Set(
      perms.flatMap((p) =>
        p.type === "user" && p.emailAddress
          ? [p.emailAddress.toLowerCase()]
          : [],
      ),
    ),
  ].sort();
}

export const driveConnector: Connector<DriveBody> = createDriveConnector();
