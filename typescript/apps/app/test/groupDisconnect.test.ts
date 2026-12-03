import { env } from "cloudflare:workers";
import { Effect, Exit } from "effect";
import { beforeEach, describe, expect, it } from "vitest";
import {
  deleteGroupConnection,
  getDb,
  isConnected,
  upsertGroupConnection,
} from "@/db";
import { Database, OAuth } from "@/server/effect/services";
import { disconnectGroup } from "@/server/groups";

const ORG = "did:web:org.example";
const ALICE = "did:plc:alice";
const BOB = "did:plc:bob";

// revoked lists the group sessions revoked, as "member:group".
const revoked: string[] = [];
const oauth = {
  forMember: (member: string) => ({
    revoke: async (did: string) => void revoked.push(`${member}:${did}`),
  }),
};

const run = <A, E>(effect: Effect.Effect<A, E, Database | OAuth>) =>
  Effect.runPromiseExit(
    effect.pipe(
      Effect.provideService(Database, getDb(env)),
      Effect.provideService(OAuth, oauth as never),
    ),
  );

describe("disconnecting a group", () => {
  const db = getDb(env);
  beforeEach(async () => {
    revoked.length = 0;
    for (const member of [ALICE, BOB]) {
      await deleteGroupConnection(db, ORG, member);
      await upsertGroupConnection(db, {
        orgDid: ORG,
        memberDid: member,
        name: "Org",
      });
    }
  });

  it("revokes the member's own session of the group and forgets their connection", async () => {
    const exit = await run(disconnectGroup(ALICE, ORG));
    expect(Exit.isSuccess(exit)).toBe(true);
    expect(revoked).toEqual([`${ALICE}:${ORG}`]);
    expect(await isConnected(db, ORG, ALICE)).toBe(false);
  });

  it("leaves other members' connections alone", async () => {
    await run(disconnectGroup(ALICE, ORG));
    expect(await isConnected(db, ORG, BOB)).toBe(true);
  });
});
