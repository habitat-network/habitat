import { Effect } from "effect";
import { requireOrg } from "@/server/group/gate";
import { AtgrpHosts } from "@/server/xrpc/atgrpHosts";

// orgMcpUrl is the org's MCP endpoint on its own host (pear's
// mcpserver.Path + "/" + org). It lives outside fns/ because a server-fn
// module's other exports are kept in the client bundle, and this one reaches
// server-only services.
export const orgMcpUrl = Effect.fn("orgMcpUrl")(function* (org: string) {
  const { org: orgDid } = yield* requireOrg(org);
  const { origin } = yield* (yield* AtgrpHosts).hostOf(orgDid);
  return new URL(`/mcp/${orgDid}`, origin).toString();
});
