import { describe, expect, it } from "vitest";
import { normalizeSpaceUri } from "internal/spaceSync";
import { currentSpaceUri } from "@/lib/spaceUri";

const did = "did:web:v7buyb.id.habitat.network";
const current = `at:space/${did}/network.habitat.docs/3mze2pvdvns22`;
const legacy = `at://${did}/space/network.habitat.docs/3mze2pvdvns22`;

describe("currentSpaceUri", () => {
  it("rewrites the older at://{did}/space/... form", () => {
    expect(currentSpaceUri(legacy)).toBe(current);
  });

  it("rewrites a legacy record URI within a space", () => {
    expect(
      currentSpaceUri(`${legacy}/did:plc:abc/network.habitat.docs.crdt/self`),
    ).toBe(`${current}/did:plc:abc/network.habitat.docs.crdt/self`);
  });

  it("leaves a current space URI and other strings alone", () => {
    expect(currentSpaceUri(current)).toBe(current);
    expect(currentSpaceUri(`at://${did}/app.bsky.feed.post/abc`)).toBe(
      `at://${did}/app.bsky.feed.post/abc`,
    );
    expect(currentSpaceUri("not-a-uri")).toBe("not-a-uri");
  });

  it("agrees with the syncer's normalizeSpaceUri", () => {
    for (const uri of [legacy, current, "not-a-uri"]) {
      expect(currentSpaceUri(uri)).toBe(normalizeSpaceUri(uri));
    }
  });
});
