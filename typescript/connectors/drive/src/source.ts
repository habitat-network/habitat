// A client for Google Drive's REST API (v3) and the Admin SDK Directory API,
// over a SourceFetch: a path on the connection's host (www.googleapis.com,
// which serves both), with the admin's OAuth token added by pear's
// credential proxy. It never holds the token.
//
// Failures, by status:
// - 429, or 403 with reason rateLimitExceeded / userRateLimitExceeded →
//   RateLimited (Retry-After, else a minute).
// - 404 → "gone" where the caller asked for it: the admin can no longer see
//   the item.
// - 401, and any other 403 (a scope was not granted, the Drive or Admin API
//   is off for the domain, the admin is no longer an admin) →
//   DriveAuthError, a ConnectionUnavailable: only an admin fixes it.
// - Anything else → Error (the queue retries with backoff).

import {
  ConnectionUnavailable,
  RateLimited,
  type SourceFetch,
} from "@habitat-network/connector-sdk";

/**
 * The `source` setting: the credential store connection the group's admin
 * granted to the connector (the SDK reads it), and optionally a page size.
 */
export interface DriveSettings {
  connection: string;
  /** Items per page (`pageSize`); Google's default when unset. */
  pageSize?: number;
}

export const FOLDER_MIME = "application/vnd.google-apps.folder";

/** A file or folder, as files.get with fields=* returns it. */
export interface DriveFile {
  id: string;
  name: string;
  mimeType: string;
  /** Its folder or shared drive; none for a My Drive root or a file shared with the admin. */
  parents?: string[];
  /** The shared drive it is in, if any. */
  driveId?: string;
  trashed?: boolean;
  /** Who it is shared with, by permission id: equal ids are the same grantee. */
  permissionIds?: string[];
  [k: string]: unknown;
}

/** A shared drive, as drives.get returns it. */
export interface SharedDrive {
  id: string;
  name: string;
  [k: string]: unknown;
}

/** A permission on a file, folder or shared drive. */
export interface DrivePermission {
  id: string;
  type: "user" | "group" | "domain" | "anyone";
  role: string;
  emailAddress?: string;
  domain?: string;
  [k: string]: unknown;
}

/** One entry of the changes feed. */
export interface DriveChange {
  changeType?: "file" | "drive";
  fileId?: string;
  driveId?: string;
  removed?: boolean;
  file?: DriveFile;
  drive?: SharedDrive;
  [k: string]: unknown;
}

/** A Google group, as the Directory API's groups.get returns it. */
export interface GoogleGroup {
  id: string;
  email: string;
  name?: string;
  [k: string]: unknown;
}

/** A group member: a user, a nested group, or the whole customer. */
export interface GroupMember {
  id?: string;
  email?: string;
  type: "USER" | "GROUP" | "CUSTOMER";
  status?: string;
  [k: string]: unknown;
}

/** A user of the domain, as the Directory API's users.list returns them. */
export interface DirectoryUser {
  id: string;
  primaryEmail: string;
  name?: { fullName?: string };
  suspended?: boolean;
  [k: string]: unknown;
}

/** The admin, as about.get returns it. */
export interface DriveUser {
  emailAddress?: string;
  [k: string]: unknown;
}

export interface Page<T> {
  items: T[];
  nextCursor?: string;
}

export const GONE = "gone" as const;
export type Gone = typeof GONE;

/** Which files a listing returns. */
export type FileKind = "folder" | "file";

/** Google refused the admin's token: the connection needs an admin. */
export class DriveAuthError extends ConnectionUnavailable {
  readonly status: number;
  constructor(path: string, status: number, detail?: string) {
    super(`drive ${path}: HTTP ${status}${detail ? ` (${detail})` : ""}`);
    this.name = "DriveAuthError";
    this.status = status;
  }
}

/** Retry-After when Google sends none. */
const DEFAULT_RETRY_SECONDS = 60;

