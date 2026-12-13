import { describe, expect, it } from "vitest";
import { joinLink } from "@/lib/joinLink";

describe("joinLink", () => {
  it("points at the group's join page", () => {
    expect(
      joinLink("https://app.habitat.network", "did:web:x.id.habitat.network"),
    ).toBe("https://app.habitat.network/join/did:web:x.id.habitat.network");
  });
});
