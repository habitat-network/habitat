// An in-memory GitHub for tests: the REST endpoints the connector calls, as
// a GitHub App installation token sees them, with GitHub's response shapes,
// Link-header pagination and errors, an admin API to change the account,
// and the webhook deliveries each change would send to the App.
//
// It is a `(req: Request) => Promise<Response>` handler and nothing else,
// so a test can call it in process and an e2e bed can wrap it in a server.
// Requests carry the installation token as pear's credential proxy adds it:
// `Authorization: Bearer <token>`.
//
// What it models, as GitHub documents it:
// - One installation, on one account (an organization by default), seeing
//   the repositories installed on it. A repository not installed is 404,
//   unless it is public (anyone can read a public repository).
// - Issues and pull requests share a repository's numbers; the issues list
//   has pull requests too, each with a `pull_request` key. Lists are oldest
//   first here (the connector asks for sort=created&direction=asc).
// - Issue comments belong to an issue or a pull request (`issue_url`).
// - Collaborators with affiliation=direct are the ones added to the
//   repository itself. Organization members with role=admin are its owners.
// - A team's members include its child teams' (no nesting modelled).
// - `per_page` (default 30, max 100) and `page`, with a Link header naming
//   the next page while there is one.
// - A user's email is in GET /user/{id} only if they made it public.

import type {
  GitHubAccount,
  GitHubComment,
  GitHubIssue,
  GitHubPull,
  GitHubRepo,
  GitHubTeam,
} from "../source.ts";

export interface FakeGitHubOptions {
  token?: string;
  /** The installation's account; an organization unless `accountType` is User. */
  account?: string;
  accountType?: "Organization" | "User";
}

/** A webhook delivery: its X-GitHub-Event header and its JSON body. */
export interface Delivery {
  event: string;
  payload: Record<string, unknown>;
}

/** The next `count` matching requests fail. */
export interface Fault {
  count: number;
  /** Only requests whose path starts with this; every request when unset. */
  path?: string;
  /** 429 sends Retry-After; "ratelimit" is GitHub's 403 with x-ratelimit-remaining: 0. */
  status: number | "ratelimit";
  retryAfter?: number;
}

interface FakeUser {
  id: number;
  login: string;
  email?: string;
  type: "User" | "Bot";
}

interface FakeRepo {
  id: number;
  name: string;
  private: boolean;
  archived: boolean;
  installed: boolean;
  collaborators: Set<number>;
  /** Issues and pulls by number. */
  issues: Map<number, { issue: GitHubIssue; pull?: GitHubPull }>;
  comments: Map<number, GitHubComment>;
  nextNumber: number;
}

interface FakeTeam {
  id: number;
  slug: string;
  name: string;
  members: Set<number>;
  repos: Set<number>;
}

const API = "https://api.github.com";
const DEFAULT_PER_PAGE = 30;
const MAX_PER_PAGE = 100;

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

const notFound = () =>
  json(404, {
    message: "Not Found",
    documentation_url: "https://docs.github.com/rest",
  });

export class FakeGitHub {
  readonly token: string;
  readonly account:
    | (FakeUser & { type: "User" })
    | { id: number; login: string; type: "Organization" };
  /** The organization's base permission: read, write, admin or none. */
  defaultRepositoryPermission = "none";
  readonly users = new Map<number, FakeUser>();
  /** Organization members: user id → role. */
  readonly orgMembers = new Map<number, "admin" | "member">();
  readonly repos = new Map<number, FakeRepo>();
  readonly teams = new Map<number, FakeTeam>();
  private readonly faults: Fault[] = [];
  private deliveries: Delivery[] = [];
  private nextId = 1000;
  private clock = Date.parse("2026-01-01T00:00:00Z");

  constructor(opts: FakeGitHubOptions = {}) {
    this.token = opts.token ?? "ghs_fake_installation_token";
    const login = opts.account ?? "acme";
    if (opts.accountType === "User") {
      const user: FakeUser & { type: "User" } = {
        id: this.id(),
        login,
        type: "User",
      };
      this.users.set(user.id, user);
      this.account = user;
    } else {
      this.account = { id: this.id(), login, type: "Organization" };
    }
  }

