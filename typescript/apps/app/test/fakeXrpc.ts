// Test stand-in for the app's Xrpc: every call a client makes lands in
// `handler`, tagged with whose host it went to ("user" for a member's own
// PDS, "group" for a group's) and the DID that host was asked for. `status`
// answers the hosts' status check; by default each host reports a session.

import { Effect, Layer } from "effect";
import { AppEnv } from "@/server/effect/services";
import { Xrpc } from "@/server/xrpc/client";
import type { SessionExpired } from "@/server/xrpc/errors";
import type { PdsHost } from "@/server/xrpc/transport";

export interface FakeRequest {
  as: "user" | "group";
  did: string;
  path: string;
  init: RequestInit;
}

export function fakeXrpc(
  handler: (req: FakeRequest) => Response | Promise<Response>,
  status: (
    as: "user" | "group",
    did: string,
  ) => Effect.Effect<{ issuer?: string }, SessionExpired> = () =>
    Effect.succeed({ issuer: "https://pds.test" }),
): Layer.Layer<Xrpc> {
  const host = (as: "user" | "group", did: string): PdsHost => ({
    fetch: async (path, init) => handler({ as, did, path, init }),
    status: status(as, did),
  });
  // Xrpc reads the group host's address from AppEnv.
  return Xrpc.layerWith(() => ({
    user: (did) => host("user", did),
    group: (org) => host("group", org),
  })).pipe(Layer.provide(AppEnv.layer));
}
