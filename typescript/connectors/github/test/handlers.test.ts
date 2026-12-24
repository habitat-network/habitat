import { describe, expect, it } from "vitest";

import {
  ConnectionUnavailable,
  type Did,
  type SourceFetch,
} from "@habitat-network/connector-sdk";
import { Harness } from "@habitat-network/connector-testkit";

import {
  COMMENT_COLLECTION,
  crawlStart,
  eventToWork,
  webhookAccountOf,
  githubConnector,
  identitiesMatch,
  identitiesSet,
  identitiesSpace,
  IDENTITY_COLLECTION,
  ISSUE_COLLECTION,
  MEMBER_EMAIL_COLLECTION,
  METADATA_SPACE_TYPE,
  PULL_COLLECTION,
  REPO_SPACE_TYPE,
  REPOSITORY_COLLECTION,
  suggestIdentities,
  TEAM_COLLECTION,
  TEAM_SPACE_TYPE,
  type GitHubBody,
  type Work,
} from "../src/handlers.ts";
import { FakeGitHub } from "../src/testing/fake-github.ts";

const SEEDS = [1, 2, 3, 42];
const GROUP: Did = "did:plc:group";
const did = (name: string): Did => `did:plc:${name}`;

interface Org {
  gh: FakeGitHub;
  /** Login → user id. */
  u: Record<string, number>;
  /** Name → repository id. */
  r: Record<string, number>;
  /** Name → team id. */
  t: Record<string, number>;
}

/**
 * Users: olive (owner), alice, bob, carol (members), dave (outside
 * collaborator), erin (member, unmapped). Repositories: site (public), core
 * (private; dave a collaborator; team eng), ops (private; team infra),
 * secret (private; nobody but owners), attic (private, not installed).
 * Teams: eng (alice, bob), infra (carol).
 */
function seedOrg(opts: { accountType?: "Organization" | "User" } = {}): Org {
  const gh = new FakeGitHub({ accountType: opts.accountType });
  const u: Record<string, number> = {};
  const org = opts.accountType !== "User";
  for (const [login, member] of [
    ["olive", "admin"],
    ["alice", "member"],
    ["bob", "member"],
    ["carol", "member"],
    ["dave", undefined],
    ["erin", "member"],
  ] as const) {
    u[login] = gh.addUser({
      login,
      email: `${login}@example.com`,
      member: org ? member : undefined,
    });
  }
  const r: Record<string, number> = {};
  r.site = gh.addRepo({ name: "site", private: false });
  r.core = gh.addRepo({ name: "core", collaborators: [u.dave!] });
  r.ops = gh.addRepo({ name: "ops" });
  r.secret = gh.addRepo({ name: "secret" });
  r.attic = gh.addRepo({ name: "attic", installed: false });
  const t: Record<string, number> = {};
  if (org) {
    t.eng = gh.addTeam({
      name: "eng",
      members: [u.alice!, u.bob!],
      repos: [r.core!],
    });
    t.infra = gh.addTeam({
      name: "infra",
      members: [u.carol!],
      repos: [r.ops!],
    });
  }
  for (const repo of ["site", "core", "ops"]) {
    const n = gh.open(r[repo]!, u.alice!, `${repo} issue`);
    gh.comment(r[repo]!, n, u.bob!, `${repo} comment`);
    const p = gh.open(r[repo]!, u.bob!, `${repo} pull`, true);
    gh.comment(r[repo]!, p, u.alice!, `${repo} review`);
  }
  gh.open(r.core!, u.carol!, "core second issue");
  gh.takeDeliveries();
  return { gh, u, r, t };
}

/** GitHub user id → member DID: everyone but erin. */
function identities(o: Org): Record<string, Did> {
  const out: Record<string, Did> = {};
  for (const login of ["olive", "alice", "bob", "carol", "dave"])
    out[String(o.u[login])] = did(login);
  return out;
}

/** GitHub's REST API as pear's credential proxy gives it: a path on api.github.com, token added. */
function sourceOf(
  gh: FakeGitHub,
  before?: (path: string) => void,
): SourceFetch {
  return async (path, init = {}) => {
    before?.(path);
    return gh.handle(
      new Request(`https://api.github.com${path}`, {
        method: init.method ?? "GET",
        headers: { ...init.headers, authorization: `Bearer ${gh.token}` },
      }),
    );
  };
}

const MEMBERS = ["olive", "alice", "bob", "carol", "dave", "erin"].map(did);

