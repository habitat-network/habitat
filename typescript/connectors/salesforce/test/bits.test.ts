import { describe, expect, it } from "vitest";

import { bits } from "../src/bits.ts";

describe("bits", () => {
  it("round-trips slots past 64", () => {
    const slots = [0, 5, 63, 64, 130];
    expect(bits.slots(bits.of(slots))).toEqual(slots);
    expect(bits.slots(bits.of([130, 0, 64, 5, 63, 0]))).toEqual(slots);
  });

  it("is lower-case hex without leading zeros, and empty for no slots", () => {
    expect(bits.of([])).toBe("");
    expect(bits.slots("")).toEqual([]);
    expect(bits.of([0, 1, 3, 5, 7])).toBe("ab");
    expect(bits.of([64])).toBe("10000000000000000");
  });

  it("adds, drops, meets and joins", () => {
    const a = bits.of([1, 70]);
    expect(bits.has(a, 70)).toBe(true);
    expect(bits.has(a, 69)).toBe(false);
    expect(bits.has("", 0)).toBe(false);
    expect(bits.add(a, 2)).toBe(bits.of([1, 2, 70]));
    expect(bits.add(a, 1)).toBe(a);
    expect(bits.drop(a, 70)).toBe(bits.of([1]));
    expect(bits.drop(a, 3)).toBe(a);
    expect(bits.drop(bits.of([4]), 4)).toBe("");
    expect(bits.and(a, bits.of([1, 2]))).toBe(bits.of([1]));
    expect(bits.and(a, bits.of([2]))).toBe("");
    expect(bits.or(a, bits.of([2]))).toBe(bits.of([1, 2, 70]));
    expect(bits.or("", "")).toBe("");
  });
});
