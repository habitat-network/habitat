import { describe, expect, it } from "vitest";

import {
  ConnectionUnavailable,
  RateLimited,
  type SourceFetch,
} from "@habitat-network/connector-sdk";

import { GONE, GitHubClient, nextLink } from "../src/source.ts";
import { FakeGitHub } from "../src/testing/fake-github.ts";

function client(gh: FakeGitHub, pageSize?: number, now?: () => number) {
  const fetchFn: SourceFetch = async (path, init = {}) =>
    gh.handle(
      new Request(`https://api.github.com${path}`, {
        headers: { ...init.headers, authorization: `Bearer ${gh.token}` },
      }),
    );
  return new GitHubClient(fetchFn, pageSize, now);
}

describe("GitHubClient", () => {
  it("pages by the Link header", async () => {
    const gh = new FakeGitHub();
    for (const name of ["a", "b", "c"]) gh.addRepo({ name });
    const c = client(gh, 2);
    const first = await c.listRepos();
    expect(first.items.map((r) => r.name)).toEqual(["a", "b"]);
    expect(first.nextCursor).toBe(
      "/installation/repositories?per_page=2&page=2",
    );
    const second = await c.listRepos(first.nextCursor);
    expect(second.items.map((r) => r.name)).toEqual(["c"]);
    expect(second.nextCursor).toBeUndefined();
    expect(
      nextLink(
        '<https://api.github.com/x?page=3>; rel="last", <https://api.github.com/x?page=2>; rel="next"',
      ),
    ).toBe("/x?page=2");
  });

  it("lists issues without pull requests, and treats a pull request as no issue", async () => {
    const gh = new FakeGitHub();
    const user = gh.addUser({ login: "u", member: "member" });
    const repo = gh.addRepo({ name: "r" });
    gh.open(repo, user, "issue");
    gh.open(repo, user, "pull", true);
    const c = client(gh);
    const issues = await c.listItems(repo, "issue");
    expect(issues !== GONE && issues.items.map((i) => i.title)).toEqual([
      "issue",
    ]);
    expect(await c.getItem(repo, "issue", "2")).toBe(GONE);
    expect(await c.getItem(repo, "pull", "2")).toMatchObject({ number: 2 });
  });

  it("sees a private repository only while it is installed", async () => {
    const gh = new FakeGitHub();
    const priv = gh.addRepo({ name: "p", installed: false });
    const pub = gh.addRepo({ name: "q", private: false, installed: false });
    const c = client(gh);
    expect(await c.getRepo(priv)).toBe(GONE);
    expect(await c.getRepo(pub)).toMatchObject({ name: "q" });
  });

  it("maps rate limits to RateLimited and a refused token to ConnectionUnavailable", async () => {
    const gh = new FakeGitHub();
    const now = Date.now();
    gh.fail({ count: 1, status: "ratelimit", retryAfter: 30 });
    gh.fail({ count: 1, status: 403 });
    const c = client(gh, undefined, () => now);
    const limited = await c.listRepos().catch((e: unknown) => e);
    expect(limited).toBeInstanceOf(RateLimited);
    expect((limited as RateLimited).retryAfterSeconds).toBeGreaterThanOrEqual(
      29,
    );
    await expect(c.listRepos()).rejects.toBeInstanceOf(ConnectionUnavailable);
  });
});
