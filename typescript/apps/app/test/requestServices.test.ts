import { Effect, ManagedRuntime } from "effect";
import { describe, expect, it, vi } from "vitest";
import { IsolateLayer, provideRequestServices } from "@/server/effect/layers";
import { OAuth } from "@/server/effect/services";
import { GroupAccess } from "@/server/group/access";
import { Xrpc } from "@/server/xrpc/client";
import { SpaceCredentials } from "@/server/xrpc/credential";
import { createOAuthClient } from "@/server/oauth";

vi.mock("@/server/oauth", async () => {
  const fake = await import("./fakeOAuth");
  return { ...fake, createOAuthClient: vi.fn(fake.createOAuthClient) };
});

// Each request must get its own OAuth client: a shared one keeps a restore
// that a finished request left pending, and later restores of that DID spin
// on it until the isolate runs out of memory. The space credentials are
// minted with the request's sessions and GroupAccess caches what it read
// for the request, so they're per run too. Xrpc holds nothing per request
// and is shared.
describe("provideRequestServices", () => {
  const read = Effect.gen(function* () {
    return {
      oauth: yield* OAuth,
      credentials: yield* SpaceCredentials,
      access: yield* GroupAccess,
      xrpc: yield* Xrpc,
    };
  });
  const services = read.pipe(provideRequestServices);

  it("builds fresh request services for every run, and shares Xrpc", async () => {
    const runtime = ManagedRuntime.make(IsolateLayer);
    try {
      const first = await runtime.runPromise(services);
      const second = await runtime.runPromise(services);
      expect(first.oauth).not.toBe(second.oauth);
      expect(first.credentials).not.toBe(second.credentials);
      expect(first.access).not.toBe(second.access);
      expect(first.xrpc).toBe(second.xrpc);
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
      expect(first.credentials).toBe(second.credentials);
      expect(first.access).toBe(second.access);
    } finally {
      await runtime.dispose();
    }
  });

  it("builds no OAuth client for a run that makes no credential read", async () => {
    const runtime = ManagedRuntime.make(IsolateLayer);
    try {
      vi.mocked(createOAuthClient).mockClear();
      await runtime.runPromise(services);
      expect(createOAuthClient).not.toHaveBeenCalled();
    } finally {
      await runtime.dispose();
    }
  });
});
