// @vitest-environment node
import { it } from "@effect/vitest";
import { Effect, Exit } from "effect";
import { describe, expect } from "vitest";
import { normalizeSpaceUri, parseSpaceRef } from "./wire";

const SPACE = "at:space/did:plc:alice/com.example.board/main";

describe("parseSpaceRef", () => {
  it.effect("parses a space ref into its authority, type and skey", () =>
    Effect.gen(function* () {
      const ref = yield* parseSpaceRef(SPACE);
      expect([ref.spaceDid, ref.spaceType, ref.skey]).toEqual([
        "did:plc:alice",
        "com.example.board",
        "main",
      ]);
    }),
  );

  it.effect("accepts the older at://{did}/space/... form", () =>
    Effect.gen(function* () {
      const ref = yield* parseSpaceRef(
        "at://did:plc:alice/space/com.example.board/main",
      );
      expect(ref.toString()).toBe(SPACE);
    }),
  );

  it.effect("rejects record URIs and public repo URIs", () =>
    Effect.gen(function* () {
      for (const bad of [
        `${SPACE}/did:plc:bob/com.example.post/1`,
        "at://did:plc:alice/com.example.post/1",
        "https://example.com",
      ]) {
        const exit = yield* Effect.exit(parseSpaceRef(bad));
        expect(Exit.isFailure(exit)).toBe(true);
      }
    }),
  );
});

describe("normalizeSpaceUri", () => {
  it("rewrites the older form, record URIs included", () => {
    expect(
      normalizeSpaceUri(
        "at://did:plc:alice/space/com.example.board/main/did:plc:bob/com.example.post/1",
      ),
    ).toBe(`${SPACE}/did:plc:bob/com.example.post/1`);
  });

  it("leaves current space URIs and public URIs alone", () => {
    for (const uri of [SPACE, "at://did:plc:alice/com.example.post/1"])
      expect(normalizeSpaceUri(uri)).toBe(uri);
  });
});
