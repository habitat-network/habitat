// The GitHub connector's handlers: mirror a GitHub App installation's
// repositories as relationspaces and its organization's teams as
// memberspaces, with records shaped like GitHub's REST objects. Modelled on
// the Slack connector (typescript/connectors/slack).
//
// Content work writes records and never sets readers, and is the only work
// that creates spaces (always empty); access work sets readers on spaces
// that exist and never writes records. Every handler re-reads GitHub and
// writes what it finds, so an event handled twice, or out of order, gives
// the same result.
//
// Spaces:
// - repo (relationspace, keyed by repository id): repository/self, and
//   issue, pull (keyed by number) and comment (issue comments, which are
//   also a pull request's conversation, keyed by id) records.
// - team (memberspace, keyed by team id): team/self. Its readers are the
//   team's members.
//
// A repository's readers are read relations: everyone ("all" mapped GitHub
// users) for a public repository; every organization member and direct
// collaborator when the organization's base permission lets members read;
// otherwise its direct collaborators and the organization's owners as user
// relations, and each team with access as
// a space relation to that team's space. A user account's repository is read
// by its owner and collaborators. GitHub user ids are staged
// (GroupState.stageReaders, keys repo:<id> and team:<id>) and turned into
// member DIDs through the group's identity mapping, as Slack's are. See
// docs/superpowers/specs/2026-12-15-external-connectors-design.md.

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
  GONE,
  GitHubClient,
  type GitHubAccount,
  type GitHubComment,
  type GitHubIssue,
  type GitHubPull,
  type GitHubRepo,
  type GitHubSettings,
  type GitHubTeam,
  type GitHubUser,
  type ItemKind,
} from "./source.ts";

const NS = "network.habitat.connector.github";
export const REPO_SPACE_TYPE = `${NS}.repo`;
export const TEAM_SPACE_TYPE = `${NS}.team`;
export const REPOSITORY_COLLECTION = `${NS}.repository`;
export const ISSUE_COLLECTION = `${NS}.issue`;
export const PULL_COLLECTION = `${NS}.pull`;
export const COMMENT_COLLECTION = `${NS}.comment`;
export const TEAM_COLLECTION = `${NS}.team`;
/** The repository and team records' key: one per space. */
export const SELF_RKEY = "self";
export const IDENTITIES_SPACE_TYPE = `${NS}.identities`;
export const IDENTITY_COLLECTION = `${NS}.identity`;
/** The identity space's key: one per group. */
export const IDENTITIES_SKEY = "self";

/** The org's metadata space, where pear records each member's verified email. */
export const METADATA_SPACE_TYPE = "network.habitat.metadata";
export const MEMBER_EMAIL_COLLECTION = "network.habitat.member.email";

const MEMBERS_SPACE_TYPE = "org.atgrp.members";
const MEMBERSHIP_COLLECTION = "org.atgrp.membership";

const COLLECTIONS: Record<ItemKind, string> = {
  issue: ISSUE_COLLECTION,
  pull: PULL_COLLECTION,
  comment: COMMENT_COLLECTION,
};
const KINDS: ItemKind[] = ["issue", "pull", "comment"];

export type ContentBody =
  | { t: "crawl.repos"; crawl?: string; cursor?: string }
  | {
      t: "crawl.items";
      repo: number;
      kind: ItemKind;
      crawl?: string;
      cursor?: string;
    }
  | { t: "item"; repo: number; kind: ItemKind; key: string }
  | { t: "repo"; repo: number }
  | { t: "crawl.teams"; crawl?: string; cursor?: string; fresh?: boolean }
  | { t: "team"; team: number }
  | { t: "identities.publish" };

export type AccessBody =
  | { t: "crawl.access"; cursor?: string }
  | { t: "crawl.teamAccess"; cursor?: string }
  | { t: "repo.access"; repo: number }
  | { t: "repo.apply"; repo: number }
  | { t: "team.access"; team: number }
  | { t: "team.apply"; team: number }
  | { t: "identities.set"; map: Record<string, Did> }
  | { t: "identities.access" }
  | { t: "identities.match" };

export type GitHubBody = ContentBody | AccessBody;

export type Work = { lane: Lane; body: GitHubBody };

/** The installation's account, as its repositories' owner shows it. */
interface Account {
  id: number;
  login: string;
  type?: string;
}

