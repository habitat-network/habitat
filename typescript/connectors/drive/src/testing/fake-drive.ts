// An in-memory Google Drive and Directory API for tests: the endpoints the
// connector calls, as one Workspace admin's OAuth token sees them, with
// Google's response shapes, pageToken pagination and errors, an admin API
// to change the domain, and the changes feed each change adds to.
//
// It is a `(req: Request) => Promise<Response>` handler and nothing else,
// so a test can call it in process and an e2e bed can wrap it in a server.
// Requests carry the token as pear's credential proxy adds it:
// `Authorization: Bearer <token>`.
//
// What it models, as Google documents it:
// - One domain of users and Google groups (groups hold users and other
//   groups; members?includeDerivedMembership=true flattens them).
// - Files and folders in the admin's My Drive, in other users' drives, or
//   in shared drives. Each has one parent (a folder or its shared drive) or
//   none. Sharing is inherited: an item's permissions are its own plus its
//   ancestors', and a shared drive's members', each grantee with one
//   permission id wherever it appears. A limited-access folder
//   (inheritedPermissionsDisabled) inherits nothing; in a shared drive, its
//   organizers keep access.
// - The admin sees what they own, what is shared with them (directly or
//   through a group) and what is in a shared drive they are a member of;
//   files.list with corpora=allDrives lists exactly that. Anything else is
//   404, as is a trashed item for files.list (files.get shows it trashed).
// - The changes feed has an entry for every item whose metadata changed,
//   its descendants' included when its sharing or place changed; an item
//   the admin can no longer see comes back `removed`.
// - pageSize (files, drives, changes, permissions) and maxResults (group
//   members), with nextPageToken while there are more.

import type {
  DirectoryUser,
  DriveChange,
  DriveFile,
  DrivePermission,
  GoogleGroup,
  GroupMember,
  SharedDrive,
} from "../source.ts";

// The folder MIME type, as source.ts has it (imported there with the SDK,
// which this file must not load: the e2e bed runs it bare).
const FOLDER_MIME = "application/vnd.google-apps.folder";

export interface FakeDriveOptions {
  token?: string;
  domain?: string;
  /** The admin's local part; the admin is <admin>@<domain>. */
  admin?: string;
}

/** The next `count` matching requests fail. */
export interface Fault {
  count: number;
  /** Only requests whose path starts with this; every request when unset. */
  path?: string;
  /** 429 sends Retry-After; "ratelimit" is Google's 403 userRateLimitExceeded. */
  status: number | "ratelimit";
}

/** Who a permission is for. */
export type Grantee =
  | { type: "user" | "group"; email: string }
  | { type: "domain"; domain: string }
  | { type: "anyone" };

export interface FakeItem {
  id: string;
  name: string;
  folder: boolean;
  owner: string;
  parent?: string;
  driveId?: string;
  trashed: boolean;
  deleted: boolean;
  /** A limited-access folder: it inherits nothing from its folder or shared drive. */
  limited: boolean;
  /** Its own permissions, by grantee key → role. */
  shares: Map<string, { grantee: Grantee; role: string }>;
  modifiedTime: string;
}

interface FakeSharedDrive {
  id: string;
  name: string;
  deleted: boolean;
  members: Map<string, { grantee: Grantee; role: string }>;
}

interface FakeGroup {
  id: string;
  email: string;
  name: string;
  /** Member emails: users or groups. */
  members: Set<string>;
}

const DEFAULT_PAGE = 100;

function json(
  status: number,
  body: unknown,
  headers: Record<string, string> = {},
): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "content-type": "application/json", ...headers },
  });
}

function googleError(
  status: number,
  message: string,
  reason: string,
): Response {
  return json(status, {
    error: { code: status, message, errors: [{ reason, message }] },
  });
}

const notFound = (what = "File") =>
  googleError(404, `${what} not found.`, "notFound");

const granteeKey = (g: Grantee) =>
  g.type === "domain"
    ? `domain:${g.domain}`
    : g.type === "anyone"
      ? "anyone"
      : `${g.type}:${g.email}`;

export class FakeDrive {
  readonly token: string;
  readonly domain: string;
  readonly admin: string;
  readonly users = new Set<string>();
  readonly groups = new Map<string, FakeGroup>();
  readonly items = new Map<string, FakeItem>();
  readonly drives = new Map<string, FakeSharedDrive>();
  /** The changes feed: item or shared drive ids, oldest first. */
  private readonly changes: { kind: "file" | "drive"; id: string }[] = [];
  private readonly permissionIds = new Map<string, string>();
  private readonly faults: Fault[] = [];
  private seq = 0;
  private clock = Date.UTC(2026, 11, 1);

