import { describe, expect, it } from "vitest";
import {
  formatExplorerUri,
  parseExplorerUri,
  spaceOf,
  truncate,
} from "@/lib/explorerUri";

const org = "did:plc:org";

describe("parseExplorerUri", () => {
  it("reads a URI cut at the space type", () => {
    expect(parseExplorerUri(`at:space/${org}/org.atgrp.members`)).toEqual({
      path: { did: org, spaceType: "org.atgrp.members" },
    });
  });

  it("accepts a stray colon, the at:// form and a bare DID", () => {
    for (const input of [
      `at:space:/${org}/x.y.z/`,
      `at://${org}/x.y.z`,
      ` ${org}/x.y.z `,
    ]) {
      expect(parseExplorerUri(input)).toEqual({
        path: { did: org, spaceType: "x.y.z" },
      });
    }
  });

  it("reads a full record URI", () => {
    expect(
      parseExplorerUri(`at:space/${org}/t.y.p/self/did:plc:bob/c.o.l/3abc`),
    ).toEqual({
      path: {
        did: org,
        spaceType: "t.y.p",
        skey: "self",
        repo: "did:plc:bob",
        collection: "c.o.l",
        rkey: "3abc",
      },
    });
  });

  it("refuses what isn't a space URI", () => {
    expect(parseExplorerUri("")).toHaveProperty("error");
    expect(parseExplorerUri("at:space/")).toHaveProperty("error");
    expect(parseExplorerUri("at:space/nope/x.y.z")).toHaveProperty("error");
    expect(
      parseExplorerUri(`at:space/${org}/t.y.p/self/notadid`),
    ).toHaveProperty("error");
    expect(
      parseExplorerUri(`at:space/${org}/a/b/did:plc:c/d/e/f`),
    ).toHaveProperty("error");
  });
});

describe("formatExplorerUri", () => {
  it("round-trips a path and stops at its first missing segment", () => {
    const uri = `at:space/${org}/t.y.p/self/did:plc:bob`;
    const parsed = parseExplorerUri(uri);
    if (!("path" in parsed)) throw new Error(parsed.error);
    expect(formatExplorerUri(parsed.path)).toBe(uri);
    expect(formatExplorerUri(truncate(parsed.path, 2))).toBe(
      `at:space/${org}/t.y.p`,
    );
    expect(spaceOf(parsed.path)).toBe(`at:space/${org}/t.y.p/self`);
    expect(spaceOf(truncate(parsed.path, 2))).toBeUndefined();
  });
});