const RATE_REASONS = new Set(["rateLimitExceeded", "userRateLimitExceeded"]);

const DRIVE = "/drive/v3";
const DIRECTORY = "/admin/directory/v1";
/** Every item, shared drives' included. */
const ALL_DRIVES = { supportsAllDrives: "true" };

interface GoogleError {
  error?: { message?: string; errors?: { reason?: string }[] };
}

/**
 * Talks to Google through a SourceFetch. Paths are relative to the
 * connection's host. A cursor is the next page's pageToken.
 */
export class DriveClient {
  private readonly fetchFn: SourceFetch;
  private readonly pageSize?: number;
  private readonly now: () => number;

  constructor(
    fetchFn: SourceFetch,
    pageSize?: number,
    now: () => number = Date.now,
  ) {
    this.fetchFn = fetchFn;
    this.pageSize = pageSize;
    this.now = now;
  }

  /** The admin the connection's token is for. */
  async about(): Promise<DriveUser> {
    const body = await this.call<{ user?: DriveUser }>(`${DRIVE}/about`, {
      fields: "user",
    });
    return body.user ?? {};
  }

  /** One page of the shared drives the admin is a member of. */
  async listDrives(cursor?: string): Promise<Page<SharedDrive>> {
    const body = await this.call<{
      drives?: SharedDrive[];
      nextPageToken?: string;
    }>(`${DRIVE}/drives`, this.paged(cursor));
    return { items: body.drives ?? [], nextCursor: body.nextPageToken };
  }

  async getDrive(id: string): Promise<SharedDrive | Gone> {
    return this.call<SharedDrive>(
      `${DRIVE}/drives/${encodeURIComponent(id)}`,
      {},
      true,
    );
  }

  /** One page of the folders, or the other files, the admin can see, trashed ones aside. */
  async listFiles(kind: FileKind, cursor?: string): Promise<Page<DriveFile>> {
    const op = kind === "folder" ? "=" : "!=";
    const body = await this.call<{
      files?: DriveFile[];
      nextPageToken?: string;
    }>(`${DRIVE}/files`, {
      ...ALL_DRIVES,
      corpora: "allDrives",
      includeItemsFromAllDrives: "true",
      q: `trashed = false and mimeType ${op} '${FOLDER_MIME}'`,
      fields: "nextPageToken,files(*)",
      ...this.paged(cursor),
    });
    return { items: body.files ?? [], nextCursor: body.nextPageToken };
  }

  /** One file or folder; a trashed one is gone. */
  async getFile(id: string): Promise<DriveFile | Gone> {
    const file = await this.call<DriveFile>(
      `${DRIVE}/files/${encodeURIComponent(id)}`,
      { ...ALL_DRIVES, fields: "*" },
      true,
    );
    return file !== GONE && file.trashed ? GONE : file;
  }

  /** Every permission on a file, folder or shared drive (by its id). */
  async allPermissions(id: string): Promise<DrivePermission[] | Gone> {
    return this.all<DrivePermission>(
      `${DRIVE}/files/${encodeURIComponent(id)}/permissions`,
      { ...ALL_DRIVES, fields: "nextPageToken,permissions(*)" },
      "permissions",
    );
  }

  /** Where the changes feed starts now. */
  async startPageToken(): Promise<string> {
    const body = await this.call<{ startPageToken: string }>(
      `${DRIVE}/changes/startPageToken`,
      {
        ...ALL_DRIVES,
      },
    );
    return body.startPageToken;
  }

  /** One page of changes since token; the last page carries the token to poll next. */
  async listChanges(token: string): Promise<{
    items: DriveChange[];
    nextCursor?: string;
    newStartPageToken?: string;
  }> {
    const body = await this.call<{
      changes?: DriveChange[];
      nextPageToken?: string;
      newStartPageToken?: string;
    }>(`${DRIVE}/changes`, {
      ...ALL_DRIVES,
      includeItemsFromAllDrives: "true",
      fields: "*",
      pageToken: token,
      ...(this.pageSize ? { pageSize: String(this.pageSize) } : {}),
    });
    return {
      items: body.changes ?? [],
      nextCursor: body.nextPageToken,
      newStartPageToken: body.newStartPageToken,
    };
  }