async function harness(
  o: Org,
  opts: {
    shuffle?: boolean;
    seed?: number;
    maxAttempts?: number;
    source?: SourceFetch;
    map?: boolean;
  } = {},
) {
  const h = new Harness<GitHubBody>(githubConnector, {
    group: GROUP,
    shuffle: opts.shuffle,
    seed: opts.seed,
    maxAttempts: opts.maxAttempts,
    source: opts.source ?? sourceOf(o.gh),
    // Mapped users read repositories and teams; every member the identity space.
    allowedReaders: (state) => [
      ...Object.values(state.identities()),
      ...MEMBERS,
    ],
  });
  h.state.setSetting("source", { connection: "conn-1", pageSize: 2 });
  if (opts.map !== false) h.state.setIdentities(identities(o));
  const members = await h.pear.createClosedSpace("org.atgrp.members", "self");
  await h.pear.putRecords(
    members,
    MEMBERS.map((d) => ({
      collection: "org.atgrp.membership",
      rkey: d,
      value: { role: "member" },
    })),
  );
  h.pear.calls.length = 0;
  return h;
}

function enqueueAll(h: Harness<GitHubBody>, work: Work[]) {
  for (const w of work) h.enqueue(w.lane, w.body);
}

function deliver(h: Harness<GitHubBody>, gh: FakeGitHub): Work[] {
  const work = gh
    .takeDeliveries()
    .flatMap((d) => eventToWork(d.event, d.payload));
  enqueueAll(h, work);
  return work;
}

const repoSpace = (repo: number) =>
  `at:space/${GROUP}/${REPO_SPACE_TYPE}/${repo}`;
const teamSpace = (team: number) =>
  `at:space/${GROUP}/${TEAM_SPACE_TYPE}/${team}`;
const sorted = (xs: Iterable<string>) => [...xs].sort();

/** Asserts pear mirrors GitHub exactly, readers included, and the run was clean. */
function expectMirror(h: Harness<GitHubBody>, o: Org) {
  expect(h.violations).toEqual([]);
  expect(h.deadLetters).toEqual([]);
  expect(h.pending()).toBe(0);
  const { gh } = o;
  const installed = [...gh.repos.values()].filter((r) => r.installed);
  expect(h.pear.spaceKeys(REPO_SPACE_TYPE)).toEqual(
    sorted(installed.map((r) => String(r.id))),
  );
  const mapping = h.state.identities();
  for (const repo of installed) {
    const space = repoSpace(repo.id);
    expect(
      h.pear.records(space, REPOSITORY_COLLECTION).get("self"),
    ).toMatchObject({
      id: repo.id,
      private: repo.private,
    });
    const entries = [...repo.issues.values()];
    const titles = (pull: boolean) =>
      Object.fromEntries(
        entries
          .filter((e) => !!e.pull === pull)
          .map((e) => [String(e.issue.number), e.issue.title]),
      );
    const got = (collection: string) =>
      Object.fromEntries(
        [...h.pear.records(space, collection)].map(([k, v]) => [k, v.title]),
      );
    expect(got(ISSUE_COLLECTION)).toEqual(titles(false));
    expect(got(PULL_COLLECTION)).toEqual(titles(true));
    expect(sorted(h.pear.records(space, COMMENT_COLLECTION).keys())).toEqual(
      sorted([...repo.comments.keys()].map(String)),
    );
    // Exactly the mapped users who can read the repository on GitHub.
    const readers = Object.entries(mapping)
      .filter(([id]) => gh.canRead(repo.id, Number(id)))
      .map(([, d]) => d);
    expect(h.pear.effectiveReaders(space), repo.name).toEqual(sorted(readers));
  }
  const teams =
    gh.account.type === "Organization" ? [...gh.teams.values()] : [];
  expect(h.pear.spaceKeys(TEAM_SPACE_TYPE)).toEqual(
    sorted(teams.map((t) => String(t.id))),
  );
  for (const team of teams) {
    expect(
      h.pear.records(teamSpace(team.id), TEAM_COLLECTION).get("self"),
    ).toMatchObject({
      slug: team.slug,
    });
    const readers = [...team.members].flatMap(
      (id) => mapping[String(id)] ?? [],
    );
    expect(h.pear.readers(teamSpace(team.id))).toEqual(sorted(readers));
  }
}

