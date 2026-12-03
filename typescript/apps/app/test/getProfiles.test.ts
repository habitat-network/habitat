import { Effect } from "effect";
import { afterEach, describe, expect, it, vi } from "vitest";
import { OAuth } from "@/server/effect/services";
import { getProfiles } from "@/server/groups";

const BSKY = "did:plc:bsky";
const LOCAL = "did:web:local.example";
const PDS = "https://pds.local.example";

// An identity resolver that knows LOCAL's PDS and handle.
const oauth = {
  identityResolver: {
    resolve: async (did: string) => ({
      did,
      handle: did === LOCAL ? "local.example" : "bsky.example",
      didDoc: {
        service: [
          {
            id: "#atproto_pds",
            type: "AtprotoPersonalDataServer",
            serviceEndpoint: PDS,
          },
        ],
      },
    }),
  },
} as unknown as OAuth["Service"];

const run = (dids: string[]) =>
  Effect.runPromise(
    getProfiles(dids).pipe(Effect.provideService(OAuth, oauth)),
  );

afterEach(() => vi.unstubAllGlobals());

describe("getProfiles", () => {
  it("reads Bluesky profiles from the AppView, and the rest from their PDS", async () => {
    const fetch = vi.fn(async (input: string | URL) => {
      const url = new URL(String(input));
      if (url.pathname === "/xrpc/app.bsky.actor.getProfiles") {
        expect(url.searchParams.getAll("actors")).toEqual([BSKY, LOCAL]);
        return Response.json({
          profiles: [
            {
              did: BSKY,
              handle: "bsky.example",
              displayName: "Bluesky Person",
              avatar: "https://cdn.bsky.app/avatar.jpg",
            },
          ],
        });
      }
      if (url.origin === PDS) {
        return Response.json({ value: { displayName: "Local Person" } });
      }
      return new Response(null, { status: 404 });
    });
    vi.stubGlobal("fetch", fetch);

    const profiles = await run([BSKY, LOCAL]);
    expect(profiles.get(BSKY)).toEqual({
      did: BSKY,
      handle: "bsky.example",
      displayName: "Bluesky Person",
      bio: undefined,
      avatarUrl: "https://cdn.bsky.app/avatar.jpg",
    });
    expect(profiles.get(LOCAL)).toMatchObject({
      handle: "local.example",
      displayName: "Local Person",
    });
  });

  it("falls back to the PDS when the AppView is down", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string | URL) =>
        new URL(String(input)).origin === PDS
          ? Response.json({ value: { displayName: "From PDS" } })
          : new Response(null, { status: 502 }),
      ),
    );
    const profiles = await run([BSKY]);
    expect(profiles.get(BSKY)).toMatchObject({
      handle: "bsky.example",
      displayName: "From PDS",
    });
  });
});