  constructor(opts: FakeDriveOptions = {}) {
    this.token = opts.token ?? "ya29.fake-drive-token";
    this.domain = opts.domain ?? "example.com";
    this.admin = `${opts.admin ?? "admin"}@${this.domain}`;
    this.users.add(this.admin);
  }

  // ---- admin API -------------------------------------------------------

  /** A user in the domain; returns their email. */
  addUser(local: string): string {
    const email = `${local}@${this.domain}`.toLowerCase();
    this.users.add(email);
    return email;
  }

  /** A Google group of users and groups (by email); returns its email. */
  addGroup(g: { local: string; name?: string; members?: string[] }): string {
    const email = `${g.local}@${this.domain}`.toLowerCase();
    this.groups.set(email, {
      id: `0${this.next()}grp`,
      email,
      name: g.name ?? g.local,
      members: new Set(g.members ?? []),
    });
    return email;
  }

  setGroupMember(group: string, member: string, on: boolean): void {
    const g = this.group(group);
    if (on) g.members.add(member);
    else g.members.delete(member);
    // No item's metadata changes: the changes feed says nothing.
  }

  deleteGroup(group: string): void {
    this.group(group);
    this.groups.delete(group);
  }

  /** A shared drive the admin is a member of unless `members` says otherwise. */
  addSharedDrive(d: { name: string; members?: Grantee[] }): string {
    const id = `0A${this.next()}`;
    const members = new Map<string, { grantee: Grantee; role: string }>();
    for (const g of d.members ?? [{ type: "user", email: this.admin }]) {
      members.set(granteeKey(g), { grantee: g, role: "organizer" });
    }
    this.drives.set(id, { id, name: d.name, deleted: false, members });
    this.changes.push({ kind: "drive", id });
    return id;
  }

  setDriveMember(drive: string, grantee: Grantee, on: boolean): void {
    const d = this.drive(drive);
    if (on) d.members.set(granteeKey(grantee), { grantee, role: "writer" });
    else d.members.delete(granteeKey(grantee));
    this.changes.push({ kind: "drive", id: drive });
    for (const item of this.items.values())
      if (item.driveId === drive) this.touch(item.id, false);
  }

  /** A folder or file; in `parent` (a folder or a shared drive) if given. */
  addItem(i: {
    name: string;
    folder?: boolean;
    parent?: string;
    owner?: string;
    shares?: Grantee[];
    limited?: boolean;
  }): string {
    const id = `1${i.folder ? "f" : "d"}${this.next()}`;
    const parent = i.parent;
    const driveId = parent
      ? this.drives.has(parent)
        ? parent
        : this.items.get(parent)?.driveId
      : undefined;
    if (parent && !this.drives.has(parent)) this.item(parent);
    const item: FakeItem = {
      id,
      name: i.name,
      folder: !!i.folder,
      owner: i.owner ?? this.admin,
      parent,
      driveId,
      trashed: false,
      deleted: false,
      limited: !!i.limited,
      shares: new Map(),
      modifiedTime: this.now(),
    };
    for (const g of i.shares ?? [])
      item.shares.set(granteeKey(g), { grantee: g, role: "reader" });
    this.items.set(id, item);
    this.changes.push({ kind: "file", id });
    return id;
  }

  rename(id: string, name: string): void {
    this.item(id).name = name;
    this.touch(id, false);
  }

  share(id: string, grantee: Grantee, on: boolean): void {
    const item = this.item(id);
    if (on) item.shares.set(granteeKey(grantee), { grantee, role: "reader" });
    else item.shares.delete(granteeKey(grantee));
    this.touch(id, true);
  }

  move(id: string, parent: string | undefined): void {
    const item = this.item(id);
    item.parent = parent;
    item.driveId = parent
      ? this.drives.has(parent)
        ? parent
        : this.items.get(parent)?.driveId
      : undefined;
    this.touch(id, true);
  }

  trash(id: string): void {
    this.item(id).trashed = true;
    this.touch(id, true);
  }

  delete(id: string): void {
    this.item(id).deleted = true;
    this.touch(id, true);
  }

  fail(fault: Fault): void {
    this.faults.push({ ...fault });
  }

  // ---- what Google decides ---------------------------------------------