describe("github connector: sync", () => {
  it("mirrors the installation's repositories and teams, with readers", async () => {
    const o = seedOrg();
    const h = await harness(o);
    enqueueAll(h, crawlStart());
    await h.drain();
    expectMirror(h, o);
    // Teams are space relations; owners and collaborators user relations.
    const core = h.pear.spaces.get(repoSpace(o.r.core!))!;
    expect([...core.relations.spaces]).toEqual([teamSpace(o.t.eng!)]);
    expect(sorted(core.relations.users)).toEqual([did("dave"), did("olive")]);
    expect(h.pear.effectiveReaders(repoSpace(o.r.site!))).toEqual(
      sorted(Object.values(identities(o))),
    );
    // The repository that is not installed is not mirrored.
    expect(h.pear.spaces.has(repoSpace(o.r.attic!))).toBe(false);
  });

  it.each(SEEDS)(
    "converges under at-least-once, out-of-order delivery (seed %i)",
    async (seed) => {
      const o = seedOrg();
      const h = await harness(o, { shuffle: true, seed });
      enqueueAll(h, [...crawlStart(), ...crawlStart()]);
      await h.drain();
      // A second sync settles what an early, out-of-order read missed.
      enqueueAll(h, crawlStart());
      await h.drain();
      expectMirror(h, o);
    },
  );

  it("lets every member read when the organization's base permission is read", async () => {
    const o = seedOrg();
    o.gh.setDefaultPermission("read");
    const h = await harness(o);
    enqueueAll(h, crawlStart());
    await h.drain();
    expectMirror(h, o);
    // Dave is an outside collaborator: only core.
    expect(h.pear.effectiveReaders(repoSpace(o.r.secret!))).not.toContain(
      did("dave"),
    );
  });

  it("mirrors a user account's repositories for the owner and collaborators", async () => {
    const gh = new FakeGitHub({ accountType: "User", account: "olive" });
    const o: Org = { gh, u: { olive: gh.account.id }, r: {}, t: {} };
    o.u.dave = gh.addUser({ login: "dave", email: "dave@example.com" });
    o.r.mine = gh.addRepo({ name: "mine", collaborators: [o.u.dave] });
    o.r.solo = gh.addRepo({ name: "solo" });
    gh.open(o.r.mine, o.u.dave, "hi");
    gh.takeDeliveries();
    const h = await harness(o, { map: false });
    h.state.setIdentities({
      [String(o.u.olive)]: did("olive"),
      [String(o.u.dave)]: did("dave"),
    });
    enqueueAll(h, crawlStart());
    await h.drain();
    expectMirror(h, o);
    expect(h.pear.effectiveReaders(repoSpace(o.r.solo))).toEqual([
      did("olive"),
    ]);
  });

  it("retries GitHub's rate limits, and stops on a refused token", async () => {
    const o = seedOrg();
    o.gh.fail({ count: 3, status: "ratelimit" });
    o.gh.fail({ count: 1, status: 429, path: "/repositories" });
    const h = await harness(o);
    enqueueAll(h, crawlStart());
    await h.drain();
    expectMirror(h, o);

    const refused = await harness(o, {
      source: async () =>
        new Response(JSON.stringify({ message: "Bad credentials" }), {
          status: 401,
        }),
    });
    enqueueAll(refused, crawlStart());
    await refused.drain();
    expect(
      refused.failures.some((f) => f.error instanceof ConnectionUnavailable),
    ).toBe(true);
  });
});

