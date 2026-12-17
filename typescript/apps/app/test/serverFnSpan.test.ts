import { tracing } from "cloudflare:workers";
import { afterEach, describe, expect, it } from "vitest";
import { nameServerFnSpan, withServerFnRoot } from "@/server/serverFnSpan";

// A server function call's trace is named after the function: the root span
// of a /_serverFn/ request takes the first runEffect's name, and no other
// request's root span is touched.

const fakeSpan = () => {
  const span = {
    name: "GET https://app.example/_serverFn/abc123",
    attributes: {} as Record<string, unknown>,
    updateName(name: string) {
      span.name = name;
      return span;
    },
    setAttribute(key: string, value: unknown) {
      span.attributes[key] = value;
      return span;
    },
  };
  return span;
};

// The test pool's `tracing` has no getActiveSpan; each test gives it one
// returning its root span.
const original = Object.getOwnPropertyDescriptor(tracing, "getActiveSpan");
const root = (span: ReturnType<typeof fakeSpan>) =>
  Object.defineProperty(tracing, "getActiveSpan", {
    configurable: true,
    value: () => span as unknown as Span,
  });

afterEach(() => {
  if (original) Object.defineProperty(tracing, "getActiveSpan", original);
  else delete (tracing as Partial<Tracing>).getActiveSpan;
});

const call = (url: string, method: string, body: () => void) => {
  const request = new Request(url, { method });
  withServerFnRoot(request, new URL(request.url), body);
};

describe("naming server function spans", () => {
  it("names a server function request's root span after the function", () => {
    const span = fakeSpan();
    root(span);
    call("https://app.example/_serverFn/abc123?payload=x", "GET", () =>
      nameServerFnSpan("mcp.list"),
    );
    expect(span.name).toBe("GET /_serverFn/mcp.list");
    expect(span.attributes["server_fn.name"]).toBe("mcp.list");
  });

  it("keeps the first name when runEffect runs again in the request", () => {
    const span = fakeSpan();
    root(span);
    call("https://app.example/_serverFn/abc123", "POST", () => {
      nameServerFnSpan("docs.create");
      nameServerFnSpan("docs.list");
    });
    expect(span.name).toBe("POST /_serverFn/docs.create");
  });

  it("leaves a page request's root span alone (SSR loaders)", () => {
    const span = fakeSpan();
    root(span);
    call("https://app.example/g/did:web:org/docs", "GET", () =>
      nameServerFnSpan("docs.list"),
    );
    expect(span.name).toBe("GET https://app.example/_serverFn/abc123");
  });

  it("does nothing outside a request", () => {
    expect(() => nameServerFnSpan("mcp.list")).not.toThrow();
  });
});
