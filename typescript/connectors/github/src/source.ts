// A client for GitHub's REST API (https://docs.github.com/rest), over a
// SourceFetch: a path on the connection's host (api.github.com), with the
// installation token added by pear's credential proxy. It never holds the
// token.
//
// Repositories and teams are addressed by id (/repositories/{id},
// /organizations/{org_id}/team/{team_id}), so a rename never loses them.
//
// Failures, by status:
// - 429, or 403 with x-ratelimit-remaining: 0 → RateLimited (Retry-After,
//   else x-ratelimit-reset).
// - 404, 410 → "gone" where the caller asked for it: the installation can no
//   longer see the item.
// - 401, and any other 403 (the App lacks a permission, or the installation
//   is suspended) → GitHubAuthError, a ConnectionUnavailable: only an admin
//   fixes it.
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
export interface GitHubSettings {
  connection: string;
  /** Items per page (`per_page`); GitHub's default when unset. */
  pageSize?: number;
}

/** A user or organization, as GitHub embeds it (`owner`, `user`, ...). */
export interface GitHubAccount {
  id: number;
  login: string;
  type?: string;
  [k: string]: unknown;
}

/** A repository object, as GET /repositories/{id} returns it. */
export interface GitHubRepo {
  id: number;
  name: string;
  full_name: string;
  private: boolean;
  visibility?: string;
  archived?: boolean;
  owner: GitHubAccount;
  [k: string]: unknown;
}

/** An issue object; one with `pull_request` is a pull request's issue side. */
export interface GitHubIssue {
  id: number;
  number: number;
  title: string;
  pull_request?: unknown;
  [k: string]: unknown;
}

/** A pull request object, as GET /repositories/{id}/pulls/{n} returns it. */
export interface GitHubPull {
  id: number;
  number: number;
  title: string;
  [k: string]: unknown;
}

/** An issue comment: on an issue, or on a pull request's conversation. */
export interface GitHubComment {
  id: number;
  issue_url: string;
  body?: string;
  user?: GitHubAccount | null;
  [k: string]: unknown;
}

/** A team object, as GET /organizations/{org_id}/team/{team_id} returns it. */
export interface GitHubTeam {
  id: number;
  slug: string;
  name: string;
  privacy?: string;
  [k: string]: unknown;
}

/** An organization, as GET /orgs/{org} returns it. */
export interface GitHubOrg {
  id: number;
  login: string;
  /** read, write, admin or none; members with no other access get this. */
  default_repository_permission?: string;
  [k: string]: unknown;
}

/** A user, as GET /user/{id} returns it: `email` only if they made it public. */
export interface GitHubUser extends GitHubAccount {
  email?: string | null;
}

export interface Page<T> {
  items: T[];
  nextCursor?: string;
}

export const GONE = "gone" as const;
export type Gone = typeof GONE;

/** The kinds of item a repository space holds, besides the repository. */
export type ItemKind = "issue" | "pull" | "comment";

/** GitHub refused the installation token: the connection needs an admin. */
export class GitHubAuthError extends ConnectionUnavailable {
  readonly status: number;
  constructor(path: string, status: number, detail?: string) {
    super(`github ${path}: HTTP ${status}${detail ? ` (${detail})` : ""}`);
    this.name = "GitHubAuthError";
    this.status = status;
  }
}

/** Retry-After when GitHub sends neither it nor x-ratelimit-reset. */
const DEFAULT_RETRY_SECONDS = 60;

/** The `rel="next"` URL of a Link header, as a path on the API host. */
export function nextLink(link: string | null): string | undefined {
  if (!link) return undefined;
  for (const part of link.split(",")) {
    const m = /<([^>]+)>\s*;\s*rel="next"/.exec(part);
    if (!m) continue;
    const url = new URL(m[1]!, "https://api.github.com");
    return `${url.pathname}${url.search}`;
  }
  return undefined;
}

function rateLimited(res: Response, now: number): RateLimited {
  if (res.headers.get("retry-after") === null) {
    const reset = Number(res.headers.get("x-ratelimit-reset"));
    if (Number.isFinite(reset) && reset > 0) {
      return new RateLimited(Math.max(0, reset - Math.floor(now / 1000)));
    }
  }
  return RateLimited.fromResponse(res, DEFAULT_RETRY_SECONDS, now);
}

/**
 * Talks to GitHub through a SourceFetch. Paths are relative to the
 * connection's host. A cursor is the next page's path, from the Link header.
 */
export class GitHubClient {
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

  /** One page of the repositories the installation can see. */
  async listRepos(cursor?: string): Promise<Page<GitHubRepo>> {
    const page = await this.page<{ repositories: GitHubRepo[] }>(
      cursor ?? this.paged("/installation/repositories"),
    );
    return { items: page.body.repositories, nextCursor: page.nextCursor };
  }

  async getRepo(repo: number): Promise<GitHubRepo | Gone> {
    return this.get<GitHubRepo>(`/repositories/${repo}`);
  }

  /** One page of a repository's items of one kind, every state, oldest first. */
  async listItems(
    repo: number,
    kind: ItemKind,
    cursor?: string,
  ): Promise<Page<GitHubIssue | GitHubPull | GitHubComment> | Gone> {
    const base = `/repositories/${repo}`;
    const first = {
      issue: this.paged(`${base}/issues`, {
        state: "all",
        sort: "created",
        direction: "asc",
      }),
      pull: this.paged(`${base}/pulls`, {
        state: "all",
        sort: "created",
        direction: "asc",
      }),
      comment: this.paged(`${base}/issues/comments`, {
        sort: "created",
        direction: "asc",
      }),
    }[kind];
    const page = await this.page<(GitHubIssue | GitHubPull | GitHubComment)[]>(
      cursor ?? first,
      true,
    );
    if (page === GONE) return GONE;
    // The issues list has pull requests too; they are mirrored as pulls.
    const items =
      kind === "issue"
        ? page.body.filter((i) => !(i as GitHubIssue).pull_request)
        : page.body;
    return { items, nextCursor: page.nextCursor };
  }