describe("github connector: webhooks", () => {
  it("follows items, collaborators, teams and installs as they change", async () => {
    const o = seedOrg();
    const h = await harness(o);
    enqueueAll(h, crawlStart());
    await h.drain();
    const { gh, u, r, t } = o;

    const n = gh.open(r.ops!, u.carol!, "new issue");
    const c = gh.comment(r.ops!, n, u.alice!, "first");
    gh.retitle(r.core!, 1, "renamed");
    gh.deleteIssue(r.site!, 1);
    gh.deleteComment(r.core!, [...gh.repos.get(r.core!)!.comments.keys()][0]!);
    gh.setCollaborator(r.secret!, u.bob!, true);
    gh.setCollaborator(r.core!, u.dave!, false);
    gh.setTeamMember(t.eng!, u.carol!, true);
    gh.setTeamMember(t.infra!, u.carol!, false);
    gh.setTeamRepo(t.infra!, r.secret!, true);
    const qa = gh.addTeam({
      name: "qa",
      members: [u.erin!, u.dave!],
      repos: [r.ops!],
    });
    gh.setPrivate(r.site!, true);
    gh.setPrivate(r.ops!, false);
    deliver(h, gh);
    await h.drain();
    expectMirror(h, o);
    expect(
      h.pear.records(repoSpace(r.ops!), COMMENT_COLLECTION).has(String(c)),
    ).toBe(true);
    expect(h.pear.spaces.get(repoSpace(r.secret!))!.relations.spaces).toContain(
      teamSpace(t.infra!),
    );
    expect(h.pear.readers(teamSpace(qa))).toEqual([did("dave")]);

    gh.deleteTeam(t.eng!);
    gh.setInstalled(r.core!, false);
    gh.setInstalled(r.attic!, true);
    gh.deleteRepo(r.ops!);
    const fresh = gh.addRepo({ name: "fresh" });
    gh.open(fresh, u.alice!, "fresh issue");
    deliver(h, gh);
    await h.drain();
    expectMirror(h, o);
    expect(h.pear.spaces.has(repoSpace(r.core!))).toBe(false);
    expect(h.pear.spaces.has(teamSpace(t.eng!))).toBe(false);
  });

  it.each(SEEDS)(
    "gives the same mirror whatever order the webhooks arrive in (seed %i)",
    async (seed) => {
      const o = seedOrg();
      const h = await harness(o, { shuffle: true, seed });
      enqueueAll(h, crawlStart());
      await h.drain();
      const { gh, u, r, t } = o;
      gh.setTeamMember(t.eng!, u.erin!, true);
      gh.setCollaborator(r.secret!, u.alice!, true);
      gh.setCollaborator(r.secret!, u.alice!, false);
      gh.setCollaborator(r.secret!, u.alice!, true);
      gh.retitle(r.core!, 2, "pull renamed");
      gh.comment(r.core!, 2, u.carol!, "lgtm");
      const work = gh
        .takeDeliveries()
        .flatMap((d) => eventToWork(d.event, d.payload));
      enqueueAll(h, [...work, ...work]);
      await h.drain();
      expectMirror(h, o);
    },
  );

  it("maps webhook deliveries to work", () => {
    expect(eventToWork("ping", { zen: "hi" })).toEqual([]);
    expect(
      eventToWork("issue_comment", {
        repository: { id: 7 },
        comment: { id: 99 },
        issue: { number: 3, pull_request: {} },
      }),
    ).toEqual([
      {
        lane: "content",
        body: { t: "item", repo: 7, kind: "comment", key: "99" },
      },
      { lane: "content", body: { t: "item", repo: 7, kind: "pull", key: "3" } },
    ]);
    expect(eventToWork("membership", { team: { id: 5 } })).toEqual([
      { lane: "access", body: { t: "team.access", team: 5 } },
    ]);
  });
});

describe("github connector: identities", () => {
  async function verifiedEmails(
    h: Harness<GitHubBody>,
    emails: Record<string, string>,
  ) {
    const space = await h.pear.createClosedSpace(METADATA_SPACE_TYPE, "self");
    await h.pear.putRecords(
      space,
      Object.entries(emails).map(([name, email]) => ({
        collection: MEMBER_EMAIL_COLLECTION,
        rkey: did(name),
        value: { email },
      })),
    );
  }

  it("links GitHub users to members by public email, and gives them their readers", async () => {
    const o = seedOrg();
    const h = await harness(o, { map: false });
    await verifiedEmails(h, {
      alice: "Alice@example.com",
      carol: "carol@example.com",
    });
    enqueueAll(h, crawlStart());
    await h.drain();
    expect(h.state.identities()).toEqual({
      [String(o.u.alice)]: did("alice"),
      [String(o.u.carol)]: did("carol"),
    });
    expectMirror(h, o);
    const published = h.pear.records(
      identitiesSpace(GROUP),
      IDENTITY_COLLECTION,
    );
    expect(published.get(String(o.u.alice))).toMatchObject({
      did: did("alice"),
    });
    expect(h.pear.readers(identitiesSpace(GROUP))).toEqual(sorted(MEMBERS));
  });

  it("applies a new mapping from what was staged, without reading GitHub", async () => {
    const o = seedOrg();
    const seen: string[] = [];
    let watching = false;
    const h = await harness(o, {
      source: sourceOf(o.gh, (p) => watching && seen.push(p)),
    });
    enqueueAll(h, crawlStart());
    await h.drain();
    watching = true;
    // Erin is in no team and owns nothing: once mapped, she reads the public repository.
    enqueueAll(
      h,
      identitiesSet({ ...identities(o), [String(o.u.erin)]: did("erin") }),
    );
    await h.drain();
    expect(seen).toEqual([]);
    expectMirror(h, o);
    expect(h.pear.effectiveReaders(repoSpace(o.r.site!))).toContain(
      did("erin"),
    );
  });

  it("suggests only unambiguous matches, never bots", () => {
    const users = [
      { id: 1, login: "a", email: "a@x.com" },
      { id: 2, login: "b", email: "shared@x.com" },
      { id: 3, login: "c", email: "shared@x.com" },
      { id: 4, login: "bot", email: "bot@x.com", type: "Bot" },
      { id: 5, login: "d", email: null },
    ];
    const members = [
      { did: did("a"), email: "A@x.com" },
      { did: did("s"), email: "shared@x.com" },
      { did: did("bot"), email: "bot@x.com" },
    ];
    expect(suggestIdentities(users, members)).toEqual({ "1": did("a") });
    expect(identitiesMatch()).toEqual([
      { lane: "access", body: { t: "identities.match" } },
    ]);
  });
});

