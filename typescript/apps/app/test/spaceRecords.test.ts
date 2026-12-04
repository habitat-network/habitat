import type { DidString, SpaceRefString } from "@atproto/syntax";
import { assert, describe, it } from "@effect/vitest";
import { org } from "api";
import { Effect, Layer } from "effect";
import { Xrpc } from "@/server/xrpc/client";
import {
  catchWhen,
  HabitatError,
  isRefusal,
  SessionExpired,
} from "@/server/xrpc/errors";
import { spaceRecords } from "@/server/xrpc/records";
import { fakeTransport, type FakeRequest } from "./fakeTransport";

// spaceRecords over a fake transport: what each call sends, and how the
// host's answers come back.

const ORG = "did:web:org.example" as DidString;
const MEMBER = "did:plc:member" as DidString;
const SPACE = `at:space/${ORG}/org.atgrp.members/self` as SpaceRefString;
const CID = "bafyreie5737gdxlw5i64vzichcalba3z2v5n6icifvx5xytvske7mr3hpm";
const membership = (roles: string[]) => ({
  $type: "org.atgrp.membership",
  roles,
  createdAt: "2026-12-01T00:00:00.000Z",
});

// records runs f with the group's records over a transport answered by
// handler, and returns what it answered and every request made.
const withRecords = <A, E>(
  handler: (req: FakeRequest) => Response,
  f: (r: ReturnType<typeof spaceRecords>) => Effect.Effect<A, E>,
) =>
  Effect.gen(function* () {
    const seen: FakeRequest[] = [];
    const result = yield* Effect.gen(function* () {
      const xrpc = yield* Xrpc;
      return yield* f(spaceRecords(xrpc.asGroup(ORG)));
    }).pipe(
      Effect.provide(
        Xrpc.layer.pipe(
          Layer.provide(
            fakeTransport((req) => {
              seen.push(req);
              return handler(req);
            }),
          ),
        ),
      ),
    );
    return { result, seen };
  });

const nsidOf = (req: FakeRequest) =>
  new URL(req.path, "https://x").pathname.replace("/xrpc/", "");
const bodyOf = (req: FakeRequest) => JSON.parse(String(req.init.body));
const refusal = (error: string, status = 400) =>
  Response.json({ error, message: error }, { status });

