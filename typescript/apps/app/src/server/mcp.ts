import { Effect } from "effect";
import { requireOrg } from "@/server/effect/member";
import { AppEnv } from "@/server/effect/services";

// orgMcpUrl is the org's MCP endpoint on the Habitat instance (pear's
// mcpserver.Path + "/" + org). It lives outside fns/ because a server-fn
// module's other exports are kept in the client bundle, and this one reaches
// server-only services.
export const orgMcpUrl = Effect.fn("orgMcpUrl")(function* (org: string) {
  const { org: orgDid } = yield* requireOrg(org);
  const env = yield* AppEnv;
  return new URL(`/mcp/${orgDid}`, env.APP_HABITAT_URL).toString();
});
