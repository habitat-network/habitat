import { describe, expect, it } from "vitest";
import { HabitatError, NotAMember, userMessage } from "@/server/effect/errors";

describe("userMessage", () => {
  it("passes Habitat's own message through", () => {
    expect(
      userMessage(
        new HabitatError({
          nsid: "a.b.c",
          status: 403,
          message: "Not allowed",
        }),
      ),
    ).toBe("Not allowed");
  });

  it("shows pear's explanation of a rejected request, not the raw response", () => {
    const rejected = new HabitatError({
      nsid: "network.habitat.mcp.addServer",
      status: 400,
      message: "network.habitat.mcp.addServer failed (400): {...}",
      detail: 'url must be an absolute http or https URL: "nope"',
    });
    expect(userMessage(rejected)).toBe(
      'url must be an absolute http or https URL: "nope"',
    );
    expect(
      userMessage(
        new HabitatError({
          nsid: rejected.nsid,
          status: 500,
          message: rejected.message,
          detail: "internal detail",
        }),
      ),
    ).toBe(rejected.message);
  });

  it("doesn't say whether a group the member isn't in exists", () => {
    expect(userMessage(new NotAMember({ org: "did:web:org.example" }))).toBe(
      "You aren't a member of that group",
    );
  });
});