  /** A Google group, by email or id. */
  async getGroup(key: string): Promise<GoogleGroup | Gone> {
    return this.call<GoogleGroup>(
      `${DIRECTORY}/groups/${encodeURIComponent(key)}`,
      {},
      true,
    );
  }

  /** Every member of the group, its nested groups' members included. */
  async allGroupMembers(key: string): Promise<GroupMember[] | Gone> {
    return this.all<GroupMember>(
      `${DIRECTORY}/groups/${encodeURIComponent(key)}/members`,
      { includeDerivedMembership: "true" },
      "members",
      "maxResults",
    );
  }

  /** Every user of the admin's Workspace account (customer my_customer). */
  async allUsers(): Promise<DirectoryUser[]> {
    const users = await this.all<DirectoryUser>(
      `${DIRECTORY}/users`,
      { customer: "my_customer" },
      "users",
      "maxResults",
    );
    return users === GONE ? [] : users;
  }

  private paged(
    cursor?: string,
    sizeParam = "pageSize",
  ): Record<string, string> {
    const q: Record<string, string> = {};
    if (this.pageSize) q[sizeParam] = String(this.pageSize);
    if (cursor) q.pageToken = cursor;
    return q;
  }

  private async all<T>(
    path: string,
    params: Record<string, string>,
    field: string,
    sizeParam = "pageSize",
  ): Promise<T[] | Gone> {
    const out: T[] = [];
    let cursor: string | undefined;
    do {
      const body = await this.call<Record<string, unknown>>(
        path,
        { ...params, ...this.paged(cursor, sizeParam) },
        true,
      );
      if (body === GONE) return GONE;
      out.push(...((body[field] as T[] | undefined) ?? []));
      cursor = body.nextPageToken as string | undefined;
    } while (cursor);
    return out;
  }

  private call<T>(
    path: string,
    params: Record<string, string>,
    gone: true,
  ): Promise<T | Gone>;
  private call<T>(path: string, params: Record<string, string>): Promise<T>;
  private async call<T>(
    path: string,
    params: Record<string, string>,
    gone = false,
  ): Promise<T | Gone> {
    const query = new URLSearchParams(params).toString();
    const full = query ? `${path}?${query}` : path;
    const res = await this.fetchFn(full, {
      headers: { accept: "application/json" },
    });
    if (res.status === 429) {
      await res.body?.cancel();
      throw RateLimited.fromResponse(res, DEFAULT_RETRY_SECONDS, this.now());
    }
    if (gone && res.status === 404) {
      await res.body?.cancel();
      return GONE;
    }
    if (res.status === 401 || res.status === 403) {
      const err = parseError(await res.text().catch(() => ""));
      if (res.status === 403 && err.reasons.some((r) => RATE_REASONS.has(r))) {
        throw RateLimited.fromResponse(res, DEFAULT_RETRY_SECONDS, this.now());
      }
      throw new DriveAuthError(path, res.status, err.message);
    }
    if (!res.ok) {
      const text = await res.text().catch(() => "");
      throw new Error(`drive ${path}: HTTP ${res.status} ${text}`.trim());
    }
    return (await res.json()) as T;
  }
}

function parseError(text: string): { message?: string; reasons: string[] } {
  try {
    const e = (JSON.parse(text) as GoogleError).error;
    return {
      message: typeof e?.message === "string" ? e.message : undefined,
      reasons: (e?.errors ?? []).flatMap((x) =>
        typeof x.reason === "string" ? [x.reason] : [],
      ),
    };
  } catch {
    return { message: text || undefined, reasons: [] };
  }
}