  /** An item's permissions: its own, its ancestors' and its shared drive's members'. */
  effectiveShares(
    item: FakeItem,
  ): Map<string, { grantee: Grantee; role: string }> {
    const out = new Map<string, { grantee: Grantee; role: string }>();
    out.set(`user:${item.owner}`, {
      grantee: { type: "user", email: item.owner },
      role: "owner",
    });
    const seen = new Set<string>();
    let limited = false;
    for (let cur: FakeItem | undefined = item; cur && !seen.has(cur.id);) {
      seen.add(cur.id);
      for (const [k, v] of cur.shares) if (!out.has(k)) out.set(k, v);
      if (cur.limited) {
        limited = true;
        break;
      }
      cur = cur.parent ? this.items.get(cur.parent) : undefined;
    }
    const drive = item.driveId ? this.drives.get(item.driveId) : undefined;
    if (drive && limited) {
      // Only the drive's organizers keep access to a limited-access folder.
      out.delete(`user:${item.owner}`);
      for (const [k, v] of drive.members)
        if (v.role === "organizer" && !out.has(k)) out.set(k, v);
    } else if (drive) {
      // A shared drive's items have no owner permission: the drive owns them.
      out.delete(`user:${item.owner}`);
      for (const [k, v] of drive.members) if (!out.has(k)) out.set(k, v);
    }
    return out;
  }

  /** The users a group holds, nested groups' included. */
  groupUsers(group: string, seen = new Set<string>()): Set<string> {
    const out = new Set<string>();
    const g = this.groups.get(group);
    if (!g || seen.has(group)) return out;
    seen.add(group);
    for (const m of g.members) {
      if (this.groups.has(m))
        for (const u of this.groupUsers(m, seen)) out.add(u);
      else out.add(m);
    }
    return out;
  }

  private granted(
    shares: Map<string, { grantee: Grantee }>,
    email: string,
  ): boolean {
    for (const { grantee: g } of shares.values()) {
      if (g.type === "anyone") return true;
      if (g.type === "domain" && email.endsWith(`@${g.domain}`)) return true;
      if (g.type === "user" && g.email === email) return true;
      if (g.type === "group" && this.groupUsers(g.email).has(email))
        return true;
    }
    return false;
  }

  /** Whether the item, or a folder it is in, is trashed (or deleted): Drive trashes a folder's contents with it. */
  private inTrash(item: FakeItem, flag: "trashed" | "deleted"): boolean {
    const seen = new Set<string>();
    for (let cur: FakeItem | undefined = item; cur && !seen.has(cur.id);) {
      if (cur[flag]) return true;
      seen.add(cur.id);
      cur = cur.parent ? this.items.get(cur.parent) : undefined;
    }
    return false;
  }

  /** Whether the user (an email in the domain) can read the item on Drive. */
  canRead(id: string, email: string): boolean {
    const item = this.items.get(id);
    if (!item || this.inTrash(item, "deleted") || this.inTrash(item, "trashed"))
      return false;
    return this.granted(this.effectiveShares(item), email);
  }

  /** Whether the user can read the shared drive's own metadata: its members can. */
  canReadDrive(id: string, email: string): boolean {
    const d = this.drives.get(id);
    return !!d && !d.deleted && this.granted(d.members, email);
  }

  /** What the admin sees: owned, shared with them, or in a shared drive of theirs. Not through a domain or anyone share. */
  visible(id: string): boolean {
    const item = this.items.get(id);
    if (!item || this.inTrash(item, "deleted")) return false;
    const direct = new Map(
      [...this.effectiveShares(item)].filter(
        ([, v]) => v.grantee.type === "user" || v.grantee.type === "group",
      ),
    );
    return this.granted(direct, this.admin);
  }

  /** The items files.list lists: visible and not trashed. */
  listed(): FakeItem[] {
    return [...this.items.values()].filter(
      (i) => !this.inTrash(i, "trashed") && this.visible(i.id),
    );
  }

  /** The shared drives drives.list lists. */
  listedDrives(): FakeSharedDrive[] {
    return [...this.drives.values()].filter((d) =>
      this.canReadDrive(d.id, this.admin),
    );
  }

  // ---- the API ---------------------------------------------------------

  handle = async (req: Request): Promise<Response> => {
    if (req.headers.get("authorization") !== `Bearer ${this.token}`) {
      return googleError(
        401,
        "Request had invalid authentication credentials.",
        "authError",
      );
    }
    const url = new URL(req.url);
    const path = url.pathname;
    const fault = this.faults.find(
      (f) => f.count > 0 && (!f.path || path.startsWith(f.path)),
    );
    if (fault) {
      fault.count--;
      if (fault.status === "ratelimit") {
        return googleError(
          403,
          "User rate limit exceeded.",
          "userRateLimitExceeded",
        );
      }
      return fault.status === 429
        ? json(
            429,
            { error: { code: 429, message: "Too many requests" } },
            { "retry-after": "1" },
          )
        : googleError(fault.status, "fault", "fault");
    }
    if (req.method !== "GET") return notFound();
    return (
      this.route(path, url.searchParams) ??
      googleError(404, "Not Found", "notFound")
    );
  };