const REPOS_SCOPE = "repos";
const TEAMS_SCOPE = "teams";
const itemsScope = (repo: number, kind: ItemKind) => `${kind}s:${repo}`;
/** Stage and guard keys. */
const repoKey = (repo: number) => `repo:${repo}`;
const teamKey = (team: number) => `team:${team}`;
/** The setting naming the teams with access to a repository. */
const repoTeamsSetting = (repo: number) => `teams:${repo}`;
const ACCOUNT_SETTING = "account";
const IDENTITIES_ACCESS_KEY = "identities";

/** The URI pear gives a space; for writing or deleting without creating it. */
function spaceUri(group: Did, type: string, skey: string): SpaceUri {
  return `at:space/${group}/${type}/${skey}`;
}
const repoSpace = (group: Did, repo: number) =>
  spaceUri(group, REPO_SPACE_TYPE, String(repo));
const teamSpace = (group: Did, team: number) =>
  spaceUri(group, TEAM_SPACE_TYPE, String(team));
export const identitiesSpace = (group: Did) =>
  spaceUri(group, IDENTITIES_SPACE_TYPE, IDENTITIES_SKEY);
const membersSpace = (group: Did) =>
  spaceUri(group, MEMBERS_SPACE_TYPE, "self");
const metadataSpace = (group: Did) =>
  spaceUri(group, METADATA_SPACE_TYPE, "self");

const isOrg = (a: Account | undefined): a is Account =>
  a?.type === "Organization";

// --- Webhooks -----------------------------------------------------------

/** The parts of a webhook payload the connector reads. */
interface Payload {
  action?: string;
  repository?: { id?: number };
  issue?: { number?: number; pull_request?: unknown };
  pull_request?: { number?: number };
  comment?: { id?: number };
  team?: { id?: number };
  repositories_added?: { id?: number }[];
  repositories_removed?: { id?: number }[];
}

const repoWork = (repo: number): Work => ({
  lane: "content",
  body: { t: "repo", repo },
});
const repoAccess = (repo: number): Work => ({
  lane: "access",
  body: { t: "repo.access", repo },
});
const itemWork = (repo: number, kind: ItemKind, key: number): Work => ({
  lane: "content",
  body: { t: "item", repo, kind, key: String(key) },
});

/**
 * The installation a delivery is about (installation.id), by which the
 * app routes deliveries of Habitat's shared GitHub App to the groups that
 * installed it.
 */
export function webhookAccountOf(payload: unknown): string | undefined {
  const id = (payload as { installation?: { id?: unknown } } | null)
    ?.installation?.id;
  return typeof id === "number" ? String(id) : undefined;
}

/**
 * Classifies one webhook delivery into queue work: `event` is its
 * X-GitHub-Event header. Verify the signature first
 * (network.habitat.credential.verifyWebhook).
 */
export function eventToWork(event: string, payload: unknown): Work[] {
  const p = (payload ?? {}) as Payload;
  const repo = p.repository?.id;
  switch (event) {
    case "issues":
      return repo && p.issue?.number
        ? [itemWork(repo, "issue", p.issue.number)]
        : [];
    case "pull_request":
      return repo && p.pull_request?.number
        ? [itemWork(repo, "pull", p.pull_request.number)]
        : [];
    case "issue_comment": {
      if (!repo || !p.comment?.id) return [];
      const work = [itemWork(repo, "comment", p.comment.id)];
      // The parent's `comments` count changes too.
      if (p.issue?.number) {
        work.push(
          itemWork(
            repo,
            p.issue.pull_request ? "pull" : "issue",
            p.issue.number,
          ),
        );
      }
      return work;
    }
    case "repository":
    case "public":
      // Renamed, archived, made public or private, deleted, ...
      return repo ? [repoWork(repo), repoAccess(repo)] : [];
    case "member":
    case "team_add":
      return repo ? [repoAccess(repo)] : [];
    case "team": {
      if (
        repo &&
        (p.action === "added_to_repository" ||
          p.action === "removed_from_repository")
      ) {
        return [repoAccess(repo)];
      }
      return p.team?.id
        ? [{ lane: "content", body: { t: "team", team: p.team.id } }]
        : [];
    }
    case "membership":
      return p.team?.id
        ? [{ lane: "access", body: { t: "team.access", team: p.team.id } }]
        : [];
    case "installation_repositories": {
      const work: Work[] = [];
      for (const r of p.repositories_added ?? [])
        if (r.id) work.push(repoWork(r.id));
      // A repository the installation lost may still be readable (a public
      // one is): the repository crawl finds it gone from the installation.
      if (p.repositories_removed?.length) {
        work.push({ lane: "content", body: { t: "crawl.repos" } });
      }
      return work;
    }
    case "organization":
      // A member joined, left or became an owner.
      return [
        { lane: "access", body: { t: "identities.match" } },
        { lane: "access", body: { t: "crawl.access" } },
      ];
    default:
      return [];
  }
}

