import { describe, expect, it } from "vitest";
import { DatabaseSync } from "node:sqlite";
import { GroupState, asyncGroupState, type Sql } from "../src/state.ts";
import { guardedAccessPear } from "../src/context.ts";
import type { Did, PearApi } from "../src/pear.ts";

function sql(): Sql {
  const db = new DatabaseSync(":memory:");
  return {
    exec: <T>(q: string, ...p: unknown[]) =>
      db.prepare(q).all(...(p as never[])) as T[],
  };
}

describe("guardedAccessPear", () => {
  it("drops an older result that finishes after a newer one", async () => {
    const state = asyncGroupState(new GroupState(sql()));
    const writes: Did[][] = [];
    let releaseSlow!: () => void;
    const slow = new Promise<void>((r) => (releaseSlow = r));
    const pear = {
      async setMembers(_space: string, readers: Did[]) {
        if (readers[0] === "did:plc:old") await slow;
        writes.push(readers);
      },
    } as unknown as PearApi;
    const access = guardedAccessPear(pear, state);
    const g1 = await state.nextGeneration("ch:C1");
    const g2 = await state.nextGeneration("ch:C1");
    // The newer result is applied first; the older one must then be dropped.
    expect(await access.setMembers("s", ["did:plc:new"], { key: "ch:C1", gen: g2 })).toBe(true);
    const older = access.setMembers("s", ["did:plc:old"], { key: "ch:C1", gen: g1 });
    releaseSlow();
    expect(await older).toBe(false);
    expect(writes).toEqual([["did:plc:new"]]);
  });

  it("serialises results for one key so a claim never overtakes a write", async () => {
    const state = asyncGroupState(new GroupState(sql()));
    const order: string[] = [];
    let release!: () => void;
    const gate = new Promise<void>((r) => (release = r));
    const pear = {
      async setMembers(_s: string, readers: Did[]) {
        order.push(`start ${readers[0]}`);
        if (readers[0] === "did:plc:a") await gate;
        order.push(`end ${readers[0]}`);
      },
    } as unknown as PearApi;
    const access = guardedAccessPear(pear, state);
    const g1 = await state.nextGeneration("k");
    const g2 = await state.nextGeneration("k");
    const a = access.setMembers("s", ["did:plc:a"], { key: "k", gen: g1 });
    const b = access.setMembers("s", ["did:plc:b"], { key: "k", gen: g2 });
    await new Promise((r) => setTimeout(r, 10));
    release();
    expect(await Promise.all([a, b])).toEqual([true, true]);
    expect(order).toEqual(["start did:plc:a", "end did:plc:a", "start did:plc:b", "end did:plc:b"]);
  });
});
