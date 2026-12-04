import type { CidString, DidString } from "@atproto/syntax";
import { Exit, Cause, Effect, Layer } from "effect";
import { assert, describe, it } from "@effect/vitest";
import * as atgrp from "internal/atgrp";
import { com, network } from "api";
import { SessionExpired } from "@/server/xrpc/errors";
import { Xrpc } from "@/server/xrpc/client";
import { groupHostService } from "@/server/xrpc/routes";
import { AppEnv } from "@/server/effect/services";
import { HabitatError } from "@/server/effect/errors";
import { fakeTransport, type FakeRequest } from "./fakeTransport";

const USER: DidString = "did:plc:user123456789abcdefghij";
const ORG: DidString = "did:plc:org1234567890abcdefghij";
const CID: CidString =
  "bafkreihdwdcefgh4dqkjv67uzcmw7ojee6xedzdetojuzjevtenxquvyku";
const SPACE_TYPE = "network.habitat.inbox";

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { "content-type": "application/json" },
  });

const run = <A, E>(
  effect: Effect.Effect<A, E, Xrpc | AppEnv>,
  handler: (req: FakeRequest) => Response | Promise<Response>,
) =>
  effect.pipe(
    Effect.provide(Xrpc.layer.pipe(Layer.provide(fakeTransport(handler)))),
    Effect.provide(AppEnv.layer),
  );

const listSpaces = com.atproto.space.listSpaces.main;
const proxyHeader = (req: FakeRequest) =>
  new Headers(req.init.headers).get("atproto-proxy");

