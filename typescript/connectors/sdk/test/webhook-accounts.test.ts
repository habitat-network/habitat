import { DatabaseSync } from "node:sqlite";

import { describe, expect, it } from "vitest";

import type { Sql } from "../src/state.ts";
import {
  BACKFILL_COOLDOWN_MS,
  BACKFILL_MAX_GROUPS,
  WebhookAccounts,
} from "../src/webhook-accounts.ts";

function memorySql(): Sql {
  const db = new DatabaseSync(":memory:");
  return {
    exec<T>(query: string, ...params: unknown[]): T[] {
      const stmt = db.prepare(query);
      if (stmt.columns().length === 0) {
        stmt.run(...(params as never[]));
        return [];
      }
      return stmt.all(...(params as never[])) as T[];
    },
  };
}

function setup(groups: string[], now?: () => number) {
  const sql = memorySql();
  sql.exec("CREATE TABLE connector_groups (did TEXT PRIMARY KEY, connected_at INTEGER NOT NULL)");
  for (const g of groups) sql.exec("INSERT INTO connector_groups VALUES (?, 1)", g);
  return new WebhookAccounts(sql, now);
}

describe("WebhookAccounts", () => {
  it("lists a group as unasked until its account is set, even to none", () => {
    const w = setup(["b", "a", "c"]);
    expect(w.groupsWithout()).toEqual(["a", "b", "c"]);
    w.set("a", "T1");
    w.set("b", null);
    expect(w.groupsWithout()).toEqual(["c"]);
    expect(w.groupsFor("T1")).toEqual(["a"]);
  });

  it("never routes to the empty account of a group asked and found none", () => {
    const w = setup(["a"]);
    w.set("a", null);
    expect(w.groupsFor("")).toEqual([]);
  });

  it("forgetting a group makes it unasked again", () => {
    const w = setup(["a"]);
    w.set("a", "T1");
    w.forget("a");
    expect(w.groupsWithout()).toEqual(["a"]);
    expect(w.groupsFor("T1")).toEqual([]);
  });

  it("ignores unregistered groups", () => {
    const w = setup(["a"]);
    w.set("x", "T1");
    w.set("a", "T1");
    expect(w.groupsFor("T1")).toEqual(["a"]);
    expect(w.groupsWithout()).toEqual([]);
  });

  it("moves a group to its new account", () => {
    const w = setup(["a"]);
    w.set("a", "T1");
    w.set("a", "T2");
    expect(w.groupsFor("T1")).toEqual([]);
    expect(w.groupsFor("T2")).toEqual(["a"]);
  });

  describe("claimBackfill", () => {
    it("gives the groups never asked, and not again until the cooldown is over", () => {
      let t = 1_000_000;
      const w = setup(["a", "b", "c"], () => t);
      w.set("c", "T1");
      expect(w.claimBackfill()).toEqual(["a", "b"]);
      // a's account was read; b's refresh failed, so it has no row still.
      w.set("a", null);
      expect(w.groupsWithout()).toEqual(["b"]);
      expect(w.claimBackfill()).toEqual([]);
      t += BACKFILL_COOLDOWN_MS - 1;
      expect(w.claimBackfill()).toEqual([]);
      t += 1;
      expect(w.claimBackfill()).toEqual(["b"]);
      expect(w.claimBackfill()).toEqual([]);
    });

    it("gives at most BACKFILL_MAX_GROUPS at once, the longest untried first", () => {
      let t = 1_000_000;
      const all = Array.from({ length: BACKFILL_MAX_GROUPS + 3 }, (_, i) => `g${String(i).padStart(3, "0")}`);
      const w = setup(all, () => t);
      expect(w.claimBackfill()).toEqual(all.slice(0, BACKFILL_MAX_GROUPS));
      // The rest were not tried, so they need not wait.
      t += 1;
      expect(w.claimBackfill()).toEqual(all.slice(BACKFILL_MAX_GROUPS));
      t += BACKFILL_COOLDOWN_MS;
      expect(w.claimBackfill()).toEqual(all.slice(0, BACKFILL_MAX_GROUPS));
    });

    it("a group forgotten and connected again is tried at once", () => {
      const w = setup(["a"], () => 1_000_000);
      expect(w.claimBackfill()).toEqual(["a"]);
      w.forget("a");
      expect(w.claimBackfill()).toEqual(["a"]);
    });

    it("ignores unregistered groups", () => {
      const w = setup(["a"]);
      w.set("a", "T1");
      expect(w.claimBackfill()).toEqual([]);
    });
  });
});
