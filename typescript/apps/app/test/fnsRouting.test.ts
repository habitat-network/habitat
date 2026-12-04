import { env } from "cloudflare:workers";
import type { DidString } from "@atproto/syntax";
import { assert, describe, it } from "@effect/vitest";
import { network } from "api";
import { Effect, Layer } from "effect";
import * as atgrp from "internal/atgrp";
import { AppEnv } from "@/server/effect/services";
import { listInboxInvites } from "@/server/fns/groups";
import { gateway } from "@/server/fns/mcp";
import { Xrpc, type XrpcClient } from "@/server/xrpc/client";
import { SpaceCredentials } from "@/server/xrpc/credential";
import { bodyOf, FakePear, nsidOf } from "./fakeGroup";
import { fakeTransport } from "./fakeTransport";

// Where the server functions' calls go: pear's own methods as the member,
// proxied to the group host and naming the group; the member's inbox read
// only as the member.

const ORG = "did:web:org.example" as DidString;
const MEMBER = "did:plc:alice" as DidString;

const proxyOf = (init: RequestInit) =>
  new Headers(init.headers).get("atproto-proxy");

describe("MCP calls", () => {
  it.effect("go as the member to the group host, and name the group", () =>
    Effect.gen(function* () {
      const pear = new FakePear();
      pear.other = (_req, nsid) =>
        nsid === "network.habitat.mcp.addServer"
          ? Response.json({
              server: { id: "s1", name: "Docs", authType: "manual" },
            })
          : undefined;
      yield* Effect.gen(function* () {
        const mcp = yield* gateway(MEMBER);
        yield* mcp.call(network.habitat.mcp.addServer.main, {
          body: { org: ORG, name: "Docs", authType: "manual" },
        });
      }).pipe(
        Effect.provide(
          Xrpc.layer.pipe(
            Layer.provide(fakeTransport(pear.handle)),
            Layer.provideMerge(Layer.succeed(AppEnv, env as Env)),
          ),
        ),
      );
      const [req] = pear.requests;
      assert.strictEqual(nsidOf(req), "network.habitat.mcp.addServer");
      assert.deepStrictEqual([req.as, req.did], ["user", MEMBER]);
      assert.match(proxyOf(req.init) ?? "", /^did:web:.*#atgrp$/);
      assert.strictEqual(bodyOf(req).org, ORG);
    }),
  );
});

describe("listing the member's invites", () => {
  it.effect("reads only as the member, never as the group", () =>
    Effect.gen(function* () {
      const pear = new FakePear();
      pear.other = (_req, nsid) =>
        nsid === "com.atproto.space.createSpace"
          ? Response.json({ error: "SpaceAlreadyExists" }, { status: 400 })
          : undefined;
      const readers: XrpcClient[] = [];
      const credentials = SpaceCredentials.of({
        as: (reader) => {
          readers.push(reader);
          return {
            listWriters: () =>
              Effect.succeed([
                { repo: MEMBER, data: {} },
                { repo: ORG, data: {} },
              ] as never),
            records: (repo) => ({
              get: () => Effect.die("unused"),
              list: () =>
                Effect.succeed([
                  {
                    uri: `${atgrp.inboxSpace(MEMBER)}/${repo}/${atgrp.INVITE_COLLECTION}/3inv`,
                    rkey: "3inv",
                    cid: "",
                    value: {
                      $type: atgrp.INVITE_COLLECTION,
                      createdAt: "2026-12-01T00:00:00.000Z",
                    },
                  },
                ] as never),
            }),
            getBlob: () => Effect.die("unused"),
          };
        },
      });
      const invites = yield* listInboxInvites(MEMBER).pipe(
        Effect.provide(
          Layer.mergeAll(
            Xrpc.layer.pipe(Layer.provide(fakeTransport(pear.handle))),
            Layer.succeed(SpaceCredentials, credentials),
          ),
        ),
      );
      assert.deepStrictEqual(
        invites.map((i) => [i.org, i.invite]),
        [[ORG, "3inv"]],
      );
      assert.deepStrictEqual(
        readers.map((r) => r.did),
        [MEMBER],
      );
      assert.isTrue(pear.requests.length > 0);
      assert.isTrue(pear.requests.every((r) => r.as === "user"));
    }),
  );
});
