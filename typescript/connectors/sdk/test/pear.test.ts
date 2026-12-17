import { describe, expect, it } from "vitest";

import {
  createPearApi,
  MEMBERSPACE_POLICY,
  PearError,
  PUT_BATCH,
  RELATIONSPACE_POLICY,
} from "../src/pear.ts";

const GROUP = "did:plc:group" as const;
const SPACE = `at:space/${GROUP}/network.habitat.connector.reference.channel/c1`;

interface Call {
  method: string;
  httpMethod: string;
  query: URLSearchParams;
  body: any;
}

type Responder = (call: Call) => { status?: number; json?: unknown } | undefined;

function recordingFetch(respond: Responder = () => undefined) {
  const calls: Call[] = [];
  const fetchHandler = async (path: string, init: RequestInit) => {
    const url = new URL(path, "https://pear.test");
    const call: Call = {
      method: url.pathname.replace(/^\/xrpc\//, ""),
      httpMethod: init.method ?? "GET",
      query: url.searchParams,
      body: typeof init.body === "string" ? JSON.parse(init.body) : undefined,
    };
    calls.push(call);
    const out = respond(call) ?? {};
    return new Response(out.json === undefined ? "" : JSON.stringify(out.json), {
      status: out.status ?? 200,
      headers: { "content-type": "application/json" },
    });
  };
  return { calls, fetchHandler };
}

const xrpcError = (error: string, status = 400) => ({ status, json: { error } });

describe("createClosedSpace", () => {
  it("sends a memberspace policy and returns pear's uri", async () => {
    const { calls, fetchHandler } = recordingFetch(() => ({ json: { space: SPACE } }));
    const pear = createPearApi(fetchHandler, GROUP);
    const uri = await pear.createClosedSpace("network.habitat.connector.reference.channel", "c1");
    expect(uri).toBe(SPACE);
    expect(calls).toHaveLength(1);
    expect(calls[0]!.method).toBe("com.atproto.space.createSpace");
    expect(calls[0]!.httpMethod).toBe("POST");
    expect(calls[0]!.body).toEqual({
      spaceType: "network.habitat.connector.reference.channel",
      skey: "c1",
      policy: { $type: MEMBERSPACE_POLICY },
    });
  });

  it("maps SpaceAlreadyExists to the constructed at:space uri", async () => {
    const { fetchHandler } = recordingFetch(() => xrpcError("SpaceAlreadyExists"));
    const pear = createPearApi(fetchHandler, GROUP);
    const uri = await pear.createClosedSpace("network.habitat.connector.reference.channel", "c1");
    expect(uri).toBe(SPACE);
  });

  it("throws PearError with status and name on other errors", async () => {
    const { fetchHandler } = recordingFetch(() => ({
      status: 403,
      json: { error: "NotAuthorized", message: "no" },
    }));
    const pear = createPearApi(fetchHandler, GROUP);
    const err = await pear.createClosedSpace("a.b.c", "k").catch((e) => e);
    expect(err).toBeInstanceOf(PearError);
    expect(err.status).toBe(403);
    expect(err.error).toBe("NotAuthorized");
  });
});

describe("deleteSpace", () => {
  it("treats SpaceNotFound as done", async () => {
    const { calls, fetchHandler } = recordingFetch(() => xrpcError("SpaceNotFound"));
    await createPearApi(fetchHandler, GROUP).deleteSpace(SPACE);
    expect(calls[0]!.body).toEqual({ space: SPACE });
  });
});

describe("setMembers", () => {
  const did = (i: number) => `did:plc:u${i}` as const;

  it("computes add and remove sets", async () => {
    const { calls, fetchHandler } = recordingFetch((c) =>
      c.method === "com.atproto.memberspace.listMembers"
        ? {
            json: {
              members: [
                { did: did(1), read: true, write: false },
                { did: did(2), read: true, write: false },
              ],
            },
          }
        : undefined,
    );
    await createPearApi(fetchHandler, GROUP).setMembers(SPACE, [did(2), did(3)]);
    expect(calls.map((c) => c.method)).toEqual([
      "com.atproto.memberspace.listMembers",
      "com.atproto.memberspace.putMembers",
      "com.atproto.memberspace.removeMembers",
    ]);
    expect(calls[0]!.httpMethod).toBe("GET");
    expect(calls[0]!.query.get("space")).toBe(SPACE);
    expect(calls[1]!.body).toEqual({
      space: SPACE,
      members: [{ did: did(3), read: true, write: false }],
    });
    expect(calls[2]!.body).toEqual({ space: SPACE, dids: [did(1)] });
  });

  it("batches 250 adds into 100/100/50", async () => {
    const { calls, fetchHandler } = recordingFetch((c) =>
      c.method === "com.atproto.memberspace.listMembers" ? { json: { members: [] } } : undefined,
    );
    const readers = Array.from({ length: 250 }, (_, i) => did(i));
    await createPearApi(fetchHandler, GROUP).setMembers(SPACE, readers);
    const puts = calls.filter((c) => c.method === "com.atproto.memberspace.putMembers");
    expect(puts.map((c) => c.body.members.length)).toEqual([100, 100, 50]);
    expect(puts.flatMap((c) => c.body.members.map((m: any) => m.did))).toEqual(readers);
    expect(calls.some((c) => c.method === "com.atproto.memberspace.removeMembers")).toBe(false);
  });

  it("never removes or adds the space's authority", async () => {
    const { calls, fetchHandler } = recordingFetch((c) =>
      c.method === "com.atproto.memberspace.listMembers"
        ? { json: { members: [{ did: GROUP, read: true, write: true }] } }
        : undefined,
    );
    await createPearApi(fetchHandler, GROUP).setMembers(SPACE, []);
    expect(calls.map((c) => c.method)).toEqual(["com.atproto.memberspace.listMembers"]);
  });

  it("does nothing when readers already match", async () => {
    const { calls, fetchHandler } = recordingFetch(() => ({
      json: { members: [{ did: did(1), read: true, write: false }] },
    }));
    await createPearApi(fetchHandler, GROUP).setMembers(SPACE, [did(1)]);
    expect(calls).toHaveLength(1);
  });
});

describe("putRecords", () => {
  const records = (n: number) =>
    Array.from({ length: n }, (_, i) => ({
      collection: "network.habitat.connector.reference.message",
      rkey: `m${i}`,
      value: { text: `hi ${i}` },
    }));

  it("sends applyWrites creates in batches of PUT_BATCH", async () => {
    const { calls, fetchHandler } = recordingFetch(() => ({ json: { results: [] } }));
    await createPearApi(fetchHandler, GROUP).putRecords(SPACE, records(PUT_BATCH + 5));
    expect(calls.map((c) => c.body.writes.length)).toEqual([PUT_BATCH, 5]);
    expect(calls[0]!.method).toBe("com.atproto.space.applyWrites");
    expect(calls[0]!.body.space).toBe(SPACE);
    expect(calls[0]!.body.repo).toBe(GROUP);
    expect(calls[0]!.body.writes[0]).toEqual({
      $type: "com.atproto.space.applyWrites#create",
      collection: "network.habitat.connector.reference.message",
      rkey: "m0",
      value: { text: "hi 0" },
    });
  });

  it("retries a batch of existing records as updates", async () => {
    const { calls, fetchHandler } = recordingFetch((c) =>
      c.body.writes[0].$type.endsWith("#create") ? xrpcError("RecordAlreadyExists", 409) : undefined,
    );
    await createPearApi(fetchHandler, GROUP).putRecords(SPACE, records(2));
    expect(calls.map((c) => c.body.writes[0].$type)).toEqual([
      "com.atproto.space.applyWrites#create",
      "com.atproto.space.applyWrites#update",
    ]);
  });

  it("falls back to putRecord for a mixed batch", async () => {
    const { calls, fetchHandler } = recordingFetch((c) => {
      if (c.method !== "com.atproto.space.applyWrites") return { json: { uri: "x", cid: "y" } };
      return c.body.writes[0].$type.endsWith("#create")
        ? xrpcError("RecordAlreadyExists", 409)
        : xrpcError("RecordNotFound");
    });
    await createPearApi(fetchHandler, GROUP).putRecords(SPACE, records(2));
    const puts = calls.filter((c) => c.method === "com.atproto.space.putRecord");
    expect(puts.map((c) => c.body)).toEqual(
      records(2).map((r) => ({
        space: SPACE,
        repo: GROUP,
        collection: r.collection,
        rkey: r.rkey,
        record: r.value,
      })),
    );
  });
});

describe("deleteRecords", () => {
  const keys = [
    { collection: "a.b.c", rkey: "1" },
    { collection: "a.b.c", rkey: "2" },
  ];

  it("sends applyWrites deletes", async () => {
    const { calls, fetchHandler } = recordingFetch(() => ({ json: { results: [] } }));
    await createPearApi(fetchHandler, GROUP).deleteRecords(SPACE, keys);
    expect(calls).toHaveLength(1);
    expect(calls[0]!.body.writes).toEqual(
      keys.map((k) => ({ $type: "com.atproto.space.applyWrites#delete", ...k })),
    );
  });

  it("falls back to deleteRecord when a record is already gone", async () => {
    const { calls, fetchHandler } = recordingFetch((c) =>
      c.method === "com.atproto.space.applyWrites" ? xrpcError("RecordNotFound") : { json: {} },
    );
    await createPearApi(fetchHandler, GROUP).deleteRecords(SPACE, keys);
    expect(calls.filter((c) => c.method === "com.atproto.space.deleteRecord")).toHaveLength(2);
  });

  it("treats SpaceNotFound as done", async () => {
    const { calls, fetchHandler } = recordingFetch(() => xrpcError("SpaceNotFound"));
    await createPearApi(fetchHandler, GROUP).deleteRecords(SPACE, keys);
    expect(calls).toHaveLength(1);
  });
});

describe("listRecords and listMembers", () => {
  it("follows cursors with GET query params", async () => {
    const { calls, fetchHandler } = recordingFetch((c) =>
      c.query.get("cursor")
        ? { json: { records: [{ rkey: "b", cid: "c2", value: { n: 2 } }] } }
        : { json: { records: [{ rkey: "a", cid: "c1", value: { n: 1 } }], cursor: "next" } },
    );
    const out = await createPearApi(fetchHandler, GROUP).listRecords(SPACE, "a.b.c");
    expect(out).toEqual([
      { rkey: "a", value: { n: 1 } },
      { rkey: "b", value: { n: 2 } },
    ]);
    expect(calls[0]!.httpMethod).toBe("GET");
    expect(calls[0]!.query.get("repo")).toBe(GROUP);
    expect(calls[0]!.query.get("collection")).toBe("a.b.c");
    expect(calls[1]!.query.get("cursor")).toBe("next");
  });

  it("listMembers returns member DIDs", async () => {
    const { fetchHandler } = recordingFetch(() => ({
      json: { members: [{ did: "did:plc:a", read: true, write: false }] },
    }));
    expect(await createPearApi(fetchHandler, GROUP).listMembers(SPACE)).toEqual(["did:plc:a"]);
  });
});

describe("createRelationSpace", () => {
  it("sends a relationspace policy; an existing space is not an error", async () => {
    const { calls, fetchHandler } = recordingFetch(() => xrpcError("SpaceAlreadyExists"));
    const pear = createPearApi(fetchHandler, GROUP);
    const uri = await pear.createRelationSpace("network.habitat.connector.github.repo", "r1");
    expect(uri).toBe(`at:space/${GROUP}/network.habitat.connector.github.repo/r1`);
    expect(calls[0]!.body).toEqual({
      spaceType: "network.habitat.connector.github.repo",
      skey: "r1",
      policy: { $type: RELATIONSPACE_POLICY },
    });
  });
});

describe("setReadRelations", () => {
  const did = (i: number) => `did:plc:u${i}` as const;
  const REPO = `at:space/${GROUP}/network.habitat.connector.github.repo/r1`;
  const TEAM = (n: number) => `at:space/${GROUP}/network.habitat.connector.github.team/t${n}`;

  it("adds missing read relations, then removes every other relation", async () => {
    const { calls, fetchHandler } = recordingFetch((call) => {
      if (call.method !== "network.habitat.relationship.listRelations") return undefined;
      return {
        json: {
          relations: [
            // kept: wanted, read only
            { uri: "at://u2", subject: did(2), access: ["read"], object: REPO },
            { uri: "at://t1", subject: TEAM(1), subjectAccess: "read", access: ["read"], object: REPO },
            // removed: not wanted
            { uri: "at://u9", subject: did(9), access: ["read"], object: REPO },
            { uri: "at://t9", subject: TEAM(9), subjectAccess: "read", access: ["read"], object: REPO },
            // removed: wanted, but grants more than read
            { uri: "at://u3", subject: did(3), access: ["read", "update"], object: REPO },
          ],
        },
      };
    });
    await createPearApi(fetchHandler, GROUP).setReadRelations(REPO, {
      users: [did(2), did(3), did(4)],
      spaces: [TEAM(1), TEAM(2)],
    });
    expect(calls[0]!.query.get("space")).toBe(REPO);
    const writes = calls.slice(1).map((c) => [c.method.split(".").pop(), c.body]);
    expect(writes).toEqual([
      ["setUserRelation", { space: REPO, subject: did(3), access: ["read"] }],
      ["setUserRelation", { space: REPO, subject: did(4), access: ["read"] }],
      [
        "setSpaceRelation",
        { space: REPO, subject: TEAM(2), subjectAccess: "read", access: ["read"] },
      ],
      ["deleteRelation", { uri: "at://u9" }],
      ["deleteRelation", { uri: "at://t9" }],
    ]);
  });
});
