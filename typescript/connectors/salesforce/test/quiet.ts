// For tests of random histories: nothing is logged, and hashes take no time.

import { createHash } from "node:crypto";

import { afterEach, beforeEach, vi } from "vitest";

beforeEach(() => void vi.spyOn(console, "warn").mockImplementation(() => {}));
beforeEach(() => void vi.spyOn(console, "error").mockImplementation(() => {}));
// Node hashes on another thread, so how long that takes would decide what runs in between.
beforeEach(() => {
  const digest = async (_: unknown, data: Uint8Array) =>
    Uint8Array.from(createHash("sha256").update(data).digest()).buffer;
  vi.spyOn(crypto.subtle, "digest").mockImplementation(digest as typeof crypto.subtle.digest);
});
afterEach(() => void vi.restoreAllMocks());
