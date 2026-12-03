import { Effect, ManagedRuntime } from "effect";
import { describe, expect, it } from "vitest";
import { IsolateLayer, provideRequestServices } from "@/server/effect/layers";
import { Habitat, OAuth } from "@/server/effect/services";
import { SpaceReads } from "@/server/spaceReads";

// Each request must get its own OAuth client: a shared one keeps a restore
// that a finished request left pending, and later restores of that DID spin
// on it until the isolate runs out of memory. The space readers' credential
// caches are minted with the request's sessions, so they're per run too.
describe("provideRequestServices", () => {
  const read = Effect.gen(function* () {
    return {
      oauth: yield* OAuth,
      habitat: yield* Habitat,
      spaceReads: yield* SpaceReads,
    };
  });
  const services = read.pipe(provideRequestServices);

  it("builds fresh request services for every run on the isolate's runtime", async () => {
    const runtime = ManagedRuntime.make(IsolateLayer);
    try {
      const first = await runtime.runPromise(services);
      const second = await runtime.runPromise(services);
      expect(first.oauth).not.toBe(second.oauth);
      expect(first.habitat).not.toBe(second.habitat);
      expect(first.spaceReads).not.toBe(second.spaceReads);
    } finally {
      await runtime.dispose();
    }
  });

  it("shares one of each within a run", async () => {
    const runtime = ManagedRuntime.make(IsolateLayer);
    try {
      const { first, second } = await runtime.runPromise(
        Effect.gen(function* () {
          return { first: yield* read, second: yield* read };
        }).pipe(provideRequestServices),
      );
      expect(first.oauth).toBe(second.oauth);
      expect(first.habitat).toBe(second.habitat);
      expect(first.spaceReads).toBe(second.spaceReads);
    } finally {
      await runtime.dispose();
    }
  });
});
