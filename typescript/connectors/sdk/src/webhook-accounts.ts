// The source account each group's connection holds, for the groups that
// connected through Habitat's shared app, whose webhooks name it. Lives in
// the registry's SQLite database beside its `connector_groups` table.

import type { Sql } from "./state.ts";

export class WebhookAccounts {
  constructor(private readonly sql: Sql) {
    sql.exec(`CREATE TABLE IF NOT EXISTS connector_webhook_accounts (
      did TEXT PRIMARY KEY,
      account TEXT NOT NULL
    )`);
    sql.exec(
      "CREATE INDEX IF NOT EXISTS connector_webhook_accounts_account ON connector_webhook_accounts (account)",
    );
  }

  /**
   * Records the account for the group; null records that the group was
   * asked and has none (an empty account), which differs from never asked.
   */
  set(did: string, account: string | null): void {
    this.sql.exec(
      `INSERT INTO connector_webhook_accounts (did, account) VALUES (?, ?)
       ON CONFLICT (did) DO UPDATE SET account = excluded.account`,
      did,
      account ?? "",
    );
  }

  /** Drops the group's row, so it reads as never asked. */
  forget(did: string): void {
    this.sql.exec("DELETE FROM connector_webhook_accounts WHERE did = ?", did);
  }

  /** The registered groups whose shared-app webhooks name account. */
  groupsFor(account: string): string[] {
    if (account === "") return [];
    return this.sql
      .exec<{ did: string }>(
        `SELECT w.did FROM connector_webhook_accounts w
         JOIN connector_groups g ON g.did = w.did
         WHERE w.account = ? ORDER BY w.did`,
        account,
      )
      .map((r) => r.did);
  }

  /** The registered groups never asked for their account, by did. */
  groupsWithout(): string[] {
    return this.sql
      .exec<{ did: string }>(
        `SELECT g.did FROM connector_groups g
         LEFT JOIN connector_webhook_accounts w ON w.did = g.did
         WHERE w.did IS NULL ORDER BY g.did`,
      )
      .map((r) => r.did);
  }
}
