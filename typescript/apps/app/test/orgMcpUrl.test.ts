import { Effect } from "effect";
import { expect, it, vi } from "vitest";
import { orgMcpUrl } from "@/server/mcp";
import { fakeHosts, HOST } from "./fakeHosts";

const ORG = "did:web:org.example";
const MEMBER = "did:plc:member";

// requireOrg answers with the signed-in member and the org they belong to.
vi.mock("@/server/group/gate", () => ({
  requireOrg: () => Effect.succeed({ did: MEMBER, org: ORG }),
}));

it("points MCP clients at the org's endpoint on its own host", async () => {
  const url = await Effect.runPromise(
    orgMcpUrl(ORG).pipe(Effect.provide(fakeHosts)),
  );
  expect(url).toBe(`${HOST.origin}/mcp/${ORG}`);
});
