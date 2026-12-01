import type { DidString } from "@atproto/syntax";
import { Cause, Effect, Exit, Layer, Option } from "effect";
import { setupServer } from "msw/node";
import { afterAll, afterEach, beforeAll, describe, expect, it } from "vitest";
import { publicIdentityResolver } from "internal/spaceSync";
import { HabitatError, SessionExpired } from "@/server/effect/errors";
import {
  Habitat,
  type HabitatService,
  OAuth,
  type OAuthService,
} from "@/server/effect/services";
import {
  listSpaceWriters,
  readRepoRecordIfReadable,
  SpaceReads,
} from "@/server/spaceReads";
import {
  type FakeAccount,
  FakeNetwork,
  PLC_URL,
} from "../../../internal/src/spaceSync/test/fakeNetwork";

// Space reads against a fake network of PDSes and a PLC directory (the
// spaceSync package's own test double), with real credentials and
// signatures. Each DID's delegation token comes from its own Habitat
// session, which here either mints one or fails as a test says.

const server = setupServer();
beforeAll(() => server.listen({ onUnhandledRequest: "error" }));
afterEach(() => server.resetHandlers());
afterAll(() => server.close());

interface World {
  net: FakeNetwork;
  alice: FakeAccount;
  bob: FakeAccount;
  space: string;
  // delegations counts the delegation tokens minted, per DID.
  delegations: Map<string, number>;
  // failDelegation makes did's session fail with error instead.
  failDelegation: Map<string, HabitatError | SessionExpired>;
}

async function world(): Promise<World> {
  const net = new FakeNetwork();
  server.use(...net.handlers);
  const alice = await net.createAccount("alice");
  const bob = await net.createAccount("bob");
  const space = net.createSpace(alice);
  await space.write(bob, "com.example.post", "1", { text: "hi" });
  return {
    net,
    alice,
    bob,
    space: space.id,
    delegations: new Map(),
    failDelegation: new Map(),
  };
}

function layer(w: World) {
  const habitat = {
    call: (did: string, nsid: string, _method: string, payload: unknown) => {
      expect(nsid).toBe("com.atproto.space.getDelegationToken");
      const failure = w.failDelegation.get(did);
      if (failure) return Effect.fail(failure);
      w.delegations.set(did, (w.delegations.get(did) ?? 0) + 1);
      const account = w.net.accounts.get(did)!;
      const { space } = payload as { space: string };
      return Effect.promise(() => w.net.delegationToken(account, space)).pipe(
        Effect.map((token) => ({ token })),
      );
    },
  } as unknown as HabitatService;
  const oauth = {
    identityResolver: publicIdentityResolver(PLC_URL),
  } as unknown as OAuthService;
  return SpaceReads.layer.pipe(
    Layer.provide(
      Layer.mergeAll(
        Layer.succeed(Habitat, habitat),
        Layer.succeed(OAuth, oauth),
      ),
    ),
  );
}

const run = <A, E>(w: World, effect: Effect.Effect<A, E, SpaceReads>) =>
  Effect.runPromiseExit(effect.pipe(Effect.provide(layer(w))));

const failure = <A, E>(exit: Exit.Exit<A, E>) =>
  Exit.isFailure(exit)
    ? Option.getOrUndefined(Cause.findErrorOption(exit.cause))
    : undefined;

describe("space reads", () => {
  it("mints one credential per reader for a run, however many reads it makes", async () => {
    const w = await world();
    const exit = await run(
      w,
      Effect.gen(function* () {
        const first = yield* listSpaceWriters(w.bob.did, w.space);
        yield* listSpaceWriters(w.bob.did, w.space);
        yield* listSpaceWriters(w.alice.did, w.space);
        return first;
      }),
    );
    expect(Exit.isSuccess(exit) && exit.value.map((r) => r.repo)).toEqual([
      w.bob.did,
    ]);
    expect(Object.fromEntries(w.delegations)).toEqual({
      [w.bob.did]: 1,
      [w.alice.did]: 1,
    });
    expect(w.net.spaces.get(w.space)!.credentialJtis).toHaveLength(2);
  });

  it("answers a reader the authority refuses as a refusal", async () => {
    const w = await world();
    w.net.spaces.get(w.space)!.deniedUsers.add(w.bob.did);
    const exit = await run(w, listSpaceWriters(w.bob.did, w.space));
    expect(failure(exit)).toMatchObject({
      _tag: "HabitatError",
      status: 403,
    });
  });

  it("fails with the reader's expired session, so they're signed out", async () => {
    const w = await world();
    const expired = new SessionExpired({ did: w.bob.did, message: "gone" });
    w.failDelegation.set(w.bob.did, expired);
    const exit = await run(
      w,
      readRepoRecordIfReadable(
        w.bob.did,
        w.space,
        w.alice.did,
        "com.example.post",
        "1",
      ),
    );
    expect(failure(exit)).toBe(expired);
  });

  it("reads a record the reader may not read as absent", async () => {
    const w = await world();
    w.failDelegation.set(
      w.bob.did,
      new HabitatError({
        nsid: "com.atproto.space.getDelegationToken",
        status: 403,
        message: "not a member",
      }),
    );
    const exit = await run(
      w,
      readRepoRecordIfReadable(
        w.bob.did,
        w.space,
        w.alice.did as DidString,
        "com.example.post",
        "1",
      ),
    );
    expect(Exit.isSuccess(exit) && exit.value).toBeUndefined();
  });

  it("fails when the reader's host fails, rather than reading it as absent", async () => {
    const w = await world();
    const down = new HabitatError({
      nsid: "com.atproto.space.getDelegationToken",
      status: 502,
      message: "pear is down",
    });
    w.failDelegation.set(w.bob.did, down);
    const exit = await run(
      w,
      readRepoRecordIfReadable(
        w.bob.did,
        w.space,
        w.alice.did,
        "com.example.post",
        "1",
      ),
    );
    expect(failure(exit)).toBe(down);
  });
});
