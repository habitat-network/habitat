import { Effect } from "effect";
import { describe, expect, it, vi } from "vitest";

// Records which span is active whenever Effect code runs, standing in for
// Workers' async-context tracing (which local workerd only stubs).
const { log, active } = vi.hoisted(() => ({
  log: [] as string[],
  active: [] as string[],
}));

vi.mock("cloudflare:workers", () => {
  const makeSpan = (name: string) => ({
    name,
    spanContext: () => ({ traceId: "t", spanId: name, traceFlags: 1 }),
    setAttribute: () => {},
    setStatus: () => {},
    end: () => {},
  });
  return {
    tracing: {
      startSpan: makeSpan,
      withActiveSpan: <T>(span: { name: string }, cb: () => T): T => {
        active.push(span.name);
        try {
          return cb();
        } finally {
          active.pop();
        }
      },
    },
    env: {},
  };
});

import { CloudflareTracerLayer } from "@/server/effect/cloudflareTracer";

describe("CloudflareTracerLayer nesting", () => {
  it("runs an Effect's work with its own span active", async () => {
    const inner = Effect.sync(() => log.push(`inner:${active.at(-1)}`)).pipe(
      Effect.withSpan("inner"),
    );
    const outer = Effect.sync(() => log.push(`outer:${active.at(-1)}`)).pipe(
      Effect.andThen(inner),
      Effect.withSpan("outer"),
    );
    await Effect.runPromise(outer.pipe(Effect.provide(CloudflareTracerLayer)));
    expect(log).toEqual(["outer:outer", "inner:inner"]);
  });
});
