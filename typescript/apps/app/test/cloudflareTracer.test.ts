import { Effect, Exit } from "effect";
import { describe, expect, it } from "vitest";
import { CloudflareTracerLayer } from "@/server/effect/cloudflareTracer";

describe("CloudflareTracerLayer", () => {
  it("runs spans, nested and failing, without disturbing results", async () => {
    const ok = await Effect.runPromise(
      Effect.succeed(1).pipe(
        Effect.withSpan("inner"),
        Effect.flatMap((n) => Effect.succeed(n + 1)),
        Effect.withSpan("outer"),
        Effect.provide(CloudflareTracerLayer),
      ),
    );
    expect(ok).toBe(2);

    const failed = await Effect.runPromiseExit(
      Effect.fail("boom").pipe(
        Effect.withSpan("failing"),
        Effect.provide(CloudflareTracerLayer),
      ),
    );
    expect(Exit.isFailure(failed)).toBe(true);
  });
});