describe("spaceRecords", () => {
  it.effect(
    "get returns undefined on RecordNotFound, and the value otherwise",
    () =>
      Effect.gen(function* () {
        const missing = yield* withRecords(
          () => refusal("RecordNotFound"),
          (r) =>
            r.get(org.atgrp.membership.main, { space: SPACE, rkey: MEMBER }),
        );
        assert.isUndefined(missing.result);

        const found = yield* withRecords(
          () =>
            Response.json({
              uri: `${SPACE}/${ORG}/org.atgrp.membership/${MEMBER}`,
              cid: CID,
              value: membership(["member"]),
            }),
          (r) =>
            r.get(org.atgrp.membership.main, { space: SPACE, rkey: MEMBER }),
        );
        assert.deepStrictEqual(found.result?.roles, ["member"]);
        const url = new URL(found.seen[0].path, "https://x");
        assert.strictEqual(url.searchParams.get("repo"), ORG);
        assert.strictEqual(
          url.searchParams.get("collection"),
          "org.atgrp.membership",
        );
      }),
  );

  it.effect("get fails on any other refusal", () =>
    Effect.gen(function* () {
      const error = yield* withRecords(
        () => refusal("SpaceNotFound"),
        (r) => r.get(org.atgrp.membership.main, { space: SPACE, rkey: MEMBER }),
      ).pipe(Effect.flip);
      assert.strictEqual(error._tag, "HabitatError");
    }),
  );

  it.effect("list follows cursors and stops on a repeat", () =>
    Effect.gen(function* () {
      const pages: Record<string, { cursor?: string; rkey: string }> = {
        "": { cursor: "a", rkey: "1" },
        a: { cursor: "b", rkey: "2" },
        b: { cursor: "a", rkey: "3" },
      };
      const { result, seen } = yield* withRecords(
        (req) => {
          const cursor =
            new URL(req.path, "https://x").searchParams.get("cursor") ?? "";
          const page = pages[cursor];
          return Response.json({
            records: [
              {
                uri: `${SPACE}/${ORG}/org.atgrp.membership/${page.rkey}`,
                collection: "org.atgrp.membership",
                rkey: page.rkey,
                cid: CID,
                value: membership([page.rkey]),
              },
            ],
            cursor: page.cursor,
          });
        },
        (r) => r.list(org.atgrp.membership.main, SPACE),
      );
      assert.deepStrictEqual(
        result.map((x) => x.rkey),
        ["1", "2", "3"],
      );
      assert.strictEqual(seen.length, 3);
      assert.strictEqual(
        new URL(seen[0].path, "https://x").searchParams.get("limit"),
        "1000",
      );
    }),
  );

  it.effect("put and create send repo, collection and $type", () =>
    Effect.gen(function* () {
      const answer = () =>
        Response.json({
          uri: `${SPACE}/${ORG}/org.atgrp.membership/${MEMBER}`,
          cid: CID,
        });
      const put = yield* withRecords(answer, (r) =>
        r.put(
          org.atgrp.membership.main,
          { space: SPACE, rkey: MEMBER },
          { roles: ["member"], createdAt: "2026-12-01T00:00:00.000Z" },
        ),
      );
      assert.strictEqual(nsidOf(put.seen[0]), "com.atproto.space.putRecord");
      assert.deepInclude(bodyOf(put.seen[0]), {
        space: SPACE,
        repo: ORG,
        collection: "org.atgrp.membership",
        rkey: MEMBER,
      });
      assert.strictEqual(
        bodyOf(put.seen[0]).record.$type,
        "org.atgrp.membership",
      );

      const created = yield* withRecords(answer, (r) =>
        r.create(org.atgrp.membership.main, SPACE, {
          roles: ["member"],
          createdAt: "2026-12-01T00:00:00.000Z",
        }),
      );
      assert.strictEqual(
        nsidOf(created.seen[0]),
        "com.atproto.space.createRecord",
      );
      assert.deepInclude(bodyOf(created.seen[0]), {
        repo: ORG,
        collection: "org.atgrp.membership",
      });
      assert.strictEqual(
        bodyOf(created.seen[0]).record.$type,
        "org.atgrp.membership",
      );
    }),
  );

  it.effect(
    "delete treats RecordNotFound, and clear SpaceNotFound, as success",
    () =>
      Effect.gen(function* () {
        yield* withRecords(
          () => refusal("RecordNotFound"),
          (r) =>
            r.delete(org.atgrp.membership.main, { space: SPACE, rkey: MEMBER }),
        );
        yield* withRecords(
          () => refusal("SpaceNotFound"),
          (r) => r.clear(SPACE),
        );
        const other = yield* withRecords(
          () => refusal("SpaceNotFound"),
          (r) =>
            r.delete(org.atgrp.membership.main, { space: SPACE, rkey: MEMBER }),
        ).pipe(Effect.flip);
        assert.strictEqual(other._tag, "HabitatError");
      }),
  );
});

describe("isRefusal", () => {
  const ifReadable = <A>(
    self: Effect.Effect<A, HabitatError | SessionExpired>,
  ) => self.pipe(catchWhen(isRefusal, () => Effect.succeed(undefined)));
  it.effect(
    "maps a 4xx to undefined and rethrows a 502 and SessionExpired",
    () =>
      Effect.gen(function* () {
        const refused = new HabitatError({
          nsid: "x",
          status: 403,
          message: "no",
        });
        assert.isUndefined(yield* ifReadable(Effect.fail(refused)));

        const down = new HabitatError({
          nsid: "x",
          status: 502,
          message: "down",
        });
        assert.strictEqual(
          yield* ifReadable(Effect.fail(down)).pipe(Effect.flip),
          down,
        );

        const expired = new SessionExpired({ did: MEMBER, message: "gone" });
        assert.strictEqual(
          yield* ifReadable(Effect.fail(expired)).pipe(Effect.flip),
          expired,
        );
      }),
  );
});
