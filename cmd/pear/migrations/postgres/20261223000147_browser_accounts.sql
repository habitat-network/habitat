-- +goose Up
-- create "browser_accounts" table
CREATE TABLE "browser_accounts" (
  "browser_id" text NOT NULL,
  "did" text NOT NULL,
  "authenticated_at" timestamptz NULL,
  "expires_at" timestamptz NULL,
  PRIMARY KEY ("browser_id", "did")
);
-- create index "idx_browser_accounts_d_id" to table: "browser_accounts"
CREATE INDEX "idx_browser_accounts_d_id" ON "browser_accounts" ("did");
-- create index "idx_browser_accounts_expires_at" to table: "browser_accounts"
CREATE INDEX "idx_browser_accounts_expires_at" ON "browser_accounts" ("expires_at");

-- +goose Down
-- reverse: create index "idx_browser_accounts_expires_at" to table: "browser_accounts"
DROP INDEX "idx_browser_accounts_expires_at";
-- reverse: create index "idx_browser_accounts_d_id" to table: "browser_accounts"
DROP INDEX "idx_browser_accounts_d_id";
-- reverse: create "browser_accounts" table
DROP TABLE "browser_accounts";
