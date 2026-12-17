import { describe, expect, it } from "vitest";
import { nameServerFnSpan } from "@/server/serverFnSpan";

// A server function call's trace is named after the function: the root span
// of a /_serverFn/ request takes the first function's name, and no other
// request's root span is touched.

const fakeSpan = () => {
  const span = {
    name: "GET https://app.example/_serverFn/abc123",
    attributes: {} as Record<string, string>,
    updateName(name: string) {
      span.name = name;
    },
    setAttribute(key: string, value: string) {
      span.attributes[key] = value;
    },
  };
  return span;
};

describe("naming server function spans", () => {
  it("names a server function request's root span after the function", () => {
    const span = fakeSpan();
    const request = new Request("https://app.example/_serverFn/abc?payload=x");
    nameServerFnSpan(request, span, "listMcpServers");
    expect(span.name).toBe("GET /_serverFn/listMcpServers");
    expect(span.attributes["server_fn.name"]).toBe("listMcpServers");
  });

  it("keeps the first name when the function calls another", () => {
    const span = fakeSpan();
    const request = new Request("https://app.example/_serverFn/abc", {
      method: "POST",
    });
    nameServerFnSpan(request, span, "createDoc");
    nameServerFnSpan(request, span, "listDocs");
    expect(span.name).toBe("POST /_serverFn/createDoc");
  });

  it("leaves a page request's root span alone (SSR loaders)", () => {
    const span = fakeSpan();
    const request = new Request("https://app.example/g/did:web:org/docs");
    nameServerFnSpan(request, span, "listDocs");
    expect(span.name).toBe("GET https://app.example/_serverFn/abc123");
  });

  it("does nothing without a root span", () => {
    const request = new Request("https://app.example/_serverFn/abc");
    expect(() => nameServerFnSpan(request, undefined, "x")).not.toThrow();
  });
});