describe("webhookAccountOf", () => {
  it("is the installation a delivery is about, by which Habitat's shared App routes it", () => {
    expect(webhookAccountOf({ installation: { id: 42 } })).toBe("42");
    expect(webhookAccountOf({ zen: "hi" })).toBeUndefined();
    expect(webhookAccountOf({ installation: { id: "42" } })).toBeUndefined();
    expect(webhookAccountOf(null)).toBeUndefined();
  });
});

describe("a change of links that reaches many spaces", () => {
  it("restages 1,000 spaces in 10 sends", async () => {
    const h = await harness(seedOrg(), { map: false });
    for (let i = 0; i < 1_000; i++) h.state.stageReaders(`repo:${1_000 + i}`, ["77"]);
    const [set] = identitiesSet({ 77: did("alice") });
    await githubConnector.handleAccess(h.context("access"), set!.body);
    expect(h.queues.access).toHaveLength(1_000);
    expect(h.queues.access[7]!.body).toEqual({ t: "repo.apply", repo: 1_007 });
    // And one for publishing the links.
    expect(h.sends).toBe(11);
  });
});

describe("a deletion pear refuses", () => {
  it("found by a crawl is made by the retry", async () => {
    const o = seedOrg();
    const h = await harness(o);
    enqueueAll(h, crawlStart());
    await h.drain();
    o.gh.deleteRepo(o.r.secret!);
    o.gh.deleteTeam(o.t.infra!);
    o.gh.deleteIssue(o.r.core!, [...o.gh.repos.get(o.r.core!)!.issues.keys()][0]!);
    o.gh.takeDeliveries();
    // Refused once each, as by a session whose role comes back.
    h.pear.refuseOnce("deleteRecords", "deleteSpace");
    enqueueAll(h, crawlStart());
    await h.drain();
    expect(h.failures.map((f) => (f.body as GitHubBody).t).sort()).toEqual([
      "crawl.gone",
      "crawl.gone",
      "crawl.gone",
    ]);
    for (const f of h.failures) expect(f.error).toMatchObject({ status: 403, error: "NotAuthorized" });
    expectMirror(h, o);
  });

  it("again and again holds up neither the other repositories nor the teams, and repeats no other work", async () => {
    const o = seedOrg();
    const h = await harness(o, { maxAttempts: 11 });
    enqueueAll(h, crawlStart());
    await h.drain();
    const [stuck, other] = [o.r.ops!, o.r.secret!].sort((a, b) => a - b);
    o.gh.deleteRepo(stuck!);
    o.gh.deleteRepo(other!);
    o.gh.deleteTeam(o.t.infra!);
    o.gh.takeDeliveries();
    // And a new team, whose access work the last page sends.
    o.gh.addTeam({ name: "Newcomers", members: [] });
    o.gh.takeDeliveries();
    h.pear.refused = ({ method, space }) =>
      method === "deleteSpace" && space === repoSpace(stuck!);
    h.sent.length = 0;
    h.enqueue("content", { t: "crawl.repos" });
    await h.drain();
    expect(h.failures).toHaveLength(11);
    expect(h.repeats()).toEqual([]);
    const sent = h.sent.map((m) => m.body);
    expect(sent).toContainEqual({ t: "crawl.teams" });
    expect(sent).toContainEqual({ t: "crawl.access" });
    expect(sent).toContainEqual({ t: "crawl.items", repo: o.r.core!, kind: "issue" });
    expect(h.pear.spaces.has(repoSpace(other!))).toBe(false);
    expect(h.pear.spaces.has(teamSpace(o.t.infra!))).toBe(false);
    expect(h.deadLetters.map((m) => (m.body as GitHubBody).t)).toEqual(["crawl.gone"]);
    // Still owed: the next crawl deletes it.
    h.deadLetters.length = 0;
    h.pear.refused = false;
    enqueueAll(h, crawlStart());
    await h.drain();
    expectMirror(h, o);
  });
});
