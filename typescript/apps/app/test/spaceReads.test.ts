import type { DidString } from "@atproto/syntax";
import { env } from "cloudflare:workers";
import { Cause, Effect, Exit, Layer, Option } from "effect";
import { http, HttpResponse } from "msw";
import { setupServer } from "msw/node";
import { afterAll, afterEach, beforeAll, describe, expect, it } from "vitest";
import { publicIdentityResolver } from "internal/spaceSync";
import { getDb, upsertConnectedOrg } from "@/db";
import { HabitatError, SessionExpired } from "@/server/effect/errors";
import {
  AppEnv,
  Database,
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
// session, which here either mints one or fails as a test says. A read the
// app can make with an OAuth session instead (the space's authority, at the
// Habitat instance) is recorded in sessionReads and answered from the fake
// network's own records.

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
  // sessionReads lists the reads made with an OAuth session, as
  // "did nsid repo".
  sessionReads: string[];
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
    sessionReads: [],
  };
}

// layer is SpaceReads over w, with instance as the Habitat instance's URL.
function layer(w: World, instance = "https://pear.test") {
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
    xrpc: (
      did: string,
      method: { nsid: string },
      options: { params: { repo: string } },
    ) => {
      w.sessionReads.push(`${did} ${method.nsid} ${options.params.repo}`);
      return Effect.succeed({ value: { text: "via session" } });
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
        Layer.succeed(AppEnv, { ...env, APP_HABITAT_URL: instance } as Env),
        Layer.succeed(Database, getDb(env)),
      ),
    ),
  );
}

const run = <A, E>(
  w: World,
  effect: Effect.Effect<A, E, SpaceReads>,
  instance?: string,
) => Effect.runPromiseExit(effect.pipe(Effect.provide(layer(w, instance))));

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

  it("reads the authority's own repo as the authority, at the instance, with no credential", async () => {
    const w = await world();
    const exit = await run(
      w,
      readRepoRecordIfReadable(
        w.alice.did,
        w.space,
        w.alice.did,
        "com.example.post",
        "1",
      ),
      w.alice.pds,
    );
    expect(Exit.isSuccess(exit) && exit.value).toEqual({ text: "via session" });
    expect(w.sessionReads).toEqual([
      `${w.alice.did} com.atproto.space.getRecord ${w.alice.did}`,
    ]);
    expect(w.delegations.size).toBe(0);
  });

  it("reads a connected group's repo as the group on a member's behalf", async () => {
    const w = await world();
    await upsertConnectedOrg(getDb(env), {
      orgDid: w.alice.did,
      name: "alice",
      connectedBy: w.bob.did,
    });
    const exit = await run(
      w,
      readRepoRecordIfReadable(
        w.bob.did,
        w.space,
        w.alice.did,
        "com.example.post",
        "1",
      ),
      w.alice.pds,
    );
    expect(Exit.isSuccess(exit) && exit.value).toEqual({ text: "via session" });
    expect(w.sessionReads).toEqual([
      `${w.alice.did} com.atproto.space.getRecord ${w.alice.did}`,
    ]);
    expect(w.delegations.size).toBe(0);
  });

  it("reads a repo on another host with a credential, even in a connected group's space", async () => {
    const w = await world();
    await upsertConnectedOrg(getDb(env), {
      orgDid: w.alice.did,
      name: "alice",
      connectedBy: w.bob.did,
    });
    // bob's repo is on bob's own PDS, which takes no token of alice's.
    const auth: (string | null)[] = [];
    server.use(
      http.get(
        `${w.bob.pds}/xrpc/com.atproto.space.getRecord`,
        ({ request }) => {
          auth.push(request.headers.get("authorization"));
          return HttpResponse.json({
            uri: `${w.space}/${w.bob.did}/com.example.post/1`,
            cid: "bafyreie5737gdxlw5i64vzichcalba3z2v5n6icifvx5xytvske7mr3hpm",
            value: { text: "hi" },
          });
        },
      ),
    );
    const exit = await run(
      w,
      readRepoRecordIfReadable(
        w.alice.did,
        w.space,
        w.bob.did,
        "com.example.post",
        "1",
      ),
      w.alice.pds,
    );
    expect(failure(exit)).toBeUndefined();
    expect(Exit.isSuccess(exit) && exit.value).toEqual({ text: "hi" });
    expect(w.sessionReads).toEqual([]);
    expect(auth).toHaveLength(1);
    expect(auth[0]).not.toMatch(/^DPoP /);
    expect(Object.fromEntries(w.delegations)).toEqual({ [w.alice.did]: 1 });
  });
});
