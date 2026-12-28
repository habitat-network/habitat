import type { DidString, SpaceRefString } from "@atproto/syntax";
import { Effect, Layer } from "effect";
import { describe, expect, it } from "vitest";
import { HabitatError } from "@/server/effect/errors";
import { explorerSpacePolicy } from "@/server/explorer/policy.server";
import { Xrpc, type XrpcClient } from "@/server/xrpc/client";
import {
  type CredentialReads,
  SpaceCredentials,
} from "@/server/xrpc/credential";
import { fakeHosts } from "./fakeHosts";

const MEMBER = "did:plc:alice" as DidString;
const ORG = "did:web:org.example";
const SPACE = `at:space/${ORG}/com.example.things/abc` as SpaceRefString;

const refused = (nsid: string) =>
  new HabitatError({ nsid, status: 400, error: "NotAuthorized", message: "" });

// World is what the fake hosts answer: each XRPC method the member calls
// (by NSID) and each record the authority's repo holds in the space (by
// collection). A method or collection that isn't there is refused.
interface World {
  methods: Record<string, unknown>;
  records: Record<string, { rkey: string; value: unknown }[]>;
}

function run(world: World) {
  const calls: string[] = [];
  const client = (as: string, proxy: string): XrpcClient =>
    ({
      did: MEMBER,
      call: (method: { nsid: string }) => {
        calls.push(`${as} ${proxy} ${method.nsid}`);
        return method.nsid in world.methods
          ? Effect.succeed(world.methods[method.nsid])
          : Effect.fail(refused(method.nsid));
      },
      via: () => client(as, "host"),
    }) as unknown as XrpcClient;
  const xrpc = Xrpc.of({
    asUser: () => client("user", "none"),
    asGroup: () => client("group", "none"),
  });
  const reads = {
    raw: (repo: DidString) => ({
      listRecords: (_space: SpaceRefString, collection?: string) => {
        calls.push(`credential ${repo} listRecords ${collection}`);
        const records = world.records[collection ?? ""];
        return records
          ? Effect.succeed({
              records: records.map((r) => ({
                collection,
                rkey: r.rkey,
                cid: "cid",
                value: r.value,
              })),
            })
          : Effect.fail(refused("com.atproto.space.listRecords"));
      },
      getRecord: (at: { collection: string; rkey: string }) => {
        calls.push(`credential ${repo} getRecord ${at.collection}`);
        const record = world.records[at.collection]?.find(
          (r) => r.rkey === at.rkey,
        );
        return record
          ? Effect.succeed({ uri: "", cid: "cid", value: record.value })
          : Effect.fail(refused("com.atproto.space.getRecord"));
      },
    }),
  } as unknown as CredentialReads;
  const credentials = SpaceCredentials.of({
    asUser: () => reads,
    asGroup: () => {
      throw new Error("the explorer never reads as the group");
    },
  });
  const result = Effect.runPromise(
    explorerSpacePolicy(MEMBER, SPACE).pipe(
      Effect.provide(
        Layer.mergeAll(
          Layer.succeed(Xrpc, xrpc),
          Layer.succeed(SpaceCredentials, credentials),
          fakeHosts,
        ),
      ),
    ),
  );
  return { result, calls };
}

describe("explorerSpacePolicy", () => {
  it("summarizes a group policy by the roles it grants anything", async () => {
    const { result, calls } = run({
      methods: {
        "com.atproto.space.getSpace": {
          space: SPACE,
          policy: {
            $type: "org.atgrp.policy",
            grants: [
              { role: "member", read: true },
              { role: "admin", permissions: ["space:update"] },
              { role: "guest" },
            ],
          },
        },
      },
      records: {},
    });
    const policy = await result;
    expect(policy?.source).toBe("getSpace");
    expect(policy?.type).toBe("org.atgrp.policy");
    expect(policy?.summary).toEqual({
      kind: "roles",
      publicRead: false,
      roles: [
        { role: "member", read: true, write: false, permissions: [] },
        {
          role: "admin",
          read: false,
          write: false,
          permissions: ["space:update"],
        },
      ],
    });
    expect(JSON.parse(policy!.json).grants).toHaveLength(3);
    expect(calls).toEqual(["user none com.atproto.space.getSpace"]);
  });

  it("falls back to the published policy record", async () => {
    const { result, calls } = run({
      methods: {},
      records: {
        "com.atproto.space.policy": [
          {
            rkey: "self",
            value: {
              policy: { $type: "com.atproto.personalspace.policy" },
            },
          },
        ],
      },
    });
    const policy = await result;
    expect(policy?.source).toBe("published");
    expect(policy?.summary).toEqual({ kind: "personal" });
    expect(calls).toEqual([
      "user none com.atproto.space.getSpace",
      `credential ${ORG} getRecord com.atproto.space.policy`,
    ]);
  });

  it("is null when the member can read neither", async () => {
    const { result } = run({ methods: {}, records: {} });
    expect(await result).toBeNull();
  });

  it("lists a relationspace's related users at the group host", async () => {
    const { result, calls } = run({
      methods: {
        "com.atproto.space.getSpace": {
          space: SPACE,
          policy: { $type: "network.habitat.relationspace.policy" },
        },
        "network.habitat.relationship.listRelations": {
          relations: [
            {
              $type:
                "network.habitat.relationship.listRelations#userRelationView",
              uri: "at://x/1",
              subject: "did:plc:bob",
              access: [
                "read",
                "create",
                "update",
                "delete",
                "manage:update",
                "manage:delete",
              ],
              object: SPACE,
            },
            {
              $type:
                "network.habitat.relationship.listRelations#userRelationView",
              uri: "at://x/2",
              subject: "did:plc:bob",
              access: ["read", "create", "update", "delete"],
              object: SPACE,
            },
            {
              $type:
                "network.habitat.relationship.listRelations#spaceRelationView",
              uri: "at://x/3",
              subject: `at:space/${ORG}/org.atgrp.members/self`,
              subjectAccess: "read",
              access: ["read"],
              object: SPACE,
            },
          ],
        },
      },
      records: {},
    });
    expect((await result)?.summary).toEqual({
      kind: "relation",
      people: ["did:plc:bob"],
      linkedSpaces: 1,
    });
    expect(calls).toContain(
      "user host network.habitat.relationship.listRelations",
    );
  });

  it("reads a memberspace's published members when it can't list them", async () => {
    const { result } = run({
      methods: {
        "com.atproto.space.getSpace": {
          space: SPACE,
          policy: {
            $type: "com.atproto.memberspace.policy",
            publicRead: true,
            publishMembers: true,
          },
        },
      },
      records: {
        "com.atproto.memberspace.member": [
          { rkey: "did:plc:bob", value: { read: true, write: true } },
          { rkey: "did:plc:carol", value: { read: true, write: false } },
        ],
      },
    });
    expect((await result)?.summary).toEqual({
      kind: "member",
      publicRead: true,
      people: ["did:plc:bob", "did:plc:carol"],
    });
  });
});
