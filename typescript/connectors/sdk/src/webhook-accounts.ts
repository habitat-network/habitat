// The source account each group's connection holds, for the groups that
// connected through Habitat's shared app, whose webhooks name it. Lives in
// the registry's SQLite database beside its `connector_groups` table.
//
// A shared webhook that names an account no group has asks the groups never
// asked for theirs (the backfill). Anyone can send such a webhook, before it
// is verified, and a group whose account can't be read stays unasked: so
// each group is tried at most once per BACKFILL_COOLDOWN_MS, and at most
// BACKFILL_MAX_GROUPS per webhook.

import type { Sql } from "./state.ts";

/** How long a group the backfill tried is left before a webhook has it tried again. */
export const BACKFILL_COOLDOWN_MS = 10 * 60 * 1000;
/** How many groups one webhook's backfill tries. */
export const BACKFILL_MAX_GROUPS = 20;

export class WebhookAccounts {
  constructor(
    private readonly sql: Sql,
    private readonly now: () => number = Date.now,
  ) {
    sql.exec(`CREATE TABLE IF NOT EXISTS connector_webhook_accounts (
      did TEXT PRIMARY KEY,
      account TEXT NOT NULL
    )`);
    sql.exec(
      "CREATE INDEX IF NOT EXISTS connector_webhook_accounts_account ON connector_webhook_accounts (account)",
    );
    // When the backfill last tried each group still without an account row.
    sql.exec(`CREATE TABLE IF NOT EXISTS connector_webhook_backfills (
      did TEXT PRIMARY KEY,
      tried_at INTEGER NOT NULL
    )`);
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
    this.sql.exec("DELETE FROM connector_webhook_backfills WHERE did = ?", did);
  }

  /** Drops the group's row, so it reads as never asked. */
  forget(did: string): void {
    this.sql.exec("DELETE FROM connector_webhook_accounts WHERE did = ?", did);
    this.sql.exec("DELETE FROM connector_webhook_backfills WHERE did = ?", did);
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

  /**
   * The groups a backfill is to ask now, marked as tried: registered, never
   * asked, and not tried within BACKFILL_COOLDOWN_MS; at most
   * BACKFILL_MAX_GROUPS, the longest untried first. One call, so two
   * webhooks at once don't ask the same groups.
   */
  claimBackfill(): string[] {
    const now = this.now();
    const dids = this.sql
      .exec<{ did: string }>(
        `SELECT g.did FROM connector_groups g
         LEFT JOIN connector_webhook_accounts w ON w.did = g.did
         LEFT JOIN connector_webhook_backfills b ON b.did = g.did
         WHERE w.did IS NULL AND (b.did IS NULL OR b.tried_at <= ?)
         ORDER BY COALESCE(b.tried_at, 0), g.did LIMIT ?`,
        now - BACKFILL_COOLDOWN_MS,
        BACKFILL_MAX_GROUPS,
      )
      .map((r) => r.did);
    this.sql.exec(
      `INSERT INTO connector_webhook_backfills (did, tried_at)
       SELECT value, ? FROM json_each(?) WHERE true
       ON CONFLICT (did) DO UPDATE SET tried_at = excluded.tried_at`,
      now,
      JSON.stringify(dids),
    );
    return dids;
  }
}