/** The periodic sync: a full content crawl, access crawls, and the identity space's readers. */
export function crawlStart(): Work[] {
  return [
    { lane: "content", body: { t: "crawl.repos" } },
    { lane: "access", body: { t: "crawl.access" } },
    { lane: "access", body: { t: "crawl.teamAccess" } },
    { lane: "access", body: { t: "identities.match" } },
    { lane: "access", body: { t: "identities.access" } },
  ];
}

/** Links GitHub users to members by their public email; see suggestIdentities. */
export function identitiesMatch(): Work[] {
  return [{ lane: "access", body: { t: "identities.match" } }];
}

/**
 * Replaces the mapping of GitHub user ids to member DIDs. Spaces staged for
 * a changed id get readers from the staged list, without a GitHub read.
 */
export function identitiesSet(map: Record<string, Did>): Work[] {
  return [{ lane: "access", body: { t: "identities.set", map } }];
}

/**
 * Suggested mappings: each GitHub user whose public email matches exactly
 * one member's email (case-insensitive) → that member, keyed by GitHub user
 * id. Bots are left out, and an email two users share maps neither.
 */
export function suggestIdentities(
  users: GitHubUser[],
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
  const claims = new Map<string, string[]>();
  for (const u of users) {
    if (u.type === "Bot") continue;
    const email = u.email?.trim().toLowerCase();
    if (!email || !byEmail.get(email)) continue;
    claims.set(email, [...(claims.get(email) ?? []), String(u.id)]);
  }
  const out: Record<string, Did> = {};
  for (const [email, ids] of claims) {
    if (ids.length === 1) out[ids[0]!] = byEmail.get(email)!;
  }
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

/** An item's key: an issue's or pull request's number, a comment's id. */
const itemKey = (
  kind: ItemKind,
  item: GitHubIssue | GitHubPull | GitHubComment,
) => String(kind === "comment" ? item.id : (item as GitHubIssue).number);

const itemRecord = (
  kind: ItemKind,
  item: GitHubIssue | GitHubPull | GitHubComment,
) => record(COLLECTIONS[kind], itemKey(kind, item), item);
const repositoryRecord = (repo: GitHubRepo) =>
  record(REPOSITORY_COLLECTION, SELF_RKEY, repo);
const teamRecord = (team: GitHubTeam) =>
  record(TEAM_COLLECTION, SELF_RKEY, team);

function identityRecord(sourceId: string, did: Did): RecordPut {
  return {
    collection: IDENTITY_COLLECTION,
    rkey: sourceId,
    value: { $type: IDENTITY_COLLECTION, sourceId, did },
  };
}

/** A member email record's email, if it has one. */
function emailOf(value: unknown): string | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const email = (value as { email?: unknown }).email;
  return typeof email === "string" ? email : undefined;
}

const ids = (accounts: GitHubAccount[]) => accounts.map((a) => String(a.id));

async function sourceFor(ctx: GroupContext): Promise<GitHubClient> {
  const settings = await ctx.state.getSetting<GitHubSettings>("source");
  return new GitHubClient(ctx.source, settings?.pageSize);
}

const isSpaceNotFound = (err: unknown) =>
  err instanceof PearError && err.error === "SpaceNotFound";