  // ---- admin -------------------------------------------------------------

  /** Adds a user; with `member`, to the organization too. Returns the id. */
  addUser(u: {
    login: string;
    email?: string;
    member?: "admin" | "member";
    bot?: boolean;
  }): number {
    const user: FakeUser = {
      id: this.id(),
      login: u.login,
      email: u.email,
      type: u.bot ? "Bot" : "User",
    };
    this.users.set(user.id, user);
    if (u.member) this.setOrgMember(user.id, u.member);
    return user.id;
  }

  setOrgMember(user: number, role: "admin" | "member" | undefined): void {
    if (role) this.orgMembers.set(user, role);
    else this.orgMembers.delete(user);
    this.emit("organization", {
      action: role ? "member_added" : "member_removed",
      membership: { role, user: this.accountView(user) },
    });
  }

  addRepo(r: {
    name: string;
    private?: boolean;
    installed?: boolean;
    collaborators?: number[];
  }): number {
    const repo: FakeRepo = {
      id: this.id(),
      name: r.name,
      private: r.private ?? true,
      archived: false,
      installed: r.installed ?? true,
      collaborators: new Set(r.collaborators ?? []),
      issues: new Map(),
      comments: new Map(),
      nextNumber: 1,
    };
    this.repos.set(repo.id, repo);
    this.emit("repository", {
      action: "created",
      repository: this.repoView(repo),
    });
    if (repo.installed) {
      this.emit("installation_repositories", {
        action: "added",
        repositories_added: [{ id: repo.id }],
        repositories_removed: [],
      });
    }
    return repo.id;
  }

  setInstalled(repo: number, installed: boolean): void {
    const r = this.repo(repo);
    r.installed = installed;
    this.emit("installation_repositories", {
      action: installed ? "added" : "removed",
      repositories_added: installed ? [{ id: repo }] : [],
      repositories_removed: installed ? [] : [{ id: repo }],
    });
  }

  setPrivate(repo: number, priv: boolean): void {
    const r = this.repo(repo);
    r.private = priv;
    this.emit("repository", {
      action: priv ? "privatized" : "publicized",
      repository: this.repoView(r),
    });
  }

  deleteRepo(repo: number): void {
    const r = this.repo(repo);
    this.repos.delete(repo);
    for (const t of this.teams.values()) t.repos.delete(repo);
    this.emit("repository", {
      action: "deleted",
      repository: this.repoView(r),
    });
  }

  setCollaborator(repo: number, user: number, on: boolean): void {
    const r = this.repo(repo);
    if (on) r.collaborators.add(user);
    else r.collaborators.delete(user);
    this.emit("member", {
      action: on ? "added" : "removed",
      member: this.accountView(user),
      repository: this.repoView(r),
    });
  }

  /** Opens an issue, or with `pull` a pull request. Returns its number. */
  open(repo: number, user: number, title: string, pull = false): number {
    const r = this.repo(repo);
    const number = r.nextNumber++;
    const at = this.now();
    const base = `${API}/repos/${this.account.login}/${r.name}`;
    const issue: GitHubIssue = {
      id: this.id(),
      number,
      title,
      state: "open",
      user: this.accountView(user),
      body: `${title} body`,
      comments: 0,
      created_at: at,
      updated_at: at,
      url: `${base}/issues/${number}`,
      repository_url: base,
    };
    if (pull) issue.pull_request = { url: `${base}/pulls/${number}` };
    const entry: { issue: GitHubIssue; pull?: GitHubPull } = { issue };
    if (pull) {
      entry.pull = {
        id: this.id(),
        number,
        title,
        state: "open",
        user: this.accountView(user),
        body: `${title} body`,
        created_at: at,
        updated_at: at,
        merged: false,
        url: `${base}/pulls/${number}`,
      };
    }
    r.issues.set(number, entry);
    this.emitItem(r, number, "opened");
    return number;
  }

  /** Changes an issue's or pull request's title. */
  retitle(repo: number, number: number, title: string): void {
    const r = this.repo(repo);
    const e = this.entry(r, number);
    e.issue.title = title;
    e.issue.updated_at = this.now();
    if (e.pull)
      Object.assign(e.pull, { title, updated_at: e.issue.updated_at });
    this.emitItem(r, number, "edited");
  }

