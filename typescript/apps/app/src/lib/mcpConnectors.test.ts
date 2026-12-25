import { describe, expect, it } from "vitest";
import { providerConnectionName } from "./mcpConnectors";

describe("providerConnectionName", () => {
  it("names the connector of the server's provider, whatever the server is called", () => {
    expect(providerConnectionName({ provider: "slack.com" })).toBe("Slack");
  });

  it("falls back to the provider ID when no connector has it", () => {
    expect(providerConnectionName({ provider: "example.org" })).toBe(
      "example.org",
    );
  });

  it("is null for a custom server", () => {
    expect(providerConnectionName({})).toBeNull();
  });
});