export function createGitHubConnector(): Connector<GitHubBody> {
  /** Records the installation's account, from a repository it can see. */
  async function noteAccount(
    ctx: GroupContext<"content">,
    repo: GitHubRepo,
  ): Promise<void> {
    const account: Account = {
      id: repo.owner.id,
      login: repo.owner.login,
      type: repo.owner.type,
    };
    const known = await ctx.state.getSetting<Account>(ACCOUNT_SETTING);
    if (
      known?.id === account.id &&
      known.login === account.login &&
      known.type === account.type
    )
      return;
    await ctx.state.setSetting(ACCOUNT_SETTING, account);
  }

  /** Creates the repository's space with its record, and crawls its items. */
  async function mirrorRepo(
    ctx: GroupContext<"content">,
    repo: GitHubRepo,
  ): Promise<void> {
    const space = await ctx.pear.createRelationSpace(
      REPO_SPACE_TYPE,
      String(repo.id),
    );
    await ctx.pear.putRecords(space, [repositoryRecord(repo)]);
    await noteAccount(ctx, repo);
    for (const kind of KINDS) {
      await ctx.enqueue("content", { t: "crawl.items", repo: repo.id, kind });
    }
  }

  async function crawlRepos(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "crawl.repos" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    const crawl = body.crawl ?? (await ctx.state.beginCrawl(REPOS_SCOPE));
    const page = await source.listRepos(body.cursor);
    const fresh: number[] = [];
    for (const repo of page.items) {
      if (!(await ctx.state.isKnown(REPOS_SCOPE, String(repo.id))))
        fresh.push(repo.id);
      await mirrorRepo(ctx, repo);
    }
    // Marking a repository seen also makes it known, which is what lets
    // access work give its space readers (see applyRepo).
    if (page.items.length) {
      await ctx.state.markSeen(
        crawl,
        page.items.map((r) => String(r.id)),
      );
    }
    for (const repo of fresh)
      await ctx.enqueue("access", { t: "repo.access", repo });
    if (page.nextCursor) {
      await ctx.enqueue("content", {
        t: "crawl.repos",
        crawl,
        cursor: page.nextCursor,
      });
      return;
    }
    for (const gone of await ctx.state.finishCrawl(crawl))
      await removeRepo(ctx, Number(gone));
    if (isOrg(await ctx.state.getSetting<Account>(ACCOUNT_SETTING))) {
      await ctx.enqueue("content", { t: "crawl.teams" });
    }
  }

  async function removeRepo(
    ctx: GroupContext<"content">,
    repo: number,
  ): Promise<void> {
    await ctx.pear.deleteSpace(repoSpace(ctx.group, repo));
    await ctx.state.forget(REPOS_SCOPE, String(repo));
    for (const kind of KINDS)
      await ctx.state.forgetScope(itemsScope(repo, kind));
    await ctx.state.dropStaged(repoKey(repo));
  }

  async function repoContent(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "repo" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    const repo = await source.getRepo(body.repo);
    if (repo === GONE) {
      await removeRepo(ctx, body.repo);
      return;
    }
    const fresh = !(await ctx.state.isKnown(REPOS_SCOPE, String(repo.id)));
    await mirrorRepo(ctx, repo);
    await ctx.state.remember(REPOS_SCOPE, String(repo.id));
    if (fresh) await ctx.enqueue("access", { t: "repo.access", repo: repo.id });
  }

  async function crawlItems(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "crawl.items" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    const page = await source.listItems(body.repo, body.kind, body.cursor);
    // The repository is gone: its `repo` work or the repository crawl
    // removes the space.
    if (page === GONE) return;
    const crawl =
      body.crawl ??
      (await ctx.state.beginCrawl(itemsScope(body.repo, body.kind)));
    const space = await ctx.pear.createRelationSpace(
      REPO_SPACE_TYPE,
      String(body.repo),
    );
    if (page.items.length) {
      const records = page.items.map((i) => itemRecord(body.kind, i));
      await ctx.pear.putRecords(space, records);
      await ctx.state.markSeen(
        crawl,
        records.map((r) => r.rkey),
      );
    }
    if (page.nextCursor) {
      await ctx.enqueue("content", { ...body, crawl, cursor: page.nextCursor });
      return;
    }
    const gone = await ctx.state.finishCrawl(crawl);
    if (gone.length) {
      await ctx.pear.deleteRecords(
        space,
        gone.map((rkey) => ({ collection: COLLECTIONS[body.kind], rkey })),
      );
    }
  }

  async function item(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "item" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    const scope = itemsScope(body.repo, body.kind);
    const found = await source.getItem(body.repo, body.kind, body.key);
    if (found === GONE) {
      try {
        await ctx.pear.deleteRecords(repoSpace(ctx.group, body.repo), [
          { collection: COLLECTIONS[body.kind], rkey: body.key },
        ]);
      } catch (err) {
        if (!isSpaceNotFound(err)) throw err;
      }
      await ctx.state.forget(scope, body.key);
      return;
    }
    const space = await ctx.pear.createRelationSpace(
      REPO_SPACE_TYPE,
      String(body.repo),
    );
    await ctx.pear.putRecords(space, [itemRecord(body.kind, found)]);
    await ctx.state.remember(scope, body.key);
  }

  async function crawlTeams(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "crawl.teams" }>,
  ): Promise<void> {
    const account = await ctx.state.getSetting<Account>(ACCOUNT_SETTING);
    if (!isOrg(account)) return;
    const source = await sourceFor(ctx);
    const page = await source.listTeams(account.login, body.cursor);
    if (page === GONE) return;
    const crawl = body.crawl ?? (await ctx.state.beginCrawl(TEAMS_SCOPE));
    let fresh = body.fresh ?? false;
    for (const team of page.items) {
      if (!(await ctx.state.isKnown(TEAMS_SCOPE, String(team.id)))) {
        fresh = true;
        await ctx.enqueue("access", { t: "team.access", team: team.id });
      }
      const space = await ctx.pear.createClosedSpace(
        TEAM_SPACE_TYPE,
        String(team.id),
      );
      await ctx.pear.putRecords(space, [teamRecord(team)]);
    }
    if (page.items.length) {
      await ctx.state.markSeen(
        crawl,
        page.items.map((t) => String(t.id)),
      );
    }
    if (page.nextCursor) {
      await ctx.enqueue("content", {
        t: "crawl.teams",
        crawl,
        cursor: page.nextCursor,
        fresh,
      });
      return;
    }
    for (const gone of await ctx.state.finishCrawl(crawl))
      await removeTeam(ctx, Number(gone));
    // A repository's relations name only teams with a space: a new one
    // joins them when the repositories' access is read again.
    if (fresh) await ctx.enqueue("access", { t: "crawl.access" });
  }

  async function removeTeam(
    ctx: GroupContext<"content">,
    team: number,
  ): Promise<void> {
    await ctx.pear.deleteSpace(teamSpace(ctx.group, team));
    await ctx.state.forget(TEAMS_SCOPE, String(team));
    await ctx.state.dropStaged(teamKey(team));
  }

  async function teamContent(
    ctx: GroupContext<"content">,
    body: Extract<ContentBody, { t: "team" }>,
  ): Promise<void> {
    const account = await ctx.state.getSetting<Account>(ACCOUNT_SETTING);
    if (!isOrg(account)) return;
    const source = await sourceFor(ctx);
    const team = await source.getTeam(account.id, body.team);
    if (team === GONE) {
      await removeTeam(ctx, body.team);
      return;
    }
    const fresh = !(await ctx.state.isKnown(TEAMS_SCOPE, String(team.id)));
    const space = await ctx.pear.createClosedSpace(
      TEAM_SPACE_TYPE,
      String(team.id),
    );
    await ctx.pear.putRecords(space, [teamRecord(team)]);
    await ctx.state.remember(TEAMS_SCOPE, String(team.id));
    if (fresh) {
      await ctx.enqueue("access", { t: "team.access", team: team.id });
      await ctx.enqueue("access", { t: "crawl.access" });
    }
  }

  /** Writes the identity mapping as records: one per mapped GitHub user. */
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
    const stale = existing.filter((r) => !Object.hasOwn(mapping, r.rkey));
    if (stale.length) {
      await ctx.pear.deleteRecords(
        space,
        stale.map((r) => ({ collection: IDENTITY_COLLECTION, rkey: r.rkey })),
      );
    }
    await ctx.enqueue("access", { t: "identities.access" });
  }

  // ---- access ------------------------------------------------------------

  async function repoAccessHandler(
    ctx: GroupContext<"access">,
    body: Extract<AccessBody, { t: "repo.access" }>,
  ): Promise<void> {
    const key = repoKey(body.repo);
    // Taken before reading GitHub, so an older read never lands last.
    const gen = await ctx.state.nextGeneration(key);
    const source = await sourceFor(ctx);
    const repo = await source.getRepo(body.repo);
    // Gone: the content lane removes the space.
    if (repo === GONE) return;
    const readers = await repoReaders(source, repo);
    if (readers === GONE) return;
    await ctx.state.setSetting(repoTeamsSetting(repo.id), readers.teams);
    await ctx.state.stageReaders(key, readers.users);
    await applyRepo(ctx, repo.id, key, gen);
  }

  /** Who reads the repository, as GitHub user ids and team ids. */
  async function repoReaders(
    source: GitHubClient,
    repo: GitHubRepo,
  ): Promise<{ users: string[] | "all"; teams: number[] } | typeof GONE> {
    if (!repo.private) return { users: "all", teams: [] };
    if (repo.owner.type !== "Organization") {
      const collaborators = await source.allCollaborators(repo.id);
      if (collaborators === GONE) return GONE;
      return {
        users: [...new Set([String(repo.owner.id), ...ids(collaborators)])],
        teams: [],
      };
    }
    const org = await source.getOrg(repo.owner.login);
    if (org === GONE) return GONE;
    const base = org.default_repository_permission;
    if (base && base !== "none") {
      // Every member reads it; an outside collaborator only if added.
      const [members, collaborators] = [
        await source.allOrgMembers(repo.owner.login),
        await source.allCollaborators(repo.id),
      ];
      if (members === GONE || collaborators === GONE) return GONE;
      return {
        users: [...new Set([...ids(members), ...ids(collaborators)])],
        teams: [],
      };
    }
    const [collaborators, owners, teams] = [
      await source.allCollaborators(repo.id),
      await source.allOrgMembers(repo.owner.login, "admin"),
      await source.allRepoTeams(repo.id),
    ];
    if (collaborators === GONE || owners === GONE || teams === GONE)
      return GONE;
    return {
      users: [...new Set([...ids(owners), ...ids(collaborators)])],
      teams: teams.map((t) => t.id).sort((a, b) => a - b),
    };
  }

  /**
   * Gives a repository's space the read relations staged for it: its users
   * as member DIDs, and its teams that have a space. Only content work
   * creates spaces: until it has, there is nothing to relate, and the
   * content work that creates the space enqueues the access sync.
   */
  async function applyRepo(
    ctx: GroupContext<"access">,
    repo: number,
    key: string,
    gen: number,
  ): Promise<void> {
    if (!(await ctx.state.isKnown(REPOS_SCOPE, String(repo)))) return;
    const users = await ctx.state.stagedReaders(key);
    if (users === undefined) {
      // Never staged: read GitHub.
      await ctx.enqueue("access", { t: "repo.access", repo });
      return;
    }
    const spaces: SpaceUri[] = [];
    for (const team of (await ctx.state.getSetting<number[]>(
      repoTeamsSetting(repo),
    )) ?? []) {
      if (await ctx.state.isKnown(TEAMS_SCOPE, String(team)))
        spaces.push(teamSpace(ctx.group, team));
    }
    try {
      await ctx.pear.setReadRelations(
        repoSpace(ctx.group, repo),
        { users, spaces },
        { key, gen },
      );
    } catch (err) {
      // The space is gone: its content work deleted it while this ran.
      if (!isSpaceNotFound(err)) throw err;
    }
  }

  async function teamAccess(
    ctx: GroupContext<"access">,
    body: Extract<AccessBody, { t: "team.access" }>,
  ): Promise<void> {
    const key = teamKey(body.team);
    const gen = await ctx.state.nextGeneration(key);
    const account = await ctx.state.getSetting<Account>(ACCOUNT_SETTING);
    if (!isOrg(account)) return;
    const source = await sourceFor(ctx);
    const members = await source.allTeamMembers(account.id, body.team);
    if (members === GONE) return;
    await ctx.state.stageReaders(key, ids(members));
    await applyTeam(ctx, body.team, key, gen);
  }

  async function applyTeam(
    ctx: GroupContext<"access">,
    team: number,
    key: string,
    gen: number,
  ): Promise<void> {
    if (!(await ctx.state.isKnown(TEAMS_SCOPE, String(team)))) return;
    const readers = await ctx.state.stagedReaders(key);
    if (readers === undefined) {
      await ctx.enqueue("access", { t: "team.access", team });
      return;
    }
    try {
      await ctx.pear.setMembers(teamSpace(ctx.group, team), readers, {
        key,
        gen,
      });
    } catch (err) {
      if (!isSpaceNotFound(err)) throw err;
    }
  }

  async function crawlAccess(
    ctx: GroupContext<"access">,
    body: Extract<AccessBody, { t: "crawl.access" }>,
  ): Promise<void> {
    const source = await sourceFor(ctx);
    const page = await source.listRepos(body.cursor);
    for (const repo of page.items)
      await ctx.enqueue("access", { t: "repo.access", repo: repo.id });
    if (page.nextCursor) {
      await ctx.enqueue("access", {
        t: "crawl.access",
        cursor: page.nextCursor,
      });
    }
  }

  async function crawlTeamAccess(
    ctx: GroupContext<"access">,
    body: Extract<AccessBody, { t: "crawl.teamAccess" }>,
  ): Promise<void> {
    const account = await ctx.state.getSetting<Account>(ACCOUNT_SETTING);
    if (!isOrg(account)) return;
    const source = await sourceFor(ctx);
    const page = await source.listTeams(account.login, body.cursor);
    if (page === GONE) return;
    for (const team of page.items)
      await ctx.enqueue("access", { t: "team.access", team: team.id });
    if (page.nextCursor) {
      await ctx.enqueue("access", {
        t: "crawl.teamAccess",
        cursor: page.nextCursor,
      });
    }
  }

  async function identitiesSetHandler(
    ctx: GroupContext<"access">,
    body: Extract<AccessBody, { t: "identities.set" }>,
  ): Promise<void> {
    const changed = await ctx.state.setIdentities(body.map);
    for (const key of await ctx.state.stagedSpaces(changed)) {
      const [kind, id] = key.split(":");
      if (kind === "repo")
        await ctx.enqueue("access", { t: "repo.apply", repo: Number(id) });
      if (kind === "team")
        await ctx.enqueue("access", { t: "team.apply", team: Number(id) });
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

  /** The installation account's people: an organization's members, or the user. */
  async function accountUsers(
    ctx: GroupContext,
    source: GitHubClient,
  ): Promise<GitHubUser[]> {
    const account = await ctx.state.getSetting<Account>(ACCOUNT_SETTING);
    if (!account) return [];
    const people = isOrg(account)
      ? await source.allOrgMembers(account.login)
      : [account];
    if (people === GONE) return [];
    const out: GitHubUser[] = [];
    // Only a user's own profile has their public email.
    for (const p of people) {
      const user = await source.getUser(p.id);
      if (user !== GONE) out.push(user);
    }
    return out;
  }

  async function identitiesMatchHandler(
    ctx: GroupContext<"access">,
  ): Promise<void> {
    const members = await memberEmails(ctx);
    if (!members.length) return;
    const source = await sourceFor(ctx);
    const suggested = suggestIdentities(
      await accountUsers(ctx, source),
      members,
    );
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
        case "crawl.repos":
          return crawlRepos(ctx, body);
        case "crawl.items":
          return crawlItems(ctx, body);
        case "item":
          return item(ctx, body);
        case "repo":
          return repoContent(ctx, body);
        case "crawl.teams":
          return crawlTeams(ctx, body);
        case "team":
          return teamContent(ctx, body);
        case "identities.publish":
          return publishIdentities(ctx);
        default:
          throw new Error(
            `github connector: no content handler for ${JSON.stringify(body)}`,
          );
      }
    },
    async handleAccess(ctx, body) {
      switch (body.t) {
        case "crawl.access":
          return crawlAccess(ctx, body);
        case "crawl.teamAccess":
          return crawlTeamAccess(ctx, body);
        case "repo.access":
          return repoAccessHandler(ctx, body);
        case "repo.apply": {
          const key = repoKey(body.repo);
          return applyRepo(
            ctx,
            body.repo,
            key,
            await ctx.state.nextGeneration(key),
          );
        }
        case "team.access":
          return teamAccess(ctx, body);
        case "team.apply": {
          const key = teamKey(body.team);
          return applyTeam(
            ctx,
            body.team,
            key,
            await ctx.state.nextGeneration(key),
          );
        }
        case "identities.set":
          return identitiesSetHandler(ctx, body);
        case "identities.access":
          return identitiesAccess(ctx);
        case "identities.match":
          return identitiesMatchHandler(ctx);
        default:
          throw new Error(
            `github connector: no access handler for ${JSON.stringify(body)}`,
          );
      }
    },
  };
}

export const githubConnector: Connector<GitHubBody> = createGitHubConnector();
