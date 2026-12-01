import { env } from "cloudflare:workers";
import { Effect } from "effect";
import { describe, expect, it } from "vitest";
import {
  AppEnv,
  Habitat,
  OAuth,
  withRequestServices,
} from "@/server/effect/services";

// Each request must get its own OAuth client: a shared one keeps a restore
// that a finished request left pending, and later restores of that DID spin
// on it until the isolate runs out of memory.
describe("withRequestServices", () => {
  const services = withRequestServices(
    Effect.gen(function* () {
      return { oauth: yield* OAuth, habitat: yield* Habitat };
    }),
  ).pipe(Effect.provideService(AppEnv, env));

  it("builds a fresh OAuth client and Habitat for every run", async () => {
    const first = await Effect.runPromise(services);
    const second = await Effect.runPromise(services);
    expect(first.oauth).not.toBe(second.oauth);
    expect(first.habitat).not.toBe(second.habitat);
  });
});
