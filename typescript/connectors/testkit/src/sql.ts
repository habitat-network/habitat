// An in-memory Sql for GroupState on Node's built-in SQLite, so connector
// tests run the same schema the group Durable Object runs on
// `ctx.storage.sql`.

import { DatabaseSync } from "node:sqlite";

import type { Sql } from "@habitat-network/connector-sdk";

/** A fresh in-memory database (DatabaseSync ':memory:') behind the SDK's Sql. */
export function memorySql(): Sql {
  const db = new DatabaseSync(":memory:");
  return {
    exec<T>(query: string, ...params: unknown[]): T[] {
      const stmt = db.prepare(query);
      // Statements that return no rows (DDL, writes) are run, not iterated.
      if (stmt.columns().length === 0) {
        stmt.run(...(params as never[]));
        return [];
      }
      return stmt.all(...(params as never[])) as T[];
    },
  };
}
