import { CloudflareTracer } from "@effect/platform-cloudflare";
import { tracing } from "cloudflare:workers";
import { Effect, Exit } from "effect";
import { describe, expect, it } from "vitest";

// The tracer needs `tracing.withActiveSpan`, which the local test runtime
// lacks; run.ts falls back to no tracer there, so this only runs where it exists.
describe.skipIf(typeof tracing.withActiveSpan !== "function")(
  "CloudflareTracer.layer",
  () => {
    it("runs spans, nested and failing, without disturbing results", async () => {
      const ok = await Effect.runPromise(
        Effect.succeed(1).pipe(
          Effect.withSpan("inner"),
          Effect.flatMap((n) => Effect.succeed(n + 1)),
          Effect.withSpan("outer"),
          Effect.provide(CloudflareTracer.layer),
        ),
      );
      expect(ok).toBe(2);
      const failed = await Effect.runPromiseExit(
        Effect.fail("boom").pipe(
          Effect.withSpan("failing"),
          Effect.provide(CloudflareTracer.layer),
        ),
      );
      expect(Exit.isFailure(failed)).toBe(true);
    });
  },
);