  /** Deletes an issue (GitHub lets an admin delete issues, never pull requests). */
  deleteIssue(repo: number, number: number): void {
    const r = this.repo(repo);
    const e = this.entry(r, number);
    if (e.pull)
      throw new Error("fake github: a pull request cannot be deleted");
    r.issues.delete(number);
    for (const [id, c] of r.comments)
      if (c.issue_url === e.issue.url) r.comments.delete(id);
    this.emit("issues", {
      action: "deleted",
      issue: e.issue,
      repository: this.repoView(r),
    });
  }

  /** Comments on an issue or pull request. Returns the comment's id. */
  comment(repo: number, number: number, user: number, body: string): number {
    const r = this.repo(repo);
    const e = this.entry(r, number);
    const at = this.now();
    const c: GitHubComment = {
      id: this.id(),
      issue_url: e.issue.url as string,
      body,
      user: this.accountView(user),
      created_at: at,
      updated_at: at,
    };
    r.comments.set(c.id, c);
    e.issue.comments = (e.issue.comments as number) + 1;
    this.emit("issue_comment", {
      action: "created",
      comment: c,
      issue: e.issue,
      repository: this.repoView(r),
    });
    return c.id;
  }

  deleteComment(repo: number, id: number): void {
    const r = this.repo(repo);
    const c = r.comments.get(id);
    if (!c) throw new Error(`fake github: no comment ${id}`);
    r.comments.delete(id);
    const e = [...r.issues.values()].find((x) => x.issue.url === c.issue_url)!;
    e.issue.comments = (e.issue.comments as number) - 1;
    this.emit("issue_comment", {
      action: "deleted",
      comment: c,
      issue: e.issue,
      repository: this.repoView(r),
    });
  }

  addTeam(t: { name: string; members?: number[]; repos?: number[] }): number {
    const team: FakeTeam = {
      id: this.id(),
      slug: t.name.toLowerCase().replace(/[^a-z0-9]+/g, "-"),
      name: t.name,
      members: new Set(t.members ?? []),
      repos: new Set(t.repos ?? []),
    };
    this.teams.set(team.id, team);
    this.emit("team", { action: "created", team: this.teamView(team) });
    for (const repo of team.repos) {
      this.emit("team_add", {
        team: this.teamView(team),
        repository: this.repoView(this.repo(repo)),
      });
    }
    return team.id;
  }

  deleteTeam(team: number): void {
    const t = this.team(team);
    this.teams.delete(team);
    this.emit("team", { action: "deleted", team: this.teamView(t) });
  }

  setTeamMember(team: number, user: number, on: boolean): void {
    const t = this.team(team);
    if (on) t.members.add(user);
    else t.members.delete(user);
    this.emit("membership", {
      action: on ? "added" : "removed",
      scope: "team",
      member: this.accountView(user),
      team: this.teamView(t),
    });
  }

  setTeamRepo(team: number, repo: number, on: boolean): void {
    const t = this.team(team);
    if (on) t.repos.add(repo);
    else t.repos.delete(repo);
    this.emit("team", {
      action: on ? "added_to_repository" : "removed_from_repository",
      team: this.teamView(t),
      repository: this.repoView(this.repo(repo)),
    });
  }

  setDefaultPermission(permission: string): void {
    this.defaultRepositoryPermission = permission;
    // GitHub sends no webhook for a base permission change: the next sync
    // picks it up.
  }

  /** The next `fault.count` matching requests fail. */
  fail(fault: Fault): void {
    this.faults.push({ ...fault });
  }

  /** The webhook deliveries since the last call, oldest first. */
  takeDeliveries(): Delivery[] {
    const out = this.deliveries;
    this.deliveries = [];
    return out;
  }

  /** Whether a user can read the repository on GitHub. */
  canRead(repo: number, user: number): boolean {
    const r = this.repo(repo);
    if (!r.private) return true;
    if (this.account.type === "User")
      return user === this.account.id || r.collaborators.has(user);
    if (this.orgMembers.get(user) === "admin" || r.collaborators.has(user))
      return true;
    if (
      this.orgMembers.has(user) &&
      this.defaultRepositoryPermission !== "none"
    )
      return true;
    return [...this.teams.values()].some(
      (t) => t.repos.has(repo) && t.members.has(user),
    );
  }

