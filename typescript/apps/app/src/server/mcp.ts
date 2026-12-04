import type { DidString } from "@atproto/syntax";
import { Effect } from "effect";
import { requireOrg } from "@/server/group/gate";
import { AppEnv } from "@/server/effect/services";
import { Xrpc } from "@/server/xrpc/client";
import { groupHostService } from "@/server/xrpc/routes";

// gateway is pear's MCP gateway, called as the member through their PDS.
// Every network.habitat.mcp.* call names its group in its params or body.
// Like orgMcpUrl, it lives outside fns/ to stay out of the client bundle.
export const gateway = Effect.fn("mcp.gateway")(function* (did: DidString) {
  const xrpc = yield* Xrpc;
  return xrpc.asUser(did).proxyTo(yield* groupHostService);
});

// orgMcpUrl is the org's MCP endpoint on the Habitat instance (pear's
// mcpserver.Path + "/" + org). It lives outside fns/ because a server-fn
// module's other exports are kept in the client bundle, and this one reaches
// server-only services.
export const orgMcpUrl = Effect.fn("orgMcpUrl")(function* (org: string) {
  const { org: orgDid } = yield* requireOrg(org);
  const env = yield* AppEnv;
  return new URL(`/mcp/${orgDid}`, env.APP_HABITAT_URL).toString();
});
