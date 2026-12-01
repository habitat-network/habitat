import { tracing } from "cloudflare:workers";
import { Cause, Exit, Layer, Option, Tracer } from "effect";

// Effect's spans, as Cloudflare Workers trace spans.
//
// With `observability.traces` on (wrangler.jsonc), Workers traces the
// invocation, fetches, bindings (D1, Durable Objects) and RPC by itself.
// This tracer adds Effect.withSpan / Effect.fn spans to the same trace, so a
// server function's span sits beside the D1 queries and fetches it makes.
//
// Limits: Cloudflare nests a span under whichever span is active in the JS
// async context, and a span that Effect opens and closes across fibers can't
// be made active (only enterSpan's callback can). So every Effect span is a
// child of the invocation, not of its Effect parent; the parent's name is
// recorded as the `effect.parent` attribute instead.

function randomHex(bytes: number) {
  return Array.from(crypto.getRandomValues(new Uint8Array(bytes)), (b) =>
    b.toString(16).padStart(2, "0"),
  ).join("");
}

class CloudflareSpan implements Tracer.Span {
  readonly _tag = "Span";
  readonly spanId: string;
  readonly traceId: string;
  status: Tracer.SpanStatus;
  readonly attributes = new Map<string, unknown>();
  readonly links: Array<Tracer.SpanLink>;
  private readonly span: ReturnType<typeof tracing.startSpan>;

  constructor(
    readonly name: string,
    readonly parent: Option.Option<Tracer.AnySpan>,
    readonly annotations: Tracer.Span["annotations"],
    links: Array<Tracer.SpanLink>,
    startTime: bigint,
    readonly kind: Tracer.SpanKind,
    readonly sampled: boolean,
  ) {
    this.span = tracing.startSpan(name);
    // Local runtimes can implement only part of Span (no spanContext or
    // setStatus), so those are called optionally. The ids are only Effect's
    // own bookkeeping; fall back to fresh ones.
    const context = this.span.spanContext?.();
    this.spanId = context?.spanId ?? randomHex(8);
    this.traceId = context?.traceId ?? randomHex(16);
    this.links = links;
    this.status = { _tag: "Started", startTime };
    if (Option.isSome(parent) && parent.value._tag === "Span") {
      this.attribute("effect.parent", parent.value.name);
    }
  }

  attribute(key: string, value: unknown) {
    this.attributes.set(key, value);
    if (
      typeof value === "string" ||
      typeof value === "number" ||
      typeof value === "boolean"
    ) {
      this.span.setAttribute?.(key, value);
    } else if (value !== undefined) {
      this.span.setAttribute?.(key, JSON.stringify(value) ?? String(value));
    }
  }

  event() {}

  addLinks(links: ReadonlyArray<Tracer.SpanLink>) {
    this.links.push(...links);
  }

  end(endTime: bigint, exit: Exit.Exit<unknown, unknown>) {
    this.status = {
      _tag: "Ended",
      startTime: this.status.startTime,
      endTime,
      exit,
    };
    if (Exit.isFailure(exit) && !Cause.hasInterruptsOnly(exit.cause)) {
      this.span.setStatus?.({
        code: "error",
        message: Cause.pretty(exit.cause),
      });
    } else {
      this.span.setStatus?.({ code: "ok" });
    }
    this.span.end();
  }
}

export const CloudflareTracerLayer = Layer.succeed(
  Tracer.Tracer,
  Tracer.make({
    span: (options) =>
      new CloudflareSpan(
        options.name,
        options.parent,
        options.annotations,
        options.links,
        options.startTime,
        options.kind,
        options.sampled,
      ),
  }),
);
