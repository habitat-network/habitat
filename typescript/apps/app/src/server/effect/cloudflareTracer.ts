import { tracing } from "cloudflare:workers";
import { Cause, Context, Exit, Layer, Option, Tracer } from "effect";

// Effect's spans, as Cloudflare Workers trace spans.
//
// With `observability.traces` on (wrangler.jsonc), Workers traces the
// invocation, fetches, bindings (D1, Durable Objects) and RPC by itself.
// This tracer adds Effect.withSpan / Effect.fn spans to the same trace, so a
// server function's span sits beside the D1 queries and fetches it makes.
//
// Nesting: Cloudflare parents a span or subrequest under the span active in
// the JS async context. Effect runs a fiber one primitive at a time, so the
// tracer's `context` hook wraps each step in withActiveSpan for the fiber's
// current Effect span: a fetch or D1 call an Effect function starts, and any
// Effect span it opens, lands under that span, and the async work it starts
// inherits the context.
//
// Limits: the Effect parent's name is also recorded as `effect.parent`. Work
// that runs outside a fiber step (a callback fired later, say) falls back to
// whatever span is active there.

// Effect's key for evaluating a primitive; the Tracer.context hook is handed
// the primitive to evaluate itself.
const EVALUATE = "~effect/Effect/evaluate" as const;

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
  readonly span: ReturnType<typeof tracing.startSpan>;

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
    context: (primitive, fiber) => {
      const parent = Context.getOption(fiber.context, Tracer.ParentSpan);
      if (
        Option.isSome(parent) &&
        parent.value instanceof CloudflareSpan &&
        tracing.withActiveSpan
      ) {
        return tracing.withActiveSpan(parent.value.span, () =>
          primitive[EVALUATE](fiber),
        );
      }
      return primitive[EVALUATE](fiber);
    },
  }),
);