describe("Xrpc", () => {
  it.effect("asUser sends to the user's transport with no proxy header", () => {
    const seen: FakeRequest[] = [];
    return Effect.gen(function* () {
      const xrpc = yield* Xrpc;
      const body = yield* xrpc
        .asUser(USER)
        .call(listSpaces, { params: { spaceType: SPACE_TYPE } });
      assert.deepStrictEqual(body, { spaces: [] });
      assert.strictEqual(seen.length, 1);
      assert.strictEqual(seen[0].as, "user");
      assert.strictEqual(seen[0].did, USER);
      assert.isTrue(
        seen[0].path.startsWith("/xrpc/com.atproto.space.listSpaces"),
      );
      assert.isFalse(new Headers(seen[0].init.headers).has("atproto-proxy"));
    }).pipe((e) =>
      run(e, (req) => {
        seen.push(req);
        return json({ spaces: [] });
      }),
    );
  });

  it.effect("asGroup sends to the group's transport", () => {
    const seen: FakeRequest[] = [];
    return Effect.gen(function* () {
      const xrpc = yield* Xrpc;
      yield* xrpc.asGroup(ORG).call(listSpaces, { params: {} });
      assert.strictEqual(seen[0].as, "group");
      assert.strictEqual(seen[0].did, ORG);
    }).pipe((e) =>
      run(e, (req) => {
        seen.push(req);
        return json({ spaces: [] });
      }),
    );
  });

  it.effect(
    "proxyTo sets Atproto-Proxy and leaves the original client unproxied",
    () => {
      const seen: FakeRequest[] = [];
      return Effect.gen(function* () {
        const xrpc = yield* Xrpc;
        const service = yield* groupHostService;
        assert.strictEqual(service, "did:web:pear.habitat.network#atgrp");
        const user = xrpc.asUser(USER);
        const proxied = user.proxyTo(service);
        yield* proxied.call(listSpaces, { params: {} });
        yield* user.call(listSpaces, { params: {} });
        assert.strictEqual(proxyHeader(seen[0]), service);
        assert.isNull(proxyHeader(seen[1]));
      }).pipe(Effect.provide(AppEnv.layer), (e) =>
        run(e, (req) => {
          seen.push(req);
          return json({ spaces: [] });
        }),
      );
    },
  );

  it.effect("a direct 401 is SessionExpired for the calling DID", () =>
    Effect.gen(function* () {
      const xrpc = yield* Xrpc;
      const error = yield* Effect.flip(
        xrpc.asUser(USER).call(listSpaces, { params: {} }),
      );
      assert.strictEqual(error._tag, "SessionExpired");
      assert.instanceOf(error, SessionExpired);
      assert.strictEqual(error.did, USER);
    }).pipe((e) =>
      run(e, () => json({ error: "AuthenticationRequired" }, 401)),
    ),
  );

  it.effect("a proxied 401 is HabitatError 403", () =>
    Effect.gen(function* () {
      const xrpc = yield* Xrpc;
      const error = yield* Effect.flip(
        xrpc
          .asUser(USER)
          .proxyTo(yield* groupHostService)
          .call(listSpaces, { params: {} }),
      );
      assert.strictEqual(error._tag, "HabitatError");
      assert.instanceOf(error, HabitatError);
      assert.strictEqual(error.status, 403);
    }).pipe((e) =>
      run(e, () => json({ error: "AuthenticationRequired" }, 401)),
    ),
  );

  it.effect("a direct 401 SessionUnavailable body is SessionExpired", () =>
    Effect.gen(function* () {
      const xrpc = yield* Xrpc;
      const error = yield* Effect.flip(
        xrpc.asGroup(ORG).call(listSpaces, { params: {} }),
      );
      assert.instanceOf(error, SessionExpired);
      assert.strictEqual(error.did, ORG);
    }).pipe((e) =>
      run(e, () => json({ error: "SessionUnavailable", message: "gone" }, 401)),
    ),
  );

  it.effect(
    "a 401 SessionUnavailable body is SessionExpired even when proxied",
    () =>
      Effect.gen(function* () {
        const xrpc = yield* Xrpc;
        const error = yield* Effect.flip(
          xrpc
            .asUser(USER)
            .proxyTo(yield* groupHostService)
            .call(listSpaces, { params: {} }),
        );
        assert.strictEqual(error._tag, "SessionExpired");
        assert.instanceOf(error, SessionExpired);
        assert.strictEqual(error.did, USER);
      }).pipe((e) =>
        run(e, () =>
          json({ error: "SessionUnavailable", message: "gone" }, 401),
        ),
      ),
  );

  it.effect("an XRPC error keeps its status and error name", () =>
    Effect.gen(function* () {
      const xrpc = yield* Xrpc;
      const error = yield* Effect.flip(
        xrpc.asGroup(ORG).call(listSpaces, { params: {} }),
      );
      assert.strictEqual(error._tag, "HabitatError");
      assert.instanceOf(error, HabitatError);
      const habitat = error;
      assert.strictEqual(habitat.status, 404);
      assert.strictEqual(habitat.error, "RecordNotFound");
      assert.strictEqual(habitat.nsid, "com.atproto.space.listSpaces");
    }).pipe((e) =>
      run(e, () => json({ error: "RecordNotFound", message: "nope" }, 404)),
    ),
  );

  it.effect(
    "a network.habitat method on asUser without proxyTo is a defect",
    () => {
      let sent = 0;
      return Effect.gen(function* () {
        const xrpc = yield* Xrpc;
        const exit = yield* Effect.exit(
          xrpc
            .asUser(USER)
            .call(network.habitat.admin.getSettings.main, { params: {} }),
        );
        assert.isTrue(Exit.isFailure(exit));
        if (Exit.isFailure(exit)) {
          assert.isTrue(Cause.hasDies(exit.cause));
          assert.include(Cause.pretty(exit.cause), "proxyTo");
        }
        assert.strictEqual(sent, 0);
      }).pipe((e) =>
        run(e, () => {
          sent++;
          return json({});
        }),
      );
    },
  );

  it.effect("asGroup may call a network.habitat method without proxyTo", () =>
    Effect.gen(function* () {
      const xrpc = yield* Xrpc;
      const body = yield* xrpc
        .asGroup(ORG)
        .call(network.habitat.admin.getSettings.main, { params: {} });
      assert.strictEqual(body.instanceName, "x");
    }).pipe((e) =>
      run(e, () => json({ instanceName: "x", orgCreationPolicy: "open" })),
    ),
  );

  it.effect(
    "uploadBlob posts the bytes with the mime type as content-type and is never proxied",
    () => {
      const seen: FakeRequest[] = [];
      const blob = {
        $type: "blob",
        ref: {
          $link: "bafkreihdwdcefgh4dqkjv67uzcmw7ojee6xedzdetojuzjevtenxquvyku",
        },
        mimeType: "image/png",
        size: 3,
      };
      return Effect.gen(function* () {
        const xrpc = yield* Xrpc;
        const bytes = new Uint8Array([1, 2, 3]);
        const user = xrpc.asUser(USER);
        const ref = yield* user.uploadBlob(bytes, "image/png");
        assert.strictEqual(ref.mimeType, "image/png");
        yield* user
          .proxyTo(yield* groupHostService)
          .uploadBlob(bytes, "image/png");
        assert.strictEqual(seen.length, 2);
        for (const req of seen) {
          assert.strictEqual(req.as, "user");
          assert.strictEqual(req.init.method, "POST");
          assert.strictEqual(req.path, "/xrpc/com.atproto.repo.uploadBlob");
          assert.strictEqual(
            new Headers(req.init.headers).get("content-type"),
            "image/png",
          );
          assert.isNull(proxyHeader(req));
          const sentBytes = yield* Effect.promise(
            async () =>
              new Uint8Array(await new Response(req.init.body).arrayBuffer()),
          );
          assert.deepStrictEqual(sentBytes, bytes);
        }
      }).pipe((e) =>
        run(e, (req) => {
          seen.push(req);
          return json({ blob });
        }),
      );
    },
  );

  it.effect("a */* query output comes back as a Uint8Array", () =>
    Effect.gen(function* () {
      const xrpc = yield* Xrpc;
      const body = yield* xrpc
        .asUser(USER)
        .call(com.atproto.space.getBlob.main, {
          params: {
            space: atgrp.membersSpace(ORG),
            repo: ORG,
            cid: CID,
          },
        });
      assert.instanceOf(body, Uint8Array);
      assert.deepStrictEqual([...(body as Uint8Array)], [9, 8, 7]);
    }).pipe((e) =>
      run(
        e,
        () =>
          new Response(new Uint8Array([9, 8, 7]), {
            headers: { "content-type": "image/png" },
          }),
      ),
    ),
  );

  it.effect(
    "a params validation failure is HabitatError 400 InvalidRequest and sends nothing",
    () => {
      let sent = 0;
      return Effect.gen(function* () {
        const xrpc = yield* Xrpc;
        const error = yield* Effect.flip(
          xrpc.asUser(USER).call(listSpaces, { params: { limit: 0 } }),
        );
        assert.strictEqual(error._tag, "HabitatError");
        assert.strictEqual((error as HabitatError).status, 400);
        assert.strictEqual((error as HabitatError).error, "InvalidRequest");
        assert.strictEqual(sent, 0);
      }).pipe((e) =>
        run(e, () => {
          sent++;
          return json({ spaces: [] });
        }),
      );
    },
  );

  it.effect(
    "status fails SessionExpired when the host reports unavailable",
    () =>
      Effect.gen(function* () {
        const xrpc = yield* Xrpc;
        const ok = yield* xrpc.asGroup(ORG).status;
        assert.deepStrictEqual(ok, { issuer: "https://pds.test" });
        const error = yield* Effect.flip(xrpc.asUser(USER).status);
        assert.strictEqual(error._tag, "SessionExpired");
        assert.strictEqual(error.did, USER);
      }).pipe(
        Effect.provide(
          Xrpc.layer.pipe(
            Layer.provide(
              fakeTransport(
                () => json({}),
                (as, did) =>
                  as === "user"
                    ? Effect.fail(new SessionExpired({ did, message: "gone" }))
                    : Effect.succeed({ issuer: "https://pds.test" }),
              ),
            ),
          ),
        ),
      ),
  );
});
