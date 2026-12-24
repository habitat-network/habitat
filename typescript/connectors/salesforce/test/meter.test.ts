// Which part of the allowance each kind of call may use.

import { expect, it } from "vitest";

import type { Calls, Counts } from "../src/allowance.ts";
import { Meter } from "../src/meter.ts";

const NONE: Counts = { poll: 0, round: 0, fetch: 0, choice: 0, other: 0 };
/** After these calls of the day, 1000 being allowed. */
function after(day: Partial<Counts>, needs: Partial<Meter> = {}) {
  const usage = { used: 0, limit: 5000, at: 0 };
  const calls: Calls = { day: { ...NONE, ...day }, recent: { ...NONE }, allowed: 1000, usage };
  return Object.assign(new Meter(undefined as never, () => 0, calls), needs);
}

it("makes no more calls once it read so much, and says that the next one could", () => {
  const usage = { used: 0, limit: 5000, at: 0 };
  const calls: Calls = { day: { ...NONE }, recent: { ...NONE }, allowed: 1000, usage };
  const meter = new Meter(undefined as never, () => 0, calls, { calls: 150, read: 1000 });
  meter.hasRead("fetch", 999);
  expect(meter.more("fetch")).toBe(true);
  expect(meter.isCut).toBe(false);
  meter.hasRead("poll", 1);
  expect(["fetch", "round", "poll"].map((kind) => meter.more(kind as "poll"))).not.toContain(true);
  expect(meter.isCut).toBe(true);
  expect(meter.polls).toEqual({ calls: 0, read: 1 });
});

it("fetches have a third of the rounds' part while something is to be listed, else all", () => {
  expect(after({ fetch: 249 }, { needsLists: true }).more("fetch")).toBe(true);
  expect(after({ fetch: 250 }, { needsLists: true }).more("fetch")).toBe(false);
  expect(after({ fetch: 749 }).more("fetch")).toBe(true);
  expect(after({ fetch: 750 }).more("fetch")).toBe(false);
  expect(after({ round: 700, fetch: 50 }).more("fetch")).toBe(false);
});

it("listings leave that third while something is to be fetched, else have all", () => {
  expect(after({ round: 499 }, { needsFetches: true }).more("round")).toBe(true);
  expect(after({ round: 500 }, { needsFetches: true }).more("round")).toBe(false);
  expect(after({ round: 749 }).more("round")).toBe(true);
  expect(after({ round: 750 }).more("round")).toBe(false);
});

it("listings have all, and fetches nothing, while one is about to grow too old", () => {
  const needs = { needsLists: true, needsFetches: true, isLate: true };
  expect(after({ round: 749 }, needs).more("round")).toBe(true);
  expect(after({}, needs).more("fetch")).toBe(false);
});

it("50 calls for choices are nobody else's, more of them are", () => {
  expect(after({ poll: 999, choice: 50 }).more("other")).toBe(true);
  expect(after({ poll: 999, choice: 50 }).more("poll")).toBe(true);
  expect(after({ poll: 999, choice: 51 }).more("other")).toBe(false);
  expect(after({ poll: 1000, choice: 49 }).more("choice")).toBe(true);
  expect(after({ poll: 1000, choice: 50 }).more("choice")).toBe(false);
});
