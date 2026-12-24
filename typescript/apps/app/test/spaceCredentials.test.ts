import { l } from "@atproto/lex";
import type { DidString, SpaceRefString } from "@atproto/syntax";
import { assert, describe, it } from "@effect/vitest";
import { Effect, Layer } from "effect";
import { http, HttpResponse } from "msw";
import { setupServer } from "msw/node";
import { afterAll, afterEach, beforeAll } from "vitest";
import { publicIdentityResolver } from "internal/spaceClient";
import { OAuth, type OAuthService } from "@/server/effect/services";
import { SpaceCredentials } from "@/server/xrpc/credential";
import {
  type FakeAccount,
  FakeNetwork,
  PLC_URL,
} from "../../../internal/src/spaceClient/test/fakeNetwork";
import { fakeXrpc } from "./fakeXrpc";

// The credential route against a fake network of PDSes and a PLC directory
// (the spaceClient package's own test double), with real credentials and
// signatures. Each reader's delegation token comes from its own session
// (a fake transport), which mints one or answers as a test says.

const server = setupServer();
beforeAll(() => server.listen({ onUnhandledRequest: "error" }));
afterEach(() => server.resetHandlers());
afterAll(() => server.close());

const POST = l.record(
  "any",
  "com.example.post",
  l.object({ text: l.string() }),
);

interface World {
  net: FakeNetwork;
  alice: FakeAccount;
  bob: FakeAccount;
  space: SpaceRefString;
  // delegations counts the delegation tokens minted, per DID.
  delegations: Map<string, number>;
  // refuse makes did's session answer getDelegationToken with this.
  refuse: Map<string, () => Response>;
}

const world = Effect.fnUntraced(function* () {
  const net = new FakeNetwork();
  server.use(...net.handlers);
  const alice = yield* Effect.promise(() => net.createAccount("alice"));
  const bob = yield* Effect.promise(() => net.createAccount("bob"));
  const space = net.createSpace(alice);
  yield* Effect.promise(() =>
    space.write(bob, "com.example.post", "1", { text: "hi" }),
  );
  const w: World = {
    net,
    alice,
    bob,
    space: space.id as SpaceRefString,
    delegations: new Map(),
    refuse: new Map(),
  };
  return w;
});

const layer = (w: World) =>
  SpaceCredentials.layer.pipe(
    Layer.provideMerge(
      fakeXrpc(async ({ did, path }) => {
        const url = new URL(path, "https://pds.test");
        assert.strictEqual(
          url.pathname,
          "/xrpc/com.atproto.space.getDelegationToken",
        );
        const refusal = w.refuse.get(did);
        if (refusal) return refusal();
        w.delegations.set(did, (w.delegations.get(did) ?? 0) + 1);
        const token = await w.net.delegationToken(
          w.net.accounts.get(did)!,
          url.searchParams.get("space")!,
        );
        return Response.json({ token });
      }),
    ),
    Layer.provide(
      Layer.succeed(OAuth, {
        identityResolver: publicIdentityResolver(PLC_URL),
      } as unknown as OAuthService),
    ),
  );

// reads runs f with reader's credential reads.
const asReader = <A, E>(
  w: World,
  f: (
    as: (did: string) => ReturnType<SpaceCredentials["Service"]["asUser"]>,
  ) => Effect.Effect<A, E>,
) =>
  Effect.gen(function* () {
    const credentials = yield* SpaceCredentials;
    return yield* f((did) => credentials.asUser(did as DidString));
  }).pipe(Effect.provide(layer(w)));

describe("SpaceCredentials", () => {
  it.live("mints one delegation per reader and space for several reads", () =>
    Effect.gen(function* () {
      const w = yield* world();
      const writers = yield* asReader(w, (as) =>
        Effect.gen(function* () {
          const first = yield* as(w.bob.did).listWriters(w.space);
          yield* as(w.bob.did).listWriters(w.space);
          yield* as(w.alice.did).listWriters(w.space);
          return first;
        }),
      );
      assert.deepStrictEqual(
        writers.map((r) => r.repo),
        [w.bob.did],
      );
      assert.deepStrictEqual(Object.fromEntries(w.delegations), {
        [w.bob.did]: 1,
        [w.alice.did]: 1,
      });
    }),
  );

  it.live("reads a repo on its own host with the reader's credential", () =>
    Effect.gen(function* () {
      const w = yield* world();
      // bob's repo is on bob's own PDS, which takes alice's credential, not
      // an OAuth token.
      const auth: (string | null)[] = [];
      server.use(
        http.get(
          `${w.bob.pds}/xrpc/com.atproto.space.getRecord`,
          ({ request }) => {
            auth.push(request.headers.get("authorization"));
            return HttpResponse.json({
              uri: `${w.space}/${w.bob.did}/com.example.post/1`,
              cid: "bafyreie5737gdxlw5i64vzichcalba3z2v5n6icifvx5xytvske7mr3hpm",
              value: { $type: "com.example.post", text: "hi" },
            });
          },
        ),
      );
      const post = yield* asReader(w, (as) =>
        as(w.alice.did)
          .records(w.bob.did as DidString)
          .get(POST, { space: w.space, rkey: "1" }),
      );
      assert.deepStrictEqual(post, { $type: "com.example.post", text: "hi" });
      assert.strictEqual(auth.length, 1);
      assert.notMatch(auth[0] ?? "", /^DPoP /);
      assert.deepStrictEqual(Object.fromEntries(w.delegations), {
        [w.alice.did]: 1,
      });
    }),
  );

  it.live("an expired reader session surfaces as SessionExpired", () =>
    Effect.gen(function* () {
      const w = yield* world();
      w.refuse.set(w.bob.did, () =>
        Response.json(
          { error: "SessionUnavailable", message: "gone" },
          { status: 401 },
        ),
      );
      const error = yield* asReader(w, (as) =>
        as(w.bob.did).listWriters(w.space),
      ).pipe(Effect.flip);
      assert.strictEqual(error._tag, "SessionExpired");
      assert.strictEqual(error.did, w.bob.did);
    }),
  );

  it.live("a credential the authority refuses is a HabitatError 403", () =>
    Effect.gen(function* () {
      const w = yield* world();
      w.net.spaces.get(w.space)!.deniedUsers.add(w.bob.did);
      const error = yield* asReader(w, (as) =>
        as(w.bob.did).listWriters(w.space),
      ).pipe(Effect.flip);
      assert.strictEqual(error._tag, "HabitatError");
      if (error._tag !== "HabitatError") return;
      assert.strictEqual(error.status, 403);
      // What tells a refused member from a refused app (isCredentialRefused).
      assert.strictEqual(error.nsid, "com.atproto.space.authorizeSpaceSync");
      assert.strictEqual(error.error, "AccountNotAuthorized");
    }),
  );

  it.live("a reader's host failing to mint is a failure, not a refusal", () =>
    Effect.gen(function* () {
      const w = yield* world();
      w.refuse.set(w.bob.did, () =>
        Response.json({ error: "InternalServerError" }, { status: 502 }),
      );
      const error = yield* asReader(w, (as) =>
        as(w.bob.did).listWriters(w.space),
      ).pipe(Effect.flip);
      assert.strictEqual(error._tag === "HabitatError" && error.status, 502);
    }),
  );
});
