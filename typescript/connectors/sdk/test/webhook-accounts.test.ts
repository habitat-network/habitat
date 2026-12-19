import { DatabaseSync } from "node:sqlite";

import { describe, expect, it } from "vitest";

import type { Sql } from "../src/state.ts";
import { WebhookAccounts } from "../src/webhook-accounts.ts";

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

function setup(groups: string[]) {
  const sql = memorySql();
  sql.exec("CREATE TABLE connector_groups (did TEXT PRIMARY KEY, connected_at INTEGER NOT NULL)");
  for (const g of groups) sql.exec("INSERT INTO connector_groups VALUES (?, 1)", g);
  return new WebhookAccounts(sql);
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
});
