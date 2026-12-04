import { env } from "cloudflare:workers";
import { assert, describe, it } from "@effect/vitest";
import { network } from "api";
import { Effect, Layer } from "effect";
import { beforeEach } from "vitest";
import { getDb, upsertConnectedOrg } from "@/db";
import { connectedOrgs } from "@/db/schema";
import { AppEnv, Database, Habitat } from "@/server/effect/services";
import { Xrpc } from "@/server/xrpc/client";
import { groupHostService } from "@/server/xrpc/routes";
import { fakeTransport, type FakeRequest } from "./fakeTransport";

// The deprecated Habitat shim over Xrpc (Task 9 deletes it with this file).
// Ported from habitatClient.test.ts: which host a call goes to (a DID with a
// connected_orgs row is a group), the legacy `call.proxy`, the implicit
// groupHostService for network.habitat.* (instanceProxy's successor), and
// how answers and failures come back.

const MEMBER = "did:plc:member1";
const ORG = "did:plc:org1";

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { "content-type": "application/json" },
  });

const run = <A, E>(
  effect: Effect.Effect<A, E, Habitat>,
  handler: (req: FakeRequest) => Response | Promise<Response>,
) =>
  effect.pipe(
    Effect.provide(
      Habitat.layer.pipe(
        Layer.provide(
          Xrpc.layer.pipe(Layer.provideMerge(fakeTransport(handler))),
        ),
        Layer.provide(Database.layer),
        Layer.provide(AppEnv.layer),
      ),
    ),
  );

const header = (req: FakeRequest, name: string) =>
  new Headers(req.init.headers).get(name);

const bodyText = (req: FakeRequest) =>
  Effect.promise(() => new Response(req.init.body).text());

beforeEach(async () => {
  await getDb(env).delete(connectedOrgs);
});

