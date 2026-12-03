import { env } from "cloudflare:test";
import { Effect } from "effect";
import { describe, expect, it, vi } from "vitest";
import { HabitatError } from "@/server/effect/errors";
import { AppEnv, Habitat } from "@/server/effect/services";
import { getProfiles } from "@/server/groups";

const ME = "did:plc:me";
const ORG = "did:web:org.example";
const ALICE = "did:plc:alice";
const BOB = "did:plc:bob";

// A pear whose network.habitat.actor.getProfiles answers with answer.
function run(
  dids: string[],
  org: string | undefined,
  answer: Effect.Effect<unknown, HabitatError>,
) {
  const xrpc = vi.fn(() => answer);
  const result = Effect.runPromise(
    getProfiles(ME, dids, org).pipe(
      Effect.provideService(Habitat, { xrpc } as never),
      Effect.provideService(AppEnv, env as Env),
    ),
  );
  return { xrpc, result };
}

describe("getProfiles", () => {
  it("asks Habitat for the profiles, through the group's instance", async () => {
    const { xrpc, result } = run(
      [ALICE, BOB, ALICE],
      ORG,
      Effect.succeed({
        profiles: [
          {
            did: ALICE,
            handle: "alice.example",
            displayName: "Alice",
            avatarUrl: "https://cdn.example/alice.jpg",
          },
          { did: BOB, handle: BOB },
        ],
      }),
    );
    const profiles = await result;
    expect(profiles.get(ALICE)).toEqual({
      did: ALICE,
      handle: "alice.example",
      displayName: "Alice",
      bio: undefined,
      avatarUrl: "https://cdn.example/alice.jpg",
    });
    // pear answers a DID without a handle with the DID itself.
    expect(profiles.get(BOB)?.handle).toBeUndefined();
    const [as, , options, call] = xrpc.mock.calls[0] as unknown[];
    expect(as).toBe(ME);
    expect(options).toEqual({ params: { dids: [ALICE, BOB], org: ORG } });
    expect(call).toEqual({ proxy: ORG });
  });

  it("without an org, asks this app's instance", async () => {
    const { xrpc, result } = run(
      [ALICE],
      undefined,
      Effect.succeed({ profiles: [] }),
    );
    await result;
    const [, , options, call] = xrpc.mock.calls[0] as unknown[];
    expect(options).toEqual({ params: { dids: [ALICE] } });
    expect((call as { proxy: string }).proxy).toMatch(/^did:web:/);
  });

  it("shows no one's profile when Habitat fails", async () => {
    const { result } = run(
      [ALICE],
      ORG,
      Effect.fail(
        new HabitatError({
          nsid: "network.habitat.actor.getProfiles",
          status: 502,
          message: "bad gateway",
        }),
      ),
    );
    expect((await result).size).toBe(0);
  });
});
