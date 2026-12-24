import { createHmac } from "node:crypto";
import { describe, expect, it } from "vitest";
import { signHmacSha256, verifyHmacSha256 } from "../src/webhook.ts";

const secret = "whsec-test";
const body = JSON.stringify({ type: "message.created", channelId: "C1", messageId: "M1" });
// The fake source's own signing, so both sides agree byte for byte.
const nodeSig = "sha256=" + createHmac("sha256", secret).update(body).digest("hex");

describe("verifyHmacSha256", () => {
  it("accepts the source's signature over the raw body", async () => {
    expect(await verifyHmacSha256(secret, body, nodeSig)).toBe(true);
    expect(await verifyHmacSha256(secret, new TextEncoder().encode(body), nodeSig)).toBe(true);
    expect(await verifyHmacSha256(secret, new TextEncoder().encode(body).buffer, nodeSig)).toBe(
      true,
    );
  });

  it("accepts upper-case hex and surrounding whitespace", async () => {
    const upper = "sha256=" + nodeSig.slice(7).toUpperCase();
    expect(await verifyHmacSha256(secret, body, ` ${upper} `)).toBe(true);
  });

  it("signs the same way the source does", async () => {
    expect(await signHmacSha256(secret, body)).toBe(nodeSig);
  });

  it("rejects a signature by another secret", async () => {
    const other = "sha256=" + createHmac("sha256", "other").update(body).digest("hex");
    expect(await verifyHmacSha256(secret, body, other)).toBe(false);
  });

  it("rejects a changed body", async () => {
    expect(await verifyHmacSha256(secret, body + " ", nodeSig)).toBe(false);
  });

  it("rejects missing, malformed and truncated headers", async () => {
    for (const header of [
      undefined,
      null,
      "",
      "sha256=",
      nodeSig.slice(7), // no prefix
      "sha1=" + nodeSig.slice(7),
      nodeSig.slice(0, -2), // one byte short
      nodeSig + "00", // one byte long
      nodeSig.slice(0, -1), // odd length
      "sha256=" + "zz".repeat(32),
    ]) {
      expect(await verifyHmacSha256(secret, body, header)).toBe(false);
    }
  });

  it("never verifies with an empty secret", async () => {
    const emptySig = "sha256=" + createHmac("sha256", "").update(body).digest("hex");
    expect(await verifyHmacSha256("", body, emptySig)).toBe(false);
  });
});
