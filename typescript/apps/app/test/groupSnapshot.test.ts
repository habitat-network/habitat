import { env } from "cloudflare:workers";
import { Effect, Layer } from "effect";
import { beforeEach, describe, expect, it } from "vitest";
import * as atgrp from "internal/atgrp";
import { getDb } from "@/db";
import { Database } from "@/server/effect/services";
import { GroupSnapshots, groupSnapshot } from "@/server/groupSnapshot";
import { roster } from "@/server/groups";
import { fakeSpaceReads } from "./fakeSpaceReads";
import { seedMemberships } from "./seedMemberships";

const ORG = "did:web:org.example";
const MEMBER = "did:plc:alice";

// The group's membership records, as its stream synced them into D1.
const MEMBERSHIPS = [
  { rkey: "did:plc:alice", roles: ["admin", "member"] },
  { rkey: "did:plc:bob", roles: ["member"] },
  { rkey: "did:plc:carol", roles: ["member"] },
];

// hostWithCounts counts the reads each request makes of the group's host:
// only its role records are read there.
function hostWithCounts() {
  const counts = { roles: 0, other: 0 };
  const layer = fakeSpaceReads({
    listRecords: (_did, space, repo, collection) => {
      expect(space).toBe(atgrp.membersSpace(ORG));
      expect(repo).toBe(ORG);
      if (collection !== atgrp.ROLE_COLLECTION) {
        counts.other++;
        return Effect.succeed([]);
      }
      counts.roles++;
      return Effect.succeed([
        { uri: "", cid: "", rkey: "admin", value: { displayName: "Admin" } },
        { uri: "", cid: "", rkey: "member", value: {} },
      ] as never);
    },
    getRecord: () => {
      counts.other++;
      return Effect.succeed(undefined);
    },
  });
  return {
    counts,
    layer: GroupSnapshots.layer.pipe(
      Layer.provide(layer),
      Layer.provide(Layer.succeed(Database, getDb(env))),
    ),
  };
}

describe("GroupSnapshot", () => {
  beforeEach(() =>
    seedMemberships(
      ORG,
      MEMBERSHIPS.map((m) => ({
        rkey: m.rkey,
        value: { roles: m.roles, createdAt: "2026-01-01T00:00:00Z" },
      })),
    ),
  );

  it("reads the roles once per request, and the roster from D1", async () => {
    const { counts, layer } = hostWithCounts();
    // What a members page asks for, several times over, in one request.
    const request = Effect.gen(function* () {
      const snapshot = yield* groupSnapshot(MEMBER, ORG);
      const again = yield* groupSnapshot(MEMBER, ORG);
      const [roles, memberships, members, count] = yield* Effect.all(
        [
          snapshot.roles,
          again.memberships,
          roster(MEMBER, ORG),
          roster(MEMBER, ORG).pipe(Effect.map((m) => m.length)),
        ],
        { concurrency: "unbounded" },
      );
      return { roles, memberships, members, count };
    });
    const out = await Effect.runPromise(request.pipe(Effect.provide(layer)));
    expect(out.roles.map((r) => r.id)).toEqual(["admin", "member"]);
    expect(out.memberships.map((m) => m.did).sort()).toEqual(
      MEMBERSHIPS.map((m) => m.rkey),
    );
    expect(out.memberships.find((m) => m.did === MEMBER)).toMatchObject({
      roles: ["admin", "member"],
      createdAt: "2026-01-01T00:00:00Z",
    });
    expect(out.members).toHaveLength(3);
    expect(out.count).toBe(3);
    // Nothing but the role records is read from the group's host.
    expect(counts).toEqual({ roles: 1, other: 0 });
  });

  it("reads afresh in the next request", async () => {
    const { counts, layer } = hostWithCounts();
    const request = groupSnapshot(MEMBER, ORG).pipe(
      Effect.flatMap((s) => s.roles),
      Effect.provide(layer),
    );
    await Effect.runPromise(request);
    await Effect.runPromise(request);
    expect(counts.roles).toBe(2);
  });
});
