import { env } from "cloudflare:workers";
import { Effect, Exit } from "effect";
import { beforeEach, describe, expect, it } from "vitest";
import { getDb, isMemberOf } from "@/db";
import { memberships } from "@/db/schema";
import { upsertMembershipStatement } from "@/db/memberships";
import { NotAMember } from "@/server/effect/errors";
import { CurrentSession, myOrgs, requireOrg } from "@/server/effect/member";
import { Database, Habitat } from "@/server/effect/services";
import { OrgStreams } from "@/server/stream";
import { fakeSpaceReads } from "./fakeSpaceReads";

const ORG = "did:web:org.example";
const MEMBER = "did:plc:member";

// A deployment whose org stream answers `state` for every group, and groups
// that hold a membership record for the member when listed in `pearSpaces`
// (which pear's listSpaces also lists).
function run<A>(
  effect: Effect.Effect<A, unknown, any>,
  opts: { state: "live" | "behind" | "unconnected"; pearSpaces: string[] },
) {
  const calls = { listSpaces: 0 };
  const habitat = {
    xrpc: () => {
      calls.listSpaces++;
      return Effect.succeed({
        spaces: opts.pearSpaces.map((org) => ({
          space: `at:space/${org}/org.atgrp.members/self`,
        })),
      });
    },
  };
  return Effect.runPromiseExit(
    effect.pipe(
      // The membership record is read from the group's host with a space
      // credential.
      Effect.provide(
        fakeSpaceReads({
          getRecord: (_did, _space, repo) =>
            Effect.succeed(
              opts.pearSpaces.includes(repo)
                ? { roles: ["member"] }
                : undefined,
            ),
        }),
      ),
      Effect.provideService(
        OrgStreams,
        OrgStreams.of({
          follow: () => Effect.succeed(opts.state),
          awaitRecord: () => Effect.succeed(true),
        }),
      ),
      Effect.provideService(Database, getDb(env)),
      Effect.provideService(Habitat, habitat as never),
      Effect.provideService(CurrentSession, {
        data: { did: MEMBER },
        update: () => Effect.void,
        clear: Effect.void,
      } as never),
    ) as Effect.Effect<A, unknown, never>,
  ).then((exit) => ({ exit, calls }));
}

describe("a removed member of a group this deployment isn't connected to", () => {
  const db = getDb(env);
  beforeEach(async () => {
    await db.delete(memberships);
    // Synced while they were still a member; no stream ever deletes the row.
    await upsertMembershipStatement(db, {
      orgDid: ORG,
      memberDid: MEMBER,
      roles: ["member"],
    });
  });

  it("is refused by requireOrg, not let in on the stale row", async () => {
    const { exit } = await run(requireOrg(ORG), {
      state: "unconnected",
      pearSpaces: [],
    });
    expect(Exit.isFailure(exit)).toBe(true);
    expect(JSON.stringify(exit)).toContain(new NotAMember({ org: ORG })._tag);
    // The stale row is gone too.
    expect(await isMemberOf(db, ORG, MEMBER)).toBe(false);
  });

  it("no longer sees the group in their list", async () => {
    const { exit } = await run(myOrgs(), {
      state: "unconnected",
      pearSpaces: [],
    });
    expect(Exit.isSuccess(exit) && exit.value).toEqual([]);
  });

  it("still gets in while the group's record says they belong", async () => {
    const { exit, calls } = await run(requireOrg(ORG), {
      state: "unconnected",
      pearSpaces: [ORG],
    });
    expect(Exit.isSuccess(exit)).toBe(true);
    // Only this group's record is read: pear isn't asked for every group
    // the member is in.
    expect(calls.listSpaces).toBe(0);
  });

  it("is let in, and synced, when they joined since the last sync", async () => {
    await db.delete(memberships);
    const { exit, calls } = await run(requireOrg(ORG), {
      state: "live",
      pearSpaces: [ORG],
    });
    expect(Exit.isSuccess(exit)).toBe(true);
    expect(calls.listSpaces).toBe(0);
    expect(await isMemberOf(db, ORG, MEMBER)).toBe(true);
  });

  it("is let in on the synced row when the stream is live", async () => {
    const { exit } = await run(requireOrg(ORG), {
      state: "live",
      pearSpaces: [],
    });
    expect(Exit.isSuccess(exit)).toBe(true);
  });
});
