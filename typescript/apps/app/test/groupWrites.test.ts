import { env } from "cloudflare:test";
import { org } from "api";
import { Effect, Exit, Layer } from "effect";
import { http, HttpResponse } from "msw";
import { setupServer } from "msw/node";
import {
  afterAll,
  afterEach,
  beforeAll,
  beforeEach,
  describe,
  expect,
  it,
  vi,
} from "vitest";
import { deleteConnectedOrg, getDb, upsertConnectedOrg } from "@/db";
import {
  AppEnv,
  Database,
  Habitat,
  makeHabitat,
} from "@/server/effect/services";
import { createGroupSpace } from "@/server/groupSpaces";
import {
  deleteGroupRecord,
  ensureInbox,
  joinAtgrp,
  putGroupRecord,
} from "@/server/groupWrites";
import { managers, TEST_DID_HEADER, TEST_MANAGER_HEADER } from "./fakeOAuth";

vi.mock("../src/server/oauth", () => import("./fakeOAuth"));

const ORG = "did:web:org.example";
const MEMBER = "did:web:alice.example";
const META = `at:space/${ORG}/org.atgrp.meta/self`;

interface Call {
  path: string;
  as: string | null;
  manager: string | null;
  body: Record<string, unknown> | null;
}

const server = setupServer();
let calls: Call[] = [];
beforeAll(() => server.listen({ onUnhandledRequest: "error" }));
beforeEach(async () => {
  calls = [];
  managers.clear();
  await deleteConnectedOrg(getDb(env), ORG);
});
afterEach(() => server.resetHandlers());
afterAll(() => server.close());

const CID = "bafyreie5737gdxlw5i64vzichcalba3z2v5n6icifvx5xytvske7mr3hpm";

// What pear answers a successful write with, by method.
const OK: Record<string, object> = {
  "/xrpc/com.atproto.space.putRecord": {
    uri: `${META}/${ORG}/org.atgrp.about/self`,
    cid: CID,
  },
  "/xrpc/com.atproto.space.createSpace": {
    space: `at:space/${MEMBER}/org.atgrp.inbox/self`,
  },
  "/xrpc/org.atgrp.requestJoin": { status: "admitted" },
};

// answer records every call to pear and answers it with respond's result,
// or a successful write.
function answer(respond: (path: string) => Response | undefined = () => {}) {
  server.use(
    http.all("http://pds.test/xrpc/*", async ({ request }) => {
      const path = new URL(request.url).pathname;
      const text = request.method === "POST" ? await request.text() : "";
      calls.push({
        path,
        as: request.headers.get(TEST_DID_HEADER),
        manager: request.headers.get(TEST_MANAGER_HEADER),
        body: text ? (JSON.parse(text) as Record<string, unknown>) : null,
      });
      return respond(path) ?? HttpResponse.json(OK[path] ?? {});
    }),
  );
}

const run = <A, E>(effect: Effect.Effect<A, E, AppEnv | Database | Habitat>) =>
  Effect.runPromiseExit(
    effect.pipe(
      Effect.provide(
        Layer.mergeAll(
          Layer.succeed(AppEnv, env),
          Layer.succeed(Database, getDb(env)),
          Layer.succeed(Habitat, makeHabitat(env)),
        ),
      ),
    ),
  );

describe("putGroupRecord", () => {
  it("writes as the group through the session the member authorized", async () => {
    managers.add(`${MEMBER}|${ORG}`);
    answer();
    const exit = await run(
      putGroupRecord(MEMBER, ORG, META, org.atgrp.about.main, "self", {
        displayName: "Gardeners",
      }),
    );
    expect(Exit.isSuccess(exit)).toBe(true);
    expect(calls).toEqual([
      {
        path: "/xrpc/com.atproto.space.putRecord",
        as: ORG,
        manager: MEMBER,
        body: {
          space: META,
          repo: ORG,
          collection: "org.atgrp.about",
          rkey: "self",
          record: { $type: "org.atgrp.about", displayName: "Gardeners" },
        },
      },
    ]);
  });

  it("fails NotManaging, without writing, when the member hasn't authorized a session", async () => {
    answer();
    const exit = await run(
      putGroupRecord(MEMBER, ORG, META, org.atgrp.about.main, "self", {
        displayName: "Gardeners",
      }),
    );
    expect(exit).toMatchObject({
      _tag: "Failure",
      cause: { reasons: [{ error: { _tag: "NotManaging", org: ORG } }] },
    });
    expect(calls).toEqual([]);
  });

  it("writes through the group's own session when the member connected or created it", async () => {
    await upsertConnectedOrg(getDb(env), {
      orgDid: ORG,
      name: "Gardeners",
      connectedBy: MEMBER,
    });
    answer();
    const exit = await run(
      putGroupRecord(MEMBER, ORG, META, org.atgrp.about.main, "self", {
        displayName: "Gardeners",
      }),
    );
    expect(Exit.isSuccess(exit)).toBe(true);
    expect(calls.map((c) => [c.path, c.as, c.manager])).toEqual([
      ["/xrpc/com.atproto.space.putRecord", ORG, null],
    ]);
  });

  it("doesn't lend the group's own session to a member who didn't make it", async () => {
    await upsertConnectedOrg(getDb(env), {
      orgDid: ORG,
      name: "Gardeners",
      connectedBy: "did:web:bob.example",
    });
    answer();
    const exit = await run(
      putGroupRecord(MEMBER, ORG, META, org.atgrp.about.main, "self", {
        displayName: "Gardeners",
      }),
    );
    expect(exit).toMatchObject({
      _tag: "Failure",
      cause: { reasons: [{ error: { _tag: "NotManaging", org: ORG } }] },
    });
    expect(calls).toEqual([]);
  });
});

