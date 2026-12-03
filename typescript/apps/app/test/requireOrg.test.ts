import { env } from "cloudflare:workers";
import { Effect, Exit } from "effect";
import { beforeEach, describe, expect, it } from "vitest";
import { getDb, upsertConnectedOrg } from "@/db";
import { connectedOrgs, memberships } from "@/db/schema";
import { upsertMembershipStatement } from "@/db/memberships";
import { NotAMember } from "@/server/effect/errors";
import { CurrentSession, myOrgs, requireOrg } from "@/server/effect/member";
import { Database, Habitat } from "@/server/effect/services";
import { OrgStreams } from "@/server/stream";
import { fakeSpaceReads } from "./fakeSpaceReads";

const ORG = "did:web:org.example";
const OTHER = "did:web:other.example";
const MEMBER = "did:plc:member";

// run runs effect as MEMBER against a pear that must not be asked anything
// (reads come from D1 alone), counting the streams it wakes.
function run<A>(effect: Effect.Effect<A, unknown, any>) {
  const calls = { pear: 0, woken: [] as string[] };
  const ask = () => {
    calls.pear++;
    return Effect.die(new Error("pear was asked"));
  };
  return Effect.runPromiseExit(
    effect.pipe(
      Effect.provide(fakeSpaceReads({ getRecord: ask, listRecords: ask })),
      Effect.provideService(
        OrgStreams,
        OrgStreams.of({
          wake: (org) => Effect.sync(() => void calls.woken.push(org)),
          awaitRecord: () => Effect.succeed(true),
        }),
      ),
      Effect.provideService(Database, getDb(env)),
      Effect.provideService(Habitat, { xrpc: ask, call: ask } as never),
      Effect.provideService(CurrentSession, {
        data: { did: MEMBER },
        update: () => Effect.void,
        clear: Effect.void,
      } as never),
    ) as Effect.Effect<A, unknown, never>,
  ).then((exit) => ({ exit, calls }));
}

describe("reading memberships", () => {
  const db = getDb(env);
  beforeEach(async () => {
    await db.delete(memberships);
    await db.delete(connectedOrgs);
    await upsertMembershipStatement(db, {
      orgDid: ORG,
      memberDid: MEMBER,
      roles: ["member"],
    });
    await upsertConnectedOrg(db, {
      orgDid: ORG,
      name: "Org",
      connectedBy: MEMBER,
    });
  });

  it("lets a member in on their synced row, and wakes the stream", async () => {
    const { exit, calls } = await run(requireOrg(ORG));
    expect(Exit.isSuccess(exit)).toBe(true);
    expect(calls).toEqual({ pear: 0, woken: [ORG] });
  });

  it("refuses someone with no row, without asking pear", async () => {
    const { exit, calls } = await run(requireOrg(OTHER));
    expect(JSON.stringify(exit)).toContain(new NotAMember({ org: OTHER })._tag);
    expect(calls.pear).toBe(0);
  });

  it("lists the member's groups from D1 and wakes the connected ones", async () => {
    await upsertMembershipStatement(db, {
      orgDid: OTHER,
      memberDid: MEMBER,
      roles: ["member"],
    });
    const { exit, calls } = await run(myOrgs());
    expect(Exit.isSuccess(exit) && [...exit.value].sort()).toEqual([
      ORG,
      OTHER,
    ]);
    expect(calls).toEqual({ pear: 0, woken: [ORG] });
  });
});
