import { describe, expect, it } from "vitest";
import { FLOWS, clientMetadata, redirectUri } from "@/server/oauth";

describe("OAuth flows", () => {
  it("registers each flow's redirect URI, members' first", () => {
    const metadata = clientMetadata("https://app.test/");
    expect(metadata.redirect_uris).toEqual([
      "https://app.test/oauth/callback",
      "https://app.test/oauth/connect/callback",
      "https://app.test/oauth/create/callback",
    ]);
    for (const flow of Object.keys(FLOWS) as (keyof typeof FLOWS)[]) {
      expect(metadata.redirect_uris).toContain(
        redirectUri("https://app.test/", flow),
      );
    }
  });

  it("asks for the group scope only in the group flows", () => {
    expect(FLOWS.member.scope).not.toEqual(FLOWS.connect.scope);
    expect(FLOWS.connect.scope).toEqual(FLOWS.create.scope);
  });
});
