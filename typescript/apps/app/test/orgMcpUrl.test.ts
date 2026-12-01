import { env } from "cloudflare:workers";
import { Effect } from "effect";
import { expect, it, vi } from "vitest";
import { orgMcpUrl } from "@/server/fns/mcp";
import { AppEnv } from "@/server/effect/services";

const ORG = "did:web:org.example";
const MEMBER = "did:plc:member";

// requireOrg answers with the signed-in member and the org they belong to.
vi.mock("@/server/effect/member", () => ({
  requireOrg: () => Effect.succeed({ did: MEMBER, org: ORG }),
}));

it("points MCP clients at the org's endpoint, not the member's", async () => {
  const url = await Effect.runPromise(
    orgMcpUrl(ORG).pipe(
      Effect.provideService(AppEnv, {
        ...env,
        APP_HABITAT_URL: "https://pear.example",
      } as Env),
    ),
  );
  expect(url).toBe(`https://pear.example/mcp/${ORG}`);
});
