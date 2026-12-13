import { describe, expect, it } from "vitest";
import { afterMemberSignIn } from "@/server/oauth";

describe("afterMemberSignIn", () => {
  it("returns to the join page the sign-in started from", () => {
    expect(afterMemberSignIn({ joinOrg: "did:web:org.example" })).toEqual({
      to: "/join/$org",
      params: { org: "did:web:org.example" },
    });
  });

  it("goes home otherwise", () => {
    expect(afterMemberSignIn({})).toEqual({ to: "/" });
  });

  it("follows nothing but a DID", () => {
    expect(afterMemberSignIn({ joinOrg: "https://evil.example" })).toEqual({
      to: "/",
    });
  });
});
