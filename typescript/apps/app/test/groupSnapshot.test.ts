import { Effect, Layer } from "effect";
import { describe, expect, it } from "vitest";
import * as atgrp from "internal/atgrp";
import { GroupSnapshots, groupSnapshot } from "@/server/groupSnapshot";
import { roster } from "@/server/groups";
import { fakeSpaceReads } from "./fakeSpaceReads";

const ORG = "did:web:org.example";
const MEMBER = "did:plc:alice";

// The group's members space: three memberships.
const MEMBERSHIPS = [
  { rkey: "did:plc:alice", roles: ["admin", "member"] },
  { rkey: "did:plc:bob", roles: ["member"] },
  { rkey: "did:plc:carol", roles: ["member"] },
];

// reads counts the reads each request makes of the group's host.
function hostWithCounts() {
  const counts = { roles: 0, memberships: 0, records: 0 };
  const layer = fakeSpaceReads({
    listRecords: (_did, space, repo, collection) => {
      expect(space).toBe(atgrp.membersSpace(ORG));
      expect(repo).toBe(ORG);
      if (collection === atgrp.ROLE_COLLECTION) {
        counts.roles++;
        return Effect.succeed([
          { uri: "", cid: "", rkey: "admin", value: { displayName: "Admin" } },
          { uri: "", cid: "", rkey: "member", value: {} },
        ] as never);
      }
      counts.memberships++;
      return Effect.succeed(
        MEMBERSHIPS.map((m) => ({
          uri: "",
          cid: "",
          rkey: m.rkey,
          value: { roles: m.roles, createdAt: "2026-01-01T00:00:00Z" },
        })) as never,
      );
    },
    // The roster is the group's membership records alone: no member's
    // confirmation is read from their own repo.
    getRecord: () => {
      counts.records++;
      return Effect.succeed(undefined);
    },
  });
  return { counts, layer: GroupSnapshots.layer.pipe(Layer.provide(layer)) };
}

describe("GroupSnapshot", () => {
  it("reads the roles and memberships once per request", async () => {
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
    expect(out.memberships.map((m) => m.did)).toEqual(
      MEMBERSHIPS.map((m) => m.rkey),
    );
    // Every membership record is a member, with no read of their own repo.
    expect(out.members.map((m) => m.did)).toEqual(
      MEMBERSHIPS.map((m) => m.rkey),
    );
    expect(out.count).toBe(3);
    expect(counts).toEqual({ roles: 1, memberships: 1, records: 0 });
  });

  it("reads afresh in the next request", async () => {
    const { counts, layer } = hostWithCounts();
    const request = groupSnapshot(MEMBER, ORG).pipe(
      Effect.flatMap((s) => s.memberships),
      Effect.provide(layer),
    );
    await Effect.runPromise(request);
    await Effect.runPromise(request);
    expect(counts.memberships).toBe(2);
  });
});