  private route(path: string, q: URLSearchParams): Response | undefined {
    let m: RegExpExecArray | null;
    if (path === "/drive/v3/about")
      return json(200, {
        user: { emailAddress: this.admin, kind: "drive#user" },
      });
    if (path === "/drive/v3/drives") {
      return this.paginate(
        q,
        "drives",
        this.listedDrives().map((d) => this.driveView(d)),
      );
    }
    if ((m = /^\/drive\/v3\/drives\/([^/]+)$/.exec(path))) {
      const d = this.drives.get(decodeURIComponent(m[1]!));
      if (!d || !this.canReadDrive(d.id, this.admin))
        return notFound("Shared drive");
      return json(200, this.driveView(d));
    }
    if (path === "/drive/v3/files") {
      const query = q.get("q") ?? "";
      const folders = query.includes(`mimeType = '${FOLDER_MIME}'`);
      const files = query.includes(`mimeType != '${FOLDER_MIME}'`);
      const items = this.listed().filter((i) =>
        folders ? i.folder : files ? !i.folder : true,
      );
      return this.paginate(
        q,
        "files",
        items.map((i) => this.fileView(i)),
      );
    }
    if ((m = /^\/drive\/v3\/files\/([^/]+)$/.exec(path))) {
      const id = decodeURIComponent(m[1]!);
      if (!this.visible(id)) return notFound();
      return json(200, this.fileView(this.items.get(id)!));
    }
    if ((m = /^\/drive\/v3\/files\/([^/]+)\/permissions$/.exec(path))) {
      const id = decodeURIComponent(m[1]!);
      if (this.drives.has(id)) {
        const d = this.drives.get(id)!;
        if (!this.canReadDrive(id, this.admin)) return notFound();
        return this.paginate(
          q,
          "permissions",
          [...d.members.values()].map((s) => this.permissionView(s)),
        );
      }
      if (!this.visible(id)) return notFound();
      const shares = this.effectiveShares(this.items.get(id)!);
      return this.paginate(
        q,
        "permissions",
        [...shares.values()].map((s) => this.permissionView(s)),
      );
    }
    if (path === "/drive/v3/changes/startPageToken") {
      return json(200, {
        kind: "drive#startPageToken",
        startPageToken: String(this.changes.length + 1),
      });
    }
    if (path === "/drive/v3/changes") {
      return this.changesPage(q);
    }
    if (path === "/admin/directory/v1/users") {
      if (q.get("customer") !== "my_customer")
        return googleError(400, "Bad Request", "badRequest");
      const users: DirectoryUser[] = [...this.users].sort().map((email, n) => ({
        kind: "admin#directory#user",
        id: String(100000 + n),
        primaryEmail: email,
        name: { fullName: email.split("@")[0] },
      }));
      return this.paginate(q, "users", users, "maxResults");
    }
    if ((m = /^\/admin\/directory\/v1\/groups\/([^/]+)$/.exec(path))) {
      const g = this.findGroup(decodeURIComponent(m[1]!));
      if (!g) return notFound("Resource");
      return json(200, this.groupView(g));
    }
    if ((m = /^\/admin\/directory\/v1\/groups\/([^/]+)\/members$/.exec(path))) {
      const g = this.findGroup(decodeURIComponent(m[1]!));
      if (!g) return notFound("Resource");
      const members: GroupMember[] =
        q.get("includeDerivedMembership") === "true"
          ? [...this.groupUsers(g.email)]
              .sort()
              .map((email) => ({ email, type: "USER", status: "ACTIVE" }))
          : [...g.members].sort().map((email) => ({
              email,
              type: this.groups.has(email) ? "GROUP" : "USER",
              status: "ACTIVE",
            }));
      return this.paginate(q, "members", members, "maxResults");
    }
    return undefined;
  }