  // ---- REST --------------------------------------------------------------

  handle = async (req: Request): Promise<Response> => {
    if (req.headers.get("authorization") !== `Bearer ${this.token}`) {
      return json(401, { message: "Bad credentials" });
    }
    const url = new URL(req.url);
    const path = url.pathname;
    const fault = this.faults.find(
      (f) => f.count > 0 && (!f.path || path.startsWith(f.path)),
    );
    if (fault) {
      fault.count--;
      if (fault.status === "ratelimit") {
        return json(
          403,
          { message: "API rate limit exceeded" },
          {
            "x-ratelimit-remaining": "0",
            "x-ratelimit-reset": String(
              Math.floor(Date.now() / 1000) + (fault.retryAfter ?? 1),
            ),
          },
        );
      }
      const headers: Record<string, string> =
        fault.status === 429
          ? { "retry-after": String(fault.retryAfter ?? 1) }
          : {};
      return json(fault.status, { message: "fault" }, headers);
    }
    if (req.method !== "GET") return notFound();
    return this.route(path, url) ?? notFound();
  };

  private route(path: string, url: URL): Response | undefined {
    let m: RegExpExecArray | null;
    if (path === "/installation/repositories") {
      const repos = [...this.repos.values()].filter((r) => r.installed);
      return this.paginate(
        url,
        repos.map((r) => this.repoView(r)),
        (items) => ({
          total_count: repos.length,
          repositories: items,
        }),
      );
    }
    if ((m = /^\/repositories\/(\d+)(\/.*)?$/.exec(path))) {
      const r = this.repos.get(Number(m[1]));
      if (!r || (!r.installed && r.private)) return notFound();
      return this.repoRoute(r, m[2] ?? "", url);
    }
    if ((m = /^\/orgs\/([^/]+)(\/members|\/teams)?$/.exec(path))) {
      if (this.account.type !== "Organization" || m[1] !== this.account.login)
        return notFound();
      if (!m[2]) {
        return json(200, {
          id: this.account.id,
          login: this.account.login,
          type: "Organization",
          default_repository_permission: this.defaultRepositoryPermission,
        });
      }
      if (m[2] === "/members") {
        const role = url.searchParams.get("role") ?? "all";
        const ids = [...this.orgMembers]
          .filter(([, r]) => role === "all" || r === role)
          .map(([id]) => id);
        return this.paginate(
          url,
          ids.map((id) => this.accountView(id)),
        );
      }
      return this.paginate(
        url,
        [...this.teams.values()].map((t) => this.teamView(t)),
      );
    }
    if ((m = /^\/organizations\/(\d+)\/team\/(\d+)(\/members)?$/.exec(path))) {
      if (Number(m[1]) !== this.account.id) return notFound();
      const t = this.teams.get(Number(m[2]));
      if (!t) return notFound();
      if (!m[3]) return json(200, this.teamView(t));
      return this.paginate(
        url,
        [...t.members].map((id) => this.accountView(id)),
      );
    }
    if ((m = /^\/user\/(\d+)$/.exec(path))) {
      const u = this.users.get(Number(m[1]));
      if (!u) return notFound();
      return json(200, { ...this.accountView(u.id), email: u.email ?? null });
    }
    return undefined;
  }

