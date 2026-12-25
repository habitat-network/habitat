import { describe, expect, it } from "vitest";
import { clientMetadata } from "@/server/oauth";

describe("clientMetadata", () => {
  it("asks for the MCP scope, which pear's /mcp endpoint requires", () => {
    const { scope } = clientMetadata("https://brain.example");

    expect(scope?.split(" ")).toContain("mcp");
  });
});