  private changesPage(q: URLSearchParams): Response {
    const start = Number(q.get("pageToken"));
    if (!Number.isInteger(start) || start < 1)
      return googleError(400, "Invalid pageToken", "invalid");
    const size = Math.min(Number(q.get("pageSize")) || DEFAULT_PAGE, 1000);
    const end = Math.min(start - 1 + size, this.changes.length);
    const entries: DriveChange[] = [];
    for (const c of this.changes.slice(start - 1, end)) {
      if (c.kind === "drive") {
        const d = this.drives.get(c.id)!;
        const visible = this.canReadDrive(c.id, this.admin);
        entries.push({
          changeType: "drive",
          driveId: c.id,
          removed: !visible,
          ...(visible ? { drive: this.driveView(d) } : {}),
        });
        continue;
      }
      const visible = this.visible(c.id);
      entries.push({
        changeType: "file",
        fileId: c.id,
        removed: !visible,
        ...(visible ? { file: this.fileView(this.items.get(c.id)!) } : {}),
      });
    }
    return json(200, {
      kind: "drive#changeList",
      changes: entries,
      ...(end < this.changes.length
        ? { nextPageToken: String(end + 1) }
        : { newStartPageToken: String(this.changes.length + 1) }),
    });
  }

  private paginate<T>(
    q: URLSearchParams,
    field: string,
    all: T[],
    sizeParam = "pageSize",
  ): Response {
    const size = Math.min(Number(q.get(sizeParam)) || DEFAULT_PAGE, 1000);
    const start = Number(q.get("pageToken") ?? "0") || 0;
    const page = all.slice(start, start + size);
    const next = start + size < all.length ? String(start + size) : undefined;
    return json(200, {
      [field]: page,
      ...(next ? { nextPageToken: next } : {}),
    });
  }

  private permissionId(g: Grantee): string {
    const key = granteeKey(g);
    let id = this.permissionIds.get(key);
    if (!id) {
      id =
        g.type === "anyone"
          ? "anyoneWithLink"
          : `${10000000 + this.permissionIds.size}${g.type === "domain" ? "k" : ""}`;
      this.permissionIds.set(key, id);
    }
    return id;
  }

  private permissionView(s: {
    grantee: Grantee;
    role: string;
  }): DrivePermission {
    const g = s.grantee;
    return {
      kind: "drive#permission",
      id: this.permissionId(g),
      type: g.type,
      role: s.role,
      ...(g.type === "user" || g.type === "group"
        ? { emailAddress: g.email }
        : {}),
      ...(g.type === "domain" ? { domain: g.domain } : {}),
    };
  }

  private fileView(i: FakeItem): DriveFile {
    return {
      kind: "drive#file",
      id: i.id,
      name: i.name,
      mimeType: i.folder ? FOLDER_MIME : "application/vnd.google-apps.document",
      ...(i.parent ? { parents: [i.parent] } : {}),
      ...(i.driveId ? { driveId: i.driveId } : {}),
      trashed: this.inTrash(i, "trashed"),
      ...(i.limited ? { inheritedPermissionsDisabled: true } : {}),
      modifiedTime: i.modifiedTime,
      owners: i.driveId
        ? undefined
        : [{ emailAddress: i.owner, kind: "drive#user" }],
      permissionIds: [...this.effectiveShares(i).values()]
        .map((s) => this.permissionId(s.grantee))
        .sort(),
      webViewLink: `https://docs.google.com/${i.folder ? "drive/folders" : "document/d"}/${i.id}`,
    };
  }

  private driveView(d: FakeSharedDrive): SharedDrive {
    return { kind: "drive#drive", id: d.id, name: d.name };
  }

  private groupView(g: FakeGroup): GoogleGroup {
    return {
      kind: "admin#directory#group",
      id: g.id,
      email: g.email,
      name: g.name,
    };
  }

  private findGroup(key: string): FakeGroup | undefined {
    const k = key.toLowerCase();
    return (
      this.groups.get(k) ?? [...this.groups.values()].find((g) => g.id === key)
    );
  }

  /** Adds a change for the item, and its descendants' when `deep`. */
  private touch(id: string, deep: boolean): void {
    const item = this.items.get(id)!;
    item.modifiedTime = this.now();
    this.changes.push({ kind: "file", id });
    if (!deep) return;
    for (const child of this.items.values()) {
      if (child.parent === id) this.touch(child.id, true);
    }
  }

  private next(): number {
    return ++this.seq;
  }

  private now(): string {
    this.clock += 1000;
    return new Date(this.clock).toISOString();
  }

  private item(id: string): FakeItem {
    const i = this.items.get(id);
    if (!i || i.deleted) throw new Error(`fake drive: no item ${id}`);
    return i;
  }

  private drive(id: string): FakeSharedDrive {
    const d = this.drives.get(id);
    if (!d) throw new Error(`fake drive: no shared drive ${id}`);
    return d;
  }

  private group(email: string): FakeGroup {
    const g = this.groups.get(email);
    if (!g) throw new Error(`fake drive: no group ${email}`);
    return g;
  }
}