describe("createGroupSpace", () => {
  it("creates an org.atgrp group's space as the group, readable by its members", async () => {
    answer(() =>
      HttpResponse.json({ space: `at:space/${ORG}/network.habitat.drop/x` }),
    );
    const exit = await run(createGroupSpace(ORG, "network.habitat.drop"));
    expect(exit).toMatchObject({
      _tag: "Success",
      value: `at:space/${ORG}/network.habitat.drop/x`,
    });
    expect(calls).toEqual([
      {
        path: "/xrpc/com.atproto.space.createSpace",
        as: ORG,
        manager: null,
        body: {
          spaceType: "network.habitat.drop",
          policy: {
            $type: "org.atgrp.policy",
            grants: [{ role: "member", read: true }],
          },
        },
      },
    ]);
  });
});

describe("deleteGroupRecord", () => {
  it("counts a record that's already gone as deleted", async () => {
    managers.add(`${MEMBER}|${ORG}`);
    answer(() =>
      HttpResponse.json({ error: "RecordNotFound" }, { status: 404 }),
    );
    const exit = await run(
      deleteGroupRecord(
        MEMBER,
        ORG,
        `at:space/did:web:bob.example/org.atgrp.inbox/self`,
        org.atgrp.invite.main,
        "3lbmvqmzo2k2a",
      ),
    );
    expect(Exit.isSuccess(exit)).toBe(true);
    expect(calls.map((c) => [c.path, c.as])).toEqual([
      ["/xrpc/com.atproto.space.deleteRecord", ORG],
    ]);
  });
});

describe("ensureInbox", () => {
  it("creates the member's inbox, which anyone may write to", async () => {
    answer();
    expect(Exit.isSuccess(await run(ensureInbox(MEMBER)))).toBe(true);
    expect(calls).toEqual([
      {
        path: "/xrpc/com.atproto.space.createSpace",
        as: MEMBER,
        manager: null,
        body: {
          spaceType: "org.atgrp.inbox",
          skey: "self",
          policy: {
            $type: "com.atproto.memberspace.policy",
            publicWrite: true,
          },
        },
      },
    ]);
  });

  it("leaves an existing inbox as it is", async () => {
    answer(() =>
      HttpResponse.json({ error: "SpaceAlreadyExists" }, { status: 400 }),
    );
    expect(Exit.isSuccess(await run(ensureInbox(MEMBER)))).toBe(true);
  });
});

describe("joinAtgrp", () => {
  it("redeems the invite in the member's inbox, then confirms the membership", async () => {
    answer();
    const exit = await run(joinAtgrp(MEMBER, ORG, "3lbmvqmzo2k2a"));
    expect(Exit.isSuccess(exit)).toBe(true);
    expect(calls.map((c) => [c.path, c.as, c.body])).toEqual([
      [
        "/xrpc/org.atgrp.requestJoin",
        MEMBER,
        {
          group: ORG,
          invite: `at:space/${MEMBER}/org.atgrp.inbox/self/${ORG}/org.atgrp.invite/3lbmvqmzo2k2a`,
        },
      ],
      [
        "/xrpc/com.atproto.space.putRecord",
        MEMBER,
        {
          space: `at:space/${ORG}/org.atgrp.members/self`,
          repo: MEMBER,
          collection: "org.atgrp.confirmation",
          rkey: "self",
          record: {
            $type: "org.atgrp.confirmation",
            createdAt: expect.any(String),
          },
        },
      ],
    ]);
  });
});
