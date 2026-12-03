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

const appViewUrl = "/xrpc/app.bsky.actor.getProfiles";

describe("getProfiles", () => {
  it("reads the profile on the person's own PDS first", async () => {
    const fetch = vi.fn(async (input: string | URL) => {
      const url = new URL(String(input));
      if (url.origin === PDS) {
        return Response.json({ value: { displayName: "Local Person" } });
      }
      return new Response(null, { status: 500 });
    });
    vi.stubGlobal("fetch", fetch);

    const profiles = await run([LOCAL]);
    expect(profiles.get(LOCAL)).toMatchObject({
      handle: "local.example",
      displayName: "Local Person",
    });
    expect(
      fetch.mock.calls.some(
        ([input]) => new URL(String(input)).pathname === appViewUrl,
      ),
    ).toBe(false);
  });

  it("falls back to the Bluesky profile when the PDS has none", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string | URL) => {
        const url = new URL(String(input));
        if (url.pathname === appViewUrl) {
          expect(url.searchParams.getAll("actors")).toEqual([BSKY]);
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
        return new Response(null, { status: 404 });
      }),
    );

    const profiles = await run([BSKY]);
    expect(profiles.get(BSKY)).toEqual({
      did: BSKY,
      handle: "bsky.example",
      displayName: "Bluesky Person",
      bio: undefined,
      avatarUrl: "https://cdn.bsky.app/avatar.jpg",
    });
  });

  it("shows the handle when neither has a profile", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response(null, { status: 502 })),
    );
    const profiles = await run([BSKY]);
    expect(profiles.get(BSKY)).toEqual({ did: BSKY, handle: "bsky.example" });
  });
});
