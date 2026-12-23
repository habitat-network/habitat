// enqueueAll in a Worker: how many bodies go in each request to Queues.

import { describe, expect, it, vi } from "vitest";

import type { Envelope } from "../src/context.ts";
import { workerContext, type LaneQueues } from "../src/worker.ts";

vi.mock("cloudflare:workers", () => ({
  DurableObject: class {},
}));

const GROUP = "did:plc:group" as const;

function setup() {
  const sent: Record<"access" | "content", Envelope[][]> = { access: [], content: [] };
  const queue = (lane: "access" | "content") => ({
    sendBatch: async (msgs: { body: Envelope }[]) => {
      sent[lane].push(msgs.map((m) => m.body));
    },
  });
  const queues = { access: queue("access"), content: queue("content") };
  const groups = { idFromName: (n: string) => n, get: () => ({}) };
  const ctx = workerContext(groups as never, queues as unknown as LaneQueues)({
    group: GROUP,
    lane: "access",
    body: {},
  });
  return { ctx, sent };
}

describe("enqueueAll", () => {
  it("sends 100 bodies a request, in order, to the lane's queue", async () => {
    const { ctx, sent } = setup();
    const bodies = Array.from({ length: 250 }, (_, i) => ({ t: "x.apply", i }));
    await ctx.enqueueAll("access", bodies);
    expect(sent.access.map((b) => b.length)).toEqual([100, 100, 50]);
    expect(sent.access.flat()).toEqual(
      bodies.map((body) => ({ group: GROUP, lane: "access", body })),
    );
    expect(sent.content).toEqual([]);
  });

  it("keeps each request under Queues' 256 KB, counted in UTF-8", async () => {
    const { ctx, sent } = setup();
    // 30 KB each in UTF-8, 10,000 characters.
    const bodies = Array.from({ length: 20 }, (_, i) => ({ i, s: "\u20ac".repeat(10_000) }));
    await ctx.enqueueAll("content", bodies);
    expect(sent.content.flat().map((e) => e.body)).toEqual(bodies);
    for (const b of sent.content) {
      expect(new TextEncoder().encode(JSON.stringify(b)).length).toBeLessThan(256_000);
    }
    expect(sent.content).toHaveLength(3);
  });

  it("sends nothing for no bodies", async () => {
    const { ctx, sent } = setup();
    await ctx.enqueueAll("access", []);
    expect(sent).toEqual({ access: [], content: [] });
  });
});