  /** One item; an issue that is a pull request's issue side is "gone" as an issue. */
  async getItem(
    repo: number,
    kind: ItemKind,
    key: string,
  ): Promise<GitHubIssue | GitHubPull | GitHubComment | Gone> {
    const base = `/repositories/${repo}`;
    const path = {
      issue: `${base}/issues/${key}`,
      pull: `${base}/pulls/${key}`,
      comment: `${base}/issues/comments/${key}`,
    }[kind];
    const item = await this.get<GitHubIssue | GitHubPull | GitHubComment>(path);
    if (item !== GONE && kind === "issue" && (item as GitHubIssue).pull_request)
      return GONE;
    return item;
  }

  /** The repository's direct collaborators (not via a team or the org), every page. */
  async allCollaborators(repo: number): Promise<GitHubAccount[] | Gone> {
    return this.all<GitHubAccount>(
      this.paged(`/repositories/${repo}/collaborators`, {
        affiliation: "direct",
      }),
    );
  }

  /** The teams with access to the repository, every page. */
  async allRepoTeams(repo: number): Promise<GitHubTeam[] | Gone> {
    return this.all<GitHubTeam>(this.paged(`/repositories/${repo}/teams`));
  }

  async getOrg(org: string): Promise<GitHubOrg | Gone> {
    return this.get<GitHubOrg>(`/orgs/${encodeURIComponent(org)}`);
  }

  /** The organization's members; with role "admin", only its owners. */
  async allOrgMembers(
    org: string,
    role?: "admin",
  ): Promise<GitHubAccount[] | Gone> {
    return this.all<GitHubAccount>(
      this.paged(
        `/orgs/${encodeURIComponent(org)}/members`,
        role ? { role } : {},
      ),
    );
  }

  /** One page of the organization's teams. */
  async listTeams(
    org: string,
    cursor?: string,
  ): Promise<Page<GitHubTeam> | Gone> {
    const page = await this.page<GitHubTeam[]>(
      cursor ?? this.paged(`/orgs/${encodeURIComponent(org)}/teams`),
      true,
    );
    return page === GONE
      ? GONE
      : { items: page.body, nextCursor: page.nextCursor };
  }

  async getTeam(orgId: number, team: number): Promise<GitHubTeam | Gone> {
    return this.get<GitHubTeam>(`/organizations/${orgId}/team/${team}`);
  }

  /** The team's members, its child teams' included, every page. */
  async allTeamMembers(
    orgId: number,
    team: number,
  ): Promise<GitHubAccount[] | Gone> {
    return this.all<GitHubAccount>(
      this.paged(`/organizations/${orgId}/team/${team}/members`),
    );
  }

  async getUser(id: number): Promise<GitHubUser | Gone> {
    return this.get<GitHubUser>(`/user/${id}`);
  }

  private paged(path: string, params: Record<string, string> = {}): string {
    const q = new URLSearchParams(params);
    if (this.pageSize) q.set("per_page", String(this.pageSize));
    const query = q.toString();
    return query ? `${path}?${query}` : path;
  }

  private async all<T>(first: string): Promise<T[] | Gone> {
    const out: T[] = [];
    let path: string | undefined = first;
    while (path) {
      const page: { body: T[]; nextCursor?: string } | Gone = await this.page<
        T[]
      >(path, true);
      if (page === GONE) return GONE;
      out.push(...page.body);
      path = page.nextCursor;
    }
    return out;
  }

  private async get<T>(path: string): Promise<T | Gone> {
    const page = await this.page<T>(path, true);
    return page === GONE ? GONE : page.body;
  }

  private page<T>(
    path: string,
    gone: true,
  ): Promise<{ body: T; nextCursor?: string } | Gone>;
  private page<T>(path: string): Promise<{ body: T; nextCursor?: string }>;
  private async page<T>(
    path: string,
    gone = false,
  ): Promise<{ body: T; nextCursor?: string } | Gone> {
    const res = await this.fetchFn(path, {
      headers: {
        accept: "application/vnd.github+json",
        "x-github-api-version": "2022-11-28",
      },
    });
    if (
      res.status === 429 ||
      (res.status === 403 && res.headers.get("x-ratelimit-remaining") === "0")
    ) {
      await res.body?.cancel();
      throw rateLimited(res, this.now());
    }
    if (gone && (res.status === 404 || res.status === 410)) {
      await res.body?.cancel();
      return GONE;
    }
    if (res.status === 401 || res.status === 403) {
      const text = await res.text().catch(() => "");
      throw new GitHubAuthError(path, res.status, messageOf(text));
    }
    if (!res.ok) {
      const text = await res.text().catch(() => "");
      throw new Error(`github ${path}: HTTP ${res.status} ${text}`.trim());
    }
    return {
      body: (await res.json()) as T,
      nextCursor: nextLink(res.headers.get("link")),
    };
  }
}

function messageOf(text: string): string | undefined {
  try {
    const m = (JSON.parse(text) as { message?: unknown }).message;
    return typeof m === "string" ? m : undefined;
  } catch {
    return text || undefined;
  }
}
