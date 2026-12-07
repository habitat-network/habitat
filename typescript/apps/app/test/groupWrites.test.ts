import { env } from "cloudflare:workers";
import type { DidString } from "@atproto/syntax";
import { assert, describe, it } from "@effect/vitest";
import { org } from "api";
import { Effect, Layer } from "effect";
import type { Service } from "@atproto/lex";
import { AppEnv } from "@/server/effect/services";
import { AtgrpHosts } from "@/server/xrpc/atgrpHosts";
import {
  createGroupSpace,
  ensureInbox,
  joinGroup,
  leaveGroup,
  groupRepo,
} from "@/server/group/writes";
import { bodyOf, FakePear, nsidOf } from "./fakeGroup";
import { fakeXrpc } from "./fakeXrpc";

// Writes to a group: its own records as the group, a member's own records as
// the member, and joining and leaving proxied to the group host.

const ORG = "did:web:org.example" as DidString;
const MEMBER = "did:web:alice.example" as DidString;
const META = `at:space/${ORG}/org.atgrp.meta/self` as const;

// The group's host: another host's #atgrp service, not the instance's.
const GROUP_HOST = "did:web:groups.example#atgrp" as Service;

const layer = (pear: FakePear) =>
  Layer.mergeAll(
    fakeXrpc(pear.handle),
    Layer.succeed(
      AtgrpHosts,
      AtgrpHosts.of({ serviceOf: () => Effect.succeed(GROUP_HOST) }),
    ),
  ).pipe(Layer.provideMerge(Layer.succeed(AppEnv, env as Env)));

// calls is what pear was asked: the method, whose host and the body.
const calls = (pear: FakePear) =>
  pear.requests.map((r) => [
    nsidOf(r),
    r.as,
    r.did,
    r.init.body ? bodyOf(r) : null,
  ]);

const answering = (answers: Record<string, () => Response>) => {
  const pear = new FakePear();
  pear.other = (_req, nsid) => answers[nsid]?.();
  return pear;
};

describe("groupRepo", () => {
  it.effect("writes as the group, through its session", () =>
    Effect.gen(function* () {
      const pear = new FakePear();
      yield* Effect.gen(function* () {
        const group = yield* groupRepo(ORG);
        yield* group.put(
          org.atgrp.about.main,
          { space: META, rkey: "self" },
          { displayName: "Gardeners" },
        );
      }).pipe(Effect.provide(layer(pear)));
      assert.deepStrictEqual(calls(pear), [
        [
          "com.atproto.space.putRecord",
          "group",
          ORG,
          {
            space: META,
            repo: ORG,
            collection: "org.atgrp.about",
            rkey: "self",
            record: { $type: "org.atgrp.about", displayName: "Gardeners" },
          },
        ],
      ]);
    }),
  );
});

describe("createGroupSpace", () => {
  it.effect("creates a space as the group, readable by its members", () =>
    Effect.gen(function* () {
      const space = `at:space/${ORG}/network.habitat.drop/x`;
      const pear = answering({
        "com.atproto.space.createSpace": () => Response.json({ space }),
      });
      const created = yield* createGroupSpace(ORG, "network.habitat.drop").pipe(
        Effect.provide(layer(pear)),
      );
      assert.strictEqual(created, space);
      assert.deepStrictEqual(calls(pear), [
        [
          "com.atproto.space.createSpace",
          "group",
          ORG,
          {
            spaceType: "network.habitat.drop",
            policy: {
              $type: "org.atgrp.policy",
              grants: [{ role: "member", read: true }],
            },
          },
        ],
      ]);
    }),
  );
});

describe("ensureInbox", () => {
  it.effect("creates the member's inbox, which anyone may write to", () =>
    Effect.gen(function* () {
      const pear = answering({
        "com.atproto.space.createSpace": () =>
          Response.json({
            space: `at:space/${MEMBER}/org.atgrp.inbox/self`,
          }),
      });
      yield* ensureInbox(MEMBER).pipe(Effect.provide(layer(pear)));
      assert.deepStrictEqual(calls(pear), [
        [
          "com.atproto.space.createSpace",
          "user",
          MEMBER,
          {
            spaceType: "org.atgrp.inbox",
            skey: "self",
            policy: {
              $type: "com.atproto.memberspace.policy",
              publicWrite: true,
            },
          },
        ],
      ]);
    }),
  );

  it.effect("leaves an existing inbox as it is", () =>
    Effect.gen(function* () {
      const pear = answering({
        "com.atproto.space.createSpace": () =>
          Response.json({ error: "SpaceAlreadyExists" }, { status: 400 }),
      });
      yield* ensureInbox(MEMBER).pipe(Effect.provide(layer(pear)));
    }),
  );
});

describe("joinGroup", () => {
  it.effect(
    "redeems the invite at the group host as the member, then confirms",
    () =>
      Effect.gen(function* () {
        const pear = answering({
          "org.atgrp.requestJoin": () => Response.json({ status: "admitted" }),
        });
        yield* joinGroup(MEMBER, ORG, "3lbmvqmzo2k2a").pipe(
          Effect.provide(layer(pear)),
        );
        const [join, confirm] = pear.requests;
        assert.strictEqual(nsidOf(join), "org.atgrp.requestJoin");
        assert.deepStrictEqual([join.as, join.did], ["user", MEMBER]);
        assert.strictEqual(
          new Headers(join.init.headers).get("atproto-proxy"),
          GROUP_HOST,
        );
        assert.deepStrictEqual(bodyOf(join), {
          group: ORG,
          invite: `at:space/${MEMBER}/org.atgrp.inbox/self/${ORG}/org.atgrp.invite/3lbmvqmzo2k2a`,
        });
        assert.strictEqual(nsidOf(confirm), "com.atproto.space.putRecord");
        assert.deepStrictEqual([confirm.as, confirm.did], ["user", MEMBER]);
        const body = bodyOf(confirm);
        assert.deepStrictEqual(
          [body.space, body.repo, body.collection, body.rkey],
          [
            `at:space/${ORG}/org.atgrp.members/self`,
            MEMBER,
            "org.atgrp.confirmation",
            "self",
          ],
        );
      }),
  );
});

describe("leaveGroup", () => {
  it.effect(
    "leaves at the group host as the member, then drops the confirmation",
    () =>
      Effect.gen(function* () {
        const pear = answering({
          "org.atgrp.leaveGroup": () => Response.json({}),
        });
        yield* leaveGroup(MEMBER, ORG).pipe(Effect.provide(layer(pear)));
        assert.strictEqual(
          new Headers(pear.requests[0].init.headers).get("atproto-proxy"),
          GROUP_HOST,
        );
        assert.deepStrictEqual(
          pear.requests.map((r) => [nsidOf(r), r.as]),
          [
            ["org.atgrp.leaveGroup", "user"],
            ["com.atproto.space.deleteRecord", "user"],
          ],
        );
      }),
  );
});
