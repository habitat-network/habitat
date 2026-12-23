import { describe, expect, it } from "vitest";

import type { GroupContext } from "../src/context.ts";
import { PearError } from "../src/pear.ts";
import type { Did } from "../src/pear.ts";
import {
  MEMBER_EMAIL_COLLECTION,
  isSpaceNotFound,
  memberEmails,
  membersSpace,
  metadataSpace,
  recordKey,
  spaceUri,
  toRecordValue,
  withoutNulls,
} from "../src/records.ts";

const group = "did:plc:group" as Did;

describe("recordKey", () => {
  it("leaves a valid record key alone", () => {
    expect(recordKey("U012AB")).toBe("U012AB");
    expect(recordKey("a.b_c:d-e")).toBe("a.b_c:d-e");
  });

  it("escapes characters outside the record key alphabet, and ~ itself", () => {
    expect(recordKey("a@b.co")).toBe("a~40~b.co");
    expect(recordKey("a~b")).toBe("a~7e~b");
  });
});

describe("toRecordValue", () => {
  it("turns non-integer numbers into decimal strings, deeply", () => {
    expect(toRecordValue({ a: 1.5, b: [2, 0.1] })).toEqual({ a: "1.5", b: [2, "0.1"] });
  });

  it("drops undefined fields", () => {
    expect(toRecordValue({ a: undefined, b: "x" })).toEqual({ b: "x" });
  });

  it("removes NUL characters from strings and keys, deeply", () => {
    const value = { "a\u0000b": ["x\u0000y\u0000", { c: "\u0000" }], d: "plain" };
    expect(toRecordValue(value)).toEqual({ ab: ["xy", { c: "" }], d: "plain" });
  });

  it("leaves nulls out at every depth", () => {
    expect(withoutNulls({ a: null, b: [1, null, { c: null, d: "x" }], e: 0, f: "" })).toEqual({
      b: [1, { d: "x" }],
      e: 0,
      f: "",
    });
  });
});

describe("space URIs", () => {
  it("builds the URI of a space", () => {
    expect(spaceUri(group, "t.y.pe", "k")).toBe("at:space/did:plc:group/t.y.pe/k");
    expect(membersSpace(group)).toBe("at:space/did:plc:group/org.atgrp.members/self");
    expect(metadataSpace(group)).toBe("at:space/did:plc:group/network.habitat.metadata/self");
  });

  it("recognizes SpaceNotFound only", () => {
    expect(isSpaceNotFound(new PearError(404, "SpaceNotFound"))).toBe(true);
    expect(isSpaceNotFound(new PearError(500, "Boom"))).toBe(false);
    expect(isSpaceNotFound(new Error("SpaceNotFound"))).toBe(false);
  });
});

describe("memberEmails", () => {
  const ctxWith = (listRecords: (space: string, collection: string) => Promise<unknown>) =>
    ({ group, pear: { listRecords } }) as unknown as GroupContext;

  it("reads emails from the metadata space, keyed by member DID", async () => {
    const calls: string[][] = [];
    const ctx = ctxWith(async (space, collection) => {
      calls.push([space, collection]);
      return [
        { rkey: "did:plc:a", value: { email: "a@b.co" } },
        { rkey: "did:plc:b", value: {} },
      ];
    });
    expect(await memberEmails(ctx)).toEqual([
      { did: "did:plc:a", email: "a@b.co" },
      { did: "did:plc:b", email: undefined },
    ]);
    expect(calls).toEqual([[metadataSpace(group), MEMBER_EMAIL_COLLECTION]]);
  });

  it("is empty while the metadata space does not exist", async () => {
    const ctx = ctxWith(async () => {
      throw new PearError(404, "SpaceNotFound");
    });
    expect(await memberEmails(ctx)).toEqual([]);
  });

  it("rethrows any other error", async () => {
    const ctx = ctxWith(async () => {
      throw new PearError(500, "Boom");
    });
    await expect(memberEmails(ctx)).rejects.toThrow("Boom");
  });
});