  private repoRoute(r: FakeRepo, rest: string, url: URL): Response | undefined {
    let m: RegExpExecArray | null;
    if (rest === "") return json(200, this.repoView(r));
    const entries = [...r.issues.values()].sort(
      (a, b) => a.issue.number - b.issue.number,
    );
    if (rest === "/issues")
      return this.paginate(
        url,
        entries.map((e) => e.issue),
      );
    if (rest === "/pulls") {
      return this.paginate(
        url,
        entries.flatMap((e) => (e.pull ? [e.pull] : [])),
      );
    }
    if (rest === "/issues/comments") {
      return this.paginate(
        url,
        [...r.comments.values()].sort((a, b) => a.id - b.id),
      );
    }
    if ((m = /^\/issues\/comments\/(\d+)$/.exec(rest))) {
      const c = r.comments.get(Number(m[1]));
      return c ? json(200, c) : notFound();
    }
    if ((m = /^\/issues\/(\d+)$/.exec(rest))) {
      const e = r.issues.get(Number(m[1]));
      return e ? json(200, e.issue) : notFound();
    }
    if ((m = /^\/pulls\/(\d+)$/.exec(rest))) {
      const e = r.issues.get(Number(m[1]));
      return e?.pull ? json(200, e.pull) : notFound();
    }
    if (rest === "/collaborators") {
      return this.paginate(
        url,
        [...r.collaborators].map((id) => this.accountView(id)),
      );
    }
    if (rest === "/teams") {
      if (this.account.type !== "Organization") return this.paginate(url, []);
      const teams = [...this.teams.values()].filter((t) => t.repos.has(r.id));
      return this.paginate(
        url,
        teams.map((t) => this.teamView(t)),
      );
    }
    return undefined;
  }

  private paginate<T>(
    url: URL,
    items: T[],
    wrap?: (items: T[]) => unknown,
  ): Response {
    const perPage = Math.min(
      Number(url.searchParams.get("per_page")) || DEFAULT_PER_PAGE,
      MAX_PER_PAGE,
    );
    const page = Math.max(1, Number(url.searchParams.get("page")) || 1);
    const slice = items.slice((page - 1) * perPage, page * perPage);
    const headers: Record<string, string> = {};
    if (page * perPage < items.length) {
      const next = new URL(`${API}${url.pathname}${url.search}`);
      next.searchParams.set("page", String(page + 1));
      headers.link = `<${next}>; rel="next"`;
    }
    return json(200, wrap ? wrap(slice) : slice, headers);
  }

  // ---- views -------------------------------------------------------------

  private accountView(id: number): GitHubAccount {
    const u = this.users.get(id);
    if (!u) throw new Error(`fake github: no user ${id}`);
    return { id: u.id, login: u.login, type: u.type, node_id: `U_${u.id}` };
  }

  private repoView(r: FakeRepo): GitHubRepo {
    return {
      id: r.id,
      name: r.name,
      full_name: `${this.account.login}/${r.name}`,
      private: r.private,
      visibility: r.private ? "private" : "public",
      archived: r.archived,
      owner: {
        id: this.account.id,
        login: this.account.login,
        type: this.account.type,
      },
      html_url: `https://github.com/${this.account.login}/${r.name}`,
    };
  }

  private teamView(t: FakeTeam): GitHubTeam {
    return {
      id: t.id,
      slug: t.slug,
      name: t.name,
      privacy: "closed",
      parent: null,
    };
  }

  // ---- helpers -----------------------------------------------------------

  private emitItem(r: FakeRepo, number: number, action: string): void {
    const e = this.entry(r, number);
    if (e.pull)
      this.emit("pull_request", {
        action,
        number,
        pull_request: e.pull,
        repository: this.repoView(r),
      });
    else
      this.emit("issues", {
        action,
        issue: e.issue,
        repository: this.repoView(r),
      });
  }

  private emit(event: string, payload: Record<string, unknown>): void {
    const installation = { id: 1 };
    const sender = { login: "admin", id: 1 };
    this.deliveries.push({
      event,
      payload: structuredClone({ ...payload, installation, sender }),
    });
  }

  private id(): number {
    return this.nextId++;
  }

  private now(): string {
    this.clock += 1000;
    return new Date(this.clock).toISOString().replace(/\.\d+Z$/, "Z");
  }

  private repo(id: number): FakeRepo {
    const r = this.repos.get(id);
    if (!r) throw new Error(`fake github: no repository ${id}`);
    return r;
  }

  private team(id: number): FakeTeam {
    const t = this.teams.get(id);
    if (!t) throw new Error(`fake github: no team ${id}`);
    return t;
  }

  private entry(
    r: FakeRepo,
    number: number,
  ): { issue: GitHubIssue; pull?: GitHubPull } {
    const e = r.issues.get(number);
    if (!e)
      throw new Error(`fake github: no issue or pull ${number} in ${r.name}`);
    return e;
  }
}