describe("Habitat (deprecated shim)", () => {
  it.effect(
    "calls through the DID's own session, with GET params in the query",
    () => {
      const seen: FakeRequest[] = [];
      return Effect.gen(function* () {
        const habitat = yield* Habitat;
        yield* habitat.call(MEMBER, "com.atproto.space.listRecords", "GET", {
          space: "at:space/did:plc:owner/network.habitat.docs/abc",
          cursor: undefined,
        });
        assert.strictEqual(seen.length, 1);
        assert.strictEqual(seen[0].as, "user");
        assert.strictEqual(seen[0].did, MEMBER);
        const url = new URL(seen[0].path, "https://pds.test");
        assert.strictEqual(url.pathname, "/xrpc/com.atproto.space.listRecords");
        assert.strictEqual(
          url.searchParams.toString(),
          new URLSearchParams({
            space: "at:space/did:plc:owner/network.habitat.docs/abc",
          }).toString(),
        );
        assert.isNull(header(seen[0], "atproto-proxy"));
      }).pipe((e) =>
        run(e, (req) => {
          seen.push(req);
          return json({ records: [] });
        }),
      );
    },
  );

  it.effect(
    "a DID with a connected_orgs row calls through the group's host; any other through its own",
    () => {
      const seen: FakeRequest[] = [];
      return Effect.gen(function* () {
        yield* Effect.promise(() =>
          upsertConnectedOrg(getDb(env), {
            orgDid: ORG,
            name: "group",
            connectedBy: MEMBER,
          }),
        );
        const habitat = yield* Habitat;
        yield* habitat.call(ORG, "com.atproto.space.listSpaces", "GET", {});
        yield* habitat.call(MEMBER, "com.atproto.space.listSpaces", "GET", {});
        assert.deepStrictEqual(
          seen.map(({ as, did }) => ({ as, did })),
          [
            { as: "group", did: ORG },
            { as: "user", did: MEMBER },
          ],
        );
        assert.deepStrictEqual(yield* habitat.status(ORG), {
          issuer: "https://pds.test",
        });
      }).pipe((e) =>
        run(e, (req) => {
          seen.push(req);
          return json({ spaces: [] });
        }),
      );
    },
  );

  it.effect(
    "sends a POST's payload as JSON, with a legacy proxy as <proxy>#atgrp",
    () => {
      const seen: FakeRequest[] = [];
      return Effect.gen(function* () {
        const habitat = yield* Habitat;
        const out = yield* habitat.call<{ uri: string }>(
          MEMBER,
          "community.opensocial.createSpace",
          "POST",
          { org: "did:web:org.example" },
          { proxy: "did:web:org.example" },
        );
        assert.deepStrictEqual(out, { uri: "at://x" });
        assert.strictEqual(seen[0].init.method, "POST");
        assert.deepStrictEqual(JSON.parse(yield* bodyText(seen[0])), {
          org: "did:web:org.example",
        });
        assert.strictEqual(
          header(seen[0], "atproto-proxy"),
          "did:web:org.example#atgrp",
        );
        // The typed client forwards it too.
        yield* habitat.xrpc(
          MEMBER,
          network.habitat.relationship.deleteRelation.main,
          {
            body: { uri: "at:space/did:plc:owner/network.habitat.docs/a/r/b" },
          },
          { proxy: "did:web:org.example" },
        );
        assert.strictEqual(
          header(seen[1], "atproto-proxy"),
          "did:web:org.example#atgrp",
        );
      }).pipe((e) =>
        run(e, (req) => {
          seen.push(req);
          return req.path.includes("deleteRelation")
            ? new Response(null, { status: 200 })
            : json({ uri: "at://x" });
        }),
      );
    },
  );

  it.effect(
    "a network.habitat.* call with no proxy goes to groupHostService; other methods get none",
    () => {
      const seen: FakeRequest[] = [];
      return Effect.gen(function* () {
        const service = yield* groupHostService.pipe(
          Effect.provide(AppEnv.layer),
        );
        const habitat = yield* Habitat;
        yield* habitat.call(
          MEMBER,
          "network.habitat.relationship.setSpaceRelation",
          "POST",
          {},
        );
        yield* habitat.xrpc(
          MEMBER,
          network.habitat.relationship.deleteRelation.main,
          {
            body: { uri: "at:space/did:plc:owner/network.habitat.docs/a/r/b" },
          },
        );
        yield* habitat.call(MEMBER, "com.atproto.space.putRecord", "POST", {});
        assert.deepStrictEqual(
          seen.map((req) => header(req, "atproto-proxy")),
          [service, service, null],
        );
      }).pipe((e) =>
        run(e, (req) => {
          seen.push(req);
          return req.path.includes("deleteRelation")
            ? new Response(null, { status: 200 })
            : json({});
        }),
      );
    },
  );

  it.effect("fails with HabitatError carrying the body on a non-2xx", () =>
    Effect.gen(function* () {
      const habitat = yield* Habitat;
      const error = yield* Effect.flip(
        habitat.call(MEMBER, "com.atproto.space.createSpace", "POST", {}),
      );
      assert.strictEqual(error._tag, "HabitatError");
      assert.deepInclude(error, {
        status: 400,
        error: "SpaceAlreadyExists",
        message:
          'com.atproto.space.createSpace failed (400): {"error":"SpaceAlreadyExists"}',
      });
    }).pipe((e) => run(e, () => json({ error: "SpaceAlreadyExists" }, 400))),
  );

  it.effect(
    "fails with SessionExpired carrying the DID on a 401, and when the host's session is unavailable",
    () =>
      Effect.gen(function* () {
        const habitat = yield* Habitat;
        const expired = yield* Effect.flip(
          habitat.call(MEMBER, "com.atproto.space.listSpaces", "GET", {}),
        );
        assert.strictEqual(expired._tag, "SessionExpired");
        assert.strictEqual(
          expired._tag === "SessionExpired" ? expired.did : undefined,
          MEMBER,
        );
        const upload = yield* Effect.flip(
          habitat.uploadBlob(
            MEMBER,
            new Uint8Array([1]),
            "application/octet-stream",
          ),
        );
        assert.strictEqual(upload._tag, "SessionExpired");
      }).pipe((e) =>
        run(e, () =>
          json(
            { error: "SessionUnavailable", message: "never signed in" },
            401,
          ),
        ),
      ),
  );

  it.effect("getBlob reads a blob from a space repo as the DID", () => {
    const seen: FakeRequest[] = [];
    return Effect.gen(function* () {
      const habitat = yield* Habitat;
      const bytes = yield* habitat.getBlob(
        "did:web:org",
        "at:space/did:web:org/t/k",
        "did:web:org",
        "bafkcode",
      );
      assert.deepStrictEqual(bytes, new Uint8Array([7, 8]));
      const params = new URL(seen[0].path, "https://pds.test").searchParams;
      assert.strictEqual(params.get("space"), "at:space/did:web:org/t/k");
      assert.strictEqual(params.get("repo"), "did:web:org");
      assert.strictEqual(params.get("cid"), "bafkcode");
      assert.strictEqual(seen[0].did, "did:web:org");
    }).pipe((e) =>
      run(e, (req) => {
        seen.push(req);
        return new Response(new Uint8Array([7, 8]));
      }),
    );
  });

  // A procedure with no output schema (e.g. deleteRelation) answers an empty
  // 200 body, which must not be parsed as JSON.
  it.effect("does not fail on a 200 response with an empty body", () =>
    Effect.gen(function* () {
      const habitat = yield* Habitat;
      const uri = "at:space/did:plc:owner/network.habitat.docs/abc/rel/xyz";
      assert.isUndefined(
        yield* habitat.call(
          MEMBER,
          "network.habitat.relationship.deleteRelation",
          "POST",
          { uri },
        ),
      );
      yield* habitat.xrpc(
        MEMBER,
        network.habitat.relationship.deleteRelation.main,
        { body: { uri } },
      );
    }).pipe((e) => run(e, () => new Response(null, { status: 200 }))),
  );

  it.effect(
    "uploadBlob POSTs raw bytes to com.atproto.repo.uploadBlob and returns the blob ref",
    () => {
      const seen: FakeRequest[] = [];
      const blob = {
        $type: "blob",
        ref: {
          $link: "bafkreihdwdcefgh4dqkjv67uzcmw7ojee6xedzdetojuzjevtenxquvyku",
        },
        mimeType: "application/octet-stream",
        size: 3,
      };
      return Effect.gen(function* () {
        const habitat = yield* Habitat;
        const out = yield* habitat.uploadBlob(
          MEMBER,
          new Uint8Array([1, 2, 3]),
          "application/octet-stream",
        );
        assert.strictEqual(out.blob.mimeType, "application/octet-stream");
        assert.strictEqual(out.blob.size, 3);
        assert.strictEqual(seen[0].path, "/xrpc/com.atproto.repo.uploadBlob");
        assert.strictEqual(
          header(seen[0], "content-type"),
          "application/octet-stream",
        );
        const sent = yield* Effect.promise(
          async () =>
            new Uint8Array(await new Response(seen[0].init.body).arrayBuffer()),
        );
        assert.deepStrictEqual(sent, new Uint8Array([1, 2, 3]));
      }).pipe((e) =>
        run(e, (req) => {
          seen.push(req);
          return json({ blob });
        }),
      );
    },
  );
});
