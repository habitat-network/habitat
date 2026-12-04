// Test stand-in for the app's PDS transport: every call a client makes lands
// in `handler`, tagged with whose host it went to ("user" for a member's own
// PDS, "group" for a group's) and the DID that host was asked for. `status`
// answers the hosts' status check; by default each host reports a session.

import { Effect, Layer } from "effect";
import { PdsTransport } from "@/server/xrpc/transport";
import type { PdsHost } from "@/server/xrpc/transport";
import type { SessionExpired } from "@/server/xrpc/errors";

export interface FakeRequest {
  as: "user" | "group";
  did: string;
  path: string;
  init: RequestInit;
}

export function fakeTransport(
  handler: (req: FakeRequest) => Response | Promise<Response>,
  status: (
    as: "user" | "group",
    did: string,
  ) => Effect.Effect<{ issuer?: string }, SessionExpired> = () =>
    Effect.succeed({ issuer: "https://pds.test" }),
): Layer.Layer<PdsTransport> {
  const host = (as: "user" | "group", did: string): PdsHost => ({
    fetch: async (path, init) => handler({ as, did, path, init }),
    status: status(as, did),
  });
  return Layer.succeed(PdsTransport, {
    user: (did) => host("user", did),
    group: (org) => host("group", org),
  });
}
